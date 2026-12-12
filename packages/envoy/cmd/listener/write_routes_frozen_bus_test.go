package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// writeRouteRig is a listener's stores and /v1 routes on a bus reached through the relay
// TestASendAndAPublishAnswerABusThatStoppedAnsweringInsideTheBudget freezes.
type writeRouteRig struct {
	relay     *listenerRelay
	registry  *store.Registry
	sessions  *session.SessionRegistry
	consumers *sessionDelivery
	mux       *http.ServeMux
}

func newWriteRouteRig(t *testing.T, clk clock.Clock) *writeRouteRig {
	t.Helper()
	relay := startListenerRelay(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's bus through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	stores := openStampRig(t, client)
	mux := http.NewServeMux()
	// The session consumers connect to the server directly, not through the relay: the freeze
	// under test is the store's, and a registration reaches the store only once it has its
	// consumer.
	consumers := setupSessionConsumers(t, client)
	consumers.clock = clk
	registerV1Routes(mux, withRoleClaimDrain(t, &listenerDeps{
		client: client, registry: stores.registry, sessions: stores.sessions, consumers: consumers, clock: clk,
	}), "test-machine", logging.New("test"))
	return &writeRouteRig{relay: relay, registry: stores.registry, sessions: stores.sessions, consumers: consumers, mux: mux}
}

// observedSessionLeaderRead delegates to the real bucket through the frozen relay.
// That read can make its own deadline when it receives no deadline from the route.
// The 503 alone cannot distinguish those two DeadlineExceeded errors.
type observedSessionLeaderRead struct {
	nats.KeyValue
	leader  bus.KeyValue
	key     string
	started chan<- context.Context
}

func (kv observedSessionLeaderRead) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if key == kv.key {
		select {
		case kv.started <- ctx:
		default:
		}
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

// observeSessionLeaderRead returns the context of a leader read of key through sessions' bucket
// handle as that read starts; a read that starts while an earlier one is still unread is not
// reported. delivery is as swapSessionHandle takes it.
func observeSessionLeaderRead(t *testing.T, delivery *sessionDelivery, sessions *session.SessionRegistry, key string) <-chan context.Context {
	t.Helper()
	started := make(chan context.Context, 1)
	swapSessionHandle(t, delivery, sessions, func(old bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(observedSessionLeaderRead{old.Legacy(), old, key, started}, old.WatchHandle(), old.Streams())
	})
	return started
}

func (rig *writeRouteRig) register(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := rig.sessions.Put(id, session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/test/" + id, Title: id}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
		if _, err := rig.sessions.Get(id); err != nil {
			t.Fatalf("the listener's session cache does not hold %s (%v)", id, err)
		}
	}
}

func (rig *writeRouteRig) answer(t *testing.T, method, path, body string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return routeAnswer(t, rig.mux.ServeHTTP, httptest.NewRequest(method, path, strings.NewReader(body)))
}

// startBudgetAnswer records when the handler writes its response, not when the test reads it.
func startBudgetAnswer(fake *clocktest.Fake, handler http.HandlerFunc, req *http.Request) <-chan *roleBudgetResponse {
	answered := make(chan *roleBudgetResponse, 1)
	go func() {
		recorder := &roleBudgetResponse{ResponseRecorder: httptest.NewRecorder(), now: fake.Now}
		handler.ServeHTTP(recorder, req)
		answered <- recorder
	}()
	return answered
}

func markBeforeBudget(t *testing.T, fake *clocktest.Fake, what string, deadline time.Time) {
	t.Helper()
	before := deadline.Add(-time.Nanosecond)
	marker := fake.After(before.Sub(fake.Now()))
	fake.Set(before)
	testwait.Receive(t, "the marker just before "+what+" expires", marker)
}

func wantAnswerAtBudget(t *testing.T, what string, deadline time.Time, answer *roleBudgetResponse) {
	t.Helper()
	if !answer.writtenAt.Equal(deadline) {
		t.Fatalf("%s wrote status %d at %s, want %s: %s", what, answer.Code, answer.writtenAt, deadline, answer.Body)
	}
}

// Expire only after the relay has swallowed this request's bus call.
func expireFrozenRoute(t *testing.T, fake *clocktest.Fake, relay *listenerRelay, route string, deadline time.Time) {
	t.Helper()
	fake.AwaitArmedAt(t, route+" budget", deadline)
	testwait.Receive(t, "the relay to swallow the bus call for "+route, relay.swallowed)
	fake.Set(deadline)
}

// The caller has no deadline. Cancel it only after the fake has ended the route's
// budget. Expiry reaches a correctly bounded store call first, so its error is
// DeadlineExceeded. A call on the caller's context gets Canceled instead. Where
// JetStream can return DeadlineExceeded itself, the row also checks the source.
func answerFrozenRouteAtBudget(t *testing.T, fake *clocktest.Fake, relay *listenerRelay, handler http.HandlerFunc, req *http.Request, budget time.Duration, alsoArmed ...time.Time) string {
	t.Helper()
	route := req.Method + " " + req.URL.Path
	// Keep the original 4 s ceiling without measuring any wall-clock time.
	if limit := min(4*time.Second, contracts.ListenerCallTimeout); budget <= 0 || budget >= limit {
		t.Fatalf("%s budget = %s, want a positive budget below %s", route, budget, limit)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	deadline := fake.Now().Add(budget)
	answered := startBudgetAnswer(fake, handler, req.WithContext(ctx))
	for _, at := range alsoArmed {
		fake.AwaitArmedAt(t, route+" request budget", at)
	}
	expireFrozenRoute(t, fake, relay, route, deadline)
	cancel()
	answer := testwait.Receive(t, route+" to refuse the silent bus at its budget", answered)
	wantAnswerAtBudget(t, route, deadline, answer)
	refusal := wantWriteBusUnanswered(t, route+" with the bus silent", answer.ResponseRecorder)
	if !strings.HasSuffix(refusal, ": "+context.DeadlineExceeded.Error()) {
		t.Fatalf("%s refusal = %q, want the route's deadline (%s) to end the frozen store call", route, refusal, context.DeadlineExceeded)
	}
	return refusal
}

// wantWriteBusUnanswered asserts the named 503 with Retry-After: 1. route names the request and
// the outage it met.
func wantWriteBusUnanswered(t *testing.T, route string, recorder *httptest.ResponseRecorder) string {
	t.Helper()
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("%s: status %d, body %s; want 503", route, recorder.Code, recorder.Body.String())
	}
	var refusal listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal %s: %v", recorder.Body.String(), err)
	}
	if !strings.HasPrefix(refusal.Error, busUnansweredPrefix) {
		t.Fatalf("the refusal reads %q, want it to begin %q", refusal.Error, busUnansweredPrefix)
	}
	if got := recorder.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want 1", got)
	}
	t.Logf("%s: 503: %s", route, refusal.Error)
	return refusal.Error
}

