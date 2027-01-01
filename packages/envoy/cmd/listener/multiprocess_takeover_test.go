//go:build multiprocess

package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

var standbyWatch = flag.Duration("standbywatch", 0, "keep a production listener in standby for this duration before takeover (0 disables)")

// One pod's link freezes until its lease lapses, and then the pod's ends of its connections are gone,
// as behind a gateway that lost its table. The server still holds its ends, with the pull requests of
// the relays on them. The relays of the pod's next term must not leave an idle session's next message
// to such a request, which would bring it back only once the consumer's ack wait has passed.
func TestOnePodDeliversInTimeAfterALostLink(t *testing.T) {
	uri := mpNATS(t)
	link := testnats.StartProxy(t, mpServerURL(t, uri))
	pod := mpStartPodAt(t, cmdtest.Build(t, "envoy-listener"), uri, link.URL(), "pod-a")
	mpWaitActive(t, pod, 30*time.Second)
	serving := mpStartNATSSessions(t, uri)
	publisher := mpConnectPublisher(t, uri)
	var sessions []string
	for i := range 5 {
		sessions = append(sessions, fmt.Sprintf("ses_mp_lost_link_%d", i))
		pod.registerNATS(t, serving, sessions[i])
		publisher.mustPublish(t, sessions[i])
	}
	pulled := func() (sessions map[string]int) {
		sessions = map[string]int{}
		for _, pull := range link.Traffic().PullRequests {
			sessions[pull.Subject] = pull.Conn
		}
		return sessions
	}

	publisher.quiesce(t, serving, link.Freeze)
	before := pulled()
	mpEventually(t, 30*time.Second, "the frozen pod's term to end", func() bool {
		return lineWith(pod.Output.String(), "session relays follow the receive-term election", `"relaying":false`) != ""
	})
	link.ForgetClients()
	link.Restore()
	mpEventually(t, 30*time.Second, "the relays of the pod's next term to pull on a new connection", func() bool {
		after := pulled()
		for subject, conn := range before {
			if after[subject] == conn {
				return false
			}
		}
		return len(before) == len(sessions)
	})

	var messages []mpMessage
	for _, sessionID := range sessions {
		messages = append(messages, publisher.mustPublish(t, sessionID))
	}
	serving.awaitAll(t, messages, mpHardBound)
}

var (
	mpShortDrops     atomic.Uint32
	mpFirstShortDrop = rand.Float64()
)

// mpNextDropMoment is how long after a renewal of the lease the next short drop begins. The moments
// of one process's runs spread evenly over the renewal interval, from a random first one.
func mpNextDropMoment() time.Duration {
	const goldenRatio = 0.6180339887498949
	_, part := math.Modf(mpFirstShortDrop + float64(mpShortDrops.Add(1))*goldenRatio)
	return time.Duration(part * float64(leaseRenewEvery))
}

func mpAwaitAfterRenewal(t *testing.T, publisher *mpPublisher, moment time.Duration) time.Duration {
	t.Helper()
	kv, err := publisher.client.JS().KeyValue(bus.ListenerStateBucket)
	if err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	var after time.Duration
	testwait.Until(t, fmt.Sprintf("%s to pass after a renewal of the lease", moment), func() (string, bool) {
		entry, err := kv.Get(bus.ListenerLeaseKey(mpMachine))
		if err != nil {
			return err.Error(), false
		}
		after = time.Since(entry.Created())
		return after.String(), after >= moment && after < moment+100*time.Millisecond
	})
	return after
}

// The node of the active pod is lost while its sessions are idle. The server keeps that pod's
// connection and its relays' pull requests, and a request takes a stored message for as long as it
// lasts. Messages go to one session after the other from the loss until 35 s after it, and to one
// more session only once the standby is active. Each must reach its session once, in order and
// within the hard bound of the loss or of its publish, whichever is later. A request that is left
// takes the first message of an idle session, which then comes back after the 60 s ack wait,
// behind the second.
func TestTwoPodsANodeLossTakesNoMessageOfAnIdleSession(t *testing.T) {
	// Not parallel: every message must reach its session within mpHardBound (15 s) of the loss.
	mpIdleSessionsTakenOver(t, mpNodeLoss)
}

// The active pod is sent SIGTERM while its sessions are idle, as a rolling deploy does: it hands
// the lease back, and the relay requests it leaves take messages until they expire. Each message
// must reach its session as across a node loss.
func TestTwoPodsAHandBackTakesNoMessageOfAnIdleSession(t *testing.T) {
	// Not parallel: every message must reach its session within mpHardBound (15 s) of the SIGTERM.
	mpIdleSessionsTakenOver(t, mpHandBack)
}

type mpTakeOver int

const (
	mpNodeLoss mpTakeOver = iota
	mpHandBack
)

func (k mpTakeOver) begin(t *testing.T, pod *mpPod) {
	t.Helper()
	if k == mpHandBack {
		pod.Terminate(t)
		return
	}
	t.Cleanup(pod.relay.freeze())
}

func (k mpTakeOver) end(t *testing.T, pod *mpPod) {
	t.Helper()
	if k == mpHandBack {
		pod.WaitExit(t, "SIGTERM")
	}
}

func mpIdleSessionsTakenOver(t *testing.T, kind mpTakeOver) {
	t.Helper()
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a, b := mpStartPair(t, binary, uri)
	serving := mpStartNATSSessions(t, uri)
	publisher := mpConnectPublisher(t, uri)
	var sessions []string
	for index := range 80 {
		sessions = append(sessions, fmt.Sprintf("ses_mp_idle_%02d", index))
		a.registerNATS(t, serving, sessions[index])
	}
	const quiet = "ses_mp_idle_quiet"
	a.registerNATS(t, serving, quiet)
	consumer, _ := bus.SessionConsumerName(quiet)
	mpEventually(t, 10*time.Second, "the relay of "+quiet+" to pull", func() bool {
		info, err := publisher.client.JS().ConsumerInfo(bus.Stream, consumer)
		return err == nil && info.NumWaiting == 1 && info.NumAckPending == 0
	})
	pulls := mpWatchPulls(t, publisher.client.Conn)

	lost := publisher.quiesce(t, serving, func() {
		pulls.from(time.Now())
		kind.begin(t, a)
	})
	stop := publisher.every(100*time.Millisecond, sessions...)
	mpWaitActive(t, b, mpHardBound)
	active := time.Now()
	publisher.mustPublish(t, quiet)
	publisher.mustPublish(t, quiet)
	publisher.awaitPublishedThrough(t, lost.Add(35*time.Second))
	stop()

	messages := publisher.since(lost)
	t.Logf("%s was active %s after the loss; %d messages went to %d sessions", b.instance, active.Sub(lost).Round(time.Millisecond), len(messages), len(sessions)+1)
	testwait.Holds(mpHardBound, 100*time.Millisecond, func() bool { return serving.tookAll(messages) })
	t.Log(serving.deliveryTable(messages, mpHardBound, lost))
	t.Log(pulls.table(append(sessions, quiet)))
	serving.awaitAll(t, messages, time.Second)
	serving.requireWithin(t, messages, mpHardBound, lost)
	serving.requireOrder(t, messages)
	serving.requireOnceFor(t, messages, mpQuiet)
	kind.end(t, a)
}

