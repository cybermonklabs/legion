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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const owedPrivateLane = "private.ACME.notifications.legion.acme.wake"

type shortWakeReportBudget struct{ clock.Clock }

func (c shortWakeReportBudget) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d == wakeReportBudgetBound() {
		d = time.Second
	}
	return c.Clock.WithTimeout(ctx, d)
}

func TestWakeProducersKeepIncompleteRoutesOrCountTheLoss(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		for _, bucketAvailable := range []bool{false, true} {
			t.Run(fmt.Sprintf("private=%t/bucket_available=%t", private, bucketAvailable), func(t *testing.T) {
				t.Parallel()
				grant := natsgrant.Listener("test")
				grant.PublishDeny = append(grant.PublishDeny, wakeRowProjectSubject, owedPrivateLane)
				_, admin, uri := owedGrantBus(t, grant)
				rig := newWakeCopiesRigOn(t, holdWakeKeyRig(t, newSenderLimitRigOn(t, admin, admin.Conn.ConnectedUrl())))
				writer, err := bus.Connect([]string{uri}, answeredRequests(t))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(writer.Close)
				rig.deps.wakes.client = writer
				rig.deps.wakes.clock = shortWakeReportBudget{clock.Real()}
				rig.deps.delivery.client = writer
				h := rig.deps.handoff
				_, lost := watchOwedWakes(t, h)
				if private {
					routePrivateWakes(t, h, "ACME")
				}
				if !bucketAvailable {
					closeOwedWakes(t, h)
					rig.expectLostWake = true
				}
				for _, producer := range wakeProducers() {
					t.Run(producer.site, func(t *testing.T) {
						before := lost("lost_unrecorded")
						raised := producer.raise(t, rig, wakeRowProject)
						copies := storedWakeCopies(t, admin, raised.kind, raised.name)
						if private {
							if len(copies) != 0 {
								t.Fatalf("private wake before its route can be stored: %v, want no copies", copies)
							}
						} else {
							requireSharedWakeAlone(t, "public wake while its project subject is denied", copies)
						}
						if !bucketAvailable {
							want := int64(1)
							if producer.raisedAgain {
								want = 0
							}
							if got := lost("lost_unrecorded") - before; got != want {
								t.Fatalf("unrecorded wake counted %d losses, want %d", got, want)
							}
							return
						}
						target := wakeReport{Session: raised.name}
						if raised.kind == wakeKindRole {
							target = wakeReport{Role: raised.name}
						}
						if records, losses := owedWakesOf(t, h, target), lost("lost_unrecorded")-before; records != 1 || losses != 0 {
							t.Fatalf("incomplete route left %d records and counted %d losses, want one record and zero losses", records, losses)
						}
						// The sweep's connection has the project grant this producer's connection lacked.
						retryOwedWakes(t, h)
						resolved := storedWakeCopies(t, admin, raised.kind, raised.name)
						if private {
							requirePrivateWakeAlone(t, "owed wake after its project subject accepts the copy", resolved, raised, owedPrivateLane)
						} else {
							requireOneWakeOnEachSubject(t, "owed wake after its project subject accepts the copy", resolved, raised, wakeRowProjectSubject)
						}
					})
				}
			})
		}
	}
}

func TestReadyReportsAreNotCountedAsLostWakes(t *testing.T) {
	t.Parallel()
	client := deniedGrantClient(t, bus.LegionWakeTopic)
	h := &legionHandoff{}
	_, lost := watchOwedWakes(t, h)
	h.wakeStore().publishWakeReport(t.Context(), shortWakeReportBudget{clock.Real()}, client, logging.New("test"),
		wakeReport{Kind: wakeKindReady}, freshWakeID(), testSharedRoute, nil)
	if got := lost("lost_unrecorded"); got != 0 {
		t.Fatalf("one failed listener_ready report counted %d losses, want none", got)
	}
}

func TestExhaustedFollowedSourcesCountOneLossPerWakeKey(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	routePrivateWakes(t, h, "ACME")
	closeOwedWakes(t, h)
	_, lost := watchOwedWakes(t, h)
	const target, topic = "ses_owed_loss_count", "notifications.team.owed-loss-count"
	putStoppedFollower(t, rig.harness, target, topic)
	cfg := rig.cfg()
	now := time.Now()
	cfg.now = func() time.Time { return now }
	for range 2 {
		rig.deliverFollowed(t, cfg, topic)
	}
	if got := lost("lost_unrecorded"); got != 1 {
		t.Errorf("two failed sources for the same wake key counted %d losses, want one", got)
	}
	now = now.Add(followedWakeInterval)
	rig.deliverFollowed(t, cfg, topic)
	if got := lost("lost_unrecorded"); got != 2 {
		t.Errorf("after the next interval counted %d losses, want two distinct wake keys", got)
	}
}

func putStoppedFollower(t *testing.T, harness listenerDeliveryHarness, sessionID string, topics ...string) {
	t.Helper()
	writeStoppedWakeFollower(t, harness.client, sessionID, topics)
	testwait.Eventually(t, "the listener to hold "+sessionID+"'s interest row", func() bool {
		_, cached := harness.registry.Cached(sessionID)
		return cached
	})
}

