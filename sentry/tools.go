package sentry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Version is the server version that MCP clients see. The release build
// sets it with -ldflags "-X github.com/apikdech/sentry-mcp/sentry.Version=<version>".
var Version = "dev"

// Searcher is the read-only Sentry surface the tools use; *Client
// implements it.
type Searcher interface {
	Host() string
	ProjectIDs(ctx context.Context, slugs []string) ([]string, error)
	ResolveShortID(ctx context.Context, short string) (string, error)
	GetIssue(ctx context.Context, id string) (*Issue, error)
	ListIssues(ctx context.Context, projectIDs []string, environment, query, sort string, from, to time.Time, limit int) ([]Issue, error)
	LatestEvent(ctx context.Context, issueID, environment string) (*Event, error)
	Trace(ctx context.Context, traceID string, window time.Duration) (*TraceMeta, []TraceNode, error)
}

type issuesInput struct {
	Env   string `json:"env,omitempty" jsonschema:"environment (required); one of the envs listed in the description"`
	Query string `json:"query,omitempty" jsonschema:"Sentry search, for example is:unresolved or a text; default is:unresolved"`
	From  string `json:"from,omitempty" jsonschema:"start: RFC 3339 or now-<N>(s|m|h|d); default now-24h"`
	To    string `json:"to,omitempty" jsonschema:"end: RFC 3339 or now; default now"`
	Sort  string `json:"sort,omitempty" jsonschema:"date (last seen, default), freq (most events) or new (first seen)"`
}

type issueInput struct {
	Env   string `json:"env,omitempty" jsonschema:"environment; required unless issue is a Sentry issue link (then the tool finds the env)"`
	Issue string `json:"issue,omitempty" jsonschema:"issue short ID (EXAMPLE-APP-123), numeric ID or Sentry issue URL"`
}

type traceInput struct {
	Env     string `json:"env,omitempty" jsonschema:"environment (required)"`
	TraceID string `json:"trace_id,omitempty" jsonschema:"32 hex characters (the otelTraceID of the logs)"`
}

