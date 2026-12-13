package app

import (
	"path/filepath"
	"strings"
	"testing"
)

func newTestApp(t *testing.T) *App {
	t.Helper()
	a, err := New("v9.9.9", filepath.Join(t.TempDir(), "repos.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestNewAddsSelfRepo(t *testing.T) {
	a := newTestApp(t)
	if !a.SelfRepoAdded {
		t.Fatal("expected SelfRepoAdded on a fresh store")
	}
	repo, ok := a.Repo(SelfRepoID)
	if !ok || repo.AppName != "ap-manager" || repo.CurrentVersion != "v9.9.9" {
		t.Fatalf("unexpected self repo: %+v ok=%v", repo, ok)
	}
}

func TestNewPidDirNextToReposFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sub")
	a, err := New("v1", filepath.Join(dir, "repos.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if a.ProcMan.PidDir != dir {
		t.Fatalf("PidDir = %q, want %q (next to repos.yaml, not CWD)", a.ProcMan.PidDir, dir)
	}
}

func TestAddRepoDefaultsAndDuplicate(t *testing.T) {
	a := newTestApp(t)

	repo, err := a.AddRepo(AddRepoInput{Owner: "Owner", Name: "Thing"})
	if err != nil {
		t.Fatal(err)
	}
	if repo.ID != "owner/thing" || repo.AppName != "Thing" {
		t.Fatalf("unexpected repo: %+v", repo)
	}
	if _, err := a.AddRepo(AddRepoInput{Owner: "owner", Name: "thing"}); err == nil || !strings.Contains(err.Error(), "ya existe") {
		t.Fatalf("expected duplicate error, got %v", err)
	}
	if _, err := a.AddRepo(AddRepoInput{Owner: "only-owner"}); err == nil {
		t.Fatal("expected validation error for missing name")
	}
}

func TestEditRepoRenameConflict(t *testing.T) {
	a := newTestApp(t)
	if _, err := a.AddRepo(AddRepoInput{Owner: "a", Name: "one"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.AddRepo(AddRepoInput{Owner: "a", Name: "two"}); err != nil {
		t.Fatal(err)
	}

	newName := "two"
	if _, err := a.EditRepo("a/one", EditRepoInput{Name: &newName}); err == nil || !strings.Contains(err.Error(), "ya existe") {
		t.Fatalf("expected conflict error, got %v", err)
	}

	renamed := "uno"
	updated, err := a.EditRepo("a/one", EditRepoInput{Name: &renamed})
	if err != nil {
		t.Fatal(err)
	}
	if updated.ID != "a/uno" {
		t.Fatalf("ID = %q, want a/uno", updated.ID)
	}
	if _, ok := a.Repo("a/one"); ok {
		t.Fatal("old ID should be gone after rename")
	}
}

func TestRemoveRepoNotFound(t *testing.T) {
	a := newTestApp(t)
	if err := a.RemoveRepo("nope/nope"); err == nil || !strings.Contains(err.Error(), "no encontrado") {
		t.Fatalf("expected not-found error, got %v", err)
	}
}
