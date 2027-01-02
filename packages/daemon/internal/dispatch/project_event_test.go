package dispatch

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cipherclient"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/dispatchtest"
)

func requireOneLogRead(t *testing.T, feed *feedServer, id int64) {
	t.Helper()
	want := feedRequest{method: http.MethodGet, path: "/api/v2/events", query: fmt.Sprintf("after=%d&limit=1", id-1)}
	if sent := feed.sent(); len(sent) != 1 || sent[0].method != want.method || sent[0].path != want.path || sent[0].query != want.query || sent[0].body != "" {
		t.Errorf("Dispatch was sent %v, want only %v", sent, want)
	}
}

func TestTheClientReadsOneProjectEventByItsID(t *testing.T) {
	ctx := context.Background()
	updated := capturedFeedEvent(t, "project-updated.log.json")
	var stored struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(updated, &stored); err != nil || stored.ID < 2 {
		t.Fatalf("read the captured project update's id: %d, %v; want at least 2", stored.ID, err)
	}
	id := stored.ID
	changedEvent := func(field, value string) []byte {
		object := func(capture any) (map[string]any, bool) {
			event, ok := capture.(map[string]any)
			return event, ok
		}
		return dispatchtest.RawPage([]byte("[" + string(changedCapture(t, updated, object, field, json.RawMessage(value))) + "]"))
	}

	t.Run("one event of the id asked is a hit", func(t *testing.T) {
		feed := newFeedServer(t, answering(http.StatusOK, feedPage(t, "project-updated.log.json")))
		event, found, err := New(feed.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ProjectEvent(ctx, "ACME", id)
		if err != nil || !found || !bytes.Equal(event, updated) {
			t.Errorf("ProjectEvent(ACME, %d) = %s, %t, %v; want the stored event %s, found", id, event, found, err, updated)
		}
		requireOneLogRead(t, feed, id)
	})

	t.Run("a gap below the horizon is a miss", func(t *testing.T) {
		feed := newFeedServer(t, answering(http.StatusOK, feedPage(t, "log-gap.json")))
		event, found, err := New(feed.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ProjectEvent(ctx, "ACME", id-1)
		if err != nil || found || event != nil {
			t.Errorf("ProjectEvent(ACME, %d) over the gap = %s, %t, %v; want no event, not found, no error", id-1, event, found, err)
		}
		requireOneLogRead(t, feed, id-1)
	})

	for _, tc := range []struct {
		name   string
		status int
		body   []byte
	}{
		{name: "an empty page", status: http.StatusOK, body: feedPage(t, "log-beyond-horizon.json")},
		{name: "a place after the log's end", status: http.StatusBadRequest,
			body: []byte(`{"type":"about:blank","title":"Bad Request","status":400,"detail":"after names no place of this log","code":"POSITION_INVALID"}`)},
	} {
		t.Run(tc.name+" is beyond the horizon, not a miss", func(t *testing.T) {
			const beyond = int64(9223372036854775807)
			feed := newFeedServer(t, answering(tc.status, tc.body))
			event, found, err := New(feed.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ProjectEvent(ctx, "ACME", beyond)
			if !errors.Is(err, ErrEventBeyondHorizon) || found || event != nil {
				t.Errorf("ProjectEvent(ACME, %d) over %d = %s, %t, %v; want ErrEventBeyondHorizon, neither a hit nor a miss", beyond, tc.status, event, found, err)
			}
			requireOneLogRead(t, feed, beyond)
		})
	}

	for _, tc := range []struct {
		name   string
		id     int64
		status int
		body   []byte
	}{
		{name: "null", id: id, status: http.StatusOK, body: dispatchtest.RawPage([]byte("null"))},
		{name: "a body that is no array", id: id, status: http.StatusOK, body: dispatchtest.RawPage(updated)},
		{name: "two events", id: id, status: http.StatusOK, body: dispatchtest.RawPage([]byte("[" + string(updated) + "," + string(updated) + "]"))},
		{name: "an event with no id", id: id, status: http.StatusOK, body: dispatchtest.RawPage([]byte("[" + string(withoutField(t, updated, "id")) + "]"))},
		{name: "an event with a null id", id: id, status: http.StatusOK, body: changedEvent("id", "null")},
		{name: "an event with a malformed id", id: id, status: http.StatusOK, body: changedEvent("id", `"not-an-id"`)},
		{name: "an event with a noninteger id", id: id, status: http.StatusOK, body: changedEvent("id", "5.5")},
		{name: "an event with no project", id: id, status: http.StatusOK, body: dispatchtest.RawPage([]byte("[" + string(withoutField(t, updated, "project")) + "]"))},
		{name: "an event with a null project", id: id, status: http.StatusOK, body: changedEvent("project", "null")},
		{name: "an event of a lower id", id: id + 1, status: http.StatusOK, body: feedPage(t, "project-updated.log.json")},
		{name: "a 500", id: id, status: http.StatusInternalServerError, body: []byte(`{"error":"maintenance"}`)},
	} {
		t.Run(tc.name+" is a failed read", func(t *testing.T) {
			feed := newFeedServer(t, answering(tc.status, tc.body))
			event, found, err := New(feed.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ProjectEvent(ctx, "ACME", tc.id)
			if err == nil || errors.Is(err, ErrEventBeyondHorizon) || found || event != nil {
				t.Errorf("ProjectEvent(ACME, %d) over %d %s = %s, %t, %v; want a failed read other than beyond the horizon", tc.id, tc.status, tc.body, event, found, err)
			}
			requireOneLogRead(t, feed, tc.id)
		})
	}

	t.Run("an event of the id asked but another project is a failed read", func(t *testing.T) {
		feed := newFeedServer(t, answering(http.StatusOK, feedPage(t, "project-updated.log.json")))
		event, found, err := New(feed.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ProjectEvent(ctx, "OTHER", id)
		if err == nil || errors.Is(err, ErrEventBeyondHorizon) || found || event != nil {
			t.Errorf("ProjectEvent(OTHER, %d) over ACME's event = %s, %t, %v; want a failed read", id, event, found, err)
		}
		requireOneLogRead(t, feed, id)
	})

	t.Run("a 307 redirect to a hit is a failed read, not followed", func(t *testing.T) {
		feed := newFeedServer(t, func(w http.ResponseWriter, r *http.Request, attempt int) {
			if r.URL.Path == "/elsewhere/events" {
				answering(http.StatusOK, feedPage(t, "project-updated.log.json"))(w, r, attempt)
				return
			}
			w.Header().Set("Location", "/elsewhere/events")
			w.WriteHeader(http.StatusTemporaryRedirect)
		})
		event, found, err := New(feed.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ProjectEvent(ctx, "ACME", id)
		var refusal *Error
		if !errors.As(err, &refusal) || refusal.Status != http.StatusTemporaryRedirect || found || event != nil {
			t.Errorf("ProjectEvent(ACME, %d) over a 307 to a hit = %s, %t, %v; want Dispatch's 307, neither a hit nor a miss", id, event, found, err)
		}
		requireOneLogRead(t, feed, id)
	})

	for _, id := range []int64{0, -1} {
		t.Run(fmt.Sprintf("an id of %d is refused with no request", id), func(t *testing.T) {
			feed := newFeedServer(t, answering(http.StatusOK, feedPage(t, "project-updated.log.json")))
			event, found, err := New(feed.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ProjectEvent(ctx, "ACME", id)
			if err == nil || found || event != nil {
				t.Errorf("ProjectEvent(ACME, %d) = %s, %t, %v; want it refused", id, event, found, err)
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
			answering(http.StatusOK, feedPage(t, "project-updated.log.json"))(w, r, attempt)
		})
		event, found, err := New(feed.URL, dispatchtest.Contract, cipherclient.NewDPoPTransport(key, http.DefaultTransport)).ProjectEvent(ctx, "ACME", id)
		if err != nil || !found || !bytes.Equal(event, updated) {
			t.Errorf("ProjectEvent(ACME, %d) through the signing transport = %s, %t, %v; want the stored event %s, found", id, event, found, err, updated)
		}
		sent := feed.sent()
		if len(sent) != 2 {
			t.Fatalf("Dispatch was sent %v, want the challenged attempt and its retry", sent)
		}
		for i, request := range sent {
			if request.method != http.MethodGet || request.path != "/api/v2/events" || request.query != fmt.Sprintf("after=%d&limit=1", id-1) || request.body != "" {
				t.Errorf("attempt %d was %v, want GET /api/v2/events?after=%d&limit=1 with no body", i+1, request, id-1)
			}
		}
		if got, _ := proofClaims(t, sent[0].proof)["nonce"].(string); got != "" {
			t.Errorf("the first proof names nonce %q, want none", got)
		}
		if got, _ := proofClaims(t, sent[1].proof)["nonce"].(string); got != nonce {
			t.Errorf("the retry's proof names nonce %q, want %q", got, nonce)
		}
	})
}
