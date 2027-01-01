//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const heartbeatWireSubject = "$JS.API.CONSUMER.INFO.>"

func newHeartbeatCase(t *testing.T, cfg causeRigConfig) *causeCase {
	t.Helper()
	return newCauseCaseOn(t, testnats.URL(t), cfg, heartbeatWireSubject)
}

func requireOnNewestRow(t *testing.T, c *causeCase, s *causeSession, what string) []string {
	t.Helper()
	row, err := c.a.harness.registry.Get(testwait.Context(t), s.id)
	if err != nil {
		t.Fatalf("read the interest row of %s: %v", s.id, err)
	}
	want := bus.SessionConsumerFilters(bus.SessionOwnSubjects(s.id), sessionConsumerFilter(s.id, row.Topics))
	slices.Sort(want)
	if got := c.a.filters(t, s.id); !slices.Equal(got, want) {
		t.Errorf("%s: the consumer of %s filters on %v, want the newest row's %v (topics %v)", what, s.id, got, want, row.Topics)
	}
	return row.Topics
}

func interestRevision(t *testing.T, interests natsgo.KeyValue, sessionID string) uint64 {
	t.Helper()
	entry, err := interests.Get(sessionID)
	if err != nil {
		t.Fatalf("read the interest row of %s: %v", sessionID, err)
	}
	return entry.Revision()
}

func TestAFreshPlanThatDiffersFromTheKeptRowTakesTheFullPath(t *testing.T) {
	t.Parallel()
	c := newHeartbeatCase(t, causeRigConfig{})
	interests := openInterestBucket(t, c.url)
	s := newCauseSession(t, "fresh_plan", "notifications.team.fresh-plan", causeControllerLane)
	s.body = s.body.with("client_instance_id", holdingProcess)
	c.register(t, s, "the first registration, while no claim names the session", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.a.postOK(t, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, s.id, causeControllerRole, holdingProcess))
	held := c.register(t, s, "the registration after the session's claim of its project's controller role", wantFullPath)
	if slices.ContainsFunc(held.Warnings, func(warning string) bool {
		return strings.HasPrefix(warning, causeControllerLane+" was not registered")
	}) {
		t.Fatalf("the plant did not take: the registration after the claim warns of the lane %s: %v", causeControllerLane, held.Warnings)
	}
	c.register(t, s, "the heartbeat that finds the session kept with its lane", wantUnchangedPath)
	if topics := requireOnNewestRow(t, c, s, "while the session holds the role"); !slices.Contains(topics, causeControllerLane) {
		t.Fatalf("the plant did not take: the interest row of %s holds %v, without the lane %s its claim gives it", s.id, topics, causeControllerLane)
	}

	before := interestRevision(t, interests, s.id)
	c.a.postOK(t, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, s.id, contracts.RoleTopicPrefix+causeControllerRole))
	claim := storedRoleClaim(t, c.a.harness.registry, causeControllerRole)
	if claim.HolderSessionID != s.id || !claim.HandedBack {
		t.Fatalf("the plant did not take: the claim after the hand-back is %+v, want it still held by %s and marked handed back", claim, s.id)
	}
	if interestRevision(t, interests, s.id) != before {
		c.fullThenUnchanged(t, s, "the hand-back, which moved the interest row")
	} else {
		c.register(t, s, "the heartbeat after the hand-back, which freed no claim", wantUnchangedPath)
	}

	sweep, err := c.a.harness.registry.ReapRoleClaims(testwait.Context(t), func(string) bool { return true }, c.a.harness.sessions.TTL(), 0)
	if err != nil || sweep.Reaped != 1 {
		t.Fatalf("the plant did not take: the role claim reaper's pass freed %+v, %v; want the handed-back claim", sweep, err)
	}
	if freed := storedRoleClaim(t, c.a.harness.registry, causeControllerRole); freed.HolderSessionID != "" {
		t.Fatalf("the plant did not take: the claim after the reaper's pass is %+v, want none", freed)
	}

	requireCauseLaneDropped(t, c.register(t, s, "the heartbeat after the reaper freed the handed-back claim", wantFullPath), s)
	topics := requireOnNewestRow(t, c, s, "after the full registration that followed the freed claim")
	if slices.Contains(topics, causeControllerLane) {
		t.Errorf("after the freed claim the interest row of %s holds %v, want the lane %s gone from it", s.id, topics, causeControllerLane)
	}
	for _, filter := range bus.SessionConsumerFilters(nil, []string{causeControllerLane}) {
		if slices.Contains(c.a.filters(t, s.id), filter) {
			t.Errorf("after the freed claim the consumer of %s still filters on %s, the lane %s", s.id, filter, causeControllerLane)
		}
	}
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)
}

type anotherTaskRow struct {
	*causeCase
	b      *rewriteRig
	s      *causeSession
	store  sessionStore
	window *rewriteWindow
	before storedEntry
}

func newAnotherTaskRow(t *testing.T, name string, cfg, second causeRigConfig, topics ...string) *anotherTaskRow {
	t.Helper()
	return newAnotherTaskRowOn(t, newHeartbeatCase(t, cfg), newCauseSession(t, "another_"+name, topics...), second)
}

func newAnotherTaskRowOn(t *testing.T, c *causeCase, s *causeSession, second causeRigConfig) *anotherTaskRow {
	t.Helper()
	c.keep(t, s)
	b := newRewriteRigWith(t, c.url, false, false, second)
	testwait.Eventually(t, "the second listener's copies to hold the entry and the interest row of "+s.id, func() bool {
		_, err := b.harness.sessions.Get(s.id)
		_, cached := b.harness.registry.Cached(s.id)
		return err == nil && cached
	})
	r := &anotherTaskRow{causeCase: c, b: b, s: s, store: openSessionStore(t, c.url)}
	r.opened(t)
	return r
}

func (r *anotherTaskRow) opened(t *testing.T) {
	t.Helper()
	r.window = r.b.window(t, r.s.id)
	r.before = storedEntry{}
	if entry, err := r.store.kv.Get(r.s.id); err == nil {
		r.before = storedEntry{revision: entry.Revision(), value: slices.Clone(entry.Value())}
	} else if !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("read the entry of %s: %v", r.s.id, err)
	}
}

func (r *anotherTaskRow) next(t *testing.T, cause string, rewritten bool, settle func()) {
	t.Helper()
	r.b.rewrites.await(testwait.Context(t))
	r.wire.syncConsumer(t, r.b.deps.consumers.consumers)
	if rewritten {
		r.store.requireRewritten(t, r.s.id, r.before, "the second listener's rewrite after "+cause)
		r.window.requireCounted(t, "the second listener's rewrites after "+cause, 1)
	} else {
		r.window.requireCounted(t, "the second listener's rewrites after "+cause, 0)
	}
	r.register(t, r.s, "A's heartbeat after "+cause, wantFullPath)
	r.resumeRelayLoop()
	requireOnNewestRow(t, r.causeCase, r.s, "after A's full registration that followed "+cause)
	if settle != nil {
		settle()
	}
	r.register(t, r.s, "A's heartbeat after the full registration that followed "+cause, wantUnchangedPath)
}

