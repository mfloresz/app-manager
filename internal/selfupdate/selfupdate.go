// Package selfupdate performs ap-manager self-updates (version check and
// scripted binary replacement) independently of any transport: the CLI and
// the MCP server both drive it through Updater.
package selfupdate

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"ap-manager/internal/events"
	"ap-manager/internal/github"
	"ap-manager/internal/storage"
)

// buildPlatformSuffix maps GOOS/GOARCH to the asset suffix used in CI builds.
func buildPlatformSuffix(goos, goarch string) string {
	switch goos + "/" + goarch {
	case "linux/amd64":
		return "linux-amd64"
	case "linux/arm64":
		return "linux-arm64"
	case "linux/arm":
		return "linux-armv7"
	case "android/arm64":
		return "android-arm64"
	case "android/arm":
		return "android-armv7"
	case "darwin/amd64":
		return "darwin-amd64"
	case "darwin/arm64":
		return "darwin-arm64"
	default:
		return goos + "-" + goarch
	}
}

// getDetachedAttr returns SysProcAttr to detach a process from the parent.
func getDetachedAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Setsid: true,
	}
}

// resolveShell returns the absolute path to a POSIX-compatible shell suitable
// for running the generated self-update helper. On Termux /bin/sh does not
// exist; the shell lives under $PREFIX/bin/sh (typically
// /data/data/com.termux/files/usr/bin/sh). Order of preference:
//
//  1. $PREFIX/bin/sh when $PREFIX is set (Termux).
//  2. LookPath("sh") — covers /bin/sh, /usr/bin/sh, etc. on standard Linux.
//  3. /bin/sh as a last-resort literal, so the failure message points at a
//     missing file the operator can audit.
//
// Returns an error only when none of the above exist; otherwise the path is
// the one we will both embed as the script shebang and pass to exec.
func resolveShell() (string, error) {
	if prefix := os.Getenv("PREFIX"); prefix != "" {
		candidate := filepath.Join(prefix, "bin", "sh")
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	if path, err := exec.LookPath("sh"); err == nil {
		return path, nil
	}
	if _, err := os.Stat("/bin/sh"); err == nil {
		return "/bin/sh", nil
	}
	return "", fmt.Errorf("no POSIX shell found: checked $PREFIX/bin/sh, PATH, and /bin/sh")
}

// ── Supervisor detection ────────────────────────────────────

// selfServiceName is the systemd user unit name that install.sh creates for
// ap-manager; it is the coordination contract for supervised self-updates.
const selfServiceName = "ap-manager.service"

// supervisorMode identifies how the current ap-manager process is managed.
type supervisorMode string

const (
	modeManual      supervisorMode = "manual"
	modeSystemdUser supervisorMode = "systemd"
)

// detectSupervisorMode conservatively reports whether ap-manager is running
// under the systemd user manager. It only returns modeSystemdUser when
// systemd itself signals a managed process (INVOCATION_ID), a user runtime
// directory is present (XDG_RUNTIME_DIR, where the user manager socket
// lives), and both systemctl and systemd-run are on PATH.
func detectSupervisorMode(getenv func(string) string, hasCmd func(string) bool) supervisorMode {
	if getenv("INVOCATION_ID") != "" && getenv("XDG_RUNTIME_DIR") != "" && hasCmd("systemctl") && hasCmd("systemd-run") {
		return modeSystemdUser
	}
	return modeManual
}

// systemdUnitName derives a unique transient unit name from a unique script
// path (both share the same random suffix).
func systemdUnitName(scriptPath string) string {
	base := filepath.Base(scriptPath)
	base = strings.TrimSuffix(base, ".sh")
	return base + ".service"
}

// systemdRunArgs builds the systemd-run command line used to launch the
// self-update helper in its own transient user unit (outside the ap-manager
// service cgroup, so it survives the service being stopped). --collect
// garbage-collects the unit after the helper exits.
func systemdRunArgs(unitName, scriptPath string) []string {
	return []string{"--user", "--unit=" + unitName, "--collect", "/bin/sh", scriptPath}
}

// ── Self-update version gate ─────────────────────────────────

// updateDecision is the outcome of the self-update version gate.
type updateDecision int

const (
	updateProceed updateDecision = iota // latest is strictly newer (or current is dev)
	updateNoop                          // current and latest are equal
	updateOlder                         // latest is older than current (downgrade)
	updateUnknown                       // versions are not comparable
)

// reason returns a stable machine-readable description for API responses.
func (d updateDecision) reason() string {
	switch d {
	case updateProceed:
		return "update_available"
	case updateNoop:
		return "already_latest"
	case updateOlder:
		return "latest_older"
	default:
		return "unknown_versions"
	}
}

// normalizeSelfVersion strips a leading "v"/"V"/"version " prefix,
// mirroring the normalization used by the update pipeline. Longer prefixes
// are checked first so that "version 1.2.3" is not truncated to "ersion ...".
func normalizeSelfVersion(s string) string {
	s = strings.TrimSpace(s)
	for _, prefix := range []string{"version ", "Version ", "v", "V"} {
		if strings.HasPrefix(s, prefix) {
			s = s[len(prefix):]
		}
	}
	return s
}

// versionParts parses a dotted numeric version ("1.2.3") into numeric parts.
// It returns nil when s is not a plain dotted numeric version.
func versionParts(s string) []int {
	fields := strings.Split(s, ".")
	parts := make([]int, 0, len(fields))
	for _, f := range fields {
		if f == "" {
			return nil
		}
		n := 0
		for _, c := range f {
			if c < '0' || c > '9' {
				return nil
			}
			n = n*10 + int(c-'0')
		}
		parts = append(parts, n)
	}
	return parts
}

// compareVersions compares two dotted numeric versions: -1, 0 or 1 when a is
// respectively older, equal or newer than b. ok is false when either version
// is not a plain dotted numeric version.
func compareVersions(a, b string) (cmp int, ok bool) {
	pa, pb := versionParts(a), versionParts(b)
	if pa == nil || pb == nil {
		return 0, false
	}
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		va, vb := 0, 0
		if i < len(pa) {
			va = pa[i]
		}
		if i < len(pb) {
			vb = pb[i]
		}
		if va < vb {
			return -1, true
		}
		if va > vb {
			return 1, true
		}
	}
	return 0, true
}

