// Package storage manages persistent application state.
package storage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// Status represents the current update status of a repo.
type Status string

const (
	StatusIdle        Status = "idle"
	StatusChecking    Status = "checking"
	StatusDownloading Status = "downloading"
	StatusStopping    Status = "stopping"
	StatusReplacing   Status = "replacing"
	StatusStarting    Status = "starting"
	StatusVerifying   Status = "verifying"
	StatusCompleted   Status = "completed"
	StatusFailed      Status = "failed"
)

// Repository represents a tracked repo/app pair with full state.
// The yaml tags mirror the json ones: the on-disk format is YAML when the
// state file ends in .yaml/.yml (hand-editable repos.yaml) and JSON
// otherwise (legacy repos.json, kept readable for migration/tests).
type Repository struct {
	ID             string `json:"id" yaml:"id"`
	Owner          string `json:"owner" yaml:"owner"`
	Name           string `json:"name" yaml:"name"`
	AppName        string `json:"app_name" yaml:"app_name"`
	CurrentVersion string `json:"current_version" yaml:"current_version"`
	LatestVersion  string `json:"latest_version" yaml:"latest_version"`
	AssetName      string `json:"asset_name,omitempty" yaml:"asset_name,omitempty"`
	PlatformOS     string `json:"platform_os,omitempty" yaml:"platform_os,omitempty"`
	PlatformArch   string `json:"platform_arch,omitempty" yaml:"platform_arch,omitempty"`
	PID            int    `json:"pid,omitempty" yaml:"pid,omitempty"`
	Status         Status `json:"status" yaml:"status"`
	LastCheck      string `json:"last_check,omitempty" yaml:"last_check,omitempty"`
	LastUpdate     string `json:"last_update,omitempty" yaml:"last_update,omitempty"`
	Progress       int    `json:"progress,omitempty" yaml:"progress,omitempty"`
	Error          string `json:"error,omitempty" yaml:"error,omitempty"`
	Installed      bool   `json:"installed" yaml:"installed"`
	InstallPath    string `json:"install_path,omitempty" yaml:"install_path,omitempty"`
	CustomCommand  string `json:"custom_command,omitempty" yaml:"custom_command,omitempty"`
}

// yamlFile is the on-disk YAML shape: a top-level "repos" list. A bare
// top-level list is also accepted on load (see load) so hand-written files
// stay forgiving.
type yamlFile struct {
	Repos []Repository `yaml:"repos"`
}

// yamlHeader precedes every YAML state file write. The file is rewritten
// wholesale on each save, so a header written only at creation would vanish
// on the first mutation; prepending it on every write keeps the guide
// permanently at the top. (Comments elsewhere in hand-edited files are not
// preserved across saves.)
const yamlHeader = `# ─────────────────────────────────────────────────────────────────────
# AP Manager — repos registrados
#
# Edita este archivo a mano o usa los comandos:
#   ap-manager add <owner/repo> [--app-name <bin>] [--asset <patrón>]
#                               [--custom-command <cmd>] [--install-path <ruta>]
#                               [--platform-os <os>] [--platform-arch <arch>]
#   ap-manager list | show <id> | check [id] | update <id> | install <id>
#   ap-manager start|stop|restart <id> | log <id> | status [id]
#
# Campos por repo:
#   owner            Owner de GitHub (obligatorio)
#   name             Nombre del repo (obligatorio)
#   app_name         Nombre del binario (defecto: name)
#   asset_name       Asset a descargar (defecto: <app>-<os>-<arch>) (opcional)
#   custom_command   Comando/args para arrancar la app (opcional; soporta $VAR)
#   install_path     Ruta de instalación (opcional)
#   platform_os      OS destino: linux, darwin, android, windows (opcional)
#   platform_arch    Arquitectura destino: amd64, arm64, arm (opcional)
#
# Los siguientes campos los actualiza ap-manager automáticamente:
#   id               owner/name en minúsculas (se deriva si se omite)
#   current_version  Versión instalada detectada
#   latest_version   Última versión vista en GitHub
#   status           idle, checking, downloading, ..., failed
#   installed        Si el binario está instalado
#   pid, progress    PID y progreso del último update
#   last_check       Última revisión (RFC3339)
#   last_update      Última actualización (RFC3339)
#   error            Último error (si hubo)
#
# Ejemplo:
# repos:
#   - owner: mfloresz
#     name: yara
#     app_name: yara
#     asset_name: yara-linux-amd64
#     custom_command: "-silent"
#     install_path: /home/yo/bin
#     platform_os: linux
#     platform_arch: amd64
# ─────────────────────────────────────────────────────────────────────
`

// isYAMLPath reports whether path names a YAML state file.
func isYAMLPath(path string) bool {
	lower := strings.ToLower(path)
	return strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".yml")
}

// Store manages persistent state.
type Store struct {
	mu       sync.Mutex
	filePath string
	Repos    []Repository `json:"repos"`
}