func TestACauseOnAnotherTaskReachesTheHeartbeatThroughARevision(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"RoleClaimOnTheSecondListener", anotherTaskRoleClaim},
		{"UnsubscribeOnTheSecondListener", anotherTaskUnsubscribe},
		{"CleanStopOnTheSecondListener", anotherTaskCleanStop},
		{"AnotherPrincipalsAdmissionOnTheSecondListener", anotherTaskAdmission},
		{"AdministrativeRefollowFindsNoConsumer", anotherTaskAdminRefollow},
		{"DeleteRepairCreateAnsweredWithAnError", anotherTaskRepairError},
		{"DeleteRepairCreateAnswerLost", anotherTaskRepairUnanswered},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func anotherTaskRoleClaim(t *testing.T) {
	const role = "another-task-role"
	r := newAnotherTaskRow(t, "claim", causeRigConfig{}, causeRigConfig{}, "notifications.team.another")
	causeClaim(t, r.b.causeRig, r.s, role)
	r.awaitCachedRow(t, r.s, "the claim's role topic", func(topics []string) bool {
		return slices.Contains(topics, contracts.RoleTopicPrefix+role)
	})
	r.opened(t)
	r.next(t, "a claim of a role for the session on the second listener", false, nil)
}

func anotherTaskUnsubscribe(t *testing.T) {
	const second = "notifications.team.another-second"
	r := newAnotherTaskRow(t, "unsubscribe", causeRigConfig{}, causeRigConfig{}, "notifications.team.another", second)
	r.b.postOK(t, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, r.s.id, second))
	r.awaitCachedRow(t, r.s, "the unsubscribe", func(topics []string) bool { return !slices.Contains(topics, second) })
	r.opened(t)
	r.next(t, "an unsubscribe on the second listener", false, nil)
}

func anotherTaskCleanStop(t *testing.T) {
	r := newAnotherTaskRow(t, "stop", causeRigConfig{}, causeRigConfig{}, "notifications.team.another")
	stopSession(t, r.b.mux, r.s.id, "")
	if !r.b.deps.consumers.deletes.wait(testwait.Context(t)) {
		t.Fatalf("the second listener's consumer delete after the clean stop of %s did not end", r.s.id)
	}
	testwait.Eventually(t, "A's copy to read the entry of "+r.s.id+" gone", func() bool {
		_, state := r.a.harness.sessions.Lookup(r.s.id)
		return state == session.Gone
	})
	awaitRegistrationMemory(t, r.a, 0, "the session's entry was deleted")
	r.opened(t)
	r.next(t, "a clean stop on the second listener", false, func() { awaitPulled(t, r.a.consumers, []string{r.s.id}) })
}

func anotherTaskAdmission(t *testing.T) {
	r := newAnotherTaskRow(t, "admission", causeRigConfig{}, causeRigConfig{}, "notifications.team.another")
	refused := r.s.body.with("delivery", map[string]any{"consumer": false})
	other := ciphertoken.Caller{Session: r.s.id, Service: "another-task-other"}
	if recorder := r.b.send(http.MethodPost, "/v1/interests/subscribe", r.s.encoded(t, refused), &other); recorder.Code != http.StatusConflict {
		t.Fatalf("the second listener answered another principal's registration %d %s; want it admitted and then refused 409", recorder.Code, recorder.Body.String())
	}
	requireCausePrincipalCleared(t, r.a.known, r.s)
	r.opened(t)
	r.next(t, "another principal's admission on the second listener", false, nil)
}

func anotherTaskAdminRefollow(t *testing.T) {
	relayClock := clocktest.New(time.Now())
	r := newAnotherTaskRow(t, "admin", causeRigConfig{relayClock: relayClock}, causeRigConfig{}, "notifications.team.another")
	var answering atomic.Bool
	standIn := startSessionStandIn(t, r.url, r.s.id, func(frame relayedFrame) []string {
		if answering.Load() {
			return answerDone(frame)
		}
		return nil
	})
	r.a.storeEvent(t, contracts.LegacyAgentSubject(r.s.id))
	standIn.receive(t, 1)
	expireReceiptWaitIntoPause(t, relayClock, relayPauseFirst)
	if err := r.js(t).DeleteConsumer(bus.Stream, r.s.consumer); err != nil {
		t.Fatalf("remove the consumer of %s: %v", r.s.id, err)
	}
	r.opened(t)
	if recorder := r.b.send(http.MethodDelete, "/v1/interests/"+r.s.id, "", nil); recorder.Code >= http.StatusMultipleChoices {
		t.Fatalf("the second listener's administrative delete of %s answered %d %s, want it to find no consumer and answer", r.s.id, recorder.Code, recorder.Body.String())
	}
	if _, err := r.a.consumers.Info(testwait.Context(t), r.s.id); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the plant did not take: after the administrative refollow the consumer of %s reads %v, want none", r.s.id, err)
	}
	answering.Store(true)
	r.b.rewrites.await(testwait.Context(t))
	awaitRegistrationMemory(t, r.a, 0, "A's relay, woken by the second listener's rewrite, found no consumer")
	r.next(t, "an administrative refollow on the second listener that found no consumer", true, func() { awaitPulled(t, r.a.consumers, []string{r.s.id}) })
}

func anotherTaskRepairError(t *testing.T) {
	s := newCauseSession(t, "another_repair_error", "notifications.team.another")
	c := newHeldPullCase(t, s, heartbeatWireSubject)
	r := newAnotherTaskRowOn(t, c.causeCase, s, causeRigConfig{})
	c.holdBetweenPulls(t, s)
	consumers := r.b.deps.consumers.consumers
	var faulted atomic.Int32
	c.reapOnSecond(t, r.b.causeRig, s, func() {
		r.opened(t)
		consumers.SetInfoFault(func(consumer string) error {
			if consumer != r.s.consumer {
				return nil
			}
			faulted.Add(1)
			return &jetstream.APIError{Code: http.StatusInternalServerError, Description: "a consumer call the row planted the server to refuse"}
		})
	}, func() { consumers.SetInfoFault(nil) })
	if faulted.Load() == 0 {
		t.Fatalf("the plant did not take: the second listener's repair made no consumer call for %s", r.s.id)
	}
	r.next(t, "a second listener's repair whose consumer call the server refused", true, func() { awaitPulled(t, r.a.consumers, []string{r.s.id}) })
}

