// Package sentry implements sentry-mcp: a read-only Sentry MCP sidecar
// for an agent. Every call names an env; the env file fixes the
// Sentry instance and the exact (project, environment) pairs it may read.
package sentry

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"sort"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/apikdech/sentry-mcp/envfile"
)

const (
	defaultTokenEnv       = "SENTRY_MCP_TOKEN"
	defaultMaxIssues      = 10
	defaultMaxFrames      = 12
	defaultMaxSpans       = 10
	defaultMaxValueChars  = 600
	defaultMaxResultBytes = 60000
	defaultTimeout        = 20 * time.Second
	defaultMaxWindow      = 14 * 24 * time.Hour
)

// Config is sentry-mcp's configuration.
type Config struct {
	Listen    string               `yaml:"listen"`
	TokenEnv  string               `yaml:"token_env"`
	EnvsFile  string               `yaml:"envs_file"`
	Instances map[string]Instance  `yaml:"instances"`
	Limits    Limits               `yaml:"limits"`
	Envs      map[string]EnvTarget `yaml:"-"`
	tokens    map[string]string
	disabled  []string
}

// Instance is one Sentry server and organization. The API token comes from
// the variable TokenEnv names.
type Instance struct {
	URL      string `yaml:"url"`
	Org      string `yaml:"org"`
	TokenEnv string `yaml:"token_env"`
}

// Limits bound every answer.
type Limits struct {
	MaxIssues      int           `yaml:"max_issues"`
	MaxFrames      int           `yaml:"max_frames"`
	MaxSpans       int           `yaml:"max_spans"`
	MaxValueChars  int           `yaml:"max_value_chars"`
	MaxResultBytes int           `yaml:"max_result_bytes"`
	Timeout        time.Duration `yaml:"timeout"`
	MaxWindow      time.Duration `yaml:"max_window"`
}

// EnvTarget is what an env may read: one instance and its projects, each
// with the Sentry environment it has in this env.
type EnvTarget struct {
	Instance string
	Projects map[string]string // project slug -> Sentry environment
}

// ProjectSlugs returns the env's projects, sorted.
func (e EnvTarget) ProjectSlugs() []string { return sortedKeys(e.Projects) }

// Token returns the API token of an instance, resolved at load time.
func (c *Config) Token(instance string) string { return c.tokens[instance] }

// LoadOptions tunes LoadConfig.
type LoadOptions struct {
	// Lenient is for local use (--stdio): listen is not required, and an
	// instance whose token variable is unset is turned off with a warning
	// instead of failing the load.
	Lenient bool
}

// Disabled returns the instances turned off in lenient mode because their
// token variable is unset, sorted.
func (c *Config) Disabled() []string { return c.disabled }

// LoadConfig reads and validates the YAML file at path and the env file it
// names, and resolves the instance tokens. Errors never contain a token.
func LoadConfig(path string, opts LoadOptions) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("sentry-mcp config: %w", err)
	}
	defer f.Close()
	var c Config
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("sentry-mcp config %s: %w", path, err)
	}
	c.applyDefaults()
	if err := c.validate(opts); err != nil {
		return nil, fmt.Errorf("sentry-mcp config %s: %w", path, err)
	}
	return &c, nil
}

func (c *Config) applyDefaults() {
	if c.TokenEnv == "" {
		c.TokenEnv = defaultTokenEnv
	}
	l := &c.Limits
	for _, d := range []struct {
		v   *int
		def int
	}{{&l.MaxIssues, defaultMaxIssues}, {&l.MaxFrames, defaultMaxFrames}, {&l.MaxSpans, defaultMaxSpans},
		{&l.MaxValueChars, defaultMaxValueChars}, {&l.MaxResultBytes, defaultMaxResultBytes}} {
		if *d.v == 0 {
			*d.v = d.def
		}
	}
	if l.Timeout == 0 {
		l.Timeout = defaultTimeout
	}
	if l.MaxWindow == 0 {
		l.MaxWindow = defaultMaxWindow
	}
}

func (c *Config) validate(opts LoadOptions) error {
	if c.Listen == "" && !opts.Lenient {
		return errors.New("listen is required")
	}
	if len(c.Instances) == 0 {
		return errors.New("instances: at least one Sentry instance is required")
	}
	c.tokens = map[string]string{}
	for _, name := range sortedKeys(c.Instances) {
		in := c.Instances[name]
		u, err := url.Parse(in.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("instances.%s.url must be an https URL with a host", name)
		}
		if in.Org == "" {
			return fmt.Errorf("instances.%s.org is required", name)
		}
		if in.TokenEnv == "" && !opts.Lenient {
			return fmt.Errorf("instances.%s.token_env is required", name)
		}
		tok := ""
		if in.TokenEnv != "" {
			tok = os.Getenv(in.TokenEnv)
		}
		if tok == "" && opts.Lenient {
			if in.TokenEnv == "" {
				fmt.Fprintf(os.Stderr, "sentry-mcp: instance %s is off: it has no token_env\n", name)
			} else {
				fmt.Fprintf(os.Stderr, "sentry-mcp: instance %s is off: environment variable %s is unset or empty\n", name, in.TokenEnv)
			}
			c.disabled = append(c.disabled, name)
			continue
		}
		if tok == "" {
			return fmt.Errorf("instances.%s.token_env: environment variable %s is unset or empty", name, in.TokenEnv)
		}
		c.tokens[name] = tok
	}
	l := c.Limits
	if l.MaxIssues < 0 || l.MaxFrames < 0 || l.MaxSpans < 0 || l.MaxValueChars < 0 || l.MaxResultBytes < 0 || l.Timeout < 0 || l.MaxWindow < 0 {
		return errors.New("limits must be positive")
	}
	if c.EnvsFile == "" {
		return errors.New("envs_file is required")
	}
	file, err := envfile.Load(c.EnvsFile)
	if err != nil {
		return fmt.Errorf("envs_file: %w", err)
	}
	c.Envs = map[string]EnvTarget{}
	for _, name := range file.EnvNames() {
		s := file.Envs[name].Sentry
		if s == nil {
			continue
		}
		if slices.Contains(c.disabled, s.Instance) {
			continue
		}
		if _, ok := c.Instances[s.Instance]; !ok {
			return fmt.Errorf("envs_file: envs.%s.sentry.instance: unknown instance %q; instances: %v", name, s.Instance, sortedKeys(c.Instances))
		}
		projects := make(map[string]string, len(s.Projects))
		for p, e := range s.Projects {
			projects[p] = e
		}
		c.Envs[name] = EnvTarget{Instance: s.Instance, Projects: projects}
	}
	for _, name := range c.disabled {
		delete(c.Instances, name)
	}
	if len(c.Envs) == 0 && !opts.Lenient {
		return errors.New("envs_file: no env has a sentry block")
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
