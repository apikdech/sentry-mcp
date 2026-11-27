// Command sentry-mcp is a read-only Sentry MCP server for an agent.
// Every call names an env; the env file fixes the Sentry instance and the
// exact (project, environment) pairs it may read.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/apikdech/sentry-mcp/mcpserve"
	"github.com/apikdech/sentry-mcp/secrets"
	"github.com/apikdech/sentry-mcp/sentry"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "health" {
		if err := health(os.Args[2:], os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "check" {
		os.Exit(check(os.Args[2:], os.Stdout, os.Stderr))
	}
	configPath := flag.String("config", "/etc/sentry-mcp/config.yaml", "path to the sentry-mcp YAML config")
	stdio := flag.Bool("stdio", false, "serve one MCP client on stdin/stdout (a local client such as Claude Code); no listen address or bearer token")
	secretsPath := flag.String("secrets", "", "path to a chmod 600 KEY=VALUE file; its variables fill the environment before the config loads")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	if *secretsPath != "" {
		if err := secrets.Load(*secretsPath); err != nil {
			log.Error("load secrets", "err", err)
			os.Exit(1)
		}
	}
	cfg, err := sentry.LoadConfig(*configPath, sentry.LoadOptions{Lenient: *stdio})
	if err != nil {
		log.Error("load config", "err", err)
		os.Exit(1)
	}
	clients := map[string]sentry.Searcher{}
	for name, in := range cfg.Instances {
		c, err := sentry.NewClient(in, cfg.Token(name), cfg.Limits.Timeout)
		if err != nil {
			log.Error("sentry client", "instance", name, "err", err)
			os.Exit(1)
		}
		clients[name] = c
	}
	srv := sentry.NewServer(cfg, clients, time.Now, log)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if *stdio {
		// stdout carries the protocol; logs stay on stderr.
		if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
			log.Error("stdio server failed", "err", err)
			os.Exit(1)
		}
		return
	}
	token, err := mcpserve.TokenFromEnv(cfg.TokenEnv)
	if err != nil {
		log.Error("token", "err", err)
		os.Exit(1)
	}
	h := mcpserve.NewHTTPHandler(srv, token, log)
	if err := mcpserve.Serve(ctx, cfg.Listen, h, log); err != nil {
		log.Error("server failed", "err", err)
		os.Exit(1)
	}
}
