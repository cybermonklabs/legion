package main

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// registrationSeries is the sample of envoy_registrations_total for one plugin, version and
// resume value, as /metrics writes it.
func registrationSeries(plugin, version, resume string) string {
	return fmt.Sprintf(`envoy_registrations_total{plugin=%q,plugin_version=%q,resume=%q}`, plugin, version, resume)
}

// seriesSum is the sum of every sample of name in met's text: each line naming it with labels, or
// alone.
func seriesSum(met *metrics.Registry, name string) float64 {
	var sum float64
	for line := range strings.Lines(string(met.Text(name))) {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || strings.HasPrefix(key, "#") || (key != name && !strings.HasPrefix(key, name+"{")) {
			continue
		}
		var parsed float64
		if _, err := fmt.Sscan(value, &parsed); err == nil {
			sum += parsed
		}
	}
	return sum
}

// registrationRig is the registration route over its own stores, on a clock nothing moves, with
// this task's traffic series on met.
func registrationRig(t *testing.T) (http.Handler, *metrics.Registry) {
	t.Helper()
	registry, sessions := setupSessionsTest(t, nil, nil)
	met := metrics.New()
	state := onStillClock(&listenerDeps{registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, nil), census: newCensusSeries(met)}, clocktest.New(time.Now()))
	return subscribeHandler(state, "test-machine", logging.New("test")), met
}

// registerCensusRequest answers one registration through handler, requiring status, and decodes a 200's answer.
func registerCensusRequest(t *testing.T, handler http.Handler, body string, status int) listenerwire.SubscribeResponse {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
	if recorder.Code != status {
		t.Fatalf("subscribe %s: status %d, want %d: %s", body, recorder.Code, status, recorder.Body.String())
	}
	var answer listenerwire.SubscribeResponse
	if status == http.StatusOK {
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode the answer to %s: %v", body, err)
		}
	}
	return answer
}

// Each registration the listener admits counts once in envoy_registrations_total, renewals among
// them, under the plugin and version it names, trimmed as the session's entry stores them, and
// resume yes for one that carries a resume point (delivery.resume): a registration naming neither
// field counts under their empty values, and a refused registration counts nothing.
func TestRegistrationsAreCountedByPluginVersionAndResumePoint(t *testing.T) {
	t.Parallel()
	handler, met := registrationRig(t)
	const resume = `,"resume":{"stream_id":"another-stream","seq":3}`
	body := func(sessionID, plugin, extra string) string {
		return `{"session_id":"` + sessionID + `","topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"` + extra + `}` + plugin + `}`
	}
	const piEnvoy = `,"plugin":" @sjawhar/pi-envoy ","plugin_version":" 11.0.0 "`
	const claudeEnvoy = `,"plugin":"@sjawhar/claude-envoy","plugin_version":"2.1.0"`
	registerCensusRequest(t, handler, body("ses_counted_pi", piEnvoy, ""), http.StatusOK)
	// The renewal of the same session is a registration too.
	registerCensusRequest(t, handler, body("ses_counted_pi", piEnvoy, ""), http.StatusOK)
	registerCensusRequest(t, handler, body("ses_counted_pi_resumed", piEnvoy, resume), http.StatusOK)
	registerCensusRequest(t, handler, body("ses_counted_claude", claudeEnvoy, resume), http.StatusOK)
	registerCensusRequest(t, handler, body("ses_counted_unnamed", "", ""), http.StatusOK)
	// A refused registration, its port named, counts nothing.
	registerCensusRequest(t, handler, `{"session_id":"ses_counted_refused","topics":[],"port":4242,"plugin":"@sjawhar/pi-envoy","plugin_version":"11.0.0","delivery":{"consumer":true,"epoch":"e"}}`, http.StatusBadRequest)

	want := map[string]float64{
		registrationSeries("@sjawhar/pi-envoy", "11.0.0", "no"):       2,
		registrationSeries("@sjawhar/pi-envoy", "11.0.0", "yes"):      1,
		registrationSeries("@sjawhar/claude-envoy", "2.1.0", "yes"):   1,
		registrationSeries("@sjawhar/claude-envoy", "2.1.0", "no"):    0,
		registrationSeries("", "", "no"):                              1,
		registrationSeries("", "", "yes"):                             0,
		registrationSeries("@sjawhar/pi-envoy", "11.0.0", "other"):    0,
		registrationSeries("@sjawhar/claude-envoy", "2.1.0", "other"): 0,
	}
	for series, value := range want {
		if got := seriesValue(t, met, series); got != value {
			t.Errorf("%s = %v, want %v", series, got, value)
		}
	}
	if got := seriesSum(met, "envoy_registrations_total"); got != 5 {
		t.Errorf("envoy_registrations_total sums to %v over every series, want 5: the five registrations admitted", got)
	}
}

