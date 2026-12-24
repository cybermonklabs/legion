package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// outcomesProof drives the real listener processes. Each case records its own frames and replies,
// waits for the consumer to acknowledge its completions or for a barrier, and only then compares
// the child's counters. No expected resend count comes from the broker's delivery schedule.
type outcomesProof struct {
	t         *testing.T
	uri       string
	binary    string
	publisher *bus.Client
	// a and b are the listeners of two machine ids; c, d and e later share a's machine id.
	a, b, c, d, e *listenertest.Listener
	beat          *pacedBeat
}

// The machine ids of the proof's listeners: A's, which C, D and E share, and B's.
const (
	outcomesMachineA = "outcomes-a"
	outcomesMachineB = "outcomes-b"
)

func newOutcomesProof(t *testing.T) *outcomesProof {
	t.Helper()
	_, uri := testnats.StartConfig(t, "max_payload: 65536\n", []string{"-js"}, true)
	p := &outcomesProof{t: t, uri: uri}
	p.binary = listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{
		"main.storeRequestWaitBuild=150s", "main.roleKeepWindowBuild=20s",
	}})
	p.a = p.listener(t, outcomesMachineA, false, readyLine, relayLogOn)
	// Reaping ignores machine_id, and only the deleting listener counts each record.
	// The first pass waits for a tick; schedule B's after the test deadline so only A
	// can reap while the proof runs.
	p.b = p.listener(t, outcomesMachineB, false, readyLine,
		"ENVOY_SESSION_REAP_INTERVAL="+testwait.Remaining(t, 0).String())
	p.publisher = connectPublisher(t, uri)
	p.beat = startPacedBeat(t, gapRecordAge/5)
	return p
}

// listener starts a listener of the proof's build for machine with env added to the proof's
// settings: held at its first bind when held, else once its output holds wait.
func (p *outcomesProof) listener(t *testing.T, machine string, held bool, wait string, env ...string) *listenertest.Listener {
	t.Helper()
	settings := append([]string{bus.SessionMaxAgeEnvVar + "=" + gapRecordAge.String(),
		"ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL=" + reapWiringSweepInterval(p.t).String(),
		"ENVOY_SESSION_REAP_INTERVAL=1s"}, env...)
	options := listenertest.Options{Binary: p.binary, NATSURL: p.uri, MachineID: machine, Token: listenerTestToken, Observe: true, Env: settings}
	if held {
		options.Holds = []string{barrierListenerBeforeBind}
	}
	l := listenertest.Start(p.t, options)
	if held {
		l.Control.AwaitReached(t, 0, initialBindHold(t, l))
	} else {
		l.WaitForOutput(t, wait)
	}
	p.t.Cleanup(func() {
		if p.t.Failed() {
			p.t.Logf("listener %s on port %d:\n%s", machine, l.Port, l.Output.String())
		}
	})
	return l
}

// registerAt registers id at l with epoch, as a session that moved there does, and keeps its
// heartbeats going there.
func (p *outcomesProof) registerAt(t *testing.T, l *listenertest.Listener, id, epoch string) {
	t.Helper()
	body := consumerRegistration(id, epoch)
	registerAnswer(t, l.Port, body)
	p.beat.set(id, l.Port, body)
}

// session starts a fresh session with its relay held after its first successful start. A's H is
// read from A's relay record, not inferred from the consumer's delivered position.
func (p *outcomesProof) session(t *testing.T, id string, rule listenertest.Rule) (*listenertest.StandIn, uint64) {
	t.Helper()
	stand := listenertest.StartStandIn(p.t, testnats.Connect(p.t, p.uri), id, rule)
	hold := p.a.Control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: id})
	body := consumerRegistration(id, "epoch-1")
	registerAnswer(t, p.a.Port, body)
	p.beat.set(id, p.a.Port, body)
	p.a.Control.AwaitReached(t, 0, hold)
	start := awaitLogRecords(t, p.a, relayEventStart, map[string]any{"session_id": id}, 1)[0]
	boundary := recordNumber(t, start, "last_seq")
	p.a.Control.Release(t, hold.ID)
	p.a.Control.Await(t, 0, "the session's first request", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventPullRequest && e.SessionID == id
	})
	return stand, boundary
}

// outcomeSnapshot reads every outcome and its fixed reason sets, including zero series. A case's
// omitted delta means zero, so an extra refusal, nak, expiry, gap, receipt or move fails too.
func outcomeSnapshot(t *testing.T, l *listenertest.Listener) outcomeCounts {
	t.Helper()
	series := []string{handoverReceiptsMetric, openReceiptsTotalMetric, openReceiptsMetric, awaitingReceiptMetric,
		moveSeries(moveMachine), moveSeries(moveBinding), moveSeries("other"), refusalSeries("other"), expirySeries("other")}
	for _, value := range deliveryOutcomeValues {
		series = append(series, outcomeSeries(value))
	}
	for _, value := range deliveryRefusalReasons {
		series = append(series, refusalSeries(value))
	}
	for _, value := range deliveryExpiryReasons {
		series = append(series, expirySeries(value))
	}
	text := processMetrics(l.Port)(t)
	got := outcomeCounts{}
	for _, key := range series {
		value, exists := bodySeriesValue(text, key)
		if !exists {
			t.Fatalf("the listener serves no %s", key)
		}
		got[key] = value
	}
	return got
}

// delta checks counters after the case's final completion, barrier or observer cycle. Those events
// make the receipts' accounting visible, but not every copy's: the listener counts sent and
// redelivered when a copy's publish returns (framePublished), which can come after the session's
// answer to that copy. So delta first waits for those two to grow by what want names, as they only
// grow, and then reads every series once; this is not a timed wait for a wrong counter to change.
func (p *outcomesProof) delta(t *testing.T, l *listenertest.Listener, before, want outcomeCounts) {
	t.Helper()
	published := []string{outcomeSeries(outcomeSent), outcomeSeries(outcomeRedelivered)}
	testwait.Until(t, fmt.Sprintf("listener port %d's sent and redelivered to grow by %g and %g", l.Port, want[published[0]], want[published[1]]), func() (string, bool) {
		now := outcomeSnapshot(t, l)
		var short []string
		for _, key := range published {
			if grown := now[key] - before[key]; grown < want[key] {
				short = append(short, fmt.Sprintf("%s grew by %g", key, grown))
			}
		}
		return strings.Join(short, "; "), len(short) == 0
	})
	after := outcomeSnapshot(t, l)
	for key, previous := range before {
		if got := after[key] - previous; got != want[key] {
			t.Errorf("listener port %d: %s grew by %g, want %g", l.Port, key, got, want[key])
		}
	}
}

// received waits until stand has received every frame l counted sent since before, and answers how
// many frames stand received. l counts a copy sent when its publish returns, which can come before
// the session has the copy, so a frame count read then can miss a copy still on its way. l's count
// is the whole process's, so a row reads it only where l sends no session anything more, and the
// two counts then settle on one value.
func (p *outcomesProof) received(t *testing.T, l *listenertest.Listener, before outcomeCounts, stand *listenertest.StandIn) int {
	t.Helper()
	sent := outcomeSeries(outcomeSent)
	type counts struct {
		Frames int
		Sent   float64
	}
	return testwait.Until(t, fmt.Sprintf("the stand-in to receive every frame listener port %d counted sent", l.Port), func() (counts, bool) {
		now := counts{Frames: stand.Frames(), Sent: processSeries(t, l, sent) - before[sent]}
		return now, now.Sent == float64(now.Frames)
	}).Frames
}

func (p *outcomesProof) settled(t *testing.T, id string, through uint64) {
	t.Helper()
	testwait.Until(t, id+"'s consumer to acknowledge its completed frames", func() (string, bool) {
		info := sessionConsumerInfo(t, p.publisher, id)
		return fmt.Sprintf("floor %d, pending acks %d", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream >= through && info.NumAckPending == 0
	})
}

// O6 comes first on the fresh stream: only m0 is framed before the prefix disappears. The relay
// pauses on m0 and its probe sends m0 again; m1 and m2 are stored once that probe arrived, with no
// pull standing, and the prefix through m1 is deleted. A later probe finds m0 gone and takes the
// full restart at the ack floor, which must mark m2 with a gap, while the presence observer
// expires m0 alone, not unframed m1.
func (p *outcomesProof) frameGap(t *testing.T) {
	const id = "ses_outcomes_o6"
	var answer atomic.Bool
	stand, boundary := p.session(t, id, func(f listenertest.Frame) []string {
		if answer.Load() {
			return listenertest.Done(f)
		}
		return nil
	})
	before := outcomeSnapshot(t, p.a)
	hold := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id})
	m0 := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O6 m0")
	nextOf(t, stand, "O6 m0")
	nextOf(t, stand, "O6 m0")
	m1 := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O6 m1")
	m2 := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O6 m2")
	if m0 <= boundary || m1-boundary >= 50 {
		t.Fatalf("UNKNOWN: O6's boundary %d and messages %d, %d do not make the required small fresh-stream prefix", boundary, m0, m1)
	}
	for seq := uint64(1); seq <= m1; seq++ {
		if err := p.publisher.JS().DeleteMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("delete sequence %d: %v", seq, err)
		}
	}
	p.a.Control.AwaitReached(t, 0, hold)
	answer.Store(true)
	p.a.Control.Release(t, hold.ID)
	frame := nextOf(t, stand, "O6 m2")
	if frame.Msg.Header.Get(bus.RelayHeaderGap) != "true" {
		t.Errorf("m2 carries Envoy-Gap %q, want true", frame.Msg.Header.Get(bus.RelayHeaderGap))
	}
	p.settled(t, id, m2)
	stepPresence(t, p.a.Control)
	requireLiveRewinds(t, p.a, id, relayRewindMismatch.String())
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeDone): 1,
		outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeGap): 1,
		outcomeSeries(outcomeExpired): 1, expirySeries(expiryStreamRemoved): 1,
		outcomeSeries(outcomeRedelivered): float64(stand.Frames() - 2),
	})
}

