package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/apikdech/sentry-mcp/secrets"
	"github.com/apikdech/sentry-mcp/sentry"
)

const checkTimeout = 15 * time.Second

// check loads the config the way a local run does and probes every instance.
// It returns the process exit code.
func check(args []string, out, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "/etc/sentry-mcp/config.yaml", "path to the sentry-mcp YAML config")
	secretsPath := fs.String("secrets", "", "path to a chmod 600 KEY=VALUE file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *secretsPath != "" {
		if err := secrets.Load(*secretsPath); err != nil {
			fmt.Fprintln(stderr, "load secrets:", err)
			return 1
		}
	}
	cfg, err := sentry.LoadConfig(*configPath, sentry.LoadOptions{Lenient: true})
	if err != nil {
		fmt.Fprintln(stderr, "load config:", err)
		return 1
	}
	clients, buildErrs := buildClients(cfg)
	return runCheck(cfg, clients, buildErrs, out)
}

// buildClients builds a client per instance. An instance whose client cannot
// be built is in the error map instead, so the check reports it and goes on
// with the other instances.
func buildClients(cfg *sentry.Config) (map[string]sentry.Searcher, map[string]error) {
	clients := map[string]sentry.Searcher{}
	errs := map[string]error{}
	for name, in := range cfg.Instances {
		c, err := sentry.NewClient(in, cfg.Token(name), cfg.Limits.Timeout)
		if err != nil {
			errs[name] = err
			continue
		}
		clients[name] = c
	}
	return clients, errs
}

// runCheck asks every enabled instance for the project IDs of the first env
// (by name) that uses it, which needs a working token. It prints one line per
// instance and returns 1 when any enabled instance fails. buildErrs holds the
// instances whose client could not be built. No line contains a token.
func runCheck(cfg *sentry.Config, clients map[string]sentry.Searcher, buildErrs map[string]error, out io.Writer) int {
	slugs := map[string][]string{}
	envNames := make([]string, 0, len(cfg.Envs))
	for name := range cfg.Envs {
		envNames = append(envNames, name)
	}
	sort.Strings(envNames)
	for _, name := range envNames {
		e := cfg.Envs[name]
		if _, seen := slugs[e.Instance]; !seen {
			slugs[e.Instance] = e.ProjectSlugs()
		}
	}
	names := make([]string, 0, len(cfg.Instances))
	for name := range cfg.Instances {
		names = append(names, name)
	}
	sort.Strings(names)

	code := 0
	for _, name := range names {
		var reason string
		if err := buildErrs[name]; err != nil {
			reason = clean(cfg, name, err)
		} else {
			reason = probe(cfg, name, clients[name], slugs[name])
		}
		if reason == "" {
			fmt.Fprintf(out, "ok   %s\n", name)
			continue
		}
		code = 1
		fmt.Fprintf(out, "fail %s: %s\n", name, reason)
	}
	for _, name := range cfg.Disabled() {
		fmt.Fprintf(out, "off  %s: no credentials\n", name)
	}
	return code
}

// probe returns "" when the instance answers, else a one-line reason that
// holds no token.
func probe(cfg *sentry.Config, name string, s sentry.Searcher, slugs []string) string {
	if s == nil {
		return "no client"
	}
	if len(slugs) == 0 {
		return "no env uses this instance"
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	_, err := s.ProjectIDs(ctx, slugs)
	if err == nil {
		return ""
	}
	return clean(cfg, name, err)
}

// clean makes err one line and removes the token of the instance from it.
func clean(cfg *sentry.Config, name string, err error) string {
	reason := strings.Join(strings.Fields(err.Error()), " ")
	if tok := cfg.Token(name); tok != "" {
		reason = strings.ReplaceAll(reason, tok, "[redacted]")
	}
	return reason
}