// decideSelfUpdate gates whether the current ap-manager version may be
// replaced by the latest release. A "dev" build is eligible for any real
// (parseable) release. Otherwise the versions are normalized and compared:
// only a strictly newer latest version is an update; equal, older, or
// unparseable versions never trigger a replacement.
func decideSelfUpdate(current, latest string) updateDecision {
	c := normalizeSelfVersion(current)
	l := normalizeSelfVersion(latest)
	if c == "dev" {
		if versionParts(l) != nil {
			return updateProceed
		}
		return updateUnknown
	}
	if c == l {
		return updateNoop
	}
	cmp, ok := compareVersions(c, l)
	if !ok {
		return updateUnknown
	}
	switch {
	case cmp < 0:
		return updateProceed
	case cmp == 0:
		return updateNoop
	default:
		return updateOlder
	}
}

// Updater drives ap-manager self-updates. Broker may be nil (events are
// then dropped); Store and GitHub are required.
type Updater struct {
	Store   *storage.Store
	Broker  *events.Broker
	GitHub  *github.Client
	Version string
	OS      string
	Arch    string
}

func (u *Updater) emitLog(repoID, msg string) {
	if u.Broker != nil {
		u.Broker.EmitLog(repoID, msg)
	}
}

func (u *Updater) emitError(repoID, msg string) {
	if u.Broker != nil {
		u.Broker.EmitError(repoID, msg)
	}
}