type issueRow struct {
	ShortID     string `json:"short_id"`
	Title       string `json:"title"`
	Culprit     string `json:"culprit,omitempty"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Level       string `json:"level,omitempty"`
	Category    string `json:"category,omitempty"`
	Count       int    `json:"count"`
	Users       int    `json:"users"`
	FirstSeen   string `json:"first_seen"`
	LastSeen    string `json:"last_seen"`
}

type issuesOutput struct {
	Issues    []issueRow `json:"issues"`
	Truncated bool       `json:"truncated,omitempty"`
	Note      string     `json:"note,omitempty"`
}

type eventOut struct {
	ID          string            `json:"id"`
	Time        string            `json:"time"`
	Release     string            `json:"release,omitempty"`
	Commit      string            `json:"commit,omitempty"`
	Message     string            `json:"message,omitempty"`
	Evidence    []string          `json:"evidence,omitempty"`
	Exceptions  []string          `json:"exceptions,omitempty"`
	Frames      []string          `json:"frames,omitempty"`
	TraceID     string            `json:"trace_id,omitempty"`
	Tags        map[string]string `json:"tags,omitempty"`
	Request     string            `json:"request,omitempty"`
	Breadcrumbs []string          `json:"breadcrumbs,omitempty"`
}

type issueOutput struct {
	Env    string   `json:"env"`
	AlsoIn []string `json:"also_in,omitempty"` // other envs where the issue has events
	issueRow
	Status string    `json:"status,omitempty"`
	Link   string    `json:"link,omitempty"`
	Event  *eventOut `json:"latest_event,omitempty"`
	Next   string    `json:"next,omitempty"`
}

type spanOut struct {
	Op          string  `json:"op"`
	Description string  `json:"description,omitempty"`
	Project     string  `json:"project"`
	DurationMS  float64 `json:"duration_ms"`
	SelfMS      float64 `json:"self_ms"`
}

type repeatOut struct {
	Op          string  `json:"op"`
	Description string  `json:"description"`
	Count       int     `json:"count"`
	TotalMS     float64 `json:"total_ms"`
}

type opOut struct {
	Category string  `json:"category"`
	Spans    int     `json:"spans"`
	TotalMS  float64 `json:"self_ms"`
}

type traceOutput struct {
	TraceID           string      `json:"trace_id"`
	DurationMS        float64     `json:"duration_ms"`
	Spans             int         `json:"spans"`
	ErrorCount        int         `json:"errors_count"`
	PerformanceIssues int         `json:"performance_issues"`
	Projects          []string    `json:"projects"`
	Root              string      `json:"root,omitempty"`
	Errors            []string    `json:"errors,omitempty"`
	SlowestSelf       []spanOut   `json:"slowest_by_self_time,omitempty"`
	Repeated          []repeatOut `json:"repeated_calls,omitempty"`
	ByCategory        []opOut     `json:"self_time_by_category,omitempty"`
	Note              string      `json:"note,omitempty"`
}

// NewServer returns the MCP server. clients holds a Searcher per instance.
// It panics if an env's instance has none.
func NewServer(cfg *Config, clients map[string]Searcher, now func() time.Time, log *slog.Logger) *mcp.Server {
	for name, e := range cfg.Envs {
		if clients[e.Instance] == nil {
			panic(fmt.Sprintf("sentry: env %s: no client for instance %q", name, e.Instance))
		}
	}
	t := &toolset{cfg: cfg, clients: clients, now: now, log: log}
	envs := t.envList()
	srv := mcp.NewServer(&mcp.Implementation{Name: "sentry-mcp", Version: Version}, nil)
	mcp.AddTool(srv, &mcp.Tool{
		Name: "issues",
		Description: fmt.Sprintf("List Sentry issues (errors and performance issues) of an env, newest last-seen first. env is required; "+
			"only the env's projects and Sentry environments are read. Envs: %s. At most %d issues. Window at most %s.", envs, cfg.Limits.MaxIssues, cfg.Limits.MaxWindow),
	}, t.issues)
	mcp.AddTool(srv, &mcp.Tool{
		Name: "issue",
		Description: "One Sentry issue with its latest event in the env: exception, our own stack frames (file:line function), " +
			"release and commit, trace_id, request_id, the last breadcrumbs, and the next step. User data, cookies and headers are removed. " +
			"With a Sentry issue link, env may be left out: the tool finds the env and returns it. Envs: " + envs + ".",
	}, t.issue)
	mcp.AddTool(srv, &mcp.Tool{
		Name: "trace",
		Description: fmt.Sprintf("Summary of a trace for performance: total time, the spans with the most self time, repeated calls "+
			"(N+1 candidates), self time per category, and the errors. Use the trace_id of an issue or the otelTraceID of a log line. Envs: %s.", envs),
	}, t.trace)
	return srv
}

type toolset struct {
	cfg     *Config
	clients map[string]Searcher
	now     func() time.Time
	log     *slog.Logger
}

func (t *toolset) envList() string {
	var parts []string
	for _, name := range sortedKeys(t.cfg.Envs) {
		e := t.cfg.Envs[name]
		var ps []string
		for _, p := range e.ProjectSlugs() {
			ps = append(ps, p+"@"+e.Projects[p])
		}
		parts = append(parts, fmt.Sprintf("%s (%s: %s)", name, e.Instance, strings.Join(ps, ", ")))
	}
	return strings.Join(parts, "; ")
}

const noEnvsMsg = "no env is set up: give an instance its token, then run `sentry-mcp check`"

func (t *toolset) target(env string) (EnvTarget, Searcher, error) {
	if len(t.cfg.Envs) == 0 {
		return EnvTarget{}, nil, errors.New(noEnvsMsg)
	}
	names := strings.Join(sortedKeys(t.cfg.Envs), ", ")
	if env == "" {
		return EnvTarget{}, nil, fmt.Errorf("env is required; envs with Sentry: %s", names)
	}
	e, ok := t.cfg.Envs[env]
	if !ok {
		return EnvTarget{}, nil, fmt.Errorf("env %q has no Sentry; envs with Sentry: %s", env, names)
	}
	return e, t.clients[e.Instance], nil
}

func (t *toolset) logCall(tool, env, arg string, start time.Time, err error) {
	attrs := []any{"tool", tool, "env", env, "arg", cut(arg, 120), "duration", time.Since(start).Round(time.Millisecond).String()}
	if err != nil {
		attrs = append(attrs, "err", err.Error())
	}
	t.log.Info("tool call", attrs...)
}

func (t *toolset) issues(ctx context.Context, _ *mcp.CallToolRequest, in issuesInput) (_ *mcp.CallToolResult, out issuesOutput, err error) {
	start := time.Now()
	defer func() { t.logCall("issues", in.Env, in.Query, start, err) }()
	e, s, err := t.target(in.Env)
	if err != nil {
		return nil, out, err
	}
	from := in.From
	if from == "" {
		from = "now-24h"
	}
	w, err := ParseWindow(from, in.To, t.now(), t.cfg.Limits.MaxWindow)
	if err != nil {
		return nil, out, err
	}
	sortBy := in.Sort
	if sortBy == "" {
		sortBy = "date"
	}
	if sortBy != "date" && sortBy != "freq" && sortBy != "new" {
		return nil, out, fmt.Errorf("sort must be date, freq or new, got %q", in.Sort)
	}
	query := in.Query
	if query == "" {
		query = "is:unresolved"
	}
	limit := t.cfg.Limits.MaxIssues
	// One request per Sentry environment, with only the projects that have
	// it in this env: the exact (project, environment) pairs, never a
	// cross product.
	byEnv := map[string][]string{}
	for p, env := range e.Projects {
		byEnv[env] = append(byEnv[env], p)
	}
	for _, env := range sortedKeys(byEnv) {
		slugs := byEnv[env]
		sort.Strings(slugs)
		ids, err := s.ProjectIDs(ctx, slugs)
		if err != nil {
			return nil, out, err
		}
		list, err := s.ListIssues(ctx, ids, env, query, sortBy, w.From, w.To, limit+1)
		if err != nil {
			return nil, out, err
		}
		for _, is := range list {
			out.Issues = append(out.Issues, row(is, env))
		}
	}
	sort.SliceStable(out.Issues, func(i, j int) bool {
		a, b := out.Issues[i], out.Issues[j]
		switch sortBy {
		case "freq":
			return a.Count > b.Count
		case "new":
			return a.FirstSeen > b.FirstSeen
		}
		return a.LastSeen > b.LastSeen
	})
	if len(out.Issues) > limit {
		out.Issues, out.Truncated = out.Issues[:limit], true
	}
	if out.Issues == nil {
		out.Issues = []issueRow{}
		out.Note = "no issues in this window for the env's projects"
	}
	return nil, out, nil
}

func row(is Issue, env string) issueRow {
	n, _ := strconv.Atoi(is.Count)
	return issueRow{
		ShortID: is.ShortID, Title: cut(is.Title, 200), Culprit: cut(is.Culprit, 200), Project: is.Project.Slug,
		Environment: env, Level: is.Level, Category: is.IssueCategory, Count: n, Users: is.UserCount,
		FirstSeen: is.FirstSeen, LastSeen: is.LastSeen,
	}
}

var (
	shortIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*-[A-Za-z0-9]+$`)
	digitsRe  = regexp.MustCompile(`^[0-9]+$`)
	issuePath = regexp.MustCompile(`/issues/([0-9]+|[A-Za-z0-9][A-Za-z0-9_-]*-[A-Za-z0-9]+)(?:/|$)`)
	commitRe  = regexp.MustCompile(`\+([0-9a-f]{7,40})$`)
)

