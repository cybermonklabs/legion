package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const owedPrivateLane = "private.ACME.notifications.legion.acme.wake"

func putStoppedFollower(t *testing.T, harness listenerDeliveryHarness, sessionID string, topics ...string) {
	t.Helper()
	interests, err := harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	followed, err := json.Marshal(topics)
	if err != nil {
		t.Fatal(err)
	}
	row := fmt.Appendf(nil, `{"session_id":%q,"machine_id":"","topics":%s,"updated_at":%d,"stopped":true}`, sessionID, followed, time.Now().UnixMilli())
	if _, err := interests.Put(sessionID, row); err != nil {
		t.Fatalf("store %s's interest row: %v", sessionID, err)
	}
	testwait.Eventually(t, "the listener to hold "+sessionID+"'s interest row", func() bool {
		_, cached := harness.registry.Cached(sessionID)
		return cached
	})
}

func owedTopic(what string) string {
	return "notifications.team.owed-" + what + "-" + strings.ToLower(id.New())
}

func (rig *wakeCopiesRig) deliverFollowed(t *testing.T, cfg listenerDeliveryHandlerConfig, topic string) {
	t.Helper()
	handFollowedMessage(t, rig.harness.client, durableTestHandler(t, cfg), rig.store(t, listenerTestEnvelope(topic, "owed-"+id.New())))
}

func followedCopiesOn(t *testing.T, client *bus.Client, follower, topic string) map[string][]wakeCopy {
	t.Helper()
	copies := map[string][]wakeCopy{}
	for subject, held := range storedWakeCopies(t, client, wakeKindFollowed, follower) {
		for _, copy := range held {
			if copy.report.Topic == topic {
				copies[subject] = append(copies[subject], copy)
			}
		}
	}
	return copies
}

func followedRaised(follower, topic string) wakeRaised {
	return wakeRaised{kind: wakeKindFollowed, name: follower, key: "legion.wake.followed." + follower + "." + topic + ".", keyPrefix: true}
}

func TestAnUnreadRegistryReadStillStoresTheProjectWakeOnce(t *testing.T) {
	t.Parallel()
	type unreadable func(t *testing.T, rig *wakeCopiesRig, follower, topic string) (deliver, answer func())
	unread := func(what string, setUp unreadable) {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			rig := newWakeCopiesRig(t)
			client := rig.harness.client
			follower, topic := "ses_owed_unread_"+id.New(), owedTopic("unread")
			putStoppedFollower(t, rig.harness, follower, topic)
			deliver, answer := setUp(t, rig, follower, topic)
			if deliver == nil {
				deliver = func() { rig.deliverFollowed(t, rig.cfg(), topic) }
			}
			deliver()
			requireSharedWakeAlone(t, "the wake whose registry read "+what, followedCopiesOn(t, client, follower, topic))
			answer()
			for range 2 {
				retryOwedWakes(t, rig.deps.handoff)
			}
			requireOneWakeOnEachSubject(t, "the wake once the registry answers", followedCopiesOn(t, client, follower, topic),
				followedRaised(follower, topic), wakeRowProjectSubject)
		})
	}

	unread("fails", func(t *testing.T, rig *wakeCopiesRig, follower, _ string) (func(), func()) {
		bucket, err := rig.harness.client.JS().KeyValue(bus.LegionAgentBucket)
		if err != nil {
			t.Fatalf("open the legion agent bucket: %v", err)
		}
		if _, err := bucket.Put("session."+follower, []byte(`{"session_id":`)); err != nil {
			t.Fatalf("write %s's entry that does not decode: %v", follower, err)
		}
		return nil, func() {
			if err := bucket.Delete("session." + follower); err != nil {
				t.Fatalf("delete %s's entry that does not decode: %v", follower, err)
			}
			rig.agentOf(t, follower, wakeRowProject)
		}
	})

	unread("runs past its bound", func(t *testing.T, rig *wakeCopiesRig, follower, topic string) (func(), func()) {
		rig.agentOf(t, follower, wakeRowProject)
		hold := testnats.StartReplyHold(t, rig.url)
		agents, err := legionagents.Open(t.Context(), testnats.Connect(t, hold.URL()), legionagents.WithReplicas(1),
			legionagents.WithOpenWait(untilGiveUp(t)), legionagents.WithReadWait(untilGiveUp(t)))
		if err != nil {
			t.Fatalf("open the legion agent registry through the hold: %v", err)
		}
		rig.deps.handoff.agents = newLegionAgentRegistry(agents)
		hold.Hold("$JS.API.DIRECT.GET.KV_" + bus.LegionAgentBucket + ".$KV." + bus.LegionAgentBucket + ".session." + follower)
		return func() {
			cfg := rig.cfg()
			readClock := clocktest.New(time.Unix(0, 0))
			cfg.clock = readClock
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				rig.deliverFollowed(t, cfg, topic)
			}()
			bound := readClock.Now().Add(legionRegistryReadBound())
			readClock.AwaitArmedAt(t, "the bound of the read of "+follower+"'s entry", bound)
			readClock.Set(bound)
			testwait.Receive(t, "the delivery to end", ended)
		}, hold.Release
	})

	unread("finds the registry not open", func(t *testing.T, rig *wakeCopiesRig, follower, _ string) (func(), func()) {
		rig.agentOf(t, follower, wakeRowProject)
		closed := &legionAgentRegistry{}
		closed.state.Store(&legionAgentState{unavailable: "the test opened no bucket"})
		rig.deps.handoff.agents = closed
		return nil, func() { closed.state.Store(&legionAgentState{store: rig.agents}) }
	})
}

