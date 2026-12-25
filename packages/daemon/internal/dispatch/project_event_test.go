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

	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

func requireOneLogRead(t *testing.T, feed *feedServer, id int64) {
	t.Helper()
	want := feedRequest{method: http.MethodGet, path: "/api/v1/events/log", query: fmt.Sprintf("after=%d&limit=1&omit_diffs=true", id-1)}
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
		return []byte("[" + string(changedCapture(t, updated, object, field, json.RawMessage(value))) + "]")
	}

	t.Run("one event of the id asked is a hit", func(t *testing.T) {
		feed := newFeedServer(t, answering(http.StatusOK, feedCapture(t, "project-updated.log.json")))
		event, found, err := New(feed.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ProjectEvent(ctx, "ACME", id)
		if err != nil || !found || !bytes.Equal(event, updated) {
			t.Errorf("ProjectEvent(ACME, %d) = %s, %t, %v; want the stored event %s, found", id, event, found, err, updated)
		}
		requireOneLogRead(t, feed, id)
	})

	t.Run("a gap below the horizon is a miss", func(t *testing.T) {
		feed := newFeedServer(t, answering(http.StatusOK, feedCapture(t, "log-gap.json")))
		event, found, err := New(feed.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ProjectEvent(ctx, "ACME", id-1)
		if err != nil || found || event != nil {
			t.Errorf("ProjectEvent(ACME, %d) over the gap = %s, %t, %v; want no event, not found, no error", id-1, event, found, err)
		}
		requireOneLogRead(t, feed, id-1)
	})

	t.Run("an empty page is beyond the horizon, not a miss", func(t *testing.T) {
		const beyond = int64(9223372036854775807)
		feed := newFeedServer(t, answering(http.StatusOK, feedCapture(t, "log-beyond-horizon.json")))
		event, found, err := New(feed.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ProjectEvent(ctx, "ACME", beyond)
		if !errors.Is(err, ErrEventBeyondHorizon) || found || event != nil {
			t.Errorf("ProjectEvent(ACME, %d) over [] = %s, %t, %v; want ErrEventBeyondHorizon, neither a hit nor a miss", beyond, event, found, err)
		}
		requireOneLogRead(t, feed, beyond)
	})

	for _, tc := range []struct {
		name   string
		id     int64
		status int
		body   []byte
	}{
		{name: "null", id: id, status: http.StatusOK, body: []byte("null")},
		{name: "a body that is no array", id: id, status: http.StatusOK, body: updated},
		{name: "two events", id: id, status: http.StatusOK, body: []byte("[" + string(updated) + "," + string(updated) + "]")},
		{name: "an event with no id", id: id, status: http.StatusOK, body: []byte("[" + string(withoutField(t, updated, "id")) + "]")},
		{name: "an event with a null id", id: id, status: http.StatusOK, body: changedEvent("id", "null")},
		{name: "an event with a malformed id", id: id, status: http.StatusOK, body: changedEvent("id", `"not-an-id"`)},
		{name: "an event with a noninteger id", id: id, status: http.StatusOK, body: changedEvent("id", "5.5")},
		{name: "an event with no project", id: id, status: http.StatusOK, body: []byte("[" + string(withoutField(t, updated, "project")) + "]")},
		{name: "an event with a null project", id: id, status: http.StatusOK, body: changedEvent("project", "null")},
		{name: "an event of a lower id", id: id + 1, status: http.StatusOK, body: feedCapture(t, "project-updated.log.json")},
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
		feed := newFeedServer(t, answering(http.StatusOK, feedCapture(t, "project-updated.log.json")))
		event, found, err := New(feed.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ProjectEvent(ctx, "OTHER", id)
		if err == nil || errors.Is(err, ErrEventBeyondHorizon) || found || event != nil {
			t.Errorf("ProjectEvent(OTHER, %d) over ACME's event = %s, %t, %v; want a failed read", id, event, found, err)
		}
		requireOneLogRead(t, feed, id)
	})

	t.Run("a 307 redirect to a hit is a failed read, not followed", func(t *testing.T) {
		feed := newFeedServer(t, func(w http.ResponseWriter, r *http.Request, attempt int) {
			if r.URL.Path == "/elsewhere/events" {
				answering(http.StatusOK, feedCapture(t, "project-updated.log.json"))(w, r, attempt)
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
			feed := newFeedServer(t, answering(http.StatusOK, feedCapture(t, "project-updated.log.json")))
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
			answering(http.StatusOK, feedCapture(t, "project-updated.log.json"))(w, r, attempt)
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
			if request.method != http.MethodGet || request.path != "/api/v1/events/log" || request.query != fmt.Sprintf("after=%d&limit=1&omit_diffs=true", id-1) || request.body != "" {
				t.Errorf("attempt %d was %v, want GET /api/v1/events/log?after=%d&limit=1&omit_diffs=true with no body", i+1, request, id-1)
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

func changedCapture(t *testing.T, body []byte, at func(capture any) (map[string]any, bool), key string, value json.RawMessage) []byte {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var capture any
	if err := decoder.Decode(&capture); err != nil {
		t.Fatalf("read the capture %s: %v", body, err)
	}
	object, ok := at(capture)
	if !ok {
		t.Fatalf("the capture %s holds no object to change", body)
	}
	if _, ok := object[key]; !ok {
		t.Fatalf("the capture's object %v holds no %s to change", object, key)
	}
	object[key] = value
	changed, err := json.Marshal(capture)
	if err != nil {
		t.Fatalf("write the changed capture: %v", err)
	}
	return changed
}
