package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAStopWhoseCallerHungUpIsStillCarriedOut(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)

	hungUp := func(t *testing.T, method, token, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		recorder := httptest.NewRecorder()
		rig.handler.ServeHTTP(recorder, brokerTokenRequest(t, rig.caller, method, path, token, body).WithContext(ctx))
		return recorder
	}
	session := func(t *testing.T, id string, warm bool) string {
		t.Helper()
		token := "access-token-of-" + id
		rig.broker.Says(token, sessionAnswer(id, "ada@example.com", rig.caller.JKT()))
		rig.register(t, id)
		if warm {
			if answer := rig.call(t, rig.handler, http.MethodGet, token, "/v1/sessions", ""); answer.Code != http.StatusOK {
				t.Fatalf("GET /v1/sessions to warm the verifier's cache: status %d, body %s", answer.Code, answer.Body.String())
			}
		}
		return token
	}
	carriedOut := func(t *testing.T, what string, answer *httptest.ResponseRecorder, logged, token string) {
		t.Helper()
		if answer.Code != http.StatusOK {
			t.Fatalf("%s whose caller hung up answered %d (%s), want 200 and the stop carried out; logged: %s",
				what, answer.Code, strings.TrimSpace(answer.Body.String()), logged)
		}
		assertBrokerRejectionLog(t, logged, "", token, "")
	}

	for _, row := range []struct {
		name, session string
		warm          bool
	}{
		{name: "deregistration, warm", session: "ses_stop_hung_up_warm", warm: true},
		{name: "deregistration, cold", session: "ses_stop_hung_up_cold"},
	} {
		t.Run(row.name, func(t *testing.T) {
			token := session(t, row.session, row.warm)

			before := rig.logs.Len()
			answer := hungUp(t, http.MethodDelete, token, "/v1/sessions/"+row.session, "")
			carriedOut(t, "the stop of "+row.session, answer, rig.logs.String()[before:], token)
			testwait.Eventually(t, row.session+" gone from the session registry", func() bool {
				_, err := rig.deps.sessions.Get(row.session)
				return err != nil
			})
		})
	}

	t.Run("role release, warm", func(t *testing.T) {
		const (
			id       = "ses_stop_hung_up_release"
			role     = "hung-up-release"
			instance = "process-of-the-hung-up-release"
		)
		token := session(t, id, true)
		if _, _, err := rig.deps.registry.SetRoleWithPrevious(testwait.Context(t),
			store.RoleClaimRequest{SessionID: id, MachineID: "test-machine", ClientInstanceID: instance, Role: role}); err != nil {
			t.Fatalf("claim %s for %s: %v", role, id, err)
		}

		before := rig.logs.Len()
		answer := hungUp(t, http.MethodPost, token, "/v1/interests/unsubscribe",
			`{"session_id":"`+id+`","topics":["`+contracts.RoleTopicPrefix+role+`"],"client_instance_id":"`+instance+`"}`)
		carriedOut(t, "the hand-back of "+role+" by "+id, answer, rig.logs.String()[before:], token)
		if holder, err := rig.deps.registry.RoleHolder(role); err != nil || holder != "" {
			t.Fatalf("%s's holder after the hand-back whose caller hung up = %q, %v; want none", role, holder, err)
		}
	})

	t.Run("control: a write that is no stop still ends with its caller", func(t *testing.T) {
		const id = "ses_stop_hung_up_control"
		token := session(t, id, true)

		before := rig.logs.Len()
		answer := hungUp(t, http.MethodPost, token, "/v1/interests/subscribe",
			`{"session_id":"`+id+`","topics":["notifications.github.rig"],"delivery":{"consumer":true,"epoch":"rig"}}`)
		if answer.Code != http.StatusServiceUnavailable {
			t.Fatalf("a subscribe whose caller hung up answered %d (%s), want the 503 of a check that could not run",
				answer.Code, strings.TrimSpace(answer.Body.String()))
		}
		assertBrokerRejectionLog(t, rig.logs.String()[before:], brokerTokenCheckFailed, token, "")
	})
}

const (
	unsubscribeRoute = "/v1/interests/unsubscribe"

	lateSession  = "ses_late_unfollow"
	lateTopic    = "notifications.team.late-unfollow"
	lateKept     = "notifications.team.late-unfollow-kept"
	lateRole     = "late-unfollow"
	lateInstance = "process-of-" + lateSession
	lateHeld     = "token-the-broker-answers-late"
	lateWarm     = "token-the-broker-answers-at-once"
)

