//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	tbEvery           = 40 * time.Millisecond
	tbNewerSubject    = "notifications.twobuild.>"
	tbSubjectsRead    = 75 * time.Second
	tbSubjectsRefresh = time.Minute
)

func tbTargets() []mpTarget {
	subjects := bus.StreamSubjects()
	var targets []mpTarget
	for _, subject := range subjects {
		prefix := strings.TrimSuffix(subject, ">")
		name := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(prefix, bus.NotificationTopicPrefix), "."), ".", "_")
		sessionID := "ses_tb_" + name
		if prefix == "notifications.agent." {
			targets = append(targets, mpInbox(sessionID))
			continue
		}
		topic := prefix + "mp-twobuild"
		if bus.ReachesPrivateStreamSubject(sessionID, topic, nil) {
			continue
		}
		targets = append(targets, mpTarget{topic: topic, session: sessionID})
	}
	return targets
}

func tbRegister(t *testing.T, pod *mpPod, serving *mpNATSSession, targets []mpTarget) {
	t.Helper()
	for _, target := range targets {
		if target == mpInbox(target.session) {
			pod.registerNATS(t, serving, target.session)
			continue
		}
		pod.registerNATS(t, serving, target.session, target.topic)
	}
}

func tbQuiesce(t *testing.T, publisher *mpPublisher, serving *mpNATSSession, fault func(sessions []string)) {
	t.Helper()
	serving.awaitAll(t, publisher.all(), 30*time.Second)
	publisher.quiesce(t, serving, func() { fault(mpSessionsOf(publisher.sent)) })
}

func tbObserveTraffic(t *testing.T, publisher *mpPublisher, serving *mpNATSSession, targets []mpTarget, within time.Duration, what string, ready func() bool, pause func()) {
	t.Helper()
	started := time.Now()
	if testwait.Holds(within, 100*time.Millisecond, func() bool {
		if !ready() {
			return true
		}
		if pause != nil && len(mpSessionsOf(publisher.since(started))) == len(targets) {
			pause()
			pause = nil
		}
		return false
	}) {
		t.Fatalf("%s did not hold throughout the %s publishing window", what, within)
	}
	if pause != nil {
		pause()
	}
	messages := publisher.since(started)
	sessions := mpSessionsOf(messages)
	for _, target := range targets {
		if !slices.Contains(sessions, target.session) {
			t.Fatalf("no message was published on %s for %s during the %s publishing window (%s)", target.topic, target.session, within, what)
		}
	}
	serving.awaitAll(t, messages, 30*time.Second)
}

func tbKill(t *testing.T, publisher *mpPublisher, serving *mpNATSSession, pod *mpPod) time.Time {
	t.Helper()
	var killed time.Time
	tbQuiesce(t, publisher, serving, func([]string) {
		before, err := durableInfo(t.Context(), publisher.client, publisher.consumer)
		if err != nil || !before.PushBound {
			t.Fatalf("before killing %s, want %s push-bound: %v, %v", pod.instance, publisher.consumer, before, err)
		}
		killed = pod.kill(t)
		mpEventually(t, 3*time.Second, pod.instance+" to exit after SIGKILL", func() bool {
			select {
			case <-pod.Exited:
				return true
			default:
				return false
			}
		})
		// Publishing while JetStream still sees the dead pod's binding would cross the fault.
		const within = 3 * time.Second
		ctx, cancel := context.WithTimeout(t.Context(), within)
		defer cancel()
		if !testwait.Holds(within, 50*time.Millisecond, func() bool {
			info, err := durableInfo(ctx, publisher.client, publisher.consumer)
			return err == nil && info.Name == before.Name && !info.PushBound
		}) {
			t.Fatalf("%s did not become unbound within %s of %s's exit", before.Name, within, pod.instance)
		}
	})
	return killed
}

type tbStop struct {
	pod       *mpPod
	signalled time.Time
	logged    int
}

func tbTerminate(t *testing.T, publisher *mpPublisher, serving *mpNATSSession, pod *mpPod) tbStop {
	t.Helper()
	stop := tbStop{pod: pod}
	tbQuiesce(t, publisher, serving, func(sessions []string) {
		stop.logged = pod.Output.Len()
		stop.signalled = pod.Terminate(t)
		tbAwaitHandBacks(t, stop, sessions)
	})
	return stop
}

func (s tbStop) waitExit(t *testing.T) {
	t.Helper()
	s.pod.WaitExit(t, "SIGTERM")
	tbRequireNothingReturned(t, s.pod, tbHandBacks(s.pod.Output.String()[s.logged:]), "between its SIGTERM and its exit")
}