// resolveIssue turns a short ID, numeric ID or issue URL into an issue ID.
func resolveIssue(ctx context.Context, s Searcher, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		u, err := url.Parse(ref)
		if err != nil {
			return "", errors.New("issue: invalid URL")
		}
		if !strings.EqualFold(u.Hostname(), s.Host()) {
			return "", fmt.Errorf("issue: the link is on %s, but this env's Sentry is %s", u.Hostname(), s.Host())
		}
		m := issuePath.FindStringSubmatch(u.Path)
		if m == nil {
			return "", errors.New("issue: the link is not a Sentry issue link")
		}
		ref = m[1]
	}
	switch {
	case digitsRe.MatchString(ref):
		return ref, nil
	case shortIDRe.MatchString(ref):
		return s.ResolveShortID(ctx, strings.ToUpper(ref))
	}
	return "", fmt.Errorf("issue: %q is not a short ID, numeric ID or Sentry issue URL", ref)
}

func (t *toolset) issue(ctx context.Context, _ *mcp.CallToolRequest, in issueInput) (_ *mcp.CallToolResult, out issueOutput, err error) {
	start := time.Now()
	defer func() { t.logCall("issue", in.Env, in.Issue, start, err) }()
	if in.Env == "" {
		if len(t.cfg.Envs) == 0 {
			return nil, out, errors.New(noEnvsMsg)
		}
		out, err = t.issueFromLink(ctx, in.Issue)
		return nil, out, err
	}
	e, s, err := t.target(in.Env)
	if err != nil {
		return nil, out, err
	}
	id, err := resolveIssue(ctx, s, in.Issue)
	if err != nil {
		return nil, out, err
	}
	is, err := s.GetIssue(ctx, id)
	if err != nil {
		return nil, out, err
	}
	env, ok := e.Projects[is.Project.Slug]
	if !ok {
		return nil, out, fmt.Errorf("issue %s is in project %s, which is not a project of env %s (%s)", is.ShortID, is.Project.Slug, in.Env, strings.Join(e.ProjectSlugs(), ", "))
	}
	ev, err := s.LatestEvent(ctx, id, env)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, out, err
	}
	return nil, t.issueOut(in.Env, is, env, ev), nil
}

