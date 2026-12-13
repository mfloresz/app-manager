// Package mcp implements an MCP (Model Context Protocol) server using the
// official Go SDK (github.com/modelcontextprotocol/go-sdk). Tools are bound
// with the generic mcp.AddTool: input/output schemas are inferred from the
// typed structs below, arguments are validated by the SDK, and handler
// errors become tool error results (IsError).
//
// Transports: stdio (`ap-manager mcp`, client launches the subprocess;
// stdout is reserved for the protocol) and Streamable HTTP
// (`ap-manager mcp --http`, for agents on other machines; see ServeHTTP).
// Diagnostics go to Err (stderr).
package mcp

import (
	"context"
	"crypto/subtle"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"ap-manager/internal/app"
	"ap-manager/internal/selfupdate"
	"ap-manager/internal/storage"
)

// Server serves MCP tools backed by an app.App over stdio.
type Server struct {
	App *app.App
	Err io.Writer
}

// Serve runs the MCP server over stdin/stdout until the client disconnects.
func (s *Server) Serve() error {
	if s.Err != nil {
		fmt.Fprintln(s.Err, "ap-manager MCP server (stdio) listo")
	}
	return s.sdkServer().Run(context.Background(), &mcp.StdioTransport{})
}

// schemaCache is shared across per-request server instances (stateless
// HTTP) to avoid regenerating tool schemas on every request.
var schemaCache = mcp.NewSchemaCache()

// ServeHTTP runs the MCP server over Streamable HTTP on addr (e.g.
// "127.0.0.1:8080" or "0.0.0.0:8080") until killed. If token is non-empty,
// requests must carry `Authorization: Bearer <token>`. Binding a
// non-loopback address without a token is refused (fail closed): the tools
// include destructive operations (update, remove, self-update).
func (s *Server) ServeHTTP(addr, token string) error {
	if token == "" && !IsLoopbackAddr(addr) {
		return fmt.Errorf("escuchar en %s requiere token: genera uno con `openssl rand -hex 32` y exporta AP_MANAGER_MCP_TOKEN", addr)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.httpHandler(token))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	if s.Err != nil {
		fmt.Fprintf(s.Err, "ap-manager MCP server (HTTP) escuchando en %s/mcp (auth token: %v)\n", addr, token != "")
	}
	return http.ListenAndServe(addr, mux)
}

// httpHandler builds the Streamable HTTP handler (stateless, JSON
// responses) optionally wrapped in Bearer-token auth.
func (s *Server) httpHandler(token string) http.Handler {
	inner := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		return s.sdkServer()
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})

	if token == "" {
		return inner
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		presented := strings.TrimPrefix(auth, "Bearer ")
		if presented == auth || subtle.ConstantTimeCompare([]byte(presented), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		inner.ServeHTTP(w, r)
	})
}

// IsLoopbackAddr reports whether addr binds only to loopback (host part is
// "localhost" or a loopback IP). An empty host (":8080") binds all
// interfaces and is not loopback.
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func boolPtr(b bool) *bool { return &b }

func hints(readOnly, destructive, idempotent, openWorld bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		ReadOnlyHint:    readOnly,
		DestructiveHint: boolPtr(destructive),
		IdempotentHint:  idempotent,
		OpenWorldHint:   boolPtr(openWorld),
	}
}