func (s *mpNATSSession) deliveryTable(messages []mpMessage, bound time.Duration, since time.Time) string {
	counts := s.counts()
	late, missing, twice, outOfOrder := 0, 0, 0, 0
	var slowest, longest time.Duration
	sent := map[string][]string{}
	for _, m := range messages {
		sent[m.session] = append(sent[m.session], m.event)
		longest = max(longest, m.took)
		switch at, ok := s.first(m.session, m.event); {
		case !ok:
			missing++
		default:
			from := m.published
			if since.After(from) {
				from = since
			}
			took := at.Sub(from)
			slowest = max(slowest, took)
			if took > bound {
				late++
			}
		}
		if counts[m.event] > 1 {
			twice++
		}
	}
	for sessionID, events := range sent {
		last := -1
		for _, event := range s.order(sessionID) {
			index := slices.Index(events, event)
			if index < 0 {
				continue
			}
			if index < last {
				outOfOrder++
			}
			last = max(last, index)
		}
	}
	return fmt.Sprintf("delivery table: messages=%d late=%d missing=%d twice=%d out_of_order=%d slowest=%s longest_publish=%s",
		len(messages), late, missing, twice, outOfOrder, slowest.Round(time.Millisecond), longest.Round(time.Millisecond))
}

func mpRequirePublishesWithin(t *testing.T, messages []mpMessage, bound time.Duration) {
	t.Helper()
	var slow []string
	for _, m := range messages {
		if m.took > bound {
			slow = append(slow, fmt.Sprintf("%s to %s took %s", m.event, m.session, m.took.Round(time.Millisecond)))
		}
	}
	if len(slow) > 0 {
		t.Fatalf("%d of %d publishes took longer than %s: %v", len(slow), len(messages), bound, slow)
	}
}

// A short drop: the active pod's link is cut for 2 s, under the lease's 5 s, at another moment
// between two renewals in each run. It reconnects and renews in time, so its lease neither lapses
// nor is released, it stays the machine's active pod and the standby never delivers: every
// message reaches its session exactly once and within 10 s of its publish, and the standby never
// reports itself anything but a standby. It catches a standby that binds the durable in the gap,
// beside which the reconnected pod's nats.go then subscribes.
func TestTwoPodsShortDropKeepsTheActivePod(t *testing.T) {
	// Not parallel: pod-a must reconnect and renew inside leaseTTL (5 s) across its 2 s cut.
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a, b := mpStartPair(t, binary, uri)
	serving := mpStartNATSSessions(t, uri)
	sessions := []string{"ses_mp_drop_one", "ses_mp_drop_two"}
	for _, sessionID := range sessions {
		a.registerNATS(t, serving, sessionID)
	}
	publisher := mpConnectPublisher(t, uri)

	var notStandby []string
	done, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		for {
			if !b.standby() {
				_, body := b.health()
				notStandby = append(notStandby, fmt.Sprintf("%+v", body))
			}
			select {
			case <-done:
				return
			case <-time.After(mpPoll):
			}
		}
	}()
	halt := sync.OnceFunc(func() { close(done); <-watched })
	t.Cleanup(halt)

	stop := publisher.every(100*time.Millisecond, sessions...)
	mpEventually(t, 10*time.Second, "the first messages to arrive", func() bool { return len(publisher.all()) >= 20 })
	const outage = 2 * time.Second
	reconnects := mainClientReconnects(a.Output.String())
	moment := mpNextDropMoment()
	var cut time.Time
	publisher.quiesce(t, serving, func() {
		after := mpAwaitAfterRenewal(t, publisher, moment)
		cut = time.Now()
		a.relay.cut(outage)
		t.Logf("%s's link was cut %s after a renewal of its lease", a.instance, after.Round(time.Millisecond))
	})
	mpEventually(t, outage+30*time.Second, a.instance+" to reconnect after the cut", func() bool {
		return mainClientReconnects(a.Output.String()) > reconnects
	})
	reconnected := time.Since(cut)
	publisher.awaitPublishedThrough(t, cut.Add(reconnected+5*time.Second))
	stop()

	messages := publisher.all()
	stopped := time.Now()
	serving.awaitAll(t, messages, 30*time.Second)
	t.Logf("%s reconnected %s after the cut; the last of %d messages arrived %s after the last publish",
		a.instance, reconnected.Round(time.Millisecond), len(messages), time.Since(stopped).Round(time.Millisecond))
	for _, ended := range []string{"listener lease lapsed", "listener lease released"} {
		if linesWith(a.Output.String(), ended) != 0 {
			t.Errorf("%s logged %q across its short drop, want its term kept", a.instance, ended)
		}
	}
	serving.requireWithin(t, messages, mpGracefulBound, time.Time{})
	serving.requireOnceFor(t, messages, mpQuiet)
	halt()
	serving.requireOnce(t, messages)
	if len(notStandby) > 0 {
		t.Fatalf("%s was not a standby in %d polls across %s's short drop: %v", b.instance, len(notStandby), a.instance, notStandby)
	}
	if strings.Contains(b.Output.String(), "durable receiving") {
		t.Fatalf("%s received the durable across %s's short drop", b.instance, a.instance)
	}
	if !a.active() {
		t.Fatalf("%s is not the active pod after its short drop", a.instance)
	}
}

