package sentry

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	quietLog = slog.New(slog.NewTextHandler(io.Discard, nil))
	fixedNow = time.Date(2026, 11, 26, 17, 0, 0, 0, time.UTC)
)

type listCall struct {
	projectIDs  []string
	environment string
	query, sort string
}

// fakeSentry is an in-memory Searcher. Its shapes follow the Sentry 26.10
// responses described in testdata/NOTES.md.
type fakeSentry struct {
	host      string
	ids       map[string]string // project slug -> id
	shortIDs  map[string]string
	issues    map[string]*Issue
	lists     map[string][]Issue // by environment
	events    map[string]*Event  // by issueID + "@" + environment
	meta      *TraceMeta
	tree      []TraceNode
	listCalls []listCall
}

func (f *fakeSentry) Host() string { return f.host }
func (f *fakeSentry) ProjectIDs(_ context.Context, slugs []string) ([]string, error) {
	var out []string
	for _, s := range slugs {
		out = append(out, f.ids[s])
	}
	return out, nil
}
func (f *fakeSentry) ResolveShortID(_ context.Context, s string) (string, error) {
	if id, ok := f.shortIDs[s]; ok {
		return id, nil
	}
	return "", fmt.Errorf("%w: short id", ErrNotFound)
}
func (f *fakeSentry) GetIssue(_ context.Context, id string) (*Issue, error) {
	if is, ok := f.issues[id]; ok {
		return is, nil
	}
	return nil, fmt.Errorf("%w: issue", ErrNotFound)
}
func (f *fakeSentry) ListIssues(_ context.Context, ids []string, env, q, sort string, _, _ time.Time, _ int) ([]Issue, error) {
	f.listCalls = append(f.listCalls, listCall{ids, env, q, sort})
	return f.lists[env], nil
}
func (f *fakeSentry) LatestEvent(_ context.Context, id, env string) (*Event, error) {
	if ev, ok := f.events[id+"@"+env]; ok {
		return ev, nil
	}
	return nil, fmt.Errorf("%w: No matching event found", ErrNotFound)
}
func (f *fakeSentry) Trace(context.Context, string, time.Duration) (*TraceMeta, []TraceNode, error) {
	return f.meta, f.tree, nil
}

func testConfig() *Config {
	c := &Config{
		Envs: map[string]EnvTarget{
			"elastic-prod": {Instance: "sentry-example", Projects: map[string]string{
				"example-backend": "example-production", "example-worker": "example-production", "example-frontend": "production",
			}},
			"beta": {Instance: "sentry-example", Projects: map[string]string{"other-backend": "beta"}},
		},
	}
	c.applyDefaults()
	return c
}

func issueFixture(id, short, project string) *Issue {
	is := &Issue{ID: id, ShortID: short, Title: "Error appending to list in async Redis", Culprit: "/message",
		Level: "error", Status: "unresolved", IssueCategory: "error", Count: "6", FirstSeen: "2026-10-21T04:20:59Z",
		LastSeen: "2026-11-26T14:54:57Z", Permalink: "https://sentry.example.com/organizations/example-org/issues/" + id + "/"}
	is.Project.Slug = project
	return is
}

func eventFixture(t *testing.T) *Event {
	t.Helper()
	raw := `{
	  "eventID": "c3d9a1e0b7f24e5d8a6b2f1e0d9c8b7a", "dateCreated": "2026-11-26T14:54:57Z", "message": "",
	  "release": {"version": "example-backend@1.2.3+1a2b3c4"},
	  "tags": [{"key":"environment","value":"example-production"},{"key":"request_id","value":"7f3e9a21"},
	           {"key":"url","value":"https://api.example/message?token=s3cret"},{"key":"user.email","value":"a@b.c"},
	           {"key":"server_name","value":"example-api-7d9"}],
	  "contexts": {"trace": {"trace_id": "4bf92f3577b34da6a3ce929d0e0e4736", "span_id": "00f067aa0ba902b7"}},
	  "user": {"email": "a@b.c", "ip_address": "10.0.0.1"},
	  "entries": [
	    {"type": "exception", "data": {"values": [{"type": "ResponseError", "value": "command not allowed when used memory > 'maxmemory'",
	      "stacktrace": {"frames": [
	        {"filename": "starlette/routing.py", "function": "handle", "lineNo": 73, "inApp": false},
	        {"filename": "example_backend/api/message.py", "function": "post_message", "lineNo": 120, "inApp": true},
	        {"filename": "example_backend/cache/redis.py", "function": "append", "lineNo": 44, "inApp": true},
	        {"filename": "redis/asyncio/client.py", "function": "execute", "lineNo": 611, "inApp": false}]}}]}},
	    {"type": "breadcrumbs", "data": {"values": [
	      {"timestamp": "2026-11-26T14:54:56Z", "level": "info", "category": "http", "message": "GET /users/me"},
	      {"timestamp": "2026-11-26T14:54:57Z", "level": "error", "category": "redis", "message": "RPUSH failed"}]}},
	    {"type": "request", "data": {"method": "POST", "url": "https://api.example/message?token=s3cret",
	      "headers": [["Authorization", "Bearer abc"], ["Cookie", "sid=xyz"]], "cookies": [["sid","xyz"]]}}
	  ]}`
	var ev Event
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		t.Fatal(err)
	}
	return &ev
}

