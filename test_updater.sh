#!/usr/bin/env bash
set -euo pipefail

# ================================================================
# Integration test for the AP Manager CLI.
#
# Creates mock binaries and a mock GitHub API for each app, then drives
# the real binary through list/check/update against repos.yaml and
# verifies the binaries were actually replaced. Exits non-zero on failure.
# ================================================================

TESTDIR="$(mktemp -d)"
go_build_temp() { go build "$@"; }
cleanup() { rm -rf "$TESTDIR"; kill "${MOCK_PID:-}" 2>/dev/null || true; }
trap cleanup EXIT

echo "=== Test Environment ==="
echo "Temp dir: $TESTDIR"

# --- Build updater (shipped entry point) ---
go build -o "$TESTDIR/ap-manager" ./cmd/ap-manager
echo "✓ AP Manager built"

# --- Detect platform ---
PLATFORM="$(go env GOOS)-$(go env GOARCH)"
echo "Platform: $PLATFORM"

# ---------------------------------------------------------------
# APP 1: yara (mock security scanner)
# ---------------------------------------------------------------
mkdir -p "$TESTDIR/yara-src"

# Old version
cat > "$TESTDIR/yara-src/main.go" <<'GOEOF'
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Print("yara 4.5.0")
		return
	}
	fmt.Println("yara 4.5.0 (old)")
}
GOEOF
go_build_temp -o "$TESTDIR/yara" "$TESTDIR/yara-src/main.go"
echo "✓ yara 4.5.0 (old) created"

# New version
cat > "$TESTDIR/yara-src/new_main.go" <<'GOEOF'
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Print("yara 4.6.0")
		return
	}
	fmt.Println("yara 4.6.0 (new)")
}
GOEOF
go_build_temp -o "$TESTDIR/yara-new" "$TESTDIR/yara-src/new_main.go"
echo "✓ yara 4.6.0 (new) built"

# ---------------------------------------------------------------
# APP 2: httpx (mock HTTP toolkit)
# ---------------------------------------------------------------
mkdir -p "$TESTDIR/httpx-src"

# Old version
cat > "$TESTDIR/httpx-src/main.go" <<'GOEOF'
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Print("httpx 1.6.0")
		return
	}
	fmt.Println("httpx 1.6.0 (old)")
}
GOEOF
go_build_temp -o "$TESTDIR/httpx" "$TESTDIR/httpx-src/main.go"
echo "✓ httpx 1.6.0 (old) created"

# New version
cat > "$TESTDIR/httpx-src/new_main.go" <<'GOEOF'
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Print("httpx 1.7.0")
		return
	}
	fmt.Println("httpx 1.7.0 (new)")
}
GOEOF
go_build_temp -o "$TESTDIR/httpx-new" "$TESTDIR/httpx-src/new_main.go"
echo "✓ httpx 1.7.0 (new) built"

# ---------------------------------------------------------------
# Mock GitHub API
# ---------------------------------------------------------------
mkdir -p "$TESTDIR/mock-api"
cat > "$TESTDIR/mock-api/main.go" <<'GOEOF'
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
)

type Asset struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type Release struct {
	TagName string  `json:"tag_name"`
	Assets  []Asset `json:"assets"`
}