// Every /v1 route that writes - subscribe, unsubscribe, DELETE /v1/interests/<session_id>, POST
// /v1/roles/set and DELETE /v1/sessions/<session_id> - does its store work within
// sendRequestBudget of the request's own context. nats.go's KV reads and writes take no context
// and wait out the JetStream MaxWait (10 s), as long as this listener's HTTP write timeout, so on a
// bus that went silent without closing the connection each route must still answer the named 503
// with Retry-After: 1 inside the caller's 5 s attempt.
//
// The record each frozen request needs is not in the interest cache, so the read it makes first
// goes to the bucket; for subscribe and unsubscribe a second request names a session whose record
// is cached, so the plan or the unsubscribe's first read is answered from memory and the write's
// own work is what meets the silent bus - the row read a registration's compare-and-swap is built
// from and fenced on (store.Registry.UpsertPlanned), and the unsubscribe's write itself. POST
// /v1/roles/set first reads the claimant's session from the bucket, and DELETE
// /v1/sessions/<session_id> reads before it deletes. Each row controls for a bad request by
// serving the same route before the freeze for a session of its own.
func TestTheWriteRoutesAnswerABusThatStoppedAnsweringInsideTheBudget(t *testing.T) {
	t.Parallel()
	const (
		topic      = "notifications.team.write-routes"
		otherTopic = "notifications.team.write-routes-other"
		control    = "ses_write_routes_control"
		target     = "ses_write_routes_frozen"
	)
	subscribe := func(id, topic string) string {
		return `{"session_id":"` + id + `","topics":["` + topic + `"],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"}}`
	}
	unsubscribe := func(id, topic string) string {
		return `{"session_id":"` + id + `","topics":["` + topic + `"]}`
	}

	interest := func(id string) string { return "/v1/interests/" + id }
	sessionPath := func(id string) string { return "/v1/sessions/" + id }
	claim := func(id string) string { return `{"session_id":"` + id + `","role":"write-routes"}` }
	t.Run("frozen", func(t *testing.T) {
		for _, row := range []struct {
			name, method string
			path, body   func(string) string
			want         int
			registered   bool
			cached       bool
		}{
			{"subscribe", http.MethodPost, func(string) string { return "/v1/interests/subscribe" }, func(id string) string { return subscribe(id, topic) }, http.StatusOK, false, false},
			{"subscribe a cached session", http.MethodPost, func(string) string { return "/v1/interests/subscribe" }, func(id string) string { return subscribe(id, "notifications.team.write-routes-new") }, http.StatusOK, false, true},
			{"unsubscribe", http.MethodPost, func(string) string { return "/v1/interests/unsubscribe" }, func(id string) string { return unsubscribe(id, topic) }, http.StatusOK, false, false},
			{"unsubscribe a cached session", http.MethodPost, func(string) string { return "/v1/interests/unsubscribe" }, func(id string) string { return unsubscribe(id, otherTopic) }, http.StatusOK, false, true},
			{"delete interests", http.MethodDelete, interest, func(string) string { return "" }, http.StatusNoContent, false, false},
			{"claim a role", http.MethodPost, func(string) string { return "/v1/roles/set" }, claim, http.StatusOK, true, false},
			{"delete a session", http.MethodDelete, sessionPath, func(string) string { return "" }, http.StatusOK, true, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				fake := clocktest.New(time.Unix(0, 0))
				rig := newWriteRouteRig(t, fake)
				rig.register(t, control)
				if row.registered {
					rig.register(t, target)
				}
				seed := func(id string) {
					t.Helper()
					if _, err := rig.registry.Upsert(store.Interest{SessionID: id, MachineID: "test-machine", Dir: "/test/" + id},
						[]string{contracts.LegacyAgentSubject(id), topic, otherTopic}); err != nil {
						t.Fatalf("write %s's interest record: %v", id, err)
					}
				}
				seed(control)
				if row.cached {
					seed(target)
				}
				// Install the observer before the control, whose consumer delete reads the
				// bucket in the background after the handler answers.
				var leaderRead <-chan context.Context
				if row.method == http.MethodDelete && row.path(target) == sessionPath(target) {
					leaderRead = observeSessionLeaderRead(t, rig.consumers, rig.sessions, target)
				}
				if recorder := testwait.Receive(t, "the control "+row.name+" to answer", rig.answer(t, row.method, row.path(control), row.body(control))); recorder.Code != row.want {
					t.Fatalf("%s %s with the bus answering: status %d, body %s; want %d", row.method, row.path(control), recorder.Code, recorder.Body.String(), row.want)
				}
				if _, cached := rig.registry.Cached(target); cached != row.cached {
					t.Fatalf("%s's interest record cached = %t, want %t", target, cached, row.cached)
				}
				// The control DELETE of a session answers before its consumer delete runs
				// (deleteAfterAnswer), and that delete's calls go through the relay with a bound
				// on fake, so one still running at the freeze would stall until the rig's cleanup
				// waits it out (awaitConsumerDeletesAtEnd). It ends here, on the bus that answers.
				awaitConsumerDeletes(t, rig.consumers, "the relay freezes")

				rig.relay.arm(target, 1)
				req := httptest.NewRequest(row.method, row.path(target), strings.NewReader(row.body(target)))
				answerFrozenRouteAtBudget(t, fake, rig.relay, rig.mux.ServeHTTP, req, sendRequestBudget)
				if leaderRead != nil {
					readCtx := testwait.Receive(t, "the frozen session leader read's context", leaderRead)
					if err := readCtx.Err(); err != context.DeadlineExceeded {
						t.Fatalf("the frozen session leader read's context ended with %v, want the route's deadline (%v), not the leader read's own wait", err, context.DeadlineExceeded)
					}
				}
			})
		}
	})
}

