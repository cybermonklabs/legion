//go:build multiprocess

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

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
	tbConsumerReturn  = 5 * time.Second
)

func tbTargets() []mpTarget {
	subjects := bus.StreamSubjects()
	var targets []mpTarget
	for _, subject := range subjects {
		if bus.StreamFilterLaneOf(subject) != "" || !strings.HasPrefix(subject, bus.NotificationTopicPrefix) {
			continue
		}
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

func tbRequireEachOnce(t *testing.T, serving *mpNATSSession, messages []mpMessage) {
	t.Helper()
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
	plain := cmdtest.Build(t, "envoy-listener")

	t.Run("a build with a stream subject more", func(t *testing.T) {
		phaseStart := time.Now()
		var phases []string
		phase := func(name string) {
			now := time.Now()
			phases = append(phases, fmt.Sprintf("%s=%s", name, now.Sub(phaseStart)))
			phaseStart = now
		}
		t.Cleanup(func() {
			phase("cleanup")
			t.Logf("TAKEOVER_PHASES %v", phases)
		})
		extra := cmdtest.Build(t, "envoy-listener-twobuild", "envoy_twobuild")
		phase("binaries")
		uri := mpNATS(t)
		serving := mpStartNATSSessions(t, uri)
		phase("nats-and-sessions")
		targets := tbTargets()
		plainA := mpStartPod(t, plain, uri, "pod-a")
		mpWaitActive(t, plainA, 30*time.Second)
		phase("first-active")
		tbRegister(t, plainA, serving, targets)
		publisher := mpConnectPublisher(t, uri)
		stop := publisher.everyOn(tbEvery, targets...)
		phase("registration-and-publisher")
		tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "pod-a active", plainA.active, nil)
		phase("first-active-traffic")

		extraB := mpStartPod(t, extra, uri, "pod-b")
		mpWaitStandby(t, extraB, 30*time.Second)
		phase("second-start-and-standby")
		tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "pod-a active and pod-b standby", func() bool {
			return plainA.active() && extraB.standby()
		}, stop)
		phase("first-standby-traffic")

		stopped := tbTerminate(t, publisher, serving, plainA)
		phase("term-quiesce-and-handbacks")
		stop = publisher.everyOn(tbEvery, targets...)
		mpWaitActive(t, extraB, 60*time.Second)
		t.Logf("%s (envoy_twobuild) took over %s after %s's SIGTERM", extraB.instance, time.Since(stopped.signalled).Round(time.Millisecond), plainA.instance)
		stopped.waitExit(t)
		phase("term-takeover-and-exit")
		tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "pod-b active", extraB.active, nil)
		phase("second-active-traffic")

		plainC := mpStartPod(t, plain, uri, "pod-c")
		mpWaitStandby(t, plainC, 30*time.Second)
		phase("third-start-and-standby")
		tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "pod-b active and pod-c standby", func() bool {
			return extraB.active() && plainC.standby()
		}, stop)
		phase("second-standby-traffic")

		killed := tbKill(t, publisher, serving, extraB)
		phase("kill-quiesce-and-unbind")
		stop = publisher.everyOn(tbEvery, targets...)
		mpWaitActive(t, plainC, 30*time.Second)
		t.Logf("%s (plain) took over %s after %s's SIGKILL", plainC.instance, time.Since(killed).Round(time.Millisecond), extraB.instance)
		phase("kill-takeover")
		tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "pod-c active", plainC.active, nil)
		stop()
		phase("third-active-traffic")

		tbRequireEachOnce(t, serving, publisher.all())
		phase("final-acks-and-quiet")
	})
}

