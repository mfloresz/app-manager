package service

import (
	"strings"
	"testing"
)

func TestUnitContent(t *testing.T) {
	opts := Options{
		Addr:      "0.0.0.0:8080",
		Token:     "tok123",
		ReposFile: "/home/u/repos.yaml",
		ExePath:   "/home/u/.local/bin/ap-manager",
	}
	u := unitContent(opts)
	for _, want := range []string{
		"ExecStart=/home/u/.local/bin/ap-manager mcp --http --addr 0.0.0.0:8080",
		"Environment=AP_MANAGER_MCP_TOKEN=tok123",
		"Environment=REPOS_FILE=/home/u/repos.yaml",
		"Restart=on-failure",
		"WantedBy=default.target",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("unit missing %q:\n%s", want, u)
		}
	}

	// No token → no token line in the unit.
	u2 := unitContent(Options{Addr: "127.0.0.1:8080", ExePath: "/bin/ap-manager"})
	if strings.Contains(u2, "AP_MANAGER_MCP_TOKEN") {
		t.Errorf("unexpected token line without token:\n%s", u2)
	}
}

func TestBootScriptContent(t *testing.T) {
	s := bootScriptContent(Options{
		Addr:      "0.0.0.0:8080",
		Token:     "tok123",
		ReposFile: "/data/repos.yaml",
		ExePath:   "/data/ap-manager",
	})
	for _, want := range []string{
		"#!/data/data/com.termux/files/usr/bin/sh",
		"termux-wake-lock",
		"AP_MANAGER_MCP_TOKEN",
		"REPOS_FILE",
		"mcp --http --addr 0.0.0.0:8080 &",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("boot script missing %q:\n%s", want, s)
		}
	}
}

func TestRunScriptContent(t *testing.T) {
	s := runScriptContent(Options{
		Addr:      "0.0.0.0:8601",
		Token:     "tok123",
		ReposFile: "/data/repos.yaml",
		ExePath:   "/data/ap-manager",
	})
	for _, want := range []string{
		"#!/data/data/com.termux/files/usr/bin/sh",
		"export AP_MANAGER_MCP_TOKEN=\"tok123\"",
		"export REPOS_FILE=\"/data/repos.yaml\"",
		"ap-manager.log",
		"exec \"/data/ap-manager\" mcp --http --addr 0.0.0.0:8601",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("run script missing %q:\n%s", want, s)
		}
	}
}

func TestInstallRefusesNonLoopbackWithoutToken(t *testing.T) {
	if _, err := Install(Options{Addr: "0.0.0.0:8080", ExePath: "/bin/ap-manager"}); err == nil {
		t.Fatal("expected fail-closed error for non-loopback bind without token")
	}
}