type lateStopRig struct {
	*brokerRig
	still       *clocktest.Fake
	writes      *bucketWriteProbe
	server      *httptest.Server
	asked       chan struct{}
	answerCheck func()
	answers     chan *httptest.ResponseRecorder
}

func newLateStopRig(t *testing.T) *lateStopRig {
	t.Helper()
	r := &lateStopRig{brokerRig: newBrokerRig(t), still: clocktest.New(time.Now()), writes: &bucketWriteProbe{},
		asked: make(chan struct{}), answers: make(chan *httptest.ResponseRecorder, 1)}
	registry, err := store.Open(testwait.Context(t), r.deps.client.Conn, store.WithReplicas(1), store.WithRequestWait(untilGiveUp(t)), store.WithBucketWrap(r.writes.wrap))
	if err != nil {
		t.Fatalf("open the interest registry whose writes the test holds: %v", err)
	}
	if err := registry.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("warm the interest registry whose writes the test holds: %v", err)
	}
	r.deps.registry = registry
	onStillClock(r.deps, r.still)
	tokens, broker := stubBrokerTokens(t, r.deps.client)
	r.broker = broker
	r.handler = apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", r.logs), clock: r.still}, r.routes)

	released := make(chan struct{})
	r.answerCheck = sync.OnceFunc(func() { close(released) })
	answer := sessionAnswer(lateSession, "ada@example.com", r.caller.JKT())
	broker.Says(lateWarm, answer)
	broker.Answers(lateHeld, func(w http.ResponseWriter) {
		close(r.asked)
		<-released
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Errorf("answer the held token check: %v", err)
		}
	})
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		recorder := httptest.NewRecorder()
		r.handler.ServeHTTP(recorder, request)
		r.answers <- recorder
	}))
	t.Cleanup(r.server.Close)
	t.Cleanup(r.answerCheck)
	r.register(t, lateSession)
	r.follow(t, lateKept, lateTopic)
	return r
}

func (r *lateStopRig) follow(t *testing.T, topics ...string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": lateSession, "topics": topics, "client_instance_id": lateInstance,
		"delivery": map[string]any{"consumer": true, "epoch": "rig"}})
	if err != nil {
		t.Fatal(err)
	}
	if answer := r.send(t, lateWarm, "/v1/interests/subscribe", string(body)); answer.Code != http.StatusOK {
		t.Fatalf("follow %v: status %d, body %s", topics, answer.Code, answer.Body.String())
	}
}

func (r *lateStopRig) claim(t *testing.T) {
	t.Helper()
	if _, _, err := r.deps.registry.SetRoleWithPrevious(testwait.Context(t),
		store.RoleClaimRequest{SessionID: lateSession, MachineID: "test-machine", ClientInstanceID: lateInstance, Role: lateRole}); err != nil {
		t.Fatalf("claim %s for %s: %v", lateRole, lateSession, err)
	}
}

func unfollowOf(t *testing.T, topics ...string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": lateSession, "topics": slices.Concat([]string{}, topics), "client_instance_id": lateInstance})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func (r *lateStopRig) start(t *testing.T, method, path, body string) (hangUp func()) {
	t.Helper()
	signed := brokerTokenRequest(t, r.caller, method, path, lateHeld, body)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(ctx, method, r.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header = signed.Header.Clone()
	transport := &http.Transport{DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	ended := make(chan error, 1)
	go func() {
		response, err := transport.RoundTrip(request)
		if err == nil {
			response.Body.Close()
		}
		ended <- err
	}()
	testwait.Receive(t, "the listener to ask the broker about the first call's token", r.asked)
	return func() {
		t.Helper()
		cancel()
		if err := testwait.Receive(t, "the first call's client to give up", ended); !errors.Is(err, context.Canceled) {
			t.Fatalf("the first call ended with %v before its client gave up", err)
		}
	}
}

func (r *lateStopRig) holdFirstWrite(t *testing.T) (reached <-chan struct{}, release func()) {
	t.Helper()
	at, released := make(chan struct{}), make(chan struct{})
	release = sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	var held atomic.Bool
	r.writes.set(func() {
		r.writes.beforeUpdate = func(key string) {
			if key == lateSession && held.CompareAndSwap(false, true) {
				close(at)
				<-released
			}
		}
	})
	return at, release
}

func (r *lateStopRig) topics(t *testing.T) []string {
	t.Helper()
	row, err := r.deps.registry.Get(testwait.Context(t), lateSession)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the interest row of %s: %v", lateSession, err)
	}
	return slices.Sorted(slices.Values(slices.DeleteFunc(slices.Clone(row.Topics), func(topic string) bool {
		return topic == contracts.LegacyAgentSubject(lateSession) || strings.HasPrefix(topic, contracts.RoleTopicPrefix)
	})))
}

func (r *lateStopRig) requireFollows(t *testing.T, what string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := r.topics(t); !slices.Equal(got, want) {
		t.Errorf("%s: the interest row of %s names %v, want %v", what, lateSession, got, want)
	}
	info, err := r.deps.consumers.consumers.Info(testwait.Context(t), lateSession)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", lateSession, err)
	}
	filters := bus.SessionConsumerFilters(bus.SessionOwnSubjects(lateSession), sessionConsumerFilter(lateSession, want))
	slices.Sort(filters)
	if got := slices.Sorted(slices.Values(info.Config.FilterSubjects)); !slices.Equal(got, filters) {
		t.Errorf("%s: the consumer of %s filters on %v, want %v", what, lateSession, got, filters)
	}
}