// The first roll from the released listener build to this one skips or doubles no message on any
// subject, and tells no session of a loss that did not happen. ENVOY_LISTENER_OLD_BINARY names the
// released build, a listener built from the commit production's dispatch-listener image was built
// from. Without it only the repeat rule's cases run and the rolls are skipped; CI does not set it.
//
// The old build's pod is the machine's active pod, delivering from the durable, and this build's
// pod starts beside it. A SIGTERM of the old pod hands the machine's delivery to this build. A
// message is published every tbEvery on each subject tbTargets names, each to a session of its own,
// which the old pod registered, publishing paused across the SIGTERM (tbTerminate): each session
// takes each of its messages exactly once (tbRequireEachOnce).
//
// The row judges the old build by whether its active pod holds the machine's delivery lease
// (tbHoldsLease). For a build that does, this build's pod is a plain standby, its /healthz 200 with
// role "standby" and no receive. The roll then also goes back: a pod of the old build stands by and
// takes over at this build's SIGTERM. Two more sessions stop before the roll, one to return after it
// and again after the way back, the other only then, and each takes what was published meanwhile
// exactly once.
//
// For such a build the case "expired mail" (tbExpiredMail) is the roll and its way back while mail
// that nobody read comes to its end, with the traffic going on across each SIGTERM. A real loss is
// told, by whichever build recorded it and whichever is active then, and nothing else is. Its times
// are real, but the stream holds a message for tbMailLives instead of 72 hours; the expiry walk
// records a message at two thirds of that. A listener sets the stream's age back at its start, so
// these pods run with ENVOY_STREAMS_OPERATOR_MADE=1, which production does not set, on the stores
// that a pod of the old build made without it. The case takes about 30 minutes.
//
// A build from before the lease holds the durable by its push binding alone, so this build's pod
// waits on that binding, its receive receiveAwaitingBinding's text. The case "released link drop"
// is about that wait from its first step to its last, so it runs for such a build only.
//
// The row waits for this build's pod to stand by in that way or to be active, and fails there,
// before the SIGTERM, when the pod is active instead: it did not wait out the old build's delivery.
// That check, not a count, fails such a build: every session here is on consumer delivery
// (tbRegister), whose messages the durable's handler, in this build and in the old build, leaves
// to the relay of the session's consumer (delivery.go: agentSubjectDelivery's
// session.AgentHasRecord and fanoutDelivery's relayed), and two pods' relays pulling one session
// consumer split its messages rather than copy them, so a build that subscribed beside the binding
// doubles no message here. tbRequireEachOnce catches any message missing or doubled.
func TestTwoBuildsTheFirstRollFromTheReleasedBuildSkipsOrDoublesNoMessage(t *testing.T) {
	t.Run("repeat rule", tbRepeatRule)
	old := os.Getenv("ENVOY_LISTENER_OLD_BINARY")
	if old == "" {
		t.Skip("ENVOY_LISTENER_OLD_BINARY names no listener built from the commit production's dispatch-listener image was built from")
	}
	plain := cmdtest.Build(t, "envoy-listener")
	leased := false
	t.Run("first roll", func(t *testing.T) {
		uri := mpNATS(t)
		serving := mpStartNATSSessions(t, uri)
		targets := tbTargets()
		oldA := mpStartPod(t, old, uri, "pod-old")
		mpWaitActive(t, oldA, 30*time.Second)
		tbRegister(t, oldA, serving, targets)
		publisher := mpConnectPublisher(t, uri)
		stop := publisher.everyOn(tbEvery, targets...)
		tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "pod-old active", oldA.active, nil)

		leased = tbHoldsLease(t, publisher, oldA)
		mail := mpConnectPublisher(t, uri)
		mail.mark = "own-"
		returns, stays := tbHostOf(serving, "returns"), tbHostOf(serving, "stays-away")
		how, receive := "standing by", ""
		if leased {
			for _, host := range []*tbHost{returns, stays} {
				host.register(t, oldA)
				host.take(t, mail)
				host.stop(t, mail, oldA)
				host.mail(t, mail, 3)
			}
		} else {
			how, receive = "waiting on its durable binding", receiveAwaitingBinding.String()
		}

		newB := mpStartPod(t, plain, uri, "pod-new")
		var code int
		var health listenerwire.Health
		waiting := false
		standsBy := func() bool {
			code, health = newB.health()
			return code == http.StatusOK && health.Role == listenerwire.RoleStandby && health.Receive == receive
		}
		mpEventually(t, 30*time.Second, newB.instance+" to be "+how+" beside "+oldA.instance+", or to be active", func() bool {
			waiting = standsBy()
			return waiting || (code == http.StatusOK && health.Role == listenerwire.RoleActive)
		})
		t.Logf("%s with %s running, which holds a delivery lease: %v: /healthz %d, status %v, role %v, receive %v",
			newB.instance, oldA.instance, leased, code, health.Status, health.Role, health.Receive)
		if !waiting {
			t.Fatalf("%s answered /healthz %d, status %v, role %v, receive %v with %s running; want 200, role standby, receive %q: it did not wait for the old build's delivery to end",
				newB.instance, code, health.Status, health.Role, health.Receive, oldA.instance, receive)
		}
		tbObserveTraffic(t, publisher, serving, targets, 5*time.Second, "pod-old active and pod-new "+how, func() bool {
			return oldA.active() && standsBy()
		}, nil)
		tbHandOver(t, publisher, serving, targets, oldA, newB)

		if leased {
			tbRegister(t, newB, serving, targets)
			returns.register(t, newB)
			serving.awaitAll(t, returns.sent, 30*time.Second)
			returns.take(t, mail)
			returns.stop(t, mail, newB)
			returns.mail(t, mail, 3)
			stays.mail(t, mail, 3)

			oldC := mpStartPod(t, old, uri, "pod-old-again")
			mpWaitStandby(t, oldC, 30*time.Second)
			tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "pod-new active and pod-old-again standing by", func() bool {
				return newB.active() && oldC.standby()
			}, nil)
			tbHandOver(t, publisher, serving, targets, newB, oldC)
			tbRegister(t, oldC, serving, targets)
			for _, host := range []*tbHost{returns, stays} {
				host.register(t, oldC)
				serving.awaitAll(t, host.sent, 30*time.Second)
				host.take(t, mail)
			}
		}
		stop()

		messages := slices.Concat(publisher.all(), mail.all())
		tbRequireEachOnce(t, serving, messages)
		for _, sessionID := range mpSessionsOf(messages) {
			if heard := serving.gapsHeard(sessionID); len(heard) != 0 {
				t.Errorf("%s was told of a loss with nothing lost: %v", sessionID, heard)
			}
		}
		if leased && !t.Failed() {
			tbSay(t, "1", "traffic on %d subjects, both ways: %d messages, each taken once", len(targets), len(publisher.all()))
			for _, host := range []*tbHost{returns, stays} {
				tbSay(t, "3", "%s: %d messages, those stored while it was stopped among them, each taken once", host.target.session, len(host.sent))
			}
			tbSay(t, "2", "both ways with nothing lost: no session of %d was told of a loss", len(mpSessionsOf(messages)))
		}
	})
	t.Run("expired mail", func(t *testing.T) {
		if !leased {
			t.Skip("the old build holds no delivery lease")
		}
		tbExpiredMail(t, old, plain)
	})
	t.Run("released link drop", func(t *testing.T) {
		if leased {
			t.Skip("the old build holds a delivery lease, so no pod waits on its binding of the durable")
		}
		tbReleasedLinkDrop(t, old, plain)
	})
}