func main() {
	port := os.Args[1]

	// Map of owner/repo -> (tag, asset name, binary path)
	apps := map[string]struct {
		tag    string
		asset  string
		binary string
	}{
		"mfloresz/yara":  {"v4.6.0", os.Args[2], os.Args[3]},
		"projectdiscovery/httpx": {"v1.7.0", os.Args[4], os.Args[5]},
	}

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// /repos/{owner}/{name}/releases/assets/{id} -> serve the binary
		if strings.Contains(r.URL.Path, "/releases/assets/") {
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			// parts: repos, {owner}, {name}, releases, assets, {id}
			if len(parts) != 6 {
				http.Error(w, "bad asset path", 400)
				return
			}
			app, ok := apps[parts[1]+"/"+parts[2]]
			if !ok {
				http.Error(w, "not found", 404)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeFile(w, r, app.binary)
			return
		}

		// Parse: /repos/{owner}/{name}/releases/latest
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/repos/"), "/")
		if len(parts) < 2 {
			http.Error(w, "bad path", 400)
			return
		}
		key := parts[0] + "/" + parts[1]

		app, ok := apps[key]
		if !ok {
			http.Error(w, "not found: "+key, 404)
			return
		}

		rel := Release{
			TagName: app.tag,
			Assets: []Asset{
				{ID: 1, Name: app.asset},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(rel)
	})

	fmt.Printf("Mock GitHub API en puerto %s\n", port)
	fmt.Printf("  Endpoints:\n")
	for key, app := range apps {
		fmt.Printf("    /repos/%s/releases/latest -> %s (%s)\n", key, app.tag, app.asset)
	}
	http.ListenAndServe(":"+port, nil)
}
GOEOF
go_build_temp -o "$TESTDIR/mock-api-bin" "$TESTDIR/mock-api/main.go"

ASSET_YARA="yara-${PLATFORM}"
ASSET_HTTPX="httpx-${PLATFORM}"

"$TESTDIR/mock-api-bin" "9999" "$ASSET_YARA" "$TESTDIR/yara-new" "$ASSET_HTTPX" "$TESTDIR/httpx-new" &
MOCK_PID=$!
sleep 1
echo "✓ Mock GitHub API running (PID $MOCK_PID)"

# ---------------------------------------------------------------
# Drive the AP Manager CLI against the mock API
# ---------------------------------------------------------------
export REPOS_FILE="$TESTDIR/repos.yaml"
# Point the real binary's GitHub client at the local mock API
# (http://localhost:9999/repos/{owner}/{name}/releases/latest).
export GITHUB_API_PREFIX="http://localhost:9999"

# Pre-populate repos.yaml with initial repos (hand-written YAML)
cat > "$TESTDIR/repos.yaml" <<YAML
repos:
  - owner: mfloresz
    name: yara
    app_name: yara
  - owner: projectdiscovery
    name: httpx
    app_name: httpx
YAML

# Mock binaries were built straight into TESTDIR (same-dir lookup) and
# are also put on PATH for the resolver.
export PATH="$TESTDIR:$PATH"
cd "$TESTDIR"

fail() { echo "✗ FAIL: $1"; exit 1; }

echo "--- ap-manager list ---"
OUT="$("$TESTDIR/ap-manager" list)" || fail "list exited non-zero"
echo "$OUT"
grep -q "mfloresz/yara" <<<"$OUT" || fail "list missing mfloresz/yara"
grep -q "projectdiscovery/httpx" <<<"$OUT" || fail "list missing projectdiscovery/httpx"

echo "--- ap-manager check mfloresz/yara ---"
OUT="$("$TESTDIR/ap-manager" check mfloresz/yara)" || fail "check yara exited non-zero"
echo "$OUT"
grep -q "v4.6.0" <<<"$OUT" || fail "check yara did not report v4.6.0"

echo "--- ap-manager update mfloresz/yara ---"
OUT="$("$TESTDIR/ap-manager" update mfloresz/yara)" || fail "update yara exited non-zero"
echo "$OUT"
VER="$("$TESTDIR/yara" --version)" || fail "yara --version failed"
echo "yara now reports: $VER"
grep -q "4.6.0" <<<"$VER" || fail "yara binary was not updated to 4.6.0"

echo "--- ap-manager check + update projectdiscovery/httpx ---"
OUT="$("$TESTDIR/ap-manager" check projectdiscovery/httpx)" || fail "check httpx exited non-zero"
echo "$OUT"
grep -q "v1.7.0" <<<"$OUT" || fail "check httpx did not report v1.7.0"
OUT="$("$TESTDIR/ap-manager" update projectdiscovery/httpx)" || fail "update httpx exited non-zero"
echo "$OUT"
VER="$("$TESTDIR/httpx" --version)" || fail "httpx --version failed"
echo "httpx now reports: $VER"
grep -q "1.7.0" <<<"$VER" || fail "httpx binary was not updated to 1.7.0"

echo ""
echo "✓ Integración CLI OK (list/check/update contra mock API)"