// sdkServer builds the SDK server with all tools registered.
func (s *Server) sdkServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "ap-manager", Version: s.App.Version}, &mcp.ServerOptions{SchemaCache: schemaCache})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_repos",
		Description: "Lista los repos registrados con versión actual/última, estado y si la app está corriendo.",
		Annotations: hints(true, false, true, false),
	}, s.listRepos)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "add_repo",
		Description: "Registra un repo de GitHub para seguimiento (persiste en repos.yaml).",
		Annotations: hints(false, false, false, false),
	}, s.addRepo)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "remove_repo",
		Description: "Elimina un repo registrado (no borra el binario instalado).",
		Annotations: hints(false, true, true, false),
	}, s.removeRepo)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "edit_repo",
		Description: "Edita campos de configuración de un repo. Solo se aplican los campos presentes; cambiar owner/name cambia el ID.",
		Annotations: hints(false, false, true, false),
	}, s.editRepo)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "check_version",
		Description: "Consulta la última versión del repo en GitHub y actualiza su estado (latest_version, last_check).",
		Annotations: hints(false, false, true, true),
	}, s.checkVersion)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "update_repo",
		Description: "Actualiza el binario del repo a la última versión (descarga, reemplazo y reinicio). Para repos normales corre en segundo plano: devuelve status=updating; consulta repo_status/list_repos hasta que status sea idle/failed. Para ap-manager mismo ejecuta el auto-update.",
		Annotations: hints(false, true, false, true),
	}, s.updateRepo)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "install_repo",
		Description: "Instala por primera vez el binario del repo. Corre en segundo plano (status=installing); consulta repo_status para el resultado. Si ya está instalado devuelve already_installed.",
		Annotations: hints(false, false, true, true),
	}, s.installRepo)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "start_repo",
		Description: "Arranca la app del repo (salida capturada en su log). Devuelve el PID.",
		Annotations: hints(false, false, true, false),
	}, s.startRepo)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "stop_repo",
		Description: "Detiene la app del repo si está corriendo.",
		Annotations: hints(false, false, true, false),
	}, s.stopRepo)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "restart_repo",
		Description: "Reinicia la app del repo (stop + start). Devuelve el nuevo PID.",
		Annotations: hints(false, false, false, false),
	}, s.restartRepo)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "repo_status",
		Description: "Estado de los repos: versión, estado del pipeline y si la app corre. Sin id devuelve todos; con id, solo ese repo.",
		Annotations: hints(true, false, true, false),
	}, s.repoStatus)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_log",
		Description: "Últimas líneas de la salida capturada (stdout/stderr) de la app del repo.",
		Annotations: hints(true, false, true, false),
	}, s.getLog)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "clear_log",
		Description: "Limpia la salida capturada de la app del repo.",
		Annotations: hints(false, true, true, false),
	}, s.clearLog)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "self_check",
		Description: "Consulta si hay una nueva versión de ap-manager en GitHub.",
		Annotations: hints(true, false, true, true),
	}, s.selfCheck)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "self_update",
		Description: "Auto-actualiza ap-manager a la última versión (reemplaza el binario en uso vía script helper).",
		Annotations: hints(false, true, false, true),
	}, s.selfUpdate)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "self_info",
		Description: "Versión, plataforma, PID y ruta del binario de ap-manager en ejecución.",
		Annotations: hints(true, false, true, false),
	}, s.selfInfo)

	return server
}

// ── Input types (schemas inferred by the SDK) ──────────────────

type noInput struct{}

type idInput struct {
	ID string `json:"id" jsonschema:"ID del repo (owner/repo). Usa list_repos para verlos."`
}

type addRepoInput struct {
	Owner         string `json:"owner" jsonschema:"Owner de GitHub"`
	Name          string `json:"name" jsonschema:"Nombre del repo"`
	AppName       string `json:"app_name,omitempty" jsonschema:"Nombre del binario (defecto: name)"`
	Asset         string `json:"asset,omitempty" jsonschema:"Patrón de asset a descargar"`
	CustomCommand string `json:"custom_command,omitempty" jsonschema:"Comando/args para arrancar la app"`
	InstallPath   string `json:"install_path,omitempty" jsonschema:"Directorio de instalación"`
	PlatformOS    string `json:"platform_os,omitempty" jsonschema:"OS de plataforma"`
	PlatformArch  string `json:"platform_arch,omitempty" jsonschema:"Arquitectura de plataforma"`
}

type editRepoInput struct {
	ID            string  `json:"id" jsonschema:"ID del repo (owner/repo). Usa list_repos para verlos."`
	Owner         *string `json:"owner,omitempty" jsonschema:"Owner de GitHub"`
	Name          *string `json:"name,omitempty" jsonschema:"Nombre del repo"`
	AppName       *string `json:"app_name,omitempty" jsonschema:"Nombre del binario"`
	Asset         *string `json:"asset,omitempty" jsonschema:"Patrón de asset a descargar"`
	CustomCommand *string `json:"custom_command,omitempty" jsonschema:"Comando/args para arrancar la app"`
	InstallPath   *string `json:"install_path,omitempty" jsonschema:"Directorio de instalación"`
	PlatformOS    *string `json:"platform_os,omitempty" jsonschema:"OS de plataforma"`
	PlatformArch  *string `json:"platform_arch,omitempty" jsonschema:"Arquitectura de plataforma"`
}

type repoStatusInput struct {
	ID string `json:"id,omitempty" jsonschema:"ID del repo (opcional: sin id devuelve todos)"`
}

type getLogInput struct {
	ID    string `json:"id" jsonschema:"ID del repo (owner/repo)"`
	Lines int    `json:"lines,omitempty" jsonschema:"Máximo de líneas desde el final (defecto 200)"`
}

// ── Output types ───────────────────────────────────────────────