func tbHandOver(t *testing.T, publisher *mpPublisher, serving *mpNATSSession, targets []mpTarget, from, to *mpPod) {
	t.Helper()
	stopped := tbTerminate(t, publisher, serving, from)
	left := 60*time.Second - time.Since(stopped.signalled)
	if left <= 0 {
		t.Fatalf("%s did not take over within 60 s of %s's SIGTERM: the wait for its hand-back lines or its exit took them all", to.instance, from.instance)
	}
	mpWaitActive(t, to, left)
	tbSay(t, "5", "%s took over %s after %s's SIGTERM, which came between messages", to.instance, time.Since(stopped.signalled).Round(time.Millisecond), from.instance)
	stopped.waitExit(t)
	tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, to.instance+" active", to.active, nil)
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
	// Not parallel: the session must take the message within mpGracefulBound (10 s) of its publish.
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
	// Not parallel: the publish and the receipt must come inside pod-a's refresh window.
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
	// Not parallel: the registration and the receipt must come inside pod-a's refresh window.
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
	// Not parallel: the publish and the receipt must come inside pod-a's refresh window.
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

type tbReleasedRead struct {
	mu     sync.Mutex
	stored map[string]uint64
	writes []tbReleasedWrite
	asks   []tbReleasedAsk
}

type tbReleasedWrite struct {
	at     time.Time
	from   string
	config natsgo.ConsumerConfig
}

type tbReleasedAsk struct {
	at   time.Time
	from string
}

func tbGoneConsumers(t *testing.T, publisher *mpPublisher, targets []mpTarget) []mpTarget {
	t.Helper()
	var gone []mpTarget
	testwait.Holds(tbConsumerReturn, 100*time.Millisecond, func() bool {
		gone = gone[:0]
		for _, target := range targets {
			name, ok := bus.SessionConsumerName(target.session)
			if !ok {
				t.Fatalf("%s names no session consumer", target.session)
			}
			switch _, err := publisher.client.JS().ConsumerInfo(bus.Stream, name); {
			case errors.Is(err, natsgo.ErrConsumerNotFound):
				gone = append(gone, target)
			case err != nil:
				t.Fatalf("read the consumer of %s: %v", target.session, err)
			}
		}
		return len(gone) == 0
	})
	return gone
}

func tbHeartbeat(t *testing.T, serving *mpNATSSession, pod *mpPod, target mpTarget) {
	t.Helper()
	resume, known := serving.resumePoint(target.session)
	if !known {
		t.Fatalf("%s answered no message before its heartbeat, so it has no resume point", target.session)
	}
	var topics []string
	if target != mpInbox(target.session) {
		topics = []string{target.topic}
	}
	pod.subscribe(t, mpNATSRegistrationFrom(t, &resume, target.session, topics...))
}