// requireLiveRewinds fails the test unless l's relay of sessionID logged one rewind line for each
// of causes, in that order, and no other (sessionRelays.logRewind).
func requireLiveRewinds(t *testing.T, l *listenertest.Listener, sessionID string, causes ...string) {
	t.Helper()
	var got []string
	for _, line := range edgeSessionLogLines(l.Output.String(), "INFO", relayRewindPrefix, sessionID) {
		cause, _ := line["cause"].(string)
		got = append(got, cause)
	}
	if !slices.Equal(got, causes) {
		t.Errorf("listener port %d's relay of %s logged rewinds caused by %q, want %q", l.Port, sessionID, got, causes)
	}
}

// O1: g is answered received, and f is left unanswered until the run pauses on it. The pause keeps
// f as its probe and sends it again under its token after the backoff, with no restart; the
// session's received to that probe is f's receipt and takes the run to the full restart at the
// ack floor, which recreates the consumer. Both copies after the recreation are numbered one, and
// neither f nor g gets a second receipt.
func (p *outcomesProof) pauseResend(t *testing.T) {
	const id = "ses_outcomes_o1"
	var complete, answerProbe atomic.Bool
	stand, boundary := p.session(t, id, func(f listenertest.Frame) []string {
		if complete.Load() {
			return listenertest.Done(f)
		}
		data := string(f.Msg.Data)
		if strings.Contains(data, "O1 g") || answerProbe.Load() && strings.Contains(data, "O1 f") {
			return listenertest.Received(f)
		}
		return nil
	})
	p.beat.drop(id)
	before := outcomeSnapshot(t, p.a)
	hold := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id})
	f := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O1 f")
	g := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O1 g")
	first := nextOf(t, stand, "O1 f")
	nextOf(t, stand, "O1 g")
	if f <= boundary || g <= boundary {
		t.Fatalf("the two stores %d, %d must be above A's recorded H %d", f, g, boundary)
	}
	awaitAtLeast(t, p.a, outcomeSeries(outcomeReceived), before[outcomeSeries(outcomeReceived)]+1)
	answerProbe.Store(true)
	if probe := nextOf(t, stand, "O1 f"); probe.Msg.Reply != first.Msg.Reply {
		t.Errorf("the copy of f after the pause came on reply subject %s, want the probe's resend on f's own %s", probe.Msg.Reply, first.Msg.Reply)
	}
	p.a.Control.AwaitReached(t, 0, hold)
	complete.Store(true)
	p.a.Control.Release(t, hold.ID)
	for _, text := range []string{"O1 f", "O1 g"} {
		if frame := nextOf(t, stand, text); frame.Msg.Header.Get(bus.RelayHeaderDelivered) != "1" {
			t.Errorf("the copy of %s after recreation has Envoy-Delivered %q, want 1", text, frame.Msg.Header.Get(bus.RelayHeaderDelivered))
		}
	}
	p.settled(t, id, g)
	recreated := awaitLogRecords(t, p.a, relayEventConsumerRecreated, map[string]any{"session_id": id}, 1)[0]
	if h := recordNumber(t, recreated, "boundary"); h < g {
		t.Errorf("A's recreation reports H %d below g at %d", h, g)
	}
	requireLiveRewinds(t, p.a, id, relayRewindReply.String())
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeReceived): 2,
		outcomeSeries(outcomeDone): 2, outcomeSeries(outcomeRedelivered): float64(stand.Frames() - 2),
	})
	p.beat.set(id, p.a.Port, consumerRegistration(id, "epoch-1"))
}

// O1b: an epoch change replaces a run, and a same-epoch reconnect starts a new pass of that
// replacement. Neither ends the relay or forgets its receipt of f. The epoch change comes while
// the first run holds f answered received and g unanswered, and the replacement is held before
// its start. The replacement sends both again and pauses on g. The reconnect, a registration of the
// same epoch that adds a topic, wakes that pause at once, and its probe finds the stored filter
// changed and takes the replacement into the new pass, held before its restart. The session
// answers no copy of g until then, so no probe of it is answered.
func (p *outcomesProof) replacement(t *testing.T) {
	const id = "ses_outcomes_o1b"
	var complete atomic.Bool
	stand, boundary := p.session(t, id, func(f listenertest.Frame) []string {
		if complete.Load() {
			return listenertest.Done(f)
		}
		if strings.Contains(string(f.Msg.Data), "O1b f") {
			return listenertest.Received(f)
		}
		return nil
	})
	p.beat.drop(id)
	before := outcomeSnapshot(t, p.a)
	start := awaitLogRecords(t, p.a, relayEventStart, map[string]any{"session_id": id}, 1)[0]
	hold := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id})
	f := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O1b f")
	g := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O1b g")
	nextOf(t, stand, "O1b f")
	nextOf(t, stand, "O1b g")
	if f <= boundary || g <= boundary {
		t.Fatal("the initial O1b frames must be above A's recorded H")
	}
	awaitAtLeast(t, p.a, openReceiptsMetric, before[openReceiptsMetric]+1)
	newStart := p.a.Control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: id})
	mark := p.a.Control.Seq(t)
	body := consumerRegistration(id, "epoch-2")
	registerAnswer(t, p.a.Port, body)
	replacement := p.a.Control.AwaitReached(t, mark, hold)
	if replacement.RunID == start["run_id"] {
		t.Fatalf("the run held before its restart is the first run %s, want its replacement", replacement.RunID)
	}
	// A's run_replaced record names the replacement; the counts below are checked whatever it says.
	records := listenerRecords(p.a, relayEventRunReplaced, map[string]any{"session_id": id})
	if len(records) != 1 || records[0]["relay_id"] != start["relay_id"] || records[0]["run_id"] != replacement.RunID || records[0]["cause"] != "new_epoch" {
		t.Errorf("the epoch change wrote run_replaced records %v, want one, new_epoch, in relay %v for the new run %s", records, start["relay_id"], replacement.RunID)
	}
	p.a.Control.Release(t, hold.ID)
	started := p.a.Control.AwaitReached(t, mark, newStart)
	if started.RunID != replacement.RunID || started.Boundary == nil || !started.Boundary.Created {
		t.Fatalf("the new run did not recreate its consumer: %+v", started)
	}
	reconnect := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id, RunID: replacement.RunID})
	p.a.Control.Release(t, newStart.ID)
	nextOf(t, stand, "O1b f")
	nextOf(t, stand, "O1b g")
	reconnected := consumerRegistration(id, "epoch-2", pauseFollowedTopic)
	registerAnswer(t, p.a.Port, reconnected)
	p.a.Control.AwaitReached(t, mark, reconnect)
	if records := listenerRecords(p.a, relayEventRunReplaced, map[string]any{"session_id": id}); len(records) != 1 {
		t.Errorf("after the reconnect A wrote run_replaced records %v, want the epoch change's one: the reconnect's pass replaces no run", records)
	}
	complete.Store(true)
	p.a.Control.Release(t, reconnect.ID)
	for _, text := range []string{"O1b f", "O1b g"} {
		if frame := nextOf(t, stand, text); frame.Msg.Header.Get(bus.RelayHeaderDelivered) != "1" {
			t.Errorf("the reconnect's copy of %s is delivery %q, want 1", text, frame.Msg.Header.Get(bus.RelayHeaderDelivered))
		}
	}
	p.settled(t, id, g)
	requireLiveRewinds(t, p.a, id, relayRewindWakeFilterChanged.String())
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeReceived): 1,
		handoverReceiptsMetric: 1, outcomeSeries(outcomeDone): 2,
		outcomeSeries(outcomeRedelivered): float64(stand.Frames() - 2),
	})
	if ends := listenerRecords(p.a, relayEventEnd, map[string]any{"session_id": id}); len(ends) != 0 {
		t.Errorf("replacement and reconnect ended the relay: %v", ends)
	}
	p.beat.set(id, p.a.Port, reconnected)
}

func (p *outcomesProof) nak(t *testing.T) {
	const id = "ses_outcomes_o2"
	stand, boundary := p.session(t, id, func(f listenertest.Frame) []string {
		if f.Number == 1 {
			return []string{bus.RelayReplyReceived, bus.RelayReplyReceived, bus.RelayReplyNak}
		}
		return listenertest.Done(f)
	})
	before := outcomeSnapshot(t, p.a)
	seq := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O2 duplicate receipts then nak")
	if seq <= boundary {
		t.Fatal("O2 must be stored above A's recorded H")
	}
	stand.Next(t)
	stand.Next(t)
	p.settled(t, id, seq)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeReceived): 1,
		outcomeSeries(outcomeDone): 1, outcomeSeries(outcomeNak): float64(stand.Sent(bus.RelayReplyNak)),
	})
}