func anotherTaskRepairUnanswered(t *testing.T) {
	s := newCauseSession(t, "another_repair_lost", "notifications.team.another")
	c := newHeldPullCase(t, s, heartbeatWireSubject)
	relay := testnats.StartUnansweredRelayOn(t, c.url, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+s.consumer)
	c.keep(t, s)
	b := newRewriteRigWith(t, c.url, false, false, causeRigConfig{deliveryURL: relay.URL()})
	budget := clocktest.New(time.Unix(0, 0))
	b.deps.consumers.clock = clocktest.WithNow(budget, time.Now)
	testwait.Eventually(t, "the second listener's copies to hold the entry and the interest row of "+s.id, func() bool {
		_, err := b.harness.sessions.Get(s.id)
		_, cached := b.harness.registry.Cached(s.id)
		return err == nil && cached
	})
	r := &anotherTaskRow{causeCase: c.causeCase, b: b, s: s, store: openSessionStore(t, c.url)}
	c.holdBetweenPulls(t, s)
	var deleted atomic.Bool
	c.reapOnSecond(t, r.b.causeRig, s, func() {
		r.opened(t)
		relay.Arm(1)
		go func() {
			sent := func() bool { return relay.Sent() > 0 }
			_ = testwait.InHelper("anotherTaskRepairUnanswered", "the second listener's repair to send the create the relay drops", func() bool {
				return sent() || deleted.Load()
			})
			if sent() && !deleted.Load() {
				budget.Advance(sessionConsumerCallTimeout)
			}
		}()
	}, nil)
	deleted.Store(true)
	if relay.Sent() == 0 {
		t.Fatalf("the plant did not take: the second listener's repair sent no create of the consumer of %s", r.s.id)
	}
	r.next(t, "a second listener's repair whose consumer create went unanswered", true, func() { awaitPulled(t, r.a.consumers, []string{r.s.id}) })
}

func (c *causeCase) holdUnsubscribe(t *testing.T, relay *testnats.UnansweredRelay, s *causeSession, left string) (followed []string, land func()) {
	t.Helper()
	followed = c.a.filters(t, s.id)
	release := make(chan struct{})
	unhold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unhold)
	relay.HoldNext(release)
	calling, hangUp := context.WithCancel(testwait.Context(t))
	defer hangUp()
	body, ended := unsubscribeBody(t, s.id, left), make(chan struct{})
	go func() {
		defer close(ended)
		c.a.sendWithContext(calling, http.MethodPost, "/v1/interests/unsubscribe", body, nil)
	}()
	testwait.Until(t, "the update without the left topic to be sent", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 1
	})
	hangUp()
	testwait.Receive(t, "the unsubscribe to end with its caller", ended)
	if got := c.a.filters(t, s.id); !slices.Equal(got, followed) {
		t.Fatalf("the plant did not take: the consumer of %s filters on %v before the held update landed, want %v", s.id, got, followed)
	}
	return followed, sync.OnceFunc(func() {
		unhold()
		testwait.Until(t, "the held update to land", func() ([]string, bool) {
			got := c.a.filters(t, s.id)
			return got, len(got) < len(followed)
		})
	})
}

func TestAFollowMadeAgainOutlastsTheUnansweredUpdateThatLeftIt(t *testing.T) {
	t.Parallel()
	const left, kept = "notifications.team.late-left", "notifications.team.late-kept"
	s := newCauseSession(t, "late_update", left, kept)
	url := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+s.consumer)
	c := newCauseCaseOn(t, url, causeRigConfig{deliveryURL: relay.URL()}, heartbeatWireSubject)
	c.keep(t, s)
	followed, land := c.holdUnsubscribe(t, relay, s, left)

	consumers := c.a.deps.consumers.consumers
	consumers.SetUpdateFault(func(string) error {
		land()
		return nil
	})
	c.register(t, s, "the registration that follows the left topic again", wantFullPath)
	consumers.SetUpdateFault(nil)
	land()
	if got := c.a.filters(t, s.id); !slices.Equal(got, followed) {
		t.Fatalf("the consumer of %s filters on %v once the update that got no answer has landed, want %v: the registration after it was answered 200 for %s", s.id, got, followed, left)
	}
	c.register(t, s, "the heartbeat after that registration", wantUnchangedPath)
}

// holdRemoval keeps back the write with which an unsubscribe takes left off s's interest row, and
// ends the unsubscribe before that write is answered. land lets the write reach the bucket, and
// returns once the bucket has answered it.
func (c *causeCase) holdRemoval(t *testing.T, rows *testnats.UnansweredRelay, s *causeSession, left string) (land func()) {
	t.Helper()
	release := make(chan struct{})
	unhold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unhold)
	rows.HoldNext(release)
	calling, hangUp := context.WithCancel(testwait.Context(t))
	defer hangUp()
	body, answered := unsubscribeBody(t, s.id, left), make(chan int, 1)
	go func() {
		answered <- c.a.sendWithContext(calling, http.MethodPost, "/v1/interests/unsubscribe", body, nil).Code
	}()
	testwait.UntilBeforeAnswer(t, "the removal's write of the row was sent", "the unsubscribe", answered, func() (int, bool) {
		sent := rows.Sent()
		return sent, sent == 1
	})
	hangUp()
	if code := testwait.Receive(t, "the unsubscribe to end with its caller", answered); code != http.StatusServiceUnavailable {
		t.Fatalf("the plant did not take: the unsubscribe whose write got no answer answered %d, want 503", code)
	}
	watch := testnats.Connect(t, c.url)
	t.Cleanup(watch.Close)
	subscribe := func(subject string) *natsgo.Subscription {
		sub, err := watch.SubscribeSync(subject)
		if err != nil {
			t.Fatalf("watch %s: %v", subject, err)
		}
		return sub
	}
	next := func(sub *natsgo.Subscription, what string) *natsgo.Msg {
		t.Helper()
		msg, err := sub.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("wait for %s: %v", what, err)
		}
		return msg
	}
	return func() {
		t.Helper()
		writes, answers := subscribe(rows.Subject()), subscribe(natsgo.InboxPrefix+">")
		if err := watch.Flush(); err != nil {
			t.Fatalf("flush the watch of the late write: %v", err)
		}
		unhold()
		late := next(writes, "the late write of the row")
		for {
			if next(answers, "the bucket's answer to the late write").Subject == late.Reply {
				return
			}
		}
	}
}

func (c *causeCase) requireRowHolds(t *testing.T, s *causeSession, topic, when string) uint64 {
	t.Helper()
	row, revision, err := c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
	if err != nil || !slices.Contains(row.Topics, topic) {
		t.Fatalf("%s: %s's row holds %v at revision %d (%v), want %s", when, s.id, row.Topics, revision, err, topic)
	}
	return revision
}