// envoy_session_topics observes, at each registration admitted, the topic count of the interest
// row it stored, the session's agent subject among them, and envoy_session_topics_max holds the
// largest of the window; a refused registration observes nothing.
func TestTopicsPerSessionIsObservedAtEachRegistration(t *testing.T) {
	t.Parallel()
	handler, met := registrationRig(t)
	var stored []int
	for _, body := range []string{
		`{"session_id":"ses_topics_three","topics":["notifications.team.alpha","notifications.team.beta"],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"}}`,
		`{"session_id":"ses_topics_none","topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"}}`,
		// The renewal observes again.
		`{"session_id":"ses_topics_three","topics":["notifications.team.alpha","notifications.team.beta"],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"}}`,
	} {
		answer := registerCensusRequest(t, handler, body, http.StatusOK)
		stored = append(stored, len(answer.Interest.Topics))
	}
	registerCensusRequest(t, handler, `{"session_id":"ses_topics_refused","topics":["notifications.team.alpha"],"port":4242,"delivery":{"consumer":true,"epoch":"e"}}`, http.StatusBadRequest)
	if !slices.Equal(stored, []int{3, 1, 3}) {
		t.Fatalf("the registrations stored rows of %v topics, want [3 1 3]: two topics and the agent subject, the agent subject alone, and the renewal", stored)
	}
	for series, want := range map[string]float64{
		"envoy_session_topics_count":          3,
		"envoy_session_topics_sum":            7,
		`envoy_session_topics_bucket{le="1"}`: 1,
		`envoy_session_topics_bucket{le="2"}`: 1,
		`envoy_session_topics_bucket{le="4"}`: 3,
		"envoy_session_topics_max":            3,
	} {
		text := string(met.Text("envoy_session_topics", "envoy_session_topics_max"))
		if got, served := bodySeriesValue(text, series); !served || got != want {
			t.Errorf("%s = %v (served %t), want %v", series, got, served, want)
		}
	}
}

// roleSendSeries is the sample of envoy_role_sends_total for path and caller.
func roleSendSeries(path, caller string) string {
	return fmt.Sprintf(`envoy_role_sends_total{path=%q,caller=%q}`, path, caller)
}