func (p *outcomesProof) doneOnly(t *testing.T) {
	const id = "ses_outcomes_o3"
	stand, boundary := p.session(t, id, listenertest.Reply(bus.RelayReplyDone))
	before := outcomeSnapshot(t, p.a)
	seq := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O3 done only")
	if seq <= boundary {
		t.Fatal("O3 must be stored above A's recorded H")
	}
	stand.Next(t)
	p.settled(t, id, seq)
	if receipts := stand.Sent(bus.RelayReplyReceived); receipts != 0 {
		t.Fatalf("the done-only stand-in sent %d received replies", receipts)
	}
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeReceived): 1,
		outcomeSeries(outcomeDone): 1,
	})
}

// O-refusal: a stored message whose frame is past the server's max payload reaches the session as
// its notice (sendFrame), and the marker stored after it follows. The notice is one copy sent and
// the relay's one refusal of the message under too_large, and the session's received and done to
// it count no receipt or completion, so the marker's alone do.
func (p *outcomesProof) refusal(t *testing.T) {
	const id = "ses_outcomes_refusal"
	stand, _ := p.session(t, id, listenertest.Done)
	before := outcomeSnapshot(t, p.a)
	subject := contracts.LegacyAgentSubject(id)
	item := newEnvelope("agent", subject, "too large to relay")
	item.Payload = "p"
	size := int(p.publisher.Conn.MaxPayload()) - 64
	item.Payload += strings.Repeat("p", size-len(marshalListenerEnvelope(t, item)))
	data := marshalListenerEnvelope(t, item)
	if len(data) != size {
		t.Fatalf("the stored frame is %d bytes, want %d", len(data), size)
	}
	ack, err := p.publisher.JS().Publish(subject, data, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store the envelope below max_payload: %v", err)
	}
	marker := storeFor(t, p.publisher, subject, "the marker after the refused frame")
	notice := stand.Next(t)
	var envelope contracts.Envelope
	var payload relayTooLargePayload
	if json.Unmarshal(notice.Msg.Data, &envelope) != nil || json.Unmarshal([]byte(envelope.Payload), &payload) != nil ||
		payload.Reason != relayTooLargeReason || payload.EventID != item.EventID || proofFrameSeq(t, notice) != ack.Sequence {
		t.Errorf("the session's first frame is %.300s, want the notice of the message stored at %d", notice.Msg.Data, ack.Sequence)
	}
	if frame := stand.Next(t); !strings.Contains(string(frame.Msg.Data), "the marker after the refused frame") {
		t.Errorf("the session's frame after the notice is %.300s, want the marker", frame.Msg.Data)
	}
	p.settled(t, id, marker)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeReceived): 1,
		outcomeSeries(outcomeDone): 1, outcomeSeries(outcomeRefused): 1, refusalSeries(refusalTooLarge): 1,
	})
}

func proofFrameSeq(t *testing.T, f listenertest.Frame) uint64 {
	t.Helper()
	seq, err := strconv.ParseUint(f.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
	if err != nil {
		t.Fatalf("the frame has no stream sequence: %v", err)
	}
	return seq
}

func (p *outcomesProof) post(t *testing.T, path string, body any, want int) string {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	status, answer := callListener(t, p.a.Port, http.MethodPost, path, string(data))
	if status != want {
		t.Fatalf("POST %s %s answered %d: %s; want %d", path, data, status, answer, want)
	}
	return answer
}

// stopSession stops id cleanly at A (DELETE /v1/sessions/<id>) and waits for A's relay of it to
// end and for session_gone to grow by owed, the messages its deleted consumer owed.
func (p *outcomesProof) stopSession(t *testing.T, id string, owed float64) {
	t.Helper()
	p.beat.drop(id)
	before := processSeries(t, p.a, expirySeries(expirySessionGone))
	ends := len(listenerRecords(p.a, relayEventEnd, map[string]any{"session_id": id}))
	status, body := callListener(t, p.a.Port, http.MethodDelete, "/v1/sessions/"+id, "")
	if status/100 != 2 {
		t.Fatalf("stop %s: %d %s", id, status, body)
	}
	awaitLogRecords(t, p.a, relayEventEnd, map[string]any{"session_id": id}, ends+1)
	if got := awaitAtLeast(t, p.a, expirySeries(expirySessionGone), before+owed); got != before+owed {
		t.Errorf("stopping %s grew %s by %g, want the %g messages its consumer owed", id, expirySeries(expirySessionGone), got-before, owed)
	}
}

// awaitAtLeast waits for series on l to reach want and returns what it reads then. It is a point
// of order, not the count's check: a caller that states an exact count compares that reading or
// a later delta, so a count past want fails rather than waits for a value it never reads.
func awaitAtLeast(t *testing.T, l *listenertest.Listener, series string, want float64) float64 {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%s on port %d to reach %g", series, l.Port, want), func() (float64, bool) {
		got := processSeries(t, l, series)
		return got, got >= want
	})
}

// The silent session's relay is held before a restart, keeping the count stable while its kept
// role copy crosses its real-time window: a paused relay whose session never answers never
// restarts on its own and sends its oldest frame again at each pause backoff, so a registration of
// a new epoch, heard after the run's start, replaces the run, and the replacing run is held before
// its start. The deadline comes from the listener's 202, which names the server's stored time plus
// the test executable's 20-second window.
func (p *outcomesProof) neverAnswers(t *testing.T) {
	const id, sender, role = "ses_outcomes_never", "ses_outcomes_expiry_sender", "outcomes-never"
	senderStand, _ := p.session(t, sender, listenertest.Done)
	stand, _ := p.session(t, id, listenertest.Nothing)
	p.beat.drop(id)
	before := outcomeSnapshot(t, p.a)
	hold := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id})
	for i := range 2 {
		storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), fmt.Sprintf("never answered %d", i))
		stand.Next(t)
	}
	mark := p.a.Control.Seq(t)
	p.registerAt(t, p.a, id, "epoch-2")
	p.a.Control.AwaitReached(t, mark, hold)
	var kept struct {
		Kept      bool  `json:"kept"`
		KeptUntil int64 `json:"kept_until"`
	}
	answer := p.post(t, "/v1/messages/publish", map[string]any{
		"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": sender,
		"message": "a kept role copy whose 20-second window ends",
	}, http.StatusAccepted)
	if err := json.Unmarshal([]byte(answer), &kept); err != nil || !kept.Kept {
		t.Fatalf("the unclaimed role publish was not kept: %s (%v)", answer, err)
	}
	deadline := time.UnixMilli(kept.KeptUntil)
	if left := time.Until(deadline); left <= 0 || left > 20*time.Second {
		t.Fatalf("the test build's kept_until is %s, %s away; want the 20-second window", deadline, left)
	}
	// This timer measures the window being proved; it is not synchronization with a worker.
	timer := time.NewTimer(time.Until(deadline.Add(time.Second)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-testwait.Context(t).Done():
		t.Fatal("the kept-copy window outlasted the test")
	}
	if time.Now().After(deadline.Add(20 * time.Second)) {
		t.Fatal("the role claim must happen between 20 and 40 seconds after the keep")
	}
	p.post(t, "/v1/roles/set", map[string]string{"session_id": id, "role": role}, http.StatusOK)
	dead := senderStand.Next(t)
	p.settled(t, sender, proofFrameSeq(t, dead))
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent):        float64(stand.Frames() + senderStand.Frames()),
		outcomeSeries(outcomeRedelivered): float64(stand.Frames() - 2),
		outcomeSeries(outcomeReceived):    1, outcomeSeries(outcomeDone): 1,
		outcomeSeries(outcomeExpired): 1, expirySeries(expiryKeptHour): 1,
		outcomeSeries(outcomeDeadLetter): 1, awaitingReceiptMetric: 2,
	})
	if replies := stand.Receipts(); replies != 0 {
		t.Errorf("the silent stand-in answered %d receipts, want none", replies)
	}
	// End the silent fixture before the other cases, so its held run adds no background work.
	// This explicit consumer deletion owes two messages, apart from the case above.
	p.stopSession(t, id, 2)
}

func (p *outcomesProof) deadLetter(t *testing.T) {
	const sender, holder, role = "ses_outcomes_mode_sender", "ses_outcomes_mode_holder", "outcomes-mode"
	senderStand, _ := p.session(t, sender, listenertest.Done)
	holderStand, _ := p.session(t, holder, listenertest.Done)
	before := outcomeSnapshot(t, p.a)
	p.post(t, "/v1/messages/publish", map[string]string{
		"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": sender,
		"message": "a kept copy requiring an unadvertised delivery mode",
		"payload": `{"delivery":{"mode":"aside"}}`,
	}, http.StatusAccepted)
	p.post(t, "/v1/roles/set", map[string]string{"session_id": holder, "role": role}, http.StatusOK)
	dead := senderStand.Next(t)
	if !strings.Contains(string(dead.Msg.Data), "does not take its delivery mode") {
		t.Errorf("the sender's dead letter does not explain the holder's missing delivery mode: %s", dead.Msg.Data)
	}
	p.settled(t, sender, proofFrameSeq(t, dead))
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(senderStand.Frames()), outcomeSeries(outcomeReceived): 1,
		outcomeSeries(outcomeDone): 1, outcomeSeries(outcomeDeadLetter): 1,
	})
	if got := holderStand.Frames(); got != 0 {
		t.Errorf("the holder that lacks the copy's delivery mode received %d frames, want none", got)
	}
}

