// AP Manager — actualización multi-repositorio (CLI + MCP)
//
// Arquitectura:
//
//	cmd/ap-manager/main.go   — Punto de entrada (dispatch CLI/MCP)
//	internal/app             — Core compartido (estado, pipeline, procesos)
//	internal/cli             — Comandos de terminal
//	internal/mcp             — Servidor MCP por stdio (JSON-RPC)
//	internal/selfupdate      — Auto-actualización de ap-manager
//	internal/github          — Cliente GitHub Releases API
//	internal/process         — Gestor de procesos multiplataforma
//	internal/storage         — Persistencia (repos.yaml)
//	internal/updater         — Pipeline de actualización
//	internal/events          — Bus de eventos en memoria
package main

import (
	"flag"
	"fmt"
	"os"

	"ap-manager/internal/app"
	"ap-manager/internal/cli"
	"ap-manager/internal/mcp"
)

// Version se inyecta en build via ldflags: -X main.Version=$(VERSION)
var Version = "dev"

func getEnvDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	// --version/--help exit before any state load (no side effects).
	if len(args) > 0 {
		switch args[0] {
		case "--version", "version":
			fmt.Println(Version)
			return 0
		case "--help", "help", "-h":
			fmt.Print(cli.Usage)
			return 0
		}
	}

	application, err := app.New(Version, getEnvDefault("REPOS_FILE", "repos.yaml"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error al cargar estado: %v\n", err)
		return 1
	}

	// MCP mode: stdout is the protocol channel in stdio mode — nothing else
	// may print there. With --http the server listens on the network instead.
	if len(args) > 0 && args[0] == "mcp" {
		fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		httpMode := fs.Bool("http", false, "servir por HTTP (Streamable HTTP) en vez de stdio")
		addr := fs.String("addr", "127.0.0.1:8080", "dirección de escucha HTTP (host:puerto)")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if fs.NArg() > 0 {
			fmt.Fprintf(os.Stderr, "Error: mcp no acepta argumentos posicionales: %v\n", fs.Args())
			return 2
		}
		server := &mcp.Server{App: application, Err: os.Stderr}
		var err error
		if *httpMode {
			err = server.ServeHTTP(*addr, os.Getenv("AP_MANAGER_MCP_TOKEN"))
		} else {
			err = server.Serve()
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error en servidor MCP: %v\n", err)
			return 1
		}
		return 0
	}

	if application.SelfRepoAdded {
		fmt.Fprintf(os.Stderr, "Auto-repo añadido: %s (%s)\n", app.SelfRepoID, Version)
	}
	return cli.New(application, os.Stdout, os.Stderr).Run(args)
}