// issueFromLink finds the env of a Sentry issue link: the instance by the
// link's host, the envs that map the issue's project, and of those the one
// whose Sentry environment has the latest event.
func (t *toolset) issueFromLink(ctx context.Context, ref string) (issueOutput, error) {
	ref = strings.TrimSpace(ref)
	if !strings.HasPrefix(ref, "http://") && !strings.HasPrefix(ref, "https://") {
		return issueOutput{}, fmt.Errorf("env is required unless issue is a Sentry issue link; envs with Sentry: %s", strings.Join(sortedKeys(t.cfg.Envs), ", "))
	}
	u, err := url.Parse(ref)
	if err != nil {
		return issueOutput{}, errors.New("issue: invalid URL")
	}
	host := strings.ToLower(u.Hostname())
	var envs []string
	var s Searcher
	for _, name := range sortedKeys(t.cfg.Envs) {
		c := t.clients[t.cfg.Envs[name].Instance]
		if strings.EqualFold(c.Host(), host) {
			envs, s = append(envs, name), c
		}
	}
	if s == nil {
		return issueOutput{}, fmt.Errorf("no env uses Sentry at %s", host)
	}
	id, err := resolveIssue(ctx, s, ref)
	if err != nil {
		return issueOutput{}, err
	}
	is, err := s.GetIssue(ctx, id)
	if err != nil {
		return issueOutput{}, err
	}
	type hit struct {
		env, environment string
		ev               *Event
	}
	var mapped, found []hit
	for _, name := range envs {
		environment, ok := t.cfg.Envs[name].Projects[is.Project.Slug]
		if !ok {
			continue
		}
		h := hit{env: name, environment: environment}
		mapped = append(mapped, h)
		ev, err := s.LatestEvent(ctx, id, environment)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return issueOutput{}, err
		}
		h.ev = ev
		found = append(found, h)
	}
	if len(mapped) == 0 {
		return issueOutput{}, fmt.Errorf("issue %s is in project %s, which no env maps", is.ShortID, is.Project.Slug)
	}
	if len(found) == 0 {
		return t.issueOut(mapped[0].env, is, mapped[0].environment, nil), nil
	}
	sort.SliceStable(found, func(i, j int) bool { return eventTime(found[i].ev) > eventTime(found[j].ev) })
	out := t.issueOut(found[0].env, is, found[0].environment, found[0].ev)
	for _, h := range found[1:] {
		out.AlsoIn = append(out.AlsoIn, h.env)
	}
	return out, nil
}

func eventTime(ev *Event) string {
	if ev.DateCreated != "" {
		return ev.DateCreated
	}
	return ev.DateReceived
}

// issueOut shapes an issue and its latest event (nil: none in environment).
func (t *toolset) issueOut(env string, is *Issue, environment string, ev *Event) issueOutput {
	out := issueOutput{Env: env, issueRow: row(*is, environment), Status: is.Status, Link: is.Permalink}
	if ev == nil {
		out.Next = fmt.Sprintf("issue %s has no event in Sentry environment %s (env %s); it happened in another environment", is.ShortID, environment, env)
		return out
	}
	out.Event = t.shapeEvent(ev)
	out.Next = nextHint(env, out.Event)
	t.capIssue(&out)
	return out
}