// answerWhen is the rule of a session that answers no frame until answer is set, and then answers
// each frame received and done.
func answerWhen(answer *atomic.Bool) listenertest.Rule {
	return func(f listenertest.Frame) []string {
		if answer.Load() {
			return listenertest.Done(f)
		}
		return nil
	}
}

// owedFrames stores one message for each text for id, waits for the stand-in to be sent each, and
// returns their sequences.
func (p *outcomesProof) owedFrames(t *testing.T, stand *listenertest.StandIn, id string, texts ...string) []uint64 {
	t.Helper()
	var seqs []uint64
	for _, text := range texts {
		seqs = append(seqs, storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), text))
	}
	for _, text := range texts {
		nextOf(t, stand, text)
	}
	return seqs
}

// O4: a session's record lapses out of the bucket while its consumer stays and two framed
// messages are owed to it. Its relay pauses on the first and sends it again as its probe at each
// backoff while the record lapses, under its token and with no restart: the stand-in counts each
// such copy, as the listener counts it sent and redelivered. The lapse ends the relay and counts
// no expiry. Registered again, the session receives both: its new relay's start reads the stream
// after them, and the consumer's prior delivery covers them, so each copy counts as redelivered
// and each first receipt as a receipt after a hand-over.
func (p *outcomesProof) lapsedRecord(t *testing.T) {
	const id = "ses_outcomes_o4"
	var answer atomic.Bool
	stand, boundary := p.session(t, id, answerWhen(&answer))
	p.beat.drop(id)
	before := outcomeSnapshot(t, p.a)
	mark := p.a.Control.Seq(t)
	owed := p.owedFrames(t, stand, id, "O4 owed 1", "O4 owed 2")
	if owed[0] <= boundary {
		t.Fatalf("UNKNOWN: O4's messages from %d are not above A's recorded H %d", owed[0], boundary)
	}
	p.a.Control.Await(t, mark, id+"'s relay to end as its record lapses", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventRunExit && e.SessionID == id && e.Reason == relayCancelSessionGone.String()
	})
	// The probe's copies the ended relay sent are read off, once each has reached the stand-in, so
	// the frames read below are those the session's new relay sends.
	for range p.received(t, p.a, before, stand) - len(owed) {
		stand.Next(t)
	}
	if info := sessionConsumerInfo(t, p.publisher, id); uint64(info.NumAckPending)+info.NumPending != uint64(len(owed)) {
		t.Fatalf("UNKNOWN: after the lapse %s's consumer owes %d pending and %d unacknowledged, want the %d framed messages", id, info.NumPending, info.NumAckPending, len(owed))
	}
	if got := processSeries(t, p.a, outcomeSeries(outcomeExpired)) - before[outcomeSeries(outcomeExpired)]; got != 0 {
		t.Errorf("the record's lapse counted %g expiries, want none", got)
	}
	answer.Store(true)
	p.registerAt(t, p.a, id, "epoch-1")
	nextOf(t, stand, "O4 owed 1")
	nextOf(t, stand, "O4 owed 2")
	p.settled(t, id, owed[1])
	frames := p.received(t, p.a, before, stand)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(frames), outcomeSeries(outcomeRedelivered): float64(frames - len(owed)),
		handoverReceiptsMetric: 2, outcomeSeries(outcomeDone): 2,
	})
}

// O-clean-stop: a session stopped cleanly while two framed messages are owed to it counts exactly
// those two as session_gone. Its stop records its consumer's floor, so when it registers again
// with the same id its new consumer starts there and it receives both again, each a receipt after
// a hand-over. A copy the first relay's pause probe sent before the stop counts as sent and
// redelivered, as the stand-in counts it.
func (p *outcomesProof) cleanStop(t *testing.T) {
	const id = "ses_outcomes_clean_stop"
	var answer atomic.Bool
	stand, _ := p.session(t, id, answerWhen(&answer))
	p.beat.drop(id)
	before := outcomeSnapshot(t, p.a)
	owed := p.owedFrames(t, stand, id, "clean stop owed 1", "clean stop owed 2")
	p.stopSession(t, id, float64(len(owed)))
	probes := p.received(t, p.a, before, stand) - len(owed)
	for range probes {
		stand.Next(t)
	}
	answer.Store(true)
	p.registerAt(t, p.a, id, "epoch-2")
	nextOf(t, stand, "clean stop owed 1")
	nextOf(t, stand, "clean stop owed 2")
	p.settled(t, id, owed[1])
	frames := p.received(t, p.a, before, stand)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(frames), handoverReceiptsMetric: 2, outcomeSeries(outcomeDone): 2,
		outcomeSeries(outcomeExpired): 2, expirySeries(expirySessionGone): 2, outcomeSeries(outcomeRedelivered): float64(probes),
	})
}

// The lifecycle counts of the base commit's fixture (testdata/lifecycle-series-843acbaa.txt).
const (
	sendsUnresponsiveSeries = "envoy_sends_unresponsive_total"
	fanoutSkippedSeries     = "envoy_fanout_unresponsive_skipped_total"
	sessionsReapedSeries    = "envoy_sessions_reaped_total"
)

// lifecycleValue is series on l's /metrics, an unlabelled counter that serves no sample before its
// first event, as at the base commit.
func lifecycleValue(t *testing.T, l *listenertest.Listener, series string) float64 {
	t.Helper()
	value, _ := bodySeriesValue(processMetrics(l.Port)(t), series)
	return value
}

// putRecord writes record, as JSON, on key of bucket through the test's own connection: a fresh
// write, as a record an older build left behind or a stalled session's last heartbeat is.
func (p *outcomesProof) putRecord(t *testing.T, bucket, key string, record map[string]any) {
	t.Helper()
	kv, err := p.publisher.JS().KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the %s bucket: %v", bucket, err)
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(key, data); err != nil {
		t.Fatalf("write %s on %s: %v", key, bucket, err)
	}
}

// O-reap: two records written again with a last registration past the gone horizon, with no
// consumer and no message owed, are reaped: the reaped count grows by two, and session_gone, like
// every outcome, by nothing.
func (p *outcomesProof) reap(t *testing.T) {
	before := outcomeSnapshot(t, p.a)
	reaped := lifecycleValue(t, p.a, sessionsReapedSeries)
	gone := time.Now().Add(-2 * session.GoneHorizon).UnixMilli()
	ids := []string{"ses_outcomes_reaped_one", "ses_outcomes_reaped_two"}
	for _, id := range ids {
		p.putRecord(t, bus.SessionBucket, id, map[string]any{
			"session_id": id, "port": 0, "machine_id": outcomesMachineA, "dir": "/outcomes",
			"updated_at": gone, "projects": nil, "self_subscribed": true,
		})
	}
	want := reaped + float64(len(ids))
	got := testwait.Until(t, fmt.Sprintf("%s to count the %d records reaped", sessionsReapedSeries, len(ids)), func() (float64, bool) {
		got := lifecycleValue(t, p.a, sessionsReapedSeries)
		return got, got >= want
	})
	if got != want {
		t.Errorf("%s grew by %g, want the %d records reaped", sessionsReapedSeries, got-reaped, len(ids))
	}
	kv, err := p.publisher.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := kv.Get(id); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Errorf("the reaped record %s reads %v, want it deleted", id, err)
		}
	}
	p.delta(t, p.a, before, outcomeCounts{})
}

// seriesSchema is the # TYPE lines body holds for names, sorted: each series' name and type,
// which the lifecycle contract keeps, and not its help wording, which it does not.
func seriesSchema(body string, names ...string) []string {
	var lines []string
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		for _, name := range names {
			if strings.HasPrefix(line, "# TYPE "+name+" ") {
				lines = append(lines, line)
			}
		}
	}
	slices.Sort(lines)
	return lines
}

// hexKey is an idempotency key of 32 lower-case hex digits, the shape the shared transport mints,
// so the send's dedupe key names its event and the stream recognises a repeat of it
// (contracts.DedupeKeyNamesTheUpstreamEvent).
func hexKey(t *testing.T) string {
	t.Helper()
	key := strings.ToLower(id.New())
	if len(key) != 32 {
		t.Fatalf("UNKNOWN: the minted id %q is not 32 hex digits", key)
	}
	return key
}