// repoOut is the flat structured view of a repo (storage.Repository plus
// its live running state).
type repoOut struct {
	ID             string `json:"id"`
	Owner          string `json:"owner"`
	Name           string `json:"name"`
	AppName        string `json:"app_name"`
	CurrentVersion string `json:"current_version"`
	LatestVersion  string `json:"latest_version"`
	AssetName      string `json:"asset_name,omitempty"`
	PlatformOS     string `json:"platform_os,omitempty"`
	PlatformArch   string `json:"platform_arch,omitempty"`
	PID            int    `json:"pid,omitempty"`
	Status         string `json:"status"`
	LastCheck      string `json:"last_check,omitempty"`
	LastUpdate     string `json:"last_update,omitempty"`
	Progress       int    `json:"progress,omitempty"`
	Error          string `json:"error,omitempty"`
	Installed      bool   `json:"installed"`
	InstallPath    string `json:"install_path,omitempty"`
	CustomCommand  string `json:"custom_command,omitempty"`
	Running        bool   `json:"running"`
}

type repoListOut struct {
	Repos []repoOut `json:"repos"`
}

type statusOut struct {
	ID     string   `json:"id"`
	Status string   `json:"status"`
	Repo   *repoOut `json:"repo,omitempty"`
	PID    int      `json:"pid,omitempty"`
}

type logOut struct {
	ID  string `json:"id"`
	Log string `json:"log"`
}

func (s *Server) toRepoOut(r storage.Repository) repoOut {
	return repoOut{
		ID:             r.ID,
		Owner:          r.Owner,
		Name:           r.Name,
		AppName:        r.AppName,
		CurrentVersion: r.CurrentVersion,
		LatestVersion:  r.LatestVersion,
		AssetName:      r.AssetName,
		PlatformOS:     r.PlatformOS,
		PlatformArch:   r.PlatformArch,
		PID:            r.PID,
		Status:         string(r.Status),
		LastCheck:      r.LastCheck,
		LastUpdate:     r.LastUpdate,
		Progress:       r.Progress,
		Error:          r.Error,
		Installed:      r.Installed,
		InstallPath:    r.InstallPath,
		CustomCommand:  r.CustomCommand,
		Running:        s.App.RepoRunning(r.ID),
	}
}

func (s *Server) repoListOut() repoListOut {
	repos := s.App.Store.List()
	out := repoListOut{Repos: make([]repoOut, 0, len(repos))}
	for _, r := range repos {
		out.Repos = append(out.Repos, s.toRepoOut(r))
	}
	return out
}

func requireID(id string) error {
	if id == "" {
		return fmt.Errorf("falta el argumento requerido `id` (usa list_repos para ver los IDs)")
	}
	return nil
}

// ── Tool handlers ──────────────────────────────────────────────

func (s *Server) listRepos(_ context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, repoListOut, error) {
	return nil, s.repoListOut(), nil
}

func (s *Server) addRepo(_ context.Context, _ *mcp.CallToolRequest, in addRepoInput) (*mcp.CallToolResult, repoOut, error) {
	repo, err := s.App.AddRepo(app.AddRepoInput{
		Owner:         in.Owner,
		Name:          in.Name,
		AppName:       in.AppName,
		Asset:         in.Asset,
		CustomCommand: in.CustomCommand,
		InstallPath:   in.InstallPath,
		PlatformOS:    in.PlatformOS,
		PlatformArch:  in.PlatformArch,
	})
	if err != nil {
		return nil, repoOut{}, err
	}
	return nil, s.toRepoOut(repo), nil
}

func (s *Server) removeRepo(_ context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, statusOut, error) {
	if err := requireID(in.ID); err != nil {
		return nil, statusOut{}, err
	}
	if err := s.App.RemoveRepo(in.ID); err != nil {
		return nil, statusOut{}, err
	}
	return nil, statusOut{ID: in.ID, Status: "removed"}, nil
}

func (s *Server) editRepo(_ context.Context, _ *mcp.CallToolRequest, in editRepoInput) (*mcp.CallToolResult, repoOut, error) {
	if err := requireID(in.ID); err != nil {
		return nil, repoOut{}, err
	}
	repo, err := s.App.EditRepo(in.ID, app.EditRepoInput{
		Owner:         in.Owner,
		Name:          in.Name,
		AppName:       in.AppName,
		Asset:         in.Asset,
		CustomCommand: in.CustomCommand,
		InstallPath:   in.InstallPath,
		PlatformOS:    in.PlatformOS,
		PlatformArch:  in.PlatformArch,
	})
	if err != nil {
		return nil, repoOut{}, err
	}
	return nil, s.toRepoOut(repo), nil
}