func TestAFollowMadeAgainOnTheFullPathOutlastsTheRowsUnansweredRemoval(t *testing.T) {
	t.Parallel()
	const left, kept = "notifications.team.row-left", "notifications.team.row-kept"
	s := newCauseSession(t, "late_row", left, kept)
	url := testnats.URL(t)
	rows := testnats.StartUnansweredRelayOn(t, url, testnats.KVSubject(bus.InterestBucket, s.id))
	c := newCauseCaseOn(t, url, causeRigConfig{interestURL: rows.URL()})
	c.keep(t, s)
	land := c.holdRemoval(t, rows, s, left)

	s.body = s.body.with("title", "a title that the row does not hold")
	c.register(t, s, "the registration that follows the topic again", wantFullPath)
	land()
	followed := c.requireRowHolds(t, s, left, "after the late removal")
	s.body = s.body.with("title", "another title that the row does not hold")
	c.register(t, s, "the second registration", wantFullPath)
	if revision := c.requireRowHolds(t, s, left, "after the second registration"); revision != followed {
		t.Errorf("the second registration moved the row of %s from revision %d to %d, want no write of an unchanged row", s.id, followed, revision)
	}
}

func TestANewListenerSetsTheFilterAgainAfterALateUpdateOfTheOneBefore(t *testing.T) {
	t.Parallel()
	const left, kept = "notifications.team.handed-left", "notifications.team.handed-kept"
	for _, row := range []struct {
		name    string
		creates bool
		sends   bool
	}{
		{name: "TheFirstRegistrationSendsAnUpdate", sends: true},
		{name: "TheFirstRegistrationSendsNothing"},
		{name: "TheNewListenerCreatedTheConsumer", creates: true, sends: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCauseSession(t, "late_handover", left, kept)
			url := testnats.URL(t)
			updates := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + s.consumer
			relay := testnats.StartUnansweredRelayOn(t, url, updates)
			c := newCauseCaseOn(t, url, causeRigConfig{deliveryURL: relay.URL()})
			next := newCauseRig(t, url, false, causeRigConfig{})
			if row.creates {
				c.fullOn(t, next, s, "the first registration, on the new listener before it has the durable binding")
				awaitPulled(t, c.a.consumers, []string{s.id})
				c.awaitCachedRow(t, s, "the topics of that registration", func(topics []string) bool { return slices.Contains(topics, left) })
			} else {
				c.keep(t, s)
			}
			followed, land := c.holdUnsubscribe(t, relay, s, left)
			requireFollowed := func(when string) {
				t.Helper()
				if got := c.a.filters(t, s.id); !slices.Equal(got, followed) {
					t.Fatalf("%s: the consumer of %s filters on %v, want %v: the registration was answered 200 for %s", when, s.id, got, followed, left)
				}
			}

			if !row.sends {
				c.fullOn(t, next, s, "the registration on the new listener before it relays the session")
			}
			c.handOver(t, s, next)

			c.register(t, s, "the first registration once the new listener relays the session", wantFullPath)
			if sent := c.wire.count(updates, c.lastFrom, len(c.wire.log)); (sent > 0) != row.sends {
				t.Fatalf("the plant did not take: the first registration on the new listener sent %d updates of %s, want some: %t", sent, s.consumer, row.sends)
			}
			requireFollowed("after the first registration on the new listener")
			land()
			c.register(t, s, "the heartbeat after the late update landed", wantFullPath)
			requireFollowed("after the late update and the heartbeat that followed it")
			c.register(t, s, "the second heartbeat after the late update landed", wantUnchangedPath)
		})
	}
}

// A create that got no answer, that was still in flight when the registration answered, or that
// ended with a consumer another listener had published does not count, and costs the session one
// more full registration. In the fixed naming mode nats-server answers a create that equals the
// consumer it already has as if it had made it, so a consumer that another listener made a moment
// before with the same settings counts as this listener's own.
func TestARegistrationThatLostTheCreateToAnotherListenerIsNotKept(t *testing.T) {
	t.Parallel()
	c := newHeartbeatCase(t, causeRigConfig{})
	s := newCauseSession(t, "lost_create", "notifications.team.lost-create")
	consumers := c.a.deps.consumers.consumers
	consumers.SetCreateFault(func(string) error {
		if _, err := c.a.consumers.Ensure(testwait.Context(t), s.id, []string{contracts.LegacyAgentSubject(s.id)}, 0); err != nil {
			t.Errorf("make the consumer of %s as another listener: %v", s.id, err)
		}
		return jetstream.ErrConsumerExists
	})
	c.register(t, s, "the registration that loses the consumer's create to another listener", wantFullPath)
	consumers.SetCreateFault(nil)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the second registration, which finds the other listener's consumer", wantFullPath)
	c.register(t, s, "the third registration", wantUnchangedPath)
}

func TestARegistrationWhoseCreateAReadSettledIsNotKept(t *testing.T) {
	t.Parallel()
	c := newHeartbeatCase(t, causeRigConfig{})
	s := newCauseSession(t, "settled_create", "notifications.team.settled-create")
	consumers := c.a.deps.consumers.consumers
	consumers.SetCreateFault(func(string) error {
		if _, err := c.a.consumers.Ensure(testwait.Context(t), s.id, []string{contracts.LegacyAgentSubject(s.id)}, 0); err != nil {
			t.Errorf("make the consumer of %s under the create that gets no answer: %v", s.id, err)
		}
		return context.DeadlineExceeded
	})
	c.register(t, s, "the registration whose create got no answer", wantFullPath)
	consumers.SetCreateFault(nil)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the second registration, which finds the consumer", wantFullPath)
	c.register(t, s, "the third registration", wantUnchangedPath)
}

func TestARegistrationThatPromisesAStartIsNotKept(t *testing.T) {
	t.Parallel()
	c := newHeartbeatCase(t, causeRigConfig{})
	s := newCauseSession(t, "promised", "notifications.team.promised")
	agent := contracts.LegacyAgentSubject(s.id)
	c.holdRelayLoop(t)
	c.register(t, s, "the first registration", wantFullPath)
	c.register(t, s, "the heartbeat while the consumer stands", wantUnchangedPath)
	_, told := c.a.storeEvent(t, agent)
	_, later := c.a.storeEvent(t, agent)
	js := c.js(t)
	remove := func() {
		if err := js.DeleteConsumer(bus.Stream, s.consumer); err != nil {
			t.Errorf("remove the consumer of %s: %v", s.id, err)
		}
	}
	makeElsewhere := func(start uint64) {
		if _, err := c.a.consumers.Ensure(testwait.Context(t), s.id, []string{agent}, start); err != nil {
			t.Errorf("make the consumer of %s at %d as another listener: %v", s.id, start, err)
		}
	}
	remove()

	consumers := c.a.deps.consumers.consumers
	consumers.SetCreateFault(func(string) error {
		makeElsewhere(later)
		return jetstream.ErrConsumerExists
	})
	var once sync.Once
	var promised atomic.Uint64
	c.a.hooks.beforeRepairPlan.set(func(string) {
		once.Do(func() {
			entry, _ := c.a.harness.sessions.Get(s.id)
			promised.Store(entry.PromisedStart())
			remove()
			makeElsewhere(told)
		})
	})
	s.body = s.body.with("title", "a session whose create meets a later consumer")
	c.register(t, s, "the registration whose create meets a later consumer", wantFullPath)
	c.a.hooks.beforeRepairPlan.set(nil)
	consumers.SetCreateFault(nil)
	if got := promised.Load(); got != told {
		t.Fatalf("the plant did not take: the record of %s promised the start %d, want %d", s.id, got, told)
	}

	c.register(t, s, "the heartbeat after a registration that promised a start", wantFullPath)
	info, err := c.a.consumers.Info(testwait.Context(t), s.id)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", s.id, err)
	}
	if entry := c.a.entry(t, s.id); entry.PromisedStart() != 0 || !entry.ConsumerCreatedAt.Equal(info.Created) {
		t.Errorf("after that heartbeat the record of %s promises the start %d and names the consumer created at %s, want no promise and the one created at %s",
			s.id, entry.PromisedStart(), entry.ConsumerCreatedAt, info.Created)
	}
	c.register(t, s, "the second heartbeat after it", wantUnchangedPath)
}