// The election cases start two pods of the same machine together twenty times, each time on a NATS
// account of its own: once both are ready and one is active, it stays the only active pod across
// four reads, and each message reaches its session exactly once. The cases catch pods that elect
// by nats.go's push-bound check: two pods started together can both bind the durable, report
// themselves active and deliver. Each case stops at the first start that fails.
//
// The wait asks for an active pod as well as two ready ones because a pod answers 200 role standby,
// status degraded, with no receive, both while it holds no lease and has read no holder yet and
// while it has just taken the lease and its receive loop has not begun preparing; mpPod.standby
// counts that as a ready standby. Before the election ends both pods can read so, and the first
// read would find no active pod. A pair that never elects still fails the wait.
func TestTwoPodsStartedTogetherElectOneActivePodStarts1To5(t *testing.T) {
	mpRequireSingleElectedPod(t, 1, 5)
}

func TestTwoPodsStartedTogetherElectOneActivePodStarts6To10(t *testing.T) {
	mpRequireSingleElectedPod(t, 6, 10)
}

func TestTwoPodsStartedTogetherElectOneActivePodStarts11To15(t *testing.T) {
	mpRequireSingleElectedPod(t, 11, 15)
}

func TestTwoPodsStartedTogetherElectOneActivePodStarts16To20(t *testing.T) {
	mpRequireSingleElectedPod(t, 16, 20)
}

func mpRequireSingleElectedPod(t *testing.T, first, last int) {
	t.Helper()
	binary := cmdtest.Build(t, "envoy-listener")
	for start := first; start <= last; start++ {
		passed := t.Run(fmt.Sprintf("start %d", start), func(t *testing.T) {
			uri := mpNATS(t)
			pods := []*mpPod{mpStartPod(t, binary, uri, "pod-a"), mpStartPod(t, binary, uri, "pod-b")}
			mpEventually(t, 30*time.Second, "both pods to be ready and one of them active", func() bool {
				ready := func(pod *mpPod) bool { return pod.active() || pod.standby() }
				return ready(pods[0]) && ready(pods[1]) && (pods[0].active() || pods[1].active())
			})
			var elected string
			var actives []string
			if testwait.Holds(4*mpPoll, mpPoll, func() bool {
				actives = actives[:0]
				for _, pod := range pods {
					if pod.active() {
						actives = append(actives, pod.instance)
					}
				}
				if len(actives) != 1 {
					return true
				}
				if elected == "" {
					elected = actives[0]
				}
				return actives[0] != elected
			}) {
				t.Fatalf("active pods = %v, want exactly one and the same pod throughout (first: %q)", actives, elected)
			}
			serving := mpStartNATSSessions(t, uri)
			const sessionID = "ses_mp_together"
			pods[1].registerNATS(t, serving, sessionID)
			publisher := mpConnectPublisher(t, uri)
			for range 5 {
				publisher.mustPublish(t, sessionID)
			}
			messages := publisher.all()
			serving.awaitAll(t, messages, 10*time.Second)
			serving.requireOnceFor(t, messages, time.Second)
		})
		if !passed {
			break
		}
	}
}

// SIGKILL of the active pod while it has a message in hand, on a session T that refuses every
// frame of that pod's relay, and a second message to T queued behind it on T's own consumer. The
// standby takes over: both of T's messages and every message published after the kill reach their
// sessions within 15 s, each session's in the order they were published and each once
// (requireOnce), under its own event id (requireKnown), and the standby lists the registered
// sessions throughout.
// It catches a take-over that leaves the queued message, and any message the server pushed to the
// killed pod as it died, to the 60 s ack wait, so those come after the newer ones, and late. What
// waits behind the frame in hand is T's own consumer's: another session's messages do not queue
// behind it, and the standby's relay restarts that consumer at its ack floor, which is what brings
// both messages back at once rather than at the consumer's own 60 s ack wait.
//
// T refuses the killed pod's relay and takes the successor's by which relay sent each frame
// (refuseRelayOf), not by a switch the row turns once the successor is active: the successor
// relays T's two messages as soon as it holds the lease, before the row can read that it does,
// and a switch turned between those two frames has the session refuse the first and take the
// second, which would read as the take-over's reorder. The row splits the successor's first two
// frames to T (splitFrames) and does its steps after the take-over between them, every run, so
// a session-wide switch there fails it at once.
func TestTwoPodsSIGKILLHandsOverInOrderWithin15s(t *testing.T) {
	// Not parallel: every message must reach its session within mpHardBound (15 s) of the kill.
	mpSIGKILLHandsOver(t, 0)
}

const mpSuccessorStall = 8 * time.Second

// The SIGKILL row with the successor stopped (SIGSTOP) for mpSuccessorStall at the first frame it
// relays to a session published to after the kill, before the session answers it, then continued:
// the session's answers reach the successor while it is stopped, unread. Continued, it finds its
// receipt wait and its lease's validity both run out, so its relays reach their pause or hand
// their frames back as its term ends, while frames it sent around the stop still wait for their
// answers. Every message still reaches its session, in the order it was published, within the
// take-over bound and the stall: once, or twice where its relay logged the pause, the hand-back or
// the lost link that sent it again, under its own event id, and every event id a session took is a
// message's (requireKnown). It catches a pod that sends a message a third time, a second copy to a
// session whose relay logged no resend, and a copy under an event id no message carried.
//
// Its allowance for a second copy is the session's, not the copy's (notOnceUnlessResent): once
// the session's relay logged a pause or a hand-back, a second copy of any message of that session
// passes, whatever sent it. So it catches a new term whose relay restarts a session's consumer
// while the old term's relay of that session is still handing its frames back, whose naks then
// reach the recreated consumer and deliver a message once more, only when that copy is a third
// one: the old term's hand-back logs its line for the session it hands back.
// TestATermThatComesBackRestartsASessionOnlyOnceItsStoppedRunHandedBack catches that fault every
// time. A relay that pauses on, or hands back, a frame whose answer it already holds unread logs
// the same lines, so that fault is TestARelayReadsAnAnswerHeldUnreadBeforeItPausesOnTheReceiptWait's
// and TestARelayReadsAnAnswerHeldUnreadBeforeItHandsItsFramesBack's, not this row's.
func TestTwoPodsSIGKILLWithTheSuccessorStoppedResendsOnlyUnderTheSameID(t *testing.T) {
	// Not parallel: every message must reach its session within mpHardBound and the stall.
	mpSIGKILLHandsOver(t, mpSuccessorStall)
}

