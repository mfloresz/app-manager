// Package app wires the shared core (storage, GitHub client, process
// manager, update pipeline, self-updater) and exposes transport-independent
// operations used by both the CLI and the MCP server. There is no HTTP
// server anymore: state lives in repos.yaml (see internal/storage) and
// long-running operations either block the caller (CLI) or run in a
// goroutine whose progress is observable through the repo state (MCP).
package app

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"ap-manager/internal/events"
	"ap-manager/internal/github"
	"ap-manager/internal/process"
	"ap-manager/internal/selfupdate"
	"ap-manager/internal/storage"
	"ap-manager/internal/updater"
)

// SelfRepoID is the auto-registered ap-manager repo (itself).
const SelfRepoID = "mfloresz/app-manager"

// App holds the wired core services.
type App struct {
	Store    *storage.Store
	Broker   *events.Broker
	GitHub   *github.Client
	ProcMan  *process.Manager
	Pipeline *updater.Pipeline
	Self     *selfupdate.Updater

	Version string
	OS      string
	Arch    string

	// SelfRepoAdded reports whether New inserted the ap-manager auto-repo.
	SelfRepoAdded bool
}

// New loads state from reposFile (YAML by default; see storage) and wires
// all services. It also ensures the ap-manager auto-repo exists, mirroring
// the old server startup.
func New(version, reposFile string) (*App, error) {
	store, err := storage.NewStore(reposFile)
	if err != nil {
		return nil, err
	}

	broker := events.NewBroker()
	ghClient := github.NewClient()
	// PID/log files live next to the repos file, not in the process CWD:
	// the CWD differs by launch method (CLI shell, systemd unit, runsv
	// service dir), which would make managed apps appear stopped.
	absReposFile, err := filepath.Abs(reposFile)
	if err != nil {
		absReposFile = reposFile
	}
	procMan := process.NewManager(filepath.Dir(absReposFile))

	platOS, platArch := runtime.GOOS, runtime.GOARCH
	if os.Getenv("PREFIX") != "" {
		platOS = "android" // Termux
	}

	a := &App{
		Store:   store,
		Broker:  broker,
		GitHub:  ghClient,
		ProcMan: procMan,
		Version: version,
		OS:      platOS,
		Arch:    platArch,
		Pipeline: &updater.Pipeline{
			Broker:  broker,
			Store:   store,
			ProcMan: procMan,
			GitHub:  ghClient,
			OS:      platOS,
			Arch:    platArch,
		},
		Self: &selfupdate.Updater{
			Store:   store,
			Broker:  broker,
			GitHub:  ghClient,
			Version: version,
			OS:      platOS,
			Arch:    platArch,
		},
	}
	a.ensureSelfRepo()
	_ = store.Save() // persist auto-repo / JSON→YAML migration (best effort)
	return a, nil
}

func (a *App) ensureSelfRepo() {
	if a.Store.Find(SelfRepoID) == nil {
		repo := storage.Repository{
			ID:             SelfRepoID,
			Owner:          "mfloresz",
			Name:           "app-manager",
			AppName:        "ap-manager",
			CurrentVersion: a.Version,
			PlatformOS:     a.OS,
			PlatformArch:   a.Arch,
			Installed:      true,
			Status:         storage.StatusIdle,
		}
		if err := a.Store.Add(repo); err == nil {
			a.SelfRepoAdded = true
		}
		return
	}
	a.Store.Update(SelfRepoID, func(r *storage.Repository) {
		r.CurrentVersion = a.Version
		r.PlatformOS = a.OS
		r.PlatformArch = a.Arch
	})
}

func repoNotFound(id string) error {
	return fmt.Errorf("repositorio no encontrado: %s (usa `ap-manager list` para ver los IDs)", id)
}

// Repo returns a copy of the repo with the given ID.
func (a *App) Repo(id string) (storage.Repository, bool) {
	for _, r := range a.Store.List() {
		if r.ID == id {
			return r, true
		}
	}
	return storage.Repository{}, false
}

// IsSelfRepo reports whether repo is ap-manager itself (matched by binary
// name, mirroring the old dashboard logic).
func (a *App) IsSelfRepo(repo *storage.Repository) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	exeName := filepath.Base(exe)
	return repo.AppName == exeName || repo.AppName == "ap-manager"
}

// AddRepoInput carries the fields needed to register a repo. AppName
// defaults to Name when empty.
type AddRepoInput struct {
	Owner         string
	Name          string
	AppName       string
	Asset         string
	CustomCommand string
	InstallPath   string
	PlatformOS    string
	PlatformArch  string
}

