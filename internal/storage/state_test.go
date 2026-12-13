package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStoreAddSaveRemoveRoundTrip verifies that Add, Save (after Update) and
// Remove are all visible when a fresh Store is loaded from disk.
func TestStoreAddSaveRemoveRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")

	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}

	// Add persists immediately.
	if err := s.Add(Repository{ID: "a/b", AppName: "app", Status: StatusIdle}); err != nil {
		t.Fatal(err)
	}
	// Update mutates memory; Save persists it.
	s.Update("a/b", func(r *Repository) {
		r.Status = StatusFailed
		r.Error = "boom"
	})
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}

	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatalf("reload after add/save: %v", err)
	}
	repos := reloaded.List()
	if len(repos) != 1 {
		t.Fatalf("len(repos) = %d, want 1", len(repos))
	}
	if repos[0].ID != "a/b" || repos[0].Status != StatusFailed || repos[0].Error != "boom" {
		t.Errorf("unexpected reloaded repo: %+v", repos[0])
	}

	// Remove persists.
	if err := reloaded.Remove("a/b"); err != nil {
		t.Fatal(err)
	}
	reloaded2, err := NewStore(path)
	if err != nil {
		t.Fatalf("reload after remove: %v", err)
	}
	if got := len(reloaded2.List()); got != 0 {
		t.Errorf("len(repos) after remove = %d, want 0", got)
	}
}

// TestStoreRepeatedSavesRemainParseable saves many times and verifies the
// file stays a valid, current JSON document.
func TestStoreRepeatedSavesRemainParseable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")

	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Add(Repository{ID: "a/b", AppName: "app"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		s.Update("a/b", func(r *Repository) { r.Progress = i })
		if err := s.Save(); err != nil {
			t.Fatalf("save %d: %v", i, err)
		}
	}

	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatalf("file not parseable after repeated saves: %v", err)
	}
	repo := reloaded.Find("a/b")
	if repo == nil {
		t.Fatal("repo missing after reload")
	}
	if repo.Progress != 49 {
		t.Errorf("Progress = %d, want 49", repo.Progress)
	}
}

// TestAtomicSaveLeavesNoTempFiles verifies the atomic write does not leave
// temp files behind after successful saves.
func TestAtomicSaveLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if err := s.Add(Repository{ID: string(rune('a' + i)), AppName: "app"}); err != nil {
			t.Fatal(err)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Errorf("leftover temp file: %s", e.Name())
		}
	}
	if len(entries) != 1 || entries[0].Name() != "state.json" {
		t.Errorf("expected only state.json in dir, got %d entries", len(entries))
	}
}

// TestStoreYAMLSaveLoadRoundTrip verifies YAML persistence: the file is a
// "repos:" mapping and a fresh Store reloads the same repos.
func TestStoreYAMLSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repos.yaml")

	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Add(Repository{ID: "a/b", Owner: "a", Name: "b", AppName: "app", Status: StatusIdle}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "repos:") || strings.Contains(string(data), "{") {
		t.Errorf("expected YAML mapping, got:\n%s", data)
	}

	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	repo := reloaded.Find("a/b")
	if repo == nil || repo.AppName != "app" {
		t.Fatalf("unexpected reloaded repo: %+v", repo)
	}
}

// TestStoreYAMLHeaderOnEveryWrite verifies the guide header is prepended
// on every YAML write (exactly once) and that reload ignores it.
func TestStoreYAMLHeaderOnEveryWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repos.yaml")

	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Add(Repository{ID: "a/b", Owner: "a", Name: "b", AppName: "app"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.HasPrefix(text, "#") || !strings.Contains(text, "AP Manager — repos registrados") {
		t.Fatalf("missing YAML guide header:\n%s", text)
	}
	for _, field := range []string{"app_name", "asset_name", "custom_command", "install_path", "platform_os", "platform_arch", "current_version", "last_check"} {
		if !strings.Contains(text, field) {
			t.Errorf("header missing field %q", field)
		}
	}
	if n := strings.Count(text, "AP Manager — repos registrados"); n != 1 {
		t.Errorf("header occurrences = %d, want 1", n)
	}

	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Find("a/b") == nil {
		t.Fatal("repo lost after reload with header")
	}
}

// TestStoreLoadsManualYAML verifies a hand-written repos.yaml (comments, no
// explicit id) loads with the ID derived from owner/name.
func TestStoreLoadsManualYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repos.yaml")
	manual := `# mis repos
repos:
  - owner: mfloresz
    name: yara
    app_name: yara
  - owner: projectdiscovery
    name: httpx
    app_name: httpx
    custom_command: "-silent"
`
	if err := os.WriteFile(path, []byte(manual), 0644); err != nil {
		t.Fatal(err)
	}

	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	repo := s.Find("mfloresz/yara")
	if repo == nil {
		t.Fatalf("derived ID mfloresz/yara not found in %+v", s.List())
	}
	if repo.Status != StatusIdle {
		t.Errorf("Status = %q, want %q", repo.Status, StatusIdle)
	}
	if got := s.Find("projectdiscovery/httpx"); got == nil || got.CustomCommand != "-silent" {
		t.Errorf("unexpected httpx repo: %+v", got)
	}
}

// TestStoreLoadsBareListYAML verifies a top-level YAML list (no "repos:"
// key) is accepted for hand-written files.
func TestStoreLoadsBareListYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repos.yaml")
	manual := "- owner: a\n  name: b\n  app_name: app\n"
	if err := os.WriteFile(path, []byte(manual), 0644); err != nil {
		t.Fatal(err)
	}

	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Find("a/b") == nil {
		t.Fatalf("bare-list repo not loaded: %+v", s.List())
	}
}

// TestStoreMigratesLegacyJSON verifies a YAML target that does not exist yet
// inherits a sibling repos.json, and the next Save writes YAML.
func TestStoreMigratesLegacyJSON(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "repos.json")
	if err := os.WriteFile(legacy, []byte(`[{"id":"a/b","owner":"a","name":"b","app_name":"app","status":"idle"}]`), 0644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "repos.yaml")

	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Find("a/b") == nil {
		t.Fatalf("legacy repo not migrated: %+v", s.List())
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "repos:") {
		t.Errorf("expected migrated YAML, got:\n%s", data)
	}
}

// TestSaveFailureDoesNotCreatePartialTarget verifies that a failed atomic
// write (unwritable/non-existent directory) neither creates the target nor
// leaves a temp file behind.
func TestSaveFailureDoesNotCreatePartialTarget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "state.json") // parent missing

	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err == nil {
		t.Fatal("expected Save to fail for a missing parent directory")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("no partial target expected, stat err = %v", err)
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err == nil && len(entries) != 0 {
		t.Errorf("expected no files in the missing-parent dir, got %d", len(entries))
	}
}