func mpSIGKILLHandsOver(t *testing.T, stall time.Duration) {
	t.Helper()
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a, b := mpStartPair(t, binary, uri)
	serving := mpStartNATSSessions(t, uri)
	const blocked, queued, other = "ses_mp_kill_t", "ses_mp_kill_s", "ses_mp_kill_u"
	for _, sessionID := range []string{blocked, queued, other} {
		a.registerNATS(t, serving, sessionID)
	}
	watch := mpWatchSessions(t, b, blocked, queued, other)
	publisher := mpConnectPublisher(t, uri)

	serving.refuseRelayOf(blocked)
	first := publisher.mustPublish(t, blocked)
	mpEventually(t, 10*time.Second, a.instance+" to relay "+first.event+" to "+blocked, func() bool {
		return serving.failures(blocked) >= 1
	})
	behind := publisher.mustPublish(t, blocked)
	mpEventually(t, 10*time.Second, a.instance+" to hold the queued message too", func() bool {
		return publisher.sessionAckPending(blocked) >= 2
	})
	mpEventually(t, 10*time.Second, a.instance+" to relay "+behind.event+" to "+blocked+" too", func() bool {
		return serving.failures(blocked) >= 2
	})
	awaitSessionConsumerStored(t, publisher.client.Conn, blocked)
	firstAnswered, release := serving.splitFrames(blocked)
	t.Cleanup(release)
	if stall > 0 {
		stallOnce := sync.OnceFunc(func() { b.stall(t, stall) })
		serving.beforeAnswer(queued, stallOnce)
		serving.beforeAnswer(other, stallOnce)
	}

	killed := a.kill(t)
	awaitSessionConsumerStored(t, publisher.client.Conn, blocked)
	stop := publisher.every(100*time.Millisecond, queued, other)
	mpEventually(t, mpHardBound+stall, b.instance+" to take the lease over", b.active)
	select {
	case <-firstAnswered:
	case <-time.After(mpHardBound + stall):
		t.Fatalf("%s never answered its first frame from %s", blocked, b.instance)
	}
	release()
	publisher.awaitPublishedThrough(t, time.Now().Add(3*time.Second))
	stop()

	messages := append([]mpMessage{first, behind}, publisher.since(killed)...)
	serving.awaitAll(t, messages, mpHardBound+5*time.Second+stall)
	serving.requireWithin(t, messages, mpHardBound+stall, killed)
	serving.requireOrder(t, messages)
	var overDelivered mpMessage
	if testwait.Holds(time.Second, 100*time.Millisecond, func() bool {
		counts := serving.counts()
		for _, m := range messages {
			if counts[m.event] > 2 {
				overDelivered = m
				return true
			}
		}
		return false
	}) {
		t.Fatalf("%s to %s was delivered more than twice", overDelivered.event, overDelivered.session)
	}
	if stall == 0 {
		serving.requireOnce(t, messages)
	} else {
		serving.requireOnceUnlessResent(t, messages, b)
	}
	serving.requireKnown(t, messages)
	mpWaitActive(t, b, time.Second)
	watch.requireServed(t, killed)
}

// A take-over under a steady flow to four sessions: the active pod is SIGKILLed just after a
// renewal of the lease, so the standby's term starts a whole lease after the kill. The flow pauses
// until each session's consumer holds the acknowledgement of every message published so far and
// the killed pod is gone, and then runs on: a message that a killed pod sent and did not settle
// comes again, which TestTwoPodsRepeatAtMostOnceWhatAKilledPodDelivered covers. Every message
// reaches its session within the take-over bound of 15 s of its publish, exactly once over a quiet
// window after the last, and in the order it was published, and none is lost. The standby dials
// through a proxy that passes every request, as in the row that loses one
// (TestTwoPodsATakeoverWhoseFirstDurableReadIsLostDeliversWithin15s), so the two differ only in
// that lost answer.
func TestTwoPodsATakeoverUnderASteadyFlowDeliversWithin15s(t *testing.T) {
	// Not parallel: every message must reach its session within mpHardBound (15 s) of its publish.
	mpTakeoverUnderAFlow(t, false)
}

// The take-over of TestTwoPodsATakeoverUnderASteadyFlowDeliversWithin15s with the first read of
// the machine's durable by the standby lost, as when the NATS server that would answer it goes down
// with the active pod's node: the standby's proxy keeps that CONSUMER.INFO from the server and drops
// it. Every message still reaches its session once, in order and within 15 s of its publish. It
// catches a take-over whose read of the durable sends its request once and waits out its 10 s
// bound and a poll before it sends it again: the standby is active about 16 s after the kill, and
// the messages published first come later than 15 s.
func TestTwoPodsATakeoverWhoseFirstDurableReadIsLostDeliversWithin15s(t *testing.T) {
	// Not parallel: every message must reach its session within mpHardBound (15 s) of its publish.
	mpTakeoverUnderAFlow(t, true)
}

