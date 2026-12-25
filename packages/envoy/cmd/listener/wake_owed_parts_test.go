package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

func oweWake(t *testing.T, h *legionHandoff, report wakeReport, key string, shared, private bool) {
	t.Helper()
	item, ok := wakeReportEnvelope(logging.New("test"), report, keyedEventID(key), key)
	if !ok {
		t.Fatalf("build the wake %s", key)
	}
	if err := h.owe(testwait.Context(t), item, shared, private); err != nil {
		t.Fatalf("keep the wake %s owed: %v", key, err)
	}
}

func oweFollowedWake(t *testing.T, h *legionHandoff, session, topic string, reported time.Time) {
	t.Helper()
	oweWake(t, h, wakeReport{Kind: wakeKindFollowed, Session: session, Topic: topic, At: reported.UnixMilli()}, followedWakeID(session, topic, reported), true, false)
}

func followedCopiesByTopic(t *testing.T, h *legionHandoff, follower string) map[string]map[string][]wakeCopy {
	t.Helper()
	byTopic := map[string]map[string][]wakeCopy{}
	for subject, held := range storedWakeCopies(t, h.client, wakeKindFollowed, follower) {
		for _, copy := range held {
			if byTopic[copy.report.Topic] == nil {
				byTopic[copy.report.Topic] = map[string][]wakeCopy{}
			}
			byTopic[copy.report.Topic][subject] = append(byTopic[copy.report.Topic][subject], copy)
		}
	}
	return byTopic
}

func owedInParts(t *testing.T, what string, parts []owedPartRead) int {
	t.Helper()
	held := 0
	for i, part := range parts {
		held += len(part.wakes)
		if len(part.wakes) > 1 && part.bytes > owedPartBytes {
			t.Errorf("%s: part %d holds %d wakes in %d bytes, past the %d a part of more than one wake takes", what, i, len(part.wakes), part.bytes, owedPartBytes)
		}
	}
	return held
}

func partsUntil(t *testing.T, h *legionHandoff, report wakeReport, parts int, owe func(i int)) int {
	t.Helper()
	made := 0
	for ; len(owedPartsOf(t, h, report)) < parts; made++ {
		if made == 1000 {
			t.Fatalf("1000 wakes of %+v fill fewer than %d parts, want them split", report, parts)
		}
		owe(made)
	}
	return made
}

func TestAPrivateProjectsOwedWakesPastOneRecordsRoomAreEachPublishedOnceTheRegistryOpens(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	project := strings.ToUpper(wakeRowProject)
	routePrivateWakes(t, h, project)
	closed := &legionAgentRegistry{}
	closed.state.Store(&legionAgentState{unavailable: "the test opened no bucket"})
	h.agents = closed
	follower, reported := "ses_owed_overflow_"+id.New(), time.Now()
	rig.agentOf(t, follower, wakeRowProject)
	// More distinct wakes of one session than one part holds, each a private project's wake whose
	// publish failed: it has no shared copy, so the bucket is its only record.
	topics := make([]string, 100)
	for i := range topics {
		topics[i] = owedTopic(fmt.Sprintf("overflow-%d", i))
		oweWake(t, h, wakeReport{Kind: wakeKindFollowed, Session: follower, Topic: topics[i], At: reported.UnixMilli()},
			followedWakeID(follower, topics[i], reported), false, true)
	}
	retryOwedWakes(t, h)
	for subject, held := range storedWakeCopies(t, h.client, wakeKindFollowed, follower) {
		t.Errorf("while the registry is not open the stream holds %d of the private project's wakes on %s, want none", len(held), subject)
	}

	first, second := restartedHandoff(t, rig), restartedHandoff(t, rig)
	for _, restarted := range []*legionHandoff{first, second} {
		routePrivateWakes(t, restarted, project)
		sweepOwedWakes(t, restarted)
	}
	copies := followedCopiesByTopic(t, h, follower)
	for _, topic := range topics {
		requirePrivateWakeAlone(t, "the owed wake on "+topic, copies[topic], followedRaised(follower, topic), owedPrivateLane)
	}
}

func TestATargetsOwedWakesPastOnePartsSizeSplitAndAreEachPublishedWhenItsEntryLands(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	follower, under := "ses_owed_parts_"+id.New(), "notifications.team.owed-parts-"+strings.ToLower(id.New())
	putStoppedFollower(t, rig.harness, follower, under+".>")
	topics := make([]string, 200)
	for i := range topics {
		topics[i] = fmt.Sprintf("%s.%d", under, i)
		rig.deliverFollowed(t, rig.cfg(), topics[i])
	}
	report := wakeReport{Session: follower}
	parts := owedPartsOf(t, h, report)
	held := owedInParts(t, "the owed wakes of "+follower, parts)
	sizes := make([]int, len(parts))
	for i, part := range parts {
		sizes[i] = part.bytes
	}
	t.Logf("%d wakes of one session in %d parts of %v bytes; a part of more than one wake takes at most %d", held, len(parts), sizes, owedPartBytes)
	if len(parts) < 2 || held != len(topics) {
		t.Fatalf("%d parts hold %d of the session's %d owed wakes, want all of them split over two parts or more", len(parts), held, len(topics))
	}

	rig.agentOf(t, follower, wakeRowProject)
	settleLandedSession(t, h, follower)
	copies := followedCopiesByTopic(t, h, follower)
	for _, topic := range topics {
		requireOneWakeOnEachSubject(t, "the owed wake on "+topic, copies[topic], followedRaised(follower, topic), wakeRowProjectSubject)
	}
	if left := owedInParts(t, "the owed wakes of "+follower+" once its entry landed", owedPartsOf(t, h, report)); left != 0 {
		t.Errorf("the bucket keeps %d wakes owed for %s once its entry landed, want none", left, follower)
	}
}