func tbReleasedLinkDrop(t *testing.T, old, plain string) {
	t.Helper()
	file, err := os.Open(old)
	if err != nil {
		t.Fatalf("open ENVOY_LISTENER_OLD_BINARY %q: %v", old, err)
	}
	digest := sha256.New()
	_, hashErr := io.Copy(digest, file)
	closeErr := file.Close()
	if hashErr != nil || closeErr != nil {
		t.Fatalf("hash ENVOY_LISTENER_OLD_BINARY %q: read %v, close %v", old, hashErr, closeErr)
	}
	oldInfo, err := os.Stat(old)
	if err != nil {
		t.Fatal(err)
	}
	uri := mpNATS(t)
	serving := mpStartNATSSessions(t, uri)
	connections := mpStartConnectionRelay(t, mpServerURL(t, uri))
	oldA := mpStartPodAt(t, old, uri, connections.url, "pod-old")
	running, err := os.Stat(fmt.Sprintf("/proc/%d/exe", oldA.Cmd.Process.Pid))
	if err != nil || !os.SameFile(oldInfo, running) {
		t.Fatalf("pid %d does not execute ENVOY_LISTENER_OLD_BINARY %q: %v", oldA.Cmd.Process.Pid, old, err)
	}
	t.Logf("released listener: executable %s, sha256 %x, pid %d, argv %q; the test passes no build or linker flags to it",
		old, digest.Sum(nil), oldA.Cmd.Process.Pid, oldA.Cmd.Args)
	mpWaitActive(t, oldA, 30*time.Second)
	targets := tbTargets()
	tbRegister(t, oldA, serving, targets)
	publisher := mpConnectPublisher(t, uri)
	before, err := durableInfo(t.Context(), publisher.client, publisher.consumer)
	if err != nil || before == nil || !before.PushBound {
		t.Fatalf("read the released build's bound durable: %v, %v", before, err)
	}
	oldFilter := slices.Clone(before.Config.FilterSubjects)
	if before.Config.FilterSubject != "" {
		oldFilter = append(oldFilter, before.Config.FilterSubject)
	}
	slices.Sort(oldFilter)
	current := bus.StreamSubjects()
	t.Logf("released listener's durable filters %v; this build's stream subjects %v; deployed stream subjects %v",
		oldFilter, current, tbStreamSubjects(t, publisher.client))
	foreign := slices.ContainsFunc(oldFilter, func(subject string) bool { return !slices.Contains(current, subject) })
	if len(oldFilter) == 0 || foreign || before.Config.AckWait != time.Minute {
		t.Fatalf("released listener has filters %v and ack wait %s; want some of this build's subjects %v and no other, and its unmodified 60s ack wait",
			oldFilter, before.Config.AckWait, current)
	}
	read := tbWatchReleased(t, publisher)
	acks := watchAcks(t, uri)
	stop := publisher.everyOn(tbEvery, targets...)
	tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "released pod active before the drop", oldA.active, nil)
	newB := mpStartPod(t, plain, uri, "pod-new")
	awaiting := func() bool {
		code, health := newB.health()
		return code == http.StatusOK && health.Role == listenerwire.RoleStandby && health.Receive == receiveAwaitingBinding.String()
	}
	mpEventually(t, 30*time.Second, "the new pod to wait on the released build's binding", awaiting)
	tbObserveTraffic(t, publisher, serving, targets, 3*time.Second, "new pod waiting on the released build's binding", awaiting, nil)
	oldNames := connections.connectionNames()
	mainName, sessionName := "", ""
	for _, name := range oldNames {
		if name == "envoy" || strings.HasPrefix(name, "envoy legion@") || name == mpReceiveConnection(oldA.instance) ||
			strings.HasPrefix(name, mpReceiveConnection(oldA.instance)+" legion@") {
			mainName = name
		}
		if name == mpSessionConsumerConnection || strings.HasPrefix(name, mpSessionConsumerConnection+" legion@") {
			sessionName = name
		}
	}
	if mainName == "" || sessionName == "" {
		t.Fatalf("cannot identify the released pod's receive and session links in %v", oldNames)
	}
	var heal func()
	cut := publisher.quiesce(t, serving, func() {
		heal = connections.cutConnections(t, mainName, sessionName)
	})
	mpWaitActive(t, newB, 30*time.Second)
	info, err := durableInfo(t.Context(), publisher.client, publisher.consumer)
	if err != nil || info == nil || info.Config.DeliverSubject == before.Config.DeliverSubject || !info.PushBound {
		t.Fatalf("after the released links dropped, the durable did not move off %q onto the new pod: %v, %v",
			before.Config.DeliverSubject, info, err)
	}
	subject := info.Config.DeliverSubject
	serving.awaitAll(t, publisher.since(cut), 30*time.Second)
	logged := oldA.Output.Len()
	restored := time.Now()
	heal()
	t.Logf("restored released receive %q and session %q links %s after the cut; new durable subject %q",
		mainName, sessionName, restored.Sub(cut).Round(time.Millisecond), subject)
	keeps := func() bool {
		info, err := durableInfo(t.Context(), publisher.client, publisher.consumer)
		return err == nil && info != nil && info.PushBound && info.Config.DeliverSubject == subject && newB.active()
	}
	mpEventually(t, 30*time.Second, "the released pod to stop relaying", func() bool {
		if !keeps() {
			t.Fatalf("the new build lost the durable %s after the released links came back", time.Since(restored).Round(time.Millisecond))
		}
		return !tbRelayedAt(oldA.Output.String(), time.Now())
	})
	stoppedRelaying := time.Since(restored).Round(time.Millisecond)
	gone := tbGoneConsumers(t, publisher, targets)
	for _, target := range gone {
		tbHeartbeat(t, serving, newB, target)
	}
	t.Logf("the released pod stopped relaying %s after restoration: %d of %d sessions still had a consumer and registered no more; %d had none and registered again, as a heartbeat does: %v",
		stoppedRelaying, len(targets)-len(gone), len(targets), len(gone), gone)
	tbObserveTraffic(t, publisher, serving, targets, time.Until(restored.Add(65*time.Second)), "new build keeping the durable through the released monitor's retries", keeps, nil)
	publisher.awaitPublishedThrough(t, restored.Add(65*time.Second))
	monitor := oldA.Output.String()[logged:]
	probes := linesWith(monitor, "self-health probe failed", "not bound to this listener's subscription")
	rebuilds := linesWith(monitor, "self-health rebuild failed")
	if probes < 2 || rebuilds < 2 {
		t.Fatalf("the released listener logged %d unbound monitor probes and %d failed rebuilds in %s after restoration; want at least two actual monitor rounds:\n%s",
			probes, rebuilds, time.Since(restored).Round(time.Millisecond), monitor)
	}
	read.mu.Lock()
	writes := slices.Clone(read.writes)
	read.mu.Unlock()
	oldWrites := 0
	for _, write := range writes {
		filter := slices.Clone(write.config.FilterSubjects)
		slices.Sort(filter)
		if !write.at.Before(restored) && write.config.FilterSubject == before.Config.FilterSubject &&
			slices.Equal(filter, oldFilter) && write.config.AckWait == time.Minute {
			oldWrites++
			t.Logf("released monitor wrote its policy %s after restoration: subject %q, filters %v, ack wait %s",
				write.at.Sub(restored).Round(time.Millisecond), write.config.DeliverSubject, filter, write.config.AckWait)
		}
	}
	if oldWrites == 0 {
		t.Fatal("the released monitor made no observed write of its own filters after restoration; the row did not exercise its policy retry")
	}
	t.Logf("released monitor: %d unbound probes, %d failed rebuilds, %d writes of its 60s policy in the first 65s", probes, rebuilds, oldWrites)
	mpEventually(t, 60*time.Second, "the released monitor to end its old pod", func() bool {
		select {
		case <-oldA.Exited:
			return true
		default:
			return false
		}
	})
	if linesWith(oldA.Output.String()[logged:], "self-health terminal failure threshold exceeded; terminating for restart") == 0 {
		t.Fatal("the released listener exited without its monitor's terminal failure threshold")
	}
	retryStarted := time.Now()
	retry := mpStartPodAt(t, old, uri, connections.url, "pod-old-retry")
	running, err = os.Stat(fmt.Sprintf("/proc/%d/exe", retry.Cmd.Process.Pid))
	if err != nil || !os.SameFile(oldInfo, running) {
		t.Fatalf("restarted pid %d does not execute the same released binary: %v", retry.Cmd.Process.Pid, err)
	}
	mpEventually(t, 30*time.Second, "the restarted released binary to retry its binding every 2s", func() bool {
		return len(linesIn(retry.Output.String(), "subscribe failed, retrying", map[string]any{"retry_in": "2s"})) != 0
	})
	tbObserveTraffic(t, publisher, serving, targets, 6*time.Second, "new build keeping the durable while the released binary retries its startup bind", keeps, nil)
	read.mu.Lock()
	asks := slices.Clone(read.asks)
	read.mu.Unlock()
	askedBefore := map[string]bool{}
	retryConnection := ""
	var tries []time.Time
	for _, ask := range asks {
		if ask.at.Before(retryStarted) {
			askedBefore[ask.from] = true
			continue
		}
		if retryConnection == "" && !askedBefore[ask.from] {
			retryConnection = ask.from
		}
		if ask.from != retryConnection {
			continue
		}
		if len(tries) == 0 || ask.at.Sub(tries[len(tries)-1]) >= time.Second {
			tries = append(tries, ask.at)
		}
	}
	if len(tries) < 3 {
		t.Fatalf("restarted released listener made %d observed bind tries; want at least three real tries after its 2s retry line", len(tries))
	}
	t.Logf("restarted released listener made %d bind tries, first gaps %s and %s, on request inbox %q",
		len(tries), tries[1].Sub(tries[0]).Round(time.Millisecond), tries[2].Sub(tries[1]).Round(time.Millisecond), retryConnection)
	stop()
	messages := publisher.all()
	serving.awaitAll(t, messages, 30*time.Second)
	mpEventually(t, 2*time.Second, "every published message to have an observed durable answer after the handler finishes", func() bool {
		for _, message := range messages {
			read.mu.Lock()
			sequence := read.stored[message.event]
			read.mu.Unlock()
			answers := acks.of(publisher.consumer, sequence)
			if len(answers) == 0 {
				return false
			}
		}
		return true
	})
	pending := 0
	for _, message := range messages {
		read.mu.Lock()
		sequence := read.stored[message.event]
		read.mu.Unlock()
		answers := acks.of(publisher.consumer, sequence)
		if slices.ContainsFunc(answers, func(answer ackRecord) bool { return answer.acknowledged() }) {
			continue
		}
		var last ackRecord
		if len(answers) > 0 {
			last = answers[len(answers)-1]
		}
		stored, err := publisher.client.JS().GetMsg(bus.Stream, sequence, natsgo.Context(t.Context()))
		if err != nil {
			t.Fatalf("read pending stream sequence %d for %s: %v", sequence, message.event, err)
		}
		t.Logf("pending durable message: sequence %d, subject %q, last answer %s", sequence, stored.Subject, last)
		if !strings.HasPrefix(stored.Subject, contracts.AgentTopicPrefix) || !last.waited(consumerCopyHold) {
			t.Fatalf("pending stream sequence %d on %q has last answer %s, want an agent message sent back for %s", sequence, stored.Subject, last, consumerCopyHold)
		}
		pending++
	}
	t.Logf("released policy drain starts with %d agent messages sent back for %s", pending, consumerCopyHold)
	sessions := mpSessionsOf(messages)
	mpEventually(t, 75*time.Second, "the durable and session acknowledgements to settle after the released policy extended a delayed return", func() bool {
		if publisher.ackPending() != 0 {
			return false
		}
		for _, sessionID := range sessions {
			if publisher.sessionAckPending(sessionID) != 0 {
				return false
			}
		}
		return true
	})
	tbRequireReleasedAcks(t, publisher, read, acks, messages)
	tbRequireReleasedSessions(t, serving, messages, tbRepeatFacts{
		restored: restored,
		bothRelay: func(at time.Time) bool {
			return tbRelayedAt(oldA.Output.String(), at) && tbRelayedAt(newB.Output.String(), at)
		},
		answers: func(session, event string) []ackRecord {
			consumer, ok := bus.SessionConsumerName(session)
			if !ok {
				t.Fatalf("%s names no session consumer", session)
			}
			read.mu.Lock()
			sequence := read.stored[event]
			read.mu.Unlock()
			return acks.of(consumer, sequence)
		},
	})
	t.Logf("the new pod's relays found no consumer %d times and paused for that %d times",
		linesWith(newB.Output.String(), relayFoundNoConsumer), linesWith(newB.Output.String(), relayPausedWithNoConsumer))
	t.Logf("released link-drop proof: %d messages, durable %q stayed on %q for %s after restoration",
		len(messages), publisher.consumer, subject, time.Since(restored).Round(time.Millisecond))
}

