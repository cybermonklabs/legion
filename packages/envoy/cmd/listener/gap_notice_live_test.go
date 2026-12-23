package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pacedBeat registers sessions again at their listeners every period, as their plugins' heartbeats
// do, so a session bucket whose records live a short ENVOY_SESSION_MAX_AGE keeps the record of
// every session the test keeps beating. A round holds the lock while it posts, so once drop
// returns no beat of the dropped session is in flight and its record lapses a record age later.
type pacedBeat struct {
	mu    sync.Mutex
	beats map[string]pacedRegistration
}

// pacedRegistration is one session's beat: its registration body, posted to the listener on port.
type pacedRegistration struct {
	port int
	body string
}

// startPacedBeat starts the beats, every period until the test ends.
func startPacedBeat(t *testing.T, period time.Duration) *pacedBeat {
	t.Helper()
	b := &pacedBeat{beats: map[string]pacedRegistration{}}
	ctx, stop := context.WithCancel(testwait.Context(t))
	client := newListenerTestHTTPClient(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(period)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			b.mu.Lock()
			for sessionID, beat := range b.beats {
				if status, err := beatRegistration(ctx, client, beat.port, beat.body); (err != nil || status != http.StatusOK) && ctx.Err() == nil {
					t.Errorf("a heartbeat of %s to port %d answered %d: %v", sessionID, beat.port, status, err)
				}
			}
			b.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the paced heartbeats to end", done)
	})
	return b
}

// set makes body at port sessionID's beat.
func (b *pacedBeat) set(sessionID string, port int, body string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.beats[sessionID] = pacedRegistration{port: port, body: body}
}

// move sends every beat that goes to the listener on port from to the listener on port to, as a
// session's plugin turns to another listener when the one it used ends.
func (b *pacedBeat) move(from, to int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for sessionID, beat := range b.beats {
		if beat.port == from {
			b.beats[sessionID] = pacedRegistration{port: to, body: beat.body}
		}
	}
}

// drop ends the beats of sessionIDs.
func (b *pacedBeat) drop(sessionIDs ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, sessionID := range sessionIDs {
		delete(b.beats, sessionID)
	}
}

// registerAnswer posts body to the listener on port as the session's registration and returns the
// answer, failing the test on any status but 200: a row that reads an answer's gap reads the one
// answer the session was sent.
func registerAnswer(t *testing.T, port int, body string) subscribeAnswer {
	t.Helper()
	status, raw := callListener(t, port, http.MethodPost, "/v1/interests/subscribe", body)
	if status != http.StatusOK {
		t.Fatalf("the registration %s answered %d: %s", body, status, raw)
	}
	answer := subscribeAnswer{raw: raw}
	if err := json.Unmarshal([]byte(raw), &answer); err != nil || answer.Delivery == nil || answer.Delivery.Gap == nil {
		t.Fatalf("the registration %s answered %s, with no delivery gap (%v)", body, raw, err)
	}
	return answer
}

// storeFor stores a message carrying text on subject through the test's own connection and
// returns its stream sequence, as the stream's acknowledgement names it.
func storeFor(t *testing.T, publisher *bus.Client, subject, text string) uint64 {
	t.Helper()
	ack, err := publisher.JS().Publish(subject, marshalListenerEnvelope(t, newEnvelope("agent", subject, text)), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store %q on %s: %v", text, subject, err)
	}
	return ack.Sequence
}

