package dispatch

//ci:reads packages/daemon/internal/intake/testdata/dispatch-readback/* TestTheClientReadsOneStoredEventByItsIssueAndID reads the feed answers a real Dispatch served through ../intake/testdata

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/cipherclient"
)

// feedCapture is one answer of Dispatch's event feed to GET /api/v1/issues/{key}/events?ids={id},
// as a real Dispatch served it: intake's testdata/dispatch-readback, whose README names each file,
// the build that served it and the write that made its event.
func feedCapture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "intake", "testdata", "dispatch-readback", name))
	if err != nil {
		t.Fatalf("read the capture %s: %v", name, err)
	}
	return body
}

// capturedFeedEvent is the one event of a captured feed answer, in the bytes Dispatch served.
func capturedFeedEvent(t *testing.T, name string) json.RawMessage {
	t.Helper()
	var events []json.RawMessage
	if err := json.Unmarshal(feedCapture(t, name), &events); err != nil || len(events) != 1 {
		t.Fatalf("the capture %s holds %d events (%v), want one", name, len(events), err)
	}
	return events[0]
}

// withoutField is event, a JSON object, with key taken out; the event must hold key, so the key is
// the whole of the change.
func withoutField(t *testing.T, event json.RawMessage, key string) []byte {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(event, &fields); err != nil {
		t.Fatalf("read the event %s: %v", event, err)
	}
	if _, ok := fields[key]; !ok {
		t.Fatalf("the event %s holds no %s to take out", event, key)
	}
	delete(fields, key)
	changed, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("write the changed event: %v", err)
	}
	return changed
}

// feedRequest is one request a stand-in of Dispatch's event feed was sent: its method, path, query
// and body, and the DPoP proof it carried.
type feedRequest struct {
	method, path, query, body, proof string
}

func (r feedRequest) String() string {
	return fmt.Sprintf("%s %s?%s with a body of %d bytes", r.method, r.path, r.query, len(r.body))
}

// feedServer is a stand-in Dispatch that answers every request through answer, the attempt's
// number among them counted from 1, and keeps each request it was sent.
type feedServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []feedRequest
}

func newFeedServer(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, attempt int)) *feedServer {
	t.Helper()
	feed := &feedServer{}
	feed.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request's body: %v", err)
		}
		feed.mu.Lock()
		feed.requests = append(feed.requests, feedRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, body: string(body),
			proof: r.Header.Get("DPoP")})
		attempt := len(feed.requests)
		feed.mu.Unlock()
		answer(w, r, attempt)
	}))
	t.Cleanup(feed.Close)
	return feed
}

func (f *feedServer) sent() []feedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]feedRequest(nil), f.requests...)
}

// answering answers every request with status and body, a JSON document.
func answering(status int, body []byte) func(w http.ResponseWriter, r *http.Request, attempt int) {
	return func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
}

// requireOneRead fails t unless feed was sent exactly one request, the read of event id of issue
// key: GET /api/v1/issues/{key}/events?ids={id}, with no other query and no body.
func requireOneRead(t *testing.T, feed *feedServer, key string, id int64) {
	t.Helper()
	want := feedRequest{method: http.MethodGet, path: "/api/v1/issues/" + key + "/events", query: fmt.Sprintf("ids=%d", id)}
	if sent := feed.sent(); len(sent) != 1 || sent[0].method != want.method || sent[0].path != want.path || sent[0].query != want.query || sent[0].body != "" {
		t.Errorf("Dispatch was sent %v, want only %v", sent, want)
	}
}