func mpTakeoverUnderAFlow(t *testing.T, loseFirstRead bool) {
	t.Helper()
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a := mpStartPod(t, binary, uri, "pod-a")
	mpWaitActive(t, a, 30*time.Second)
	link := testnats.StartProxy(t, mpServerURL(t, uri))
	b := mpStartPodAt(t, binary, uri, link.URL(), "pod-b")
	mpWaitStandby(t, b, 30*time.Second)
	serving := mpStartNATSSessions(t, uri)
	publisher := mpConnectPublisher(t, uri)
	sessions := make([]string, 4)
	var first []mpMessage
	for index := range sessions {
		sessions[index] = fmt.Sprintf("ses_mp_flow_%d", index)
		a.registerNATS(t, serving, sessions[index])
		first = append(first, publisher.mustPublish(t, sessions[index]))
	}
	serving.awaitAll(t, first, 10*time.Second)
	stop := publisher.every(100*time.Millisecond, sessions...)
	publisher.awaitPublishedThrough(t, time.Now().Add(2*time.Second))

	read := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + bus.ListenerDurable(mpMachine)
	readsOf := func(from time.Time) []time.Duration {
		var reads []time.Duration
		for _, request := range link.Traffic().APIRequests {
			if request.Subject == read && !request.At.Before(from) {
				reads = append(reads, request.At.Sub(from).Round(time.Millisecond))
			}
		}
		return reads
	}
	var lost *testnats.Withheld
	var standing int
	var killed time.Time
	publisher.betweenMessages(t, serving, func() {
		mpAwaitAfterRenewal(t, publisher, 0)
		if loseFirstRead {
			lost = link.Withhold(read, "")
			t.Cleanup(lost.Release)
		}
		standing = len(readsOf(time.Time{}))
		killed = a.kill(t)
		a.WaitExit(t, "SIGKILL")
	})
	if lost != nil {
		select {
		case <-lost.Held():
		case <-time.After(mpHardBound):
			t.Fatalf("%s sent no read of the machine's durable within %s of the kill", b.instance, mpHardBound)
		}
		lost.Drop()
		dropped := readsOf(killed)
		if len(dropped) == 0 {
			t.Fatalf("%s's dropped read of the machine's durable came before the kill, want the first read after it", b.instance)
		}
		t.Logf("%s's first read of the machine's durable, %s after the kill, was dropped", b.instance, dropped[0])
	}
	mpEventually(t, mpHardBound, b.instance+" to take the lease over", b.active)
	publisher.awaitPublishedThrough(t, time.Now().Add(3*time.Second))
	stop()

	t.Logf("%s read the machine's durable %d times while it stood by, and at %v after the kill", b.instance, standing, readsOf(killed))
	messages := publisher.all()
	serving.awaitAll(t, messages, mpHardBound+5*time.Second)
	serving.requireWithin(t, messages, mpHardBound, time.Time{})
	serving.requireOrder(t, messages)
	serving.requireOnceFor(t, messages, mpQuiet)
	serving.requireKnown(t, messages)
	if reads := readsOf(killed); loseFirstRead && len(reads) < 2 {
		t.Fatalf("%s read the machine's durable at %v after the kill, want the dropped read and at least one after it", b.instance, reads)
	}
}

// A message stored while no relay of its session runs anywhere reaches that session within 10 s
// of its publish. The active pod is SIGKILLed, and the message is published after the kill and
// before the standby has taken the lease over: the killed pod's relay is gone and the
// successor's has not started, so the stream stores the message with nobody pulling for it. The
// session's consumer outlives both pods on the server, and the successor restarts it at its ack
// floor (bus.SessionConsumers.RestartAtFloor), which is below this message, so the successor
// relays it. So a message sent while the pod serving a session is replaced is delivered, not
// lost. A successor that created the consumer afresh at the stream's end (DeliverNew), or
// restarted it at a start read before the publish, would never send it and the row would wait
// out its bound.
func TestTwoPodsAMessageStoredWhileNoRelayRunsReachesItsSessionWithin10s(t *testing.T) {
	// Not parallel: the publish must land inside the standby's leaseTTL (5 s) wait after the kill.
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a, b := mpStartPair(t, binary, uri)
	serving := mpStartNATSSessions(t, uri)
	const sessionID = "ses_mp_stored_without_relay"
	a.registerNATS(t, serving, sessionID)
	publisher := mpConnectPublisher(t, uri)
	warm := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{warm}, 20*time.Second)

	publisher.betweenMessages(t, serving, func() {
		a.kill(t)
		a.WaitExit(t, "SIGKILL")
	})
	if b.active() {
		t.Fatalf("%s had taken the lease over before the publish, so no message of this row is stored without a relay", b.instance)
	}
	m := publisher.mustPublish(t, sessionID)
	if b.active() {
		t.Fatalf("%s took the lease over while %s was being published, so the row proves nothing", b.instance, m.event)
	}

	serving.awaitAll(t, []mpMessage{m}, mpHardBound+15*time.Second)
	serving.requireWithin(t, []mpMessage{m}, mpGracefulBound, time.Time{})
	serving.requireOnceFor(t, []mpMessage{warm, m}, mpQuiet)
	serving.requireKnown(t, []mpMessage{warm, m})
}

// A session that refuses its own consumer's frames: a frame the session answers `nak` is
// delivered again by the server after relayNakDelay, so the relay of that consumer sends it
// again, and the pod that takes delivery over sends it again in its turn, because the message is
// its session's consumer's and no pod's memory. Across a graceful stop and then a SIGKILL of the
// pod holding it, each refused message reaches its session exactly once, within the take-over
// bound of the event that moved delivery: 10 s of the stop, 15 s of the kill. A refused frame
// comes back on its session's consumer and never to the machine's durable, so the hand-back rows
// leave messages outstanding on the durable by another route (mpRetryOutstanding).
func TestTwoPodsARefusedFrameReachesItsSessionAcrossAStopAndAKill(t *testing.T) {
	// Not parallel: each refused message must reach its session within mpGracefulBound (10 s).
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a, b := mpStartPair(t, binary, uri)
	serving := mpStartNATSSessions(t, uri)
	const sessionID = "ses_mp_port_retry"
	a.registerNATS(t, serving, sessionID)
	publisher := mpConnectPublisher(t, uri)

	serving.fail(sessionID)
	overTheStop := publisher.mustPublish(t, sessionID)
	mpEventually(t, 10*time.Second, a.instance+"'s push to be refused", func() bool { return serving.failures(sessionID) > 0 })
	awaitSessionConsumerStored(t, publisher.client.Conn, sessionID)
	signalled := a.Terminate(t)
	a.WaitExit(t, "SIGTERM")
	mpWaitActive(t, b, mpGracefulBound)
	serving.accept(sessionID)
	serving.awaitAll(t, []mpMessage{overTheStop}, mpGracefulBound+5*time.Second)
	serving.requireWithin(t, []mpMessage{overTheStop}, mpGracefulBound, signalled)

	c := mpStartPod(t, binary, uri, "pod-c")
	mpWaitStandby(t, c, 30*time.Second)
	serving.fail(sessionID)
	refused := serving.failures(sessionID)
	overTheKill := publisher.mustPublish(t, sessionID)
	mpEventually(t, 10*time.Second, b.instance+"'s push to be refused", func() bool { return serving.failures(sessionID) > refused })
	killed := b.kill(t)
	awaitSessionConsumerStored(t, publisher.client.Conn, sessionID)
	mpWaitActive(t, c, mpHardBound)
	serving.accept(sessionID)
	serving.awaitAll(t, []mpMessage{overTheKill}, mpHardBound+5*time.Second)
	serving.requireWithin(t, []mpMessage{overTheKill}, mpHardBound, killed)

	serving.requireOnceFor(t, []mpMessage{overTheStop, overTheKill}, mpQuiet)
}