func tbAwaitHandBacks(t *testing.T, stop tbStop, sessions []string) {
	t.Helper()
	var handBacks map[string]int
	mpEventually(t, 60*time.Second, stop.pod.instance+" to log a hand-back line for every session or to exit", func() bool {
		exited := false
		select {
		case <-stop.pod.Exited:
			exited = true
		default:
		}
		handBacks = tbHandBacks(stop.pod.Output.String()[stop.logged:])
		if exited {
			return true
		}
		for _, sessionID := range sessions {
			if _, ok := handBacks[sessionID]; !ok {
				return false
			}
		}
		return true
	})
	tbRequireNothingReturned(t, stop.pod, handBacks, "with none in flight")
	t.Logf("%s logged hand-back lines for %d of %d sessions, none returning a message", stop.pod.instance, len(handBacks), len(sessions))
}

func tbRequireNothingReturned(t *testing.T, pod *mpPod, handBacks map[string]int, when string) {
	t.Helper()
	for _, sessionID := range slices.Sorted(maps.Keys(handBacks)) {
		if returned := handBacks[sessionID]; returned > 0 {
			t.Fatalf("%s's stop gave the server back %d message(s) of %s %s; want none: %v", pod.instance, returned, sessionID, when, handBacks)
		}
	}
}

func tbHandBacks(output string) map[string]int {
	handBacks := map[string]int{}
	for line := range strings.SplitSeq(output, "\n") {
		var record struct {
			Msg       string `json:"msg"`
			SessionID string `json:"session_id"`
			Returned  int    `json:"returned"`
		}
		if json.Unmarshal([]byte(line), &record) != nil || !strings.HasPrefix(record.Msg, "session relay stopped;") {
			continue
		}
		handBacks[record.SessionID] += record.Returned
	}
	return handBacks
}

func tbRequireEachOnce(t *testing.T, publisher *mpPublisher, serving *mpNATSSession) {
	t.Helper()
	messages := publisher.all()
	serving.awaitAll(t, messages, 30*time.Second)
	tbRequireQuietDelivery(t, serving, messages)
	perSession := map[string]int{}
	for _, m := range messages {
		perSession[m.session]++
	}
	t.Logf("%d messages, each delivered exactly once: %v", len(messages), perSession)
}

func tbRequireQuietDelivery(t *testing.T, serving *mpNATSSession, messages []mpMessage) {
	t.Helper()
	if testwait.Holds(mpQuiet, 100*time.Millisecond, func() bool {
		return len(serving.notOnce(messages)) != 0 || len(serving.unknown(messages)) != 0
	}) {
		serving.requireKnown(t, messages)
		serving.requireOnce(t, messages)
	}
}

// No message on any subject is skipped, doubled, or dropped by both while two builds share the
// machine's delivery: a plain build and one built with the envoy_twobuild tag, which compiles in a
// stream subject more, through a graceful and a hard take-over in each direction. The plain build is
// active and the other build standby; a SIGTERM of the plain pod makes the other build active; a
// plain pod starts as its standby; a SIGKILL of the other build makes the plain build active again.
// A message is published every 40 ms, cycling through the subjects the plain build's stream stores
// (tbTargets). Before either signal, publishing pauses once each subject has a message in the
// standby window, so durable copy acknowledgements can settle while the role checks continue.
// Publishing resumes after the signal; each session takes each of its messages exactly once.
// The subject only the other build adds has no session here: a session following it is
// TestTwoBuildsAnOlderPodRelaysATopicOnlyTheNewerBuildsSubjectCaptures's.
func TestTwoBuildsSkipOrDoubleNoMessage(t *testing.T) {
	// Running other rows concurrently can starve lease renewals.
	plain := cmdtest.Build(t, "envoy-listener")

	t.Run("a build with a stream subject more", func(t *testing.T) {
		extra := cmdtest.Build(t, "envoy-listener-twobuild", "envoy_twobuild")
		uri := mpNATS(t)
		serving := mpStartNATSSessions(t, uri)
		targets := tbTargets()
		plainA := mpStartPod(t, plain, uri, "pod-a")
		mpWaitActive(t, plainA, 30*time.Second)
		tbRegister(t, plainA, serving, targets)
		publisher := mpConnectPublisher(t, uri)
		stop := publisher.everyOn(tbEvery, targets...)
		tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "pod-a active", plainA.active, nil)

		extraB := mpStartPod(t, extra, uri, "pod-b")
		mpWaitStandby(t, extraB, 30*time.Second)
		tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "pod-a active and pod-b standby", func() bool {
			return plainA.active() && extraB.standby()
		}, stop)

		stopped := tbTerminate(t, publisher, serving, plainA)
		stop = publisher.everyOn(tbEvery, targets...)
		mpWaitActive(t, extraB, 60*time.Second)
		t.Logf("%s (envoy_twobuild) took over %s after %s's SIGTERM", extraB.instance, time.Since(stopped.signalled).Round(time.Millisecond), plainA.instance)
		stopped.waitExit(t)
		tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "pod-b active", extraB.active, nil)

		plainC := mpStartPod(t, plain, uri, "pod-c")
		mpWaitStandby(t, plainC, 30*time.Second)
		tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "pod-b active and pod-c standby", func() bool {
			return extraB.active() && plainC.standby()
		}, stop)

		killed := tbKill(t, publisher, serving, extraB)
		stop = publisher.everyOn(tbEvery, targets...)
		mpWaitActive(t, plainC, 30*time.Second)
		t.Logf("%s (plain) took over %s after %s's SIGKILL", plainC.instance, time.Since(killed).Round(time.Millisecond), extraB.instance)
		tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "pod-c active", plainC.active, nil)
		stop()

		tbRequireEachOnce(t, publisher, serving)
	})
}

