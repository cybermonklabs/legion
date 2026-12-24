package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// brokenPipeReadKV is an interest bucket whose reads fail with a raw socket error. nats.go v1.55.0
// reconnects after a partial write, but a caller can still receive an unwrapped *net.OpError from
// another write failure. This double holds the listener's classification of that error. Every
// other call goes to the real bucket.
type brokenPipeReadKV struct {
	nats.KeyValue
}

func (kv brokenPipeReadKV) Get(string) (nats.KeyValueEntry, error) {
	return nil, &net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("write", syscall.EPIPE)}
}

// breakInterestReads makes every interest bucket read of registry fail as brokenPipeReadKV does,
// by swapping the handle its watcher hands out, as stallSessionReads does for the session bucket.
// The replacement watches the real bucket through the handle it replaces and feeds nothing, so the
// registry's own copy stays as the stopped watcher left it, and the replacement's first read makes
// that copy servable again: what breaks is the per-key read alone, never the view the lists join.
func breakInterestReads(t *testing.T, registry *store.Registry) {
	t.Helper()
	field := reflect.ValueOf(registry).Elem().FieldByName("watcher")
	watcher := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	stopped := watcher.Interface().(*kvwatch.Watcher)
	current := stopped.KV()
	stopped.Stop()
	broken := bus.NewKeyValue(brokenPipeReadKV{KeyValue: current.Legacy()}, current.WatchHandle(), current.Streams())
	replacement := kvwatch.New("interest registry", broken, feedsNothing{})
	watcher.Set(reflect.ValueOf(replacement))
	t.Cleanup(replacement.Stop)
	replacement.Start()
	if err := replacement.WaitComplete(testwait.Context(t)); err != nil {
		t.Fatalf("the watcher reading through the broken handle never completed a read of the bucket: %v", err)
	}
}

// An interest read is answered only by its named answers: no key, a record this build cannot
// decode, or a key the bucket refuses. Any other error is a read that did not answer, whatever it
// names, so a raw socket error from a broken connection is the bus-unavailable 503 with
// Retry-After: 1 on GET /v1/registry/<session_id>, never a row answered with topics as [].
//
// GET /v1/sessions reads no record at all: it joins the interest copy (store.Registry.Cached), so
// the same broken reads leave it answering its 200 list. A session the copy holds nothing for is
// listed with topics as [], and that is not the answer this test forbids on the read-through route:
// the copy can be served (kvwatch.Watcher.Servable), which means a read of the whole bucket
// completed and found that session no interest record, rather than a read that failed saying
// nothing.
//
// The session has subscribed to nothing, so the interest cache holds no record for it and every
// per-key read of it reaches the bucket. The negative control is both requests asked before the
// reads break: each answers 200 naming the session.
func TestAnInterestReadFailingWithARawSocketErrorIsTheBusNotAnswering(t *testing.T) {
	t.Parallel()
	const missed = "ses_interest_read_broken_pipe"
	client := setupPublishTestClient(t)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	registry, sessions := openRouteTestRegistries(t, client, []store.OpenOption{store.WithReplicas(1)})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	registry, sessions := openRouteTestRegistries(t, client, store.WithReplicas(1))
=======
	registry, sessions := openRouteTestRegistries(t, client)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	ctx := testwait.Context(t)
	if _, _, err := sessions.PutWithin(ctx, missed, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Dir: "/test/" + missed}, nil); err != nil {
		t.Fatalf("register %s before breaking the interest reads: %v", missed, err)
	}
	state := &listenerDeps{registry: registry, sessions: sessions}
	get := func(handler http.HandlerFunc, path string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
		return recorder
	}
	list := sessionsHandler(registry, sessions, nil)
	entry := sessionEntryHandler(state)
	for _, route := range []struct {
		path    string
		handler http.HandlerFunc
	}{
		{"/v1/sessions", list},
		{"/v1/registry/" + missed, entry},
	} {
		recorder := get(route.handler, route.path)
		if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"session_id":"`+missed+`"`) {
			t.Fatalf("GET %s with the bus answering: status %d, body %s; want 200 naming %s", route.path, recorder.Code, recorder.Body.String(), missed)
		}
	}

	breakInterestReads(t, registry)
	t.Run("/v1/registry/"+missed, func(t *testing.T) {
		recorder := get(entry, "/v1/registry/"+missed)
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET /v1/registry/%s with the interest read failing on a broken pipe: status %d, body %s; want 503", missed, recorder.Code, recorder.Body.String())
		}
		var refusal listenerwire.APIError
		if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
			t.Fatalf("decode the refusal %s: %v", recorder.Body.String(), err)
		}
		if !strings.HasPrefix(refusal.Error, busUnansweredPrefix) || !strings.Contains(refusal.Error, "broken pipe") {
			t.Fatalf("the refusal reads %q, want it to begin %q and name the broken pipe", refusal.Error, busUnansweredPrefix)
		}
		if got := recorder.Header().Get("Retry-After"); got != "1" {
			t.Fatalf("Retry-After = %q, want 1", got)
		}
	})
	t.Run("/v1/sessions", func(t *testing.T) {
		recorder := get(list, "/v1/sessions")
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET /v1/sessions with the interest read failing on a broken pipe: status %d, body %s; want the 200 the copies answer, since the listing reads no record",
				recorder.Code, recorder.Body.String())
		}
		var rows []listenerwire.SessionInfo
		if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode the session list %s: %v", recorder.Body.String(), err)
		}
		if len(rows) != 1 || rows[0].SessionID != missed || len(rows[0].Topics) != 0 {
			t.Fatalf("GET /v1/sessions with the interest read failing on a broken pipe listed %+v, want %s alone with no topics", rows, missed)
		}
	})
}