func newFake(t *testing.T) *fakeSentry {
	return &fakeSentry{
		host:     "sentry.example.com",
		ids:      map[string]string{"example-backend": "70", "example-worker": "73", "example-frontend": "12", "other-backend": "5"},
		shortIDs: map[string]string{"EXAMPLE-APP-123": "100123", "OTHER-BACKEND-4P6H": "777"},
		issues: map[string]*Issue{
			"100123": issueFixture("100123", "EXAMPLE-APP-123", "example-backend"),
			"777":    issueFixture("777", "OTHER-BACKEND-4P6H", "other-backend"),
		},
		events: map[string]*Event{"100123@example-production": eventFixture(t)},
		lists:  map[string][]Issue{},
	}
}

func connect(t *testing.T, cfg *Config, f *fakeSentry) *mcp.ClientSession {
	t.Helper()
	srv := NewServer(cfg, map[string]Searcher{"sentry-example": f}, func() time.Time { return fixedNow }, quietLog)
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func call(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any, out any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	if !res.IsError && out != nil {
		if err := json.Unmarshal([]byte(sb.String()), out); err != nil {
			t.Fatalf("%s: %v: %s", tool, err, sb.String())
		}
	}
	return sb.String(), res.IsError
}

func TestIssuesQueriesExactPairs(t *testing.T) {
	f := newFake(t)
	a, b := *issueFixture("1", "EXAMPLE-APP-1", "example-backend"), *issueFixture("2", "EXAMPLE-APP-UI-2", "example-frontend")
	a.LastSeen, b.LastSeen = "2026-11-26T10:00:00Z", "2026-11-26T12:00:00Z"
	f.lists["example-production"] = []Issue{a}
	f.lists["production"] = []Issue{b}
	cs := connect(t, testConfig(), f)
	var out issuesOutput
	if text, isErr := call(t, cs, "issues", map[string]any{"env": "elastic-prod"}, &out); isErr {
		t.Fatal(text)
	}
	// One request per Sentry environment, each with only its projects.
	want := []listCall{
		{[]string{"70", "73"}, "example-production", "is:unresolved", "date"},
		{[]string{"12"}, "production", "is:unresolved", "date"},
	}
	if !reflect.DeepEqual(f.listCalls, want) {
		t.Errorf("calls = %+v", f.listCalls)
	}
	if len(out.Issues) != 2 || out.Issues[0].ShortID != "EXAMPLE-APP-UI-2" || out.Issues[0].Environment != "production" || out.Issues[1].Count != 6 {
		t.Errorf("issues = %+v", out.Issues)
	}
}

func TestIssuesRejectsUnknownEnvAndSort(t *testing.T) {
	cs := connect(t, testConfig(), newFake(t))
	if text, isErr := call(t, cs, "issues", map[string]any{"env": "staging"}, nil); !isErr || !strings.Contains(text, `env "staging" has no Sentry`) {
		t.Errorf("unknown env: %s", text)
	}
	if text, isErr := call(t, cs, "issues", map[string]any{"env": "beta", "sort": "x"}, nil); !isErr || !strings.Contains(text, "sort") {
		t.Errorf("bad sort: %s", text)
	}
	if text, isErr := call(t, cs, "issues", map[string]any{"env": "beta", "from": "now-30d"}, nil); !isErr {
		t.Errorf("window over the limit accepted: %s", text)
	}
}

func TestIssueShapesAndRedactsEvent(t *testing.T) {
	cs := connect(t, testConfig(), newFake(t))
	for _, ref := range []string{"EXAMPLE-APP-123", "example-app-123", "100123",
		"https://sentry.example.com/organizations/example-org/issues/100123/?project=70",
		"https://sentry.example.com/organizations/example-org/issues/EXAMPLE-APP-123/events/abc/"} {
		var out issueOutput
		text, isErr := call(t, cs, "issue", map[string]any{"env": "elastic-prod", "issue": ref}, &out)
		if isErr {
			t.Fatalf("%s: %s", ref, text)
		}
		ev := out.Event
		if out.ShortID != "EXAMPLE-APP-123" || out.Environment != "example-production" || ev == nil {
			t.Fatalf("%s: out = %+v", ref, out)
		}
		if ev.Commit != "1a2b3c4" || ev.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" || ev.Tags["request_id"] != "7f3e9a21" {
			t.Errorf("event = %+v", ev)
		}
		wantFrames := []string{"example_backend/api/message.py:120 post_message", "example_backend/cache/redis.py:44 append"}
		if !reflect.DeepEqual(ev.Frames, wantFrames) || len(ev.Exceptions) != 1 || !strings.HasPrefix(ev.Exceptions[0], "ResponseError: command not allowed") {
			t.Errorf("exception = %v, frames = %v", ev.Exceptions, ev.Frames)
		}
		if ev.Request != "POST https://api.example/message" || ev.Tags["url"] != "https://api.example/message" || len(ev.Breadcrumbs) != 2 {
			t.Errorf("request = %q, url = %q, crumbs = %v", ev.Request, ev.Tags["url"], ev.Breadcrumbs)
		}
		for _, secret := range []string{"s3cret", "a@b.c", "10.0.0.1", "Bearer abc", "sid=xyz", "user.email"} {
			if strings.Contains(text, secret) {
				t.Errorf("%s: answer contains %q", ref, secret)
			}
		}
		if !strings.Contains(out.Next, "otelTraceID 4bf92f3577b34da6a3ce929d0e0e4736") {
			t.Errorf("next = %q", out.Next)
		}
	}
}