func tbWatchReleased(t *testing.T, publisher *mpPublisher) *tbReleasedRead {
	t.Helper()
	read := &tbReleasedRead{stored: map[string]uint64{}}
	stream, err := publisher.client.JS().Subscribe(">", func(msg *natsgo.Msg) {
		meta, err := msg.Metadata()
		var item contracts.Envelope
		if err != nil || json.Unmarshal(msg.Data, &item) != nil {
			return
		}
		read.mu.Lock()
		read.stored[item.EventID] = meta.Sequence.Stream
		read.mu.Unlock()
	}, natsgo.BindStream(bus.Stream), natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("read the row's stored messages: %v", err)
	}
	t.Cleanup(func() { _ = stream.Unsubscribe() })
	writes, err := publisher.client.Conn.Subscribe("$JS.API.CONSUMER.>", func(msg *natsgo.Msg) {
		consumer := bus.Stream + "." + publisher.consumer
		prefix := "$JS.API.CONSUMER.CREATE." + consumer
		write := msg.Subject == prefix || strings.HasPrefix(msg.Subject, prefix+".") ||
			msg.Subject == "$JS.API.CONSUMER.DURABLE.CREATE."+consumer
		if !write && msg.Subject != "$JS.API.CONSUMER.INFO."+consumer {
			return
		}
		ask := tbReleasedAsk{at: time.Now(), from: msg.Reply[:max(0, strings.LastIndex(msg.Reply, "."))]}
		read.mu.Lock()
		defer read.mu.Unlock()
		read.asks = append(read.asks, ask)
		if write {
			var request struct {
				Config natsgo.ConsumerConfig `json:"config"`
			}
			if json.Unmarshal(msg.Data, &request) == nil {
				read.writes = append(read.writes, tbReleasedWrite{at: ask.at, from: ask.from, config: request.Config})
			}
		}
	})
	if err != nil {
		t.Fatalf("watch the released listener's policy writes: %v", err)
	}
	t.Cleanup(func() { _ = writes.Unsubscribe() })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := publisher.client.Conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the row's passive readers: %v", err)
	}
	return read
}

