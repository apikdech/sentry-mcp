package sentry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const maxBodyBytes = 32 << 20 // a trace of a long run can be large

// ErrNotFound is a 404 from Sentry.
var ErrNotFound = errors.New("not found in Sentry")

// Client reads one Sentry organization with a read-only token. It only
// sends GET requests.
type Client struct {
	base  string // https://host/api/0/organizations/<org>
	host  string
	token string
	http  *http.Client

	mu         sync.Mutex
	projectIDs map[string]string // slug -> id, filled on demand
}

// NewClient returns a client for an instance.
func NewClient(in Instance, token string, timeout time.Duration) (*Client, error) {
	u, err := url.Parse(in.URL)
	if err != nil || u.Host == "" {
		return nil, errors.New("sentry: invalid url")
	}
	return &Client{
		base:  strings.TrimRight(in.URL, "/") + "/api/0/organizations/" + url.PathEscape(in.Org),
		host:  strings.ToLower(u.Hostname()),
		token: token,
		http: &http.Client{
			Timeout: timeout,
			// Never follow redirects: they would carry the token along.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		projectIDs: map[string]string{},
	}, nil
}

// Host is the instance's host name, for matching issue links.
func (c *Client) Host() string { return c.host }

// get sends GET base+path?q and decodes the JSON answer into out.
func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	target := c.base + path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return errors.New("sentry: build request failed")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("sentry: request failed: %s", c.scrub(err.Error()))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return fmt.Errorf("sentry: read response failed: %s", c.scrub(err.Error()))
	}
	if len(data) > maxBodyBytes {
		return errors.New("sentry: response too large")
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(data, &e)
		msg := c.scrub(cut(e.Detail, 300))
		if resp.StatusCode == http.StatusNotFound {
			return fmt.Errorf("%w: %s", ErrNotFound, msg)
		}
		return fmt.Errorf("sentry: HTTP %d: %s", resp.StatusCode, msg)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return errors.New("sentry: unreadable response")
	}
	return nil
}

func (c *Client) scrub(s string) string {
	if c.token == "" {
		return s
	}
	return strings.ReplaceAll(s, c.token, "[redacted]")
}

