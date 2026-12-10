package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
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
	a         *listenertest.Listener
	beat      *pacedBeat
}

func newOutcomesProof(t *testing.T) *outcomesProof {
	t.Helper()
	_, uri := testnats.StartConfig(t, "max_payload: 65536\n", []string{"-js"}, true)
	p := &outcomesProof{t: t, uri: uri}
	p.binary = listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{
		"main.storeRequestWaitBuild=150s", "main.roleKeepWindowBuild=20s",
	}})
	p.a = p.listener(t, "outcomes-a", false, relayLogOn)
	p.publisher = connectPublisher(t, uri)
	p.beat = startPacedBeat(t, gapRecordAge/5)
	return p
}

func (p *outcomesProof) listener(t *testing.T, machine string, held bool, env ...string) *listenertest.Listener {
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
		l.WaitForOutput(t, readyLine)
	}
	p.t.Cleanup(func() {
		if p.t.Failed() {
			p.t.Logf("listener %s on port %d:\n%s", machine, l.Port, l.Output.String())
		}
	})
	return l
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
// make all preceding accounting visible; this is not a timed wait for a wrong counter to change.
func (p *outcomesProof) delta(t *testing.T, l *listenertest.Listener, before, want outcomeCounts) {
	t.Helper()
	after := outcomeSnapshot(t, l)
	for key, previous := range before {
		if got := after[key] - previous; got != want[key] {
			t.Errorf("listener port %d: %s grew by %g, want %g", l.Port, key, got, want[key])
		}
	}
}

func (p *outcomesProof) settled(t *testing.T, id string, through uint64) {
	t.Helper()
	testwait.Until(t, id+"'s consumer to acknowledge its completed frames", func() (string, bool) {
		info := sessionConsumerInfo(t, p.publisher, id)
		return fmt.Sprintf("floor %d, pending acks %d", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream >= through && info.NumAckPending == 0
	})
}

// O6 comes first on the fresh stream: only m0 is framed before the prefix disappears. The restart
// must mark m2 with a gap, while the presence observer expires m0 alone, not unframed m1.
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
	p.a.Control.AwaitReached(t, 0, hold)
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
	answer.Store(true)
	p.a.Control.Release(t, hold.ID)
	frame := nextOf(t, stand, "O6 m2")
	if frame.Msg.Header.Get(relayHeaderGap) != "true" {
		t.Errorf("m2 carries Envoy-Gap %q, want true", frame.Msg.Header.Get(relayHeaderGap))
	}
	p.settled(t, id, m2)
	stepPresence(t, p.a.Control)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeDone): 1,
		outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeGap): 1,
		outcomeSeries(outcomeExpired): 1, expirySeries(expiryStreamRemoved): 1,
	})
}

// O1: f has no receipt before the recreation; g's receipt is already counted when the run
// pauses. Both copies after the recreation are numbered one, but g gets no second receipt.
func (p *outcomesProof) pauseResend(t *testing.T) {
	const id = "ses_outcomes_o1"
	var complete atomic.Bool
	stand, boundary := p.session(t, id, func(f listenertest.Frame) []string {
		if complete.Load() {
			return listenertest.Done(f)
		}
		if strings.Contains(string(f.Msg.Data), "O1 g") {
			return listenertest.Received(f)
		}
		return nil
	})
	p.beat.drop(id)
	before := outcomeSnapshot(t, p.a)
	hold := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id})
	f := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O1 f")
	g := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O1 g")
	nextOf(t, stand, "O1 f")
	nextOf(t, stand, "O1 g")
	if f <= boundary || g <= boundary {
		t.Fatalf("the two stores %d, %d must be above A's recorded H %d", f, g, boundary)
	}
	waitProcessSeries(t, p.a, outcomeSeries(outcomeReceived), before[outcomeSeries(outcomeReceived)]+1)
	p.a.Control.AwaitReached(t, 0, hold)
	complete.Store(true)
	p.a.Control.Release(t, hold.ID)
	for _, text := range []string{"O1 f", "O1 g"} {
		if frame := nextOf(t, stand, text); frame.Msg.Header.Get(relayHeaderDelivered) != "1" {
			t.Errorf("the copy of %s after recreation has Envoy-Delivered %q, want 1", text, frame.Msg.Header.Get(relayHeaderDelivered))
		}
	}
	p.settled(t, id, g)
	recreated := awaitLogRecords(t, p.a, relayEventConsumerRecreated, map[string]any{"session_id": id}, 1)[0]
	if h := recordNumber(t, recreated, "boundary"); h < g {
		t.Errorf("A's recreation reports H %d below g at %d", h, g)
	}
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeReceived): 1,
		handoverReceiptsMetric: 1, outcomeSeries(outcomeDone): 2,
		outcomeSeries(outcomeRedelivered): float64(stand.Frames() - 2),
	})
	p.beat.set(id, p.a.Port, consumerRegistration(id, "epoch-1"))
}