func writeStoppedWakeFollower(t *testing.T, client *bus.Client, sessionID string, topics []string) {
	t.Helper()
	interests, err := client.JS().KeyValue(bus.InterestBucket)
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

		follower, topic := "ses_owed_private_"+id.New(), owedTopic("private")
		putStoppedFollower(t, rig.harness, follower, topic)
		rig.deliverFollowed(t, rig.cfg(), topic)
		if copies := followedCopiesOn(t, client, follower, topic); len(copies) != 0 {
			t.Errorf("unresolved wake while ACME is private: stored %v, want no copies", copies)
		}
		rig.agentOf(t, follower, wakeRowProject)
		retryOwedWakes(t, rig.deps.handoff)
		requirePrivateWakeAlone(t, "a wake owed until its private project resolved", followedCopiesOn(t, client, follower, topic),
			followedRaised(follower, topic), owedPrivateLane)
	})
}

func TestAnIssueEventInBothSubjectFormsLeavesOneOwedWakeUntilItsProjectResolves(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	h := rig.deps.handoff
	routePrivateWakes(t, h, strings.ToUpper(wakeRowProject))
	follower := "ses_owed_both_forms_" + id.New()
	topic := contracts.DispatchIssueTopicPrefix + "ACME.ACME-" + fmt.Sprint(rig.issues.Add(1)) + ".issue.updated"
	legacy, ok := contracts.LegacyTwin(topic)
	if !ok {
		t.Fatalf("%s has no old form", topic)
	}
	putStoppedFollower(t, rig.harness, follower, topic)
	for _, form := range []string{legacy, topic} {
		rig.deliverFollowed(t, rig.cfg(), form)
	}
	if copies := storedWakeCopies(t, client, wakeKindFollowed, follower); len(copies) != 0 {
		t.Fatalf("unresolved wake while ACME is private: stored %v, want no copies", copies)
	}
	if records := owedWakesOf(t, h, wakeReport{Session: follower}); records != 1 {
		t.Fatalf("the two subject forms of one issue event left %d owed wakes, want one", records)
	}
	rig.agentOf(t, follower, wakeRowProject)
	retryOwedWakes(t, h)
	requirePrivateWakeAlone(t, "the owed wake of an issue event stored in both subject forms",
		storedWakeCopies(t, client, wakeKindFollowed, follower), followedRaised(follower, topic), owedPrivateLane)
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

	first, second := restartedHandoff(t, rig), restartedHandoff(t, rig)
	handoffClock(t, first).Advance(time.Minute)
	handoffClock(t, second).Advance(time.Minute)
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
	target, dedupeKey := "ses_owed_past_slots_"+id.New(), messageKeyOf(id.New())
	rig.agentOf(t, target, wakeRowProject)
	reportAgentWake(rig.deps, logging.NewWithWriter("test", &lockedBuffer{}), target, dedupeKey, legionEntryRead{})
	if copies := storedWakeCopies(t, client, wakeKindAgent, target); len(copies) != 0 {
		t.Fatalf("the report past the slots was stored as %v before any owed-wake pass", copies)
	}

	retryOwedWakes(t, rig.deps.handoff)
	requireOneWakeOnEachSubject(t, "the report past the slots", storedWakeCopies(t, client, wakeKindAgent, target),
		wakeRaised{kind: wakeKindAgent, name: target, key: agentWakeKeyOf(target, dedupeKey)}, wakeRowProjectSubject)
}

func TestAReportPastTheSlotsIsCountedWhenItsRecordCannotBeWritten(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	_, lost := watchOwedWakes(t, h)
	routePrivateWakes(t, h, "ACME")
	slotsTakenByNoLegionWakes(t, rig)
	target := "ses_owed_record_failed_" + id.New()
	closeOwedWakes(t, h)
	reportAgentWake(rig.deps, logging.NewWithWriter("test", &lockedBuffer{}), target, messageKeyOf(id.New()), legionEntryRead{})
	if copies := storedWakeCopies(t, h.client, wakeKindAgent, target); len(copies) != 0 {
		t.Errorf("an unresolved wake while ACME was private published %v", copies)
	}
	if got := lost("lost_unrecorded"); got != 1 {
		t.Fatalf("reports lost without a record = %d, want 1", got)
	}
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
	target, dedupeKey := "ses_owed_failed_publish_"+id.New(), messageKeyOf(id.New())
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
	reportAgentWake(rig.deps, logging.NewWithWriter("test", &lockedBuffer{}), target, messageKeyOf(id.New()), legionEntryRead{})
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

func TestTheKeptRoleSweepWakesTheRoleUntilItsCopysKeepEnds(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	role := rig.role(wakeRowProject)
	cfg := rig.cfg()
	keepWakingCopy(t, cfg, role)
	kept, err := client.JS().GetLastMsg(bus.Stream, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read the kept copy of %s: %v", role, err)
	}
	waiting := []keptLaneWait{{lane: keptLane{role: role}, from: kept.Sequence}}
	last := kept.Time.Add(listenerRoleKeepWindow - time.Second)
	cfg.now = func() time.Time { return last }
	raiseKeptRoleWake(testwait.Context(t), cfg, role, waiting)
	requireOneWakeOnEachSubject(t, "the sweep a second before the copy's keep ends", storedWakeCopies(t, client, wakeKindRole, role),
		wakeRaised{kind: wakeKindRole, name: role, key: sweptRoleWakeID(role, last)}, wakeRowProjectSubject)
	// Another interval, so a wake the sweep raised would carry a key of its own.
	ended := kept.Time.Add(listenerRoleKeepWindow + roleWakeInterval)
	cfg.now = func() time.Time { return ended }
	raiseKeptRoleWake(testwait.Context(t), cfg, role, waiting)
	if copies := storedWakeCopies(t, client, wakeKindRole, role); len(copies[bus.LegionWakeTopic]) != 1 || len(copies[wakeRowProjectSubject]) != 1 {
		t.Errorf("after the copy's keep ended the sweep left %v, want the one wake it raised before", copies)
	}
}