func TestAnEntryThatIsBackBeforeItsDepartureIsHeardIsNotKept(t *testing.T) {
	t.Parallel()
	c := newHeartbeatCase(t, causeRigConfig{})
	b := c.second(t, causeRigConfig{})
	s := newCauseSession(t, "back_before_heard", "notifications.team.back-before-heard")
	c.keep(t, s)
	c.holdRelayLoop(t)

	hearing, release := make(chan struct{}), make(chan struct{})
	heard, hear := sync.OnceFunc(func() { close(hearing) }), sync.OnceFunc(func() { close(release) })
	t.Cleanup(hear)
	t.Cleanup(c.a.harness.sessions.OnDelete(func(sessionID string) {
		if sessionID == s.id {
			heard()
			<-release
		}
	}))
	if err := b.harness.sessions.Delete(testwait.Context(t), s.id); err != nil {
		t.Fatalf("delete the entry of %s on the second listener: %v", s.id, err)
	}
	testwait.Receive(t, "the first listener to begin to hear of the delete", hearing)
	c.register(t, s, "the registration that writes the entry again before the listener has heard of the delete", wantFullPath)
	hear()
	after := newCauseSession(t, "written_after")
	if err := b.harness.sessions.Put(after.id, session.SessionEntry{MachineID: "another-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("write an entry after the delete: %v", err)
	}
	testwait.Eventually(t, "the first listener to hear of an entry written after the delete", func() bool {
		_, err := c.a.harness.sessions.Get(after.id)
		return err == nil
	})
	c.register(t, s, "the heartbeat after the listener heard of the delete", wantFullPath)
}

func TestAFilterThatALateUpdateMadeWrongIsRightAgainOnceTheRegistrationIsTrustedNoMore(t *testing.T) {
	t.Parallel()
	const left, kept = "notifications.team.trusted-left", "notifications.team.trusted-kept"
	s := newCauseSession(t, "late_trusted", left, kept)
	url := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+s.consumer)
	c := newCauseCaseOn(t, url, causeRigConfig{deliveryURL: relay.URL()}, heartbeatWireSubject)
	moment := c.trustClock()
	c.keep(t, s)
	followed, land := c.holdUnsubscribe(t, relay, s, left)
	c.fullThenUnchanged(t, s, "an unsubscribe whose update got no answer, which follows the left topic again")

	land()
	c.register(t, s, "the heartbeat after the late update landed", wantUnchangedPath)
	if got := c.a.filters(t, s.id); slices.Equal(got, followed) {
		t.Fatalf("the plant did not take: the consumer of %s filters on %v after the late update, want it without %s", s.id, got, left)
	}
	moment.Advance(registrationTrustedFor(s.id))
	c.register(t, s, "the first heartbeat after the listener stops trusting the registration", wantFullPath)
	if got := c.a.filters(t, s.id); !slices.Equal(got, followed) {
		t.Fatalf("the consumer of %s filters on %v after that heartbeat, want %v: the session was answered 200 for %s", s.id, got, followed, left)
	}
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)
}

func TestASessionWhoseConsumerIsGoneHasItAgainOnceTheRegistrationIsTrustedNoMore(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.gone-trusted"
	s := newCauseSession(t, "gone_trusted", topic)
	c := newHeldPullCase(t, s, heartbeatWireSubject)
	moment := c.trustClock()
	c.keep(t, s)
	followed := c.a.filters(t, s.id)
	c.holdBetweenPulls(t, s)
	if err := c.js(t).DeleteConsumer(bus.Stream, s.consumer); err != nil {
		t.Fatalf("remove the consumer of %s: %v", s.id, err)
	}
	if _, err := c.a.consumers.Info(testwait.Context(t), s.id); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the plant did not take: the consumer of %s reads %v after its removal, want none", s.id, err)
	}
	c.register(t, s, "the heartbeat before the end of the trust", wantUnchangedPath)

	moment.Advance(registrationTrustedFor(s.id))
	c.register(t, s, "the first heartbeat after the listener stops trusting the registration", wantFullPath)
	if got := c.a.filters(t, s.id); !slices.Equal(got, followed) {
		t.Fatalf("the consumer of %s filters on %v after that heartbeat, want %v as before its removal", s.id, got, followed)
	}
	standIn := startSessionStandIn(t, c.url, s.id, answerDone)
	event, _ := c.a.storeEvent(t, topic)
	c.heldPull()
	requireFrames(t, standIn.receive(t, 1), event)
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)
}

func TestTwoSessionsRegisteredAtOneMomentAreTrustedToDifferentHeartbeats(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.spread"
	c := newCauseCase(t, causeRigConfig{})
	moment := c.trustClock()
	sooner, later := newCauseSession(t, "spread", topic), newCauseSession(t, "spread", topic)
	for tries := 0; registrationTrustedFor(later.id)-registrationTrustedFor(sooner.id) <= contracts.SessionHeartbeat; tries++ {
		if tries == 1000 {
			t.Fatalf("no two of %d pairs of sessions are trusted to moments more than a heartbeat (%s) apart", tries, contracts.SessionHeartbeat)
		}
		sooner, later = newCauseSession(t, "spread", topic), newCauseSession(t, "spread", topic)
	}
	c.keep(t, sooner)
	c.keep(t, later)

	moment.Advance(registrationTrustedFor(sooner.id))
	c.register(t, sooner, "the heartbeat of the session trusted for the shorter time", wantFullPath)
	c.register(t, later, "the other session's heartbeat at that moment", wantUnchangedPath)
	moment.Advance(registrationTrustedFor(later.id) - registrationTrustedFor(sooner.id))
	c.register(t, later, "the heartbeat of the session trusted for the longer time", wantFullPath)
	c.register(t, sooner, "the first session's heartbeat at that moment", wantUnchangedPath)
}