// CheckResult is the outcome of a self-update version check.
type CheckResult struct {
	Current    string `json:"current"`
	Latest     string `json:"latest,omitempty"`
	HasUpdate  bool   `json:"has_update"`
	Reason     string `json:"reason"`
	ReleaseURL string `json:"release_url,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Check queries GitHub for the latest ap-manager release and applies the
// version gate. On a GitHub error it returns the error plus a result with
// Error set (Current/Reason still populated).
func (u *Updater) Check() (CheckResult, error) {
	rel, err := u.GitHub.LatestRelease("mfloresz", "app-manager")
	if err != nil {
		return CheckResult{Current: u.Version, Reason: updateUnknown.reason(), Error: err.Error()}, err
	}

	decision := decideSelfUpdate(u.Version, rel.TagName)
	return CheckResult{
		Current:    u.Version,
		Latest:     rel.TagName,
		HasUpdate:  decision == updateProceed,
		Reason:     decision.reason(),
		ReleaseURL: fmt.Sprintf("https://github.com/mfloresz/app-manager/releases/tag/%s", rel.TagName),
	}, nil
}

// UpdateResult is the outcome of an Update call. Status is "self_updating"
// when the helper script was launched, or "no_update" when the version gate
// stopped the flow (Reason explains why).
type UpdateResult struct {
	Status     string `json:"status"`
	Reason     string `json:"reason,omitempty"`
	Current    string `json:"current,omitempty"`
	Latest     string `json:"latest,omitempty"`
	NewVersion string `json:"new_version,omitempty"`
	Mode       string `json:"mode,omitempty"`
	Log        string `json:"log,omitempty"`
	Script     string `json:"script,omitempty"`
}

// Update generates and launches the self-update helper script for
// ap-manager. Operational failures return an error; a gated no-update is
// reported as UpdateResult{Status: "no_update"} with a nil error.
func (u *Updater) Update() (UpdateResult, error) {
	repo := u.Store.Find("mfloresz/app-manager")
	if repo == nil {
		return UpdateResult{}, fmt.Errorf("auto-repo no encontrado: mfloresz/app-manager (¿se borró de repos.yaml?)")
	}

	// 1. Fetch latest release info
	rel, err := u.GitHub.LatestRelease("mfloresz", "app-manager")
	if err != nil {
		u.emitError(repo.ID, "Error al consultar GitHub: "+err.Error())
		return UpdateResult{}, fmt.Errorf("error al consultar GitHub: %w", err)
	}

	// 1b. Conservative version gate: never replace unless the latest release
	// is strictly newer (or current is a dev build and the release is real).
	decision := decideSelfUpdate(u.Version, rel.TagName)
	if decision != updateProceed {
		u.emitLog(repo.ID, fmt.Sprintf("ℹ️ Auto-actualización no iniciada: %s (actual %s, latest %s)", decision.reason(), u.Version, rel.TagName))
		return UpdateResult{Status: "no_update", Reason: decision.reason(), Current: u.Version, Latest: rel.TagName}, nil
	}

	// 2. Build expected asset name: ap-manager-{suffix}-{tag}
	suffix := buildPlatformSuffix(u.OS, u.Arch)
	assetName := fmt.Sprintf("ap-manager-%s-%s", suffix, rel.TagName)

	// 3. Find matching asset
	asset := github.FindAsset(rel.Assets, assetName)
	if asset == nil {
		msg := fmt.Sprintf("No se encontró asset para esta plataforma: %s", assetName)
		u.emitError(repo.ID, msg)
		return UpdateResult{}, fmt.Errorf("asset no encontrado para esta plataforma: %s", assetName)
	}

	// 4. Get current binary path and PID
	binaryPath, err := os.Executable()
	if err != nil {
		u.emitError(repo.ID, "Error al obtener ruta del binario: "+err.Error())
		return UpdateResult{}, fmt.Errorf("error al obtener ruta del binario: %w", err)
	}
	binaryPath, err = filepath.EvalSymlinks(binaryPath)
	if err != nil {
		u.emitError(repo.ID, "Error al resolver symlink: "+err.Error())
		return UpdateResult{}, fmt.Errorf("error al resolver symlink: %w", err)
	}
	pid := os.Getpid()

	// 5. Detect supervisor context and generate the self-update script with
	// the mode/service identity baked in (the helper does not re-detect).
	mode := detectSupervisorMode(os.Getenv, func(name string) bool {
		_, err := exec.LookPath(name)
		return err == nil
	})
	serviceName := ""
	if mode == modeSystemdUser {
		serviceName = selfServiceName
	}
	// Resolve the shell *before* generating the script so the shebang matches
	// the interpreter the launcher will invoke (Termux: $PREFIX/bin/sh).
	shellPath, err := resolveShell()
	if err != nil {
		u.emitError(repo.ID, "Error al localizar shell POSIX: "+err.Error())
		return UpdateResult{}, fmt.Errorf("error al localizar shell POSIX: %w", err)
	}
	scriptContent, logPath := generateSelfUpdateScript(binaryPath, pid, asset.DownloadURL, rel.TagName, mode, serviceName, shellPath)

	// 6. Write script to a unique temp file
	scriptPath := uniqueTempPath("ap-manager-selfupdate-", ".sh")
	if err := os.WriteFile(scriptPath, []byte(scriptContent), 0755); err != nil {
		u.emitError(repo.ID, "Error al escribir script: "+err.Error())
		return UpdateResult{}, fmt.Errorf("error al escribir script: %w", err)
	}
	unitName := systemdUnitName(scriptPath)

	// 7. Update repo status
	u.Store.Update(repo.ID, func(r *storage.Repository) {
		r.Status = storage.StatusChecking
		r.Progress = 0
	})

	// 8. Launch the helper, mode-aware (fail closed under a supervisor).
	if err := launchSelfUpdate(scriptPath, unitName, mode); err != nil {
		os.Remove(scriptPath)
		u.emitError(repo.ID, "Error al lanzar la auto-actualización: "+err.Error())
		return UpdateResult{}, fmt.Errorf("error al lanzar la auto-actualización: %w", err)
	}

	// 9. Log before the process potentially dies
	if mode == modeSystemdUser {
		u.emitLog(repo.ID, fmt.Sprintf("🔄 Auto-actualización a %s iniciada (modo systemd, unidad %s)", rel.TagName, unitName))
	} else {
		u.emitLog(repo.ID, fmt.Sprintf("🔄 Auto-actualización a %s iniciada (modo manual)", rel.TagName))
	}
	u.emitLog(repo.ID, fmt.Sprintf("📋 Log: %s", logPath))
	u.emitLog(repo.ID, "⚠️ La ejecución actual se cerrará durante la actualización.")

	return UpdateResult{
		Status:     "self_updating",
		NewVersion: rel.TagName,
		Mode:       string(mode),
		Log:        logPath,
		Script:     scriptPath,
	}, nil
}

// launchSelfUpdate executes the generated update script according to the
// detected supervisor mode. Under the systemd user manager the helper is
// started through a transient user unit (so it runs outside the ap-manager
// service cgroup and survives the service being stopped); if the user manager
// is unavailable it fails closed instead of falling back to the manual nohup
// path. In manual mode the helper is detached directly.
//
// The shell used to invoke the helper is resolved at runtime via resolveShell
// so Termux (where /bin/sh does not exist) can run the update without the
// operator having to symlink it. The same resolved path is also embedded as
// the script's shebang (see generateSelfUpdateScript), so the file remains
// self-identifying if executed by hand.
func launchSelfUpdate(scriptPath, unitName string, mode supervisorMode) error {
	if mode == modeSystemdUser {
		cmd := exec.Command("systemd-run", systemdRunArgs(unitName, scriptPath)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("systemd-run --user no disponible o falló: %v: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	shellPath, err := resolveShell()
	if err != nil {
		return fmt.Errorf("auto-actualización: %w", err)
	}
	cmd := exec.Command(shellPath, scriptPath)
	cmd.SysProcAttr = getDetachedAttr()
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("no se pudo lanzar el script con %s: %w", shellPath, err)
	}
	return nil
}

// shellQuote wraps s in single quotes so it can be embedded safely inside a
// /bin/sh script; embedded single quotes are escaped.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// uniqueTempPath reserves a unique file path under the system temp dir.
func uniqueTempPath(prefix, suffix string) string {
	f, err := os.CreateTemp("", prefix+"*"+suffix)
	if err == nil {
		path := f.Name()
		f.Close()
		return path
	}
	// Fallback (CreateTemp failure): timestamped name, best effort.
	return filepath.Join(os.TempDir(), prefix+strconv.FormatInt(time.Now().UnixNano(), 36)+suffix)
}

// generateSelfUpdateScript creates a standalone shell script that performs the
// self-update. The script embeds all values so it doesn't depend on
// ap-manager at all. Every embedded shell value (binaryPath, downloadURL,
// version, logPath, mode, serviceName) is single-quote escaped via
// shellQuote; the script uses set -eu and fails fast on any failed
// download/copy/move/chmod/start operation. In modeSystemdUser the script
// coordinates lifecycle through the systemd user manager (stop/replace/start
// the ap-manager service, MainPID liveness) instead of kill; in manual
// mode it kills the current process and replaces the binary without
// restarting it (CLI tool: the next invocation uses the new binary).
//
// shellPath is the absolute path to the POSIX shell used to run the script;
// it is embedded verbatim as the shebang so the file is portable across
// Termux ($PREFIX/bin/sh), Linux (/bin/sh), and BSDs. The launcher uses the
// same resolved path to exec the script.
func generateSelfUpdateScript(binaryPath string, pid int, downloadURL, version string, mode supervisorMode, serviceName, shellPath string) (script string, logPath string) {
	logPath = uniqueTempPath("ap-manager-update-", ".log")

	script = fmt.Sprintf(`#!%s
# Self-update script for ap-manager
# Generated by ap-manager — do not edit manually
set -eu

BINARY=%s
PID=%d
URL=%s
VERSION=%s
LOG=%s
MODE=%s
SERVICE=%s
NEW_PID=0
EXPECTED_COMM="$(basename "$BINARY" | cut -c1-15)"

# Redirect output to log
exec > "$LOG" 2>&1

echo "[$(date)] Self-update started: $VERSION (mode: $MODE)"
echo "[$(date)] Binary: $BINARY"
echo "[$(date)] PID: $PID"

# ── Helpers ───────────────────────────────────────────────

# is_alive: true if the exact PID is alive and (when /proc is available)
# still belongs to ap-manager and is not a zombie.
is_alive() {
    kill -0 "$1" 2>/dev/null || return 1
    if [ -r "/proc/$1/comm" ]; then
        case "$(cat "/proc/$1/comm" 2>/dev/null || true)" in
            "$EXPECTED_COMM") ;;
            *) return 1 ;;
        esac
    fi
    if [ -r "/proc/$1/status" ]; then
        case "$(sed -n 's/^State:[[:space:]]*//p' "/proc/$1/status" 2>/dev/null || true)" in
            Z*) return 1 ;;
            *) ;;
        esac
    fi
    return 0
}