// tagAllow are the event tags worth showing; others (user, IP, cookies) are
// dropped.
var tagAllow = map[string]bool{
	"request_id": true, "transaction": true, "url": true, "chatbot_slug": true, "organization_slug": true,
	"server_name": true, "logger": true, "handled": true, "mechanism": true, "browser.name": true, "os.name": true,
}

func (t *toolset) shapeEvent(ev *Event) *eventOut {
	l := t.cfg.Limits
	o := &eventOut{ID: ev.EventID, Time: ev.DateCreated, Message: cut(ev.Message, l.MaxValueChars)}
	if o.Time == "" {
		o.Time = ev.DateReceived
	}
	if oc := ev.Occurrence; oc != nil {
		for _, d := range oc.EvidenceDisplay {
			o.Evidence = append(o.Evidence, cut(d.Name+": "+d.Value, l.MaxValueChars))
		}
		// The parts of evidenceData that say what repeats; span IDs are noise.
		for _, k := range []string{"parentSpan", "numPatternRepetitions", "numberRepeatingSpans", "repeatingSpansCompact"} {
			if v, ok := oc.EvidenceData[k]; ok {
				s := string(v)
				var str string
				if json.Unmarshal(v, &str) == nil {
					s = str
				}
				o.Evidence = append(o.Evidence, cut(k+": "+s, l.MaxValueChars))
			}
		}
	}
	if ev.Release != nil {
		o.Release = ev.Release.Version
		if m := commitRe.FindStringSubmatch(o.Release); m != nil {
			o.Commit = m[1]
		}
	}
	if tid := ev.Contexts.Trace.TraceID; tid != "" && strings.Trim(tid, "0") != "" {
		o.TraceID = tid
	}
	for _, tg := range ev.Tags {
		if !tagAllow[tg.Key] {
			continue
		}
		if o.Tags == nil {
			o.Tags = map[string]string{}
		}
		v := tg.Value
		if tg.Key == "url" {
			v = stripQuery(v)
		}
		o.Tags[tg.Key] = cut(v, 300)
	}
	for _, en := range ev.Entries {
		switch en.Type {
		case "exception":
			o.Exceptions, o.Frames = exceptions(en.Data, l.MaxValueChars, l.MaxFrames)
		case "message":
			if o.Message == "" {
				var m struct {
					Formatted string `json:"formatted"`
				}
				_ = json.Unmarshal(en.Data, &m)
				o.Message = cut(m.Formatted, l.MaxValueChars)
			}
		case "request":
			var r struct {
				Method string `json:"method"`
				URL    string `json:"url"`
			}
			_ = json.Unmarshal(en.Data, &r)
			if r.URL != "" {
				o.Request = strings.TrimSpace(r.Method + " " + stripQuery(r.URL))
			}
		case "breadcrumbs":
			o.Breadcrumbs = breadcrumbs(en.Data, 5)
		}
	}
	return o
}

// exceptions returns "Type: value" per exception (outermost last, as Sentry
// orders them) and the frames of our own code of the last one, innermost
// last. Without in-app frames it keeps the last 3 frames.
func exceptions(raw json.RawMessage, maxChars, maxFrames int) ([]string, []string) {
	var d struct {
		Values []struct {
			Type       string `json:"type"`
			Value      string `json:"value"`
			Stacktrace *struct {
				Frames []struct {
					Filename string `json:"filename"`
					Function string `json:"function"`
					LineNo   int    `json:"lineNo"`
					InApp    bool   `json:"inApp"`
				} `json:"frames"`
			} `json:"stacktrace"`
		} `json:"values"`
	}
	if json.Unmarshal(raw, &d) != nil || len(d.Values) == 0 {
		return nil, nil
	}
	var exc, frames []string
	for _, v := range d.Values {
		exc = append(exc, cut(strings.TrimSpace(v.Type+": "+v.Value), maxChars))
	}
	last := d.Values[len(d.Values)-1]
	if last.Stacktrace == nil {
		return exc, nil
	}
	fs := last.Stacktrace.Frames
	var picked []string
	for _, f := range fs {
		if f.InApp {
			picked = append(picked, fmt.Sprintf("%s:%d %s", f.Filename, f.LineNo, f.Function))
		}
	}
	if len(picked) == 0 {
		for _, f := range fs[max(0, len(fs)-3):] {
			picked = append(picked, fmt.Sprintf("%s:%d %s (library)", f.Filename, f.LineNo, f.Function))
		}
	}
	if len(picked) > maxFrames {
		picked = picked[len(picked)-maxFrames:]
	}
	frames = picked
	return exc, frames
}