func tbRequireReleasedAcks(t *testing.T, publisher *mpPublisher, read *tbReleasedRead, acks *ackWatch, messages []mpMessage) {
	t.Helper()
	mpEventually(t, 30*time.Second, "every published message to be observed stored and acknowledged on the machine durable", func() bool {
		read.mu.Lock()
		defer read.mu.Unlock()
		for _, message := range messages {
			sequence := read.stored[message.event]
			if sequence == 0 || !slices.ContainsFunc(acks.of(publisher.consumer, sequence), func(ack ackRecord) bool { return ack.acknowledged() }) {
				return false
			}
		}
		return true
	})
	if testwait.Holds(mpQuiet, 100*time.Millisecond, func() bool {
		read.mu.Lock()
		defer read.mu.Unlock()
		for _, message := range messages {
			final := 0
			for _, ack := range acks.of(publisher.consumer, read.stored[message.event]) {
				if ack.acknowledged() {
					final++
				}
			}
			if final != 1 {
				t.Errorf("%s has %d final acknowledgements on the machine durable; want exactly one", message.event, final)
				return true
			}
		}
		return false
	}) {
		t.Fatal("a durable message did not have exactly one final acknowledgement")
	}
}

const tbRepeatWithin = 30 * time.Second

type tbRepeatFacts struct {
	restored  time.Time
	bothRelay func(at time.Time) bool
	answers   func(session, event string) []ackRecord
}

