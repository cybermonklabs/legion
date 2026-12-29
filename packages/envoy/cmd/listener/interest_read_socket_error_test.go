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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/nats-io/nats.go"
)

type brokenPipeReadKV struct {
	nats.KeyValue
}

func (kv brokenPipeReadKV) Get(string) (nats.KeyValueEntry, error) {
	return nil, &net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("write", syscall.EPIPE)}
}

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

func TestAnInterestReadFailingWithARawSocketErrorIsTheBusNotAnswering(t *testing.T) {
	t.Parallel()
	const missed = "ses_interest_read_broken_pipe"
	client := setupPublishTestClient(t)
	registry, sessions := openRouteTestRegistries(t, client, []store.OpenOption{store.WithReplicas(1)})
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
	list := sessionsHandler(clock.Real(), registry, sessions, nil, nil)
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