// streamFirstSeq is the first sequence the stream holds, as the test's own connection reads it.
func streamFirstSeq(t *testing.T, publisher *bus.Client) uint64 {
	t.Helper()
	info, err := publisher.JS().StreamInfo(bus.Stream, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return info.State.FirstSeq
}

// stepPresence steps the listener's presence observer one cycle on the observation build's clock:
// it moves the clock to the observer's next tick and waits for the observer to arm the tick after
// it, which it does once the cycle's work is done (clock.Ticker.Next).
func stepPresence(t *testing.T, control *listenertest.Control) {
	t.Helper()
	clock := control.Clock(t)
	if len(clock.Armed) == 0 {
		t.Fatalf("the listener's controlled clock has no timer armed for the presence observer: %+v", clock)
	}
	due := slices.MinFunc(clock.Armed, func(a, b time.Time) int { return a.Compare(b) })
	control.SetClock(t, due)
	next := due.Add(presenceInterval)
	testwait.Until(t, "the presence observer to finish the cycle due at "+due.String(), func() ([]time.Time, bool) {
		armed := control.Clock(t).Armed
		return armed, slices.ContainsFunc(armed, next.Equal)
	})
}

// gapRecordAge is the session bucket's record age the gap row runs with (ENVOY_SESSION_MAX_AGE):
// short, so a session whose heartbeats stop lapses within the row, and far above the paced
// heartbeat's period and above what one registration and its first frames take. It is the least
// age the listener can set: the bucket keeps its 2-minute duplicate window, and NATS refuses a
// maximum age below that window.
const gapRecordAge = 2 * time.Minute

// gapCompleted is how many messages each gap case's session completes before it goes away, so its
// consumer's acknowledgement floor is above 0.
const gapCompleted = 2

// gapBystander is the session id of the other subject the gap row stores messages on, which no
// session of the row follows.
const gapBystander = "ses_gap_bystander"

// gapCase is one of D12's G cases: a session that sends a resume point or none, what its answer,
// its first frame after it registers again, and the gap count must say, and what the row records
// of it.
type gapCase struct {
	name   string
	id     string
	resume bool
	// answer, frame and count are what the case must observe: the answer's delivery.gap, the
	// first frame's Envoy-Gap (no frame follows where kept is empty) and the gap count's growth.
	answer, frame bool
	count         float64

	standIn *listenertest.StandIn
	// wrote is the highest stream sequence the session completed, the resume point it sends, and
	// setup the lowest.
	wrote, setup uint64
	// kept is the text of each message owed to the session that the stream keeps, in stream
	// order, and removed of each that the row removes from it.
	kept, removed []string
}

// body is the case's registration body when it comes back: with its resume point on streamID, or
// with none.
func (c *gapCase) body(streamID string) string {
	if c.resume {
		return consumerResumeRegistration(c.id, "epoch-1", streamID, c.wrote)
	}
	return consumerRegistration(c.id, "epoch-1")
}

// owe stores a message owed to the case's session while it is away, kept or removed by the row,
// and returns its sequence.
func (c *gapCase) owe(t *testing.T, publisher *bus.Client, label string, kept bool) uint64 {
	t.Helper()
	text := label + " owed to " + c.id
	if kept {
		c.kept = append(c.kept, text)
	} else {
		c.removed = append(c.removed, text)
	}
	return storeFor(t, publisher, contracts.LegacyAgentSubject(c.id), text)
}

// next is the case's next frame, failing the test where it carries a message the row removed.
func (c *gapCase) next(t *testing.T) listenertest.Frame {
	t.Helper()
	frame := c.standIn.Next(t)
	for _, text := range c.removed {
		if strings.Contains(string(frame.Msg.Data), text) {
			t.Errorf("%s: the session was sent %q, which the row removed from the stream", c.name, text)
		}
	}
	return frame
}

// comesBack registers the case's session again at the listener, with a stand-in of its own, and
// fails the test where the answer's gap, the first frame's mark or the gap count's growth is not
// the case's. Each kept message must reach the session, the first of them first.
func (c *gapCase) comesBack(t *testing.T, listener *listenertest.Listener, uri, streamID string) {
	t.Helper()
	c.standIn.Close()
	c.standIn = listenertest.StartStandIn(t, testnats.Connect(t, uri), c.id, listenertest.Done)
	gaps := processSeries(t, listener, outcomeSeries(outcomeGap))
	sent := processSeries(t, listener, outcomeSeries(outcomeSent))
	answer := registerAnswer(t, listener.Port, c.body(streamID))
	if *answer.Delivery.Gap != c.answer {
		t.Errorf("%s: the answer to %s's registration carries delivery.gap %t, want %t: %s", c.name, c.id, *answer.Delivery.Gap, c.answer, answer.raw)
	}
	for i, text := range c.kept {
		frame := c.next(t)
		if !strings.Contains(string(frame.Msg.Data), text) {
			t.Errorf("%s: frame %d of %s carries %s, want %q", c.name, i+1, c.id, frame.Msg.Data, text)
		}
		if mark := frame.Msg.Header.Get(bus.RelayHeaderGap) == "true"; i == 0 && mark != c.frame {
			t.Errorf("%s: the first frame %s's relay sent after the registration carries Envoy-Gap %q, want a gap %t", c.name, c.id, frame.Msg.Header.Get(bus.RelayHeaderGap), c.frame)
		}
	}
	waitProcessSeries(t, listener, outcomeSeries(outcomeSent), sent+float64(len(c.kept)))
	if got := processSeries(t, listener, outcomeSeries(outcomeGap)) - gaps; got != c.count {
		t.Errorf("%s: %s's registration and its first frame counted %g gaps, want %g", c.name, c.id, got, c.count)
	}
}

// awaitFloor waits for the case's consumer to report its acknowledgement floor at floor.
func (c *gapCase) awaitFloor(t *testing.T, publisher *bus.Client, floor uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s's consumer to report its floor at %d", c.id, floor), func() (uint64, bool) {
		got := sessionConsumerInfo(t, publisher, c.id).AckFloor.Stream
		return got, got == floor
	})
}