// Each role send is counted once in envoy_role_sends_total by its path and its caller's class, and
// writes one INFO line naming its caller: a role publish (sendToRole) under each credential the
// publish route admits, a send marked with a role its target does not hold (answerRoleSend), which
// only Dispatch's verified principal may make, and a role message the core role lane takes
// (coreNATSDeliveryHandler), whose caller is the envelope's unverified source session. A copy the
// lane takes of a forward it already made is no role send.
func TestEachRoleSendIsCountedByCallerClassAndLoggedWithItsCaller(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	withRoleClaimDrain(t, rig.deps)
	met := metrics.New()
	rig.deps.census = newCensusSeries(met)
	rig.deps.delivery.census = rig.deps.census
	logger := logging.NewWithWriter("test-machine", rig.logs)
	rig.handler = recordMessageRequests(logger, rig.handler)
	rig.daemon = recordMessageRequests(logger, rig.daemon)
	rig.open = recordMessageRequests(logger, rig.open)
	cluster := newClusterIssuer(t)
	const dispatchPrincipal = listenerListedSubject
	const servicePrincipal = listenerUnlistedSubject
	rig.deps.dispatchPrincipal = dispatchPrincipal
	identity := recordMessageRequests(logger, apiAuth(listenerAPIAuth{verifier: cluster.verifier, logger: logger}, rig.routes))
	const (
		role         = "census-role-send"
		sessionToken = "access-token-of-a-role-sender"
		daemonToken  = "access-token-of-the-daemon-sender"
		sender       = "ses_role_sender"
	)
	rig.broker.Says(sessionToken, sessionAnswer(sender, "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	publish := func(sourceSession string) string {
		return `{"source":"agent","source_session":"` + sourceSession + `","topic":"` + contracts.RoleTopicPrefix + role + `","message":"census role send"}`
	}
	bearer := func(handler http.Handler, token, path, body string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Host = "127.0.0.1:9020"
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}
	// The publish path under each credential class.
	rig.send(t, sessionToken, publishRoute, publish(sender))
	rig.send(t, daemonToken, publishRoute, publish(""))
	bearer(identity, cluster.token(t, dispatchPrincipal), publishRoute, publish("ses_dispatch_named"))
	bearer(identity, cluster.token(t, servicePrincipal), publishRoute, publish("ses_service_named"))
	bearer(rig.daemon, listenerTestToken, publishRoute, publish("ses_shared_named"))
	bearer(rig.open, "", publishRoute, publish("ses_open_named"))
	// The marked send, which only Dispatch's own principal may make, to a target that does not hold
	// the role.
	bearer(identity, cluster.token(t, dispatchPrincipal), sendRoute, `{"source":"dispatch","target_session":"ses_not_the_holder","role":"`+role+`","message":"census marked send"}`)
	// The core role lane, and its copy of a forward the lane made already.
	coreLogs := &logtest.Buffer{}
	lane := *rig.deps.delivery
	lane.deferredUnplaceable = newUnplaceableDeferrals(0)
	lane.logger = logging.NewWithWriter("test-machine", coreLogs)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "census-core-lane")
	item.SourceSession = "ses_core_sender"
	coreNATSDeliveryHandler(lane)(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
	forwarded := listenerTestEnvelope(contracts.RoleTopicPrefix+role, roleForwardDedupePrefix+"census-core-lane")
	forwarded.SourceSession = "ses_core_sender"
	coreNATSDeliveryHandler(lane)(&natsgo.Msg{Data: marshalListenerEnvelope(t, forwarded)})

	sends := []struct{ path, class, caller string }{
		{"publish", "session", sender},
		{"publish", "daemon", "legion-daemon:EXAMPLE"},
		{"publish", "dispatch", dispatchPrincipal},
		{"publish", "service", servicePrincipal},
		{"publish", "shared_token", "ses_shared_named"},
		{"publish", "other", "ses_open_named"},
		{"send_mark", "dispatch", dispatchPrincipal},
		{"core_lane", "core_unverified", "ses_core_sender"},
	}
	for _, path := range []string{"publish", "send_mark", "core_lane", "other"} {
		for _, class := range []string{"session", "daemon", "dispatch", "service", "shared_token", "core_unverified", "other"} {
			want := 0.0
			for _, send := range sends {
				if send.path == path && send.class == class {
					want++
				}
			}
			if got := seriesValue(t, met, roleSendSeries(path, class)); got != want {
				t.Errorf("%s = %v, want %v", roleSendSeries(path, class), got, want)
			}
		}
	}
	logs := rig.logs.String() + "\n" + coreLogs.String()
	records := linesIn(logs, "listener role send caller", nil)
	if len(records) != len(sends) {
		t.Errorf("the listener wrote %d role send lines, want one for each of the %d role sends: %v", len(records), len(sends), records)
	}
	for _, record := range records {
		if record["level"] != "INFO" {
			t.Errorf("role send record level = %v, want INFO", record["level"])
		}
	}
	for _, send := range sends {
		if lines := linesIn(logs, "listener role send caller", map[string]any{"path": send.path, "caller_class": send.class, "caller": send.caller}); len(lines) != 1 {
			t.Errorf("the listener wrote %d lines naming caller %q of class %s on the %s path, want 1", len(lines), send.caller, send.class, send.path)
		}
	}
}

// deregistrationSeries is the sample of envoy_session_deregistrations_total for result and caller.
func deregistrationSeries(result, caller string) string {
	return fmt.Sprintf(`envoy_session_deregistrations_total{result=%q,caller=%q}`, result, caller)
}

// deregistrationResults and deregistrationCallers are the fixed lists of the series, other among
// them.
var (
	deregistrationResults = []string{"deleted", "kept_another_instance", "kept_later_registration", "kept_lost_race", "refused", "unavailable", "abandoned", "other"}
	deregistrationCallers = []string{"daemon_clean_stop", "session", "other"}
)

// requireDeregistrations fails the row for each result and caller met counts otherwise than want,
// a pair want leaves out being 0.
func requireDeregistrations(t *testing.T, met *metrics.Registry, want map[[2]string]float64) {
	t.Helper()
	for _, result := range deregistrationResults {
		for _, caller := range deregistrationCallers {
			if got, expected := seriesValue(t, met, deregistrationSeries(result, caller)), want[[2]string{result, caller}]; got != expected {
				t.Errorf("%s = %v, want %v", deregistrationSeries(result, caller), got, expected)
			}
		}
	}
}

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
// the delete is sent: it writes the stored record back through the legacy handle (lostRace),
// answers natsgo.ErrTimeout (failing), or reports its arrival and waits for the row's release
// (held), and it reports whether the delete was held. Every other key passes.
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
// jetstream twin (deregistrationFaultsJS) over the jetstream handle the registry's deletes under
// their caller's context go through (watchHandleFor).
func (kv *deregistrationFaults) wrap(handle bus.KeyValue) bus.KeyValue {
	kv.KeyValue = handle.Legacy()
	return bus.NewKeyValue(kv, watchHandleFor(kv, handle.WatchHandle()), handle.Streams())
}

func (kv *deregistrationFaults) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &deregistrationFaultsJS{KeyValue: inner, kv: kv}
}