// AddRepo registers a new repo and persists it.
func (a *App) AddRepo(in AddRepoInput) (storage.Repository, error) {
	if in.Owner == "" || in.Name == "" {
		return storage.Repository{}, fmt.Errorf("faltan campos: owner y name (uso: ap-manager add owner/repo)")
	}
	if in.AppName == "" {
		in.AppName = in.Name
	}
	id := strings.ToLower(in.Owner + "/" + in.Name)
	if a.Store.Find(id) != nil {
		return storage.Repository{}, fmt.Errorf("el repositorio ya existe: %s", id)
	}
	repo := storage.Repository{
		ID:            id,
		Owner:         in.Owner,
		Name:          in.Name,
		AppName:       in.AppName,
		AssetName:     in.Asset,
		CustomCommand: in.CustomCommand,
		InstallPath:   in.InstallPath,
		PlatformOS:    in.PlatformOS,
		PlatformArch:  in.PlatformArch,
		Installed:     false,
		Status:        storage.StatusIdle,
	}
	if err := a.Store.Add(repo); err != nil {
		return storage.Repository{}, err
	}
	a.Broker.EmitLog("_system", fmt.Sprintf("Repositorio añadido: %s/%s (%s)", in.Owner, in.Name, in.AppName))
	return repo, nil
}

// RemoveRepo deletes a repo and its retained events.
func (a *App) RemoveRepo(id string) error {
	if a.Store.Find(id) == nil {
		return repoNotFound(id)
	}
	if err := a.Store.Remove(id); err != nil {
		return err
	}
	a.Broker.Clear(id)
	a.Broker.EmitLog("_system", fmt.Sprintf("Repositorio eliminado: %s", id))
	return nil
}

// EditRepoInput carries optional field updates; nil fields are untouched.
type EditRepoInput struct {
	Owner         *string
	Name          *string
	AppName       *string
	Asset         *string
	CustomCommand *string
	InstallPath   *string
	PlatformOS    *string
	PlatformArch  *string
}

// EditRepo updates configuration fields of a repo (owner/name changes
// recompute the ID, with conflict detection).
func (a *App) EditRepo(id string, in EditRepoInput) (storage.Repository, error) {
	old := a.Store.Find(id)
	if old == nil {
		return storage.Repository{}, repoNotFound(id)
	}
	newOwner, newName := old.Owner, old.Name
	if in.Owner != nil {
		newOwner = *in.Owner
	}
	if in.Name != nil {
		newName = *in.Name
	}
	newID := strings.ToLower(newOwner + "/" + newName)
	if newID != id && a.Store.Find(newID) != nil {
		return storage.Repository{}, fmt.Errorf("ya existe un repositorio con ese ID: %s", newID)
	}

	a.Store.Update(id, func(r *storage.Repository) {
		if in.Owner != nil {
			r.Owner = *in.Owner
		}
		if in.Name != nil {
			r.Name = *in.Name
		}
		if in.AppName != nil {
			r.AppName = *in.AppName
		}
		if in.Asset != nil {
			r.AssetName = *in.Asset
		}
		if in.CustomCommand != nil {
			r.CustomCommand = *in.CustomCommand
		}
		if in.InstallPath != nil {
			r.InstallPath = *in.InstallPath
		}
		if in.PlatformOS != nil {
			r.PlatformOS = *in.PlatformOS
		}
		if in.PlatformArch != nil {
			r.PlatformArch = *in.PlatformArch
		}
		if newID != id {
			r.ID = newID
		}
	})
	_ = a.Store.Save()
	a.Broker.EmitLog("_system", fmt.Sprintf("Repositorio actualizado: %s → %s", id, newID))

	if updated, ok := a.Repo(newID); ok {
		return updated, nil
	}
	updated, _ := a.Repo(id)
	return updated, nil
}

// CheckRepo synchronously checks the latest release for a repo and returns
// the refreshed copy.
func (a *App) CheckRepo(id string) (storage.Repository, error) {
	if a.Store.Find(id) == nil {
		return storage.Repository{}, repoNotFound(id)
	}
	a.Pipeline.CheckVersion(id)
	repo, _ := a.Repo(id)
	return repo, nil
}

// UpdateRepo updates a repo's binary. Self repos delegate to the
// self-updater (synchronous launch). With async=true the pipeline runs in a
// goroutine and the returned status is "updating" (progress is observable
// via the repo state); otherwise it blocks and the returned copy reflects
// the final state.
func (a *App) UpdateRepo(id string, async bool) (storage.Repository, string, error) {
	repo := a.Store.Find(id)
	if repo == nil {
		return storage.Repository{}, "", repoNotFound(id)
	}
	if a.IsSelfRepo(repo) {
		res, err := a.Self.Update()
		if err != nil {
			return storage.Repository{}, "", err
		}
		copyRepo, _ := a.Repo(id)
		return copyRepo, res.Status, nil
	}
	if async {
		go a.Pipeline.RunUpdate(id)
		copyRepo, _ := a.Repo(id)
		return copyRepo, "updating", nil
	}
	a.Pipeline.RunUpdate(id)
	copyRepo, _ := a.Repo(id)
	return copyRepo, "updated", nil
}

