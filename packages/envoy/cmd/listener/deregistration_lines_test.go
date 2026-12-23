package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// deregistrationFaults is the session bucket's handle under a deregistration row's registry: for
// the key a row names, each Delete either writes the stored record back first, so the fenced
// delete loses its compare-and-swap (lostRace), answers an error no store gives (failing), or
// reports its arrival and waits for the row's release (held). Every other key passes.
type deregistrationFaults struct {
	natsgo.KeyValue

	mu       sync.Mutex
	lostRace string
	failing  string
	held     string
	arrived  chan struct{}
	release  chan struct{}
}

func (kv *deregistrationFaults) Delete(key string, opts ...natsgo.DeleteOpt) error {
	if _, err := kv.fault(key); err != nil {
		return err
	}
	return kv.KeyValue.Delete(key, opts...)
}

// fault runs the row's fault for a delete of key through this handle or its jetstream twin, before
// the delete is sent, and reports whether the delete was held.
func (kv *deregistrationFaults) fault(key string) (bool, error) {
	kv.mu.Lock()
	lostRace, failing, held := key == kv.lostRace, key == kv.failing, key == kv.held
	arrived, release := kv.arrived, kv.release
	kv.mu.Unlock()
	switch {
	case lostRace:
		entry, err := kv.KeyValue.Get(key)
		if err != nil {
			return false, err
		}
		if _, err := kv.KeyValue.Put(key, entry.Value()); err != nil {
			return false, err
		}
	case failing:
		return false, natsgo.ErrTimeout
	case held:
		close(arrived)
		<-release
	}
	return held, nil
}

// wrap is the faults over handle, for WithSessionBucketWrap: over its legacy handle, and as its
// jetstream twin over the jetstream handle the registry's deletes under their caller's context go
// through (watchHandleFor).
func (kv *deregistrationFaults) wrap(handle bus.KeyValue) bus.KeyValue {
	kv.KeyValue = handle.Legacy()
	return bus.NewKeyValue(kv, watchHandleFor(kv, handle.WatchHandle()), handle.Streams())
}

func (kv *deregistrationFaults) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &deregistrationFaultsJS{KeyValue: inner, kv: kv}
}

// deregistrationFaultsJS is deregistrationFaults' jetstream twin, which the route's deletes reach
// (bus.KeyValue.DeleteWithin, and so DeleteAt and DeleteAtRead). A held delete stands for one
// already on the wire when the route or its caller stops waiting, so it is sent under a context
// their end does not end.
type deregistrationFaultsJS struct {
	jetstream.KeyValue
	kv *deregistrationFaults
}

func (j *deregistrationFaultsJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	held, err := j.kv.fault(key)
	if err != nil {
		return err
	}
	if held {
		ctx = context.WithoutCancel(ctx)
	}
	return j.KeyValue.Delete(ctx, key, opts...)
}

// hold arms a held delete of key and returns its arrival and release.
func (kv *deregistrationFaults) hold(key string) (arrived <-chan struct{}, release func()) {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	kv.held, kv.arrived, kv.release = key, make(chan struct{}), make(chan struct{})
	unblock := kv.release
	release = sync.OnceFunc(func() { close(unblock) })
	return kv.arrived, release
}