func (r *lateStopRig) requireHolder(t *testing.T, what, want string) {
	t.Helper()
	if holder, err := r.deps.registry.RoleHolder(lateRole); err != nil || holder != want {
		t.Errorf("%s: %s is held by %q, %v; want %q", what, lateRole, holder, err, want)
	}
}

func (r *lateStopRig) requireAnswer(t *testing.T, what string, want int) {
	t.Helper()
	answer := testwait.Receive(t, "the listener to end the first call", r.answers)
	if answer.Code != want {
		t.Errorf("%s: the listener ended the first call with %d (%s), want %d", what, answer.Code, strings.TrimSpace(answer.Body.String()), want)
	}
	if want != http.StatusServiceUnavailable {
		return
	}
	var refusal listenerwire.APIError
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || refusal.Code != listenerwire.CodeBusUnanswered || answer.Header().Get("Retry-After") != "1" {
		t.Errorf("%s: the listener ended the first call with %s (Retry-After %q, %v), want %s with Retry-After 1, after which a client asks again",
			what, strings.TrimSpace(answer.Body.String()), answer.Header().Get("Retry-After"), err, listenerwire.CodeBusUnanswered)
	}
}

func TestALateUnfollowTakesOutNoNewerFollow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		topics []string
		stands bool
	}{
		{name: "the token check was slow", topics: []string{lateTopic}},
		{name: "the token check was slow, and the first call's connection still stands", topics: []string{lateTopic}, stands: true},
		{name: "the token check was slow, and the call also names a role", topics: []string{contracts.RoleTopicPrefix + lateRole, lateTopic}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newLateStopRig(t)
			body, withRole := unfollowOf(t, row.topics...), len(row.topics) > 1
			if withRole {
				rig.claim(t)
			}
			hangUp := rig.start(t, http.MethodPost, unsubscribeRoute, body)
			if !row.stands {
				hangUp()
			}
			rig.still.Advance(contracts.ListenerCallTimeout)
			if answer := rig.send(t, lateWarm, unsubscribeRoute, body); answer.Code != http.StatusOK {
				t.Fatalf("the unfollow's second try: status %d, body %s", answer.Code, answer.Body.String())
			}
			rig.requireFollows(t, "after the second try", lateKept)
			rig.follow(t, lateKept, lateTopic)
			if withRole {
				rig.requireHolder(t, "after the second try", "")
				rig.claim(t)
			}
			rig.answerCheck()
			rig.requireAnswer(t, "the first try", http.StatusServiceUnavailable)
			rig.requireFollows(t, "after the first try ended", lateKept, lateTopic)
			if withRole {
				rig.requireHolder(t, "after the first try ended", lateSession)
			}
		})
	}

	t.Run("the token check and the write each took a part of the limit", func(t *testing.T) {
		t.Parallel()
		rig := newLateStopRig(t)
		rig.start(t, http.MethodPost, unsubscribeRoute, unfollowOf(t, lateTopic))
		reached, release := rig.holdFirstWrite(t)
		rig.still.Advance(2 * time.Second)
		rig.answerCheck()
		testwait.Receive(t, "the first try to reach its write of the row", reached)
		rig.still.Advance(contracts.ListenerCallTimeout - 2*time.Second)
		if answer := rig.send(t, lateWarm, unsubscribeRoute, unfollowOf(t, lateTopic)); answer.Code != http.StatusOK {
			t.Fatalf("the unfollow's second try: status %d, body %s", answer.Code, answer.Body.String())
		}
		rig.requireFollows(t, "after the second try", lateKept)
		rig.follow(t, lateKept, lateTopic)
		release()
		rig.requireAnswer(t, "the first try", http.StatusServiceUnavailable)
		rig.requireFollows(t, "after the first try ended", lateKept, lateTopic)
	})
}