func (c *causeCase) registerUnread(t *testing.T, s *causeSession, relay *testnats.UnansweredRelay, bounds *clocktest.Fake, what string) {
	t.Helper()
	relay.Arm(math.MaxInt)
	const wait = time.Second
	limit := bounds.Now().Add(wait)
	var answered atomic.Bool
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		unread := func() bool { return relay.Sent() > 0 && slices.ContainsFunc(bounds.Armed(), limit.Equal) }
		_ = testwait.InHelper("registerUnread", "the heartbeat's read that the hub leaves unanswered", func() bool {
			return answered.Load() || unread()
		})
		if !answered.Load() {
			bounds.Advance(wait)
		}
	}()
	func() {
		defer answered.Store(true)
		c.register(t, s, what, wantUnchangedPath)
	}()
	testwait.Receive(t, "the end of the unanswered read's wait", ended)
	if relay.Sent() == 0 {
		t.Fatalf("the plant did not take: %s of %s sent no request on %s", what, s.id, relay.Subject())
	}
}

func TestAHeartbeatPastTheTrustIsAcceptedWhileTheHubDoesNotAnswer(t *testing.T) {
	t.Parallel()
	delivery := func(url string) causeRigConfig { return causeRigConfig{deliveryURL: url} }
	interests := func(url string) causeRigConfig { return causeRigConfig{interestURL: url} }
	for _, row := range []struct {
		name   string
		store  string
		over   func(url string) causeRigConfig
		unread func(s *causeSession) string
	}{
		{"TheReadOfTheStream", "the stream", delivery, func(*causeSession) string { return "$JS.API.STREAM.INFO." + bus.Stream }},
		{"TheReadOfTheInterestRow", "the session's interest row", interests, func(*causeSession) string { return "$JS.API.STREAM.MSG.GET.KV_" + bus.InterestBucket }},
		{"TheReadOfTheConsumer", "the session's consumer", delivery, func(s *causeSession) string { return causeInfoSubject(s.consumer) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCauseSession(t, "silent_hub", "notifications.team.silent-hub")
			url := testnats.URL(t)
			relay := testnats.StartUnansweredRelayOn(t, url, row.unread(s))
			c := newCauseCaseOn(t, url, row.over(relay.URL()), heartbeatWireSubject)
			moment, bounds := c.trustClock(), heldToTheGiveUpOn(t, clocktest.New(time.Unix(0, 0)))
			c.a.deps.consumers.clock = clocktest.WithNow(bounds, moment.Now)
			c.keep(t, s)
			entries := openSessionStore(t, url)
			named := fmt.Sprintf(`"store":%q`, row.store)

			moment.Advance(registrationTrustedFor(s.id))
			for _, what := range []string{"the first heartbeat past the trust", "the second heartbeat past the trust"} {
				before, warned := entries.entry(t, s.id).revision, c.a.logCount(named, s.id)
				c.registerUnread(t, s, relay, bounds, what)
				if c.a.logCount(named, s.id) <= warned {
					t.Errorf("%s of %s wrote no warning that names %s as what did not answer", what, s.id, row.store)
				}
				if after := entries.entry(t, s.id).revision; after <= before {
					t.Errorf("%s left the entry of %s at revision %d, want it written again: an entry that no heartbeat writes makes the session read unresponsive", what, s.id, after)
				}
			}
			relay.Arm(0)
			c.fullThenUnchanged(t, s, "the hub's return")
		})
	}
}

func TestTheReadsOfAHeartbeatPastTheTrustShareOneSecond(t *testing.T) {
	t.Parallel()
	s := newCauseSession(t, "shared_second", "notifications.team.shared-second")
	url := testnats.URL(t)
	stream := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream)
	interest := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.MSG.GET.KV_"+bus.InterestBucket)
	c := newCauseCaseOn(t, url, causeRigConfig{deliveryURL: stream.URL(), interestURL: interest.URL()}, heartbeatWireSubject)
	moment, bounds := c.trustClock(), heldToTheGiveUpOn(t, clocktest.New(time.Unix(0, 0)))
	c.a.deps.consumers.clock = clocktest.WithNow(bounds, moment.Now)
	c.keep(t, s)

	moment.Advance(registrationTrustedFor(s.id))
	answerStream := make(chan struct{})
	stream.HoldNext(answerStream)
	interest.Arm(math.MaxInt)
	const wait = time.Second
	most, limit := wait*9/10, bounds.Now().Add(wait)
	var answered atomic.Bool
	var secondOfItsOwn bool
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		await := func(what string, sent func() bool) {
			_ = testwait.InHelper("TestTheReadsOfAHeartbeatPastTheTrustShareOneSecond", what, func() bool { return answered.Load() || sent() })
		}
		await("the heartbeat's read of the stream", func() bool {
			return stream.Sent() > 0 && slices.ContainsFunc(bounds.Armed(), limit.Equal)
		})
		bounds.Advance(most)
		close(answerStream)
		await("the heartbeat's read of the interest row", func() bool { return interest.Sent() > 0 })
		secondOfItsOwn = slices.ContainsFunc(bounds.Armed(), limit.Add(most).Equal)
		bounds.Advance(wait - most)
		if secondOfItsOwn {
			bounds.Advance(most)
		}
	}()
	func() {
		defer answered.Store(true)
		c.register(t, s, "the heartbeat whose stream read took most of the second and whose interest read got no answer", wantUnchangedPath)
	}()
	testwait.Receive(t, "the end of the second that the reads share", ended)
	if stream.Sent() == 0 || interest.Sent() == 0 {
		t.Fatalf("the plant did not take: the heartbeat of %s sent %d reads of the stream and %d of the interest row", s.id, stream.Sent(), interest.Sent())
	}
	if secondOfItsOwn {
		t.Errorf("the read of the interest row of %s could wait %s of its own after the stream's read took %s, want it to end %s after the first read began", s.id, wait, most, wait)
	}
}