// The first roll from a pre-lease listener build to this one skips or doubles no message
// on any subject. The old build, from before the delivery lease, is the machine's active pod,
// delivering from the durable; this build's pod starts as its standby and waits on the old
// build's push binding of the durable, its /healthz 200 with role "standby" and receive
// receiveAwaitingBinding's text; a SIGTERM of the old pod hands the machine's delivery to this
// build. A message is published every tbEvery on each subject tbTargets names, each to a session
// of its own, which the old pod registered, publishing paused across the SIGTERM (tbTerminate):
// each session takes each of its messages exactly once (tbRequireEachOnce).
//
// ENVOY_LISTENER_OLD_BINARY names a listener built from the commit production's
// dispatch-listener image was built from. Without it the row skips; CI does not set it.
//
// The row waits for this build's pod to wait on the binding or to be active, and fails there,
// before the SIGTERM, when the pod is active instead: it did not wait out the old build's binding.
// That check, not a count, fails such a build: every session here is on consumer delivery
// (tbRegister), whose messages the durable's handler, in this build and in the old build, leaves
// to the relay of the session's consumer (delivery.go: agentSubjectDelivery's
// session.AgentHasRecord and fanoutDelivery's relayed), and two pods' relays pulling one session
// consumer split its messages rather than copy them, so a build that subscribed beside the binding
// doubles no message here. tbRequireEachOnce catches any message missing or doubled.
func TestTwoBuildsTheFirstRollFromTheReleasedBuildSkipsOrDoublesNoMessage(t *testing.T) {
	// Running other rows concurrently can delay the takeover past its bound.
	old := os.Getenv("ENVOY_LISTENER_OLD_BINARY")
	if old == "" {
		t.Skip("ENVOY_LISTENER_OLD_BINARY names no listener built from the commit production's dispatch-listener image was built from")
	}
	plain := cmdtest.Build(t, "envoy-listener")
	uri := mpNATS(t)
	serving := mpStartNATSSessions(t, uri)
	targets := tbTargets()
	oldA := mpStartPod(t, old, uri, "pod-old")
	mpWaitActive(t, oldA, 30*time.Second)
	tbRegister(t, oldA, serving, targets)
	publisher := mpConnectPublisher(t, uri)
	stop := publisher.everyOn(tbEvery, targets...)
	tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "pod-old active", oldA.active, nil)

	newB := mpStartPod(t, plain, uri, "pod-new")
	var code int
	var health listenerwire.Health
	waiting := false
	awaitingBinding := func() bool {
		code, health = newB.health()
		return code == http.StatusOK && health.Role == listenerwire.RoleStandby && health.Receive == receiveAwaitingBinding.String()
	}
	mpEventually(t, 30*time.Second, newB.instance+" to wait on "+oldA.instance+"'s binding of the durable, or to be active", func() bool {
		waiting = awaitingBinding()
		return waiting || (code == http.StatusOK && health.Role == listenerwire.RoleActive)
	})
	t.Logf("%s with %s running: /healthz %d, status %v, role %v, receive %v",
		newB.instance, oldA.instance, code, health.Status, health.Role, health.Receive)
	if !waiting {
		t.Fatalf("%s answered /healthz %d, status %v, role %v, receive %v with %s running; want 200, role standby, receive %q: it did not wait on the old build's binding of the durable",
			newB.instance, code, health.Status, health.Role, health.Receive, oldA.instance, receiveAwaitingBinding.String())
	}
	tbObserveTraffic(t, publisher, serving, targets, 5*time.Second, "pod-old active and pod-new waiting on its durable binding", func() bool {
		return oldA.active() && awaitingBinding()
	}, nil)

	stopped := tbTerminate(t, publisher, serving, oldA)
	left := 60*time.Second - time.Since(stopped.signalled)
	if left <= 0 {
		t.Fatalf("%s did not take over within 60 s of %s's SIGTERM: the wait for its hand-back lines or its exit took them all", newB.instance, oldA.instance)
	}
	mpWaitActive(t, newB, left)
	t.Logf("%s took over %s after %s's SIGTERM", newB.instance, time.Since(stopped.signalled).Round(time.Millisecond), oldA.instance)
	stopped.waitExit(t)
	tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "pod-new active", newB.active, nil)
	stop()

	tbRequireEachOnce(t, publisher, serving)
}