func (f tbRepeatFacts) permits(first, second mpReceipt, oldRelay string) (overlap, handedBack bool) {
	within := func(at time.Time) bool { return !at.Before(f.restored) && !at.After(f.restored.Add(tbRepeatWithin)) }
	if !within(second.at) {
		return false, false
	}
	if f.bothRelay(second.at) {
		return true, false
	}
	return false, within(first.at) && first.relay == oldRelay && tbHandedBackUnconfirmed(f.answers(first.session, first.event))
}

func tbHandedBackUnconfirmed(answers []ackRecord) bool {
	returned, confirmed := false, 0
	for _, answer := range answers {
		if answer.acknowledged() {
			confirmed++
		} else if confirmed == 0 && answer.answer == string(natsserver.AckNak) {
			returned = true
		}
	}
	return returned && confirmed == 1
}

func tbJudgeSessions(messages []mpMessage, receipts []mpReceipt, facts tbRepeatFacts) (repeats, faults []string) {
	publishedTo := map[string]string{}
	for _, message := range messages {
		publishedTo[message.event] = message.session
	}
	oldRelay := map[string]string{}
	copies := map[string][]mpReceipt{}
	arrived := map[string][]string{}
	for _, receipt := range receipts {
		if receipt.answer != mpFrameTaken {
			continue
		}
		if to := publishedTo[receipt.event]; to != receipt.session {
			faults = append(faults, fmt.Sprintf("%s reached %s, and was published to %q", receipt.event, receipt.session, to))
			continue
		}
		if _, known := oldRelay[receipt.session]; !known {
			oldRelay[receipt.session] = receipt.relay
		}
		earlier := copies[receipt.event]
		copies[receipt.event] = append(earlier, receipt)
		if len(earlier) == 0 {
			arrived[receipt.session] = append(arrived[receipt.session], receipt.event)
			continue
		}
		overlap, handedBack := facts.permits(earlier[0], receipt, oldRelay[receipt.session])
		repeat := fmt.Sprintf("%s to %s, copy %d, relay %q, %s after restoration, permitted overlap %t, handed back by the old relay %t",
			receipt.event, receipt.session, len(earlier)+1, receipt.relay, receipt.at.Sub(facts.restored).Round(time.Millisecond), overlap, handedBack)
		repeats = append(repeats, repeat)
		if len(earlier) > 1 || (!overlap && !handedBack) {
			faults = append(faults, fmt.Sprintf("session repeat not permitted: %s; one same-id repeat is, within %s of the restored link, if both relays run or the old relay gave that message back unconfirmed",
				repeat, tbRepeatWithin))
		}
	}
	sent := map[string][]string{}
	for _, message := range messages {
		if len(copies[message.event]) == 0 {
			faults = append(faults, fmt.Sprintf("%s never reached %s", message.event, message.session))
			continue
		}
		sent[message.session] = append(sent[message.session], message.event)
	}
	for _, session := range slices.Sorted(maps.Keys(sent)) {
		for index, event := range sent[session] {
			if got := arrived[session][index]; got != event {
				faults = append(faults, fmt.Sprintf("%s took %s before %s, out of the publish order", session, got, event))
				break
			}
		}
	}
	return repeats, faults
}

func tbRequireReleasedSessions(t *testing.T, serving *mpNATSSession, messages []mpMessage, facts tbRepeatFacts) {
	t.Helper()
	serving.requireKnown(t, messages)
	journal := mpJournalOf(t)
	journal.mu.Lock()
	receipts := slices.Clone(journal.receipts)
	journal.mu.Unlock()
	repeats, faults := tbJudgeSessions(messages, receipts, facts)
	for _, repeat := range repeats {
		t.Logf("session repeat: %s", repeat)
	}
	for _, fault := range faults {
		t.Error(fault)
	}
	t.Logf("%d session messages, %d same-id overlap repeats", len(messages), len(repeats))
}