func TestAHeartbeatPastTheTrustKeepsTheTimeOfItsEntryWrite(t *testing.T) {
	t.Parallel()
	const left = 2*time.Second - time.Millisecond
	s := newCauseSession(t, "little_time", "notifications.team.little-time")
	url := testnats.URL(t)
	stream := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream)
	c := newCauseCaseOn(t, url, causeRigConfig{deliveryURL: stream.URL()}, heartbeatWireSubject)
	route, ok := c.a.deps.clock.(*causeRouteClock)
	if !ok {
		t.Fatalf("the route clock is %T, want one the test moves", c.a.deps.clock)
	}
	moment := c.trustClock()
	c.keep(t, s)
	entries := openSessionStore(t, url)
	before := entries.entry(t, s.id).revision

	moment.Advance(registrationTrustedFor(s.id))
	stream.Arm(math.MaxInt)
	locks := &c.a.deps.consumers.locks
	unlock := locks.lock(s.id)
	var answered atomic.Bool
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		await := func(what string, holds func() bool) {
			_ = testwait.InHelper("TestAHeartbeatPastTheTrustKeepsTheTimeOfItsEntryWrite", what, func() bool { return answered.Load() || holds() })
		}
		await("the heartbeat to wait for the session's lock", func() bool { return lockUsers(locks, s.id) >= 2 })
		route.Advance(c.a.deps.registrationBudgetOr() - left)
		unlock()
		await("the heartbeat to be answered, or to read the stream", func() bool { return stream.Sent() > 0 })
		if !answered.Load() {
			route.Advance(left)
		}
	}()
	func() {
		defer answered.Store(true)
		c.register(t, s, "the heartbeat past the trust that waited for most of its time", wantUnchangedPath)
	}()
	testwait.Receive(t, "the end of the heartbeat's wait", ended)
	if sent := stream.Sent(); sent != 0 {
		t.Errorf("the heartbeat with %s left sent %d reads of the stream, want none: a hub that does not answer them leaves no time for the entry", left, sent)
	}
	if after := entries.entry(t, s.id).revision; after <= before {
		t.Errorf("the heartbeat left the entry of %s at revision %d, want it written again: an entry that no heartbeat writes makes the session read unresponsive", s.id, after)
	}
	stream.Arm(0)
	c.fullThenUnchanged(t, s, "a heartbeat with too little time left")
}

func TestARegistrationIsNotRememberedWhileTheSideIsNotKnown(t *testing.T) {
	t.Parallel()
	c, session := newCauseCase(t, causeRigConfig{}), newCauseSession(t, "side_not_known", "notifications.team.moves")
	records := followMoves(t, c.a.sessionConsumerRig)
	c.register(t, session, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{session.id})
	c.register(t, session, "the heartbeat after it", wantUnchangedPath)

	records.reads.fail.Store(true)
	session.body["delivery"] = map[string]any{"consumer": true, "epoch": "epoch-2"}
	for _, what := range []string{"a registration that takes the consumer as it stands", "the heartbeat after it"} {
		c.register(t, session, what, wantFullPath)
	}
	records.reads.fail.Store(false)
	c.fullThenUnchanged(t, session, "the end of the outage")
}

func TestAHeartbeatPastTheTrustFollowsTheErrorThatTheHubAnswers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer *jetstream.APIError
		want   causeWant
	}{
		{
			"NoLeaderIsNoAnswer",
			&jetstream.APIError{Code: http.StatusServiceUnavailable, ErrorCode: jsClusterNotAvailable, Description: "JetStream system temporarily unavailable"},
			wantUnchangedPath,
		},
		{
			"ARefusalTakesTheFullPath",
			&jetstream.APIError{Code: http.StatusInternalServerError, Description: "a consumer read the row planted the server to refuse"},
			causeWant{path: causeFull, status: http.StatusServiceUnavailable, reason: refusal.ConsumerError.String()},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newHeartbeatCase(t, causeRigConfig{})
			moment := c.trustClock()
			s := newCauseSession(t, "answering_hub", "notifications.team.answering-hub")
			c.keep(t, s)
			consumers := c.a.deps.consumers.consumers
			consumers.SetInfoFault(func(string) error { return row.answer })
			moment.Advance(registrationTrustedFor(s.id))
			c.register(t, s, "the heartbeat past the trust whose read is answered with the error", row.want)
			consumers.SetInfoFault(nil)
			c.fullThenUnchanged(t, s, "the end of that error")
		})
	}
}

func TestATaskWithoutTheDurableBindingRunsTheFullPath(t *testing.T) {
	t.Parallel()
	c := newHeartbeatCase(t, causeRigConfig{})
	if _, ok := c.a.deps.clock.(*causeRouteClock); !ok {
		t.Fatalf("the registration deadline observer is absent: route clock is %T", c.a.deps.clock)
	}
	s := newCauseSession(t, "binding", "notifications.team.binding")
	c.keep(t, s)
	requireRegistrationMemory(t, c.a, 1, "the kept session, before the listener loses its binding")

	c.a.relays.clearOwned(nil)
	awaitRegistrationMemory(t, c.a, 0, "the listener lost its machine's durable binding")
	c.register(t, s, "a heartbeat while the listener holds no durable binding", wantFullPath)
	c.register(t, s, "a second heartbeat while the listener holds no durable binding", wantFullPath)

	c.a.relays.setOwned(endlessTerm())
	awaitPulled(t, c.a.consumers, []string{s.id})
	requireRegistrationMemory(t, c.a, 0, "the listener regained its machine's durable binding, before any heartbeat")
	c.register(t, s, "the first registration once the listener regained its machine's durable binding", wantFullPath)
	c.fullThenUnchanged(t, s, "the first registration under the regained durable binding")
}

func TestAConsumerARestartRecreatedIsAnsweredAtItsNewStart(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("the stream read after its create refused: %t", refused), func(t *testing.T) {
			t.Parallel()
			testAConsumerARestartRecreatedIsAnsweredAtItsNewStart(t, refused)
		})
	}
}

func testAConsumerARestartRecreatedIsAnsweredAtItsNewStart(t *testing.T, refused bool) {
	url := testnats.URL(t)
	stall := startSubjectStallRelay(t, url)
	relayClock := clocktest.New(time.Now())
	c := newCauseCaseOn(t, url, causeRigConfig{relayClock: relayClock, clientURL: stall.relayed}, heartbeatWireSubject)
	s := newCauseSession(t, "restart_start", "notifications.team.restart-start")
	c.keep(t, s)
	old := c.a.startSeq(t, s.id)
	var recreated []func()
	if refused {
		refuse := refuseStreamReadAfterCreate(t, stall, c.a.deps.consumers.consumers, testnats.Connect(t, url))
		recreated = append(recreated, refuse)
	}
	c.recreateAtFloor(t, s, relayClock, recreated...)
	start := c.a.startSeq(t, s.id)
	if start <= old {
		t.Fatalf("the plant did not take: the restart left the consumer of %s at %d, want a start past %d", s.id, start, old)
	}
	awaitPulled(t, c.a.consumers, []string{s.id})
	answer := c.register(t, s, "the heartbeat after the relay's restart created the consumer again", wantFullPath)
	requireConsumerStart(t, answer, start, "the full registration after the restart")
	if entry, err := c.a.harness.sessions.Get(s.id); err != nil || entry.ConsumerStart != start {
		t.Errorf("the full registration after the restart stored consumer_start %d (%v), want the consumer's new start %d", entry.ConsumerStart, err, start)
	}
	requireConsumerStart(t, c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath), start, "the unchanged heartbeat after it")
}

func requireConsumerStart(t *testing.T, answer subscribeAnswer, start uint64, what string) {
	t.Helper()
	if answer.Delivery == nil || answer.Delivery.ConsumerStart != start {
		t.Errorf("%s answered %s, want consumer_start %d", what, answer.raw, start)
	}
}

type lockWindowCase struct {
	*causeCase
	s        *causeSession
	unlocked causeHook
}

