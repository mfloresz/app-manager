# AP Manager

**AP Manager** is a multi-repository update tool that allows users to manage, monitor, and update applications distributed across multiple GitHub repositories from a single interface. It automates version checking, binary downloading, and process management for hosted tools.

---

## Purpose

AP Manager exists to provide a centralized CLI (and MCP server for LLM clients) for tracking and updating applications that are distributed as GitHub releases. Instead of manually checking each repository for new versions, downloading binaries, and restarting processes, AP Manager handles the full lifecycle from the terminal: `ap-manager check`, `ap-manager update`, `ap-manager start/stop/log`, and `ap-manager self update`.

## Repository Type

- **CLI Tool** — Go binary with subcommands (`list`, `add`, `check`, `update`, …)
- **MCP Server** — `ap-manager mcp` exposes the same operations as tools over stdio
- **Cross-platform Build System** — Builds binaries for Linux, macOS, and Android

## Structure Overview

```text
app-manager/
├── install.sh                   # One-command installation script (Linux, macOS, Android/Termux)
├── Makefile                     # Build automation
├── README.md
├── ap-manager                   # (build artifact — gitignored)
├── bin/                         # Compiled binary output directory
├── cmd/
│   └── ap-manager/
│       ├── main.go              # Entry point (dispatches CLI vs MCP)
│       └── main_test.go         # Binary-level CLI tests (version, help, add/list)
├── go.mod                       # Go module definition (go 1.26.4)
├── go.sum                       # Go module checksums
├── internal/
│   ├── app/
│   │   ├── app.go               # Shared core wiring + transport-independent operations
│   │   └── app_test.go          # App operation tests
│   ├── cli/
│   │   ├── cli.go               # CLI commands (list/add/check/update/…)
│   │   └── cli_test.go          # CLI dispatch tests
│   ├── events/
│   │   ├── sse.go               # In-memory event broker
│   │   └── types.go             # Structured event types
│   ├── github/
│   │   ├── client.go            # GitHub Releases API client
│   │   └── client_test.go       # GitHub client tests
│   ├── mcp/
│   │   ├── mcp.go               # MCP server over stdio (JSON-RPC)
│   │   └── mcp_test.go          # MCP protocol/tool tests
│   ├── process/
│   │   ├── manager.go           # Platform-abstracted process manager (+ log files)
│   │   ├── manager_test.go      # Process manager tests
│   │   ├── pid_identity_linux_test.go  # Linux PID identity tests
│   │   ├── process_darwin.go    # macOS process handling
│   │   ├── process_linux.go     # Linux process handling (PID files)
│   │   ├── process_termux.go    # Android/Termux process handling
│   │   ├── process_windows.go   # Windows process handling
│   │   ├── resolver_test.go     # Process resolver tests
│   │   └── splitargs_test.go    # Argument splitting tests
│   ├── selfupdate/
│   │   ├── selfupdate.go        # Self-update logic and binary replacement
│   │   └── selfupdate_test.go   # Self-update tests
│   ├── storage/
│   │   ├── state.go             # Persistent state (repos.yaml)
│   │   └── state_test.go        # Storage tests
│   └── updater/
│       ├── updater.go           # Update pipeline orchestration
│       ├── updater_test.go      # Updater tests
│       └── verify_platform_test.go  # Platform verification tests
├── repos.yaml                   # Repository configuration (runtime state, hand-editable)
├── test_updater.sh              # Integration test script with mock API
├── updater                      # (build artifact — gitignored)
└── .gitignore
```

## Key Areas