func TestAWakeBeforeItsSessionsEntryTakesItsProjectLaneWhenTheEntryLands(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	catchLandedEntries(t, rig.deps.handoff)
	follower, topic := "ses_owed_landing_"+id.New(), owedTopic("landing")
	putStoppedFollower(t, rig.harness, follower, topic)
	rig.deliverFollowed(t, rig.cfg(), topic)
	requireSharedWakeAlone(t, "the wake before its session's entry landed", followedCopiesOn(t, client, follower, topic))

	issue := strings.ToUpper(wakeRowProject) + "-777"
	entry, err := json.Marshal(legionagents.Entry{
		SessionID: follower, LegionProject: wakeRowProject, Issue: issue, Role: "implementer",
		RoleToken: legionclaim.RoleToken(wakeRowProject, issue, "implementer"), Title: "a released agent", Harness: "omp",
		StartedAt: "2026-12-09T00:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequestWithContext(testwait.Context(t), http.MethodPut, "/v1/legion/agents/sessions/"+follower, strings.NewReader(string(entry))))
	if recorder.Code != http.StatusOK {
		t.Fatalf("the daemon's write of %s's entry answered %d %s", follower, recorder.Code, recorder.Body.String())
	}
	settleLandedEntries(t, rig.deps.handoff)
	requireOneWakeOnEachSubject(t, "the wake once its session's entry landed", followedCopiesOn(t, client, follower, topic),
		followedRaised(follower, topic), wakeRowProjectSubject)
}

func TestAFollowedWakeReadsAgainAnEntryThatLandedWithinItsInterval(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	follower, first, second := "ses_owed_interval_"+id.New(), owedTopic("interval-first"), owedTopic("interval-second")
	putStoppedFollower(t, rig.harness, follower, first, second)
	cfg := rig.cfg()
	at := time.Now()
	cfg.now = func() time.Time { return at }
	rig.deliverFollowed(t, cfg, first)
	requireSharedWakeAlone(t, "the wake before the entry landed", followedCopiesOn(t, client, follower, first))

	rig.agentOf(t, follower, wakeRowProject)
	rig.deliverFollowed(t, cfg, second)
	requireOneWakeOnEachSubject(t, "the wake of the same interval after the entry landed", followedCopiesOn(t, client, follower, second),
		followedRaised(follower, second), wakeRowProjectSubject)
}

func TestAPrivateProjectsWakeTakesItsPrivateLaneAloneOnlyWhereItsSettingIsOn(t *testing.T) {
	t.Parallel()
	t.Run("off, the default: the public project lane, though Dispatch holds the project private", func(t *testing.T) {
		t.Parallel()
		rig := newWakeCopiesRig(t)
		private := newPrivateProjects(nil, logging.New("test"))
		private.recordRead([]string{strings.ToUpper(wakeRowProject)}, "")
		rig.deps.privateProjects = private
		for _, producer := range wakeProducers() {
			raised := producer.raise(t, rig, wakeRowProject)
			requireOneWakeOnEachSubject(t, producer.site, storedWakeCopies(t, rig.harness.client, raised.kind, raised.name), raised, wakeRowProjectSubject)
		}
	})

	t.Run("on: the private lane alone", func(t *testing.T) {
		t.Parallel()
		rig := newWakeCopiesRig(t)
		client := rig.harness.client
		routePrivateWakes(t, rig.deps.handoff, strings.ToUpper(wakeRowProject))
		for _, producer := range wakeProducers() {
			raised := producer.raise(t, rig, wakeRowProject)
			requirePrivateWakeAlone(t, producer.site, storedWakeCopies(t, client, raised.kind, raised.name), raised, owedPrivateLane)
		}

		// A wake of a session no entry names yet is of no project the listener knows, so its shared
		// copy is stored; once its project resolves as private, its copy goes on the private lane.
		follower, topic := "ses_owed_private_"+id.New(), owedTopic("private")
		putStoppedFollower(t, rig.harness, follower, topic)
		rig.deliverFollowed(t, rig.cfg(), topic)
		rig.agentOf(t, follower, wakeRowProject)
		retryOwedWakes(t, rig.deps.handoff)
		requireOneWakeOnEachSubject(t, "a wake owed until its private project resolved", followedCopiesOn(t, client, follower, topic),
			followedRaised(follower, topic), owedPrivateLane)
	})
}

func TestAWakeWhoseEntryFirstAnswersPastTheStreamsMaximumAgeIsLostAndNotPublished(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	_, lost := watchOwedWakes(t, rig.deps.handoff)
	follower, topic := "ses_owed_late_answer_"+id.New(), owedTopic("late-answer")
	putStoppedFollower(t, rig.harness, follower, topic)
	rig.deliverFollowed(t, rig.cfg(), topic)
	sweepOwedWakes(t, rig.deps.handoff)
	passOwedWakeBound(t, rig.deps.handoff)
	rig.agentOf(t, follower, wakeRowProject)

	retryOwedWakes(t, rig.deps.handoff)
	requireSharedWakeAlone(t, "a wake whose entry first answered past the stream's maximum age", followedCopiesOn(t, client, follower, topic))
	if owed, gone := owedWakesOf(t, rig.deps.handoff, wakeReport{Session: follower}), lost("lost_expired_unresolved"); owed != 0 || gone != 1 {
		t.Fatalf("the bucket keeps %d wakes owed for %s and %d are lost unresolved; want it ended and counted", owed, follower, gone)
	}
}

func TestAWakeOwedBeforeTheRegistryOpensIsPublishedOnceAfterARestart(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	follower, topic := "ses_owed_restart_"+id.New(), owedTopic("restart")
	putStoppedFollower(t, rig.harness, follower, topic)
	rig.agentOf(t, follower, wakeRowProject)
	closed := &legionAgentRegistry{}
	closed.state.Store(&legionAgentState{unavailable: "the test opened no bucket"})
	rig.deps.handoff.agents = closed
	rig.deliverFollowed(t, rig.cfg(), topic)
	requireSharedWakeAlone(t, "the wake before the registry opened", followedCopiesOn(t, client, follower, topic))

	// Two listeners start with nothing in memory and the registry open: each settles what the bucket
	// holds, and the project copy is stored once.
	first, second := restartedHandoff(t, rig), restartedHandoff(t, rig)
	sweepOwedWakes(t, first)
	sweepOwedWakes(t, second)
	requireOneWakeOnEachSubject(t, "the wake after a restart once the registry opened", followedCopiesOn(t, client, follower, topic),
		followedRaised(follower, topic), wakeRowProjectSubject)
}

func TestATargetNoEntryCanNameStaysOwedAndEveryUnnamedWakeIsLostAtTheStreamsMaximumAge(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	owed, lost := watchOwedWakes(t, rig.deps.handoff)
	topic := owedTopic("targets")
	landed, unkeyable, unnamed := "ses_owed_landed_"+id.New(), "ses_owed=unkeyable_"+id.New(), "ses_owed_unnamed_"+id.New()
	for _, follower := range []string{landed, unkeyable, unnamed} {
		putStoppedFollower(t, rig.harness, follower, topic)
	}
	rig.deliverFollowed(t, rig.cfg(), topic)
	for _, follower := range []string{landed, unkeyable, unnamed} {
		requireSharedWakeAlone(t, "the wake of "+follower+" before any entry", followedCopiesOn(t, client, follower, topic))
	}

	rig.agentOf(t, landed, wakeRowProject)
	retryOwedWakes(t, rig.deps.handoff)
	requireOneWakeOnEachSubject(t, "the wake of a session whose entry landed after it", followedCopiesOn(t, client, landed, topic),
		followedRaised(landed, topic), wakeRowProjectSubject)
	requireSharedWakeAlone(t, "the wake of a session id no registry entry can key", followedCopiesOn(t, client, unkeyable, topic))
	if kept := owedWakesOf(t, rig.deps.handoff, wakeReport{Session: unkeyable}); kept != 1 {
		t.Errorf("the bucket keeps %d wakes owed for %s, whose id no entry can key and no record proves no agent's, want 1", kept, unkeyable)
	}

	sweepOwedWakes(t, rig.deps.handoff)
	info, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream's configuration: %v", err)
	}
	if bound := owedWakeBoundOf(rig.deps.handoff); bound <= 0 || bound != info.Config.MaxAge {
		t.Fatalf("the owed wakes' bound is %s, want the stream's maximum age, %s", bound, info.Config.MaxAge)
	}
	if kept, gauge := owedWakesOf(t, rig.deps.handoff, wakeReport{Session: unnamed}), owed(); kept != 1 || gauge != 2 || lost("lost_expired_unresolved") != 0 {
		t.Fatalf("the bucket keeps %d wakes owed for %s, which no entry names yet, the gauge reads %d and %d are lost; want 1, 2 with the unkeyable one, and none", kept, unnamed, gauge, lost("lost_expired_unresolved"))
	}

	passOwedWakeBound(t, rig.deps.handoff)
	retryOwedWakes(t, rig.deps.handoff)
	if kept, gone := owedWakesOf(t, rig.deps.handoff, wakeReport{Session: unnamed}), lost("lost_expired_unresolved"); kept != 0 || gone != 1 {
		t.Fatalf("past the stream's maximum age, the bucket keeps %d wakes owed for %s and %d are lost unresolved; want none kept and 1 lost", kept, unnamed, gone)
	}
	if kept, gone := owedWakesOf(t, rig.deps.handoff, wakeReport{Session: unkeyable}), lost("lost_expired_no_registry_key"); kept != 0 || gone != 1 {
		t.Fatalf("past the stream's maximum age, the bucket keeps %d wakes owed for %s and %d are lost for no registry key; want none kept and 1 lost", kept, unkeyable, gone)
	}
	requireSharedWakeAlone(t, "the wake no entry named within the stream's maximum age", followedCopiesOn(t, client, unnamed, topic))
}

func slotsTakenByNoLegionWakes(t *testing.T, rig *wakeCopiesRig) *wakeReporter {
	t.Helper()
	// Role wakes of no Legion project keep no wake owed, so on a closed bus they hold their slots
	// until the reporter ends.
	closed, err := bus.ConnectOwningStream([]string{rig.url}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	closed.Close()
	lifetime, stop := context.WithCancel(context.Background())
	reporter := newWakeReporter(lifetime, closed)
	reporter.clock = clocktest.New(time.Unix(0, 0))
	t.Cleanup(func() {
		stop()
		awaitNoWakeInFlight(t, reporter)
	})
	rig.deps.wakes = reporter
	logger := logging.NewWithWriter("test", &lockedBuffer{})
	for i := range wakeReportsInFlight {
		reportRoleWake(rig.deps, logger, fmt.Sprintf("owed-slot-%d-%s", i, id.New()), false)
	}
	if taken := len(reporter.slots); taken != wakeReportsInFlight {
		t.Fatalf("%d slots are taken, want all %d", taken, wakeReportsInFlight)
	}
	return reporter
}

func TestAReportPastTheReportersSlotsIsKeptOwedAndPublished(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	slotsTakenByNoLegionWakes(t, rig)
	target, dedupeKey := "ses_owed_past_slots_"+id.New(), id.New()
	rig.agentOf(t, target, wakeRowProject)
	reportAgentWake(rig.deps, logging.NewWithWriter("test", &lockedBuffer{}), target, dedupeKey, legionEntryRead{})
	if copies := storedWakeCopies(t, client, wakeKindAgent, target); len(copies) != 0 {
		t.Fatalf("the report past the slots was stored as %v before any owed-wake pass", copies)
	}

	retryOwedWakes(t, rig.deps.handoff)
	requireOneWakeOnEachSubject(t, "the report past the slots", storedWakeCopies(t, client, wakeKindAgent, target),
		wakeRaised{kind: wakeKindAgent, name: target, key: agentWakeKeyOf(target, dedupeKey)}, wakeRowProjectSubject)
}

func TestAWakeHeldWhileTheOwedBucketIsNotOpenHasItsSharedCopyStoredFirst(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	slotsTakenByNoLegionWakes(t, rig)
	target, dedupeKey := "ses_owed_held_"+id.New(), id.New()
	rig.agentOf(t, target, wakeRowProject)
	closeOwedWakes(t, rig.deps.handoff)
	reportAgentWake(rig.deps, logging.NewWithWriter("test", &lockedBuffer{}), target, dedupeKey, legionEntryRead{})
	raised := wakeRaised{kind: wakeKindAgent, name: target, key: agentWakeKeyOf(target, dedupeKey)}
	requireSharedWakeAlone(t, "the report past the slots, held in memory while the owed-wake bucket is not open: its record across a restart", storedWakeCopies(t, client, wakeKindAgent, target))

	openOwedWakes(t, rig.deps.handoff)
	retryOwedWakes(t, rig.deps.handoff)
	requireOneWakeOnEachSubject(t, "the held report once the owed-wake bucket opened", storedWakeCopies(t, client, wakeKindAgent, target), raised, wakeRowProjectSubject)
}

func TestASendRoutesWakeWhosePublishFailsIsKeptOwedAndPublished(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	closed, err := bus.ConnectOwningStream([]string{rig.url}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	closed.Close()
	lifetime, stop := context.WithCancel(context.Background())
	reporter := newWakeReporter(lifetime, closed)
	reporter.clock = clocktest.New(time.Unix(0, 0))
	t.Cleanup(func() {
		stop()
		awaitNoWakeInFlight(t, reporter)
	})
	rig.deps.wakes = reporter
	target, dedupeKey := "ses_owed_failed_publish_"+id.New(), id.New()
	rig.agentOf(t, target, wakeRowProject)
	logs := &lockedBuffer{}
	reportAgentWake(rig.deps, logging.NewWithWriter("test", logs), target, dedupeKey, legionEntryRead{})
	testwait.Eventually(t, "the report's first publish to fail", func() bool {
		written := logs.String()
		return strings.Contains(written, "legion wake report kept owed") || strings.Contains(written, "legion wake report not published")
	})
	if owed := owedWakesOf(t, rig.deps.handoff, wakeReport{Session: target}); owed != 1 {
		t.Fatalf("the registry keeps %d wakes owed for %s after its first failed publish, want 1:\n%s", owed, target, logs.String())
	}
	if copies := storedWakeCopies(t, client, wakeKindAgent, target); len(copies) != 0 {
		t.Fatalf("the report whose publish failed was stored as %v before any owed-wake pass", copies)
	}

	retryOwedWakes(t, rig.deps.handoff)
	requireOneWakeOnEachSubject(t, "the report whose publish failed", storedWakeCopies(t, client, wakeKindAgent, target),
		wakeRaised{kind: wakeKindAgent, name: target, key: agentWakeKeyOf(target, dedupeKey)}, wakeRowProjectSubject)
}

func TestAResolvedWakeWhoseCopyCannotBeStoredIsLostAtTheStreamsMaximumAge(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	_, lost := watchOwedWakes(t, rig.deps.handoff)
	slotsTakenByNoLegionWakes(t, rig)
	target := "ses_owed_unstored_" + id.New()
	rig.agentOf(t, target, wakeRowProject)
	reportAgentWake(rig.deps, logging.NewWithWriter("test", &lockedBuffer{}), target, id.New(), legionEntryRead{})
	sweepOwedWakes(t, rig.deps.handoff)
	closed, err := bus.ConnectOwningStream([]string{rig.url}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	closed.Close()
	live := rig.deps.handoff.client
	rig.deps.handoff.client = closed
	t.Cleanup(func() { rig.deps.handoff.client = live })

	retryOwedWakes(t, rig.deps.handoff)
	if owed, gone := owedWakesOf(t, rig.deps.handoff, wakeReport{Session: target}), lost("lost_expired_unstored"); owed != 1 || gone != 0 {
		t.Fatalf("before the stream's maximum age, the registry keeps %d wakes owed for %s and %d are lost unstored; want it owed still", owed, target, gone)
	}
	passOwedWakeBound(t, rig.deps.handoff)
	retryOwedWakes(t, rig.deps.handoff)
	if owed, gone := owedWakesOf(t, rig.deps.handoff, wakeReport{Session: target}), lost("lost_expired_unstored"); owed != 0 || gone != 1 {
		t.Fatalf("past the stream's maximum age, the registry keeps %d wakes owed for %s and %d are lost unstored; want it ended and counted", owed, target, gone)
	}
}

func TestAWakeItsTargetsRecordAlreadyHoldsHasItsOwnSharedCopyStored(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	slotsTakenByNoLegionWakes(t, rig)
	target, first, second := "ses_owed_twice_"+id.New(), id.New(), id.New()
	logger := logging.NewWithWriter("test", &lockedBuffer{})
	reportAgentWake(rig.deps, logger, target, first, legionEntryRead{})
	reportAgentWake(rig.deps, logger, target, second, legionEntryRead{})
	if owed := owedWakesOf(t, rig.deps.handoff, wakeReport{Session: target}); owed != 1 {
		t.Fatalf("the registry keeps %d wakes owed for %s, want the first alone", owed, target)
	}
	shared := storedWakeCopies(t, client, wakeKindAgent, target)[bus.LegionWakeTopic]
	if len(shared) != 1 || shared[0].item.DedupeKey != agentWakeKeyOf(target, second) {
		t.Fatalf("the stream holds %v on %s, want the second report's shared copy alone: the record keeps the first", shared, bus.LegionWakeTopic)
	}
}
