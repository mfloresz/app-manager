// Package service registers ap-manager as a background service running the
// MCP server over HTTP: a systemd user unit on Linux (Restart=on-failure),
// or a supervised runsv service on Termux (termux-services; boot-script
// fallback without supervision when runsvdir/sv are unavailable).
// Registration is explicit (`ap-manager service install`); nothing is
// auto-registered at install time, because the listen address and Bearer
// token are chosen when registering.
package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"ap-manager/internal/mcp"
)

// Options carries everything needed to register the service.
type Options struct {
	Addr        string // HTTP listen address (host:port)
	Token       string // Bearer token (may be empty for loopback)
	GitHubToken string // GitHub token for private repos (optional)
	ReposFile   string // absolute path to repos.yaml
	ExePath     string // absolute path to the ap-manager binary
}

const unitName = "ap-manager.service"

// Install registers and starts the service. It returns a user-facing
// summary of what was done.
func Install(opts Options) (string, error) {
	if opts.Token == "" && !mcp.IsLoopbackAddr(opts.Addr) {
		return "", fmt.Errorf("escuchar en %s requiere token: genera uno con `openssl rand -hex 32` y exporta AP_MANAGER_MCP_TOKEN", opts.Addr)
	}
	if isTermux() {
		return installTermux(opts)
	}
	if runtime.GOOS == "linux" && hasCmd("systemctl") {
		return installSystemd(opts)
	}
	return "", fmt.Errorf("no se encontró systemd --user ni Termux en esta máquina; ejecuta el servidor manualmente: %s mcp --http --addr %s", opts.ExePath, opts.Addr)
}

// Uninstall removes the previously registered service (if any).
func Uninstall() (string, error) {
	if isTermux() {
		return uninstallTermux()
	}
	if runtime.GOOS == "linux" && hasCmd("systemctl") {
		return uninstallSystemd()
	}
	return "", fmt.Errorf("no se encontró systemd --user ni Termux en esta máquina")
}

// Status reports the registration state of the service.
func Status() (string, error) {
	if isTermux() {
		return statusTermux(), nil
	}
	if runtime.GOOS == "linux" && hasCmd("systemctl") {
		return systemdStatus(), nil
	}
	return "", fmt.Errorf("no se encontró systemd --user ni Termux en esta máquina")
}

func isTermux() bool { return os.Getenv("PREFIX") != "" }