// Each answer of DELETE /v1/sessions/<session_id> writes one line (eventline.Deregistration), at
// its first final status, served as the listener serves it: through the API's own layer (apiAuth)
// and the /v1 routes (registerV1Routes), under which a stop outlives its caller
// (stopOutlivesItsCaller). Its result is the route's: deleted for a 200 that removed the
// registration or found it absent, each kept result for its 200, kept_lost_race among them,
// refused for each 4xx and unavailable for each 5xx, a delete the bus does not answer and the
// route's own budget running out among them; each by a session's caller. Its caller_gone says
// whether the caller's own request had ended by then (callerContext), and changes no result: a
// stop whose caller hung up while its delete waited writes deleted, with caller_gone true. An
// answer the API's layer gives before the route's handler runs, a refused credential, a host it
// does not serve and a body that is not JSON, is no deregistration and writes none. The answers
// the live test does not stage (l-v-listener-lines) are staged here: a lost race, a delete the bus
// does not answer, callers that hang up, and the API layer's refusals.
//
// Controls, each failing its rows: a 5xx's line written with the result the route set (the
// unavailable rows write deleted); callerContext answering the request's own context (the hung-up
// rows write caller_gone false); the line written by a wrapper outside apiAuth (the 401, 421 and
// 415 write lines).
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestEachDeregistrationAnswerWritesOneLine(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "deregistration-lines", time.Hour)
	faults := &deregistrationFaults{}
	client := setupPublishTestClientOn(t, testnats.URL(t))
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn,
		session.WithSessionReplicas(1),
		session.WithSessionRequestWait(untilGiveUp(t)),
		session.WithSessionClock(clocktest.New(time.Now()).Now),
		session.WithSessionBucketWrap(faults.wrap))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	waitForSessions(t, sessions)
	budget := clocktest.New(time.Now())
	logger := logging.New("test")
	routes := http.NewServeMux()
	registerV1Routes(routes, &listenerDeps{sessions: sessions, clock: budget}, "test-machine", logger)
	const token = "deregistration-lines-token"
	open := apiAuth(listenerAPIAuth{logger: logger}, routes)
	closed := apiAuth(listenerAPIAuth{token: token, logger: logger}, routes)
	request := func(ctx context.Context, method, path string, body io.Reader) *http.Request {
		r := httptest.NewRequestWithContext(ctx, method, path, body)
		r.Host = "127.0.0.1:9020"
		return r
	}
	answer := func(handler http.Handler, r *http.Request) int {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, r)
		return recorder.Code
	}
	serve := func(ctx context.Context, method, path string) int {
		return answer(open, request(ctx, method, path, nil))
	}
	type deregistrationLine struct {
		result, caller string
		callerGone     bool
	}
	bySession := func(result string, callerGone bool) deregistrationLine {
		return deregistrationLine{result: result, caller: "session", callerGone: callerGone}
	}
	read := 0
	// wrote fails t unless the request what answered wantStatus and, since the request before it,
	// the deregistration lines want were written.
	wrote := func(what string, status, wantStatus int, want ...deregistrationLine) {
		t.Helper()
		if status != wantStatus {
			t.Fatalf("%s answered %d, want %d", what, status, wantStatus)
		}
		var got []deregistrationLine
		for _, entry := range lines.Entries(t) {
			if entry["event"] != "envoy.deregistration" {
				continue
			}
			result, _ := entry["result"].(string)
			caller, _ := entry["caller"].(string)
			callerGone, ok := entry["caller_gone"].(bool)
			if !ok {
				t.Fatalf("the deregistration line %v holds no boolean caller_gone", entry)
			}
			got = append(got, deregistrationLine{result: result, caller: caller, callerGone: callerGone})
		}
		got, read = got[read:], len(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s wrote the deregistration lines %+v, want %+v", what, got, want)
		}
	}
	ctx := testwait.Context(t)

	putSessionForInstance(t, sessions, "ses_dereg_present", "")
	wrote("a stop of a registration", serve(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_present"),
		http.StatusOK, bySession("deleted", false))
	wrote("a stop of a registration already removed", serve(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_present"),
		http.StatusOK, bySession("deleted", false))
	putSessionForInstance(t, sessions, "ses_dereg_other_instance", "b2b2b2b2b2b2b2b2")
	wrote("a stop naming another client instance",
		serve(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_other_instance?client_instance_id=4f1c2a9e8b7d6c5a"),
		http.StatusOK, bySession("kept_another_instance", false))
	putSessionForInstance(t, sessions, "ses_dereg_later", "")
	later, err := sessions.Get("ses_dereg_later")
	if err != nil {
		t.Fatalf("read ses_dereg_later: %v", err)
	}
	wrote("a stop dated before the registration",
		serve(ctx, http.MethodDelete, fmt.Sprintf("/v1/sessions/ses_dereg_later?if_not_registered_after=%d", later.UpdatedAt-1)),
		http.StatusOK, bySession("kept_later_registration", false))
	putSessionForInstance(t, sessions, "ses_dereg_lost_race", "")
	faults.mu.Lock()
	faults.lostRace = "ses_dereg_lost_race"
	faults.mu.Unlock()
	wrote("a stop whose deletes lost their race",
		serve(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_lost_race?client_instance_id=4f1c2a9e8b7d6c5a"),
		http.StatusOK, bySession("kept_lost_race", false))
	wrote("a GET", serve(ctx, http.MethodGet, "/v1/sessions/ses_dereg_present"),
		http.StatusMethodNotAllowed, bySession("refused", false))
	wrote("a stop whose moment is no number", serve(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_present?if_not_registered_after=soon"),
		http.StatusBadRequest, bySession("refused", false))
	admitted := request(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_present", nil)
	admitted.Header.Set("Authorization", "Bearer "+token)
	wrote("a stop under the token of a listener that requires one", answer(closed, admitted),
		http.StatusOK, bySession("deleted", false))
	// unavailable: a delete the bus did not answer, and the route's own budget running out while
	// its delete waits and the caller still waits.
	putSessionForInstance(t, sessions, "ses_dereg_unanswered", "")
	faults.mu.Lock()
	faults.failing = "ses_dereg_unanswered"
	faults.mu.Unlock()
	wrote("a stop whose delete the bus did not answer", serve(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_unanswered"),
		http.StatusServiceUnavailable, bySession("unavailable", false))
	putSessionForInstance(t, sessions, "ses_dereg_budget", "")
	arrived, release := faults.hold("ses_dereg_budget")
	status := make(chan int, 1)
	go func() { status <- serve(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_budget") }()
	testwait.Receive(t, "the budget row's delete to arrive at the bucket", arrived)
	testwait.Until(t, "the route's budget to be armed on its clock", func() (string, bool) {
		armed := budget.Armed()
		if len(armed) == 0 {
			return "nothing armed", false
		}
		budget.Set(armed[len(armed)-1])
		return "moved past it", true
	})
	wrote("a stop that ran out the route's budget", testwait.Receive(t, "the budget row's answer", status),
		http.StatusServiceUnavailable, bySession("unavailable", false))
	release()
	// The caller's request ends while its delete waits. The stop outlives its caller, so the delete
	// lands once released and the route answers 200 to a caller that went.
	putSessionForInstance(t, sessions, "ses_dereg_hung_up", "")
	arrived, release = faults.hold("ses_dereg_hung_up")
	caller, hangUp := context.WithCancel(ctx)
	go func() { status <- serve(caller, http.MethodDelete, "/v1/sessions/ses_dereg_hung_up") }()
	testwait.Receive(t, "the hung-up row's delete to arrive at the bucket", arrived)
	hangUp()
	release()
	wrote("a stop whose caller hung up while its delete waited", testwait.Receive(t, "the hung-up row's answer", status),
		http.StatusOK, bySession("deleted", true))
	// No deregistration: the API's layer answers each of these before the route's handler runs.
	wrote("a stop with no credential to a listener that requires one",
		answer(closed, request(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_present", nil)), http.StatusUnauthorized)
	misdirected := request(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_present", nil)
	misdirected.Host = "example.com"
	wrote("a stop for a host the listener does not serve", answer(open, misdirected), http.StatusMisdirectedRequest)
	notJSON := request(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_present", strings.NewReader("ses_dereg_present"))
	notJSON.Header.Set("Content-Type", "text/plain")
	wrote("a stop whose body is not JSON", answer(open, notJSON), http.StatusUnsupportedMediaType)
	// A request that ended before it arrived.
	ended, end := context.WithCancel(ctx)
	end()
	wrote("a GET whose request ended before it arrived", serve(ended, http.MethodGet, "/v1/sessions/ses_dereg_present"),
		http.StatusMethodNotAllowed, bySession("refused", true))
	// The caller's request ends after the delete landed and before the route writes its answer. The
	// cache's watcher is stopped first, so no delivery of the delete marker reports the change from
	// another goroutine before the delete's own answer.
	putSessionForInstance(t, sessions, "ses_dereg_late_hang_up", "")
	if _, err := sessions.Get("ses_dereg_late_hang_up"); err != nil {
		t.Fatalf("read ses_dereg_late_hang_up from the cache: %v", err)
	}
	sessions.StopWatch()
	caller, hangUp = context.WithCancel(ctx)
	defer hangUp()
	var hungUp atomic.Bool
	stop := sessions.OnChange(func(change session.Change) {
		if change.SessionID == "ses_dereg_late_hang_up" && change.Entry == nil && hungUp.CompareAndSwap(false, true) {
			hangUp()
		}
	})
	code := serve(caller, http.MethodDelete, "/v1/sessions/ses_dereg_late_hang_up")
	stop()
	if !hungUp.Load() {
		t.Fatal("the late hang-up row's caller did not hang up before the answer")
	}
	wrote("a stop whose caller hung up after its delete landed", code, http.StatusOK, bySession("deleted", true))
}