func TestIssueOutsideEnvIsRefused(t *testing.T) {
	cs := connect(t, testConfig(), newFake(t))
	for _, tc := range []struct{ env, ref, want string }{
		{"elastic-prod", "OTHER-BACKEND-4P6H", "not a project of env elastic-prod"},
		{"elastic-prod", "https://sentry-prod.example.com/organizations/example-org/issues/5/", "the link is on sentry-prod.example.com"},
		{"elastic-prod", "https://sentry.example.com/organizations/x/dashboards/1/", "not a Sentry issue link"},
		{"elastic-prod", "DROP TABLE", "not a short ID"},
	} {
		if text, isErr := call(t, cs, "issue", map[string]any{"env": tc.env, "issue": tc.ref}, nil); !isErr || !strings.Contains(text, tc.want) {
			t.Errorf("%s: %s, want %q", tc.ref, text, tc.want)
		}
	}
}

func TestIssueWithoutEventInEnv(t *testing.T) {
	f := newFake(t)
	delete(f.events, "100123@example-production")
	cs := connect(t, testConfig(), f)
	var out issueOutput
	if text, isErr := call(t, cs, "issue", map[string]any{"env": "elastic-prod", "issue": "EXAMPLE-APP-123"}, &out); isErr {
		t.Fatal(text)
	}
	if out.Event != nil || !strings.Contains(out.Next, "no event in Sentry environment example-production") {
		t.Errorf("out = %+v", out)
	}
}

func span(op, desc, project string, start, dur float64, children ...TraceNode) TraceNode {
	return TraceNode{EventType: "span", Op: op, Description: desc, ProjectSlug: project,
		StartTimestamp: start, EndTimestamp: start + dur/1000, Duration: dur, Children: children}
}