| Area | Purpose |
| ---- | ------- |
| `install.sh` | One-command installation script for Linux, macOS, and Android/Termux |
| `cmd/ap-manager/` | Entry point (`main.go`, dispatches CLI vs MCP) and binary-level CLI tests |
| `internal/app/` | Shared core wiring and transport-independent operations (used by CLI and MCP) |
| `internal/cli/` | CLI subcommands with live event streaming |
| `internal/mcp/` | MCP server over stdio (JSON-RPC 2.0, newline-delimited) |
| `internal/selfupdate/` | Self-update logic and binary replacement |
| `internal/events/` | In-memory event broker and structured event types |
| `internal/github/` | GitHub Releases API client for fetching latest versions and assets |
| `internal/process/` | Platform-abstracted process management using PID files; app output captured to per-repo log files |
| `internal/storage/` | Persistent state management backed by `repos.yaml` |
| `internal/updater/` | Full update pipeline: find binary → fetch release → download → replace → restart |
| `.github/workflows/` | CI/CD: tests, multi-platform builds and GitHub Release automation |
| `Makefile` | Build targets for all supported platforms |
| `repos.yaml` | Runtime configuration: tracked repos, versions, and status (hand-editable YAML) |

## Setup / Usage

### Prerequisites

- **Go** 1.26 or later (to build from source)
- **Git**
- **curl** or **wget** (only used by the self-update helper script at runtime)

### Installation

#### Quick Install (Recommended)

Install the latest release in one command:

```bash
curl -fsSL https://raw.githubusercontent.com/mfloresz/app-manager/main/install.sh | sh
```

Or download and run locally:

```bash
chmod +x install.sh && ./install.sh
```

Or install from a binary you already have (no download) — e.g. a cross-compiled build copied to the machine:

```bash
chmod +x install.sh && ./install.sh /path/to/ap-manager-<platform>-<version>
```

The script automatically:
- Detects your platform (Linux amd64/arm64/armv7, macOS, Android/Termux)
- Downloads the latest release from GitHub
- Installs the binary to `~/.local/bin`, `~/bin`, or `/usr/local/bin`
- Adds the install directory to `PATH` if needed
- No daemon/service is installed: AP Manager is a CLI/MCP tool, run on demand

#### Build from Source

1. **Clone the repository**

   ```bash
   git clone <repository-url>
   cd app-manager
   ```

2. **Build the application**

   ```bash
   make build
   ```

   This compiles for `linux/amd64` and places the binary at `bin/ap-manager-linux-amd64-dev`.

3. **Configure repositories**

   Edit `repos.yaml` to add the GitHub repositories you want to manage (hand-written YAML; `id` is derived from `owner`/`name` when omitted). On first run AP Manager generates the file with a commented header at the top documenting every field — the header is rewritten on every save, so it always stays there (comments elsewhere in the file are not preserved):

   ```yaml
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
   ```

   A legacy `repos.json` next to `repos.yaml` is migrated automatically on first load. You can also register repos with `ap-manager add owner/repo`.

4. **Run the application**

   ```bash
   ./bin/ap-manager-linux-amd64-dev list
   ./bin/ap-manager-linux-amd64-dev check
   ./bin/ap-manager-linux-amd64-dev update owner/repo
   ```

   Or use the `run` Make target (runs `list`):

   ```bash
   make run
   ```

5. **Use as an MCP server** (for LLM clients)

   ```bash
   ./bin/ap-manager-linux-amd64-dev mcp
   ```

   Configure your MCP client to launch `ap-manager mcp` over stdio.

### Environment Variables

| Variable | Default | Description |
| -------- | ------- | ----------- |
| `REPOS_FILE` | `repos.yaml` | Path to the repository configuration file (`.json` paths keep working in JSON) |
| `GITHUB_API_PREFIX` | *(none)* | Override for GitHub API endpoint (useful for proxies or testing) |
| `AP_MANAGER_MCP_TOKEN` | *(none)* | Bearer token required by `ap-manager mcp --http` (mandatory for non-loopback binds) |
| `GITHUB_TOKEN` | *(none)* | GitHub personal access token (fine-grained with `Contents: read`, or classic with `repo` scope). Enables private repositories and raises the API rate limit from 60 to 5000 requests/hour |

### Development Mode

```bash
make dev
```

This runs the application directly with `go run` (currently the `list` command), useful for development without compiling first.

## Workflows

### Adding a Repository

Either edit `repos.yaml` by hand, or run:

```bash
ap-manager add owner/repo --app-name binary-name
```

The repo is persisted to `repos.yaml` immediately.

### Checking for Updates

```bash
ap-manager check            # all repos
ap-manager check owner/repo # one repo
```

