package mcp

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"ap-manager/internal/app"
)

func testServer(t *testing.T) *Server {
	t.Helper()
	a, err := app.New("v9.9.9", filepath.Join(t.TempDir(), "repos.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return &Server{App: a}
}

func postMCP(t *testing.T, url, token, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	return resp.StatusCode, m
}

const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`

func TestHTTPRequiresToken(t *testing.T) {
	ts := httptest.NewServer(testServer(t).httpHandler("secret-token"))
	defer ts.Close()
	url := ts.URL + "/mcp"

	if code, _ := postMCP(t, url, "", initBody); code != http.StatusUnauthorized {
		t.Fatalf("no token: code=%d, want 401", code)
	}
	if code, _ := postMCP(t, url, "wrong", initBody); code != http.StatusUnauthorized {
		t.Fatalf("wrong token: code=%d, want 401", code)
	}
	code, m := postMCP(t, url, "secret-token", initBody)
	if code != http.StatusOK {
		t.Fatalf("correct token: code=%d body=%v", code, m)
	}
	result, _ := m["result"].(map[string]any)
	info, _ := result["serverInfo"].(map[string]any)
	if info["name"] != "ap-manager" {
		t.Fatalf("unexpected serverInfo: %v", info)
	}
}

func TestHTTPToolsCallWithoutTokenConfig(t *testing.T) {
	ts := httptest.NewServer(testServer(t).httpHandler(""))
	defer ts.Close()

	body := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_repos","arguments":{}}}`
	code, m := postMCP(t, ts.URL+"/mcp", "", body)
	if code != http.StatusOK {
		t.Fatalf("tools/call: code=%d body=%v", code, m)
	}
	result, _ := m["result"].(map[string]any)
	sc, _ := result["structuredContent"].(map[string]any)
	if sc == nil {
		t.Fatalf("missing structuredContent: %v", result)
	}
}

func TestIsLoopbackAddr(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1:8080":    true,
		"localhost:8080":    true,
		"[::1]:8080":        true,
		":8080":             false,
		"0.0.0.0:8080":      false,
		"192.168.1.10:8080": false,
		"bad":               false,
	}
	for addr, want := range cases {
		if got := isLoopbackAddr(addr); got != want {
			t.Errorf("isLoopbackAddr(%q)=%v want %v", addr, got, want)
		}
	}
}

func TestServeHTTPRefusesNonLoopbackWithoutToken(t *testing.T) {
	if err := testServer(t).ServeHTTP("0.0.0.0:0", ""); err == nil {
		t.Fatal("expected error for non-loopback bind without token")
	}
}