// While two builds serve the machine during a roll, the older build delivers a message on a topic
// only the newer build's stream subject captures: the plain pod A is the machine's active pod and
// so runs the relay of the session's consumer, the envoy_twobuild pod B is its standby, B publishes
// on a topic under notifications.twobuild.> through its own POST /v1/messages/publish, and the
// session A registered takes that message exactly once within mpGracefulBound of the publish, A
// active and B standby at the publish and at the receipt.
//
// B's start puts the subject on the deployed stream: every pod, a standby too, connects through
// bus.ConnectOwningStream, whose ensure (ensureStreamWithConfig) adds the subjects its build
// compiles and keeps every one it finds, which the row reads back from the stream itself. A, which
// connected before B, judges a topic on the subject uncaptured only on a read of the stream's
// subjects that started after the judgement asked (bus.SubjectsAsk.Uncaptured), and a plain build
// from before that rule reads them only at its next streamSubjectsRefresh. That read has no line
// of its own, so the row watches for it where it shows: a registration through A of a probe
// session following another topic under the subject, which A answers with a warning naming the
// topic until it has read the subject (uncapturedTopics), once a second until tbSubjectsRead; a
// plain pod of this build answers the first without one. The session itself then registers
// through A once, which answers 200 storing the topic and with no warning.
//
// A session consumer's filter carries every followed topic a consumer can filter on, whatever any
// stream's subjects capture (sessionConsumerFilter, bus.CanFilterOn).
func TestTwoBuildsAnOlderPodRelaysATopicOnlyTheNewerBuildsSubjectCaptures(t *testing.T) {
	// Not parallel: the session must take the message within mpGracefulBound (10 s) of its publish,
	const (
		sessionID = "ses_tb_newer_subject"
		topic     = "notifications.twobuild.mp-newer-subject"
		probeID   = "ses_tb_newer_subject_probe"
		probe     = "notifications.twobuild.mp-newer-subject-probe"
		mark      = "evt-tb-newer-subject"
	)
	if bus.StreamCaptures(topic) {
		t.Fatalf("the plain build compiles a subject capturing %s; the row needs a topic only the envoy_twobuild build's subject captures", topic)
	}
	plain := cmdtest.Build(t, "envoy-listener")
	newer := cmdtest.Build(t, "envoy-listener-twobuild", "envoy_twobuild")
	uri := mpNATS(t)
	serving := mpStartNATSSessions(t, uri)
	mpJournalOf(t).readsFrom(uri)

	started := time.Now()
	plainA := mpStartPod(t, plain, uri, "pod-a")
	mpWaitActive(t, plainA, 30*time.Second)
	newerB := mpStartPod(t, newer, uri, "pod-b")
	mpWaitStandby(t, newerB, 30*time.Second)
	added := time.Now()
	reader := tbStreamReader(t, uri)
	tbRequireStreamSubject(t, reader, tbNewerSubject)
	reader.Close()

	tbAwaitCaptured(t, plainA, serving, probeID, probe, tbSubjectsRead)
	t.Logf("%s (plain) judged %s captured %s after %s (envoy_twobuild) was standby, %s after %s started",
		plainA.instance, probe, time.Since(added).Round(time.Millisecond), newerB.instance, time.Since(started).Round(time.Millisecond), plainA.instance)
	if topics, warnings := tbRegisterOn(t, plainA, serving, sessionID, topic); !slices.Contains(topics, topic) || len(warnings) > 0 {
		t.Fatalf("%s's registration through %s stored %v with warnings %q; want %s stored and no warning", sessionID, plainA.instance, topics, warnings, topic)
	}

	tbRequireRoles(t, plainA, newerB, "at the publish")
	m := tbPublishThrough(t, newerB, serving, sessionID, topic, mark)
	serving.awaitAll(t, []mpMessage{m}, mpGracefulBound)
	tbRequireRoles(t, plainA, newerB, "at the receipt")
	if at, took := serving.first(sessionID, m.event); took {
		t.Logf("%s reached %s %s after %s (envoy_twobuild, standby) published it on %s, relayed by %s (plain, active)",
			m.event, sessionID, at.Sub(m.published).Round(time.Millisecond), newerB.instance, topic, plainA.instance)
	}
	tbRequireQuietDelivery(t, serving, []mpMessage{m})
}

type tbRoll struct {
	uri      string
	serving  *mpNATSSession
	plainA   *mpPod
	newerB   *mpPod
	aStarted time.Time
}