// O-lifecycle: three sends to a session past the live window, one of them a repeat the stream
// recognises, count two accepted sends to an unresponsive session; two messages to a topic that
// only a past-window session with the record an older build left behind follows count two
// fan-out skips; no record is reaped. The lifecycle counts keep the names and label names of the
// base commit's fixture. The stalled session's two owed messages give the age of the oldest owed
// message for an unresponsive recipient at least their own age. The stalled session's relay pauses
// meanwhile, and each copy its probe sends again before the stop counts as sent and redelivered,
// as the stand-in counts it.
func (p *outcomesProof) lifecycle(t *testing.T) {
	const stalled, legacy, sender = "ses_outcomes_stalled", "ses_outcomes_legacy", "ses_outcomes_lifecycle_sender"
	const topic = "notifications.team.outcomes-lifecycle"
	stand, _ := p.session(t, stalled, listenertest.Nothing)
	p.beat.drop(stalled)
	stale := time.Now().Add(-2 * session.LiveWindow).UnixMilli()
	kv, err := p.publisher.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := kv.Get(stalled)
	if err != nil {
		t.Fatalf("read %s's record: %v", stalled, err)
	}
	var record map[string]any
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatal(err)
	}
	// Its last heartbeat is past the live window; its plugin declared a delivery mode, as a
	// plugin with a conversation does, so the send's answer names the recipient's state.
	record["updated_at"], record["capabilities"] = stale, []string{"btw"}
	p.putRecord(t, bus.SessionBucket, stalled, record)
	p.putRecord(t, bus.InterestBucket, legacy, map[string]any{
		"session_id": legacy, "machine_id": outcomesMachineA, "dir": "/outcomes", "topics": []string{topic}, "updated_at": stale,
	})
	p.putRecord(t, bus.SessionBucket, legacy, map[string]any{
		"session_id": legacy, "port": 0, "machine_id": outcomesMachineA, "dir": "/outcomes",
		"updated_at": stale, "projects": nil, "self_subscribed": true,
	})
	for _, sessionID := range []string{stalled, legacy} {
		testwait.Until(t, sessionID+" to read unresponsive", func() (string, bool) {
			status, body := callListener(t, p.a.Port, http.MethodGet, "/v1/registry/"+sessionID+"?include=unresponsive", "")
			return body, status == http.StatusOK && strings.Contains(body, `"state":"unresponsive"`)
		})
	}
	before := outcomeSnapshot(t, p.a)
	lifecycle := map[string]float64{}
	for _, series := range []string{sendsUnresponsiveSeries, fanoutSkippedSeries, sessionsReapedSeries} {
		lifecycle[series] = lifecycleValue(t, p.a, series)
	}
	keys := []string{hexKey(t), hexKey(t)}
	for i, key := range []string{keys[0], keys[1], keys[0]} {
		answer := p.post(t, "/v1/messages/send", map[string]any{
			"target_session": stalled, "source": "agent", "source_session": sender,
			"message": fmt.Sprintf("lifecycle send %d", i+1), "idempotency_key": key,
		}, http.StatusOK)
		var sent struct {
			RecipientState string `json:"recipient_state"`
			Duplicate      bool   `json:"duplicate"`
		}
		if err := json.Unmarshal([]byte(answer), &sent); err != nil || sent.RecipientState != string(session.Unresponsive) || sent.Duplicate != (i == 2) {
			t.Fatalf("send %d to %s answered %s (%v), want an unresponsive recipient and duplicate %t", i+1, stalled, answer, err, i == 2)
		}
	}
	first := nextOf(t, stand, "lifecycle send 1")
	nextOf(t, stand, "lifecycle send 2")
	for i := range 2 {
		p.post(t, "/v1/messages/publish", map[string]any{
			"topic": topic, "source": "agent", "source_session": sender,
			"message": fmt.Sprintf("lifecycle topic delivery %d", i+1),
		}, http.StatusOK)
	}
	testwait.Until(t, "the fan-out to skip the past-window follower twice", func() (float64, bool) {
		got := lifecycleValue(t, p.a, fanoutSkippedSeries)
		return got, got >= lifecycle[fanoutSkippedSeries]+2
	})
	for series, want := range map[string]float64{sendsUnresponsiveSeries: 2, fanoutSkippedSeries: 2, sessionsReapedSeries: 0} {
		if got := lifecycleValue(t, p.a, series) - lifecycle[series]; got != want {
			t.Errorf("%s grew by %g, want %g", series, got, want)
		}
	}
	stored, err := time.Parse(time.RFC3339Nano, first.Msg.Header.Get(bus.RelayHeaderStoredAt))
	if err != nil {
		t.Fatalf("the first send's frame names no store time: %v", err)
	}
	age := time.Since(stored).Seconds()
	body := processMetrics(p.a.Port)(t)
	if got, served := bodySeriesValue(body, owedSeries(recipientUnresponsive)); !served || got < age {
		t.Errorf("%s = %g (served %t), want at least %g, the age of the oldest message owed to %s", owedSeries(recipientUnresponsive), got, served, age, stalled)
	}
	if _, served := bodySeriesValue(body, owedSeries(recipientLive)); !served {
		t.Errorf("the listener serves no %s", owedSeries(recipientLive))
	}
	fixture, err := os.ReadFile(filepath.Join("testdata", "lifecycle-series-843acbaa.txt"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{sendsUnresponsiveSeries, fanoutSkippedSeries, sessionsReapedSeries}
	if want, got := seriesSchema(string(fixture), names...), seriesSchema(body, names...); len(want) != 3 || !slices.Equal(got, want) {
		t.Errorf("the lifecycle counts' # TYPE lines are %q, want the base commit's %q", got, want)
	}
	for line := range strings.Lines(body) {
		for _, name := range names {
			if strings.HasPrefix(line, name+"{") {
				t.Errorf("the lifecycle count %s carries a label the base commit's has not: %s", name, line)
			}
		}
	}
	p.stopSession(t, stalled, 2)
	if status, answer := callListener(t, p.a.Port, http.MethodDelete, "/v1/sessions/"+legacy, ""); status/100 != 2 {
		t.Fatalf("stop %s: %d %s", legacy, status, answer)
	}
	frames := p.received(t, p.a, before, stand)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(frames), outcomeSeries(outcomeRedelivered): float64(frames - 2),
		outcomeSeries(outcomeExpired): 2, expirySeries(expirySessionGone): 2,
	})
}

// O5: a framed message owed to a silent session is deleted from inside the stream, after a
// sentinel stored before it, and one presence cycle steps on the controlled clock: it counts one
// stream_removed, the sentinel stays, and the message leaves both owed gauges; a second cycle
// counts nothing more. The silent session's relay pauses on the message meanwhile: each copy its
// probe sends before the delete counts as sent and redelivered, as the stand-in counts it, and
// the probe after the delete finds the message gone and takes the full restart, which has nothing
// to send.
func (p *outcomesProof) interiorRemoval(t *testing.T) {
	const id = "ses_outcomes_o5"
	var answer atomic.Bool
	stand, _ := p.session(t, id, answerWhen(&answer))
	p.beat.drop(id)
	sentinel := storeFor(t, p.publisher, contracts.LegacyAgentSubject(gapBystander), "O5 sentinel")
	before := outcomeSnapshot(t, p.a)
	liveBefore := processSeries(t, p.a, owedSeries(recipientLive))
	removed := p.owedFrames(t, stand, id, "O5 framed then removed")[0]
	if owed := processSeries(t, p.a, owedSeries(recipientLive)); owed <= liveBefore {
		t.Fatalf("UNKNOWN: %s reads %g with O5's message owed, not above %g", owedSeries(recipientLive), owed, liveBefore)
	}
	if err := p.publisher.JS().DeleteMsg(bus.Stream, removed, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete the framed message at %d: %v", removed, err)
	}
	stepPresence(t, p.a.Control)
	removedSeries := expirySeries(expiryStreamRemoved)
	if got := processSeries(t, p.a, removedSeries) - before[removedSeries]; got != 1 {
		t.Errorf("one presence cycle counted %g stream_removed, want 1 for the message deleted inside the stream", got)
	}
	if _, err := p.publisher.JS().GetMsg(bus.Stream, sentinel, natsgo.Context(testwait.Context(t))); err != nil {
		t.Errorf("the sentinel at %d is gone: %v", sentinel, err)
	}
	if first := streamFirstSeq(t, p.publisher); first > sentinel {
		t.Errorf("the stream's first sequence %d is past the sentinel %d", first, sentinel)
	}
	if owed := processSeries(t, p.a, owedSeries(recipientLive)); owed != liveBefore {
		t.Errorf("%s reads %g after the removal, want %g: the removed message is still owed", owedSeries(recipientLive), owed, liveBefore)
	}
	stepPresence(t, p.a.Control)
	frames := p.received(t, p.a, before, stand)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(frames), outcomeSeries(outcomeRedelivered): float64(frames - 1),
		outcomeSeries(outcomeExpired): 1, removedSeries: 1,
	})
	answer.Store(true)
	p.beat.set(id, p.a.Port, consumerRegistration(id, "epoch-1"))
}

// relayInbox is the inbox of the listener whose relay sent frame: its reply subject without the
// session id and the token after it (bus.SessionReplySubject).
func relayInbox(frame listenertest.Frame) string {
	reply := frame.Msg.Reply
	sessionPart := reply[:strings.LastIndex(reply, ".")]
	return sessionPart[:strings.LastIndex(sessionPart, ".")]
}

