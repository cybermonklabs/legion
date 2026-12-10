//go:build odatrace && handovercause

// The cause read of TestAHandOverReturnsFramesSentAtTheSameInstantInStreamOrder: it runs that
// row's sequence with the next owner's pull request ordered against the hand-over's naks at the
// server, in one of two ways, and records what the server did with each.
//
//   - Case A holds the next owner's pull request at the server, before the consumer takes it
//     (the pull.request point), until the server has handled every hand-over nak and made the
//     redelivery attempt that finds no waiting request with interest.
//   - Case B waits, before the hand-over, for the server to report that request waiting beside
//     the relay's own (consumer info's NumWaiting).
//
// Each run logs, on lines that begin "CAUSE", the order the relay sent its naks, the order the
// server took and handled them, where the next owner's pull request was queued against them,
// every delivery attempt with the consumer's redelivery queue and waiting requests as they stood,
// the order the next owner received the frames, and whether the row's order assertion held; then
// it applies that row's assertions unchanged.
//
// The server points other than ack.process are this directory's testdata/handover_cause/consumer.patch,
// which goes on top of the forced-order hooks of internal/testnats/testdata/hooked/v2.15.1, so
// neither the plain build nor scripts/forced-order.sh compiles this file (the handovercause tag).
// testdata/handover_cause/run.sh builds that server and runs one go test.

package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The points the cause read follows. consumer.patch reports every one but ack.process, which is
// the forced-order hooks' own (an acknowledgement the consumer took off its ack queue).
const (
	// causePullRequest is a pull request the consumer took off its request queue, before it
	// reads it; no lock is held there, so a hold parks only that consumer's pull requests.
	causePullRequest testnats.Point = "pull.request"
	// causePullWaiting is a pull request the consumer added to its waiting requests.
	causePullWaiting testnats.Point = "pull.waiting"
	// causeNakQueued, causeNakDropped and causeNakDelayed are a nak the consumer handled: put on
	// its redelivery queue, ignored, or given a delay.
	causeNakQueued  testnats.Point = "nak.queued"
	causeNakDropped testnats.Point = "nak.dropped"
	causeNakDelayed testnats.Point = "nak.delayed"
	// causeDeliveryAttempt is the delivery loop's attempt to deliver a message it took: to a
	// waiting request, or, finding none with interest, back on its queue.
	causeDeliveryAttempt testnats.Point = "delivery.attempt"
	// causeWaitingDropped is a waiting request the consumer removed: expired or with no interest.
	causeWaitingDropped testnats.Point = "waiting.dropped"
	causeAckProcess     testnats.Point = "ack.process"
)

// causeRequeued is the delivery.attempt outcome of a redelivery that found no waiting request
// with interest: the message goes to the tail of the redelivery queue.
const causeRequeued = "back on the redelivery queue's tail"

func TestHandOverCauseAPullHeldUntilTheServerHandledEveryNak(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook), a process-wide
	// CompareAndSwap that refuses a second test hooking the server at once.
	runHandOverCause(t, true)
}

func TestHandOverCauseBPullWaitingBeforeTheHandOver(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook), a process-wide
	// CompareAndSwap that refuses a second test hooking the server at once.
	runHandOverCause(t, false)
}

