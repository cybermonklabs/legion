package answerreply_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/answerreply"
	"github.com/sjawhar/envoy/listenerwire"
)

var reply = answerreply.Reply{
	Origin:  listenerwire.AnswerOrigin{Recipient: "role:reviewer", Delivery: "delivery-1", Route: listenerwire.AnswerMessageReply, Origin: "msg-1"},
	Attempt: 1,
	Body:    "The answer.",
}

type bearer string

func (b bearer) Transport(base http.RoundTripper) http.RoundTripper {
	return roundTrip(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+string(b))
		return base.RoundTrip(req)
	})
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type answer struct {
	status int
	header string
	body   string
}

type scripted struct {
	mu      sync.Mutex
	answers []answer
	urls    []string
	bodies  []string
}

func (s *scripted) RoundTrip(req *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.urls, s.bodies = append(s.urls, req.URL.String()), append(s.bodies, string(raw))
	a := s.answers[min(len(s.urls), len(s.answers))-1]
	resp := &http.Response{StatusCode: a.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(a.body)), Request: req}
	if a.header != "" {
		resp.Header.Set(answerreply.ReplayedHeader, a.header)
	}
	return resp, nil
}

func (s *scripted) sent() ([]string, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.urls...), append([]string(nil), s.bodies...)
}

func TestAReplyFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		elsewhere.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"stolen"}`)
	}))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, other.URL+"/api/v1/messages/msg-1/reply", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	_, err := answerreply.Client{BaseURL: srv.URL}.Post(context.Background(), bearer("recipient-token"), reply)
	var refused *answerreply.StatusError
	if !errors.As(err, &refused) || refused.Status != http.StatusTemporaryRedirect || !refused.Final() {
		t.Fatalf("a redirect answered %v; want a final refusal with status 307", err)
	}
	if n := elsewhere.Load(); n != 0 {
		t.Fatalf("the redirect's target got %d requests with the recipient's credential; want none", n)
	}
}

func TestAReplyGoesOverTLSOrToThisHost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		base  string
		plain bool
		sends bool
	}{
		{"https://dispatch.example", false, true},
		{"http://127.0.0.1:8080", false, true},
		{"http://[::1]:8080", false, true},
		{"http://localhost:8080", false, true},
		{"http://dispatch.example", false, false},
		{"http://10.0.0.7:8080", false, false},
		{"http://dispatch.example", true, true},
		{"ftp://dispatch.example", true, false},
		{"https://someone@dispatch.example", false, false},
		{"https://dispatch.example/?q=1", false, false},
	} {
		s := &scripted{answers: []answer{{status: http.StatusCreated, body: `{"id":"post-1"}`}}}
		c := answerreply.Client{BaseURL: tc.base, PlainHTTP: tc.plain, HTTP: &http.Client{Transport: s}}
		_, err := c.Post(context.Background(), bearer("recipient-token"), reply)
		urls, _ := s.sent()
		if (err == nil) != tc.sends || (len(urls) > 0) != tc.sends {
			t.Errorf("Dispatch at %s (plain http allowed: %t) answered %v after %d requests; want a reply sent: %t",
				tc.base, tc.plain, err, len(urls), tc.sends)
		}
	}
}

func TestDispatchsAnswerIsChecked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		answers  []answer
		id       string
		replayed bool
		final    int
		wantErr  string
		tries    int
	}{
		{name: "a new post", answers: []answer{{http.StatusCreated, "", `{"id":"post-1"}`}}, id: "post-1", tries: 1},
		{name: "a replay", answers: []answer{{http.StatusOK, answerreply.Replayed, `{"id":"post-1"}`}}, id: "post-1", replayed: true, tries: 1},
		{name: "200 without the replay marker", answers: []answer{{http.StatusOK, "", `{"id":"post-1"}`}}, wantErr: `not "?1"`, tries: 1},
		{name: "200 with another marker", answers: []answer{{http.StatusOK, "yes", `{"id":"post-1"}`}}, wantErr: `not "?1"`, tries: 1},
		{name: "no post id", answers: []answer{{http.StatusCreated, "", `{}`}}, wantErr: "names no post id", tries: 1},
		{name: "no JSON", answers: []answer{{http.StatusCreated, "", `posted`}}, wantErr: "no JSON object", tries: 1},
		{name: "a refusal", answers: []answer{{http.StatusConflict, "", `{"code":"ANSWER_KEY_OTHER_TARGET"}`}}, final: http.StatusConflict, tries: 1},
		{name: "a server error, then the post", answers: []answer{{http.StatusServiceUnavailable, "", `busy`}, {http.StatusCreated, "", `{"id":"post-1"}`}},
			id: "post-1", tries: 2},
	} {
		s := &scripted{answers: tc.answers}
		posted, err := answerreply.Client{BaseURL: "https://dispatch.example", HTTP: &http.Client{Transport: s}}.
			Post(context.Background(), bearer("recipient-token"), reply)
		urls, bodies := s.sent()
		if len(urls) != tc.tries {
			t.Errorf("%s: %d requests; want %d", tc.name, len(urls), tc.tries)
		}
		for i := range bodies {
			if bodies[i] != bodies[0] || urls[i] != "https://dispatch.example/api/v1/messages/msg-1/reply" {
				t.Errorf("%s: request %d was %s %s; want the first request's body at the origin's reply route", tc.name, i+1, urls[i], bodies[i])
			}
		}
		var refused *answerreply.StatusError
		switch {
		case tc.final != 0:
			if !errors.As(err, &refused) || refused.Status != tc.final || !refused.Final() {
				t.Errorf("%s: answered %v; want a final refusal with status %d", tc.name, err, tc.final)
			}
		case tc.wantErr != "":
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || errors.As(err, &refused) {
				t.Errorf("%s: answered %+v, %v; want an error that says %q and is no refusal", tc.name, posted, err, tc.wantErr)
			}
		case err != nil || posted.ID != tc.id || posted.Replayed != tc.replayed:
			t.Errorf("%s: answered %+v, %v; want post %s replayed=%t", tc.name, posted, err, tc.id, tc.replayed)
		}
	}
}

func TestAReplyStaysOnItsRoute(t *testing.T) {
	t.Parallel()
	for _, origin := range []string{"..", ".", "a/b", "msg-1?x=1", "msg 1", "%2e%2e"} {
		o := reply.Origin
		o.Origin = origin
		if route, _, err := answerreply.Request(answerreply.Reply{Origin: o, Attempt: 1, Body: "x"}); err == nil {
			t.Errorf("the origin %q makes the route %s; want it refused", origin, route)
		}
	}
	route, body, err := answerreply.Request(reply)
	if err != nil || route != "/api/v1/messages/msg-1/reply" || body.AnswerKey != reply.Origin.Key() {
		t.Fatalf("the origin msg-1 makes %s with key %s (%v); want /api/v1/messages/msg-1/reply with key %s",
			route, body.AnswerKey, err, reply.Origin.Key())
	}
}