// O1b: an epoch change replaces a run, and a same-epoch reconnect starts a new pass of that
// replacement. Neither ends the relay or forgets its receipt of f. Each pause is held before
// restart, so registrations cannot race the backoff.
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
	oldHold := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id})
	f := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O1b f")
	g := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O1b g")
	nextOf(t, stand, "O1b f")
	nextOf(t, stand, "O1b g")
	if f <= boundary || g <= boundary {
		t.Fatal("the initial O1b frames must be above A's recorded H")
	}
	waitProcessSeries(t, p.a, openReceiptsMetric, before[openReceiptsMetric]+1)
	old := p.a.Control.AwaitReached(t, 0, oldHold)
	newStart := p.a.Control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: id})
	mark := p.a.Control.Seq(t)
	body := consumerRegistration(id, "epoch-2")
	registerAnswer(t, p.a.Port, body)
	replacement := p.a.Control.Await(t, mark, "the replacement run held before its start", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventReached && e.Hold == oldHold.ID && e.RunID != old.RunID
	})
	records := listenerRecords(p.a, relayEventRunReplaced, map[string]any{"session_id": id})
	if len(records) != 1 {
		t.Fatalf("the new run reached its start but wrote %d run_replaced records, want one: %v", len(records), records)
	}
	record := records[0]
	if record["relay_id"] != old.RelayID || record["run_id"] != replacement.RunID || record["cause"] != "new_epoch" {
		t.Fatalf("the epoch change wrote %v, want new_epoch in relay %s, new run %s", record, old.RelayID, replacement.RunID)
	}
	p.a.Control.Release(t, oldHold.ID)
	started := p.a.Control.AwaitReached(t, mark, newStart)
	if started.RunID != replacement.RunID || started.Boundary == nil || !started.Boundary.Created {
		t.Fatalf("the new run did not recreate its consumer: %+v", started)
	}
	reconnect := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id, RunID: replacement.RunID})
	p.a.Control.Release(t, newStart.ID)
	nextOf(t, stand, "O1b f")
	nextOf(t, stand, "O1b g")
	p.a.Control.AwaitReached(t, mark, reconnect)
	complete.Store(true)
	registerAnswer(t, p.a.Port, body)
	p.a.Control.Release(t, reconnect.ID)
	for _, text := range []string{"O1b f", "O1b g"} {
		if frame := nextOf(t, stand, text); frame.Msg.Header.Get(relayHeaderDelivered) != "1" {
			t.Errorf("the reconnect's copy of %s is delivery %q, want 1", text, frame.Msg.Header.Get(relayHeaderDelivered))
		}
	}
	p.settled(t, id, g)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeReceived): 1,
		handoverReceiptsMetric: 1, outcomeSeries(outcomeDone): 2,
		outcomeSeries(outcomeRedelivered): float64(stand.Frames() - 2),
	})
	if ends := listenerRecords(p.a, relayEventEnd, map[string]any{"session_id": id}); len(ends) != 0 {
		t.Errorf("replacement and reconnect ended the relay: %v", ends)
	}
	p.beat.set(id, p.a.Port, body)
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
	if _, err := p.publisher.JS().Publish(subject, data, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the envelope below max_payload: %v", err)
	}
	marker := storeFor(t, p.publisher, subject, "the marker after the refused frame")
	if frame := stand.Next(t); !strings.Contains(string(frame.Msg.Data), "the marker after the refused frame") {
		t.Errorf("the oversized frame reached the session: %s", frame.Msg.Data)
	}
	p.settled(t, id, marker)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeReceived): 1,
		outcomeSeries(outcomeDone): 1, outcomeSeries(outcomeRefused): 1, refusalSeries(refusalTooLarge): 1,
	})
}

func proofFrameSeq(t *testing.T, f listenertest.Frame) uint64 {
	t.Helper()
	seq, err := strconv.ParseUint(f.Msg.Header.Get(relayHeaderStreamSeq), 10, 64)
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

func (p *outcomesProof) stopSession(t *testing.T, id string, owed float64) {
	t.Helper()
	p.beat.drop(id)
	before := processSeries(t, p.a, expirySeries(expirySessionGone))
	status, body := callListener(t, p.a.Port, http.MethodDelete, "/v1/sessions/"+id, "")
	if status/100 != 2 {
		t.Fatalf("stop %s: %d %s", id, status, body)
	}
	awaitLogRecords(t, p.a, relayEventEnd, map[string]any{"session_id": id}, 1)
	waitProcessSeries(t, p.a, expirySeries(expirySessionGone), before+owed)
}

// The silent session's first pause is held before restart, keeping the count stable while its
// kept role copy crosses its real-time window. The deadline comes from the listener's 202,
// which names the server's stored time plus the test executable's 20-second window.
func (p *outcomesProof) neverAnswers(t *testing.T) {
	const id, sender, role = "ses_outcomes_never", "ses_outcomes_expiry_sender", "outcomes-never"
	senderStand, _ := p.session(t, sender, listenertest.Done)
	stand, _ := p.session(t, id, listenertest.Nothing)
	before := outcomeSnapshot(t, p.a)
	hold := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id})
	for i := range 2 {
		storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), fmt.Sprintf("never answered %d", i))
		stand.Next(t)
	}
	p.a.Control.AwaitReached(t, 0, hold)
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
		outcomeSeries(outcomeSent):     float64(stand.Frames() + senderStand.Frames()),
		outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1,
		outcomeSeries(outcomeExpired): 1, expirySeries(expiryKeptHour): 1,
		outcomeSeries(outcomeDeadLetter): 1, awaitingReceiptMetric: 2,
	})
	if replies := stand.Receipts(); replies != 0 {
		t.Errorf("the silent stand-in answered %d receipts, want none", replies)
	}
	// End the silent fixture before the other cases, so its future pauses add no background
	// work. This explicit consumer deletion owes two messages, apart from the case above.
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
}
