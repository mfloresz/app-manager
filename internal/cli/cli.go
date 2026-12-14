// Package cli implements the ap-manager command line interface. Commands
// drive the shared core (internal/app) in-process: check/update/install run
// synchronously with broker events streamed to the terminal, while
// start/stop/restart act on detached processes via PID files.
package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"ap-manager/internal/app"
	"ap-manager/internal/events"
	"ap-manager/internal/selfupdate"
	"ap-manager/internal/service"
	"ap-manager/internal/storage"
)

// Usage is the static help text (also used for --help before state loads).
const Usage = `AP Manager — actualización multi-repositorio (CLI)

Uso: ap-manager <comando> [args]

Comandos:
  list                     Lista los repos registrados
  add <owner/repo>         Registra un repo
      --app-name <bin>     Nombre del binario (defecto: el repo)
      --asset <patrón>     Patrón de asset a descargar
      --custom-command <c> Comando/args para arrancar la app
      --install-path <dir> Ruta/directorio de instalación
      --platform-os <os>   OS destino (p. ej. linux, darwin, android)
      --platform-arch <a>  Arquitectura destino (p. ej. amd64, arm64, arm)
  remove <id>              Elimina un repo (id = owner/repo)
  edit <id>                Edita campos (--owner, --name, --app-name,
                           --asset, --custom-command, --install-path,
                           --platform-os, --platform-arch)
  check [id]               Consulta la última versión (sin id: todos)
  update <id>              Actualiza el binario del repo (bloqueante)
  install <id>             Instala por primera vez el binario del repo
  start <id>               Arranca la app (salida a su archivo de log)
  stop <id>                Detiene la app
  restart <id>             Reinicia la app
  status [id]              Estado running/stopped (sin id: todos)
  show <id>                Muestra todos los campos de un repo
  log <id> [--lines N]     Muestra la salida capturada de la app
  log <id> --clear         Limpia la salida capturada
  self check               Consulta si hay nueva versión de ap-manager
  self update              Se auto-actualiza a la última versión
  self info                Versión, plataforma y binario actuales
  mcp                      Servidor MCP por stdio (para clientes LLM)
  mcp --http [--addr h:p]  Servidor MCP por HTTP (Streamable HTTP)
  service install [--addr h:p]  Registra el servicio MCP HTTP (systemd/Termux)
  service uninstall        Elimina el servicio registrado
  service status           Estado del servicio registrado
  --version                Muestra la versión y sale
  --help                   Muestra esta ayuda y sale

Campos de un repo (en repos.yaml):
  owner, name        Repo de GitHub (el id es owner/name)
  app_name           Nombre del binario
  asset_name         Asset a descargar (defecto: <app>-<os>-<arch>)
  custom_command     Comando/args para arrancar la app
  install_path       Ruta/directorio de instalación
  platform_os/arch   Plataforma destino (p. ej. linux/arm64)
  current_version    Versión instalada detectada
  latest_version     Última versión vista en GitHub
  status             idle/checking/downloading/.../failed
  installed          Si el binario está instalado
  pid, progress      PID y progreso del último update
  last_check/update  Marcas de tiempo (RFC3339)
  error              Último error (si hubo)

Ejemplos:
  ap-manager add mfloresz/yara --app-name yara
  ap-manager check
  ap-manager update mfloresz/yara
  ap-manager log mfloresz/yara --lines 50

Repos: por defecto en repos.yaml (editable a mano), p. ej.:
  repos:
    - owner: mfloresz
      name: yara
      app_name: yara
      asset_name: yara-linux-amd64      # asset a descargar (opcional)
      custom_command: "-silent"         # comando/args de arranque (opcional)
      install_path: /home/yo/bin        # ruta de instalación (opcional)
      platform_os: linux                # plataforma destino (opcional)
      platform_arch: amd64              # arquitectura destino (opcional)
      # Los siguientes los actualiza ap-manager automáticamente:
      # id: mfloresz/yara               # se deriva de owner/name si se omite
      # current_version: v4.5.0
      # latest_version: v4.6.0
      # status: idle
      # installed: true
      # pid: 0
      # progress: 0
      # last_check: 2026-01-01T00:00:00Z
      # last_update: 2026-01-01T00:00:00Z
      # error: ""

Variables de entorno:
  REPOS_FILE        Ruta del archivo de repos (defecto: repos.yaml)
  GITHUB_TOKEN      Token para repos privados / más rate limit
  GITHUB_API_PREFIX  Override de la API de GitHub (tests/proxies)
  AP_MANAGER_MCP_TOKEN  Token Bearer para MCP por HTTP (obligatorio si la dirección no es loopback)

Códigos de salida: 0 ok, 1 error de ejecución, 2 error de uso.
`

