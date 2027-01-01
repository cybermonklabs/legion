//go:build testhooks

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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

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