func TestAStopThatOutlivesItsCallerKeepsItsTime(t *testing.T) {
	t.Parallel()
	t.Run("a role's hand-back past an unfollow's limit", func(t *testing.T) {
		t.Parallel()
		rig := newLateStopRig(t)
		rig.claim(t)
		rig.start(t, http.MethodPost, unsubscribeRoute, unfollowOf(t, contracts.RoleTopicPrefix+lateRole))()
		rig.still.Advance(contracts.ListenerCallTimeout)
		rig.answerCheck()
		rig.requireAnswer(t, "the hand-back", http.StatusOK)
		rig.requireHolder(t, "after the hand-back", "")
		rig.requireFollows(t, "after the hand-back", lateKept, lateTopic)
	})
	t.Run("the removal of everything past an unfollow's limit", func(t *testing.T) {
		t.Parallel()
		rig := newLateStopRig(t)
		rig.claim(t)
		rig.start(t, http.MethodPost, unsubscribeRoute, unfollowOf(t))()
		rig.still.Advance(contracts.ListenerCallTimeout)
		rig.answerCheck()
		rig.requireAnswer(t, "the removal", http.StatusOK)
		rig.requireHolder(t, "after the removal", "")
		if got := rig.topics(t); len(got) != 0 {
			t.Errorf("after the removal of everything the interest row of %s names %v, want none", lateSession, got)
		}
	})
	t.Run("a deregistration past an unfollow's limit", func(t *testing.T) {
		t.Parallel()
		rig := newLateStopRig(t)
		rig.start(t, http.MethodDelete, "/v1/sessions/"+lateSession, "")()
		rig.still.Advance(contracts.ListenerCallTimeout)
		rig.answerCheck()
		rig.requireAnswer(t, "the deregistration", http.StatusOK)
		testwait.Eventually(t, lateSession+" gone from the session registry", func() bool {
			_, err := rig.deps.sessions.Get(lateSession)
			return err != nil
		})
	})
	t.Run("an unfollow within its limit", func(t *testing.T) {
		t.Parallel()
		rig := newLateStopRig(t)
		rig.start(t, http.MethodPost, unsubscribeRoute, unfollowOf(t, lateTopic))
		rig.still.Advance(2 * time.Second)
		rig.answerCheck()
		rig.requireAnswer(t, "the unfollow", http.StatusOK)
		rig.requireFollows(t, "after the unfollow", lateKept)
	})
	t.Run("an unfollow within its limit whose first write lost to another", func(t *testing.T) {
		t.Parallel()
		const other = "notifications.team.late-unfollow-other"
		rig := newLateStopRig(t)
		rig.start(t, http.MethodPost, unsubscribeRoute, unfollowOf(t, lateTopic))
		reached, release := rig.holdFirstWrite(t)
		rig.still.Advance(2 * time.Second)
		rig.answerCheck()
		testwait.Receive(t, "the unfollow to reach its write of the row", reached)
		rig.follow(t, lateKept, lateTopic, other)
		release()
		rig.requireAnswer(t, "the unfollow", http.StatusOK)
		rig.requireFollows(t, "after the unfollow", lateKept, other)
	})
}

func TestAnUnfollowEndsWithItsCaller(t *testing.T) {
	t.Parallel()
	rig := newLateStopRig(t)
	hangUp := rig.start(t, http.MethodPost, unsubscribeRoute, unfollowOf(t, lateTopic))
	reached, release := rig.holdFirstWrite(t)
	rig.answerCheck()
	testwait.Receive(t, "the unfollow to reach its write of the row", reached)
	hangUp()
	rig.requireAnswer(t, "the unfollow whose caller has gone", http.StatusServiceUnavailable)
	rig.follow(t, lateKept, lateTopic)
	release()
	rig.requireFollows(t, "after the unfollow whose caller has gone", lateKept, lateTopic)
}