func TestALandingReachesEveryPartBehindOneWhoseWakesAllEnded(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	_, lost := watchOwedWakes(t, h)
	sweepOwedWakes(t, h)
	follower, reported := "ses_owed_ended_part_"+id.New(), time.Now()
	report := wakeReport{Session: follower}
	old := partsUntil(t, h, report, 2, func(i int) { oweFollowedWake(t, h, follower, owedTopic(fmt.Sprintf("old-%d", i)), reported) })
	// Part 0 is full, so the younger wakes go behind it.
	handoffClock(t, h).Advance(owedWakeBoundOf(h) - owedRetryMax)
	young := make([]string, 3)
	for i := range young {
		young[i] = owedTopic(fmt.Sprintf("young-%d", i))
		oweFollowedWake(t, h, follower, young[i], reported)
	}
	retryOwedWakes(t, h)
	parts := owedPartsOf(t, h, report)
	if gone, held := lost(wakeLostExpiredUnresolved), owedInParts(t, "the owed wakes of "+follower, parts); gone != int64(old) || held != len(young) {
		t.Fatalf("past the stream's age %d of the %d older wakes are lost and %d wakes are owed, want every older one lost and the %d younger owed", gone, old, held, len(young))
	}

	rig.agentOf(t, follower, wakeRowProject)
	settleLandedSession(t, h, follower)
	copies := followedCopiesByTopic(t, h, follower)
	for _, topic := range young {
		if project := copies[topic][wakeRowProjectSubject]; len(project) != 1 {
			t.Errorf("once the entry landed the stream holds %v of the younger wake on %s on %s, want one copy", project, topic, wakeRowProjectSubject)
		}
	}
}

func TestANewerWakeThatOutgrowsItsPartTakesAPartWithRoomAndTheOlderLeaves(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	session, reported := "ses_owed_outgrown_"+id.New(), time.Now()
	report := wakeReport{Session: session}
	agentWake := func(dedupeKey string) {
		oweWake(t, h, wakeReport{Kind: wakeKindAgent, Session: session, At: reported.UnixMilli()}, agentWakeID(session, dedupeKey), true, false)
	}
	agentWake("short")
	partsUntil(t, h, report, 2, func(i int) { oweFollowedWake(t, h, session, owedTopic(fmt.Sprintf("filler-%d", i)), reported) })
	// A newer agent wake of the session, whose key is longer than the room left in part 0.
	handoffClock(t, h).Advance(time.Minute)
	long := strings.Repeat("l", 2048)
	agentWake(long)

	parts := owedPartsOf(t, h, report)
	owedInParts(t, "the owed wakes of "+session, parts)
	var agents []string
	for _, part := range parts {
		for _, owed := range part.wakes {
			if owed.Report.Kind == wakeKindAgent {
				agents = append(agents, owed.Key)
			}
		}
	}
	if want := []string{agentWakeID(session, long)}; !slices.Equal(agents, want) {
		t.Errorf("the parts hold the agent wakes %.80q, want the newer alone", agents)
	}
}

func TestTheLastRetryPastTheStreamsAgeStillFindsItsRecordAndCountsTheWakeLost(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	js := rig.harness.client.JS()
	// The notification stream's age is cut to seconds, so the server ages a record out within the
	// test; the bucket opens again on the shortened age.
	const streamAge = 2 * time.Second
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream's configuration: %v", err)
	}
	config := info.Config
	config.MaxAge, config.Duplicates = streamAge, time.Second
	if _, err := js.UpdateStream(&config, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("shorten the stream's age: %v", err)
	}
	if err := js.DeleteKeyValue(bus.OwedWakeBucket); err != nil {
		t.Fatalf("delete the owed-wake bucket the rig opened: %v", err)
	}
	closeOwedWakes(t, h)
	openOwedWakes(t, h)
	_, lost := watchOwedWakes(t, h)
	follower := "ses_owed_last_retry_" + id.New()
	oweFollowedWake(t, h, follower, owedTopic("last-retry"), time.Now())
	written := time.Now()
	sweepOwedWakes(t, h)
	if bound := owedWakeBoundOf(h); bound != streamAge {
		t.Fatalf("the owed wakes' bound is %s, want the shortened stream age, %s", bound, streamAge)
	}
	// Twice the stream's age passes on the server's clock, so a record that lived only the stream's age
	// is gone.
	testwait.Eventually(t, "twice the stream's age to pass", func() bool { return time.Since(written) > 2*streamAge })

	passOwedWakeBound(t, h)
	retryOwedWakes(t, h)
	if owed, gone := owedWakesOf(t, h, wakeReport{Session: follower}), lost(wakeLostExpiredUnresolved); owed != 0 || gone != 1 {
		t.Fatalf("at the last retry past the stream's age, the bucket keeps %d wakes owed for %s and %d are lost; want the record found, the wake ended and counted lost", owed, follower, gone)
	}
}