// gapSetUp registers each case's session at listener and has it complete gapCompleted messages,
// kept by beat's heartbeats, so its consumer's floor is above 0. It returns the stream's identity
// the answers name.
func gapSetUp(t *testing.T, listener *listenertest.Listener, uri string, publisher *bus.Client, beat *pacedBeat, cases ...*gapCase) string {
	t.Helper()
	var streamID string
	for _, c := range cases {
		c.standIn = listenertest.StartStandIn(t, testnats.Connect(t, uri), c.id, listenertest.Done)
		body := consumerRegistration(c.id, "epoch-1")
		streamID = registerAnswer(t, listener.Port, body).Delivery.StreamID
		beat.set(c.id, listener.Port, body)
	}
	for _, c := range cases {
		for i := range gapCompleted {
			text := fmt.Sprintf("completed %d of %s", i+1, c.id)
			seq := storeFor(t, publisher, contracts.LegacyAgentSubject(c.id), text)
			if c.setup == 0 {
				c.setup = seq
			}
			c.wrote = seq
			if frame := c.standIn.Next(t); !strings.Contains(string(frame.Msg.Data), text) {
				t.Fatalf("UNKNOWN: %s was sent %s, want %q", c.id, frame.Msg.Data, text)
			}
		}
	}
	for _, c := range cases {
		testwait.Until(t, c.id+"'s consumer to acknowledge what it completed", func() (uint64, bool) {
			floor := sessionConsumerInfo(t, publisher, c.id).AckFloor.Stream
			return floor, floor >= c.wrote
		})
	}
	return streamID
}

// gapAway has each case's session go away: its heartbeats stop, its stand-in closes, and its
// relay ends as its record lapses out of the bucket while the listener runs (session_gone), while
// its consumer stays.
func gapAway(t *testing.T, control *listenertest.Control, publisher *bus.Client, beat *pacedBeat, cases ...*gapCase) {
	t.Helper()
	away := control.Seq(t)
	for _, c := range cases {
		beat.drop(c.id)
		c.standIn.Close()
	}
	for _, c := range cases {
		control.Await(t, away, c.id+"'s relay to end as its record lapses", func(event listenertest.Event) bool {
			return event.Kind == listenertest.EventRunExit && event.SessionID == c.id && event.Reason == relayCancelSessionGone.String()
		})
		sessionConsumerInfo(t, publisher, c.id)
	}
}