// deregistrationFaultsJS is deregistrationFaults' jetstream twin, which the route's deletes reach
// (bus.KeyValue.DeleteWithin, and so DeleteAt and DeleteAtRead): each delete takes the same fault
// over the wrapper's own state (deregistrationFaults.fault). A held delete stands for one already
// on the wire when the route or its caller stops waiting, so it is sent under a context their end
// does not end (context.WithoutCancel), as the legacy delete, which takes no context, went on.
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

// Each request DELETE /v1/sessions/<session_id> ends is counted once in
// envoy_session_deregistrations_total, at its first final status: abandoned where the caller's
// request ended by then, whatever status follows, 200 included; otherwise deleted for a 200 that
// removed the registration or found it absent, conditional or unconditional, each kept result for
// its 200, refused for each 4xx and unavailable for each 5xx, the route's own budget running out
// while the caller waits among them. The caller is daemon_clean_stop where daemonCleanStop admitted
// the request and session otherwise; a request the listener's authentication refuses before the
// route counts nothing.
func TestEachDeregistrationIsCountedOnceByResultAndCaller(t *testing.T) {
	t.Parallel()

	t.Run("each result of a session's request", func(t *testing.T) {
		t.Parallel()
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
		met := metrics.New()
		budget := clocktest.New(time.Now())
		handler := deleteSessionHandler(&listenerDeps{sessions: sessions, census: newCensusSeries(met), clock: budget}, logging.New("test"))
		serve := func(ctx context.Context, method, path string) int {
			t.Helper()
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, method, path, nil))
			return recorder.Code
		}
		want := map[[2]string]float64{}
		expect := func(status, wantStatus int, result string) {
			t.Helper()
			if status != wantStatus {
				t.Fatalf("the request counted %s answered %d, want %d", result, status, wantStatus)
			}
			want[[2]string{result, "session"}]++
		}
		ctx := testwait.Context(t)

		// deleted: a present registration, its repeat over the absent key, and a conditional stop of
		// an absent key.
		putSessionForInstance(t, sessions, "ses_dereg_present", "")
		expect(serve(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_present"), http.StatusOK, "deleted")
		expect(serve(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_present"), http.StatusOK, "deleted")
		expect(serve(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_never?client_instance_id=4f1c2a9e8b7d6c5a"), http.StatusOK, "deleted")
		// The three kept answers.
		putSessionForInstance(t, sessions, "ses_dereg_other_instance", "b2b2b2b2b2b2b2b2")
		expect(serve(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_other_instance?client_instance_id=4f1c2a9e8b7d6c5a"), http.StatusOK, "kept_another_instance")
		putSessionForInstance(t, sessions, "ses_dereg_later", "")
		later, err := sessions.Get("ses_dereg_later")
		if err != nil {
			t.Fatalf("read ses_dereg_later: %v", err)
		}
		expect(serve(ctx, http.MethodDelete, fmt.Sprintf("/v1/sessions/ses_dereg_later?if_not_registered_after=%d", later.UpdatedAt-1)), http.StatusOK, "kept_later_registration")
		putSessionForInstance(t, sessions, "ses_dereg_lost_race", "")
		faults.mu.Lock()
		faults.lostRace = "ses_dereg_lost_race"
		faults.mu.Unlock()
		expect(serve(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_lost_race?client_instance_id=4f1c2a9e8b7d6c5a"), http.StatusOK, "kept_lost_race")
		// refused: another method, a moment that is no millisecond count.
		expect(serve(ctx, http.MethodGet, "/v1/sessions/ses_dereg_present"), http.StatusMethodNotAllowed, "refused")
		expect(serve(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_present?if_not_registered_after=soon"), http.StatusBadRequest, "refused")
		// unavailable: a delete the bus did not answer.
		putSessionForInstance(t, sessions, "ses_dereg_unanswered", "")
		faults.mu.Lock()
		faults.failing = "ses_dereg_unanswered"
		faults.mu.Unlock()
		expect(serve(ctx, http.MethodDelete, "/v1/sessions/ses_dereg_unanswered"), http.StatusServiceUnavailable, "unavailable")
		// unavailable: the route's own budget runs out while its delete waits and the caller still
		// waits.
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
		expect(testwait.Receive(t, "the budget row's answer", status), http.StatusServiceUnavailable, "unavailable")
		release()
		// abandoned: the caller's request ends while its delete waits, before the route's error.
		putSessionForInstance(t, sessions, "ses_dereg_hung_up", "")
		arrived, release = faults.hold("ses_dereg_hung_up")
		caller, hangUp := context.WithCancel(ctx)
		go func() { status <- serve(caller, http.MethodDelete, "/v1/sessions/ses_dereg_hung_up") }()
		testwait.Receive(t, "the hung-up row's delete to arrive at the bucket", arrived)
		hangUp()
		if got := testwait.Receive(t, "the hung-up row's answer", status); got < http.StatusInternalServerError {
			t.Fatalf("the request whose caller hung up during its delete answered %d, want the route's 5xx", got)
		}
		want[[2]string{"abandoned", "session"}]++
		release()
		// abandoned before the route reads anything: a request that ended before it arrived, whose
		// method the route refuses.
		ended, end := context.WithCancel(ctx)
		end()
		if got := serve(ended, http.MethodGet, "/v1/sessions/ses_dereg_present"); got != http.StatusMethodNotAllowed {
			t.Fatalf("the ended request answered %d, want 405", got)
		}
		want[[2]string{"abandoned", "session"}]++
		// abandoned with a 200: the caller's request ends after the delete landed and before the
		// route writes its answer. The registry's change report of the delete's reconciliation runs
		// between the two, on the route's goroutine; the cache's watcher is stopped first, so no
		// delivery of the delete marker reports the change from another goroutine before the
		// delete's own answer.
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
		if !hungUp.Load() || code != http.StatusOK {
			t.Fatalf("the late hang-up row answered %d (hung up %t), want 200 after the caller's request ended", code, hungUp.Load())
		}
		want[[2]string{"abandoned", "session"}]++
		requireDeregistrations(t, met, want)
	})

	t.Run("the daemon's clean stop and what authentication refuses", func(t *testing.T) {
		t.Parallel()
		rig := newBrokerRig(t)
		met := metrics.New()
		rig.deps.census = newCensusSeries(met)
		const daemonToken, revoked, sessionToken = "access-token-of-the-stopping-daemon", "access-token-revoked-before-the-route", "access-token-of-the-stopped-session"
		rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
		rig.broker.Says(revoked, ciphertoken.Introspection{Active: false})
		rig.broker.Says(sessionToken, sessionAnswer("ses_dereg_own", "ada@example.com", rig.caller.JKT()))
		for _, id := range []string{"ses_dereg_role", "ses_dereg_own", "ses_dereg_unconditional"} {
			rig.register(t, id)
		}
		call := func(token, path string, want int) {
			t.Helper()
			if answer := rig.call(t, rig.handler, http.MethodDelete, token, path, ""); answer.Code != want {
				t.Fatalf("DELETE %s under %s answered %d, want %d: %s", path, token, answer.Code, want, answer.Body.String())
			}
		}
		// The daemon's clean stop, and its repeat over the absent key.
		call(daemonToken, cleanStopPath("ses_dereg_role"), http.StatusOK)
		call(daemonToken, cleanStopPath("ses_dereg_role"), http.StatusOK)
		// The daemon's unconditional delete of another session is refused as that session's.
		call(daemonToken, "/v1/sessions/ses_dereg_unconditional", http.StatusForbidden)
		// A session's own stop.
		call(sessionToken, "/v1/sessions/ses_dereg_own", http.StatusOK)
		// A token the broker answers inactive is refused before the route.
		if answer := rig.call(t, rig.handler, http.MethodDelete, revoked, "/v1/sessions/ses_dereg_own", ""); answer.Code != http.StatusUnauthorized {
			t.Fatalf("a revoked token answered %d, want 401 before the route: %s", answer.Code, answer.Body.String())
		}
		requireDeregistrations(t, met, map[[2]string]float64{
			{"deleted", "daemon_clean_stop"}: 2,
			{"refused", "session"}:           1,
			{"deleted", "session"}:           1,
		})
	})
}

type deregistrationStatusWriter struct {
	*httptest.ResponseRecorder
	after func()
}

func (w *deregistrationStatusWriter) WriteHeader(status int) {
	w.ResponseRecorder.WriteHeader(status)
	w.after()
}

// Commitment, not handler return, fixes the deregistration count. No counter recovers a panic or
// invents a status, and ending the caller after commitment cannot revise the first result.
func TestDeregistrationCountsOnlyItsFirstFinalStatus(t *testing.T) {
	t.Parallel()
	t.Run("a committed status survives panic unwinding", func(t *testing.T) {
		t.Parallel()
		_, sessions := setupSessionsTest(t, nil, nil)
		met := metrics.New()
		handler := deleteSessionHandler(&listenerDeps{sessions: sessions, census: newCensusSeries(met)}, logging.New("test"))
		writer := &deregistrationStatusWriter{ResponseRecorder: httptest.NewRecorder(), after: func() { panic("after commitment") }}
		panicked := false
		func() {
			defer func() {
				if recover() != nil {
					panicked = true
				}
			}()
			handler.ServeHTTP(writer, httptest.NewRequest(http.MethodDelete, "/v1/sessions/ses_absent_panic", nil))
		}()
		if !panicked || writer.Code != http.StatusOK {
			t.Fatalf("panic=%t, status=%d; want a propagated panic after 200", panicked, writer.Code)
		}
		requireDeregistrations(t, met, map[[2]string]float64{{"deleted", "session"}: 1})
	})
	t.Run("an uncommitted panic invents no count", func(t *testing.T) {
		t.Parallel()
		_, sessions := setupSessionsTest(t, nil, nil)
		putSessionForInstance(t, sessions, "ses_before_status_panic", "")
		sessions.StopWatch()
		stop := sessions.OnChange(func(change session.Change) {
			if change.SessionID == "ses_before_status_panic" && change.Entry == nil {
				panic("before any status")
			}
		})
		defer stop()
		met := metrics.New()
		handler := deleteSessionHandler(&listenerDeps{sessions: sessions, census: newCensusSeries(met)}, logging.New("test"))
		writer := httptest.NewRecorder()
		panicked := false
		func() {
			defer func() {
				if recover() != nil {
					panicked = true
				}
			}()
			handler.ServeHTTP(writer, httptest.NewRequest(http.MethodDelete, "/v1/sessions/ses_before_status_panic", nil))
		}()
		if !panicked {
			t.Fatal("the route suppressed the pre-status panic")
		}
		requireDeregistrations(t, met, nil)
	})
	t.Run("caller end after the first status does not revise it", func(t *testing.T) {
		t.Parallel()
		_, sessions := setupSessionsTest(t, nil, nil)
		met := metrics.New()
		handler := deleteSessionHandler(&listenerDeps{sessions: sessions, census: newCensusSeries(met)}, logging.New("test"))
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		writer := &deregistrationStatusWriter{ResponseRecorder: httptest.NewRecorder(), after: cancel}
		handler.ServeHTTP(writer, httptest.NewRequestWithContext(ctx, http.MethodDelete, "/v1/sessions/ses_absent_commit?client_instance_id=instance", nil))
		if writer.Code != http.StatusOK || ctx.Err() == nil {
			t.Fatalf("status=%d, context=%v; want 200 with the caller ended after it", writer.Code, ctx.Err())
		}
		requireDeregistrations(t, met, map[[2]string]float64{{"deleted", "session"}: 1})
	})
}