// CLI runs commands against an App.
type CLI struct {
	App     *app.App
	Version string
	Stdout  io.Writer
	Stderr  io.Writer
}

// New creates a CLI bound to an App and output writers.
func New(a *app.App, stdout, stderr io.Writer) *CLI {
	version := ""
	if a != nil {
		version = a.Version
	}
	return &CLI{App: a, Version: version, Stdout: stdout, Stderr: stderr}
}

// Run dispatches args (without program name) and returns the exit code.
func (c *CLI) Run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(c.Stdout, Usage)
		return 0
	}
	switch args[0] {
	case "--version", "version":
		fmt.Fprintln(c.Stdout, c.Version)
		return 0
	case "--help", "help", "-h":
		fmt.Fprint(c.Stdout, Usage)
		return 0
	case "list", "ls":
		return c.cmdList()
	case "add":
		return c.cmdAdd(args[1:])
	case "remove", "rm":
		return c.cmdRemove(args[1:])
	case "edit":
		return c.cmdEdit(args[1:])
	case "check":
		return c.cmdCheck(args[1:])
	case "update":
		return c.cmdUpdate(args[1:])
	case "install":
		return c.cmdInstall(args[1:])
	case "start":
		return c.cmdStart(args[1:])
	case "stop":
		return c.cmdStop(args[1:])
	case "restart":
		return c.cmdRestart(args[1:])
	case "status":
		return c.cmdStatus(args[1:])
	case "show":
		return c.cmdShow(args[1:])
	case "log":
		return c.cmdLog(args[1:])
	case "self":
		return c.cmdSelf(args[1:])
	case "service":
		return c.cmdService(args[1:])
	case "mcp":
		// Unreachable through the binary (main dispatches it before
		// loading the CLI), kept as a guard for direct Run callers.
		fmt.Fprintln(c.Stderr, "Error: el servidor MCP se lanza con `ap-manager mcp`")
		return 2
	default:
		fmt.Fprintf(c.Stderr, "Error: comando desconocido: %s\n\n%s", args[0], Usage)
		return 2
	}
}

func (c *CLI) fail(err error) int {
	fmt.Fprintf(c.Stderr, "Error: %v\n", err)
	return 1
}

func (c *CLI) usageErr(msg string) int {
	fmt.Fprintf(c.Stderr, "Error: %s\n\n%s", msg, Usage)
	return 2
}

// runWithEvents subscribes to a repo's broker events, prints them live, and
// runs fn synchronously.
func (c *CLI) runWithEvents(repoID string, fn func()) {
	ch := c.App.Broker.Subscribe(repoID)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for msg := range ch {
			var evt events.SSEEvent
			if err := json.Unmarshal([]byte(msg), &evt); err == nil {
				c.printEvent(evt)
			}
		}
	}()
	fn()
	c.App.Broker.Unsubscribe(repoID, ch)
	close(ch)
	<-done
}

func (c *CLI) printEvent(evt events.SSEEvent) {
	switch evt.Type {
	case events.EventError:
		msg := evt.Message
		if msg == "" {
			msg = evt.Error
		}
		fmt.Fprintf(c.Stderr, "ERROR [%s]: %s\n", evt.Timestamp, msg)
	case events.EventLog:
		fmt.Fprintf(c.Stdout, "[%s] %s\n", evt.Timestamp, evt.Message)
	case events.EventProgress:
		if evt.Percent > 0 {
			fmt.Fprintf(c.Stdout, "  %s (%d%%)\n", evt.Step, evt.Percent)
		} else if evt.Step != "" {
			fmt.Fprintf(c.Stdout, "  %s\n", evt.Step)
		}
	case events.EventVersion:
		fmt.Fprintf(c.Stdout, "  versión: %s → %s\n", evt.Current, evt.Latest)
	case events.EventAppOutput:
		fmt.Fprintln(c.Stdout, evt.Message)
	default:
		// status/service_run/update/system: the command prints the
		// final state itself from the store.
	}
}