// runHandOverCause runs the row's sequence: case A when gated, else case B (the file's doc).
func runHandOverCause(t *testing.T, gated bool) {
	label := "B"
	if gated {
		label = "A"
	}
	rig, fake := newRelayRigOnFakeClock(t)
	hooks := testnats.Hook(t)
	now := fake.Now()

	sessionID := "ses_relay_tied_" + id.New()
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no consumer name for %s", sessionID)
	}
	ofConsumer := testnats.Consumer(name)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	const held = 16
	items := make([]contracts.Envelope, 0, held)
	stored := make([]uint64, 0, held)
	for range held {
		item, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		items = append(items, item)
		stored = append(stored, seq)
	}
	frames := standIn.receive(t, held)
	requireFrames(t, frames, items...)
	sent := &sentNaks{}
	for _, frame := range frames {
		withHeldRelayFrame(t, rig, frame, func(held *relayFrame) {
			if !held.sentAt.Equal(now) {
				t.Fatalf("seq %d was stamped %s, want the same fake time as every frame: %s", frame.seq, held.sentAt, now)
			}
			held.acker = seqNak{SessionAcker: held.acker, seq: frame.seq, sent: sent}
		})
	}
	fake.AwaitArmedAt(t, "the pull's receipt deadline", now.Add(relayReceiptWait))

	// Every pull request of the consumer so far is the relay's: one pull's requests all name its
	// inbox.
	relay := map[string]bool{}
	for _, e := range hooks.Events(causePullRequest, ofConsumer) {
		relay[e.Subject] = true
	}
	if len(relay) == 0 {
		t.Fatalf("the server reported no pull request of the relay's for consumer %s", name)
	}
	notTheRelays := testnats.Where("not a pull request of the relay's", func(e testnats.Event) bool { return !relay[e.Subject] })

	ctx := testwait.Context(t)
	before, err := rig.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	t.Logf("CAUSE case %s: before the next owner's pull the server reports NumWaiting %d, NumAckPending %d", label, before.NumWaiting, before.NumAckPending)

	var gate *testnats.Hold
	if gated {
		gate = hooks.Hold(causePullRequest, ofConsumer, notTheRelays)
	}
	start := hooks.Mark()
	pull, err := rig.consumers.Pull(ctx, sessionID)
	if err != nil {
		t.Fatalf("pull the session's consumer as its next owner: %v", err)
	}
	defer pull.Stop()
	if !gated {
		testwait.Until(t, "the server to report the next owner's pull request waiting beside the relay's", func() (string, bool) {
			info, err := rig.consumers.Info(ctx, sessionID)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("NumWaiting %d", info.NumWaiting), info.NumWaiting == before.NumWaiting+1
		})
		t.Logf("CAUSE case B: the server reports NumWaiting %d before the hand-over; its waiting request: %s",
			before.NumWaiting+1, hooks.Await(t, causePullWaiting, ofConsumer, notTheRelays))
	}
	handOver := hooks.Mark()
	rig.relays.setOwned(false)
	if gated {
		last := handOver
		for range held {
			last = hooks.Await(t, causeNakQueued, ofConsumer, testnats.After(last)).N
		}
		attempt := hooks.Await(t, causeDeliveryAttempt, ofConsumer, testnats.After(handOver),
			testnats.Where("a redelivery that found no waiting request", func(e testnats.Event) bool { return strings.Contains(e.Kind, causeRequeued) }))
		reached := gate.Reached(t)
		t.Logf("CAUSE case A: the server handled the %d naks (the last at #%d) and made the attempt #%d with the next owner's request held at #%d; releasing it at #%d",
			held, last, attempt.N, reached.N, hooks.Mark())
		gate.Release()
	}

	got := make([]bus.SessionMessage, 0, held)
	var pullErr error
	for range held {
		msg, err := pull.Next(ctx)
		if err != nil {
			pullErr = err
			break
		}
		got = append(got, msg)
	}
	logHandOverCause(t, label, hooks, start, name, relay, sent.all(), stored, got)
	if pullErr == nil {
		awaitLogLine(t, rig, "session relay stopped;")
		t.Logf("CAUSE hand-over line: %v", handOverLineNaming(t, rig.harness.logs.String(), sessionID))
	}

	for i, want := range stored {
		if i == len(got) {
			t.Fatalf("pull returned %d of %d frames after hand-over: %v", i, held, pullErr)
		}
		msg := got[i]
		if msg.StreamSeq != want {
			t.Fatalf("frames stamped at the same instant came back out of stream order: frame %d was seq %d, want %d", i+1, msg.StreamSeq, want)
		}
		if msg.Delivered != 2 {
			t.Fatalf("seq %d came back as delivery %d, want its second delivery", msg.StreamSeq, msg.Delivered)
		}
	}
}