func tbStartRoll(t *testing.T) *tbRoll {
	t.Helper()
	plain := cmdtest.Build(t, "envoy-listener")
	newer := cmdtest.Build(t, "envoy-listener-twobuild", "envoy_twobuild")
	roll := &tbRoll{uri: mpNATS(t)}
	roll.serving = mpStartNATSSessions(t, roll.uri)
	mpJournalOf(t).readsFrom(roll.uri)
	roll.aStarted = time.Now()
	roll.plainA = mpStartPod(t, plain, roll.uri, "pod-a")
	mpWaitActive(t, roll.plainA, 30*time.Second)
	reader := tbStreamReader(t, roll.uri)
	defer reader.Close()
	if subjects := tbStreamSubjects(t, reader); slices.Contains(subjects, tbNewerSubject) {
		t.Fatalf("the stream %s carries %v before %s (envoy_twobuild) started; the row needs %s's own read without %s", bus.Stream, subjects, "pod-b", roll.plainA.instance, tbNewerSubject)
	}
	roll.newerB = mpStartPod(t, newer, roll.uri, "pod-b")
	mpWaitStandby(t, roll.newerB, 30*time.Second)
	tbRequireStreamSubject(t, reader, tbNewerSubject)
	t.Logf("%s (envoy_twobuild) is standby and the stream carries %s, %s after %s (plain) started",
		roll.newerB.instance, tbNewerSubject, time.Since(roll.aStarted).Round(time.Millisecond), roll.plainA.instance)
	return roll
}

func (r *tbRoll) requireInsideRefresh(t *testing.T, when string) {
	t.Helper()
	since := time.Since(r.aStarted)
	if since >= tbSubjectsRefresh {
		t.Fatalf("%s came %s after %s started, past its first periodic read of the stream's subjects (%s after its connect); the row measures the window before it",
			when, since.Round(time.Millisecond), r.plainA.instance, tbSubjectsRefresh)
	}
	t.Logf("%s came %s after %s started, inside its first %s, before its first periodic read of the stream's subjects",
		when, since.Round(time.Millisecond), r.plainA.instance, tbSubjectsRefresh)
}

func (r *tbRoll) publishThroughNewer(t *testing.T, sessionID, topic, mark string) mpMessage {
	t.Helper()
	return tbPublishThrough(t, r.newerB, r.serving, sessionID, topic, mark)
}

func tbPublishThrough(t *testing.T, pod *mpPod, serving *mpNATSSession, sessionID, topic, mark string) mpMessage {
	t.Helper()
	serving.route(mark)
	published := time.Now()
	body := fmt.Sprintf(`{"topic":%q,"message":%q}`, topic, "a message the newer build publishes mp-event="+mark)
	answer := pod.call(http.MethodPost, "/v1/messages/publish", body)
	if answer.status != http.StatusOK {
		t.Fatalf("publish %s through %s: status %d %s %v", body, pod.instance, answer.status, answer.body, answer.err)
	}
	m := tbRoutedMessage(t, answer.body, sessionID, published)
	mpJournalOf(t).publish(m, topic)
	return m
}

func tbRoutedMessage(t *testing.T, answer, sessionID string, published time.Time) mpMessage {
	t.Helper()
	var answered contracts.Envelope
	if err := json.Unmarshal([]byte(answer), &answered); err != nil || answered.EventID == "" {
		t.Fatalf("read the event id of the publish's answer %s: %v", answer, err)
	}
	return mpMessage{event: answered.EventID, session: sessionID, published: published}
}