func (c *CLI) cmdList() int {
	repos := c.App.Store.List()
	if len(repos) == 0 {
		fmt.Fprintln(c.Stdout, "Sin repos. Añade uno con: ap-manager add owner/repo")
		return 0
	}
	w := tabwriter.NewWriter(c.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tAPP\tVERSIÓN\tÚLTIMA\tESTADO\tINSTALADO\tCORRIENDO")
	for _, r := range repos {
		installed, running := "no", "no"
		if r.Installed {
			installed = "sí"
		}
		if c.App.RepoRunning(r.ID) {
			running = "sí"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.AppName, emptyDash(r.CurrentVersion), emptyDash(r.LatestVersion), r.Status, installed, running)
	}
	w.Flush()
	return 0
}

func emptyDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// parseFlags parses interspersed flags and positionals (flags may appear
// before or after positionals, unlike the stdlib flag default).
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
	return positional, nil
}

func (c *CLI) cmdAdd(args []string) int {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	fs.SetOutput(c.Stderr)
	fs.Usage = func() {}
	appName := fs.String("app-name", "", "nombre del binario")
	asset := fs.String("asset", "", "patrón de asset")
	customCmd := fs.String("custom-command", "", "comando de arranque")
	installPath := fs.String("install-path", "", "directorio de instalación")
	platOS := fs.String("platform-os", "", "OS de plataforma")
	platArch := fs.String("platform-arch", "", "arquitectura de plataforma")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return 2
	}

	var owner, name string
	switch len(positional) {
	case 1:
		parts := strings.SplitN(positional[0], "/", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return c.usageErr("add espera <owner/repo> o <owner> <repo>")
		}
		owner, name = parts[0], parts[1]
	case 2:
		owner, name = positional[0], positional[1]
	default:
		return c.usageErr("add espera <owner/repo> o <owner> <repo>")
	}

	repo, err := c.App.AddRepo(app.AddRepoInput{
		Owner: owner, Name: name, AppName: *appName, Asset: *asset,
		CustomCommand: *customCmd, InstallPath: *installPath,
		PlatformOS: *platOS, PlatformArch: *platArch,
	})
	if err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.Stdout, "✅ Repo añadido: %s (app: %s)\n", repo.ID, repo.AppName)
	return 0
}

func (c *CLI) cmdRemove(args []string) int {
	if len(args) != 1 {
		return c.usageErr("remove espera exactamente un <id>")
	}
	if err := c.App.RemoveRepo(args[0]); err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.Stdout, "✅ Repo eliminado: %s\n", args[0])
	return 0
}

func (c *CLI) cmdEdit(args []string) int {
	fs := flag.NewFlagSet("edit", flag.ContinueOnError)
	fs.SetOutput(c.Stderr)
	fs.Usage = func() {}
	owner := fs.String("owner", "", "owner")
	name := fs.String("name", "", "nombre del repo")
	appName := fs.String("app-name", "", "nombre del binario")
	asset := fs.String("asset", "", "patrón de asset")
	customCmd := fs.String("custom-command", "", "comando de arranque")
	installPath := fs.String("install-path", "", "directorio de instalación")
	platOS := fs.String("platform-os", "", "OS de plataforma")
	platArch := fs.String("platform-arch", "", "arquitectura de plataforma")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return 2
	}
	if len(positional) != 1 {
		return c.usageErr("edit espera exactamente un <id>")
	}

	var in app.EditRepoInput
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "owner":
			in.Owner = owner
		case "name":
			in.Name = name
		case "app-name":
			in.AppName = appName
		case "asset":
			in.Asset = asset
		case "custom-command":
			in.CustomCommand = customCmd
		case "install-path":
			in.InstallPath = installPath
		case "platform-os":
			in.PlatformOS = platOS
		case "platform-arch":
			in.PlatformArch = platArch
		}
	})

	updated, err := c.App.EditRepo(positional[0], in)
	if err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.Stdout, "✅ Repo actualizado: %s\n", updated.ID)
	return 0
}