// POST /v1/roles/set's claim (store.Registry.SetRoleWithPrevious) and a soft claim's read of the
// role's holder are role-bucket calls the claimant's registration write does not reach, so each
// is frozen on its own here: the relay passes everything up to the first protocol line naming the
// role bucket and swallows that line and every one after it. For the hard claim's read that is
// the read of the claim from the stream's leader (bus.KeyValue.ReadFromLeader), the stream
// message get published to $JS.API.STREAM.MSG.GET.KV_<bucket>; for the soft claim's read it is
// the direct get, published to $JS.API.DIRECT.GET; for the claim's write it is the
// hard claim's conditional publish of the claim to its own subject, which nats.go sends after
// the read and the claimant's interest write have answered, so the write itself is what meets the
// silent bus, and the rollback that follows a write that did not answer must not take the request
// past its budget either. The negative control is a hard claim of another role
// (role-store-control) by the same claimant on the same rig before the freeze: it is served.
func TestAClaimWhoseRoleStoreStopsAnsweringIsAnsweredInsideTheBudget(t *testing.T) {
	t.Parallel()
	const (
		claimant     = "ses_role_store_claimant"
		path         = "/v1/roles/set"
		callerBudget = 500 * time.Millisecond
		writeTrigger = "PUB $KV." + bus.RoleClaimBucket + ".role-store-write"
		writeBody    = `{"session_id":"` + claimant + `","role":"role-store-write"}`
		route        = "POST " + path
	)
	newRig := func(t *testing.T, clk clock.Clock) *writeRouteRig {
		t.Helper()
		rig := newWriteRouteRig(t, clk)
		rig.register(t, claimant)
		if recorder := testwait.Receive(t, "the control role claim to answer", rig.answer(t, http.MethodPost, path, `{"session_id":"`+claimant+`","role":"role-store-control"}`)); recorder.Code != http.StatusOK {
			t.Fatalf("POST /v1/roles/set with the bus answering: status %d, body %s; want 200", recorder.Code, recorder.Body.String())
		}
		return rig
	}
	for _, freeze := range []struct {
		name, trigger, body string
		callerEndsWrite     bool
		readsFromLeader     bool
	}{
		{"the claim's read", "role-store-read", `{"session_id":"` + claimant + `","role":"role-store-read"}`, false, true},
		{"a soft claim's read", "role-store-soft", `{"session_id":"` + claimant + `","role":"role-store-soft","soft":true}`, false, false},
		{"the claim's write", writeTrigger, writeBody, true, true},
	} {
		t.Run(freeze.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Unix(0, 0))
			var clk clock.Clock = fake
			if freeze.callerEndsWrite {
				// The store's claimCleanupContext detaches cancellation and uses a wall-clock
				// timer at the caller's deadline (or claimCleanupWindow without a deadline).
				// The 500 ms deadline is allowed because every placement gives the same named 503.
				// The caller may expire before the write. Check the response first and log
				// whether the relay swallowed the write without waiting for that event.
				clk = clock.Real()
			}
			rig := newRig(t, clk)
			rig.relay.arm(freeze.trigger, 1)
			request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(freeze.body))
			if !freeze.callerEndsWrite {
				refusal := answerFrozenRouteAtBudget(t, fake, rig.relay, rig.mux.ServeHTTP, request, sendRequestBudget)
				// The refusal must name the claim read the store gave up at the route's deadline; a
				// JetStream timeout would not name it. A soft claim reads the role's claim with
				// GetLatest, which takes no context, so only bus.BoundedOn's wait ends at the
				// deadline, and the refusal has one correct form. A hard claim reads the claim from
				// the stream's leader on the route's own context, so the leader read and
				// bus.BoundedOn's wait both end at the deadline. bus.BoundedOn lets an answer that is
				// ready when that context ends win, so the refusal names either the context's end or
				// the leader read's own error, which names the key and the bucket it read. Both forms
				// are correct.
				claimRead := "read role " + freeze.trigger + "'s claim: "
				wants := []string{claimRead + context.DeadlineExceeded.Error()}
				if freeze.readsFromLeader {
					wants = append(wants, claimRead+"read key "+freeze.trigger+" of KV bucket "+bus.RoleClaimBucket+" from its stream's leader: "+context.DeadlineExceeded.Error())
				}
				if !slices.ContainsFunc(wants, func(want string) bool { return strings.HasSuffix(refusal, want) }) {
					t.Fatalf("%s refusal = %q, want the claim read abandoned at the route's deadline, ending with one of %q", route, refusal, wants)
				}
				return
			}
			answered := routeAnswer(t, func(w http.ResponseWriter, r *http.Request) {
				ctx, cancel := clock.WithShownTimeout(clk, r.Context(), callerBudget)
				defer cancel()
				rig.mux.ServeHTTP(w, r.WithContext(ctx))
			}, request)
			recorder := testwait.Receive(t, "the hard claim to refuse the unanswered role store", answered)
			wantWriteBusUnanswered(t, route+" with the role store silent", recorder)
			select {
			case <-rig.relay.swallowed:
				t.Logf("%s: the relay swallowed the write", freeze.name)
			default:
				t.Logf("%s: the caller deadline expired before the relay reported swallowing the write", freeze.name)
			}
		})
	}
	t.Run("the claim's write, with the caller's deadline gone before it", func(t *testing.T) {
		t.Parallel()
		rig := newRig(t, clock.Real())
		rig.relay.arm(writeTrigger, 1)
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(writeBody))
		answered := routeAnswer(t, func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithDeadline(r.Context(), time.Unix(0, 0))
			defer cancel()
			rig.mux.ServeHTTP(w, r.WithContext(ctx))
		}, request)
		wantWriteBusUnanswered(t, route+" with the role store silent", testwait.Receive(t, "the claim with an already expired caller deadline to answer", answered))
	})
}

