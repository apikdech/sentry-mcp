package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/apikdech/sentry-mcp/sentry"
)

const checkEnvs = `defaults: {repo: example-backend, namespace_field: ns.kw, time_field: "@timestamp"}
repos: {example-backend: {}}
envs:
  beta:
    index: "x-*"
    namespace: b
    sentry: {instance: sentry-example, projects: {zeta-be: beta, alpha-be: beta}}
  production:
    index: "p-*"
    namespace: p
    sentry: {instance: sentry-example-prod, projects: {example-api: production}}
`

const checkInstances = `instances:
  sentry-example: {url: "https://sentry.example.com", org: example-org, token_env: CHECK_TOKEN_A}
  sentry-example-prod: {url: "https://sentry-prod.example.com", org: o, token_env: CHECK_TOKEN_B}
`

func loadCheckConfig(t *testing.T) *sentry.Config {
	t.Helper()
	dir := t.TempDir()
	envs := filepath.Join(dir, "envs.yaml")
	require.NoError(t, os.WriteFile(envs, []byte(checkEnvs), 0o600))
	p := filepath.Join(dir, "c.yaml")
	body := fmt.Sprintf("envs_file: %s\n%s", envs, checkInstances)
	require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	cfg, err := sentry.LoadConfig(p, sentry.LoadOptions{Lenient: true})
	require.NoError(t, err)
	return cfg
}

type probeSearcher struct {
	sentry.Searcher
	err   error
	slugs *[]string
}

func (p probeSearcher) ProjectIDs(_ context.Context, slugs []string) ([]string, error) {
	if p.slugs != nil {
		*p.slugs = slugs
	}
	return nil, p.err
}

func TestCheckReportsPerInstance(t *testing.T) {
	t.Setenv("CHECK_TOKEN_A", "tok-a-s3cret")
	t.Setenv("CHECK_TOKEN_B", "tok-b-s3cret")
	cfg := loadCheckConfig(t)
	var got []string
	clients := map[string]sentry.Searcher{
		"sentry-example":      probeSearcher{slugs: &got},
		"sentry-example-prod": probeSearcher{err: fmt.Errorf("sentry: HTTP 401: bad token tok-b-s3cret")},
	}
	var out bytes.Buffer
	code := runCheck(cfg, clients, nil, &out)
	assert.Equal(t, 1, code)
	assert.Contains(t, out.String(), "ok   sentry-example\n")
	assert.Contains(t, out.String(), "fail sentry-example-prod: ")
	assert.Contains(t, out.String(), "401")
	assert.NotContains(t, out.String(), "s3cret")
	assert.Equal(t, []string{"alpha-be", "zeta-be"}, got)
}

func TestCheckListsTurnedOffInstances(t *testing.T) {
	t.Setenv("CHECK_TOKEN_A", "tok-a-s3cret")
	os.Unsetenv("CHECK_TOKEN_B")
	cfg := loadCheckConfig(t)
	var out bytes.Buffer
	code := runCheck(cfg, map[string]sentry.Searcher{"sentry-example": probeSearcher{}}, nil, &out)
	assert.Equal(t, 0, code)
	assert.Contains(t, out.String(), "ok   sentry-example\n")
	assert.Contains(t, out.String(), "off  sentry-example-prod: no credentials\n")
}

// An instance whose client cannot be built is a fail line on stdout; the
// check goes on with the other instances.
func TestCheckReportsClientBuildError(t *testing.T) {
	t.Setenv("CHECK_TOKEN_A", "tok-a-s3cret")
	t.Setenv("CHECK_TOKEN_B", "tok-b-s3cret")
	cfg := loadCheckConfig(t)
	bad := cfg.Instances["sentry-example-prod"]
	bad.URL = "not a url"
	cfg.Instances["sentry-example-prod"] = bad
	clients, buildErrs := buildClients(cfg)
	require.Contains(t, buildErrs, "sentry-example-prod")
	require.Contains(t, clients, "sentry-example")
	clients["sentry-example"] = probeSearcher{} // no network in the test
	var out bytes.Buffer
	code := runCheck(cfg, clients, buildErrs, &out)
	assert.Equal(t, 1, code)
	assert.Contains(t, out.String(), "ok   sentry-example\n")
	assert.Contains(t, out.String(), "fail sentry-example-prod: sentry: invalid url\n")
	assert.NotContains(t, out.String(), "s3cret")
}