// While two builds serve the machine during a roll, a session that registers through the newer
// pod B, following a topic only B's stream subject captures, receives a message on that topic
// relayed by the older pod A before A's first periodic read of the stream's subjects. B, a
// standby, serves /v1, stores the topic on the session's row and answers no warning, since its
// own subjects capture the topic. A, the active pod, runs the session's relay: it hears B's entry
// and restarts the session's consumer on the filter it builds from the row (sessionRelays.restart,
// sessionConsumerFilter).
// A hears the entry only once B's registration has answered: the row holds A's main connection,
// which carries A's watch of the session bucket, while it registers through B, and lets it go
// after, as a watch that lags B's writes does in a roll. B's registration ends on its own repair
// of the consumer from the row (confirmRegistered), which sets the filter from the row again,
// so a restart of A's landing before that repair would leave B's filter standing, and the row
// would measure B rather than A. Held for that registration alone, the connection is lost to
// neither the server nor A, which reads nothing of the stream meanwhile.
// The row waits until A pulls from that consumer, which it does only after that restart has
// written the filter, and logs the filter as the row's own client reads it; it then publishes the
// message on the topic through B, and a second message on the session's agent subject, which the
// filter always keeps, and waits for that second message: A's relay has pulled past the
// first by then. The first takes the session exactly once within mpGracefulBound of its publish,
// all inside A's refresh window (tbRoll.requireInsideRefresh), A active and B standby throughout.
//
// It catches a relay that builds the filter on the subjects its pod has read, without B's, and so
// leaves the topic out of it: a filter write keeps the consumer's position, and the server moves a
// pulling consumer past a message its filter does not match, so the message on the topic would be
// skipped and never reach the session.
func TestTwoBuildsTheOlderPodsRelayKeepsATopicTheNewerPodRegisteredInsideTheRefreshWindow(t *testing.T) {
	// Not parallel: the publish and the receipt must come inside pod-a's refresh window,
	const (
		sessionID = "ses_tb_roll_window_relay"
		topic     = "notifications.twobuild.mp-roll-window-relay"
		mark      = "evt-tb-roll-window-relay"
	)
	if bus.StreamCaptures(topic) {
		t.Fatalf("the plain build compiles a subject capturing %s; the row needs a topic only the envoy_twobuild build's subject captures", topic)
	}
	roll := tbStartRoll(t)
	publisher := mpConnectPublisher(t, roll.uri)
	release := roll.plainA.relay.cutConnection(mpReceiveConnection(roll.plainA.instance))
	topics, warnings := tbRegisterOn(t, roll.newerB, roll.serving, sessionID, topic)
	release()
	if !slices.Contains(topics, topic) || len(warnings) > 0 {
		t.Fatalf("%s's registration through %s stored %v with warnings %q; want %s stored and no warning", sessionID, roll.newerB.instance, topics, warnings, topic)
	}
	filter := tbAwaitRelayPull(t, publisher, sessionID, 15*time.Second)
	t.Logf("%s (plain, active) pulls %s's consumer, which filters on %v", roll.plainA.instance, sessionID, filter)

	tbRequireRoles(t, roll.plainA, roll.newerB, "at the publish")
	roll.requireInsideRefresh(t, "the publish")
	m := roll.publishThroughNewer(t, sessionID, topic, mark)
	next := publisher.mustPublish(t, sessionID)
	roll.serving.awaitAll(t, []mpMessage{next}, mpGracefulBound)
	roll.serving.awaitAll(t, []mpMessage{m}, max(time.Until(m.published.Add(mpGracefulBound)), 0))
	roll.requireInsideRefresh(t, "the receipt")
	tbRequireRoles(t, roll.plainA, roll.newerB, "at the receipt")
	if at, took := roll.serving.first(sessionID, m.event); took {
		t.Logf("%s reached %s %s after %s (envoy_twobuild, standby) published it on %s, relayed by %s (plain, active)",
			m.event, sessionID, at.Sub(m.published).Round(time.Millisecond), roll.newerB.instance, topic, roll.plainA.instance)
	}
	tbRequireQuietDelivery(t, roll.serving, []mpMessage{m, next})
}

// While two builds serve the machine during a roll, the older pod A, registering a session that
// follows a topic only the newer pod B's stream subject captures before A's first periodic read
// of the stream's subjects, stores the topic and answers no warning, and the session takes a
// message B publishes on it exactly once within mpGracefulBound, relayed by A. A stores every
// followed topic whatever the subjects it holds capture, and names one in a warning only once a
// read of the subjects that started after the registration asked leaves it uncaptured
// (bus.SubjectsAsk.Uncaptured); the registration comes inside A's refresh window
// (tbRoll.requireInsideRefresh), and A is active and B standby throughout.
//
// It catches a pod that leaves the topic out of the registration on the subjects it read at its
// connect, with a warning naming it, so that the session's row never holds it and no message on
// it reaches the session.
func TestTwoBuildsTheOlderPodStoresATopicTheNewerBuildAddedInsideTheRefreshWindow(t *testing.T) {
	// Not parallel: the registration and the receipt must come inside pod-a's refresh window,
	const (
		sessionID = "ses_tb_roll_window_register"
		topic     = "notifications.twobuild.mp-roll-window-register"
		mark      = "evt-tb-roll-window-register"
	)
	if bus.StreamCaptures(topic) {
		t.Fatalf("the plain build compiles a subject capturing %s; the row needs a topic only the envoy_twobuild build's subject captures", topic)
	}
	roll := tbStartRoll(t)
	roll.requireInsideRefresh(t, "the registration")
	if topics, warnings := tbRegisterOn(t, roll.plainA, roll.serving, sessionID, topic); !slices.Contains(topics, topic) || len(warnings) > 0 {
		t.Fatalf("%s's registration through %s stored %v with warnings %q; want %s stored and no warning", sessionID, roll.plainA.instance, topics, warnings, topic)
	}

	tbRequireRoles(t, roll.plainA, roll.newerB, "at the publish")
	m := roll.publishThroughNewer(t, sessionID, topic, mark)
	roll.serving.awaitAll(t, []mpMessage{m}, mpGracefulBound)
	roll.requireInsideRefresh(t, "the receipt")
	tbRequireRoles(t, roll.plainA, roll.newerB, "at the receipt")
	if at, took := roll.serving.first(sessionID, m.event); took {
		t.Logf("%s reached %s %s after %s (envoy_twobuild, standby) published it on %s, relayed by %s (plain, active)",
			m.event, sessionID, at.Sub(m.published).Round(time.Millisecond), roll.newerB.instance, topic, roll.plainA.instance)
	}
	tbRequireQuietDelivery(t, roll.serving, []mpMessage{m})
}