// The active pod's receive connection comes back inside the bound: the relay freezes it only
// until the pod's client has noticed the cut, then heals it, so nats.go reconnects on the same
// relay about a second later, inside leaseReceiveLost. The pod keeps the lease in the term it
// held across the cut, the standby never receives, and every message reaches its session once and
// within 10 s of its publish.
func TestTwoPodsReceiveConnectionBackInsideTheBoundKeepsTheLease(t *testing.T) {
	// Not parallel: pod-a's receive connection must be back inside leaseReceiveLost (3 s).
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a := mpStartPod(t, binary, uri, "pod-a")
	mpWaitActive(t, a, 30*time.Second)
	b := mpStartPod(t, binary, uri, "pod-b")
	mpWaitStandby(t, b, 30*time.Second)
	serving := mpStartNATSSessions(t, uri)
	sessions := []string{"ses_mp_recvback_one", "ses_mp_recvback_two"}
	for _, sessionID := range sessions {
		a.registerNATS(t, serving, sessionID)
	}
	publisher := mpConnectPublisher(t, uri)
	acquisitions := strings.Count(a.Output.String(), `"msg":"listener lease acquired"`)
	reconnects := mainClientReconnects(a.Output.String())

	stop := publisher.every(100*time.Millisecond, sessions...)
	mpEventually(t, 10*time.Second, "the first messages to arrive", func() bool { return len(publisher.all()) >= 20 })
	heal := a.relay.cutConnection(mpReceiveConnection(a.instance))
	t.Cleanup(heal)
	cut := time.Now()
	mpEventually(t, 15*time.Second, a.instance+"'s client to notice the cut", func() bool {
		return strings.Contains(a.Output.String(), `envoy nats disconnected name="`+mpReceiveConnection(a.instance)+`"`)
	})
	noticed := time.Now()
	heal()
	mpEventually(t, 15*time.Second, a.instance+" to reconnect", func() bool {
		return mainClientReconnects(a.Output.String()) > reconnects
	})
	back := time.Since(noticed)
	publisher.awaitPublishedThrough(t, noticed.Add(back+5*time.Second))
	stop()

	messages := publisher.all()
	serving.awaitAll(t, messages, 30*time.Second)
	serving.requireWithin(t, messages, mpGracefulBound, time.Time{})
	serving.requireOnce(t, messages)
	t.Logf("%s noticed the cut %s after it and was back %s later, inside the %s bound",
		a.instance, noticed.Sub(cut).Round(time.Millisecond), back.Round(time.Millisecond), leaseReceiveLost)
	if back >= leaseReceiveLost {
		t.Fatalf("%s was back %s after it noticed the cut, past the bound %s: the row tested nothing", a.instance, back, leaseReceiveLost)
	}
	if !a.active() {
		_, body := a.health()
		t.Fatalf("%s is not the active pod after a cut it reconnected inside the bound from: %+v", a.instance, body)
	}
	if took := strings.Count(a.Output.String(), `"msg":"listener lease acquired"`); took != acquisitions {
		t.Fatalf("%s acquired the lease %d times across the cut, want the term it held throughout", a.instance, took-acquisitions)
	}
	if strings.Contains(a.Output.String(), "listener lease released: the receive connection is down") {
		t.Fatalf("%s released the lease for a receive connection that was back inside the bound", a.instance)
	}
	if strings.Contains(b.Output.String(), "durable receiving") {
		t.Fatalf("%s received the durable across %s's short receive cut", b.instance, a.instance)
	}
}

// A graceful stop: the active pod is in hand on a frame that never answers when it is sent
// SIGTERM, with a message published every 100 ms before and after. Every message reaches its
// session within 10 s of its publish; a message delivered twice is the same message, with its own
// event id. It catches a stopping pod that keeps the durable bound for ~23 s, through its HTTP
// shutdown and its NATS drain, while the messages wait.
func TestTwoPodsGracefulStopDeliversWithin10s(t *testing.T) {
	// Not parallel: every message must reach its session within mpGracefulBound (10 s).
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a, b := mpStartPair(t, binary, uri)
	serving := mpStartNATSSessions(t, uri)
	const slow = "ses_mp_graceful_slow"
	sessions := []string{"ses_mp_graceful_one", "ses_mp_graceful_two"}
	for _, sessionID := range append([]string{slow}, sessions...) {
		a.registerNATS(t, serving, sessionID)
	}
	watch := mpWatchSessions(t, b, append([]string{slow}, sessions...)...)
	publisher := mpConnectPublisher(t, uri)

	stop := publisher.every(100*time.Millisecond, sessions...)
	mpEventually(t, 10*time.Second, "the first messages to arrive", func() bool { return len(publisher.all()) >= 10 })
	inHand := serving.hold(slow)
	publisher.mustPublish(t, slow)
	select {
	case <-inHand:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s never sent %s a frame", a.instance, slow)
	}
	awaitSessionConsumerStored(t, publisher.client.Conn, slow)
	signalled := a.Terminate(t)
	publisher.awaitPublishedThrough(t, signalled.Add(6*time.Second))
	stop()

	messages := publisher.all()
	serving.awaitAll(t, messages, mpGracefulBound+5*time.Second)
	serving.requireWithin(t, messages, mpGracefulBound, time.Time{})
	serving.requireKnown(t, messages)
	a.WaitExit(t, "SIGTERM")
	mpWaitActive(t, b, time.Second)
	watch.requireServed(t, signalled)
}