# service_main_pid: MainPID reported by systemd for the managed unit, or "".
service_main_pid() {
    systemctl --user show "$SERVICE" -p MainPID --value 2>/dev/null || true
}

# service_active: true when the managed unit is active.
service_active() {
    systemctl --user is-active --quiet "$SERVICE" 2>/dev/null
}

# wait_service_alive: polls the managed unit's MainPID until it is a real,
# alive process (rejects empty/0/zombie/wrong process), or times out.
wait_service_alive() {
    i=0
    while [ "$i" -lt 15 ]; do
        MPID="$(service_main_pid)"
        if [ -n "$MPID" ] && [ "$MPID" != "0" ] && is_alive "$MPID"; then
            return 0
        fi
        sleep 1
        i=$((i+1))
    done
    return 1
}

# stop_service: stops the managed unit, tolerating the already-stopped state.
stop_service() {
    if ! systemctl --user stop "$SERVICE" 2>/dev/null; then
        if service_active; then
            echo "[$(date)] ERROR: could not stop $SERVICE"
            return 1
        fi
        echo "[$(date)] INFO: $SERVICE was already stopped"
    else
        echo "[$(date)] Service $SERVICE stopped"
    fi
    return 0
}

# restore_backup: put the previous binary back and try to start it.
# Returns 0 on successful recovery, nonzero otherwise.
restore_backup() {
    echo "[$(date)] ERROR: restoring backup ..."
    case "$MODE" in
        systemd)
            # Stop the managed unit before restoring so the old and new
            # instances never run together.
            stop_service || true
            ;;
        *)
            if [ "$NEW_PID" != 0 ]; then
                kill -9 "$NEW_PID" 2>/dev/null || true
            fi
            kill -9 "$PID" 2>/dev/null || true
            ;;
    esac
    if [ ! -f "${BINARY}.bak" ]; then
        echo "[$(date)] ERROR: recovery failed: backup not found"
        return 1
    fi
    if ! mv "${BINARY}.bak" "$BINARY"; then
        echo "[$(date)] ERROR: recovery failed: could not restore backup"
        return 1
    fi
    chmod 755 "$BINARY" 2>/dev/null || true
    echo "[$(date)] Backup restored"
    case "$MODE" in
        systemd)
            if ! systemctl --user start "$SERVICE" 2>/dev/null; then
                echo "[$(date)] ERROR: recovery failed: could not start $SERVICE"
                return 1
            fi
            if ! wait_service_alive; then
                echo "[$(date)] ERROR: recovery failed: $SERVICE did not pass liveness"
                return 1
            fi
            ;;
        *)
            # CLI tool: nothing to restart — the restored binary is used
            # by the next invocation.
            ;;
    esac
    echo "[$(date)] Recovery OK: previous version restarted"
    return 0
}