func tbRepeatRule(t *testing.T) {
	const session, oldRelay, newRelay = "ses_tb_ghostwispr", "_INBOX.old", "_INBOX.new"
	const oldStops, resumes = 7771 * time.Millisecond, 10395 * time.Millisecond
	restored := time.Now()
	messages := []mpMessage{{event: "first", session: session}, {event: "in hand", session: session}, {event: "last", session: session}}
	took := func(event, relay string, after time.Duration) mpReceipt {
		return mpReceipt{session: session, event: event, at: restored.Add(after), answer: mpFrameTaken, relay: relay}
	}
	first := took("first", oldRelay, -10*time.Second)
	inHand := took("in hand", oldRelay, oldStops-5*time.Millisecond)
	again := took("in hand", newRelay, resumes)
	last := took("last", newRelay, resumes)
	confirmed := ackRecord{answer: string(natsserver.AckAck)}
	returned := ackRecord{answer: string(natsserver.AckNak)}
	handedBack := []ackRecord{returned, confirmed}
	for _, row := range []struct {
		name     string
		receipts []mpReceipt
		answers  []ackRecord
		oldRuns  time.Duration
		fault    string
	}{
		{name: "each message once", receipts: []mpReceipt{first, inHand, last}, answers: []ackRecord{confirmed}},
		{name: "a repeat while both relays run", receipts: []mpReceipt{first, inHand, again, last}, answers: []ackRecord{confirmed, confirmed}, oldRuns: resumes},
		{name: "a repeat of what the old relay gave back as it stopped", receipts: []mpReceipt{first, inHand, again, last}, answers: handedBack},
		{name: "a third copy", receipts: []mpReceipt{first, inHand, again, took("in hand", newRelay, resumes+time.Second), last}, answers: handedBack, fault: "copy 3"},
		{name: "a repeat too late, given back", receipts: []mpReceipt{first, inHand, last, took("in hand", newRelay, tbRepeatWithin+time.Millisecond)}, answers: handedBack, fault: "copy 2"},
		{name: "a repeat too late, both relays running", receipts: []mpReceipt{first, inHand, last, took("in hand", newRelay, tbRepeatWithin+time.Millisecond)}, oldRuns: time.Minute, fault: "copy 2"},
		{name: "a repeat of what the old relay confirmed", receipts: []mpReceipt{first, inHand, again, last}, answers: []ackRecord{confirmed, confirmed}, fault: "copy 2"},
		{name: "a repeat of what the old relay gave back and then confirmed", receipts: []mpReceipt{first, inHand, again, last}, answers: []ackRecord{returned, confirmed, confirmed}, fault: "copy 2"},
		{name: "a repeat of what the old relay confirmed and then gave back", receipts: []mpReceipt{first, inHand, again, last}, answers: []ackRecord{confirmed, returned}, fault: "copy 2"},
		{name: "a repeat of what the old relay left unanswered", receipts: []mpReceipt{first, inHand, again, last}, answers: []ackRecord{confirmed}, fault: "copy 2"},
		{name: "a repeat of what only the new relay delivered", receipts: []mpReceipt{first, took("in hand", newRelay, oldStops), again, last}, answers: handedBack, fault: "copy 2"},
		{name: "a repeat of what arrived before the link returned", receipts: []mpReceipt{first, took("in hand", oldRelay, -time.Second), again, last}, answers: handedBack, fault: "copy 2"},
		{name: "a message that never arrives", receipts: []mpReceipt{first, last}, fault: "in hand never reached"},
		{name: "a message that reaches another session too", receipts: []mpReceipt{first, inHand, {session: "ses_tb_slack", event: "in hand", at: inHand.at, answer: mpFrameTaken, relay: oldRelay}, last}, answers: []ackRecord{confirmed}, fault: "in hand reached ses_tb_slack"},
		{name: "first arrivals out of order", receipts: []mpReceipt{first, last, inHand}, answers: []ackRecord{confirmed}, fault: "last before in hand, out of the publish order"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, faults := tbJudgeSessions(messages, row.receipts, tbRepeatFacts{
				restored:  restored,
				bothRelay: func(at time.Time) bool { return at.Sub(restored) <= max(oldStops, row.oldRuns) },
				answers:   func(string, string) []ackRecord { return row.answers },
			})
			if row.fault == "" && len(faults) != 0 {
				t.Errorf("faults %q, want none", faults)
			}
			if row.fault != "" && (len(faults) != 1 || !strings.Contains(faults[0], row.fault)) {
				t.Errorf("faults %q, want one that names %q", faults, row.fault)
			}
		})
	}
}

func tbRelayedAt(output string, at time.Time) bool {
	active := false
	for line := range strings.SplitSeq(output, "\n") {
		var record struct {
			Msg      string    `json:"msg"`
			At       time.Time `json:"ts"`
			Relaying bool      `json:"relaying"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && !record.At.After(at) && strings.HasPrefix(record.Msg, "session relays follow") {
			active = record.Relaying
		}
	}
	return active
}
