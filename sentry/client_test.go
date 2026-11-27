package sentry

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testToken = "sntryu_test-token-value"

func testClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := NewClient(Instance{URL: srv.URL, Org: "example-org"}, testToken, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestClientSendsTokenAndOrgPath(t *testing.T) {
	var gotAuth, gotPath, gotEnv string
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath, gotEnv = r.Header.Get("Authorization"), r.URL.Path, r.URL.Query().Get("environment")
		if r.Method != http.MethodGet {
			t.Errorf("method %s", r.Method)
		}
		w.Write([]byte(`{"eventID":"e1","contexts":{"trace":{"trace_id":"abc"}}}`))
	})
	ev, err := c.LatestEvent(context.Background(), "100123", "example-production")
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer "+testToken || gotPath != "/api/0/organizations/example-org/issues/100123/events/latest/" || gotEnv != "example-production" {
		t.Errorf("auth %q path %q env %q", gotAuth, gotPath, gotEnv)
	}
	if ev.EventID != "e1" || ev.Contexts.Trace.TraceID != "abc" {
		t.Errorf("event = %+v", ev)
	}
}

func TestClientNotFoundAndErrors(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/issues/1/"):
			w.WriteHeader(404)
			w.Write([]byte(`{"detail":"No matching event found."}`))
		case strings.Contains(r.URL.Path, "/issues/2/"):
			w.WriteHeader(403)
			w.Write([]byte(`{"detail":"token ` + testToken + ` lacks scope"}`))
		default:
			http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
		}
	})
	if _, err := c.GetIssue(context.Background(), "1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("404: %v", err)
	}
	_, err := c.GetIssue(context.Background(), "2")
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") || strings.Contains(err.Error(), testToken) {
		t.Errorf("403: %v", err)
	}
	if _, err := c.GetIssue(context.Background(), "3"); err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Errorf("redirect followed: %v", err)
	}
}

func TestClientProjectIDsExactSlug(t *testing.T) {
	calls := 0
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		// The search matches by substring; only the exact slug counts.
		w.Write([]byte(`[{"id":"71","slug":"example-backend-worker"},{"id":"70","slug":"example-backend"}]`))
	})
	ids, err := c.ProjectIDs(context.Background(), []string{"example-backend", "example-backend"})
	if err != nil || strings.Join(ids, ",") != "70,70" || calls != 1 {
		t.Errorf("ids %v err %v calls %d", ids, err, calls)
	}
	if _, err := c.ProjectIDs(context.Background(), []string{"nope"}); err == nil {
		t.Error("unknown project accepted")
	}
}