func breadcrumbs(raw json.RawMessage, n int) []string {
	var d struct {
		Values []struct {
			Timestamp string `json:"timestamp"`
			Level     string `json:"level"`
			Category  string `json:"category"`
			Message   string `json:"message"`
		} `json:"values"`
	}
	if json.Unmarshal(raw, &d) != nil {
		return nil
	}
	vs := d.Values[max(0, len(d.Values)-n):]
	var out []string
	for _, v := range vs {
		out = append(out, cut(strings.TrimSpace(fmt.Sprintf("%s %s %s: %s", v.Timestamp, v.Level, v.Category, v.Message)), 200))
	}
	return out
}

func stripQuery(s string) string {
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		return s[:i]
	}
	return s
}

func nextHint(env string, ev *eventOut) string {
	around := "the event time"
	if ev.Time != "" {
		around = ev.Time
	}
	if ev.TraceID == "" {
		return fmt.Sprintf("no trace ID: search the logs of env %s around %s for the error text", env, around)
	}
	return fmt.Sprintf("search the logs of env %s for otelTraceID %s (a request has the same ID in the logs; a background job "+
		"usually has none, then search around %s for the error text), and call trace for its timing", env, ev.TraceID, around)
}

// capIssue drops breadcrumbs, then frames, until the answer fits.
func (t *toolset) capIssue(o *issueOutput) {
	size := func() int { b, _ := json.Marshal(o); return len(b) }
	for size() > t.cfg.Limits.MaxResultBytes && o.Event != nil {
		switch {
		case len(o.Event.Breadcrumbs) > 0:
			o.Event.Breadcrumbs = o.Event.Breadcrumbs[1:]
		case len(o.Event.Frames) > 3:
			o.Event.Frames = o.Event.Frames[1:]
		default:
			o.Event.Message = cut(o.Event.Message, 200)
			return
		}
	}
}

var traceIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (t *toolset) trace(ctx context.Context, _ *mcp.CallToolRequest, in traceInput) (_ *mcp.CallToolResult, out traceOutput, err error) {
	start := time.Now()
	defer func() { t.logCall("trace", in.Env, in.TraceID, start, err) }()
	e, s, err := t.target(in.Env)
	if err != nil {
		return nil, out, err
	}
	id := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(in.TraceID), "-", ""))
	if !traceIDRe.MatchString(id) || strings.Trim(id, "0") == "" {
		return nil, out, fmt.Errorf("trace_id must be 32 hex characters, got %q", in.TraceID)
	}
	meta, tree, err := s.Trace(ctx, id, t.cfg.Limits.MaxWindow)
	if err != nil {
		return nil, out, err
	}
	out = summarizeTrace(id, meta, tree, t.cfg.Limits)
	inEnv := false
	for _, p := range out.Projects {
		if _, ok := e.Projects[p]; ok {
			inEnv = true
		}
	}
	if !inEnv {
		if len(out.Projects) == 0 {
			return nil, traceOutput{}, fmt.Errorf("trace %s not found in Sentry in the last %s", id, t.cfg.Limits.MaxWindow)
		}
		return nil, traceOutput{}, fmt.Errorf("trace %s touches no project of env %s (it has %s)", id, in.Env, strings.Join(out.Projects, ", "))
	}
	return nil, out, nil
}

var (
	normNumRe  = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F-]{27}\b|\b[0-9]+\b|'[^']*'`)
	normSpaces = regexp.MustCompile(`\s+`)
)

// normDesc turns a span description into a pattern: query strings, UUIDs,
// numbers and quoted literals become ?.
func normDesc(s string) string {
	s = stripQuery(s)
	s = normNumRe.ReplaceAllString(s, "?")
	return cut(normSpaces.ReplaceAllString(s, " "), 160)
}