// logHandOverCause writes the run's record: the summary lines, then every event of the consumer
// the server reported from start on, in the order the server reported them. stored is the
// messages' stream order, which the row's assertion holds the next owner's order to.
func logHandOverCause(t *testing.T, label string, hooks *testnats.Hooks, start int, name string, relay map[string]bool, sent, stored []uint64, got []bus.SessionMessage) {
	t.Helper()
	ofConsumer := testnats.Consumer(name)
	after := testnats.After(start)
	ackPrefix := "$JS.ACK." + bus.Stream + "." + name + "."
	acks := hooks.Events(causeAckProcess, after,
		testnats.Where("an acknowledgement of consumer "+name, func(e testnats.Event) bool { return strings.HasPrefix(e.Subject, ackPrefix) }))
	var timeline []testnats.Event
	timeline = append(timeline, acks...)
	for _, point := range []testnats.Point{causePullRequest, causePullWaiting, causeNakQueued, causeNakDropped, causeNakDelayed, causeDeliveryAttempt, causeWaitingDropped} {
		timeline = append(timeline, hooks.Events(point, ofConsumer, after)...)
	}
	slices.SortFunc(timeline, func(a, b testnats.Event) int { return cmp.Compare(a.N, b.N) })

	names := map[string]string{}
	for inbox := range relay {
		names[inbox] = "RELAY"
		t.Logf("CAUSE case %s: the relay's pull requests reply on %s", label, inbox)
	}
	var owner []testnats.Event
	for _, e := range hooks.Events(causePullRequest, ofConsumer, after) {
		if !relay[e.Subject] {
			owner = append(owner, e)
			names[e.Subject] = "NEXT-OWNER"
		}
	}
	for _, e := range owner {
		t.Logf("CAUSE case %s: the next owner's pull request replies on %s", label, e.Subject)
	}
	readable := func(text string) string {
		for inbox, who := range names {
			text = strings.ReplaceAll(text, inbox, who)
		}
		return text
	}

	t.Logf("CAUSE case %s: naks the relay sent (client, in call order): %v", label, sent)
	t.Logf("CAUSE case %s: acks the server took off the consumer's ack queue (ack.process): %v", label, seqsOf(acks))
	naks := hooks.Events(causeNakQueued, ofConsumer, after)
	t.Logf("CAUSE case %s: naks the server put on the redelivery queue (nak.queued): %v", label, seqsOf(naks))
	for _, point := range []testnats.Point{causeNakDropped, causeNakDelayed} {
		if other := hooks.Events(point, ofConsumer, after); len(other) > 0 {
			t.Logf("CAUSE case %s: naks at %s: %v", label, point, seqsOf(other))
		}
	}
	var waiting []testnats.Event
	for _, e := range hooks.Events(causePullWaiting, ofConsumer, after) {
		if !relay[e.Subject] {
			waiting = append(waiting, e)
		}
	}
	if len(naks) > 0 {
		first, last := naks[0].N, naks[len(naks)-1].N
		for _, e := range owner {
			t.Logf("CAUSE case %s: the next owner's pull request reached the consumer at #%d; the naks were handled at #%d..#%d", label, e.N, first, last)
		}
		for _, e := range waiting {
			where := "between the naks"
			switch {
			case e.N < first:
				where = "before every nak"
			case e.N > last:
				where = "after every nak"
			}
			t.Logf("CAUSE case %s: the next owner's pull request was queued as waiting at #%d, %s", label, e.N, where)
		}
	}
	for _, e := range hooks.Events(causeDeliveryAttempt, ofConsumer, after) {
		if strings.Contains(e.Kind, causeRequeued) {
			t.Logf("CAUSE case %s: redelivery attempt #%d of seq %d found no waiting request with interest (%s); after it: %s", label, e.N, e.Seq, e.Kind, readable(e.Path))
		}
	}
	received := make([]string, len(got))
	for i, msg := range got {
		received[i] = fmt.Sprintf("%d/%d", msg.StreamSeq, msg.Delivered)
	}
	t.Logf("CAUSE case %s: the next owner received (stream seq/delivery): %v", label, received)
	assertion := "held"
	for i, msg := range got {
		if msg.StreamSeq != stored[i] {
			assertion = fmt.Sprintf("failed: frame %d was seq %d, want %d", i+1, msg.StreamSeq, stored[i])
			break
		}
	}
	if len(got) < len(stored) {
		assertion += fmt.Sprintf(" (only %d of %d frames came back)", len(got), len(stored))
	}
	t.Logf("CAUSE case %s: the row's order assertion (frame %%d was seq %%d, want %%d): %s", label, assertion)

	t.Logf("CAUSE case %s: timeline of consumer %s from #%d (RELAY and NEXT-OWNER name the two pull requests' reply subjects):", label, name, start+1)
	for _, e := range timeline {
		line := fmt.Sprintf("#%d %s", e.N, e.Point)
		if e.Seq != 0 {
			line += fmt.Sprintf(" seq=%d", e.Seq)
		}
		if e.Point != causeAckProcess && e.Subject != "" {
			line += " request=" + readable(e.Subject)
		}
		if e.Kind != "" {
			line += " (" + e.Kind + ")"
		}
		if e.Path != "" {
			line += " " + readable(e.Path)
		}
		t.Logf("CAUSE   %s", line)
	}
}

func seqsOf(events []testnats.Event) []uint64 {
	seqs := make([]uint64, len(events))
	for i, e := range events {
		seqs[i] = e.Seq
	}
	return seqs
}

// sentNaks is the order a relay sent its naks in, by stream sequence.
type sentNaks struct {
	mu   sync.Mutex
	seqs []uint64
}

func (s *sentNaks) all() []uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seqs)
}

// seqNak records the stream sequence of its frame's message as the relay sends its nak, then sends
// it on the frame's own acker.
type seqNak struct {
	bus.SessionAcker
	seq  uint64
	sent *sentNaks
}

func (a seqNak) NakWithDelay(delay time.Duration) error {
	a.sent.mu.Lock()
	a.sent.seqs = append(a.sent.seqs, a.seq)
	a.sent.mu.Unlock()
	return a.SessionAcker.NakWithDelay(delay)
}