// InstallRepo performs a first-time install. Async semantics match
// UpdateRepo; an already-installed binary short-circuits synchronously.
func (a *App) InstallRepo(id string, async bool) (storage.Repository, string, error) {
	repo := a.Store.Find(id)
	if repo == nil {
		return storage.Repository{}, "", repoNotFound(id)
	}
	if repo.Installed {
		if _, err := process.ResolveAppBinary(repo.AppName, repo.InstallPath); err == nil {
			copyRepo, _ := a.Repo(id)
			return copyRepo, "already_installed", nil
		}
		a.Store.Update(id, func(r *storage.Repository) { r.Installed = false })
	}
	if async {
		go a.Pipeline.InstallApp(id)
		copyRepo, _ := a.Repo(id)
		return copyRepo, "installing", nil
	}
	a.Pipeline.InstallApp(id)
	copyRepo, _ := a.Repo(id)
	return copyRepo, "installed", nil
}

// StartRepo starts a repo's app (output captured to its log file). It
// returns the PID and whether the app was already running.
func (a *App) StartRepo(id string) (int, bool, error) {
	repo := a.Store.Find(id)
	if repo == nil {
		return 0, false, repoNotFound(id)
	}
	if a.ProcMan.IsRunning(id) {
		a.Broker.EmitLog(id, "ℹ️ "+repo.AppName+" ya está en ejecución")
		return repo.PID, true, nil
	}
	appPath, err := process.ResolveAppBinary(repo.AppName, repo.InstallPath)
	if err != nil {
		a.Store.Update(id, func(r *storage.Repository) { r.Installed = false })
		return 0, false, fmt.Errorf("binario no encontrado: %w", err)
	}
	args := process.SplitArgs(repo.CustomCommand)
	a.Broker.EmitLog(id, "▶️ Iniciando "+repo.AppName+" "+strings.Join(args, " ")+" ...")
	pid, err := a.ProcMan.Start(repo.AppName, id, appPath, args...)
	if err != nil {
		a.Broker.EmitError(id, "Error al iniciar: "+err.Error())
		return 0, false, err
	}
	a.Store.Update(id, func(r *storage.Repository) { r.PID = pid })

	time.Sleep(time.Second)
	if !a.ProcMan.IsRunning(id) {
		return pid, false, fmt.Errorf("%s no se inició correctamente (revisa `ap-manager log %s`)", repo.AppName, id)
	}
	a.Broker.EmitLog(id, "✅ "+repo.AppName+" iniciado (PID "+fmt.Sprint(pid)+")")
	a.Broker.Emit(events.NewServiceStatus(id, "running"))
	return pid, false, nil
}

// StopRepo stops a repo's app. It returns whether a process was stopped.
func (a *App) StopRepo(id string) (bool, error) {
	repo := a.Store.Find(id)
	if repo == nil {
		return false, repoNotFound(id)
	}
	a.Broker.EmitLog(id, "🛑 Deteniendo "+repo.AppName+" ...")
	stopped, err := a.ProcMan.Stop(id)
	if err != nil {
		a.Broker.EmitError(id, "Error al detener: "+err.Error())
		return false, err
	}
	if stopped {
		a.Broker.EmitLog(id, "✅ "+repo.AppName+" detenido")
	} else {
		a.Broker.EmitLog(id, "ℹ️ "+repo.AppName+" no estaba en ejecución")
	}
	a.Broker.Emit(events.NewServiceStatus(id, "stopped"))
	return stopped, nil
}

// RestartRepo stops and starts a repo's app.
func (a *App) RestartRepo(id string) (int, error) {
	repo := a.Store.Find(id)
	if repo == nil {
		return 0, repoNotFound(id)
	}
	a.Broker.EmitLog(id, "🔄 Reiniciando "+repo.AppName+" ...")
	_, _ = a.StopRepo(id)
	time.Sleep(time.Second)

	pid, _, err := a.StartRepo(id)
	return pid, err
}

// RepoRunning reports whether a repo's app process is running.
func (a *App) RepoRunning(id string) bool {
	return a.ProcMan.IsRunning(id)
}

// RepoLog returns the last maxLines lines of a repo app's captured output.
func (a *App) RepoLog(id string, maxLines int) (string, error) {
	if a.Store.Find(id) == nil {
		return "", repoNotFound(id)
	}
	return a.ProcMan.ReadLog(id, maxLines)
}

// ClearRepoLog truncates a repo app's captured output.
func (a *App) ClearRepoLog(id string) error {
	if a.Store.Find(id) == nil {
		return repoNotFound(id)
	}
	if err := os.Truncate(a.ProcMan.LogFile(id), 0); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// SelfInfo describes the running ap-manager binary.
type SelfInfo struct {
	Version string `json:"version"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
	PID     int    `json:"pid"`
	Binary  string `json:"binary"`
	Repo    string `json:"repo"`
}

// SelfInfo returns version/platform/binary info for ap-manager itself.
func (a *App) SelfInfo() SelfInfo {
	exePath, _ := os.Executable()
	return SelfInfo{
		Version: a.Version,
		OS:      a.OS,
		Arch:    a.Arch,
		PID:     os.Getpid(),
		Binary:  exePath,
		Repo:    SelfRepoID,
	}
}