func hasCmd(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func systemdUnitPath() string {
	configDir, err := os.UserConfigDir()
	if err != nil {
		configDir = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(configDir, "systemd", "user", unitName)
}

func bootScriptPath() string {
	return filepath.Join(os.Getenv("HOME"), ".termux", "boot", "ap-manager")
}

func installSystemd(opts Options) (string, error) {
	unitPath := systemdUnitPath()
	if err := os.MkdirAll(filepath.Dir(unitPath), 0755); err != nil {
		return "", err
	}
	// 0600: the unit may embed the Bearer token.
	if err := os.WriteFile(unitPath, []byte(unitContent(opts)), 0600); err != nil {
		return "", err
	}
	if out, err := exec.Command("systemctl", "--user", "daemon-reload").CombinedOutput(); err != nil {
		return "", fmt.Errorf("systemctl daemon-reload: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("systemctl", "--user", "enable", "--now", unitName).CombinedOutput(); err != nil {
		return "", fmt.Errorf("systemctl enable --now: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return fmt.Sprintf("Servicio registrado y en marcha: %s\nLogs: journalctl --user -u ap-manager -f", unitPath), nil
}

func uninstallSystemd() (string, error) {
	unitPath := systemdUnitPath()
	_, _ = exec.Command("systemctl", "--user", "disable", "--now", unitName).CombinedOutput()
	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if out, err := exec.Command("systemctl", "--user", "daemon-reload").CombinedOutput(); err != nil {
		return "", fmt.Errorf("systemctl daemon-reload: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return fmt.Sprintf("Servicio eliminado: %s", unitPath), nil
}

func systemdStatus() string {
	unitPath := systemdUnitPath()
	if _, err := os.Stat(unitPath); err != nil {
		return fmt.Sprintf("Servicio no registrado (%s ausente). Registra con `ap-manager service install`", unitPath)
	}
	return fmt.Sprintf("Unidad: %s\nEstado: %s\nHabilitado: %s", unitPath, systemctlState("is-active"), systemctlState("is-enabled"))
}

func systemctlState(verb string) string {
	out, err := exec.Command("systemctl", "--user", verb, unitName).CombinedOutput()
	if err != nil {
		// is-active exits non-zero when inactive; stdout still says why.
		if s := strings.TrimSpace(string(out)); s != "" {
			return s
		}
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

// installTermux registers the service on Termux. With termux-services
// (runsvdir + sv) it creates a supervised runsv service — runsv restarts
// the process on crash and runsvdir starts it at boot. Without them it
// falls back to a plain boot script (starts at boot, no supervision).
func installTermux(opts Options) (string, error) {
	if hasCmd("runsvdir") && hasCmd("sv") {
		return installTermuxRunsv(opts)
	}
	return installTermuxBoot(opts)
}

func installTermuxBoot(opts Options) (string, error) {
	path := bootScriptPath()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(bootScriptContent(opts)), 0755); err != nil {
		return "", err
	}
	return fmt.Sprintf("Script de arranque creado: %s\nArranca en el próximo boot de Termux (con termux-boot). Para iniciarlo ahora: %s mcp --http --addr %s &\nSin supervisión: instala termux-services para reinicio automático ante caídas.", path, opts.ExePath, opts.Addr), nil
}

func installTermuxRunsv(opts Options) (string, error) {
	dir := serviceDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	// 0700: the run script may embed the Bearer and GitHub tokens.
	if err := os.WriteFile(filepath.Join(dir, "run"), []byte(runScriptContent(opts)), 0700); err != nil {
		return "", err
	}
	// A legacy boot script would start a second, unsupervised instance
	// competing for the same port — remove it.
	_ = os.Remove(bootScriptPath())

	if err := ensureRunsvdir(); err != nil {
		return "", err
	}
	// If runsv already supervises this service, restart it to apply the
	// new run script; otherwise runsvdir picks the new dir up within ~5s.
	if _, err := os.Stat(filepath.Join(dir, "supervise")); err == nil {
		_, _ = runSv("restart", "ap-manager")
	}
	if !waitSvUp() {
		return "", fmt.Errorf("runsvdir no arrancó el servicio; revisa `SVDIR=%s sv status ap-manager`", serviceRoot())
	}
	return fmt.Sprintf("Servicio registrado y supervisado por runsv: %s\nLogs: %s\nEstado: %s", dir, logFilePath(), svStatus()), nil
}

func uninstallTermux() (string, error) {
	var removed []string
	dir := serviceDir()
	if _, err := os.Stat(dir); err == nil {
		_, _ = runSv("down", "ap-manager")
		time.Sleep(time.Second)
		if err := os.RemoveAll(dir); err != nil {
			return "", err
		}
		removed = append(removed, dir)
	}
	if err := os.Remove(bootScriptPath()); err == nil {
		removed = append(removed, bootScriptPath())
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if len(removed) == 0 {
		return "Sin servicio registrado en Termux", nil
	}
	return fmt.Sprintf("Eliminado: %s", strings.Join(removed, ", ")), nil
}

func statusTermux() string {
	dir := serviceDir()
	if _, err := os.Stat(dir); err == nil {
		return fmt.Sprintf("Servicio runsv: %s\nEstado: %s", dir, svStatus())
	}
	if _, err := os.Stat(bootScriptPath()); err == nil {
		return fmt.Sprintf("Boot script (sin supervisión): %s presente. Reinstala con `ap-manager service install` para supervisión runsv", bootScriptPath())
	}
	return "Sin servicio registrado en Termux. Registra con `ap-manager service install`"
}

// serviceRoot is the runsv service directory ($PREFIX/var/service).
func serviceRoot() string {
	prefix := os.Getenv("PREFIX")
	if prefix == "" {
		prefix = "/data/data/com.termux/files/usr"
	}
	return filepath.Join(prefix, "var", "service")
}

func serviceDir() string { return filepath.Join(serviceRoot(), "ap-manager") }

func logFilePath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.Getenv("HOME")
	}
	return filepath.Join(home, "ap-manager.log")
}

// runSv runs sv with SVDIR pointed at the Termux service root (sv does not
// reliably resolve services from the current directory alone).
func runSv(args ...string) (string, error) {
	cmd := exec.Command("sv", args...)
	cmd.Env = append(os.Environ(), "SVDIR="+serviceRoot())
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func svStatus() string {
	out, _ := runSv("status", "ap-manager")
	return strings.TrimSpace(out)
}

func waitSvUp() bool {
	for i := 0; i < 5; i++ {
		if strings.HasPrefix(svStatus(), "run:") {
			return true
		}
		time.Sleep(2 * time.Second)
	}
	return false
}

// ensureRunsvdir makes sure a runsvdir supervises the service root,
// starting one detached (via nohup, so it survives this session) if none
// is running yet.
func ensureRunsvdir() error {
	if _, err := os.Stat(filepath.Join(serviceDir(), "supervise")); err == nil {
		return nil
	}
	if waitSvUp() {
		return nil
	}
	devnull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer devnull.Close()
	cmd := exec.Command("nohup", "runsvdir", serviceRoot())
	cmd.Stdout = devnull
	cmd.Stderr = devnull
	if err := cmd.Start(); err != nil {
		cmd2 := exec.Command("runsvdir", serviceRoot())
		cmd2.Stdout = devnull
		cmd2.Stderr = devnull
		if err2 := cmd2.Start(); err2 != nil {
			return fmt.Errorf("no se pudo iniciar runsvdir: %v", err2)
		}
	}
	return nil
}

// runScriptContent renders the runsv run script: exports the environment,
// redirects output to the log file, and execs the MCP HTTP server.
func runScriptContent(opts Options) string {
	var b strings.Builder
	b.WriteString("#!/data/data/com.termux/files/usr/bin/sh\n")
	if opts.Token != "" {
		fmt.Fprintf(&b, "export AP_MANAGER_MCP_TOKEN=%s\n", strconv.Quote(opts.Token))
	}
	if opts.GitHubToken != "" {
		fmt.Fprintf(&b, "export GITHUB_TOKEN=%s\n", strconv.Quote(opts.GitHubToken))
	}
	if opts.ReposFile != "" {
		fmt.Fprintf(&b, "export REPOS_FILE=%s\n", strconv.Quote(opts.ReposFile))
	}
	fmt.Fprintf(&b, "exec >>%s 2>&1\n", strconv.Quote(logFilePath()))
	fmt.Fprintf(&b, "exec %s mcp --http --addr %s\n", strconv.Quote(opts.ExePath), opts.Addr)
	return b.String()
}

// unitContent renders the systemd user unit.
func unitContent(opts Options) string {
	var b strings.Builder
	b.WriteString("[Unit]\nDescription=AP Manager MCP server\nAfter=network.target\n\n[Service]\nType=simple\n")
	fmt.Fprintf(&b, "ExecStart=%s mcp --http --addr %s\n", quoteSystemd(opts.ExePath), opts.Addr)
	if opts.Token != "" {
		fmt.Fprintf(&b, "Environment=AP_MANAGER_MCP_TOKEN=%s\n", quoteSystemd(opts.Token))
	}
	if opts.GitHubToken != "" {
		fmt.Fprintf(&b, "Environment=GITHUB_TOKEN=%s\n", quoteSystemd(opts.GitHubToken))
	}
	if opts.ReposFile != "" {
		fmt.Fprintf(&b, "Environment=REPOS_FILE=%s\n", quoteSystemd(opts.ReposFile))
	}
	b.WriteString("Restart=on-failure\nRestartSec=5\n\n[Install]\nWantedBy=default.target\n")
	return b.String()
}

// bootScriptContent renders the Termux boot script.
func bootScriptContent(opts Options) string {
	var b strings.Builder
	b.WriteString("#!/data/data/com.termux/files/usr/bin/sh\ntermux-wake-lock\n")
	if opts.Token != "" {
		fmt.Fprintf(&b, "export AP_MANAGER_MCP_TOKEN=%s\n", strconv.Quote(opts.Token))
	}
	if opts.GitHubToken != "" {
		fmt.Fprintf(&b, "export GITHUB_TOKEN=%s\n", strconv.Quote(opts.GitHubToken))
	}
	if opts.ReposFile != "" {
		fmt.Fprintf(&b, "export REPOS_FILE=%s\n", strconv.Quote(opts.ReposFile))
	}
	fmt.Fprintf(&b, "%s mcp --http --addr %s &\n", strconv.Quote(opts.ExePath), opts.Addr)
	return b.String()
}

// quoteSystemd double-quotes a value when it contains whitespace or quotes.
func quoteSystemd(s string) string {
	if strings.ContainsAny(s, " \t\"") {
		return strconv.Quote(s)
	}
	return s
}