func newLockWindowCase(t *testing.T, name string, cfg causeRigConfig) *lockWindowCase {
	t.Helper()
	w := &lockWindowCase{causeCase: newHeartbeatCase(t, cfg)}
	w.a.deps.afterRegistrationUnlock = w.unlocked.call
	w.s = newCauseSession(t, "lock_window_"+name, "notifications.team.lock-window")
	w.keep(t, w.s)
	return w
}

func (w *lockWindowCase) held(t *testing.T, body causeBody, what string, act func()) subscribeAnswer {
	t.Helper()
	pause := newCausePause(t, w.s.id)
	w.unlocked.set(pause.hold)
	defer w.unlocked.set(nil)
	fullBefore, _ := w.a.registrations(t)
	call := sendAsync(w.a, http.MethodPost, "/v1/interests/subscribe", w.s.encoded(t, body))
	if !pause.reachedBefore(t, what+" to release the session's lock", call.done) {
		t.Fatalf("%s answered %d %s without reaching the hook after its lock's release", what, call.recorder.Code, call.recorder.Body.String())
	}
	act()
	pause.release()
	testwait.Receive(t, what+" to be answered", call.done)
	if call.recorder.Code != http.StatusOK {
		t.Fatalf("%s was answered %d %s, want 200", what, call.recorder.Code, call.recorder.Body.String())
	}
	if fullAfter, _ := w.a.registrations(t); fullAfter-fullBefore != 1 {
		t.Errorf("%s moved envoy_listener_registrations_total full by %d, want 1", what, fullAfter-fullBefore)
	}
	answer := subscribeAnswer{raw: call.recorder.Body.String()}
	if err := json.Unmarshal([]byte(answer.raw), &answer); err != nil {
		t.Fatalf("decode the answer to %s: %v: %s", what, err, answer.raw)
	}
	w.s.body = body
	return answer
}

func TestACauseAfterTheLockIsReleasedIsNotErasedByTheFullRegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"ARelayRestartCreatesTheConsumerAgain", lockWindowRestart},
		{"AFilterWriteEndsOnAnOlderInterestRow", lockWindowOlderRow},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func lockWindowRestart(t *testing.T) {
	relayClock := clocktest.New(time.Now())
	w := newLockWindowCase(t, "restart", causeRigConfig{relayClock: relayClock})
	old := w.a.startSeq(t, w.s.id)
	var start uint64
	body := w.s.body.with("title", "a session whose registration is held past its lock")
	held := w.held(t, body, "the full registration held past its lock", func() {
		w.recreateAtFloor(t, w.s, relayClock)
		start = w.a.startSeq(t, w.s.id)
	})
	if start <= old {
		t.Fatalf("the plant did not take: the restart in the window left the consumer of %s at %d, want a start past %d", w.s.id, start, old)
	}
	t.Logf("the held registration answered %s, with the consumer at %d once it answered", held.raw, start)
	awaitPulled(t, w.a.consumers, []string{w.s.id})
	answer := w.register(t, w.s, "the heartbeat after the held registration answered", wantFullPath)
	requireConsumerStart(t, answer, start, "the heartbeat after the held registration")
	if entry, err := w.a.harness.sessions.Get(w.s.id); err != nil || entry.ConsumerStart != start {
		t.Errorf("the heartbeat after the held registration stored consumer_start %d (%v), want the consumer's new start %d", entry.ConsumerStart, err, start)
	}
	requireOnNewestRow(t, w.causeCase, w.s, "after the heartbeat that followed the held registration")
	requireConsumerStart(t, w.register(t, w.s, "the heartbeat after that full registration", wantUnchangedPath), start, "the unchanged heartbeat after it")
}

type olderFilterRead struct {
	natsgo.KeyValue
	key   string
	older natsgo.KeyValueEntry
	armed atomic.Bool
	reads atomic.Int32
}

func (k *olderFilterRead) wrap(kv bus.KeyValue) bus.KeyValue {
	k.KeyValue = kv.Legacy()
	return bus.NewKeyValue(k, kv.WatchHandle(), kv.Streams())
}

func (k *olderFilterRead) Get(key string) (natsgo.KeyValueEntry, error) {
	if k.armed.Load() && key == k.key {
		switch k.reads.Add(1) {
		case 1:
			return k.older, nil
		case 3:
			return nil, errCausePlantedRead
		}
	}
	return k.KeyValue.Get(key)
}

func lockWindowOlderRow(t *testing.T) {
	const added = "notifications.team.lock-window-newest"
	reads := &olderFilterRead{}
	w := newLockWindowCase(t, "older_row", causeRigConfig{
		storeOptions: []store.OpenOption{store.WithBucketWrap(reads.wrap)},
	})
	interests := openInterestBucket(t, w.url)
	older, err := interests.Get(w.s.id)
	if err != nil {
		t.Fatalf("read the older interest row: %v", err)
	}
	reads.key, reads.older = w.s.id, older
	body := w.s.body.with("topics", []string{"notifications.team.lock-window", added})
	w.held(t, body, "the full registration held past its lock", func() {
		before := interestRevision(t, interests, w.s.id)
		if before <= older.Revision() {
			t.Fatal("the held registration did not store a newer interest row")
		}
		entryStore := openSessionStore(t, w.url)
		entryBefore := entryStore.entry(t, w.s.id)
		exhausted := w.a.logCount(fenceExhaustionLine, w.s.id)
		reads.armed.Store(true)
		err := w.a.deps.consumers.storedFilterWrite(testwait.Context(t), w.a.harness.registry, w.a.deps.sessions, w.s.id, filterAfterUnsubscribe)
		reads.armed.Store(false)
		if !errors.Is(err, errFilterOlderRow) || reads.reads.Load() != 3 {
			t.Fatalf("the filter write ended %v after %d reads, want the older-row end after the corrective read failed", err, reads.reads.Load())
		}
		requireCauseLogged(t, w.a, w.s, fenceExhaustionLine, exhausted)
		if got := interestRevision(t, interests, w.s.id); got != before {
			t.Errorf("the filter cause moved the interest row from %d to %d; a revision mismatch would hide a missing generation check", before, got)
		}
		if after := entryStore.entry(t, w.s.id); after.revision != entryBefore.revision {
			t.Errorf("the filter cause moved the entry from %d to %d; a revision mismatch would hide a missing generation check", entryBefore.revision, after.revision)
		}
		if slices.Contains(w.a.filters(t, w.s.id), added) {
			t.Fatal("the plant did not leave the older filter standing: the consumer still includes the new topic")
		}
	})
	w.register(t, w.s, "the heartbeat after the held registration answered", wantFullPath)
	topics := requireOnNewestRow(t, w.causeCase, w.s, "after the heartbeat that followed the held registration")
	if !slices.Contains(topics, added) {
		t.Errorf("the newest row lost the topic %s", added)
	}
	w.register(t, w.s, "the heartbeat after that full registration", wantUnchangedPath)
}