AP Manager queries the GitHub Releases API for the latest release tag and prints current vs. latest.

### Updating an Application

```bash
ap-manager update owner/repo
```

AP Manager downloads the latest release asset matching the current platform, replaces the binary, and restarts the process if it was running under management. Progress is streamed to the terminal as it happens.

### Building for Multiple Platforms

```bash
# Single platform
make build               # linux/amd64
make linux-arm64         # linux/arm64
make linux-armv7         # linux/arm/v7
make darwin-amd64        # macOS/amd64 (Intel)
make darwin-arm64        # macOS/arm64 (Apple Silicon)
make android             # Android/arm64 (Termux)
make android-armv7       # Android/arm/v7 (requires Android NDK)

# All platforms
make all

# Compress binaries with UPX
make compress
```

### Release Process

1. Update the version number in the codebase
2. Commit changes: `git commit -am "chore: prepare release vX.Y.Z"`
3. Create an annotated tag: `git tag -a vX.Y.Z -m "Release vX.Y.Z"`
4. Push the tag: `git push origin main --tags`
5. GitHub Actions automatically builds binaries for all platforms and creates a release

## Dependencies

### External Dependencies

| Dependency | Purpose |
| ---------- | ------- |
| Go 1.26+ | Runtime and build system |
| GitHub Releases API | Source of truth for version tags and release assets |
| UPX (optional) | Binary compression for smaller release artifacts |

### Go Module Dependencies

Managed via `go.mod` and `go.sum`. Run `go mod tidy` to synchronize.

## CLI Commands

| Command | Description |
| ------- | ----------- |
| `ap-manager list` | List tracked repositories (versions, status, running state) |
| `ap-manager add <owner/repo> [--app-name …]` | Register a repository |
| `ap-manager remove <id>` | Remove a repository |
| `ap-manager edit <id> [--app-name …]` | Edit repository configuration fields |
| `ap-manager check [id]` | Check latest version (all repos without id) |
| `ap-manager update <id>` | Update a binary (blocking, progress streamed) |
| `ap-manager install <id>` | First-time install of a binary |
| `ap-manager start/stop/restart <id>` | Manage the app process |
| `ap-manager status [id]` | Running/stopped state |
| `ap-manager show <id>` | All fields of a repo (binary, asset, command, paths, platform, versions, timestamps) |
| `ap-manager log <id> [--lines N] [--clear]` | Show/clear captured app output |
| `ap-manager self check\|update\|info` | ap-manager's own version check / self-update / info |
| `ap-manager mcp` | MCP server over stdio |
| `ap-manager service install [--addr …]` | Register the MCP HTTP server as a background service (systemd user unit on Linux, Termux boot script on Android) |
| `ap-manager service uninstall\|status` | Remove / inspect the registered service |

Exit codes: `0` ok, `1` runtime error, `2` usage error.

## MCP Tools

`ap-manager mcp` serves the same operations over stdio (JSON-RPC 2.0), built on the official Go SDK (`github.com/modelcontextprotocol/go-sdk`):

| Tool | Description |
| ---- | ----------- |
| `list_repos` | List repos with versions, status, running state |
| `add_repo` / `remove_repo` / `edit_repo` | Manage registrations |
| `check_version` | Refresh latest version from GitHub |
| `update_repo` / `install_repo` | Run in the background (`status: updating/installing`); poll `repo_status` for completion |
| `start_repo` / `stop_repo` / `restart_repo` | Manage the app process |
| `repo_status` | One repo (or all) status snapshot |
| `get_log` / `clear_log` | Captured app output (last N lines) / clear it |
| `self_check` / `self_update` / `self_info` | ap-manager itself |

### MCP over HTTP (remote agent)

When the agent runs on a different machine than AP Manager (e.g. AP Manager on your server, agent on your workstation), serve MCP over Streamable HTTP instead of stdio:

```bash
# On the server machine: generate a token and start the HTTP server
openssl rand -hex 32
AP_MANAGER_MCP_TOKEN=<token> ap-manager mcp --http --addr 0.0.0.0:8080
```