// movedFrame is the stand-in's next frame carrying text, which must come from another listener
// than the one whose inbox is from, as the delivery count delivered.
func movedFrame(t *testing.T, stand *listenertest.StandIn, text, from, delivered string) listenertest.Frame {
	t.Helper()
	frame := nextOf(t, stand, text)
	if relayInbox(frame) == from {
		t.Errorf("%q came from the listener the session moved away from (%s)", text, from)
	}
	if got := frame.Msg.Header.Get(bus.RelayHeaderDelivered); got != delivered {
		t.Errorf("%q came as delivery %q, want %s", text, got, delivered)
	}
	return frame
}

// awaitRelayLeft waits, from mark on, for l's run of id to end as l's cache hears that the session
// moved (session_not_ours).
func awaitRelayLeft(t *testing.T, l *listenertest.Listener, mark uint64, id string) {
	t.Helper()
	l.Control.Await(t, mark, id+"'s run to end as the cache hears the move", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventRunExit && e.SessionID == id && e.Reason == relayCancelNotOurs.String()
	})
}

// O7: two sessions move from A to B. The first holds f1 answered received and f2 unanswered at
// A. A paused relay of it would only send f2 again as its probe, so a registration of a new epoch
// at A replaces A's run and A's replacing run is held before its start, sending nothing more; B's
// start finds both awaiting an acknowledgement, recreates the consumer and sends both as delivery
// 1, then sends f3, stored after its start. The second has S answered received at A, then a new
// run of a new epoch at A recreates the consumer and is held before it pulls; B keeps that
// consumer and sends S as delivery 1. A counts f1 and S received and open at its two relay ends; B
// counts f1, f2 and S as receipts after a hand-over, f3 as received, and two machine moves.
func (p *outcomesProof) handOver(t *testing.T) {
	const first, second = "ses_outcomes_o7", "ses_outcomes_o7_s"
	var atB atomic.Bool
	stand, boundary := p.session(t, first, func(f listenertest.Frame) []string {
		if atB.Load() || strings.Contains(string(f.Msg.Data), "O7 f1") {
			return listenertest.Received(f)
		}
		return nil
	})
	p.beat.drop(first)
	beforeA, beforeB := outcomeSnapshot(t, p.a), outcomeSnapshot(t, p.b)
	hold := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: first})
	f1 := storeFor(t, p.publisher, contracts.LegacyAgentSubject(first), "O7 f1")
	f2 := storeFor(t, p.publisher, contracts.LegacyAgentSubject(first), "O7 f2")
	aInbox := relayInbox(nextOf(t, stand, "O7 f1"))
	nextOf(t, stand, "O7 f2")
	if f1 <= boundary {
		t.Fatalf("UNKNOWN: f1 at %d is not above A's recorded H %d", f1, boundary)
	}
	awaitAtLeast(t, p.a, openReceiptsMetric, beforeA[openReceiptsMetric]+1)
	mark := p.a.Control.Seq(t)
	registerAnswer(t, p.a.Port, consumerRegistration(first, "epoch-2"))
	p.a.Control.AwaitReached(t, mark, hold)
	aFirst := stand.Frames()
	bStart := p.b.Control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: first})
	atB.Store(true)
	mark = p.a.Control.Seq(t)
	p.registerAt(t, p.b, first, "epoch-2")
	started := p.b.Control.AwaitReached(t, 0, bStart)
	if started.Boundary == nil || !started.Boundary.Created || started.Boundary.LastSeq < f2 {
		t.Fatalf("UNKNOWN: B's start reported %+v, want a recreation that read H at or above f2 at %d", started.Boundary, f2)
	}
	p.b.Control.Release(t, bStart.ID)
	completeFirst := []listenertest.Frame{
		movedFrame(t, stand, "O7 f1", aInbox, "1"),
		movedFrame(t, stand, "O7 f2", aInbox, "1"),
	}
	awaitAtLeast(t, p.b, handoverReceiptsMetric, beforeB[handoverReceiptsMetric]+2)
	f3 := storeFor(t, p.publisher, contracts.LegacyAgentSubject(first), "O7 f3")
	completeFirst = append(completeFirst, movedFrame(t, stand, "O7 f3", aInbox, "1"))
	awaitAtLeast(t, p.b, outcomeSeries(outcomeReceived), beforeB[outcomeSeries(outcomeReceived)]+1)
	awaitRelayLeft(t, p.a, mark, first)
	p.a.Control.Release(t, hold.ID)

	standS, _ := p.session(t, second, listenertest.Received)
	p.beat.drop(second)
	s := storeFor(t, p.publisher, contracts.LegacyAgentSubject(second), "O7 S")
	nextOf(t, standS, "O7 S")
	awaitAtLeast(t, p.a, outcomeSeries(outcomeReceived), beforeA[outcomeSeries(outcomeReceived)]+2)
	aSecond := standS.Frames()
	newRun := p.a.Control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: second})
	mark = p.a.Control.Seq(t)
	registerAnswer(t, p.a.Port, consumerRegistration(second, "epoch-2"))
	replaced := p.a.Control.AwaitReached(t, mark, newRun)
	if replaced.Boundary == nil || !replaced.Boundary.Created {
		t.Fatalf("UNKNOWN: A's new run of %s reported %+v, want the consumer recreated", second, replaced.Boundary)
	}
	if records := listenerRecords(p.a, relayEventRunReplaced, map[string]any{"session_id": second}); len(records) != 1 {
		t.Fatalf("UNKNOWN: A's records of %s's new epoch: %v, want one run_replaced", second, records)
	}
	p.registerAt(t, p.b, second, "epoch-2")
	completeSecond := movedFrame(t, standS, "O7 S", aInbox, "1")
	awaitAtLeast(t, p.b, handoverReceiptsMetric, beforeB[handoverReceiptsMetric]+3)
	awaitRelayLeft(t, p.a, mark, second)
	p.a.Control.Release(t, newRun.ID)

	p.delta(t, p.a, beforeA, outcomeCounts{
		outcomeSeries(outcomeSent): float64(aFirst + aSecond), outcomeSeries(outcomeRedelivered): float64(aFirst - 2),
		outcomeSeries(outcomeReceived): 2, openReceiptsTotalMetric: 2,
	})
	p.delta(t, p.b, beforeB, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames() - aFirst + standS.Frames() - aSecond), outcomeSeries(outcomeRedelivered): 2,
		handoverReceiptsMetric: 3, outcomeSeries(outcomeReceived): 1, moveSeries(moveMachine): 2, openReceiptsMetric: 4,
	})

	// The session completes all four at B, so nothing waits on their acknowledgement.
	beforeDone := outcomeSnapshot(t, p.b)
	for _, frame := range completeFirst {
		stand.Reply(frame, bus.RelayReplyDone)
	}
	standS.Reply(completeSecond, bus.RelayReplyDone)
	p.settled(t, first, f3)
	p.settled(t, second, s)
	p.delta(t, p.b, beforeDone, outcomeCounts{outcomeSeries(outcomeDone): 4, openReceiptsMetric: -4})
}