func category(op string) string {
	if i := strings.IndexAny(op, ".:"); i > 0 {
		op = op[:i]
	}
	switch op {
	case "db", "cache", "http", "gen_ai", "redis", "queue":
		return op
	}
	return "app"
}

func summarizeTrace(id string, meta *TraceMeta, roots []TraceNode, l Limits) traceOutput {
	out := traceOutput{TraceID: id}
	if meta != nil {
		out.ErrorCount, out.PerformanceIssues = meta.ErrorsCount, meta.PerformanceIssuesCount
	}
	projects := map[string]bool{}
	var spans []spanOut
	repeats := map[[2]string]*repeatOut{}
	cats := map[string]*opOut{}
	var minStart, maxEnd float64
	var walk func(n TraceNode)
	walk = func(n TraceNode) {
		if n.ProjectSlug != "" {
			projects[n.ProjectSlug] = true
		}
		for _, er := range n.Errors {
			out.Errors = append(out.Errors, errLine(er))
		}
		if n.EventType == "error" {
			out.Errors = append(out.Errors, errLine(n))
		} else {
			childSum := 0.0
			for _, c := range n.Children {
				if c.EventType != "error" {
					childSum += c.Duration
				}
			}
			self := max(0, n.Duration-childSum)
			desc := stripQuery(n.Description)
			if desc == n.Op {
				desc = ""
			}
			spans = append(spans, spanOut{Op: n.Op, Description: cut(desc, 200), Project: n.ProjectSlug, DurationMS: round(n.Duration), SelfMS: round(self)})
			c := category(n.Op)
			if cats[c] == nil {
				cats[c] = &opOut{Category: c}
			}
			cats[c].Spans++
			cats[c].TotalMS += self
			if c != "app" {
				k := [2]string{n.Op, normDesc(n.Description)}
				if repeats[k] == nil {
					repeats[k] = &repeatOut{Op: n.Op, Description: k[1]}
				}
				repeats[k].Count++
				repeats[k].TotalMS += n.Duration
			}
			if n.StartTimestamp > 0 && (minStart == 0 || n.StartTimestamp < minStart) {
				minStart = n.StartTimestamp
			}
			if end := n.EndTimestamp; end > maxEnd {
				maxEnd = end
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, r := range roots {
		walk(r)
		if out.Root == "" && r.EventType != "error" {
			out.Root = strings.TrimSpace(fmt.Sprintf("%s %s (%s)", r.Op, cut(stripQuery(r.Transaction), 120), r.ProjectSlug))
		}
	}
	out.Spans = len(spans)
	if maxEnd > minStart && minStart > 0 {
		out.DurationMS = round((maxEnd - minStart) * 1000)
	}
	for p := range projects {
		out.Projects = append(out.Projects, p)
	}
	sort.Strings(out.Projects)
	sort.SliceStable(spans, func(i, j int) bool { return spans[i].SelfMS > spans[j].SelfMS })
	out.SlowestSelf = spans[:min(len(spans), l.MaxSpans)]
	for _, r := range repeats {
		if r.Count >= 3 {
			r.TotalMS = round(r.TotalMS)
			out.Repeated = append(out.Repeated, *r)
		}
	}
	sort.Slice(out.Repeated, func(i, j int) bool { return out.Repeated[i].TotalMS > out.Repeated[j].TotalMS })
	out.Repeated = out.Repeated[:min(len(out.Repeated), 5)]
	for _, c := range cats {
		c.TotalMS = round(c.TotalMS)
		out.ByCategory = append(out.ByCategory, *c)
	}
	sort.Slice(out.ByCategory, func(i, j int) bool { return out.ByCategory[i].TotalMS > out.ByCategory[j].TotalMS })
	if len(out.Errors) > 5 {
		out.Errors = out.Errors[:5]
	}
	if out.Spans == 0 && len(out.Errors) > 0 {
		out.Note = "the trace has errors but no spans: the service does not send performance data for it"
	}
	return out
}

func errLine(n TraceNode) string {
	return cut(strings.TrimSpace(fmt.Sprintf("%s %s (%s): %s", n.ShortID, n.Level, n.ProjectSlug, n.Description)), 300)
}

func round(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }
