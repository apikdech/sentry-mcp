package sentry

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const envsBody = `defaults: {repo: example-backend, namespace_field: ns.kw, time_field: "@timestamp"}
repos: {example-backend: {}}
envs:
  beta:
    index: "x-*"
    namespace: b
    sentry: {instance: sentry-example, projects: {other-backend: beta}}
  elastic-prod:
    index: "app-logs*"
    namespace: example-elastic-prod
    sentry:
      instance: sentry-example
      projects: {example-backend: example-production, example-frontend: production}
  production:
    index: "p-*"
    namespace: p
`

func writeFiles(t *testing.T, instances string) string {
	t.Helper()
	dir := t.TempDir()
	envs := filepath.Join(dir, "envs.yaml")
	if err := os.WriteFile(envs, []byte(envsBody), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "c.yaml")
	body := fmt.Sprintf("listen: 127.0.0.1:8093\nenvs_file: %s\n%s", envs, instances)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const mainCfg = `instances:
  sentry-example: {url: "https://sentry.example.com", org: example-org, token_env: SENTRY_EXAMPLE_TOKEN}
`

func TestLoadConfig(t *testing.T) {
	t.Setenv("SENTRY_EXAMPLE_TOKEN", "tok-1")
	c, err := LoadConfig(writeFiles(t, mainCfg), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if c.Token("sentry-example") != "tok-1" || c.TokenEnv != "SENTRY_MCP_TOKEN" || c.Limits.MaxIssues != 10 {
		t.Errorf("config = %+v", c)
	}
	if len(c.Envs) != 2 || c.Envs["elastic-prod"].Projects["example-frontend"] != "production" {
		t.Errorf("envs = %+v (production has no sentry block)", c.Envs)
	}
}

func TestLoadConfigRejects(t *testing.T) {
	for _, tc := range []struct{ name, instances, unset, want string }{
		{"unknown instance", "instances:\n  sentry-example-prod: {url: \"https://sentry-prod.example.com\", org: o, token_env: SENTRY_EXAMPLE_TOKEN}\n", "", `unknown instance "sentry-example"`},
		{"token unset", mainCfg, "SENTRY_EXAMPLE_TOKEN", "SENTRY_EXAMPLE_TOKEN"},
		{"http url", strings.Replace(mainCfg, "https://", "http://", 1), "", "instances.sentry-example.url"},
		{"no org", strings.Replace(mainCfg, "org: example-org, ", "", 1), "", "instances.sentry-example.org"},
		{"no instances", "", "", "instances"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SENTRY_EXAMPLE_TOKEN", "tok-1")
			if tc.unset != "" {
				os.Unsetenv(tc.unset)
			}
			_, err := LoadConfig(writeFiles(t, tc.instances), LoadOptions{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "tok-1") {
				t.Errorf("error leaks the token: %v", err)
			}
		})
	}
}

func TestExampleConfigAndEnvFile(t *testing.T) {
	t.Setenv("SENTRY_EXAMPLE_TOKEN", "a")
	t.Setenv("SENTRY_EXAMPLE_PROD_TOKEN", "b")
	raw, err := os.ReadFile("../examples/sentry-mcp.yaml")
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs("../examples/envs.yaml")
	body := strings.Replace(string(raw), "/etc/sentry-mcp/envs.yaml", abs, 1)
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(p, LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Envs) != 3 {
		t.Fatalf("envs with sentry = %d, want 3", len(c.Envs))
	}
	if e := c.Envs["app-staging"]; e.Instance != "sentry-example" || e.Projects["example-backend"] != "staging" {
		t.Errorf("app-staging = %+v", e)
	}
	if e := c.Envs["app-prod"]; e.Instance != "sentry-example-prod" || e.Projects["example-frontend"] != "production" {
		t.Errorf("app-prod = %+v", e)
	}
	if e := c.Envs["app-es-prod"]; e.Instance != "sentry-example" || e.Projects["example-backend"] != "es-production" || len(e.Projects) != 1 {
		t.Errorf("app-es-prod = %+v", e)
	}
}

const twoInstances = `instances:
  sentry-example: {url: "https://sentry.example.com", org: example-org, token_env: SENTRY_EXAMPLE_TOKEN}
  sentry-example-prod: {url: "https://sentry-prod.example.com", org: o, token_env: SENTRY_EXAMPLE_PROD_TOKEN}
`

func TestLoadConfigLenientDropsInstanceWithoutToken(t *testing.T) {
	t.Setenv("SENTRY_EXAMPLE_TOKEN", "tok-1")
	os.Unsetenv("SENTRY_EXAMPLE_PROD_TOKEN")
	body := strings.Replace(envsBody, "      instance: sentry-example\n", "      instance: sentry-example-prod\n", 1)
	p := writeFiles(t, twoInstances)
	dir := filepath.Dir(p)
	if err := os.WriteFile(filepath.Join(dir, "envs.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p, LoadOptions{Lenient: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Envs["beta"]; !ok {
		t.Errorf("envs = %+v, want beta", cfg.Envs)
	}
	if _, ok := cfg.Envs["elastic-prod"]; ok {
		t.Errorf("envs = %+v, elastic-prod must be dropped", cfg.Envs)
	}
	if got := cfg.Disabled(); len(got) != 1 || got[0] != "sentry-example-prod" {
		t.Errorf("Disabled() = %v", got)
	}
	if _, err := LoadConfig(p, LoadOptions{}); err == nil || !strings.Contains(err.Error(), "SENTRY_EXAMPLE_PROD_TOKEN") {
		t.Errorf("strict load err = %v, want the unset variable named", err)
	}
}

func TestLoadConfigLenientNeedsNoListen(t *testing.T) {
	t.Setenv("SENTRY_EXAMPLE_TOKEN", "tok-1")
	p := writeFiles(t, mainCfg)
	raw, _ := os.ReadFile(p)
	if err := os.WriteFile(p, []byte(strings.Replace(string(raw), "listen: 127.0.0.1:8093\n", "", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(p, LoadOptions{Lenient: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(p, LoadOptions{}); err == nil || !strings.Contains(err.Error(), "listen is required") {
		t.Errorf("strict err = %v", err)
	}
}

// TestReadmeEnvFileLoads loads the smallest env file of the README, so the
// README cannot show a file that the strict loader rejects.
func TestReadmeEnvFileLoads(t *testing.T) {
	t.Setenv("SENTRY_EXAMPLE_TOKEN", "tok-1")
	raw, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, sec, ok := strings.Cut(string(raw), "## Env file reference")
	if !ok {
		t.Fatal("README has no env file reference")
	}
	_, block, ok := strings.Cut(sec, "```yaml\n")
	block, _, ok2 := strings.Cut(block, "```")
	if !ok || !ok2 {
		t.Fatal("env file reference has no yaml block")
	}
	dir := t.TempDir()
	envs := filepath.Join(dir, "envs.yaml")
	if err := os.WriteFile(envs, []byte(block), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "c.yaml")
	if err := os.WriteFile(p, []byte(fmt.Sprintf("listen: 127.0.0.1:8093\nenvs_file: %s\n%s", envs, mainCfg)), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(p, LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if e := c.Envs["staging"]; e.Instance != "sentry-example" || e.Projects["my-ui"] != "staging" {
		t.Errorf("staging = %+v", e)
	}
}