// O7c: M3 moves to B while A's cache is held from hearing it. B keeps the consumer, reports its
// boundary and is held before it pulls. T, stored above that boundary, is framed by A and
// answered received, and A's gauge shows it open; A is held before its next request and its
// standing one expires. B pulls U alone, which is not answered, and pauses; the session answers
// received to the probe of U that B sends again, which counts U's receipt at B above its boundary
// and takes B to the full restart, which recreates the consumer, raises H past U, and sends T and
// U as delivery 1, both answered received. A's cache then hears the move, and A's run gives T back
// with a nak on the consumer's name before its relay ends, where A counts T delivered and open.
// B's recreated consumer kept that name, holds T awaiting an acknowledgement, and has made the
// delivery the nak names, so it sends T to B again at once, as delivery 2, answered received
// (sessionRelays.handOver). B counts T as a receipt after a hand-over, U as received, and one move.
func (p *outcomesProof) overlapRecreation(t *testing.T) {
	const id = "ses_outcomes_o7c"
	var atB atomic.Bool
	var uCopies atomic.Int32
	stand, _ := p.session(t, id, func(f listenertest.Frame) []string {
		data := string(f.Msg.Data)
		switch {
		case !atB.Load():
			if strings.Contains(data, "O7c T") {
				return listenertest.Received(f)
			}
			return listenertest.Done(f)
		case strings.Contains(data, "O7c U") && uCopies.Add(1) == 1:
			return nil
		}
		return listenertest.Received(f)
	})
	beforeA, beforeB := outcomeSnapshot(t, p.a), outcomeSnapshot(t, p.b)
	heard := p.a.Control.Arm(t, barrierRelayBeforeMoveHeard, listenertest.Selector{SessionID: id})
	bStart := p.b.Control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: id})
	mark := p.a.Control.Seq(t)
	p.registerAt(t, p.b, id, "epoch-1")
	p.a.Control.AwaitReached(t, mark, heard)
	started := p.b.Control.AwaitReached(t, 0, bStart)
	if started.Boundary == nil || started.Boundary.Created {
		t.Fatalf("UNKNOWN: B's start reported %+v, want the consumer kept", started.Boundary)
	}
	tSeq := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O7c T")
	if tSeq <= started.Boundary.LastSeq {
		t.Fatalf("UNKNOWN: T at %d is not above B's boundary %d", tSeq, started.Boundary.LastSeq)
	}
	aInbox := relayInbox(nextOf(t, stand, "O7c T"))
	awaitAtLeast(t, p.a, outcomeSeries(outcomeReceived), beforeA[outcomeSeries(outcomeReceived)]+1)
	if got := processSeries(t, p.a, openReceiptsMetric); got != beforeA[openReceiptsMetric]+1 {
		t.Errorf("A's gauge of open receipts reads %g while T is open, want %g", got, beforeA[openReceiptsMetric]+1)
	}
	aPull := p.a.Control.Arm(t, barrierRelayBeforePull, listenertest.Selector{SessionID: id})
	p.a.Control.AwaitReached(t, mark, aPull)
	atB.Store(true)
	p.b.Control.Release(t, bStart.ID)
	uSeq := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O7c U")
	movedFrame(t, stand, "O7c U", aInbox, "1")
	complete := []listenertest.Frame{
		movedFrame(t, stand, "O7c T", aInbox, "1"),
		movedFrame(t, stand, "O7c U", aInbox, "1"),
	}
	awaitAtLeast(t, p.b, handoverReceiptsMetric, beforeB[handoverReceiptsMetric]+1)
	awaitAtLeast(t, p.b, outcomeSeries(outcomeReceived), beforeB[outcomeSeries(outcomeReceived)]+1)
	p.a.Control.Release(t, heard.ID)
	awaitRelayLeft(t, p.a, mark, id)
	handOver := awaitLogRecords(t, p.a, relayEventForget, map[string]any{"session_id": id, "cause": string(relayForgetHandOver)}, 1)[0]
	if got := recordSeqs(t, handOver); !slices.Equal(got, []uint64{tSeq}) {
		t.Fatalf("A's hand-over gave back %v, want T at %d", got, tSeq)
	}
	p.a.Control.Release(t, aPull.ID)
	movedFrame(t, stand, "O7c T", aInbox, "2")
	p.delta(t, p.a, beforeA, outcomeCounts{
		outcomeSeries(outcomeSent): 1, outcomeSeries(outcomeReceived): 1, openReceiptsTotalMetric: 1,
	})
	p.delta(t, p.b, beforeB, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames() - 1), outcomeSeries(outcomeRedelivered): float64(stand.Frames() - 2),
		handoverReceiptsMetric: 1, outcomeSeries(outcomeReceived): 1, moveSeries(moveMachine): 1, openReceiptsMetric: 2,
	})
	requireLiveRewinds(t, p.b, id, relayRewindReply.String())
	beforeDone := outcomeSnapshot(t, p.b)
	for _, frame := range complete {
		stand.Reply(frame, bus.RelayReplyDone)
	}
	p.settled(t, id, uSeq)
	p.delta(t, p.b, beforeDone, outcomeCounts{outcomeSeries(outcomeDone): 2, openReceiptsMetric: -2})
}

// O7d: M4 moves to B while A's cache is held from hearing it; B keeps the consumer and is held
// before its first request. U, stored above both boundaries, is framed by A and answered received;
// A is held before its next request and its standing one expires; B's request then waits, and
// after U's acknowledgement wait (a received starts no in-progress acknowledgement) the server
// sends U to B, which is answered received. Both are answered done before A's relay ends. Each
// listener counts U delivered once, and neither an open receipt nor a receipt after a hand-over:
// delivered counts U twice, as R1 says of two relays that take one message's receipt in a move.
func (p *outcomesProof) overlapKept(t *testing.T) {
	const id = "ses_outcomes_o7d"
	stand, _ := p.session(t, id, listenertest.Received)
	beforeA, beforeB := outcomeSnapshot(t, p.a), outcomeSnapshot(t, p.b)
	heard := p.a.Control.Arm(t, barrierRelayBeforeMoveHeard, listenertest.Selector{SessionID: id})
	bPull := p.b.Control.Arm(t, barrierRelayBeforePull, listenertest.Selector{SessionID: id})
	mark := p.a.Control.Seq(t)
	p.registerAt(t, p.b, id, "epoch-1")
	p.a.Control.AwaitReached(t, mark, heard)
	p.b.Control.AwaitReached(t, 0, bPull)
	uSeq := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O7d U")
	atA := nextOf(t, stand, "O7d U")
	awaitAtLeast(t, p.a, outcomeSeries(outcomeReceived), beforeA[outcomeSeries(outcomeReceived)]+1)
	aPull := p.a.Control.Arm(t, barrierRelayBeforePull, listenertest.Selector{SessionID: id})
	p.a.Control.AwaitReached(t, mark, aPull)
	p.b.Control.Release(t, bPull.ID)
	atB := movedFrame(t, stand, "O7d U", relayInbox(atA), "2")
	awaitAtLeast(t, p.b, outcomeSeries(outcomeReceived), beforeB[outcomeSeries(outcomeReceived)]+1)
	stand.Reply(atA, bus.RelayReplyDone)
	stand.Reply(atB, bus.RelayReplyDone)
	awaitAtLeast(t, p.a, outcomeSeries(outcomeDone), beforeA[outcomeSeries(outcomeDone)]+1)
	awaitAtLeast(t, p.b, outcomeSeries(outcomeDone), beforeB[outcomeSeries(outcomeDone)]+1)
	p.settled(t, id, uSeq)
	p.a.Control.Release(t, heard.ID)
	awaitRelayLeft(t, p.a, mark, id)
	p.a.Control.Release(t, aPull.ID)
	p.delta(t, p.a, beforeA, outcomeCounts{
		outcomeSeries(outcomeSent): 1, outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1,
	})
	p.delta(t, p.b, beforeB, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames() - 1), outcomeSeries(outcomeRedelivered): float64(stand.Frames() - 1),
		outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1, moveSeries(moveMachine): 1,
	})
}

// machineSessions is every session whose record in the bucket, read through the test's own
// connection, names consumer delivery through machine, sorted.
func (p *outcomesProof) machineSessions(t *testing.T, machine string) []string {
	t.Helper()
	kv, err := p.publisher.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := kv.Keys()
	if err != nil {
		t.Fatalf("list the session records: %v", err)
	}
	var ids []string
	for _, key := range keys {
		entry, err := kv.Get(key)
		if err != nil {
			t.Fatalf("read the record of %s: %v", key, err)
		}
		var record session.SessionEntry
		if err := json.Unmarshal(entry.Value(), &record); err != nil {
			t.Fatalf("decode the record of %s: %v", key, err)
		}
		if record.MachineID == machine && record.Delivery == session.DeliveryConsumer {
			ids = append(ids, key)
		}
	}
	slices.Sort(ids)
	return ids
}

// loggedRelayIDs is the relay ids of l's relay log records of event.
func loggedRelayIDs(l *listenertest.Listener, event string) []string {
	var ids []string
	for _, record := range listenerRecords(l, event, nil) {
		ids = append(ids, record["relay_id"].(string))
	}
	return ids
}

// awaitGainRelays waits, from mark on, for l's relay of each of sessions to send its first pull
// request: a relay's move is judged and counted at its first successful start, before it pulls,
// so once each has pulled, the moves of the gain are all counted, whatever they number.
func awaitGainRelays(t *testing.T, l *listenertest.Listener, mark uint64, sessions []string) {
	t.Helper()
	for _, sessionID := range sessions {
		l.Control.Await(t, mark, sessionID+"'s relay to pull after the gain", func(e listenertest.Event) bool {
			return e.Kind == listenertest.EventPullRequest && e.SessionID == sessionID
		})
	}
}