Then point your agent at `http://<server-ip>:8080/mcp` with header `Authorization: Bearer <token>` (exact client config keys vary by client). Notes:

- Default `--addr` is `127.0.0.1:8080` (loopback only, no token needed).
- Binding a non-loopback address without `AP_MANAGER_MCP_TOKEN` is refused (fail closed) — the tools include destructive operations.
- `GET /healthz` returns `ok` for monitoring.
- State (`repos.yaml`, binaries, processes) lives on the server machine; the agent only sends tool calls.

To run it as a background service instead of a foreground process:

```bash
AP_MANAGER_MCP_TOKEN=<token> ap-manager service install --addr 0.0.0.0:8080
ap-manager service status
ap-manager service uninstall
```

On Linux this writes a systemd *user* unit (`~/.config/systemd/user/ap-manager.service`, mode `0600` since it embeds the token and the absolute `REPOS_FILE` path) and enables it (`systemctl --user enable --now`, `Restart=on-failure`); logs via `journalctl --user -u ap-manager -f`. On Termux with termux-services it creates a supervised runsv service (`$PREFIX/var/service/ap-manager/run`, logs to `~/ap-manager.log`) that runsvdir starts at boot and restarts on crash; without termux-services it falls back to a plain `~/.termux/boot/ap-manager` boot script (no supervision). Registration is always explicit — nothing is auto-registered at install time.

## Testing

Run the integration test script, which creates a mock GitHub API and test binaries:

```bash
./test_updater.sh
```

This script is fully automated (exits non-zero on failure):
- Builds mock application binaries (old and new versions)
- Starts a mock GitHub API server
- Pre-populates `repos.yaml` with test repositories
- Drives the real CLI through `list`, `check`, and `update` against the mock
- Verifies the binaries on disk were actually replaced with the new versions

## Documentation

- **Changelog**: `CHANGELOG.md`
- **Agent Instructions**: `AGENTS.md` (release workflow and conventions)
- **CI/CD Configuration**: `.github/workflows/build.yml`

## Maintenance Notes

### Conventions

- **Version tags** must use the `v` prefix (e.g., `v0.2.1`) to trigger the CI release pipeline. Tags like `0.2.1` (without `v`) will **not** trigger builds.
- **Annotated tags only**: `git tag -a vX.Y.Z -m "Release vX.Y.Z"`. Never use lightweight tags.
- **Changelog format** follows the Keep a Changelog-inspired structure with sections for Breaking Changes, What's New, Fixes, and Housekeeping.
- **Release notes** must always be written in English.

### Build Artifacts

The following files are build artifacts and are gitignored:
- `bin/ap-manager-*` — compiled binaries
- `ap-manager` — local build output (root level)
- `updater` — local build output (root level)
- `repos.yaml` — runtime state file (should not be committed with local data); a legacy `repos.json` is migrated automatically

### Platform Support

| Platform | Architecture | Make Target | Notes |
| -------- | ------------ | ----------- | ----- |
| Linux | amd64 | `make build` | Default build target |
| Linux | arm64 | `make linux-arm64` | ARM64 servers |
| Linux | armv7 | `make linux-armv7` | 32-bit ARM devices |
| macOS | amd64 | `make darwin-amd64` | Intel Macs |
| macOS | arm64 | `make darwin-arm64` | Apple Silicon |
| Android | arm64 | `make android` | Termux environments |
| Android | armv7 | `make android-armv7` | Requires Android NDK and cross-compiler |

### Known Limitations

- Android armv7 builds require the Android NDK and a configured cross-compiler (`armv7a-linux-androideabi21-clang`)
- No file locking: concurrent CLI/MCP invocations share `repos.yaml` with last-write-wins semantics (writes are atomic, so the file is never torn, but simultaneous updates to different repos can overwrite each other)
- App output is captured to per-repo log files (`ap-manager log <id>`); there is no live streaming across processes
- Process management uses PID files rather than OS-level process tracking

## License

[License information to be added]

## Support

For issues, feature requests, and support, please [create an issue](https://github.com/mfloresz/app-manager/issues) in the repository.