func TestTraceSummary(t *testing.T) {
	f := newFake(t)
	var dbCalls []TraceNode
	for i := 0; i < 4; i++ {
		dbCalls = append(dbCalls, span("db.query", fmt.Sprintf("SELECT * FROM files WHERE id = %d", 100+i), "example-backend", 1000.1, 50))
	}
	llm := span("gen_ai.chat", "chat gpt-4o", "example-backend", 1000.5, 3000)
	step := span("DynamicComponent.run", "DynamicComponent.run", "example-backend", 1000.1, 3300, append(dbCalls, llm)...)
	root := span("http.server", "POST /message", "example-backend", 1000, 3500, step,
		span("http.client", "GET https://connectors.example/users/me?token=s3cret", "example-backend", 1000.05, 100))
	root.Transaction, root.IsTransaction = "POST /message", true
	root.Children = append(root.Children, TraceNode{EventType: "error", ShortID: "EXAMPLE-APP-123", Level: "error", ProjectSlug: "example-backend", Description: "Redis full"})
	f.meta, f.tree = &TraceMeta{ErrorsCount: 1, SpansCount: 8}, []TraceNode{root}
	cs := connect(t, testConfig(), f)
	var out traceOutput
	text, isErr := call(t, cs, "trace", map[string]any{"env": "elastic-prod", "trace_id": "4BF92F35-77B3-4DA6-A3CE-929D0E0E4736"}, &out)
	if isErr {
		t.Fatal(text)
	}
	if strings.Contains(text, "s3cret") {
		t.Error("trace leaks a query string")
	}
	if out.Spans != 8 || out.DurationMS != 3500 || out.ErrorCount != 1 || len(out.Errors) != 1 || !strings.Contains(out.Errors[0], "EXAMPLE-APP-123") {
		t.Errorf("summary = %+v", out)
	}
	// Self time: the LLM call, not its parents, is the slow part.
	if s := out.SlowestSelf[0]; s.Op != "gen_ai.chat" || s.SelfMS != 3000 {
		t.Errorf("slowest = %+v", out.SlowestSelf)
	}
	if len(out.Repeated) != 1 || out.Repeated[0].Count != 4 || out.Repeated[0].Description != "SELECT * FROM files WHERE id = ?" || out.Repeated[0].TotalMS != 200 {
		t.Errorf("repeated = %+v", out.Repeated)
	}
	if out.ByCategory[0].Category != "gen_ai" {
		t.Errorf("by category = %+v", out.ByCategory)
	}
}

func TestTraceOutsideEnvOrMissing(t *testing.T) {
	f := newFake(t)
	f.meta, f.tree = &TraceMeta{}, []TraceNode{span("http.server", "GET /", "other-backend", 1, 10)}
	cs := connect(t, testConfig(), f)
	id := "4bf92f3577b34da6a3ce929d0e0e4736"
	if text, isErr := call(t, cs, "trace", map[string]any{"env": "elastic-prod", "trace_id": id}, nil); !isErr || !strings.Contains(text, "touches no project of env elastic-prod") {
		t.Errorf("other env: %s", text)
	}
	f.tree = nil
	if text, isErr := call(t, cs, "trace", map[string]any{"env": "elastic-prod", "trace_id": id}, nil); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("missing: %s", text)
	}
	for _, bad := range []string{"0", "00000000000000000000000000000000", "xyz"} {
		if text, isErr := call(t, cs, "trace", map[string]any{"env": "elastic-prod", "trace_id": bad}, nil); !isErr || !strings.Contains(text, "32 hex") {
			t.Errorf("%q: %s", bad, text)
		}
	}
}

func TestTraceWithOnlyErrors(t *testing.T) {
	f := newFake(t)
	f.meta = &TraceMeta{ErrorsCount: 1}
	f.tree = []TraceNode{{EventType: "error", ShortID: "EXAMPLE-APP-123", Level: "error", ProjectSlug: "example-backend", Description: "Redis full"}}
	cs := connect(t, testConfig(), f)
	var out traceOutput
	if text, isErr := call(t, cs, "trace", map[string]any{"env": "elastic-prod", "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736"}, &out); isErr {
		t.Fatal(text)
	}
	if out.Spans != 0 || len(out.Errors) != 1 || !strings.Contains(out.Note, "no spans") {
		t.Errorf("out = %+v", out)
	}
}