func TestTwoPodsStandbyStaysHealthyPastTheDurableCutoff(t *testing.T) {
	t.Run("short observation", func(t *testing.T) {
		const cutoff = 12 * time.Second
		binary := cmdtest.BuildCommand(t, cmdtest.Command{
			Name:  "envoy-listener",
			Flags: []string{"-ldflags", "-X main.durableTakeoverAlarmAfterBuild=" + cutoff.String()},
		})
		mpStandbyThenTakeOver(t, binary, cutoff+time.Second)
	})
	if *standbyWatch > 0 {
		t.Run("production timing", func(t *testing.T) {
			mpStandbyThenTakeOver(t, cmdtest.Build(t, "envoy-listener"), *standbyWatch)
		})
	}
}

func mpStandbyThenTakeOver(t *testing.T, binary string, wait time.Duration) {
	t.Helper()
	uri := mpNATS(t)
	a, b := mpStartPair(t, binary, uri)
	serving := mpStartNATSSessions(t, uri)
	const sessionID = "ses_mp_standby_waits"
	a.registerNATS(t, serving, sessionID)
	watch := mpWatchSessions(t, b, sessionID)
	started := time.Now()

	for time.Since(started) < wait {
		select {
		case <-b.Exited:
			t.Fatalf("%s exited %s into its standby", b.instance, time.Since(started).Round(time.Second))
		case <-time.After(mpPoll):
		}
		if !b.standby() {
			status, body := b.health()
			t.Fatalf("%s %s into its standby is not a standby: /healthz %d %+v", b.instance, time.Since(started).Round(time.Second), status, body)
		}
	}
	if status, body := b.health(); status != http.StatusOK || body.Role != listenerwire.RoleStandby {
		t.Fatalf("%s's /healthz after %s as a standby: %d %+v, want 200 role standby", b.instance, time.Since(started).Round(time.Second), status, body)
	}
	t.Logf("%s stayed healthy in standby for %s", b.instance, time.Since(started).Round(time.Millisecond))

	signalled := a.Terminate(t)
	mpWaitActive(t, b, mpGracefulBound)
	publisher := mpConnectPublisher(t, uri)
	m := publisher.mustPublish(t, sessionID)
	serving.awaitAll(t, []mpMessage{m}, mpGracefulBound)
	watch.requireServed(t, started)
	t.Logf("%s took over %s after %s's SIGTERM", b.instance, time.Since(signalled).Round(time.Millisecond), a.instance)
}