// G1 to G6 run on one listener of the observation build and one NATS server, each case with a
// session of its own, in two waves that share the stream. Each session completes two messages,
// so its consumer's floor is above 0, then its heartbeats stop and its record lapses out of the
// short-lived bucket while the listener runs: the relay ends (session_gone) and the consumer
// stays. The messages then owed are stored among messages on another subject.
//
// The first wave is G1, G2, G4 and G6, laid out so:
//
//	G1 a1, G2 b1, G6 f1, f2 | G1 a2, G2 b2, G4 d1, d2, d3
//	purged up to P          | kept, but G4's d2, deleted alone
//
// G4 deletes d2 and comes back first, while the stream still holds its resume point. A purge up
// to P then stores every consumer's floor at the stream's first sequence less 1, and G1, G2 and
// G6 come back.
//
// The second wave, G3 and G5, registers only after that purge, so no purge reaches its sessions
// or the messages they complete. Once their records lapse, c1 and e1 are stored, then c2 and e2.
// DeleteMsg removes every sequence from the stream's first through e1, their completed messages
// among them, fewer than 50 beyond the floor each consumer reports (so the server's own
// correction of a floor 50 behind does not apply), which leaves each floor below the stream's
// first sequence less 1; then G3 and G5 come back.
//
// Each case records its answer's delivery.gap, its first frame's Envoy-Gap and the gap count's
// growth apart; then one presence cycle runs on the controlled clock, and no removed message
// counts a stream_removed expiry.
func TestEachGapNoticeIsCountedFromTheEvidenceTheListenerHas(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	listener := startMoveListener(t, uri, "gap-notices", false,
		bus.SessionMaxAgeEnvVar+"="+gapRecordAge.String(),
		"ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL="+reapWiringSweepInterval(t).String())
	control := listener.Control
	publisher := connectPublisher(t, uri)
	g1 := &gapCase{name: "G1, a purged prefix and a resume point", id: "ses_gap_g1", resume: true, answer: true, count: 1}
	g2 := &gapCase{name: "G2, a purged prefix and no resume point", id: "ses_gap_g2"}
	g3 := &gapCase{name: "G3, deletes and no resume point", id: "ses_gap_g3", frame: true, count: 1}
	g4 := &gapCase{name: "G4, an unframed interior deletion", id: "ses_gap_g4", resume: true}
	g5 := &gapCase{name: "G5, deletes and a resume point", id: "ses_gap_g5", resume: true, answer: true, frame: true, count: 1}
	g6 := &gapCase{name: "G6, one notice for one resume point", id: "ses_gap_g6", resume: true, answer: true, count: 1}
	beat := startPacedBeat(t, gapRecordAge/5)
	bystander := contracts.LegacyAgentSubject(gapBystander)

	// The first wave: G1, G2, G4 and G6 complete their messages and go away.
	streamID := gapSetUp(t, listener, uri, publisher, beat, g1, g2, g4, g6)
	gapAway(t, control, publisher, beat, g1, g2, g4, g6)
	g1.owe(t, publisher, "a1", false)
	storeFor(t, publisher, bystander, "bystander 1")
	g2.owe(t, publisher, "b1", false)
	g6.owe(t, publisher, "f1", false)
	storeFor(t, publisher, bystander, "bystander 2")
	g6.owe(t, publisher, "f2", false)
	purgeTo := g1.owe(t, publisher, "a2", true)
	storeFor(t, publisher, bystander, "bystander 3")
	g2.owe(t, publisher, "b2", true)
	g4.owe(t, publisher, "d1", true)
	interior := g4.owe(t, publisher, "d2", false)
	g4.owe(t, publisher, "d3", true)
	storeFor(t, publisher, bystander, "bystander 4")

	// G4: the stream keeps its oldest owed message and its resume point, and loses d2 alone.
	if err := publisher.JS().DeleteMsg(bus.Stream, interior, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete d2 at %d: %v", interior, err)
	}
	if first := streamFirstSeq(t, publisher); g4.wrote+1 < first {
		t.Fatalf("UNKNOWN: the stream's first sequence is %d, past G4's resume point %d", first, g4.wrote)
	}
	g4.comesBack(t, listener, uri, streamID)

	// G1, G2 and G6: the purge up to P stores every consumer's floor at P less 1.
	js, err := jetstream.New(publisher.Conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("open the stream: %v", err)
	}
	if err := stream.Purge(testwait.Context(t), jetstream.WithPurgeSequence(purgeTo)); err != nil {
		t.Fatalf("purge the stream up to %d: %v", purgeTo, err)
	}
	if first := streamFirstSeq(t, publisher); first != purgeTo {
		t.Fatalf("UNKNOWN: after the purge up to %d the stream's first sequence is %d", purgeTo, first)
	}
	for _, c := range []*gapCase{g1, g2, g6} {
		c.awaitFloor(t, publisher, purgeTo-1)
	}
	g1.comesBack(t, listener, uri, streamID)
	g2.comesBack(t, listener, uri, streamID)
	g6.comesBack(t, listener, uri, streamID)
	// G6's heartbeat sends the same resume point again: that point's gap was told.
	g6.answer, g6.count = false, 0
	g6.comesBack(t, listener, uri, streamID)

	// The second wave, after the purge: G3 and G5 complete their messages and go away.
	gapSetUp(t, listener, uri, publisher, beat, g3, g5)
	if g3.setup < purgeTo || g5.setup < purgeTo {
		t.Fatalf("UNKNOWN: G3's and G5's completed messages from %d and %d are not after the purge up to %d", g3.setup, g5.setup, purgeTo)
	}
	gapAway(t, control, publisher, beat, g3, g5)
	g3.owe(t, publisher, "c1", false)
	storeFor(t, publisher, bystander, "bystander 5")
	deleteThrough := g5.owe(t, publisher, "e1", false)
	g3.owe(t, publisher, "c2", true)
	g5.owe(t, publisher, "e2", true)
	storeFor(t, publisher, bystander, "bystander 6")

	// G3 and G5: every sequence from the stream's first through e1 is deleted, their completed
	// messages among them, fewer than 50 beyond each consumer's floor.
	from := streamFirstSeq(t, publisher)
	for _, c := range []*gapCase{g3, g5} {
		floor := sessionConsumerInfo(t, publisher, c.id).AckFloor.Stream
		if from > c.setup || floor < c.wrote || deleteThrough-floor >= 50 {
			t.Fatalf("UNKNOWN: the deletes from %d through %d must take %s's completed messages from %d and stay fewer than 50 beyond its floor %d", from, deleteThrough, c.id, c.setup, floor)
		}
	}
	for seq := from; seq <= deleteThrough; seq++ {
		if seq == interior {
			// G4's d2, which the first wave already deleted.
			continue
		}
		if err := publisher.JS().DeleteMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("delete the message at %d: %v", seq, err)
		}
	}
	first := streamFirstSeq(t, publisher)
	for _, c := range []*gapCase{g3, g5} {
		if floor := sessionConsumerInfo(t, publisher, c.id).AckFloor.Stream; floor+1 >= first {
			t.Fatalf("UNKNOWN: after the deletes %s's consumer reports its floor at %d, not below the stream's first sequence %d less 1", c.id, floor, first)
		}
	}
	g3.comesBack(t, listener, uri, streamID)
	g5.comesBack(t, listener, uri, streamID)

	// G-all: a presence cycle judges what the relays owe, and no removed message counts a
	// stream_removed expiry; G6 was sent nothing.
	stepPresence(t, control)
	if removed := processSeries(t, listener, expirySeries(expiryStreamRemoved)); removed != 0 {
		t.Errorf("the removed messages counted %g stream_removed expiries, want none", removed)
	}
	if frames := g6.standIn.Frames(); frames != 0 {
		t.Errorf("G6's session was sent %d frames, want none: the purge removed every message owed to it", frames)
	}
}