// NewStore creates or loads a Store from a file.
func NewStore(filePath string) (*Store, error) {
	s := &Store{filePath: filePath}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) load() error {
	data, err := os.ReadFile(s.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			// Migration fallback: a YAML target that does not exist yet
			// inherits a legacy repos.json sitting next to it. The next
			// Save writes YAML; the JSON file is left untouched.
			if isYAMLPath(s.filePath) {
				legacy := filepath.Join(filepath.Dir(s.filePath), "repos.json")
				if ldata, lerr := os.ReadFile(legacy); lerr == nil {
					if jerr := json.Unmarshal(ldata, &s.Repos); jerr == nil {
						s.normalize()
						return nil
					}
				}
			}
			s.Repos = []Repository{}
			return nil
		}
		return fmt.Errorf("leyendo %s: %w", s.filePath, err)
	}
	if isYAMLPath(s.filePath) {
		var f yamlFile
		if err := yaml.Unmarshal(data, &f); err != nil {
			// Forgiving fallback for hand-written files: a bare top-level
			// list without the "repos:" key.
			var bare []Repository
			if berr := yaml.Unmarshal(data, &bare); berr != nil {
				return fmt.Errorf("parseando %s: %w", s.filePath, err)
			}
			f.Repos = bare
		}
		s.Repos = f.Repos
	} else if err := json.Unmarshal(data, &s.Repos); err != nil {
		return fmt.Errorf("parseando %s: %w", s.filePath, err)
	}
	s.normalize()
	return nil
}

// normalize ensures every repo has an ID and a status. The ID is derived
// from owner/name when omitted (the common hand-written YAML case).
func (s *Store) normalize() {
	for i := range s.Repos {
		if s.Repos[i].ID == "" {
			if s.Repos[i].Owner != "" && s.Repos[i].Name != "" {
				s.Repos[i].ID = strings.ToLower(s.Repos[i].Owner + "/" + s.Repos[i].Name)
			} else {
				s.Repos[i].ID = fmt.Sprintf("repo-%d", i)
			}
		}
		if s.Repos[i].Status == "" {
			s.Repos[i].Status = StatusIdle
		}
	}
	if s.Repos == nil {
		s.Repos = []Repository{}
	}
}

// Save persists the current state to disk atomically.
func (s *Store) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeLocked()
}

// Find returns a pointer to a repo by ID (under lock).
func (s *Store) Find(id string) *Repository {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.Repos {
		if s.Repos[i].ID == id {
			return &s.Repos[i]
		}
	}
	return nil
}

// Update applies a mutator function to a repo under lock.
func (s *Store) Update(id string, fn func(r *Repository)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.Repos {
		if s.Repos[i].ID == id {
			fn(&s.Repos[i])
			return
		}
	}
}

// List returns a copy of all repos.
func (s *Store) List() []Repository {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]Repository, len(s.Repos))
	copy(cp, s.Repos)
	return cp
}

// Add inserts a new repo and saves.
func (s *Store) Add(repo Repository) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Repos = append(s.Repos, repo)
	return s.writeLocked()
}

// Remove deletes a repo by ID and saves.
func (s *Store) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, r := range s.Repos {
		if r.ID == id {
			s.Repos = append(s.Repos[:i], s.Repos[i+1:]...)
			return s.writeLocked()
		}
	}
	return fmt.Errorf("repositorio %s no encontrado", id)
}

// writeLocked marshals and atomically persists s.Repos to disk. The caller
// must hold s.mu. YAML paths (.yaml/.yml) are written as a "repos:" mapping
// (hand-editable); other paths keep the legacy top-level JSON array.
func (s *Store) writeLocked() error {
	var data []byte
	var err error
	if isYAMLPath(s.filePath) {
		var buf bytes.Buffer
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(yamlFile{Repos: s.Repos}); err != nil {
			return err
		}
		if err := enc.Close(); err != nil {
			return err
		}
		data = append([]byte(yamlHeader), buf.Bytes()...)
	} else {
		data, err = json.MarshalIndent(s.Repos, "", "  ")
		if err != nil {
			return err
		}
	}
	return atomicWriteFile(s.filePath, data, 0644)
}

// atomicWriteFile writes data to path atomically: the bytes go to a temp
// file in the same directory, are flushed and closed, then the temp file is
// renamed over the target, so an interruption never leaves a partially
// written target file. The temp file is removed on any failure.
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".ap-manager-state-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// AllRepos returns a direct pointer to the repos slice (caller must hold lock).
// For internal use by non-locking callers who already hold the lock.
func (s *Store) AllRepos() []Repository {
	return s.Repos
}

// Lock/Unlock for external iteration.
func (s *Store) Lock()   { s.mu.Lock() }
func (s *Store) Unlock() { s.mu.Unlock() }

// Helper to format time.
func Now() string {
	return time.Now().Format(time.RFC3339)
}