// The daemon reads one stored Dispatch event back by its issue and its id (R1 of
// dispatch://INFRA-6845): GET /api/v1/issues/{key}/events?ids={id} and nothing more, which Dispatch
// answers with a bare array of the issue's events of that id, `[]` for an id it does not store, an
// id of another issue and an issue nobody holds (the captures not-stored-id and not-stored-issue).
// One event of the id and the issue asked is a hit; `[]` is a miss; every other answer is a failed
// read, an error that is neither, since it is no evidence either way (D-4): one event of another id
// or of another issue, two events, `null`, a body that is no array, an event that names no id or no
// issue, a status that is not 2xx, and a redirect, which the read does not follow, so a redirect to
// an answer of `[]` reads as no miss. An id below 1 names no event Dispatch stores and is refused
// with no request. The read through the signing transport the daemon's broker path wraps is one
// IssueEvent call (D-21): Dispatch's `use_dpop_nonce` challenge and the retry with its nonce are
// two attempts at the server, and the read is a hit.
func TestTheClientReadsOneStoredEventByItsIssueAndID(t *testing.T) {
	ctx := context.Background()
	updated := capturedFeedEvent(t, "issue-updated.ids.json") // event 4 of ACME-1
	created := capturedFeedEvent(t, "issue-created.ids.json") // event 3 of ACME-1

	t.Run("one event of the id and the issue asked is a hit", func(t *testing.T) {
		feed := newFeedServer(t, answering(http.StatusOK, feedCapture(t, "issue-updated.ids.json")))
		event, found, err := New(feed.URL, BearerTransport(dispatchToken, nil)).IssueEvent(ctx, "ACME-1", 4)
		if err != nil || !found || !bytes.Equal(event, updated) {
			t.Errorf("IssueEvent(ACME-1, 4) = %s, %t, %v; want the stored event %s, found", event, found, err, updated)
		}
		requireOneRead(t, feed, "ACME-1", 4)
	})

	for _, tc := range []struct {
		name, capture, key string
		id                 int64
	}{
		{name: "an id Dispatch does not store is a miss", capture: "not-stored-id.ids.json", key: "ACME-1", id: 9223372036854775807},
		{name: "an issue nobody holds is a miss", capture: "not-stored-issue.ids.json", key: "ACME-999", id: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			feed := newFeedServer(t, answering(http.StatusOK, feedCapture(t, tc.capture)))
			event, found, err := New(feed.URL, BearerTransport(dispatchToken, nil)).IssueEvent(ctx, tc.key, tc.id)
			if err != nil || found || event != nil {
				t.Errorf("IssueEvent(%s, %d) over Dispatch's [] = %s, %t, %v; want no event, not found, no error", tc.key, tc.id, event, found, err)
			}
			requireOneRead(t, feed, tc.key, tc.id)
		})
	}

	for _, tc := range []struct {
		name   string
		key    string
		id     int64
		status int
		body   []byte
	}{
		{name: "one event of another id", key: "ACME-1", id: 3, status: http.StatusOK, body: feedCapture(t, "issue-updated.ids.json")},
		{name: "one event of another issue", key: "ACME-2", id: 4, status: http.StatusOK, body: feedCapture(t, "issue-updated.ids.json")},
		{name: "two events, the one asked among them", key: "ACME-1", id: 4, status: http.StatusOK,
			body: []byte("[" + string(created) + "," + string(updated) + "]")},
		{name: "null", key: "ACME-1", id: 4, status: http.StatusOK, body: []byte("null")},
		{name: "a body that is no array", key: "ACME-1", id: 4, status: http.StatusOK, body: updated},
		{name: "an event with no id", key: "ACME-1", id: 4, status: http.StatusOK, body: []byte("[" + string(withoutField(t, updated, "id")) + "]")},
		{name: "an event with no issue_key", key: "ACME-1", id: 4, status: http.StatusOK,
			body: []byte("[" + string(withoutField(t, updated, "issue_key")) + "]")},
		{name: "a status that is not 2xx", key: "ACME-1", id: 4, status: http.StatusServiceUnavailable, body: []byte(`{"error":"maintenance"}`)},
	} {
		t.Run(tc.name+" is a failed read", func(t *testing.T) {
			feed := newFeedServer(t, answering(tc.status, tc.body))
			event, found, err := New(feed.URL, BearerTransport(dispatchToken, nil)).IssueEvent(ctx, tc.key, tc.id)
			if err == nil || found || event != nil {
				t.Errorf("IssueEvent(%s, %d) over %d %s = %s, %t, %v; want an error, neither a hit nor a miss", tc.key, tc.id, tc.status, tc.body, event, found, err)
			}
			requireOneRead(t, feed, tc.key, tc.id)
		})
	}

	t.Run("a redirect to an answer of [] is a failed read, not followed", func(t *testing.T) {
		feed := newFeedServer(t, func(w http.ResponseWriter, r *http.Request, _ int) {
			if r.URL.Path == "/elsewhere/events" {
				answering(http.StatusOK, feedCapture(t, "not-stored-id.ids.json"))(w, r, 0)
				return
			}
			w.Header().Set("Location", "/elsewhere/events?ids=4")
			w.WriteHeader(http.StatusTemporaryRedirect)
		})
		event, found, err := New(feed.URL, BearerTransport(dispatchToken, nil)).IssueEvent(ctx, "ACME-1", 4)
		var refusal *Error
		if !errors.As(err, &refusal) || refusal.Status != http.StatusTemporaryRedirect || found || event != nil {
			t.Errorf("IssueEvent(ACME-1, 4) over a 307 to [] = %s, %t, %v; want Dispatch's 307 as an error, neither a hit nor a miss", event, found, err)
		}
		requireOneRead(t, feed, "ACME-1", 4)
	})

	for _, id := range []int64{0, -1} {
		t.Run(fmt.Sprintf("an id of %d is refused with no request", id), func(t *testing.T) {
			feed := newFeedServer(t, answering(http.StatusOK, feedCapture(t, "issue-updated.ids.json")))
			event, found, err := New(feed.URL, BearerTransport(dispatchToken, nil)).IssueEvent(ctx, "ACME-1", id)
			if err == nil || found || event != nil {
				t.Errorf("IssueEvent(ACME-1, %d) = %s, %t, %v; want it refused", id, event, found, err)
			}
			if sent := feed.sent(); len(sent) != 0 {
				t.Errorf("Dispatch was sent %v, want no request", sent)
			}
		})
	}

	t.Run("through the signing transport, one read is two attempts at a nonce challenge and a hit", func(t *testing.T) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("make the test's key: %v", err)
		}
		const nonce = "nonce-of-the-test"
		feed := newFeedServer(t, func(w http.ResponseWriter, r *http.Request, attempt int) {
			if attempt == 1 {
				w.Header().Set("DPoP-Nonce", nonce)
				answering(http.StatusBadRequest, []byte(`{"error":"use_dpop_nonce"}`))(w, r, attempt)
				return
			}
			answering(http.StatusOK, feedCapture(t, "issue-updated.ids.json"))(w, r, attempt)
		})
		event, found, err := New(feed.URL, cipherclient.NewDPoPTransport(key, http.DefaultTransport)).IssueEvent(ctx, "ACME-1", 4)
		if err != nil || !found || !bytes.Equal(event, updated) {
			t.Errorf("IssueEvent(ACME-1, 4) through the signing transport = %s, %t, %v; want the stored event %s, found", event, found, err, updated)
		}
		sent := feed.sent()
		if len(sent) != 2 {
			t.Fatalf("Dispatch was sent %v, want two attempts: the challenged one and its retry", sent)
		}
		for i, request := range sent {
			if request.method != http.MethodGet || request.path != "/api/v1/issues/ACME-1/events" || request.query != "ids=4" || request.body != "" {
				t.Errorf("attempt %d was %v, want GET /api/v1/issues/ACME-1/events?ids=4 with no body", i+1, request)
			}
		}
		if got := proofNonce(t, sent[0].proof); got != "" {
			t.Errorf("the first attempt's proof names the nonce %q, want none: the server had sent none", got)
		}
		if got := proofNonce(t, sent[1].proof); got != nonce {
			t.Errorf("the retry's proof names the nonce %q, want the challenge's %q", got, nonce)
		}
	})
}

// proofNonce is the nonce claim of a DPoP proof, a compact JWS, empty for a proof that names none.
func proofNonce(t *testing.T, proof string) string {
	t.Helper()
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("the DPoP proof %q is no compact JWS", proof)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("read the DPoP proof's payload: %v", err)
	}
	var claims struct {
		Nonce string `json:"nonce"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("read the DPoP proof's claims %s: %v", payload, err)
	}
	return claims.Nonce
}