// ProjectIDs returns the numeric IDs of the given project slugs. The
// organization may have many projects, so each slug is searched by name.
func (c *Client) ProjectIDs(ctx context.Context, slugs []string) ([]string, error) {
	var ids []string
	for _, slug := range slugs {
		c.mu.Lock()
		id, ok := c.projectIDs[slug]
		c.mu.Unlock()
		if !ok {
			var ps []struct {
				ID   string `json:"id"`
				Slug string `json:"slug"`
			}
			if err := c.get(ctx, "/projects/", url.Values{"query": {slug}, "per_page": {"100"}}, &ps); err != nil {
				return nil, err
			}
			for _, p := range ps {
				if p.Slug == slug {
					id = p.ID
				}
			}
			if id == "" {
				return nil, fmt.Errorf("sentry: project %q not found", slug)
			}
			c.mu.Lock()
			c.projectIDs[slug] = id
			c.mu.Unlock()
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// Issue is the part of a Sentry issue (group) the tools use.
type Issue struct {
	ID            string `json:"id"`
	ShortID       string `json:"shortId"`
	Title         string `json:"title"`
	Culprit       string `json:"culprit"`
	Level         string `json:"level"`
	Status        string `json:"status"`
	IssueCategory string `json:"issueCategory"`
	Count         string `json:"count"`
	UserCount     int    `json:"userCount"`
	FirstSeen     string `json:"firstSeen"`
	LastSeen      string `json:"lastSeen"`
	Permalink     string `json:"permalink"`
	Project       struct {
		Slug string `json:"slug"`
	} `json:"project"`
}

// ResolveShortID returns the issue ID of a short ID such as EXAMPLE-APP-123.
func (c *Client) ResolveShortID(ctx context.Context, short string) (string, error) {
	var r struct {
		GroupID string `json:"groupId"`
	}
	if err := c.get(ctx, "/shortids/"+url.PathEscape(short)+"/", nil, &r); err != nil {
		return "", err
	}
	return r.GroupID, nil
}

// GetIssue returns one issue.
func (c *Client) GetIssue(ctx context.Context, id string) (*Issue, error) {
	var is Issue
	if err := c.get(ctx, "/issues/"+url.PathEscape(id)+"/", nil, &is); err != nil {
		return nil, err
	}
	return &is, nil
}

// ListIssues lists issues of the projects in one Sentry environment.
func (c *Client) ListIssues(ctx context.Context, projectIDs []string, environment, query, sort string, from, to time.Time, limit int) ([]Issue, error) {
	q := url.Values{
		"project":     projectIDs,
		"environment": {environment},
		"query":       {query},
		"sort":        {sort},
		"start":       {from.UTC().Format(time.RFC3339)},
		"end":         {to.UTC().Format(time.RFC3339)},
		"limit":       {fmt.Sprint(limit)},
	}
	var out []Issue
	if err := c.get(ctx, "/issues/", q, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Event is the part of an event the tools use. Entries stay raw: their
// data shape depends on the type.
type Event struct {
	EventID      string `json:"eventID"`
	DateCreated  string `json:"dateCreated"`
	DateReceived string `json:"dateReceived"` // performance events have no dateCreated
	Message      string `json:"message"`
	// Occurrence holds the details of a performance issue (N+1, slow query).
	Occurrence *struct {
		EvidenceDisplay []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"evidenceDisplay"`
		EvidenceData map[string]json.RawMessage `json:"evidenceData"`
	} `json:"occurrence"`
	Release *struct {
		Version string `json:"version"`
	} `json:"release"`
	Tags []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"tags"`
	Contexts struct {
		Trace struct {
			TraceID string `json:"trace_id"`
		} `json:"trace"`
	} `json:"contexts"`
	Entries []struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	} `json:"entries"`
}

// LatestEvent returns the latest event of an issue in a Sentry environment.
// ErrNotFound means the issue has no event in that environment.
func (c *Client) LatestEvent(ctx context.Context, issueID, environment string) (*Event, error) {
	var ev Event
	if err := c.get(ctx, "/issues/"+url.PathEscape(issueID)+"/events/latest/", url.Values{"environment": {environment}}, &ev); err != nil {
		return nil, err
	}
	return &ev, nil
}

// TraceMeta is the summary Sentry keeps of a trace.
type TraceMeta struct {
	ErrorsCount            int     `json:"errorsCount"`
	PerformanceIssuesCount int     `json:"performanceIssuesCount"`
	SpansCount             float64 `json:"spansCount"`
}

// TraceNode is a span or an error of a trace tree (/trace/<id>/).
type TraceNode struct {
	EventType      string      `json:"event_type"` // span or error
	Op             string      `json:"op"`
	Description    string      `json:"description"`
	ProjectSlug    string      `json:"project_slug"`
	Duration       float64     `json:"duration"` // ms
	StartTimestamp float64     `json:"start_timestamp"`
	EndTimestamp   float64     `json:"end_timestamp"`
	IsTransaction  bool        `json:"is_transaction"`
	Transaction    string      `json:"transaction"`
	ShortID        string      `json:"short_id"`
	Level          string      `json:"level"`
	Culprit        string      `json:"culprit"`
	Errors         []TraceNode `json:"errors"`
	Children       []TraceNode `json:"children"`
}

// Trace returns the meta and the tree of a trace within the last window.
func (c *Client) Trace(ctx context.Context, traceID string, window time.Duration) (*TraceMeta, []TraceNode, error) {
	period := fmt.Sprintf("%dh", int(window.Hours()))
	var meta TraceMeta
	if err := c.get(ctx, "/trace-meta/"+url.PathEscape(traceID)+"/", url.Values{"statsPeriod": {period}}, &meta); err != nil {
		return nil, nil, err
	}
	var tree []TraceNode
	if err := c.get(ctx, "/trace/"+url.PathEscape(traceID)+"/", url.Values{"statsPeriod": {period}, "project": {"-1"}}, &tree); err != nil {
		return nil, nil, err
	}
	return &meta, tree, nil
}

func cut(s string, n int) string {
	r := []rune(s)
	if n <= 0 || len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
