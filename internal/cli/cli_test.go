package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"ap-manager/internal/app"
)

func newTestCLI(t *testing.T) (*CLI, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	a, err := app.New("v9.9.9", filepath.Join(t.TempDir(), "repos.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	return New(a, &stdout, &stderr), &stdout, &stderr
}

func TestRunVersionAndHelp(t *testing.T) {
	c, stdout, _ := newTestCLI(t)

	if code := c.Run([]string{"--version"}); code != 0 || strings.TrimSpace(stdout.String()) != "v9.9.9" {
		t.Fatalf("--version: code=%d out=%q", code, stdout.String())
	}
	stdout.Reset()
	if code := c.Run([]string{"--help"}); code != 0 || !strings.Contains(stdout.String(), "update <id>") {
		t.Fatalf("--help: code=%d", code)
	}
	// The repos.yaml example in the help must list every field.
	for _, field := range []string{"asset_name", "custom_command", "install_path", "platform_os", "platform_arch", "current_version", "latest_version", "status", "installed", "pid", "progress", "last_check", "last_update", "error"} {
		if !strings.Contains(stdout.String(), field) {
			t.Fatalf("--help example missing field %q", field)
		}
	}
}

func TestRunUnknownCommand(t *testing.T) {
	c, _, stderr := newTestCLI(t)
	if code := c.Run([]string{"bogus"}); code != 2 || !strings.Contains(stderr.String(), "desconocido") {
		t.Fatalf("unknown: code=%d stderr=%q", code, stderr.String())
	}
}

func TestAddListRemoveFlow(t *testing.T) {
	c, stdout, stderr := newTestCLI(t)

	if code := c.Run([]string{"add", "mfloresz/yara", "--app-name", "yara"}); code != 0 {
		t.Fatalf("add: code=%d stderr=%q", code, stderr.String())
	}

	stdout.Reset()
	if code := c.Run([]string{"list"}); code != 0 || !strings.Contains(stdout.String(), "mfloresz/yara") {
		t.Fatalf("list: code=%d out=%q", code, stdout.String())
	}

	stdout.Reset()
	if code := c.Run([]string{"remove", "mfloresz/yara"}); code != 0 {
		t.Fatalf("remove: code=%d stderr=%q", code, stderr.String())
	}
	if code := c.Run([]string{"remove", "mfloresz/yara"}); code != 1 {
		t.Fatalf("remove again: code=%d, want 1", code)
	}
}

func TestShowCommand(t *testing.T) {
	c, stdout, stderr := newTestCLI(t)

	if code := c.Run([]string{"add", "mfloresz/yara", "--app-name", "yara", "--platform-os", "linux", "--platform-arch", "arm64", "--install-path", "/tmp/bin", "--custom-command", "-silent"}); code != 0 {
		t.Fatalf("add: code=%d stderr=%q", code, stderr.String())
	}
	stdout.Reset()
	if code := c.Run([]string{"show", "mfloresz/yara"}); code != 0 {
		t.Fatalf("show: code=%d stderr=%q", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"Binario:", "yara", "Plataforma:", "linux/arm64", "Ruta instalación:", "/tmp/bin", "Comando:", "-silent", "Estado:", "idle"} {
		if !strings.Contains(out, want) {
			t.Fatalf("show output missing %q:\n%s", want, out)
		}
	}
	if code := c.Run([]string{"show", "nope/nope"}); code != 1 {
		t.Fatalf("show missing repo: code=%d, want 1", code)
	}
}

func TestServiceUsageErrors(t *testing.T) {
	c, _, _ := newTestCLI(t)
	if code := c.Run([]string{"service"}); code != 2 {
		t.Fatalf("service without subcommand: code=%d, want 2", code)
	}
	if code := c.Run([]string{"service", "bogus"}); code != 2 {
		t.Fatalf("service bogus: code=%d, want 2", code)
	}
}

func TestAddUsageError(t *testing.T) {
	c, _, _ := newTestCLI(t)
	if code := c.Run([]string{"add"}); code != 2 {
		t.Fatalf("add without args: code=%d, want 2", code)
	}
	if code := c.Run([]string{"add", "noslash"}); code != 2 {
		t.Fatalf("add noslash: code=%d, want 2", code)
	}
}