func (s *Server) checkVersion(_ context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, repoOut, error) {
	if err := requireID(in.ID); err != nil {
		return nil, repoOut{}, err
	}
	repo, err := s.App.CheckRepo(in.ID)
	if err != nil {
		return nil, repoOut{}, err
	}
	return nil, s.toRepoOut(repo), nil
}

func (s *Server) updateRepo(_ context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, statusOut, error) {
	if err := requireID(in.ID); err != nil {
		return nil, statusOut{}, err
	}
	repo, status, err := s.App.UpdateRepo(in.ID, true)
	if err != nil {
		return nil, statusOut{}, err
	}
	view := s.toRepoOut(repo)
	return nil, statusOut{ID: in.ID, Status: status, Repo: &view}, nil
}

func (s *Server) installRepo(_ context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, statusOut, error) {
	if err := requireID(in.ID); err != nil {
		return nil, statusOut{}, err
	}
	repo, status, err := s.App.InstallRepo(in.ID, true)
	if err != nil {
		return nil, statusOut{}, err
	}
	view := s.toRepoOut(repo)
	return nil, statusOut{ID: in.ID, Status: status, Repo: &view}, nil
}

func (s *Server) startRepo(_ context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, statusOut, error) {
	if err := requireID(in.ID); err != nil {
		return nil, statusOut{}, err
	}
	pid, already, err := s.App.StartRepo(in.ID)
	if err != nil {
		return nil, statusOut{}, err
	}
	status := "started"
	if already {
		status = "already_running"
	}
	return nil, statusOut{ID: in.ID, Status: status, PID: pid}, nil
}

func (s *Server) stopRepo(_ context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, statusOut, error) {
	if err := requireID(in.ID); err != nil {
		return nil, statusOut{}, err
	}
	stopped, err := s.App.StopRepo(in.ID)
	if err != nil {
		return nil, statusOut{}, err
	}
	status := "not_running"
	if stopped {
		status = "stopped"
	}
	return nil, statusOut{ID: in.ID, Status: status}, nil
}

func (s *Server) restartRepo(_ context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, statusOut, error) {
	if err := requireID(in.ID); err != nil {
		return nil, statusOut{}, err
	}
	pid, err := s.App.RestartRepo(in.ID)
	if err != nil {
		return nil, statusOut{}, err
	}
	return nil, statusOut{ID: in.ID, Status: "restarted", PID: pid}, nil
}

func (s *Server) repoStatus(_ context.Context, _ *mcp.CallToolRequest, in repoStatusInput) (*mcp.CallToolResult, repoListOut, error) {
	if in.ID == "" {
		return nil, s.repoListOut(), nil
	}
	repo, ok := s.App.Repo(in.ID)
	if !ok {
		return nil, repoListOut{}, fmt.Errorf("repositorio no encontrado: %s (usa list_repos para ver los IDs)", in.ID)
	}
	return nil, repoListOut{Repos: []repoOut{s.toRepoOut(repo)}}, nil
}

func (s *Server) getLog(_ context.Context, _ *mcp.CallToolRequest, in getLogInput) (*mcp.CallToolResult, logOut, error) {
	if err := requireID(in.ID); err != nil {
		return nil, logOut{}, err
	}
	lines := in.Lines
	if lines <= 0 {
		lines = 200
	}
	out, err := s.App.RepoLog(in.ID, lines)
	if err != nil {
		return nil, logOut{}, err
	}
	return nil, logOut{ID: in.ID, Log: out}, nil
}

func (s *Server) clearLog(_ context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, statusOut, error) {
	if err := requireID(in.ID); err != nil {
		return nil, statusOut{}, err
	}
	if err := s.App.ClearRepoLog(in.ID); err != nil {
		return nil, statusOut{}, err
	}
	return nil, statusOut{ID: in.ID, Status: "cleared"}, nil
}

func (s *Server) selfCheck(_ context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, selfupdate.CheckResult, error) {
	res, err := s.App.Self.Check()
	if err != nil {
		return nil, selfupdate.CheckResult{}, err
	}
	return nil, res, nil
}

func (s *Server) selfUpdate(_ context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, selfupdate.UpdateResult, error) {
	res, err := s.App.Self.Update()
	if err != nil {
		return nil, selfupdate.UpdateResult{}, err
	}
	return nil, res, nil
}

func (s *Server) selfInfo(_ context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, app.SelfInfo, error) {
	return nil, s.App.SelfInfo(), nil
}
