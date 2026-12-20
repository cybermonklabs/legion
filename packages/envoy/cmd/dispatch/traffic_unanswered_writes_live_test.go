package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// trafficUnansweredMachine is the machine of the held registry writes' listener.
const trafficUnansweredMachine = "traffic-unanswered-writes"

// unansweredWrites registers one session and cleanly stops another, on a listener of its own whose
// NATS connections pass a reply hold relay, while the relay holds the answer of each write to these
// two sessions' keys in the session bucket (the registration's entry write and the stop's delete),
// which the server sends once it has the write, until the wait for that answer has ended at the
// route's own bound, with no cancellation by the test, then releases the answer. Both writes landed:
// the held registration's session is live and the stopped session's registration is gone. They
// change neither envoy_session_starts_total nor envoy_session_ends_total, and
// envoy_session_unanswered_writes_total changes by one under start and one under clean_stop, beside
// the other series the two requests change: the registration refused for its registry write, the
// stop answered unavailable, and the live sessions the two writes add and remove. The relay holds a
// key's answers only from HoldSubject on, so the stopped session's own registration is answered.
func (r *trafficRig) unansweredWrites(t *testing.T) {
	// Not parallel: it is one of the scripted steps, which end before the window steps begin.
	relay := testnats.StartReplyHoldRelay(t, r.server.AdminURL, "")
	listener := r.start(t, trafficListener{machine: trafficUnansweredMachine, url: relay.URL(), prefix: trafficFaultPrefix + "_unanswered_writes"})
	t.Cleanup(func() { stopTrafficListener(t, listener) })
	read := func() map[string]float64 { return trafficSamples(listener.Metrics(t)) }
	kv, err := r.js.KeyValue(testwait.Context(t), bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	started := trafficSession{id: r.name("ses_traffic_unanswered_start_"), plugin: trafficPiNew}
	stopped := trafficSession{id: r.name("ses_traffic_unanswered_stop_"), plugin: trafficClaude}
	// companion stays live beside the stopped session under the same plugin, so the live sessions'
	// series of that plugin is still served once the stop removes its session.
	companion := trafficSession{id: r.name("ses_traffic_unanswered_companion_"), plugin: trafficClaude}
	// held makes the request while the relay holds the answer of each write to s's key in the
	// session bucket, waits until it holds one and the route answers 503 at its own bound, then
	// releases the answer.
	held := func(what string, s trafficSession, method, path, body string) {
		t.Helper()
		relay.HoldSubject("$KV." + bus.SessionBucket + "." + s.id)
		answer := startTrafficRequest(testwait.Context(t), listener, method, path, body)
		awaitTrafficReply(t, listener, relay)
		receiveTrafficAnswer(t, answer, http.StatusServiceUnavailable)
		relay.HoldSubject("")
		if err := relay.Release(); err != nil {
			t.Fatalf("release the answer to %s: %v", what, err)
		}
	}

	initial := read()
	register(t, listener, companion)
	register(t, listener, stopped)
	before := awaitChange(t, "the stopped session and its companion counted live", initial, map[string]float64{liveSessionsCell(stopped.plugin): 2}, read)
	held("the registration's entry write", started, http.MethodPost, "/v1/interests/subscribe", trafficRegistrationBody(t, started))
	held("the stop's delete", stopped, http.MethodDelete, "/v1/sessions/"+stopped.id, "")

	entry, err := kv.Get(testwait.Context(t), started.id)
	if err != nil {
		t.Fatalf("read the held registration of %s: %v", started.id, err)
	}
	if stored, err := session.DecodeEntry(started.id, entry.Value()); err != nil || stored.MachineID != trafficUnansweredMachine {
		t.Fatalf("the held registration of %s stored %s (%v), want a registration of %s", started.id, entry.Value(), err, trafficUnansweredMachine)
	}
	status, body := listener.Call(t, http.MethodGet, "/v1/sessions?ids="+started.id, "")
	var listed []listenerwire.SessionInfo
	if err := json.Unmarshal([]byte(body), &listed); status != http.StatusOK || err != nil || len(listed) != 1 || listed[0].State != session.Live {
		t.Fatalf("the listener lists %s as %d %s (%v), want it live", started.id, status, body, err)
	}
	if _, err := kv.Get(testwait.Context(t), stopped.id); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("read the stopped registration of %s: %v, want it deleted", stopped.id, err)
	}

	want := map[string]float64{
		fmt.Sprintf(`%s{kind=%q}`, session.SessionUnansweredWritesMetric, session.UnansweredStart): 1,
		fmt.Sprintf(`%s{kind=%q}`, session.SessionUnansweredWritesMetric, session.EndCleanStop):    1,
		`envoy_registrations_refused_total{cause="registry_unavailable"}`:                          1,
		deregistrationCell("unavailable", "session"):                                               1,
		liveSessionsCell(started.plugin):                                                           1,
		liveSessionsCell(stopped.plugin):                                                           -1,
	}
	names := append(slices.Clone(trafficCounted), session.SessionUnansweredWritesMetric, "envoy_registrations_refused_total")
	after := awaitChange(t, "the held writes counted", before, want, read)
	requireChange(t, "a registration and a stop whose registry writes' answers were held past their routes' bounds", before, after, names, want)

	for _, s := range []trafficSession{started, stopped, companion} {
		if status, body := listener.Call(t, http.MethodDelete, "/v1/sessions/"+s.id, ""); status != http.StatusOK {
			t.Fatalf("stop %s after the step: %d %s", s.id, status, body)
		}
	}
}
