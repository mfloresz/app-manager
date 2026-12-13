package mcp

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"ap-manager/internal/app"
)

// connect wires an SDK client to the server over in-memory transports.
func connect(t *testing.T) (*mcp.ClientSession, *app.App) {
	t.Helper()
	a, err := app.New("v9.9.9", filepath.Join(t.TempDir(), "repos.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	t1, t2 := mcp.NewInMemoryTransports()
	if _, err := (&Server{App: a}).sdkServer().Connect(ctx, t1, nil); err != nil {
		t.Fatal(err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	cs, err := c.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, a
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool %s: %v", name, err)
	}
	return res
}

func decode[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	data, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decode structured content: %v (%s)", err, data)
	}
	return out
}

func TestToolsList(t *testing.T) {
	cs, _ := connect(t)

	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		names[tool.Name] = tool
	}
	for _, want := range []string{"list_repos", "add_repo", "update_repo", "self_check", "get_log"} {
		if names[want] == nil {
			t.Fatalf("tools/list missing %s (got %v)", want, names)
		}
	}
	upd := names["update_repo"]
	if upd.Annotations == nil || upd.Annotations.DestructiveHint == nil || !*upd.Annotations.DestructiveHint {
		t.Fatalf("update_repo should carry destructiveHint=true, got %+v", upd.Annotations)
	}
	if names["list_repos"].Annotations == nil || !names["list_repos"].Annotations.ReadOnlyHint {
		t.Fatalf("list_repos should be read-only, got %+v", names["list_repos"].Annotations)
	}
}

func TestListReposContainsSelf(t *testing.T) {
	cs, _ := connect(t)

	out := decode[repoListOut](t, call(t, cs, "list_repos", nil))
	found := false
	for _, r := range out.Repos {
		if r.ID == "mfloresz/app-manager" {
			found = true
		}
	}
	if !found {
		t.Fatalf("self repo missing from list_repos: %+v", out.Repos)
	}
}

func TestAddRepoPersists(t *testing.T) {
	cs, a := connect(t)

	out := decode[repoOut](t, call(t, cs, "add_repo", map[string]any{
		"owner": "mfloresz", "name": "yara", "app_name": "yara",
	}))
	if out.ID != "mfloresz/yara" {
		t.Fatalf("add_repo returned ID %q", out.ID)
	}
	if _, ok := a.Repo("mfloresz/yara"); !ok {
		t.Fatal("repo not persisted in store after add_repo")
	}
}

func TestToolErrorOnMissingID(t *testing.T) {
	cs, _ := connect(t)

	res := call(t, cs, "remove_repo", map[string]any{})
	if !res.IsError {
		t.Fatalf("expected IsError for remove_repo without id, got %+v", res)
	}
}

func TestClearLogTool(t *testing.T) {
	cs, _ := connect(t)

	out := decode[statusOut](t, call(t, cs, "clear_log", map[string]any{"id": "mfloresz/app-manager"}))
	if out.Status != "cleared" {
		t.Fatalf("clear_log status=%q, want cleared", out.Status)
	}
}

func TestRepoStatusAll(t *testing.T) {
	cs, _ := connect(t)

	out := decode[repoListOut](t, call(t, cs, "repo_status", nil))
	if len(out.Repos) == 0 {
		t.Fatal("repo_status without id should list all repos")
	}
}
