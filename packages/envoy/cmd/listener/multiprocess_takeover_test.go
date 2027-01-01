//go:build multiprocess

package main

import (
	"context"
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
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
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

// A reconnect in place: the active pod's link to NATS is cut for 7 s, past the lease's 5 s, then
// it reconnects to the same server, with a message published every 100 ms throughout. The standby
// takes over while the active pod is away, and once it is back only one of them delivers: every
// message reaches its session exactly once. Without the lease, the standby binds the durable once
// the server drops the cut pod's interest, and the cut pod's nats.go sends its subscription again
// on the reconnect, so both deliver and messages arrive twice.
func TestTwoPodsReconnectInPlaceDeliversEachMessageOnce(t *testing.T) {
	// Not parallel: pod-a's 7 s cut outlasts leaseTTL (5 s) by 2 s, inside which the standby must take over.
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a, b := mpStartPair(t, binary, uri)
	serving := mpStartNATSSessions(t, uri)
	sessions := []string{"ses_mp_reconnect_one", "ses_mp_reconnect_two"}
	for _, sessionID := range sessions {
		a.registerNATS(t, serving, sessionID)
	}
	watch := mpWatchSessions(t, b, sessions...)
	publisher := mpConnectPublisher(t, uri)

	stop := publisher.every(100*time.Millisecond, sessions...)
	mpEventually(t, 10*time.Second, "the first messages to arrive", func() bool { return len(publisher.all()) >= 20 })
	const outage = 7 * time.Second
	reconnects := mainClientReconnects(a.Output.String())
	cut := publisher.quiesce(t, serving, func() { a.relay.cut(outage) })
	mpEventually(t, outage+30*time.Second, a.instance+" to reconnect after the cut", func() bool {
		return mainClientReconnects(a.Output.String()) > reconnects
	})
	publisher.awaitPublishedThrough(t, time.Now().Add(5*time.Second))
	stop()

	messages := publisher.all()
	serving.awaitAll(t, messages, 30*time.Second)
	serving.requireOnceFor(t, messages, mpQuiet)
	actives := 0
	for _, pod := range []*mpPod{a, b} {
		if pod.active() {
			actives++
		}
	}
	if actives != 1 {
		t.Fatalf("%d pods report themselves active after the reconnect, want 1", actives)
	}
	watch.requireServed(t, cut)
	t.Logf("%d messages, each taken once across a %s cut of %s", len(messages), outage, a.instance)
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
// their frames back as its term ends, with those answers still unread on its connection. Every
// message still reaches its session once, under its own event id (requireKnown), in the order it
// was published, within the take-over bound and the stall. It catches a relay that pauses, or
// hands back, a frame whose answer it holds unread, and so sends the session that message again;
// a relay that counts the stop against the receipt wait of a frame it published before it, and
// pauses on a frame the session could not yet have answered; a relay that goes on sending frames
// past its lease's loss deadline and hands them back with their answers in flight; and a new term
// whose relay restarts a session's consumer while the old term's relay of that session is still
// handing its frames back, whose naks then reach the recreated consumer and deliver the message
// once more.
func TestTwoPodsSIGKILLWithTheSuccessorStoppedDeliversEachMessageOnce(t *testing.T) {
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
	serving.requireOnce(t, messages)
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

// Node loss: the active pod's link freezes, its sockets left open, so the server keeps its
// subscription as it does for a node that vanished. The messages published during the freeze
// reach their sessions through the standby within 15 s, each session's in order; once the link
// thaws, the old pod delivers none of them again. Without the lease, the server keeps the frozen
// pod's binding for minutes and the standby cannot bind.
func TestTwoPodsNodeLossHandsOverInOrderWithin15s(t *testing.T) {
	// Not parallel: every message must reach its session within mpHardBound (15 s) of the node loss.
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a, b := mpStartPair(t, binary, uri)
	serving := mpStartNATSSessions(t, uri)
	sessions := []string{"ses_mp_loss_one", "ses_mp_loss_two"}
	for _, sessionID := range sessions {
		a.registerNATS(t, serving, sessionID)
	}
	watch := mpWatchSessions(t, b, sessions...)
	publisher := mpConnectPublisher(t, uri)

	var thaw func()
	frozen := publisher.quiesce(t, serving, func() { thaw = a.relay.freeze() })
	t.Cleanup(thaw)
	stop := publisher.every(100*time.Millisecond, sessions...)
	mpEventually(t, mpHardBound, b.instance+" to take over", b.active)
	publisher.awaitPublishedThrough(t, time.Now().Add(2*time.Second))
	stop()

	messages := publisher.since(frozen)
	serving.awaitAll(t, messages, mpHardBound+5*time.Second)
	serving.requireWithin(t, messages, mpHardBound, frozen)
	serving.requireOrder(t, messages)
	serving.requireOnce(t, messages)

	thaw()
	serving.requireOnceFor(t, messages, mpQuiet)
	watch.requireServed(t, frozen)
}

func TestTwoPodsNodeLossDeliversAnIdleSessionsNextMessagesWithin15s(t *testing.T) {
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a, b := mpStartPair(t, binary, uri)
	serving := mpStartNATSSessions(t, uri)
	const sessionID = "ses_mp_loss_idle"
	a.registerNATS(t, serving, sessionID)
	publisher := mpConnectPublisher(t, uri)
	name := fixedConsumerName(t, sessionID)
	read := func() (waiting, ackPending int, created time.Time) {
		info, err := publisher.client.JS().ConsumerInfo(bus.Stream, name)
		if err != nil {
			return -1, -1, time.Time{}
		}
		return info.NumWaiting, info.NumAckPending, info.Created
	}
	serving.awaitAll(t, []mpMessage{publisher.mustPublish(t, sessionID)}, mpHardBound)
	var idleCreated time.Time
	mpEventually(t, mpHardBound, "the idle session's consumer to hold one waiting pull request and no message awaiting an ack", func() bool {
		waiting, ackPending, created := read()
		idleCreated = created
		return waiting == 1 && ackPending == 0
	})
	var thaw func()
	frozen := publisher.quiesce(t, serving, func() { thaw = a.relay.freeze() })
	t.Cleanup(thaw)
	mpEventually(t, mpHardBound, b.instance+" to take over", b.active)
	mpEventually(t, mpHardBound, b.instance+" to pull the idle session's consumer", func() bool {
		waiting, _, created := read()
		return waiting > 1 || waiting == 1 && !created.Equal(idleCreated)
	})
	messages := []mpMessage{publisher.mustPublish(t, sessionID), publisher.mustPublish(t, sessionID)}
	serving.awaitAll(t, messages, mpHardBound)
	serving.requireWithin(t, messages, mpHardBound, frozen)
	serving.requireOrder(t, messages)
	serving.requireOnce(t, messages)

	thaw()
	serving.requireOnceFor(t, messages, mpQuiet)
}

// The active pod's receive connection alone is lost: the relay freezes the connection its main
// client holds, the one the machine's durable is received on, in both directions and closes every
// reconnect it makes under that name, while the delivery lease's own connection - a second socket
// of the same pod, `envoy-listener-lease pod-a` - goes on renewing the lease record. A message is
// published every 100 ms from before the cut, made once the sessions took them all, without
// waiting out the durable's consumerCopyHold. The standby must take the lease over and deliver:
// every message reaches its session exactly once, in publish order, the first published after
// the cut within 15 s of it; the cut pod must hold the lease again at no poll answered in the
// 20 s that follow, while the standby keeps delivering; and once the cut heals the old pod must
// answer /healthz 200 role standby. Before this round the cut pod renews the record on its own
// connection while that one is up - answering /healthz 503 `subscription inactive`, delivering
// nothing - so no standby takes over until its self-health monitor kills it, ten minutes on.
func TestTwoPodsReceiveConnectionLostHandsOverWithin15s(t *testing.T) {
	// Not parallel: every message must reach its session within mpHardBound (15 s).
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a := mpStartPod(t, binary, uri, "pod-a")
	mpWaitActive(t, a, 30*time.Second)
	b := mpStartPod(t, binary, uri, "pod-b")
	mpWaitStandby(t, b, 30*time.Second)
	serving := mpStartNATSSessions(t, uri)
	sessions := []string{"ses_mp_recvlost_one", "ses_mp_recvlost_two"}
	for _, sessionID := range sessions {
		a.registerNATS(t, serving, sessionID)
	}
	watch := mpWatchSessions(t, b, sessions...)
	publisher := mpConnectPublisher(t, uri)

	stop := publisher.every(100*time.Millisecond, sessions...)
	mpEventually(t, 10*time.Second, "the first messages to arrive", func() bool { return len(publisher.all()) >= 10 })
	var heal func()
	cut := publisher.betweenMessages(t, serving, func() { heal = a.relay.cutConnection(mpReceiveConnection(a.instance)) })
	t.Cleanup(func() { heal() })

	mpEventually(t, mpHardBound, b.instance+" to take the lease over", b.active)
	taken := time.Since(cut)
	released := lineWith(a.Output.String(), `"msg":"listener lease released: the receive connection is down"`)
	if released == "" {
		t.Fatalf("%s released the lease without logging why:\n%s", a.instance, mpTail(mpLinesWithout(a.Output.String()), 40))
	}
	if lines := strings.Count(a.Output.String(), "listener lease released: the receive connection is down"); lines != 1 {
		t.Fatalf("%s logged the release of its lost receive connection %d times, want one line: %s", a.instance, lines, released)
	}
	t.Logf("%s logged %s", a.instance, released)
	var violation string
	held, closeHeld := context.WithTimeout(t.Context(), 20*time.Second)
	defer closeHeld()
	for ; violation == "" && held.Err() == nil; testwait.Pause(mpPoll) {
		record := publisher.stored(t, bus.ListenerStateBucket, bus.ListenerLeaseKey(mpMachine))
		if record["holder"] != b.instance || record["released"] == true {
			violation = fmt.Sprintf("%s into the cut the lease record names %v (released %v), want %s holding it",
				time.Since(cut).Round(time.Millisecond), record["holder"], record["released"], b.instance)
		} else if a.activeWithin(held) {
			_, body := a.health()
			violation = fmt.Sprintf("%s into the cut %s reports itself active again: %v", time.Since(cut).Round(time.Millisecond), a.instance, body)
		}
	}
	if violation != "" {
		t.Fatal(violation)
	}
	stop()

	messages := publisher.since(cut)
	serving.awaitAll(t, messages, mpHardBound+5*time.Second)
	serving.requireWithin(t, messages, mpHardBound, cut)
	serving.requireOrder(t, messages)
	serving.requireOnce(t, messages)
	first, _ := serving.first(messages[0].session, messages[0].event)
	t.Logf("%s took the lease %s after the cut of %s's receive connection; the first message published after it reached its session %s after the cut, %d messages in all",
		b.instance, taken.Round(time.Millisecond), a.instance, first.Sub(cut).Round(time.Millisecond), len(messages))

	heal()
	healed := time.Now()
	mpWaitStandby(t, a, 30*time.Second)
	t.Logf("%s answered standby %s after the heal", a.instance, time.Since(healed).Round(time.Millisecond))
	serving.requireOnceFor(t, messages, max(mpPoll, mpQuiet-time.Since(healed)))
	watch.requireServed(t, cut)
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
		textLine := regexp.MustCompile(`(?m)^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} INFO envoy nats disconnected name="` + regexp.QuoteMeta(mpReceiveConnection(pod.instance)) + `"`)
		if !textLine.MatchString(pod.Output.String()) {
			t.Fatalf("%s's bus disconnect line is not date, time, message naming the client envoy-listener %s", pod.instance, pod.instance)
		}
	}
}

// The active pod's receive connection alone is lost to a route that drops its packets, so its
// reconnects are dials that hang as well: the relay freezes the main client's connection and holds
// every connection the pod opens from then on before its first byte, while the lease connection
// goes on renewing. nats.go holds the connection's lock across each reconnect dial and its connect
// init, up to its connect timeout every time, so a receive signal read through that connection's
// state waits for it. The holder must still release the lease on its own bound
// (leaseReceiveLost), logging why, and the standby must take it over and deliver every message in
// publish order, the first published after the cut within 15 s of it, as when the reconnects are
// refused (TestTwoPodsReceiveConnectionLostHandsOverWithin15s). A lease loop that
// blocks reading that state lets its renewals lapse instead of its release landing: the standby
// takes the expired record about 8 s after the cut, and the first message after the cut can reach
// its session more than 15 s after it.
func TestTwoPodsReceiveConnectionLostToADroppingRouteReleasesTheLeaseWithin15s(t *testing.T) {
	// Not parallel: the lease must be released, and every message reach its session, in time.
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a := mpStartPod(t, binary, uri, "pod-a")
	mpWaitActive(t, a, 30*time.Second)
	b := mpStartPod(t, binary, uri, "pod-b")
	mpWaitStandby(t, b, 30*time.Second)
	serving := mpStartNATSSessions(t, uri)
	sessions := []string{"ses_mp_recvhole_one", "ses_mp_recvhole_two"}
	for _, sessionID := range sessions {
		a.registerNATS(t, serving, sessionID)
	}
	publisher := mpConnectPublisher(t, uri)

	stop := publisher.every(100*time.Millisecond, sessions...)
	mpEventually(t, 10*time.Second, "the first messages to arrive", func() bool { return len(publisher.all()) >= 20 })
	var heal, unhole func()
	cut := publisher.quiesce(t, serving, func() {
		unhole = a.relay.blackholeNew()
		heal = a.relay.cutConnection(mpReceiveConnection(a.instance))
	})
	t.Cleanup(func() { unhole(); heal() })

	mpEventually(t, mpHardBound, b.instance+" to take the lease over", b.active)
	publisher.awaitPublishedThrough(t, time.Now().Add(5*time.Second))
	stop()
	if lineWith(a.Output.String(), `"msg":"listener lease released: the receive connection is down"`) == "" {
		t.Fatalf("%s never released the lease for its lost receive connection; its lease lines:\n%s", a.instance,
			mpLinesMatching(a.Output.String(), "lease"))
	}
	messages := publisher.since(cut)
	serving.awaitAll(t, messages, mpHardBound+5*time.Second)
	serving.requireWithin(t, messages, mpHardBound, cut)
	serving.requireOrder(t, messages)
	serving.requireOnce(t, messages)
}

func mpLinesMatching(output, needle string) string {
	var kept []string
	for line := range strings.SplitSeq(output, "\n") {
		if strings.Contains(line, needle) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// The active pod's receive connection is lost again while its reconnect hooks are still running
// from the reconnect before. The relay drops every JetStream stream-info request of the role claim
// bucket on that connection, which the listener's KV rewatch hook - the first of its reconnect
// hooks - makes first, so the hook waits on that request. The connection is cut
// until the pod notices, then healed, so nats.go reconnects in place and the hooks start; a
// second later, with the rewatch still waiting, the connection is cut again on a route that drops
// its packets, its reconnect dials hanging, while the lease connection goes on renewing. The
// holder must release the lease on its own bound and the standby must take it over: every message
// reaches its session once, and every message published after the second cut within 15 s of it
// and in publish order. A client that runs its reconnect hooks on nats.go's callback
// goroutine makes the disconnect of the second cut wait behind the hanging rewatch, the receive
// signal reads up for as long as the hooks take, and the take-over comes long past 15 s.
//
// A run of the hooks is under a context that ends when its
// connection leaves CONNECTED, and a run that ends so is superseded, not failed
// (internal/bus/recovery.go, runReconnectHooks and reportSuperseded): the rewatch does not wait
// out its 10 s request timeout to fail, the role claim cache's open of the role bucket ends at the
// second cut's loss (its request lost with its connection, or its context cancelled), and the
// run's INFO line names that open. That line, which no run has written a second after the
// reconnect, is what proves the rewatch hung through the cut; a build whose hooks return at once
// writes none, and the row fails there.
func TestTwoPodsReceiveConnectionLostWhileItsReconnectHooksHangHandsOverWithin15s(t *testing.T) {
	// Not parallel: every message must reach its session within mpHardBound (15 s).
	uri := mpNATS(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a := mpStartPod(t, binary, uri, "pod-a")
	mpWaitActive(t, a, 30*time.Second)
	b := mpStartPod(t, binary, uri, "pod-b")
	mpWaitStandby(t, b, 30*time.Second)
	serving := mpStartNATSSessions(t, uri)
	sessions := []string{"ses_mp_hookhang_one", "ses_mp_hookhang_two"}
	for _, sessionID := range sessions {
		a.registerNATS(t, serving, sessionID)
	}
	publisher := mpConnectPublisher(t, uri)
	receive := mpReceiveConnection(a.instance)
	named := `name="` + receive + `"`
	reconnects := func() int {
		return strings.Count(mpLinesMatching(a.Output.String(), named), "envoy nats reconnected")
	}
	hungRuns := func() int {
		superseded := mpLinesMatching(mpLinesMatching(a.Output.String(), named),
			"envoy nats reconnect hooks superseded by a newer connection event")
		return strings.Count(superseded, "rewatch role claim cache: open role KV bucket: ")
	}
	hookFailures := func() int {
		return strings.Count(mpLinesMatching(a.Output.String(), named), "envoy nats reconnect hook failed")
	}

	stop := publisher.every(100*time.Millisecond, sessions...)
	mpEventually(t, 10*time.Second, "the first messages to arrive", func() bool { return len(publisher.all()) >= 20 })
	undrop := a.relay.dropRequests(receive, "$JS.API.STREAM.INFO.KV_"+bus.RoleClaimBucket)
	t.Cleanup(undrop)
	before := reconnects()
	var healFirst func()
	publisher.quiesce(t, serving, func() { healFirst = a.relay.cutConnection(receive) })
	t.Cleanup(func() { healFirst() })
	mpEventually(t, 10*time.Second, a.instance+" to notice the first cut", func() bool {
		return strings.Contains(mpLinesMatching(a.Output.String(), named), "envoy nats disconnected")
	})
	healFirst()
	mpEventually(t, 10*time.Second, a.instance+" to reconnect in place", func() bool { return reconnects() > before })
	hungBefore, failedBefore := hungRuns(), hookFailures()
	if testwait.Holds(time.Second, 100*time.Millisecond, func() bool {
		return hungRuns() != hungBefore || hookFailures() != failedBefore
	}) {
		t.Fatalf("%s's reconnect hooks ended within a second of the reconnect, so the row does not cut while they run:\n%s",
			a.instance, mpLinesMatching(a.Output.String(), named))
	}
	if record := publisher.stored(t, bus.ListenerStateBucket, bus.ListenerLeaseKey(mpMachine)); record["holder"] != a.instance || record["released"] == true {
		t.Fatalf("after the reconnect in place the lease record names %v (released %v), want %s holding it",
			record["holder"], record["released"], a.instance)
	}

	var unhole, heal func()
	cut := time.Now()
	unhole = a.relay.blackholeNew()
	heal = a.relay.cutConnection(receive)
	t.Cleanup(func() { unhole(); heal() })
	mpEventually(t, mpHardBound, b.instance+" to take the lease over", b.active)
	taken := time.Since(cut)
	publisher.awaitPublishedThrough(t, time.Now().Add(5*time.Second))
	stop()
	if hungRuns() == hungBefore {
		t.Fatalf("%s's reconnect hooks had not failed by the end of the row: no run the second cut superseded names the rewatch's open of the role bucket, so the rewatch did not hang:\n%s",
			a.instance, mpLinesMatching(a.Output.String(), named))
	}

	all := publisher.since(time.Time{})
	serving.awaitAll(t, all, mpHardBound+10*time.Second)
	serving.requireOnce(t, all)
	messages := publisher.since(cut)
	serving.requireWithin(t, messages, mpHardBound, cut)
	serving.requireOrder(t, messages)
	t.Logf("%s took the lease %s after the second cut, with %s's rewatch hanging; %d messages after it", b.instance,
		taken.Round(time.Millisecond), a.instance, len(messages))
}

type mpLateGrant struct {
	server      *testnats.Granted
	uri         string
	whole       testnats.Grant
	late        string
	granted     string
	grantedSeed string
}

func mpStartLateGrant(t *testing.T) *mpLateGrant {
	t.Helper()
	whole := testnats.ListenerGrant(t, mpMachine)
	lateSeed, late := testnats.User(t)
	grantedSeed, granted := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: late, Grant: withoutBuckets(whole, bus.ListenerStateBucket)},
		testnats.GrantedUser{Public: granted, Grant: whole})
	bustest.ProvisionURL(t, server.AdminURL, 1)
	mpSeeds.Store(server.AdminURL, lateSeed)
	t.Cleanup(func() { mpSeeds.Delete(server.AdminURL) })
	return &mpLateGrant{server: server, uri: server.AdminURL, whole: whole, late: late, granted: granted, grantedSeed: grantedSeed}
}

// leaseJoinTry bounds one try of the listener's lease join: its sends on the listener state
// bucket, each within its request wait, and a second to spare.
const leaseJoinTry = listenerStateOpenSends*listenerStateRequestWait + time.Second

func withoutBuckets(grant testnats.Grant, buckets ...string) testnats.Grant {
	grant.Publish.Allow = slices.DeleteFunc(slices.Clone(grant.Publish.Allow), func(subject string) bool {
		return slices.ContainsFunc(buckets, func(bucket string) bool { return bucketSubject(subject, bucket) })
	})
	return grant
}

func (g *mpLateGrant) grant(t *testing.T) time.Time {
	t.Helper()
	at := time.Now()
	g.server.Regrant(t,
		testnats.GrantedUser{Public: g.late, Grant: g.whole},
		testnats.GrantedUser{Public: g.granted, Grant: g.whole})
	return at
}

func (g *mpLateGrant) grantedEnv() string { return "NATS_NKEY_SEED=" + g.grantedSeed }

func mpRecords(output, msg string) []map[string]any {
	var records []map[string]any
	for line := range strings.SplitSeq(output, "\n") {
		if !strings.Contains(line, msg) {
			continue
		}
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == msg {
			records = append(records, record)
		}
	}
	return records
}

func mpJoined(t *testing.T, pod *mpPod, line string, granted time.Time) time.Time {
	t.Helper()
	return mpJoinedWithin(t, pod, line, granted, 0)
}

func mpJoinedWithin(t *testing.T, pod *mpPod, line string, granted time.Time, rounds time.Duration) time.Time {
	t.Helper()
	var joined time.Time
	mpEventually(t, refusedRetryCap+leaseJoinTry+rounds, pod.instance+" to join the lease once its grant carried the listener state bucket", func() bool {
		records := mpRecords(pod.Output.String(), line)
		if len(records) == 0 {
			return false
		}
		joined = logRecordTime(t, records[0])
		return true
	})
	backoff := refusedRetryFirst
	for _, record := range mpRecords(pod.Output.String(), listenerStateRefusedLine) {
		if logRecordTime(t, record).After(joined) {
			break
		}
		wait, _ := record["retry_in"].(string)
		parsed, err := time.ParseDuration(wait)
		if err != nil {
			t.Fatalf("read the retry_in of %v: %v", record, err)
		}
		backoff = parsed
	}
	if took := joined.Sub(granted); took > backoff+leaseJoinTry+rounds {
		t.Fatalf("%s joined the lease %s after its grant carried the bucket, past the %s wait it was in, a try's %s and its rounds' %s", pod.instance,
			took.Round(time.Millisecond), backoff, leaseJoinTry, rounds)
	}
	t.Logf("%s joined the lease %s after the grant, out of a %s wait", pod.instance, joined.Sub(granted).Round(time.Millisecond), backoff)
	return joined
}

type mpLateGrantRow struct {
	grant     *mpLateGrant
	binary    string
	a         *mpPod
	serving   *mpNATSSession
	sessions  []string
	publisher *mpPublisher
	stop      func()
}

func mpStartLateGrantRow(t *testing.T, name string) *mpLateGrantRow {
	t.Helper()
	grant := mpStartLateGrant(t)
	binary := cmdtest.Build(t, "envoy-listener")
	a := mpStartPod(t, binary, grant.uri, "pod-a")
	mpWaitActive(t, a, 30*time.Second)
	if _, body := a.health(); body.Lease != listenerwire.LeaseUnavailable {
		t.Fatalf("pod-a's /healthz without the grant names lease %q, want %q", body.Lease, listenerwire.LeaseUnavailable)
	}
	serving := mpStartNATSSessions(t, grant.uri)
	sessions := []string{"ses_mp_" + name + "_one", "ses_mp_" + name + "_two", "ses_mp_" + name + "_three", "ses_mp_" + name + "_four"}
	for _, sessionID := range sessions {
		a.registerNATS(t, serving, sessionID)
	}
	publisher := mpConnectPublisher(t, grant.uri)
	stop := publisher.every(100*time.Millisecond, sessions...)
	mpEventually(t, 10*time.Second, "the first 20 messages to reach their sessions", func() bool {
		sent := publisher.all()
		return len(sent) >= 20 && serving.tookAll(sent[:20])
	})
	mpEventually(t, refusedRetryCap+leaseJoinTry, "pod-a to try the listener state bucket again", func() bool {
		return len(mpRecords(a.Output.String(), listenerStateRefusedLine)) > 0
	})
	return &mpLateGrantRow{grant: grant, binary: binary, a: a, serving: serving, sessions: sessions, publisher: publisher, stop: stop}
}

func mpRelayed(t *testing.T, pod *mpPod, want bool, why string) {
	t.Helper()
	for _, record := range mpRecords(pod.Output.String(), "session relays follow the receive-term election") {
		if record["relaying"] == want {
			t.Fatalf("%s %s: %v", pod.instance, why, record)
		}
	}
}

const mpRelayTermRestartLine = "session relay starts again at the ack floor with a new pull: the term its pull was held to ended, and this task serves a term again"

// A pod started before the hub's grant carried the listener state bucket delivers without a lease,
// tries the bucket again, and once an operator applies the grant joins the lease without a
// restart: within the wait it was in between two tries, and one try, of the grant, it takes the
// absent record and keeps the subscription it received on, its queue and its relays as the
// holder's. /healthz drops its lease field and names it active, it subscribes to the durable once
// in all, its relays never stop nor restart a session's consumer, and every message published
// before, during and after the join
// reaches its session exactly once and within 3 s of its publish. Before, the pod opened the
// bucket once, at its start, and ran without a lease until it was restarted; a pod that let its
// subscription go before it took the lease would leave each session its relays' stop and restart
// as a gap.
func TestTwoPodsLeaseTakenOnALateGrantKeepsTheSubscription(t *testing.T) {
	// Not parallel: the join must land within the wait between two of pod-a's tries and one try of the grant.
	row := mpStartLateGrantRow(t, "late_take")
	granted := row.grant.grant(t)
	mpJoined(t, row.a, leaseJoinedHolderLine, granted)
	mpEventually(t, 5*time.Second, "pod-a's /healthz to drop its lease field and name it active", func() bool {
		status, body := row.a.health()
		return status == http.StatusOK && body.Status == listenerwire.HealthHealthy && body.Role == listenerwire.RoleActive && body.Lease == ""
	})
	row.publisher.awaitPublishedThrough(t, time.Now().Add(5*time.Second))
	row.stop()
	if subscribes := len(mpRecords(row.a.Output.String(), "durable receiving")); subscribes != 1 {
		t.Fatalf("pod-a subscribed to the durable %d times across the join, want once: it let its subscription go", subscribes)
	}
	mpRelayed(t, row.a, false, "stopped its session relays across the join")
	if restarts := len(mpRecords(row.a.Output.String(), mpRelayTermRestartLine)); restarts != 0 {
		t.Fatalf("pod-a's session relays restarted %d consumers at their ack floor across the join, want none: their term ended under them", restarts)
	}

	messages := row.publisher.all()
	row.serving.awaitAll(t, messages, 30*time.Second)
	row.serving.requireOnceFor(t, messages, mpQuiet)
	row.serving.requireWithin(t, messages, 3*time.Second, time.Time{})
}

// Once a pod that started without the grant has joined the lease and holds it, a pod started after
// that stands by: /healthz names it a standby throughout, it never subscribes to the durable nor
// relays a session, and the first pod goes on delivering every message exactly once.
func TestTwoPodsLeaseTakenOnALateGrantLeavesALaterPodStandingBy(t *testing.T) {
	// Not parallel: pod-a's join must land within the wait between two of its tries and one try of the grant.
	row := mpStartLateGrantRow(t, "late_standby")
	granted := row.grant.grant(t)
	mpJoined(t, row.a, leaseJoinedHolderLine, granted)
	b := mpStartPod(t, row.binary, row.grant.uri, "pod-b")
	mpWaitStandby(t, b, 30*time.Second)
	var active bool
	if testwait.Holds(5*time.Second, mpPoll, func() bool {
		standby := b.standby()
		active = row.a.active()
		return !standby || !active
	}) {
		status, body := b.health()
		t.Fatalf("with pod-a holding the lease it joined, pod-b's /healthz is %d %v and pod-a active is %v, want pod-b a standby and pod-a active", status, body, active)
	}
	row.stop()
	messages := row.publisher.all()
	row.serving.awaitAll(t, messages, 30*time.Second)
	row.serving.requireOnceFor(t, messages, mpQuiet)
	if subscribes := len(mpRecords(b.Output.String(), "durable receiving")); subscribes != 0 {
		t.Fatalf("pod-b subscribed to the durable %d times beside pod-a's lease", subscribes)
	}
	mpRelayed(t, b, true, "relayed its machine's sessions beside pod-a's lease")
}

// A pod started before its grant carried the listener state bucket delivers without a lease, and a
// pod started after, under a grant that carries it, takes the absent lease and waits out the first
// pod's push binding as a pre-lease build's. Once the first pod's grant carries the bucket too, it
// reads that holder's record: it stops delivering at once, its relays stop and settle, its
// subscription goes and it stands by, and the holder's wait for the binding ends at its next poll,
// so delivery passes to the holder within relayFormerSettle and a poll of the join, the join itself
// coming within the first pod's wait and one try of the grant. Every message reaches its session
// exactly once. Before, the first pod ran without a lease for good and the holder never received.
func TestTwoPodsLeaseHeldElsewhereOnALateGrantHandsDeliveryToItsHolder(t *testing.T) {
	// Not parallel: pod-b must receive within relayFormerSettle, a refusedRetryFirst and a second of pod-a's join.
	row := mpStartLateGrantRow(t, "late_yield")
	b := mpStartLateGrantHolder(t, row)
	granted := row.grant.grant(t)
	joined := mpJoined(t, row.a, leaseJoinedStandbyLine, granted)
	handOver := relayFormerSettle + refusedRetryFirst + time.Second
	receiving := mpReceiving(t, b, handOver+5*time.Second)
	if handed := receiving.Sub(joined); handed > handOver {
		t.Fatalf("pod-b received the durable %s after pod-a joined the lease, past relayFormerSettle and a poll (%s)", handed.Round(time.Millisecond), handOver)
	}
	mpWaitActive(t, b, 10*time.Second)
	mpWaitStandby(t, row.a, 10*time.Second)
	row.publisher.awaitPublishedThrough(t, time.Now().Add(5*time.Second))
	row.stop()

	messages := row.publisher.all()
	row.serving.awaitAll(t, messages, 30*time.Second)
	row.serving.requireOnceFor(t, messages, mpQuiet)
	t.Logf("delivery passed to pod-b %s after pod-a joined the lease; %d messages, each taken once", receiving.Sub(joined).Round(time.Millisecond), len(messages))
}

func mpStartLateGrantHolder(t *testing.T, row *mpLateGrantRow) *mpPod {
	t.Helper()
	b := mpStartPod(t, row.binary, row.grant.uri, "pod-b", row.grant.grantedEnv())
	mpEventually(t, 60*time.Second, "pod-b to take the lease and wait out pod-a's push binding", func() bool {
		return len(mpRecords(b.Output.String(), "durable is push-bound by a subscriber without the lease; waiting for its binding to end")) > 0
	})
	return b
}

func mpReceiving(t *testing.T, pod *mpPod, within time.Duration) time.Time {
	t.Helper()
	var receiving time.Time
	mpEventually(t, within, pod.instance+" to receive the durable", func() bool {
		records := mpRecords(pod.Output.String(), "durable receiving")
		if len(records) == 0 {
			return false
		}
		receiving = logRecordTime(t, records[0])
		return true
	})
	return receiving
}

const mpDecisionGrace = 100 * time.Millisecond

const mpReceiveHoldBound = 1900 * time.Millisecond

// The rule a pod that delivered without a lease stops forwarding by once its join reads another
// pod's record (durableReceiver.joinTerm): from that decision on, nothing it takes is forwarded or
// acked. One frame to each session is in the first pod's hands across the decision - the session
// answers it received and never done (mpNATSSession.withhold), so it stays unacknowledged
// at its consumer's floor - and the holder therefore restarts each consumer at that floor
// (bus.SessionConsumers.KeepListed keeps none with a message unacknowledged), sending again every
// frame above it. A frame the session answered above a held one before the decision may so come
// twice: the repeat the README's "When a session can see a message twice" states
// (sessionRelays.settleStoppedFrames). One the first pod forwarded after its decision would come
// twice as well. So every message published from mpDecisionGrace (100 ms) after the decision on
// reaches its session exactly once, and none more than twice: the grace is the relays' stop
// behind the decision's line, 1.03 ms at most across 10 runs, and a margin for the publisher's
// stamp (mpDecisionGrace). A message published inside it may be one the first pod took before its
// relays stopped, which comes twice as the repeat above does. The holder's restart deletes each
// consumer and creates it again, which must come after the consumer's state is stored
// (awaitSessionConsumerStored), so the row holds the holder's receive connection until it is: the
// holder cannot read the first pod's binding gone, and restart, before.
func TestTwoPodsLeaseHeldElsewhereOnALateGrantForwardsNothingPastItsDecision(t *testing.T) {
	// Not parallel: pod-b's receive connection must be cut within relayFormerSettle of pod-a's decision.
	row := mpStartLateGrantRow(t, "late_fence")
	b := mpStartLateGrantHolder(t, row)
	var held []<-chan struct{}
	for _, sessionID := range row.sessions {
		held = append(held, row.serving.withhold(sessionID))
	}
	for index, arrived := range held {
		select {
		case <-arrived:
		case <-time.After(10 * time.Second):
			t.Fatalf("no frame to %s arrived to hold within 10 s", row.sessions[index])
		}
	}
	granted := row.grant.grant(t)
	joined := mpJoined(t, row.a, leaseJoinedStandbyLine, granted)
	heal := b.relay.cutConnection(mpReceiveConnection(b.instance))
	cut := time.Now()
	t.Cleanup(heal)
	if late := cut.Sub(joined); late >= relayFormerSettle {
		t.Fatalf("pod-b's receive connection was cut %s after pod-a's decision, not within relayFormerSettle (%s), when pod-a's subscription may have gone: pod-b may have read the binding gone before the consumers were stored",
			late.Round(time.Millisecond), relayFormerSettle)
	}
	whole, failed := relayHandOverLines(relayCancelTermEnded)
	for _, sessionID := range row.sessions {
		mpEventually(t, 10*time.Second, row.a.instance+"'s relay of "+sessionID+" to hand its frames back", func() bool {
			output := row.a.Output.String()
			for _, record := range slices.Concat(mpRecords(output, whole), mpRecords(output, failed), mpRecords(output, relayHandOverPastBoundLine)) {
				if record["session_id"] == sessionID && record["reason"] == relayCancelTermEnded.String() {
					return true
				}
			}
			return false
		})
		awaitSessionConsumerStored(t, row.publisher.client.Conn, sessionID)
	}
	heal()
	if hold := time.Since(cut); hold >= mpReceiveHoldBound {
		t.Fatalf("pod-b's receive connection was held %s, not within mpReceiveHoldBound (%s): pod-b may have read it lost, reconnected and lost receive for its lease",
			hold.Round(time.Millisecond), mpReceiveHoldBound)
	}
	mpReceiving(t, b, 30*time.Second)
	mpWaitActive(t, b, 10*time.Second)
	row.publisher.awaitPublishedThrough(t, time.Now().Add(5*time.Second))
	row.stop()

	messages := row.publisher.all()
	row.serving.awaitAll(t, messages, 30*time.Second)
	after := row.publisher.since(joined.Add(mpDecisionGrace))
	var counts map[string]int
	if testwait.Holds(mpQuiet, 100*time.Millisecond, func() bool {
		counts = row.serving.counts()
		return slices.ContainsFunc(messages, func(m mpMessage) bool { return counts[m.event] > 2 }) ||
			slices.ContainsFunc(after, func(m mpMessage) bool { return counts[m.event] != 1 })
	}) {
		for _, m := range messages {
			if counts[m.event] > 2 {
				t.Fatalf("%s to %s reached it %d times, want at most twice", m.event, m.session, counts[m.event])
			}
		}
		row.serving.requireOnce(t, after)
	}
	stopped := time.Duration(-1)
	for _, record := range mpRecords(row.a.Output.String(), "session relays follow the receive-term election") {
		if at := logRecordTime(t, record); record["relaying"] == false && !at.Before(joined) {
			stopped = at.Sub(joined)
			break
		}
	}
	var forwarded time.Time
	for _, m := range messages {
		if counts[m.event] == 2 && m.published.After(forwarded) {
			forwarded = m.published
		}
	}
	t.Logf("pod-a's relays stopped %s after its decision, and the last message it forwarded, one that came twice, was published %s from it",
		stopped, forwarded.Sub(joined).Round(time.Millisecond))
	row.serving.requireOnce(t, after)
	t.Logf("%d messages published from mpDecisionGrace past pod-a's decision on, each taken once", len(after))
}

const mpRoleLaneConnection = "envoy-role-lane"

// A role message the first pod forwarded while it delivered without a lease is recorded in its own
// ledger alone, which the machine's shared one does not see after the join (dedupe.Joining), so a
// sender that sends it again once the holder of the lease is the only role-lane member left has
// the holder forward it again with no pair in the shared ledger. The stream stores that forward
// once all the same: each forward to the role's holder carries one Nats-Msg-Id however often it is
// sent (roleForward.msgID, bus.ForwardMsgID), within the stream's duplicate window
// (streamDuplicateWindow, 72 h), so the holder's session takes the message once. Role messages are
// not stored (the stream's subjects capture no notifications.role.>), so a sender's repeat is the
// repeat a role message meets; the row puts each send on one pod's role lane by dropping the
// other's (listenerRelay.dropConnection).
func TestTwoPodsLeaseHeldElsewhereOnALateGrantStoresARepeatedRoleForwardOnce(t *testing.T) {
	row := mpStartLateGrantRow(t, "late_role")
	holder, role := row.sessions[0], "reviewer"
	row.a.setRole(t, holder, role)
	b := mpStartLateGrantHolder(t, row)
	event := "evt-mp-role-repeat"
	item := contracts.Envelope{
		EventID:        event,
		Source:         "agent",
		SourceEventID:  event,
		Topic:          contracts.RoleTopicPrefix + role,
		DedupeKey:      "multiprocess." + event,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "multiprocess role message mp-event=" + event,
		TraceID:        "trace-" + event,
	}
	forwards := func(pod *mpPod) int {
		count := 0
		for _, record := range mpRecords(pod.Output.String(), "listener role forwarded") {
			if record["event_id"] == event {
				count++
			}
		}
		return count
	}
	waitRoleSubscribers := func(want int) {
		mpEventually(t, 10*time.Second, fmt.Sprintf("NATS to list %d role-lane subscribers for %s", want, item.Topic), func() bool {
			return len(testnats.Subscriptions(t, row.publisher.client.Conn, item.Topic)) == want
		})
	}

	waitRoleSubscribers(2)
	healB := b.relay.dropConnection(mpRoleLaneConnection)
	t.Cleanup(healB)
	waitRoleSubscribers(1)
	if err := row.publisher.client.Publish(item); err != nil {
		t.Fatalf("send the role message: %v", err)
	}
	mpEventually(t, 10*time.Second, "pod-a's role lane to forward the role message and its holder to take it", func() bool {
		return forwards(row.a) > 0 && row.serving.counts()[event] == 1
	})
	healB()

	granted := row.grant.grant(t)
	mpJoined(t, row.a, leaseJoinedStandbyLine, granted)
	mpReceiving(t, b, 30*time.Second)
	mpWaitActive(t, b, 30*time.Second)
	waitRoleSubscribers(2)
	healA := row.a.relay.dropConnection(mpRoleLaneConnection)
	defer healA()
	waitRoleSubscribers(1)
	before := forwards(b)
	if err := row.publisher.client.Publish(item); err != nil {
		t.Fatalf("send the role message again: %v", err)
	}
	mpEventually(t, 10*time.Second, "pod-b's role lane to forward the role message sent again", func() bool {
		return forwards(b) > before
	})
	row.stop()
	var took int
	if testwait.Holds(mpQuiet, 100*time.Millisecond, func() bool {
		took = row.serving.counts()[event]
		return took != 1
	}) {
		t.Fatalf("%s took the role message %s %d times, want once: pod-b's forward of it was stored again", holder, event, took)
	}
}

// A pod that delivered without a lease, whose join meets the record of a holder that has since
// died (killed while it waited out this pod's binding), takes that record and keeps the
// subscription it received on: the join's first rounds read the record unchanged for a full
// leaseTTL, as any standby's reads do, and take it as expired (lease.Contend), and the pod logs
// leaseJoinedHolderLine and never leaseJoinedStandbyLine. So it holds the lease within the wait it
// was in, one try of the grant, leaseTTL, a standby poll and a second. The term must settle, so it
// holds what it receives on that subscription (durableReceiver.adopt); the dead holder never
// received, so every outstanding message is already in this pod's hands or is a copy this pod
// holds for its session's consumer (consumerCopyHold), which the hold counts as in hand
// (durableReceiver.copiesHeld), and the hold ends settled, not at its cap, within a second of the
// take. It subscribes to the durable once in all, its relays never stop nor restart a session's
// consumer, and every message reaches its session exactly once and within 3 s of its publish.
// Before, the join stood down at its first read of that record: the pod ended the term it received
// on, and its lease took the record a leaseTTL later and settled for up to an ack wait, so the
// messages the ended term held came back at their ack wait, after newer ones. And before the hold
// counted the pod's own held copies, every copy it held in the 9 s before the take was outstanding
// beyond its hands, and the hold ran to its 7 s cap.
func TestTwoPodsLeaseHeldByADeadPodOnALateGrantIsTakenWhenItExpires(t *testing.T) {
	// Not parallel: the join must take the dead holder's record within the wait between two of pod-a's tries, one try of the grant, leaseTTL, a standby poll and a second.
	row := mpStartLateGrantRow(t, "late_expired")
	b := mpStartLateGrantHolder(t, row)
	b.kill(t)
	granted := row.grant.grant(t)
	joined := mpJoinedWithin(t, row.a, leaseJoinedHolderLine, granted, leaseTTL+leaseStandbyPoll+time.Second)
	if record := mpRecords(row.a.Output.String(), leaseJoinedHolderLine)[0]; record["lease"] != leaseTakenExpired.String() {
		t.Fatalf("pod-a joined the lease taking it from %v, want the dead holder's expired record: %v", record["lease"], record)
	}
	var taken, settled time.Time
	mpEventually(t, 5*time.Second, "pod-a's settle hold to end", func() bool {
		output := row.a.Output.String()
		takes, ends := mpRecords(output, "listener lease acquired"), mpRecords(output, "settle hold ended; delivering the held messages in stream order")
		if len(takes) == 0 || len(ends) == 0 {
			return false
		}
		if takes[0]["from"] != leaseTakenExpired.String() || ends[0]["outcome"] != "settled" {
			t.Fatalf("pod-a took the lease %v and its settle hold ended %v, want taken over the expired record and settled", takes[0], ends[0])
		}
		taken, settled = logRecordTime(t, takes[0]), logRecordTime(t, ends[0])
		return true
	})
	if held := settled.Sub(taken); held > time.Second {
		t.Fatalf("pod-a's settle hold ended %s after it took the expired record, want within a second: nothing was outstanding outside its hands", held.Round(time.Millisecond))
	}
	t.Logf("pod-a took the dead holder's expired record and joined the lease %s after the grant; its settle hold ended %s after the take",
		joined.Sub(granted).Round(time.Millisecond), settled.Sub(taken).Round(time.Millisecond))
	mpWaitActive(t, row.a, 10*time.Second)
	row.publisher.awaitPublishedThrough(t, time.Now().Add(5*time.Second))
	row.stop()
	output := row.a.Output.String()
	if records := mpRecords(output, leaseJoinedStandbyLine); len(records) != 0 {
		t.Fatalf("pod-a logged %q across the join, want none: %v", leaseJoinedStandbyLine, records)
	}
	if subscribes := len(mpRecords(output, "durable receiving")); subscribes != 1 {
		t.Fatalf("pod-a subscribed to the durable %d times across the join, want once: it let its subscription go", subscribes)
	}
	mpRelayed(t, row.a, false, "stopped its session relays across the join")
	if restarts := len(mpRecords(output, mpRelayTermRestartLine)); restarts != 0 {
		t.Fatalf("pod-a's session relays restarted %d consumers at their ack floor across the join, want none: their term ended under them", restarts)
	}

	messages := row.publisher.all()
	row.serving.awaitAll(t, messages, 30*time.Second)
	row.serving.requireOnceFor(t, messages, mpQuiet)
	row.serving.requireWithin(t, messages, 3*time.Second, time.Time{})
}