// Readiness: a listener started while its NATS is down answers /healthz 503 "starting" and stays
// up past ten one-second connect tries; once NATS is up it is 200 active within 10 s, and a
// second pod started then is 200 standby. It catches a listener that answers 200 "starting" with
// nothing ready, or exits after those ten tries.
func TestTwoPodsReadinessWaitsForNATS(t *testing.T) {
	// Not parallel: the pod must be 200 active within 10 s of NATS coming up.
	server, uri := mpStartNATS(t, testnats.ListenerGrant)
	server.Stop(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a := mpStartPod(t, binary, uri, "pod-a")
	mpEventually(t, 10*time.Second, a.instance+" to answer /healthz", func() bool { status, _ := a.health(); return status != 0 })
	var startupStatus int
	var startupHealth listenerwire.Health
	if testwait.Holds(15*time.Second, mpPoll, func() bool {
		select {
		case <-a.Exited:
			t.Fatalf("%s exited while NATS was down", a.instance)
		default:
		}
		startupStatus, startupHealth = a.health()
		return startupStatus != http.StatusServiceUnavailable || startupHealth.Status != listenerwire.HealthStarting
	}) {
		t.Fatalf("%s's /healthz while NATS is down: %d %+v, want 503 starting", a.instance, startupStatus, startupHealth)
	}

	server.Start(t)
	upAt := time.Now()
	mpEventually(t, 10*time.Second, a.instance+" to be 200 active once NATS is up", func() bool {
		status, body := a.health()
		return status == http.StatusOK && body.Role == listenerwire.RoleActive
	})
	t.Logf("%s was active %s after NATS came up", a.instance, time.Since(upAt).Round(time.Millisecond))
	b := mpStartPod(t, binary, uri, "pod-b")
	mpEventually(t, 30*time.Second, b.instance+" to be 200 standby", func() bool {
		status, body := b.health()
		return status == http.StatusOK && body.Role == listenerwire.RoleStandby
	})
}

// A message sent while the active pod is deleted, at the listener's API: the standby sits behind a
// 500 ms slow link, so its caches trail the bucket. While the active pod is stopped, by SIGTERM
// and by SIGKILL, sessions keep registering through it every 250 ms for as long as it answers,
// and each registered session is sent to through the standby every 250 ms, the first send at
// once, until the standby has taken over. Every send answers within 10 s, 2xx or a retryable 503
// with Retry-After, and never 404 "no live session". The end-to-end resend is Dispatch's, not this
// row's. It catches a standby whose cache has not seen the registration yet and answers 404.
func TestTwoPodsSendThroughTheStandbyDuringATakeover(t *testing.T) {
	// Not parallel: every send through the standby must answer within mpHTTP's 10 s.
	binary := cmdtest.Build(t, "envoy-listener")
	for _, stopping := range []struct {
		name string
		stop func(t *testing.T, p *mpPod) time.Time
	}{
		{"SIGTERM", func(t *testing.T, p *mpPod) time.Time { return p.Terminate(t) }},
		{"SIGKILL", func(t *testing.T, p *mpPod) time.Time { return p.kill(t) }},
	} {
		t.Run(stopping.name, func(t *testing.T) {
			uri := mpNATS(t)
			a, b := mpStartPair(t, binary, uri)
			b.relay.delay(500 * time.Millisecond)

			type send struct {
				session string
				started time.Time
				answer  mpAnswer
			}
			var (
				mu         sync.Mutex
				sends      []send
				registered []string
				senders    sync.WaitGroup
			)
			stopSending := make(chan struct{})
			haltSends := sync.OnceFunc(func() {
				close(stopSending)
				senders.Wait()
			})
			t.Cleanup(haltSends)
			sendTo := func(sessionID string) {
				defer senders.Done()
				body := fmt.Sprintf(`{"target_session":%q,"message":"send during the take-over","source":"agent","source_session":"ses_mp_sender"}`, sessionID)
				for {
					started := time.Now()
					answer := b.call(http.MethodPost, "/v1/messages/send", body)
					mu.Lock()
					sends = append(sends, send{session: sessionID, started: started, answer: answer})
					mu.Unlock()
					select {
					case <-stopSending:
						return
					case <-time.After(mpPoll):
					}
				}
			}
			var refusal string
			register := func(index int) bool {
				sessionID := fmt.Sprintf("ses_mp_takeover_%03d", index)
				answer := a.call(http.MethodPost, "/v1/interests/subscribe", mpOnConsumer(t, fmt.Sprintf(`{"session_id":%q,"topics":[],"self_subscribed":true}`, sessionID)))
				if answer.err != nil || answer.status != http.StatusOK {
					refusal = fmt.Sprintf("%d %s %v", answer.status, strings.TrimSpace(answer.body), answer.err)
					return false
				}
				mu.Lock()
				registered = append(registered, sessionID)
				mu.Unlock()
				senders.Add(1)
				go sendTo(sessionID)
				return true
			}

			registrations := time.NewTicker(mpPoll)
			defer registrations.Stop()
			index := 0
			for ; index < 6; index++ {
				if !register(index) {
					t.Fatalf("%s refused a registration before it was stopped: %s", a.instance, refusal)
				}
				testwait.Receive(t, "the next registration slot before the stop", registrations.C)
			}
			mu.Lock()
			watch := mpWatchSessions(t, b, slices.Clone(registered)...)
			mu.Unlock()
			stoppedAt := stopping.stop(t, a)
			after := 0
			for ; register(index); index++ {
				after++
				testwait.Receive(t, "the next registration slot after the stop", registrations.C)
			}
			mpEventually(t, mpHardBound, b.instance+" to take over", b.active)
			postTakeover := time.Now().Add(time.Second)
			mpEventually(t, 15*time.Second, "each session to get a send through the successor after take-over", func() bool {
				mu.Lock()
				defer mu.Unlock()
				checked := make(map[string]bool, len(registered))
				for _, s := range sends {
					if !s.started.Before(postTakeover) {
						checked[s.session] = true
					}
				}
				return len(checked) == len(registered)
			})
			haltSends()
			watch.requireServed(t, stoppedAt)

			mu.Lock()
			defer mu.Unlock()
			retryable := 0
			for _, s := range sends {
				answer := s.answer
				switch {
				case answer.err != nil:
					t.Fatalf("send to %s through %s: %v after %s, want an answer within 10 s", s.session, b.instance, answer.err, answer.took)
				case answer.status == http.StatusNotFound:
					t.Fatalf("send to %s through %s: 404 %s", s.session, b.instance, answer.body)
				case answer.status == http.StatusServiceUnavailable && answer.header.Get("Retry-After") != "":
					retryable++
				case answer.status < 200 || answer.status > 299:
					t.Fatalf("send to %s through %s: %d %s, want 2xx or a 503 with Retry-After", s.session, b.instance, answer.status, answer.body)
				}
			}
			t.Logf("%d sessions registered through %s, %d of them after its %s, until it answered %s; %d sends through %s, %d answered a retryable 503, %s after the stop",
				len(registered), a.instance, after, stopping.name, refusal, len(sends), b.instance, retryable, time.Since(stoppedAt).Round(time.Millisecond))
		})
	}
}

// A standby across a NATS restart registers no JetStream subscription of the durable, so its
// client's recovery has nothing to resubscribe and logs no "envoy nats recovery resubscribe
// failed"; both pods come back, one active and one a standby. It catches a standby whose
// pending bind is a subscription the recovery retries and logs that failure for.
func TestTwoPodsStandbyAcrossANATSRestartLogsNoResubscribeFailure(t *testing.T) {
	// Not parallel: the standby must see NATS go within 10 s of the server's stop.
	server, uri := mpStartNATS(t, testnats.ListenerGrant)
	binary := cmdtest.Build(t, "envoy-listener")
	a, b := mpStartPair(t, binary, uri)

	disconnects := strings.Count(b.Output.String(), "envoy nats disconnected")
	server.Stop(t)
	mpEventually(t, 10*time.Second, b.instance+" to see NATS go", func() bool {
		return strings.Count(b.Output.String(), "envoy nats disconnected") > disconnects
	})
	server.Start(t)
	mpEventually(t, 30*time.Second, "one pod active and the other a standby after the restart", func() bool {
		return (a.active() && b.standby()) || (b.active() && a.standby())
	})
	const failure = "envoy nats recovery resubscribe failed"
	var line string
	if testwait.Holds(5*time.Second, mpPoll, func() bool {
		line = lineWith(b.Output.String(), failure)
		return line != ""
	}) {
		t.Fatalf("%s, the standby, logged across the NATS restart: %s", b.instance, line)
	}
}

// Two pods of one machine can be told apart in their logs: every JSON record of each carries its
// own instance, and internal/bus's text lines, which keep Go's positional format, name each pod's
// NATS client. It catches records that carry only machine_id.
func TestTwoPodsLogTheirOwnInstance(t *testing.T) {
	// Not parallel: each pod must log its reconnect within 10 s of its dropped link.
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a, b := mpStartPair(t, binary, uri)
	a.relay.drop()
	b.relay.drop()
	for _, pod := range []*mpPod{a, b} {
		mpEventually(t, 10*time.Second, pod.instance+" to log its reconnect", func() bool {
			return mainClientReconnects(pod.Output.String()) > 0
		})
	}
	for _, pod := range []*mpPod{a, b} {
		records := 0
		for line := range strings.SplitSeq(pod.Output.String(), "\n") {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) != nil || record["msg"] == nil {
				continue
			}
			records++
			if record["instance"] != pod.instance {
				t.Fatalf("%s's record has instance %v, want %q: %s", pod.instance, record["instance"], pod.instance, line)
			}
		}
		if records == 0 {
			t.Fatalf("%s logged no JSON record", pod.instance)
		}
		textLine := regexp.MustCompile(`(?m)^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} INFO envoy nats disconnected name="envoy-listener ` + regexp.QuoteMeta(pod.instance) + `"`)
		if !textLine.MatchString(pod.Output.String()) {
			t.Fatalf("%s's bus disconnect line is not date, time, message naming the client envoy-listener %s", pod.instance, pod.instance)
		}
	}
}