// store.Registry.SetRoleWithPrevious joins a claim that lost its conditional write
// (nats.ErrKeyExists) with its holder read and its rollback (errors.Join). errors.Is finds a store
// answer in any part of a join, so a lost claim joined with a call the bus did not answer was
// answered as the store's own, a 500 with no Retry-After. A join is a store answer only when every
// part of it is; anything else is the bus-unavailable 503 with Retry-After: 1. The controls: a join
// of store answers, a store answer wrapped alone, and a store answer wrapped with its detail by one
// fmt.Errorf (an unreadable record and its decode error) are each still the store's answer.
func TestAJoinedStoreErrorIsTheStoresAnswerOnlyWhenEveryPartIs(t *testing.T) {
	t.Parallel()
	dropped := &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}
	for _, c := range []struct {
		name     string
		err      error
		answered bool
	}{
		{"a lost claim joined with a dropped connection", errors.Join(nats.ErrKeyExists, dropped), false},
		{"a lost claim joined with no responders", errors.Join(nats.ErrKeyExists, nats.ErrNoResponders), false},
		{"a lost claim joined with a join that holds no responders", errors.Join(nats.ErrKeyExists, errors.Join(nats.ErrKeyNotFound, nats.ErrNoResponders)), false},
		{"a wrapped join of a lost claim and a dropped connection", fmt.Errorf("claim: %w", errors.Join(nats.ErrKeyExists, dropped)), false},
		{"a dropped connection alone", dropped, false},
		{"a lost claim joined with no key", errors.Join(nats.ErrKeyExists, nats.ErrKeyNotFound), true},
		{"a lost claim alone", fmt.Errorf("write role r's claim: %w", nats.ErrKeyExists), true},
		{"an unreadable record and its decode error", fmt.Errorf("%w: %w", store.ErrMalformedInterest, errors.New("unexpected end of JSON input")), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := storeAnswered(context.Background(), c.err); got != c.answered {
				t.Fatalf("storeAnswered(%q) = %t, want %t", c.err, got, c.answered)
			}
			recorder := httptest.NewRecorder()
			writeStoreError(context.Background(), recorder, c.err, http.StatusInternalServerError)
			code, retry := recorder.Code, recorder.Header().Get("Retry-After")
			if c.answered && (code == http.StatusServiceUnavailable || retry != "") {
				t.Fatalf("the store's answer %q was answered %d with Retry-After %q, want the route's own status", c.err, code, retry)
			}
			if !c.answered && (code != http.StatusServiceUnavailable || retry != "1") {
				t.Fatalf("%q was answered %d with Retry-After %q (%s), want 503 with Retry-After: 1", c.err, code, retry, recorder.Body.String())
			}
		})
	}
}