// O-binding: C starts with A's machine id while A holds the binding, so its bind finds A holding
// it and waits; a new session registered at C before it binds is relayed by A. A stops by SIGTERM,
// as a rolling deploy stops the old process: each of A's live relays ends once, its open receipts
// counted, and C binds and relays every session of the machine, each a binding move. A's and B's
// machine moves stay as the earlier cases left them, and C counts none.
func (p *outcomesProof) rollingDeploy(t *testing.T) {
	const fresh = "ses_outcomes_binding_new"
	bMachine := processSeries(t, p.b, moveSeries(moveMachine))
	if got := processSeries(t, p.a, moveSeries(moveMachine)); got != 0 {
		t.Errorf("A counted %g machine moves, want none: no session moved to it", got)
	}
	p.c = p.listener(t, outcomesMachineA, false, `"msg":"subscribe failed, retrying"`)
	stand := listenertest.StartStandIn(p.t, testnats.Connect(p.t, p.uri), fresh, listenertest.Done)
	p.registerAt(t, p.c, fresh, "epoch-1")
	storeFor(t, p.publisher, contracts.LegacyAgentSubject(fresh), "binding before C binds")
	aInbox := relayInbox(nextOf(t, stand, "binding before C binds"))
	if got := processSeries(t, p.a, outcomeSeries(outcomeSent)); got == 0 {
		t.Fatal("UNKNOWN: A has sent nothing")
	}
	p.beat.move(p.a.Port, p.c.Port)
	open := processSeries(t, p.a, openReceiptsMetric)
	ended := loggedRelayIDs(p.a, relayEventEnd)
	var live []string
	for _, relayID := range loggedRelayIDs(p.a, relayEventStart) {
		if !slices.Contains(ended, relayID) {
			live = append(live, relayID)
		}
	}
	listed := p.machineSessions(t, outcomesMachineA)
	if !slices.Contains(listed, fresh) {
		t.Fatalf("UNKNOWN: the bucket lists %v for %s, without the new session %s", listed, outcomesMachineA, fresh)
	}
	mark := p.c.Control.Seq(t)
	p.a.Terminate(t)
	p.a.WaitExit(t, "SIGTERM")
	p.c.WaitForOutput(t, readyLine)
	p.c.Control.Await(t, mark, "C's gain", func(e listenertest.Event) bool { return e.Kind == listenertest.EventGainStart })
	awaitGainRelays(t, p.c, mark, listed)
	requireProcessMoves(t, p.c, 0, float64(len(listed)))
	if got := processSeries(t, p.b, moveSeries(moveMachine)); got != bMachine {
		t.Errorf("B's machine moves read %g after the deploy, want %g", got, bMachine)
	}
	storeFor(t, p.publisher, contracts.LegacyAgentSubject(fresh), "binding after C binds")
	if inbox := relayInbox(nextOf(t, stand, "binding after C binds")); inbox == aInbox {
		t.Errorf("the new session's frame after the deploy came from A's inbox %s", inbox)
	}

	// Each relay A held when it stopped ends once, and its ends count A's open receipts.
	ends := map[string]int{}
	var stopOpen float64
	for _, record := range listenerRecords(p.a, relayEventEnd, nil) {
		relayID := record["relay_id"].(string)
		ends[relayID]++
		if slices.Contains(live, relayID) {
			stopOpen += float64(recordNumber(t, record, "open_receipts"))
			if cause := record["cause"]; cause != "listener_stopping" && cause != "binding_lost" {
				t.Errorf("A's relay %s ended %v at the stop, want listener_stopping or binding_lost", relayID, record)
			}
		}
	}
	for _, relayID := range live {
		if ends[relayID] != 1 {
			t.Errorf("A's relay %s, live at the stop, ended %d times, want once", relayID, ends[relayID])
		}
	}
	for relayID, n := range ends {
		if n != 1 {
			t.Errorf("A's relay %s ended %d times, want once", relayID, n)
		}
	}
	if stopOpen != open {
		t.Errorf("A's relay ends at the stop count %g open receipts, and its gauge read %g before it", stopOpen, open)
	}
}

// O-first-bind: D starts with A's machine id while C holds the binding, held before its first bind
// with its /v1 open, and a session C relays, whose consumer is older than D, registers at D. After
// D started, C recreates another session's consumer (an unanswered frame, its pause, the
// session's received to the probe, RestartAtFloor) and delivers from it, and E starts held too and
// a new session registers at E. C stops; D binds with no holder, and its first gain counts a
// binding move for each session whose consumer the test's own reads find older than D or
// delivered from, the session registered at D and the recreated one among them, and none for E's
// new session; E's bind then waits.
func (p *outcomesProof) firstBind(t *testing.T) {
	const recreated, fresh, older = "ses_outcomes_first_bind_recreated", "ses_outcomes_first_bind_new", "ses_outcomes_o3"
	var copies atomic.Int32
	recreatedStand := listenertest.StartStandIn(p.t, testnats.Connect(p.t, p.uri), recreated, func(f listenertest.Frame) []string {
		if strings.Contains(string(f.Msg.Data), "recreated by C") {
			switch copies.Add(1) {
			case 1:
				return nil
			case 2:
				return listenertest.Received(f)
			}
		}
		return listenertest.Done(f)
	})
	p.registerAt(t, p.c, recreated, "epoch-1")
	requireFrameOf(t, recreatedStand, p.publisher, recreated, "relayed by C before D starts")
	startedFrom := serverNow(t, p.publisher)
	p.d = p.listener(t, outcomesMachineA, true, "")
	startedTo := serverNow(t, p.publisher)
	p.registerAt(t, p.d, older, "epoch-1")
	seq := storeFor(t, p.publisher, contracts.LegacyAgentSubject(recreated), "recreated by C")
	nextOf(t, recreatedStand, "recreated by C")
	nextOf(t, recreatedStand, "recreated by C")
	nextOf(t, recreatedStand, "recreated by C")
	p.settled(t, recreated, seq)
	if info := sessionConsumerInfo(t, p.publisher, recreated); !info.Created.After(startedTo) || info.Delivered.Consumer == 0 {
		t.Fatalf("UNKNOWN: %s's consumer reads created %s, delivered %d; want it recreated after D's start (%s) and delivered from", recreated, info.Created, info.Delivered.Consumer, startedTo)
	}
	if info := sessionConsumerInfo(t, p.publisher, older); !info.Created.Before(startedFrom) {
		t.Fatalf("UNKNOWN: %s's consumer reads created %s, not before D's start (%s)", older, info.Created, startedFrom)
	}
	p.e = p.listener(t, outcomesMachineA, true, "")
	freshStand := listenertest.StartStandIn(p.t, testnats.Connect(p.t, p.uri), fresh, listenertest.Done)
	p.registerAt(t, p.e, fresh, "epoch-1")
	if info := sessionConsumerInfo(t, p.publisher, fresh); !info.Created.After(startedTo) || info.Delivered.Consumer != 0 {
		t.Fatalf("UNKNOWN: %s's consumer reads created %s, delivered %d; want it created after D's start with nothing delivered", fresh, info.Created, info.Delivered.Consumer)
	}
	listed := p.machineSessions(t, outcomesMachineA)
	var counted float64
	for _, sessionID := range listed {
		info := sessionConsumerInfo(t, p.publisher, sessionID)
		if !info.Created.Before(startedFrom) && !info.Created.After(startedTo) {
			t.Fatalf("UNKNOWN: %s's consumer was created at %s, between the reads around D's start", sessionID, info.Created)
		}
		if info.Created.Before(startedFrom) || info.Delivered.Consumer > 0 {
			counted++
		}
	}
	for _, sessionID := range []string{older, recreated, fresh} {
		if !slices.Contains(listed, sessionID) {
			t.Fatalf("UNKNOWN: the bucket lists %v, without %s", listed, sessionID)
		}
	}
	p.beat.move(p.c.Port, p.d.Port)
	p.c.Terminate(t)
	p.c.WaitExit(t, "SIGTERM")
	awaitDurableInfo(t, p.publisher, bus.ListenerDurable(outcomesMachineA), false)
	mark := p.d.Control.Seq(t)
	releaseFirstBind(t, p.d)
	p.d.Control.Await(t, mark, "D's first gain", func(e listenertest.Event) bool { return e.Kind == listenertest.EventGainStart })
	awaitGainRelays(t, p.d, mark, listed)
	requireFrameOf(t, freshStand, p.publisher, fresh, "E's new session through D")
	requireProcessMoves(t, p.d, 0, counted)
	p.e.Control.Release(t, initialBindHold(t, p.e).ID)
	p.e.WaitForOutput(t, `"msg":"subscribe failed, retrying"`)
	requireProcessMoves(t, p.e, 0, 0)
}

// Each named step is one D12 case, driven through the processes' own routes and barriers.
func TestTheDeliveryOutcomesOfAListenerProcessEqualTheSessionsReceipts(t *testing.T) {
	t.Parallel()
	p := newOutcomesProof(t)
	if !t.Run("O6 frame gap with a framed copy", p.frameGap) {
		return
	}
	if !t.Run("O1 delivery one resend after a pause", p.pauseResend) {
		return
	}
	if !t.Run("O1b replacement and reconnect retain one receipt", p.replacement) {
		return
	}
	if !t.Run("O2 duplicate received and nak", p.nak) {
		return
	}
	if !t.Run("O3 done is itself a receipt", p.doneOnly) {
		return
	}
	if !t.Run("O-refusal oversized frame leaves the next deliverable", p.refusal) {
		return
	}
	if !t.Run("O-never unanswered frames and kept window", p.neverAnswers) {
		return
	}
	if !t.Run("O-dead-letter holder lacks the kept copy mode", p.deadLetter) {
		return
	}
	if !t.Run("O4 a lapsed record whose consumer stays", p.lapsedRecord) {
		return
	}
	if !t.Run("O-clean-stop owed messages expire as session_gone", p.cleanStop) {
		return
	}
	if !t.Run("O-reap records past the gone horizon", p.reap) {
		return
	}
	if !t.Run("O-lifecycle sends and fan-out skips of unresponsive sessions", p.lifecycle) {
		return
	}
	if !t.Run("O5 an interior removal of a framed message", p.interiorRemoval) {
		return
	}
	if !t.Run("O7 a two-listener hand-over", p.handOver) {
		return
	}
	if !t.Run("O7c an overlap with a recreation", p.overlapRecreation) {
		return
	}
	if !t.Run("O7d an overlap with no recreation", p.overlapKept) {
		return
	}
	if !t.Run("O-binding a rolling deploy", p.rollingDeploy) {
		return
	}
	if !t.Run("O-first-bind a first bind with no holder", p.firstBind) {
		return
	}
}