// While two builds serve the machine during a roll, a message published through the older pod A's
// own POST /v1/messages/publish, on a topic only the newer pod B's stream subject captures and
// before A's first periodic read of the stream's subjects, is answered 200, stored on the stream,
// and taken exactly once within mpGracefulBound of its publish by a session following the topic,
// relayed by A. A judges the topic on the subjects it holds, read at its connect, without B's, and
// refuses the publish only on a read of them that started after the publish asked
// (bus.SubjectsAsk.Uncaptured); the publish and the receipt come inside A's refresh window
// (tbRoll.requireInsideRefresh), and A is active and B standby throughout.
//
// The topic is registered through B, because nothing but the publish may ask A to read the
// subjects, and a registration through A following the topic has A read them for its warning
// (uncapturedTopics). A relay reads nothing of them (sessionRelays.restart, sessionConsumerFilter).
// So the session first registers through A following its own inbox alone, which A judges with no
// read, and A's relay starts the session's consumer on that filter and pulls. The session then
// registers through B following the topic, and B stores it on the session's row and sets the
// consumer's filter to it in place (bus.SessionConsumers.Ensure). A hears that entry change, and
// its relay, already pulling that consumer, restarts nothing (sessionRelays.apply): the row reads
// the filter with the topic, and A's pull standing on it, as its own client reads the consumer.
//
// It catches a publish route that refuses the publish 400 on the subjects A read at its connect
// (bus.Client.ReachesNoSession), so that nothing is published. The publish's own transport reads
// the subjects again too, which this row does not tell apart: the route's read has updated A's
// subjects by then (internal/bus's TestAPublishJudgesItsTransportOnAFreshReadOfTheSubjects is that
// judgement's row).
func TestTwoBuildsTheOlderPodStoresAPublishOnATopicTheNewerBuildAddedInsideTheRefreshWindow(t *testing.T) {
	// Not parallel: the publish and the receipt must come inside pod-a's refresh window,
	const (
		sessionID = "ses_tb_roll_window_publish"
		topic     = "notifications.twobuild.mp-roll-window-publish"
		mark      = "evt-tb-roll-window-publish"
	)
	if bus.StreamCaptures(topic) {
		t.Fatalf("the plain build compiles a subject capturing %s; the row needs a topic only the envoy_twobuild build's subject captures", topic)
	}
	roll := tbStartRoll(t)
	publisher := mpConnectPublisher(t, roll.uri)
	roll.plainA.registerNATS(t, roll.serving, sessionID)
	tbAwaitRelayPull(t, publisher, sessionID, 15*time.Second)
	if topics, warnings := tbRegisterOn(t, roll.newerB, roll.serving, sessionID, topic); !slices.Contains(topics, topic) || len(warnings) > 0 {
		t.Fatalf("%s's registration through %s stored %v with warnings %q; want %s stored and no warning", sessionID, roll.newerB.instance, topics, warnings, topic)
	}
	filter := tbAwaitRelayPull(t, publisher, sessionID, 15*time.Second)
	if !slices.Contains(filter, topic) {
		t.Fatalf("%s's consumer filters on %v after its registration through %s, without %s", sessionID, filter, roll.newerB.instance, topic)
	}
	t.Logf("%s (plain, active) pulls %s's consumer, which filters on %v", roll.plainA.instance, sessionID, filter)

	tbRequireRoles(t, roll.plainA, roll.newerB, "at the publish")
	roll.requireInsideRefresh(t, "the publish")
	roll.serving.route(mark)
	published := time.Now()
	body := fmt.Sprintf(`{"topic":%q,"message":%q}`, topic, "a message published through the older pod mp-event="+mark)
	answer := roll.plainA.call(http.MethodPost, "/v1/messages/publish", body)
	if answer.status != http.StatusOK {
		t.Fatalf("publish %s through %s (plain): status %d %s %v; want 200, the stream capturing %s since %s (envoy_twobuild) started",
			body, roll.plainA.instance, answer.status, answer.body, answer.err, topic, roll.newerB.instance)
	}
	m := tbRoutedMessage(t, answer.body, sessionID, published)
	mpJournalOf(t).publish(m, topic)
	seq := tbRequireStored(t, publisher, topic, answer.body)
	t.Logf("%s (plain) answered 200 and the stream stored the message on %s at sequence %d", roll.plainA.instance, topic, seq)
	roll.serving.awaitAll(t, []mpMessage{m}, mpGracefulBound)
	roll.requireInsideRefresh(t, "the receipt")
	tbRequireRoles(t, roll.plainA, roll.newerB, "at the receipt")
	if at, took := roll.serving.first(sessionID, m.event); took {
		t.Logf("%s reached %s %s after %s (plain, active) took its publish on %s and relayed it",
			m.event, sessionID, at.Sub(published).Round(time.Millisecond), roll.plainA.instance, topic)
	}
	tbRequireQuietDelivery(t, roll.serving, []mpMessage{m})
}

func tbRequireStored(t *testing.T, publisher *mpPublisher, topic, answer string) uint64 {
	t.Helper()
	var answered contracts.Envelope
	if err := json.Unmarshal([]byte(answer), &answered); err != nil {
		t.Fatalf("decode the publish's answer %s: %v", answer, err)
	}
	started := time.Now()
	var sequence uint64
	var err error
	if !testwait.Holds(5*time.Second, 50*time.Millisecond, func() bool {
		stored, getErr := publisher.client.JS().GetLastMsg(bus.Stream, topic)
		if getErr != nil {
			err = getErr
			return false
		}
		var envelope contracts.Envelope
		if decodeErr := json.Unmarshal(stored.Data, &envelope); decodeErr != nil {
			err = fmt.Errorf("decode the stream's last message on %s: %w", topic, decodeErr)
			return false
		}
		if envelope.EventID != answered.EventID {
			err = fmt.Errorf("the stream's last message on %s is event %s, not the published %s", topic, envelope.EventID, answered.EventID)
			return false
		}
		sequence = stored.Sequence
		return true
	}) {
		t.Fatalf("the stream %s holds no message of event %s on %s after a publish answered 200 and a wait of %s for its stored copy: %v",
			bus.Stream, answered.EventID, topic, time.Since(started).Round(time.Millisecond), err)
	}
	return sequence
}

func tbAwaitRelayPull(t *testing.T, publisher *mpPublisher, sessionID string, within time.Duration) []string {
	t.Helper()
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%s names no session consumer", sessionID)
	}
	var filter []string
	mpEventually(t, within, "a pull on "+sessionID+"'s consumer", func() bool {
		info, err := publisher.client.JS().ConsumerInfo(bus.Stream, name)
		if err != nil || info.NumWaiting == 0 {
			return false
		}
		filter = slices.Clone(info.Config.FilterSubjects)
		if info.Config.FilterSubject != "" {
			filter = append(filter, info.Config.FilterSubject)
		}
		slices.Sort(filter)
		return true
	})
	return filter
}

func tbStreamReader(t *testing.T, natsURL string) *bus.Client {
	t.Helper()
	client, err := bus.Connect([]string{natsURL})
	if err != nil {
		t.Fatalf("connect the stream's reader: %v", err)
	}
	return client
}

func tbStreamSubjects(t *testing.T, reader *bus.Client) []string {
	t.Helper()
	info, err := reader.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream %s: %v", bus.Stream, err)
	}
	return info.Config.Subjects
}

func tbRequireStreamSubject(t *testing.T, reader *bus.Client, subject string) {
	t.Helper()
	if subjects := tbStreamSubjects(t, reader); !slices.Contains(subjects, subject) {
		t.Fatalf("the stream %s carries %v, without %s", bus.Stream, subjects, subject)
	}
}

func tbAwaitCaptured(t *testing.T, pod *mpPod, serving *mpNATSSession, sessionID, topic string, within time.Duration) {
	t.Helper()
	var warnings []string
	if !testwait.Holds(within, time.Second, func() bool {
		_, warnings = tbRegisterOn(t, pod, serving, sessionID, topic)
		for _, warning := range warnings {
			if !strings.Contains(warning, topic) {
				t.Fatalf("%s's registration through %s warned of more than %s: %q", sessionID, pod.instance, topic, warnings)
			}
		}
		return len(warnings) == 0
	}) {
		t.Fatalf("%s still warned that no stream subject captures %s in its answer to %s's registration %s after the other build added its subject: %q", pod.instance, topic, sessionID, within, warnings)
	}
}

func tbRegisterOn(t *testing.T, pod *mpPod, serving *mpNATSSession, sessionID, topic string) (topics, warnings []string) {
	t.Helper()
	answer := pod.subscribe(t, mpNATSRegistration(t, serving, sessionID, topic))
	var registered struct {
		Topics   []string `json:"topics"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(answer.body), &registered); err != nil {
		t.Fatalf("decode %s's registration answer %s: %v", sessionID, answer.body, err)
	}
	return registered.Topics, registered.Warnings
}

func tbRequireRoles(t *testing.T, active, standby *mpPod, when string) {
	t.Helper()
	if !active.active() {
		t.Fatalf("%s %s is not the machine's active pod", when, active.instance)
	}
	if !standby.standby() {
		t.Fatalf("%s %s is not the machine's standby", when, standby.instance)
	}
}