# restore_on_exit: safety net — restore the backup whenever the script exits
# before the replacement has passed the liveness check.
restore_on_exit() {
    rm -f "${BINARY}.tmp"
    [ -f "${BINARY}.bak" ] || return 0
    echo "[$(date)] ERROR: update did not complete; restoring backup"
    restore_backup || true
}

trap restore_on_exit EXIT

# Wait briefly for the calling process to finish before touching it
sleep 3

# Download new version (fail on HTTP errors, follow redirects)
echo "[$(date)] Downloading from $URL ..."
if command -v curl >/dev/null 2>&1; then
    curl -fsSL -o "${BINARY}.tmp" "$URL" || { echo "[$(date)] ERROR: curl download failed"; rm -f "${BINARY}.tmp"; exit 1; }
elif command -v wget >/dev/null 2>&1; then
    wget -qO "${BINARY}.tmp" "$URL" || { echo "[$(date)] ERROR: wget download failed"; rm -f "${BINARY}.tmp"; exit 1; }
else
    echo "[$(date)] ERROR: neither curl nor wget found"
    exit 1
fi

if [ ! -f "${BINARY}.tmp" ]; then
    echo "[$(date)] ERROR: download produced no file"
    exit 1
fi

# Make the temp file executable before validating it
chmod 755 "${BINARY}.tmp"
echo "[$(date)] Download complete"

# Validate the downloaded binary BEFORE stopping the current process:
# --version must exit 0 and print something. This rejects HTML/error
# bodies, truncated or non-executable files and wrong-architecture
# binaries without touching the running ap-manager. The real binary
# supports --version (non-blocking); timeout is used when available.
echo "[$(date)] Validating downloaded binary ..."
VERIFY_OUT=""
VERIFY_STATUS=0
if command -v timeout >/dev/null 2>&1; then
    VERIFY_OUT="$(timeout 10 "${BINARY}.tmp" --version 2>&1)" || VERIFY_STATUS=$?
else
    VERIFY_OUT="$("${BINARY}.tmp" --version 2>&1)" || VERIFY_STATUS=$?
fi
if [ "$VERIFY_STATUS" -ne 0 ] || [ -z "$VERIFY_OUT" ]; then
    echo "[$(date)] ERROR: downloaded binary failed validation (status=$VERIFY_STATUS)"
    rm -f "${BINARY}.tmp"
    exit 1
fi
echo "[$(date)] Validation OK: $VERIFY_OUT"

# Backup the current binary BEFORE stopping the current process
if ! cp "$BINARY" "${BINARY}.bak"; then
    echo "[$(date)] ERROR: could not create backup"
    rm -f "${BINARY}.tmp"
    exit 1
fi
if [ ! -f "${BINARY}.bak" ]; then
    echo "[$(date)] ERROR: backup missing after copy"
    rm -f "${BINARY}.tmp"
    exit 1
fi
echo "[$(date)] Backup created: ${BINARY}.bak"

# Stop the current process / managed unit
case "$MODE" in
    systemd)
        echo "[$(date)] Stopping service $SERVICE ..."
        stop_service || exit 1
        ;;
    *)
        echo "[$(date)] Killing PID $PID ..."
        kill "$PID" 2>/dev/null || true
        sleep 1
        if kill -0 "$PID" 2>/dev/null; then
            kill -9 "$PID" 2>/dev/null || true
        fi
        sleep 1
        ;;
esac

# Replace the binary
if ! mv "${BINARY}.tmp" "$BINARY"; then
    echo "[$(date)] ERROR: could not replace binary"
    if restore_backup; then
        exit 0
    fi
    exit 1
fi
if ! chmod 755 "$BINARY"; then
    echo "[$(date)] ERROR: could not chmod new binary"
    if restore_backup; then
        exit 0
    fi
    exit 1
fi
echo "[$(date)] Binary replaced"

# Start the new version and verify
case "$MODE" in
    systemd)
        echo "[$(date)] Starting service $SERVICE ..."
        if ! systemctl --user start "$SERVICE" 2>/dev/null; then
            echo "[$(date)] ERROR: could not start $SERVICE"
            if restore_backup; then
                exit 0
            fi
            exit 1
        fi
        if ! wait_service_alive; then
            echo "[$(date)] ERROR: $SERVICE did not pass the liveness check"
            if restore_backup; then
                exit 0
            fi
            exit 1
        fi
        echo "[$(date)] Service $SERVICE restarted successfully"
        ;;
    *)
        echo "[$(date)] Binary replaced. Run ap-manager to use the new version."
        ;;
esac

# Replacement confirmed: safe to remove the backup
rm -f "${BINARY}.bak"
echo "[$(date)] Cleanup complete. Update to $VERSION finished."
`, shellPath, shellQuote(binaryPath), pid, shellQuote(downloadURL), shellQuote(version), shellQuote(logPath), shellQuote(string(mode)), shellQuote(serviceName))

	return script, logPath
}