// A performance issue (N+1) event has no dateCreated and keeps its details
// in occurrence (Sentry 26.10).
func TestIssuePerformanceEvidence(t *testing.T) {
	f := newFake(t)
	f.shortIDs["EXAMPLE-APP-1ST"] = "100456"
	is := issueFixture("100456", "EXAMPLE-APP-1ST", "example-backend")
	is.Title, is.IssueCategory = "N+1 Query", "db_query"
	f.issues["100456"] = is
	var ev Event
	raw := `{"eventID": "200c5f46", "dateReceived": "2026-11-26T16:33:20.252101Z",
	  "contexts": {"trace": {"trace_id": "9e8f7a6b5c4d4e3f8a2b1c0d9e8f7a6b"}},
	  "occurrence": {"evidenceDisplay": [{"name": "Offending Spans", "value": "db - connect", "important": true}],
	    "evidenceData": {"op": "db", "parentSpan": "POST /v2/files/upload", "numPatternRepetitions": 12,
	      "repeatingSpansCompact": ["connect"], "offenderSpanIds": ["a", "b"]}},
	  "entries": [{"type": "spans", "data": []}]}`
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		t.Fatal(err)
	}
	f.events["100456@example-production"] = &ev
	cs := connect(t, testConfig(), f)
	var out issueOutput
	if text, isErr := call(t, cs, "issue", map[string]any{"env": "elastic-prod", "issue": "EXAMPLE-APP-1ST"}, &out); isErr {
		t.Fatal(text)
	}
	if out.Event.Time != "2026-11-26T16:33:20.252101Z" || strings.Contains(out.Next, "around  ") {
		t.Errorf("time = %q, next = %q", out.Event.Time, out.Next)
	}
	want := []string{"Offending Spans: db - connect", "parentSpan: POST /v2/files/upload", "numPatternRepetitions: 12", `repeatingSpansCompact: ["connect"]`}
	if !reflect.DeepEqual(out.Event.Evidence, want) {
		t.Errorf("evidence = %q", out.Event.Evidence)
	}
}

// With a link and no env, issue finds the env: the instance by host, then
// the envs that map the issue's project, then the one with the latest event.
func TestIssueLinkWithoutEnvFindsEnv(t *testing.T) {
	f := newFake(t)
	cfg := testConfig()
	cfg.Envs["elastic-dev"] = EnvTarget{Instance: "sentry-example", Projects: map[string]string{"example-backend": "example-development"}}
	older := eventFixture(t)
	older.DateCreated = "2026-11-20T00:00:00Z"
	f.events["100123@example-development"] = older
	cs := connect(t, cfg, f)
	var out issueOutput
	link := "https://sentry.example.com/organizations/example-org/issues/100123/"
	if text, isErr := call(t, cs, "issue", map[string]any{"issue": link}, &out); isErr {
		t.Fatal(text)
	}
	if out.Env != "elastic-prod" || out.Environment != "example-production" || len(out.AlsoIn) != 1 || out.AlsoIn[0] != "elastic-dev" {
		t.Errorf("env = %q, environment = %q, also in %v", out.Env, out.Environment, out.AlsoIn)
	}
	// Without a link, env stays required: a short ID names no instance.
	if text, isErr := call(t, cs, "issue", map[string]any{"issue": "EXAMPLE-APP-123"}, nil); !isErr || !strings.Contains(text, "env is required") {
		t.Errorf("short ID without env: %s", text)
	}
	// A link on a host that no env uses.
	if text, isErr := call(t, cs, "issue", map[string]any{"issue": "https://unknown.example.org/organizations/x/issues/1/"}, nil); !isErr || !strings.Contains(text, "no env uses Sentry at unknown.example.org") {
		t.Errorf("unknown host: %s", text)
	}
	// A project that no env maps.
	if text, isErr := call(t, cs, "issue", map[string]any{"issue": "https://sentry.example.com/organizations/example-org/issues/777/"}, nil); isErr {
		t.Errorf("beta project: %s", text)
	}
}

func TestNewServerWithNoEnvs(t *testing.T) {
	cfg := &Config{Envs: map[string]EnvTarget{}}
	cfg.applyDefaults()
	cs := connect(t, cfg, newFake(t))
	for tool, args := range map[string]map[string]any{
		"issues": {"env": "beta"},
		"issue":  {"issue": "https://sentry.example.com/organizations/o/issues/1/"},
		"trace":  {"env": "beta", "trace_id": strings.Repeat("a", 32)},
	} {
		text, isErr := call(t, cs, tool, args, nil)
		if !isErr || !strings.Contains(text, "no env is set up: give an instance its token, then run `sentry-mcp check`") {
			t.Errorf("%s: isErr=%v text=%q", tool, isErr, text)
		}
	}
}