func (c *CLI) cmdCheck(args []string) int {
	if len(args) > 1 {
		return c.usageErr("check espera como máximo un <id>")
	}
	ids := []string{}
	if len(args) == 1 {
		ids = append(ids, args[0])
	} else {
		for _, r := range c.App.Store.List() {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		fmt.Fprintln(c.Stdout, "Sin repos. Añade uno con: ap-manager add owner/repo")
		return 0
	}

	failed := false
	for _, id := range ids {
		var repo storage.Repository
		var err error
		c.runWithEvents(id, func() { repo, err = c.App.CheckRepo(id) })
		if err != nil {
			fmt.Fprintf(c.Stderr, "Error: %v\n", err)
			failed = true
			continue
		}
		mark := "✓"
		if repo.Status == storage.StatusFailed {
			mark = "✗"
			failed = true
		}
		fmt.Fprintf(c.Stdout, "%s %s: %s → %s\n", mark, id, emptyDash(repo.CurrentVersion), emptyDash(repo.LatestVersion))
	}
	if failed {
		return 1
	}
	return 0
}

func (c *CLI) cmdUpdate(args []string) int {
	if len(args) != 1 {
		return c.usageErr("update espera exactamente un <id>")
	}
	id := args[0]
	repo, ok := c.App.Repo(id)
	if !ok {
		return c.fail(fmt.Errorf("repositorio no encontrado: %s (usa `ap-manager list` para ver los IDs)", id))
	}
	if c.App.IsSelfRepo(&repo) {
		return c.cmdSelfUpdate()
	}

	var final storage.Repository
	var err error
	c.runWithEvents(id, func() { final, _, err = c.App.UpdateRepo(id, false) })
	if err != nil {
		return c.fail(err)
	}
	if final.Status == storage.StatusFailed {
		return c.fail(fmt.Errorf("%s", final.Error))
	}
	fmt.Fprintf(c.Stdout, "✅ %s actualizado a %s\n", id, final.CurrentVersion)
	return 0
}

func (c *CLI) cmdInstall(args []string) int {
	if len(args) != 1 {
		return c.usageErr("install espera exactamente un <id>")
	}
	id := args[0]

	var final storage.Repository
	var status string
	var err error
	c.runWithEvents(id, func() { final, status, err = c.App.InstallRepo(id, false) })
	if err != nil {
		return c.fail(err)
	}
	if status == "already_installed" {
		fmt.Fprintf(c.Stdout, "ℹ️ %s ya está instalado\n", id)
		return 0
	}
	if final.Status == storage.StatusFailed {
		return c.fail(fmt.Errorf("%s", final.Error))
	}
	fmt.Fprintf(c.Stdout, "✅ %s instalado (%s)\n", id, emptyDash(final.CurrentVersion))
	return 0
}

func (c *CLI) cmdStart(args []string) int {
	if len(args) != 1 {
		return c.usageErr("start espera exactamente un <id>")
	}
	pid, already, err := c.App.StartRepo(args[0])
	if err != nil {
		return c.fail(err)
	}
	repo, _ := c.App.Repo(args[0])
	if already {
		fmt.Fprintf(c.Stdout, "ℹ️ %s ya está en ejecución (PID %d)\n", repo.AppName, pid)
		return 0
	}
	fmt.Fprintf(c.Stdout, "✅ %s iniciado (PID %d)\n", repo.AppName, pid)
	return 0
}

func (c *CLI) cmdStop(args []string) int {
	if len(args) != 1 {
		return c.usageErr("stop espera exactamente un <id>")
	}
	stopped, err := c.App.StopRepo(args[0])
	if err != nil {
		return c.fail(err)
	}
	repo, _ := c.App.Repo(args[0])
	if stopped {
		fmt.Fprintf(c.Stdout, "✅ %s detenido\n", repo.AppName)
	} else {
		fmt.Fprintf(c.Stdout, "ℹ️ %s no estaba en ejecución\n", repo.AppName)
	}
	return 0
}

func (c *CLI) cmdRestart(args []string) int {
	if len(args) != 1 {
		return c.usageErr("restart espera exactamente un <id>")
	}
	pid, err := c.App.RestartRepo(args[0])
	if err != nil {
		return c.fail(err)
	}
	repo, _ := c.App.Repo(args[0])
	fmt.Fprintf(c.Stdout, "✅ %s reiniciado (PID %d)\n", repo.AppName, pid)
	return 0
}

func (c *CLI) cmdStatus(args []string) int {
	if len(args) > 1 {
		return c.usageErr("status espera como máximo un <id>")
	}
	if len(args) == 1 {
		id := args[0]
		repo, ok := c.App.Repo(id)
		if !ok {
			return c.fail(fmt.Errorf("repositorio no encontrado: %s (usa `ap-manager list` para ver los IDs)", id))
		}
		state := "stopped"
		if c.App.RepoRunning(id) {
			state = "running"
		}
		fmt.Fprintf(c.Stdout, "%s: %s (PID %d)\n", id, state, repo.PID)
		return 0
	}
	w := tabwriter.NewWriter(c.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tESTADO\tPID")
	for _, r := range c.App.Store.List() {
		state := "stopped"
		if c.App.RepoRunning(r.ID) {
			state = "running"
		}
		fmt.Fprintf(w, "%s\t%s\t%d\n", r.ID, state, r.PID)
	}
	w.Flush()
	return 0
}

func (c *CLI) cmdShow(args []string) int {
	if len(args) != 1 {
		return c.usageErr("show espera exactamente un <id>")
	}
	id := args[0]
	repo, ok := c.App.Repo(id)
	if !ok {
		return c.fail(fmt.Errorf("repositorio no encontrado: %s (usa `ap-manager list` para ver los IDs)", id))
	}
	installed, running := "no", "no"
	if repo.Installed {
		installed = "sí"
	}
	if c.App.RepoRunning(id) {
		running = "sí"
	}
	fmt.Fprintf(c.Stdout, "ID:               %s\n", repo.ID)
	fmt.Fprintf(c.Stdout, "Owner:            %s\n", emptyDash(repo.Owner))
	fmt.Fprintf(c.Stdout, "Repo:             %s\n", emptyDash(repo.Name))
	fmt.Fprintf(c.Stdout, "Binario:          %s\n", emptyDash(repo.AppName))
	fmt.Fprintf(c.Stdout, "Asset:            %s\n", emptyDash(repo.AssetName))
	fmt.Fprintf(c.Stdout, "Comando:          %s\n", emptyDash(repo.CustomCommand))
	fmt.Fprintf(c.Stdout, "Ruta instalación: %s\n", emptyDash(repo.InstallPath))
	fmt.Fprintf(c.Stdout, "Plataforma:       %s/%s\n", emptyDash(repo.PlatformOS), emptyDash(repo.PlatformArch))
	fmt.Fprintf(c.Stdout, "Versión actual:   %s\n", emptyDash(repo.CurrentVersion))
	fmt.Fprintf(c.Stdout, "Última versión:   %s\n", emptyDash(repo.LatestVersion))
	fmt.Fprintf(c.Stdout, "Estado:           %s\n", repo.Status)
	fmt.Fprintf(c.Stdout, "Progreso:         %d%%\n", repo.Progress)
	fmt.Fprintf(c.Stdout, "Instalado:        %s\n", installed)
	fmt.Fprintf(c.Stdout, "Corriendo:        %s (PID %d)\n", running, repo.PID)
	fmt.Fprintf(c.Stdout, "Última revisión:  %s\n", emptyDash(repo.LastCheck))
	fmt.Fprintf(c.Stdout, "Última actualización: %s\n", emptyDash(repo.LastUpdate))
	fmt.Fprintf(c.Stdout, "Error:            %s\n", emptyDash(repo.Error))
	return 0
}

func (c *CLI) cmdLog(args []string) int {
	fs := flag.NewFlagSet("log", flag.ContinueOnError)
	fs.SetOutput(c.Stderr)
	fs.Usage = func() {}
	lines := fs.Int("lines", 200, "últimas N líneas")
	clear := fs.Bool("clear", false, "limpiar el log")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return 2
	}
	if len(positional) != 1 {
		return c.usageErr("log espera exactamente un <id>")
	}
	id := positional[0]

	if *clear {
		if err := c.App.ClearRepoLog(id); err != nil {
			return c.fail(err)
		}
		fmt.Fprintf(c.Stdout, "✅ Log limpiado: %s\n", id)
		return 0
	}
	out, err := c.App.RepoLog(id, *lines)
	if err != nil {
		return c.fail(err)
	}
	if out == "" {
		fmt.Fprintln(c.Stdout, "(sin salida capturada todavía)")
		return 0
	}
	fmt.Fprintln(c.Stdout, out)
	return 0
}

func (c *CLI) cmdService(args []string) int {
	if len(args) == 0 {
		return c.usageErr("service espera un subcomando: install, uninstall o status")
	}
	switch args[0] {
	case "install":
		return c.cmdServiceInstall(args[1:])
	case "uninstall":
		msg, err := service.Uninstall()
		if err != nil {
			return c.fail(err)
		}
		fmt.Fprintln(c.Stdout, "✅ "+msg)
		return 0
	case "status":
		msg, err := service.Status()
		if err != nil {
			return c.fail(err)
		}
		fmt.Fprintln(c.Stdout, msg)
		return 0
	default:
		return c.usageErr("service espera un subcomando: install, uninstall o status")
	}
}

func (c *CLI) cmdServiceInstall(args []string) int {
	fs := flag.NewFlagSet("service install", flag.ContinueOnError)
	fs.SetOutput(c.Stderr)
	fs.Usage = func() {}
	addr := fs.String("addr", "127.0.0.1:8080", "dirección de escucha HTTP (host:puerto)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		return c.usageErr("service install no acepta argumentos posicionales")
	}

	exePath, err := os.Executable()
	if err != nil {
		return c.fail(err)
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	// Capture the repos file as an absolute path so the service (whose
	// working directory differs) shares the same state file as the CLI.
	reposFile := os.Getenv("REPOS_FILE")
	if reposFile == "" {
		reposFile = "repos.yaml"
	}
	if abs, err := filepath.Abs(reposFile); err == nil {
		reposFile = abs
	}

	msg, err := service.Install(service.Options{
		Addr:        *addr,
		Token:       os.Getenv("AP_MANAGER_MCP_TOKEN"),
		GitHubToken: os.Getenv("GITHUB_TOKEN"),
		ReposFile:   reposFile,
		ExePath:     exePath,
	})
	if err != nil {
		return c.fail(err)
	}
	fmt.Fprintln(c.Stdout, "✅ "+msg)
	return 0
}

func (c *CLI) cmdSelf(args []string) int {
	if len(args) != 1 {
		return c.usageErr("self espera un subcomando: check, update o info")
	}
	switch args[0] {
	case "check":
		res, err := c.App.Self.Check()
		if err != nil {
			return c.fail(err)
		}
		fmt.Fprintf(c.Stdout, "Versión actual: %s\n", res.Current)
		fmt.Fprintf(c.Stdout, "Última versión: %s\n", res.Latest)
		if res.HasUpdate {
			fmt.Fprintln(c.Stdout, "Estado: hay actualización disponible")
		} else {
			fmt.Fprintf(c.Stdout, "Estado: sin actualización (%s)\n", res.Reason)
		}
		fmt.Fprintf(c.Stdout, "Release: %s\n", res.ReleaseURL)
		return 0
	case "info":
		info := c.App.SelfInfo()
		fmt.Fprintf(c.Stdout, "Versión: %s\n", info.Version)
		fmt.Fprintf(c.Stdout, "Plataforma: %s/%s\n", info.OS, info.Arch)
		fmt.Fprintf(c.Stdout, "PID: %d\n", info.PID)
		fmt.Fprintf(c.Stdout, "Binario: %s\n", info.Binary)
		fmt.Fprintf(c.Stdout, "Repo: %s\n", info.Repo)
		return 0
	case "update":
		return c.cmdSelfUpdate()
	default:
		return c.usageErr("self espera un subcomando: check, update o info")
	}
}

func (c *CLI) cmdSelfUpdate() int {
	var res selfupdate.UpdateResult
	var err error
	c.runWithEvents(app.SelfRepoID, func() { res, err = c.App.Self.Update() })
	if err != nil {
		return c.fail(err)
	}
	if res.Status == "no_update" {
		fmt.Fprintf(c.Stdout, "ℹ️ Sin actualización: %s (actual %s, latest %s)\n", res.Reason, res.Current, res.Latest)
		return 0
	}
	fmt.Fprintf(c.Stdout, "🔄 Auto-actualización a %s iniciada (modo %s). Log: %s\n", res.NewVersion, res.Mode, res.Log)
	return 0
}
