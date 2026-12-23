package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	aloneProcessWindow      = time.Hour
	aloneProcessAckWait     = 2 * aloneProcessWindow
	processStoreRequestWait = 2 * time.Hour
	aloneWindow             = 20 * time.Millisecond
	aloneMachineA           = "alone-a"
	aloneMachineB           = "alone-b"
	aloneNoListener         = "alone-absent"
)

var aloneEventLines = []string{"listener received", "listener agent wake reported"}

const aloneWakeNotStored = "listener agent wake not stored"

func eventLines(logs, eventID string) []string {
	var names []string
	for line := range strings.SplitSeq(logs, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["event_id"] != eventID {
			continue
		}
		if name, ok := record["msg"].(string); ok {
			names = append(names, name)
		}
	}
	return names
}

func eventLineNames(logs, eventID string) []string {
	names := map[string]bool{}
	for _, name := range eventLines(logs, eventID) {
		names[name] = true
	}
	return slices.Sorted(maps.Keys(names))
}

func requireEventLines(t *testing.T, what, logs, eventID string, allowed ...string) {
	t.Helper()
	for _, name := range eventLineNames(logs, eventID) {
		if !slices.Contains(allowed, name) {
			t.Errorf("%s logged %q for event %s, want only lines among %q", what, name, eventID, allowed)
		}
	}
}

func requireWakeAfterOneWait(t *testing.T, listener *aloneListener, item contracts.Envelope) {
	t.Helper()
	want := []string{"listener received", "listener received", "listener agent wake reported"}
	var got []string
	for _, line := range eventLines(listener.Output.String(), item.EventID) {
		if slices.Contains(aloneEventLines, line) {
			got = append(got, line)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("listener %s wrote %q for event %s, want %q: the first delivery waits, and the next one reports the wake", listener.name, got, item.EventID, want)
	}
}

type aloneWake struct {
	session string
	seq     uint64
}

func requireWakes(t *testing.T, wakes []aloneWake, want int) {
	t.Helper()
	if len(wakes) != want {
		t.Errorf("the stream holds %d wake reports for the session (%+v), want %d", len(wakes), wakes, want)
	}
}

type ackRecord struct {
	subject   string
	consumer  string
	seq       uint64
	delivered uint64
	answer    string
	delay     time.Duration
}

func (a ackRecord) String() string {
	return fmt.Sprintf("%s (delay %s) to delivery %d of stream sequence %d on %s", a.answer, a.delay, a.delivered, a.seq, a.consumer)
}

func (a ackRecord) waited(delay time.Duration) bool {
	return a.answer == string(natsserver.AckNak) && a.delay == delay
}

func (a ackRecord) acknowledged() bool {
	return a.answer == string(natsserver.AckAck)
}

func readAck(msg *natsgo.Msg) (ackRecord, bool) {
	meta, err := (&natsgo.Msg{Reply: msg.Subject, Sub: msg.Sub}).Metadata()
	if err != nil {
		return ackRecord{}, false
	}
	record := ackRecord{subject: msg.Subject, consumer: meta.Consumer, seq: meta.Sequence.Stream, delivered: meta.NumDelivered, answer: string(natsserver.AckAck)}
	body := bytes.TrimSpace(msg.Data)
	if len(body) > 0 {
		record.answer, _, _ = strings.Cut(string(body), " ")
	}
	if arg, nak := bytes.CutPrefix(body, natsserver.AckNak); nak {
		record.answer = string(natsserver.AckNak)
		if arg = bytes.TrimSpace(arg); len(arg) > 0 {
			if arg[0] == '{' {
				var options natsserver.ConsumerNakOptions
				if json.Unmarshal(arg, &options) == nil {
					record.delay = options.Delay
				}
			} else if delay, err := time.ParseDuration(string(arg)); err == nil {
				record.delay = delay
			}
		}
	}
	return record, true
}

type ackWatch struct {
	conn *natsgo.Conn

	mu      sync.Mutex
	answers []ackRecord
	taken   []natsserver.JSConsumerDeliveryNakAdvisory
}

func watchAcks(t *testing.T, uri string) *ackWatch {
	t.Helper()
	w := &ackWatch{conn: testnats.Connect(t, uri)}
	t.Cleanup(w.conn.Close)
	if _, err := w.conn.Subscribe("$JS.ACK.>", func(msg *natsgo.Msg) {
		if record, ok := readAck(msg); ok {
			w.mu.Lock()
			w.answers = append(w.answers, record)
			w.mu.Unlock()
		}
	}); err != nil {
		t.Fatalf("read the consumers' answers: %v", err)
	}
	if _, err := w.conn.Subscribe(natsserver.JSAdvisoryConsumerMsgNakPre+".>", func(msg *natsgo.Msg) {
		var advisory natsserver.JSConsumerDeliveryNakAdvisory
		if json.Unmarshal(msg.Data, &advisory) == nil {
			w.mu.Lock()
			w.taken = append(w.taken, advisory)
			w.mu.Unlock()
		}
	}); err != nil {
		t.Fatalf("read the server's NAK advisories: %v", err)
	}
	if err := w.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the answer readers: %v", err)
	}
	return w
}

func (w *ackWatch) of(consumer string, seq uint64) []ackRecord {
	w.mu.Lock()
	defer w.mu.Unlock()
	var found []ackRecord
	for _, record := range w.answers {
		if record.consumer == consumer && record.seq == seq {
			found = append(found, record)
		}
	}
	return found
}

func (w *ackWatch) answer(t *testing.T, consumer string, seq, delivered uint64) ackRecord {
	t.Helper()
	settles := func(record ackRecord) bool {
		return record.delivered == delivered && record.answer != string(natsserver.AckProgress)
	}
	read := testwait.Until(t, fmt.Sprintf("%s's answer to delivery %d of stream sequence %d", consumer, delivered, seq), func() ([]ackRecord, bool) {
		of := w.of(consumer, seq)
		return of, slices.ContainsFunc(of, settles)
	})
	return read[slices.IndexFunc(read, settles)]
}

func (w *ackWatch) redeliverNow(t *testing.T, first ackRecord) {
	t.Helper()
	testwait.Until(t, "the server to take "+first.String(), func() (int, bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		taken := 0
		for _, advisory := range w.taken {
			if advisory.Consumer == first.consumer && advisory.StreamSeq == first.seq && advisory.Deliveries == first.delivered {
				taken++
			}
		}
		return taken, taken > 0
	})
	if err := w.conn.Publish(first.subject, natsserver.AckNak); err != nil {
		t.Fatalf("ask for the next delivery of stream sequence %d on %s: %v", first.seq, first.consumer, err)
	}
	if err := w.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the NAK of stream sequence %d on %s: %v", first.seq, first.consumer, err)
	}
}

type aloneListener struct {
	*listenerProcess
	name    string
	durable string
}

func (l *aloneListener) awaitInterest(t *testing.T, sessionID, machineID string) {
	t.Helper()
	what := fmt.Sprintf("listener %s's interest cache to hold a row of %s naming %q", l.name, sessionID, machineID)
	if machineID == "" {
		what = fmt.Sprintf("listener %s's interest cache to hold no row of %s", l.name, sessionID)
	}
	testwait.Until(t, what, func() (string, bool) {
		status, body := callListener(t, l.port, http.MethodGet, "/v1/interests/", "")
		var rows []struct {
			SessionID string `json:"session_id"`
			MachineID string `json:"machine_id"`
		}
		if status != http.StatusOK || json.Unmarshal([]byte(body), &rows) != nil {
			return fmt.Sprintf("%d %s", status, body), false
		}
		for _, row := range rows {
			if row.SessionID == sessionID {
				return "a row naming " + row.MachineID, row.MachineID == machineID
			}
		}
		return "no row", machineID == ""
	})
}

type aloneException struct {
	lane    string
	eventID string
}

func exceptionEventID(data []byte) string {
	var exception contracts.Envelope
	var payload deliveryExceptionPayload
	if json.Unmarshal(data, &exception) != nil || json.Unmarshal([]byte(exception.Payload), &payload) != nil {
		return ""
	}
	return payload.EventID
}

type processRig struct {
	uri       string
	publisher *bus.Client
	acks      *ackWatch
	consumers *bus.SessionConsumers

	wakeMu  sync.Mutex
	wakeSeq uint64
	wakes   []aloneWake
}

func (r *processRig) readWakes(t *testing.T) {
	t.Helper()
	wakes, err := r.publisher.JS().Subscribe(bus.LegionWakeTopic, func(msg *natsgo.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			return
		}
		r.wakeMu.Lock()
		defer r.wakeMu.Unlock()
		r.wakeSeq = meta.Sequence.Stream
		var item contracts.Envelope
		var report wakeReport
		if json.Unmarshal(msg.Data, &item) != nil || json.Unmarshal([]byte(item.Payload), &report) != nil || report.Kind != wakeKindAgent {
			return
		}
		r.wakes = append(r.wakes, aloneWake{session: report.Session, seq: meta.Sequence.Stream})
	}, natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("read the wake reports the stream stores: %v", err)
	}
	t.Cleanup(func() { _ = wakes.Unsubscribe() })
	if err := r.publisher.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the wake reader: %v", err)
	}
}

func aloneListenerBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "envoy-listener",
		Flags: []string{"-ldflags", "-X main.publishAckWaitBuild=" + aloneProcessWindow.String() +
			" -X main.consumerAckWaitBuild=" + aloneProcessAckWait.String() + " -X main.storeRequestWaitBuild=" + processStoreRequestWait.String() +
			" -X main.sendRequestBudgetBuild=" + processStoreRequestWait.String()},
	})
}

func startAloneListener(t *testing.T, binary, uri, name, machineID string) *aloneListener {
	t.Helper()
	return &aloneListener{
		listenerProcess: startListenerProcess(t, binary, uri, machineID, "ENVOY_UNPLACEABLE_RETRY_WINDOW="+aloneProcessWindow.String()),
		name:            name,
		durable:         bus.ListenerDurable(machineID),
	}
}

type aloneRig struct {
	processRig
	a, b *aloneListener

	mu         sync.Mutex
	exceptions []aloneException
}

func startAloneRig(t *testing.T) *aloneRig {
	t.Helper()
	_, uri := testnats.Start(t)
	binary := aloneListenerBinary(t)
	rig := &aloneRig{processRig: processRig{uri: uri, acks: watchAcks(t, uri), consumers: observeConsumers(t, uri)}}
	rig.a, rig.b = startAloneListener(t, binary, uri, "A", aloneMachineA), startAloneListener(t, binary, uri, "B", aloneMachineB)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener A's output:\n%s\nlistener B's output:\n%s", rig.a.Output.String(), rig.b.Output.String())
		}
	})
	rig.a.waitHealthy(t)
	rig.b.waitHealthy(t)
	publisher, err := bus.Connect([]string{uri}, bus.WithName("listener-test-publisher"), answeredRequests(t),
		bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, publisher) })
	rig.publisher = publisher
	rig.readWakes(t)
	exceptions, err := rig.publisher.Conn.Subscribe(bus.ExceptionTopicPrefix+contracts.AgentTopicPrefix+">", func(msg *natsgo.Msg) {
		rig.mu.Lock()
		rig.exceptions = append(rig.exceptions, aloneException{lane: msg.Subject, eventID: exceptionEventID(msg.Data)})
		rig.mu.Unlock()
	})
	if err != nil {
		t.Fatalf("read the exceptions published on the agent subjects' lanes: %v", err)
	}
	t.Cleanup(func() { _ = exceptions.Unsubscribe() })
	if err := rig.publisher.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the exception reader: %v", err)
	}
	control := listenerTestEnvelope(contracts.LegacyAgentSubject("ses_l1_exception_control"), "l1-exception-control")
	rig.publishExceptionMarker(t, control)
	return rig
}

func (r *aloneRig) listeners() []*aloneListener { return []*aloneListener{r.a, r.b} }

func (r *processRig) store(t *testing.T, sessionID string) (contracts.Envelope, uint64) {
	t.Helper()
	item := newEnvelope("dispatch", contracts.LegacyAgentSubject(sessionID), "a comment for "+sessionID)
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode the message for %s: %v", sessionID, err)
	}
	ack, err := r.publisher.JS().Publish(item.Topic, data)
	if err != nil {
		t.Fatalf("store the message for %s: %v", sessionID, err)
	}
	return item, ack.Sequence
}

func (r *processRig) storedWakes(t *testing.T, sessionID string) []aloneWake {
	t.Helper()
	var last uint64
	switch msg, err := r.publisher.JS().GetLastMsg(bus.Stream, bus.LegionWakeTopic); {
	case err == nil:
		last = msg.Sequence
	case !errors.Is(err, natsgo.ErrMsgNotFound):
		t.Fatalf("read the stream's last message on %s: %v", bus.LegionWakeTopic, err)
	}
	testwait.Until(t, fmt.Sprintf("the wake reader to read the stream through sequence %d", last), func() (uint64, bool) {
		r.wakeMu.Lock()
		defer r.wakeMu.Unlock()
		return r.wakeSeq, r.wakeSeq >= last
	})
	r.wakeMu.Lock()
	defer r.wakeMu.Unlock()
	var found []aloneWake
	for _, wake := range r.wakes {
		if wake.session == sessionID {
			found = append(found, wake)
		}
	}
	return found
}

func (r *processRig) requireWaited(t *testing.T, listener *aloneListener, seq uint64) ackRecord {
	t.Helper()
	first := r.acks.answer(t, listener.durable, seq, 1)
	if !first.waited(aloneProcessWindow) {
		t.Fatalf("listener %s sent %s, want a NAK asking the server to wait the agent wait, %s", listener.name, first, aloneProcessWindow)
	}
	return first
}

func (r *processRig) requireAcknowledged(t *testing.T, listener *aloneListener, seq, delivered uint64) {
	t.Helper()
	if answer := r.acks.answer(t, listener.durable, seq, delivered); !answer.acknowledged() {
		t.Fatalf("listener %s sent %s, want an acknowledgement", listener.name, answer)
	}
}

func (r *processRig) requireHeld(t *testing.T, listener *aloneListener, seq, delivered uint64) {
	t.Helper()
	if answer := r.acks.answer(t, listener.durable, seq, delivered); !answer.waited(consumerCopyHold) {
		t.Fatalf("listener %s sent %s, want a NAK holding the copy %s for the session's consumer", listener.name, answer, consumerCopyHold)
	}
}

func (r *processRig) noneThroughMarkerOnceAcked(t *testing.T, standIn *sessionStandIn, sessionID string, seq uint64, summary string) relayedFrame {
	t.Helper()
	awaitAcked(t, r.consumers, sessionID, seq)
	return standIn.noneThroughPublishedMarker(t, r.publisher, contracts.LegacyAgentSubject(sessionID), summary)
}

func (r *aloneRig) awaitOutput(t *testing.T) {
	t.Helper()
	for _, listener := range r.listeners() {
		listener.awaitOutput(t)
	}
}

func (l *aloneListener) awaitOutput(t *testing.T) {
	t.Helper()
	marker := "ses_output_" + id.New()
	status, body := callListener(t, l.port, http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"`+marker+`","topics":["notifications.team.`+marker+`"]}`)
	testwait.Until(t, fmt.Sprintf("listener %s's line for the unsubscribe of %s, answered %d %s", l.name, marker, status, body), func() (int, bool) {
		lines := countRecords(l.listenerProcess, "listener unsubscribe", func(record map[string]any) bool {
			return record["session_id"] == marker
		})
		return lines, lines > 0
	})
}

func (r *aloneRig) publishExceptionMarker(t *testing.T, marker contracts.Envelope) {
	t.Helper()
	if err := publishDeliveryException(r.publisher, marker, "delivery_failed", ""); err != nil {
		t.Fatalf("publish an exception of %s on %s's lane: %v", marker.EventID, marker.Topic, err)
	}
	lane := bus.ExceptionTopicPrefix + marker.Topic
	testwait.Until(t, "the exception reader to read the exception of "+marker.EventID+" published on "+lane, func() (int, bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		read := len(r.exceptions)
		return read, slices.Contains(r.exceptions, aloneException{lane: lane, eventID: marker.EventID})
	})
}

func (r *aloneRig) requireQuiet(t *testing.T, item contracts.Envelope, also ...string) {
	t.Helper()
	allowed := slices.Concat(aloneEventLines, also)
	for _, listener := range r.listeners() {
		requireEventLines(t, "listener "+listener.name, listener.Output.String(), item.EventID, allowed...)
	}
	marker := listenerTestEnvelope(item.Topic, "l1-exception-marker-"+id.New())
	r.publishExceptionMarker(t, marker)
	lane := bus.ExceptionTopicPrefix + item.Topic
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, exception := range r.exceptions {
		if exception.lane == lane && exception.eventID != marker.EventID {
			t.Errorf("an exception of event %q was published on %s, want none", exception.eventID, lane)
		}
	}
}

func aloneLines(listener *listenerProcess, name, sessionID, eventID string) int {
	return countRecords(listener, name, func(record map[string]any) bool {
		return record["session_id"] == sessionID && (eventID == "" || record["event_id"] == eventID)
	})
}

func aloneReceived(listener *listenerProcess, eventID string) int {
	return countRecords(listener, "listener received", func(record map[string]any) bool {
		return record["event_id"] == eventID
	})
}

func requireOneWakeLine(t *testing.T, listener *aloneListener, item contracts.Envelope, sessionID string) {
	t.Helper()
	got := countRecords(listener.listenerProcess, "listener agent wake reported", func(record map[string]any) bool {
		return record["level"] == "INFO" && record["session_id"] == sessionID && record["event_id"] == item.EventID && record["topic"] == item.Topic
	})
	if got != 1 {
		t.Errorf("listener %s wrote %d INFO lines that it reported the wake of %s for event %s on %s, want one", listener.name, got, sessionID, item.EventID, item.Topic)
	}
}

func (r *aloneRig) stopCleanly(t *testing.T, listener *aloneListener, sessionID string) {
	t.Helper()
	if status, answer := callListener(t, listener.port, http.MethodDelete, "/v1/sessions/"+sessionID, ""); status != http.StatusOK {
		t.Fatalf("stop %s: status %d: %s", sessionID, status, answer)
	}
	r.awaitUnlisted(t, sessionID)
}

func (r *aloneRig) awaitUnlisted(t *testing.T, sessionID string) {
	t.Helper()
	for _, listener := range r.listeners() {
		testwait.Until(t, fmt.Sprintf("listener %s to list %s no more", listener.name, sessionID), func() (string, bool) {
			status, body := callListener(t, listener.port, http.MethodGet, "/v1/sessions", "")
			return fmt.Sprintf("%d %s", status, body), status == http.StatusOK && !strings.Contains(body, `"`+sessionID+`"`)
		})
	}
}

func putRecord(t *testing.T, client *bus.Client, sessionID string, entry session.SessionEntry) {
	t.Helper()
	value, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("encode the record of %s: %v", sessionID, err)
	}
	bucket, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if _, err := bucket.Put(sessionID, value); err != nil {
		t.Fatalf("store the record of %s: %v", sessionID, err)
	}
}

type aloneDeliveries struct {
	mu    sync.Mutex
	count []uint64
	seq   uint64
}

func (d *aloneDeliveries) add(meta *natsgo.MsgMetadata) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.count = append(d.count, meta.NumDelivered)
	d.seq = meta.Sequence.Stream
}

func (d *aloneDeliveries) seen() ([]uint64, uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.count), d.seq
}

func (d *aloneDeliveries) awaitSeen(t *testing.T, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the handler to see %d deliveries", n), func() ([]uint64, bool) {
		count, _ := d.seen()
		return count, len(count) >= n
	})
}

func heldToTheGiveUp(t testing.TB) *clocktest.Fake {
	return heldToTheGiveUpOn(t, clocktest.New(time.Unix(0, 0)))
}

func heldToTheGiveUpOn(t testing.TB, fake *clocktest.Fake) *clocktest.Fake {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return fake
	}
	left := end.Sub(testwait.Now())
	span := left + time.Minute
	var mu sync.Mutex
	done := false
	move := time.AfterFunc(left, func() {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return
		}
		armed := fake.Armed()
		past := "none is armed on it now"
		if len(armed) > 0 {
			past = fmt.Sprintf("the deadlines armed on it now: %v", armed)
		}
		t.Errorf("the test's give-up passed with a clock held to the give-up still held: heldToTheGiveUp moves that clock past every bound armed on it, so a call that waits on one, such as a start's hang guard, ends with that bound's error and not at the test binary's -timeout, and nothing the move makes happen is an answer this test waited for; %s", past)
		target := fake.Now().Add(span)
		if len(armed) > 0 && armed[len(armed)-1].After(target) {
			target = armed[len(armed)-1]
		}
		fake.StartMove("the move of a clock held to the give-up past every bound armed on it", target)
	})
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		done = true
		move.Stop()
	})
	return fake
}

func endUnansweredReads(t *testing.T, fake *clocktest.Fake, reads int) {
	t.Helper()
	for read := 1; read <= reads; read++ {
		fake.AwaitArmedAt(t, fmt.Sprintf("the bound of unanswered record read %d of %d", read, reads), fake.Now().Add(deliverySessionReadTimeout))
		fake.Advance(deliverySessionReadTimeout)
	}
}

func startAloneDelivery(t *testing.T, harness listenerDeliveryHarness, sessionID string, before func(*natsgo.Msg, *natsgo.MsgMetadata) bool, after func(*natsgo.MsgMetadata)) (unplaceableDeliveryRun, *aloneDeliveries) {
	t.Helper()
	cfg := harness.config
	cfg.unplaceableRetryWindow = aloneWindow
	if cfg.clock == nil {
		cfg.clock = heldToTheGiveUp(t)
	}
	handler := jetStreamDeliveryHandler(cfg)
	seen := &aloneDeliveries{}
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(sessionID), "l1-"+sessionID)
	run := startEnvelopeDeliveryThrough(t, harness, func(msg *natsgo.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			t.Errorf("read the metadata of a delivery of %s: %v", sessionID, err)
			return
		}
		if before != nil && !before(msg, meta) {
			return
		}
		handler(msg)
		seen.add(meta)
		if after != nil {
			after(meta)
		}
	}, sessionID, item)
	return run, seen
}

func holdUntil(t *testing.T, delivered uint64, released <-chan struct{}) func(*natsgo.Msg, *natsgo.MsgMetadata) bool {
	return func(_ *natsgo.Msg, meta *natsgo.MsgMetadata) bool {
		if meta.NumDelivered != delivered {
			return true
		}
		select {
		case <-released:
			return true
		case <-t.Context().Done():
			return false
		}
	}
}

func requireNoException(t *testing.T, run unplaceableDeliveryRun) {
	t.Helper()
	marker := listenerTestEnvelope(run.item.Topic, "l1-exception-marker-"+id.New())
	if err := publishDeliveryException(run.harness.client, marker, "delivery_failed", ""); err != nil {
		t.Fatalf("publish the marker exception on %s's lane: %v", marker.Topic, err)
	}
	message, err := run.exceptions.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the marker exception on %s's lane: %v", marker.Topic, err)
	}
	if exceptionEventID(message.Data) != marker.EventID {
		t.Errorf("a delivery exception was published: %s", message.Data)
	}
}

func storedWakeCount(t *testing.T, client *bus.Client) int {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: bus.LegionWakeTopic})
	if err != nil {
		t.Fatalf("read the stream's count of %s: %v", bus.LegionWakeTopic, err)
	}
	return int(info.State.Subjects[bus.LegionWakeTopic])
}

func sessionReadDenied() string {
	bucket := "KV_" + bus.SessionBucket
	return listenerGrant("$JS.API.DIRECT.GET."+bucket, "$JS.API.DIRECT.GET."+bucket+".>", "$JS.API.STREAM.MSG.GET."+bucket)
}

func lateAcknowledgementRig(t *testing.T) (listenerDeliveryHarness, *bus.Client, *testnats.Proxy, *ackWatch) {
	t.Helper()
	_, uri := testnats.StartConfig(t, listenerGrant(), []string{"-js"}, false)
	uri = asListenerUser(t, uri)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
		bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	t.Cleanup(client.Close)
	proxy := testnats.StartProxy(t, uri)
	publisher, err := bus.ConnectOwningStream([]string{proxy.URL()}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
		bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(clocktest.New(time.Unix(0, 0))))
	if err != nil {
		t.Fatalf("connect the listener's publishing client through the proxy: %v", err)
	}
	t.Cleanup(publisher.Close)
	harness := newListenerDeliveryHarnessOn(t, client)
	harness.config.client = publisher
	return harness, client, proxy, watchAcks(t, uri)
}

func freezeRepliesAtWakeReport(t *testing.T, proxy *testnats.Proxy, sessionID string) {
	t.Helper()
	report := proxy.Withhold(bus.LegionWakeTopic, sessionID)
	t.Cleanup(report.Release)
	go func() {
		select {
		case <-report.Held():
			proxy.FreezeServerReplies()
		case <-t.Context().Done():
		}
		report.Release()
	}()
}

func lateAcknowledgement(t *testing.T, client *bus.Client, proxy *testnats.Proxy) {
	t.Helper()
	testwait.Until(t, "the stream to hold the wake report whose acknowledgement the proxy holds", func() (int, bool) {
		stored := storedWakeCount(t, client)
		return stored, stored >= 1
	})
	testwait.Pause(wakeReportAttempt + wakeReportAttempt/2)
	proxy.Restore()
}

// TestAnAgentMessageIsTheSessionConsumersAlone is check l1. Each subtest is one row of it, and
// every row runs in parallel with the others.
//
// Rows a to f, i and l run on two listener processes A and B, built from this tree, on a NATS
// server of their own (aloneRig), each row on a session of its own. A message that waits is held
// there until the row asks for its next delivery, so the row reads the wait from the delay the
// listener asked for, reads that the first delivery reported no wake, and in row e registers the
// session again during the wait. A copy a listener holds for a session's own consumer (rows e, f
// and l) is held for consumerCopyHold, which the server times, and the row reads the answer to the
// delivery the server makes after it. Rows g and j change what the server lets the listener's user do between
// two deliveries of one message, and row h sends back each delivery but the last, so they run the
// listener's own durable handler in this process, where the test sees each delivery and holds the
// next one until the grant has changed: a process rig cannot say which delivery of a message a
// grant change came between. Row j's handler reads the session record on a clocktest.Fake, which
// the row moves past the read's bound once the read has armed it, and no further. In every
// in-process row the bound on the handler's wake report and the bound on the stream's
// acknowledgement of it run on a clock nothing moves past them before the give-up: heldToTheGiveUp;
// row j's fake, which the row moves only past each unanswered read's bound, before the report's
// attempt is armed; or row k's publisher's clocktest.Fake, which nothing moves at all. The process
// rigs' binary bounds them by an hour (aloneListenerBinary), so no row's count of reports turns on
// how soon an acknowledgement comes (row k). The in-process rows' clients and the process rigs'
// publisher hold their own timers to the give-up too (bus.WithClock(heldToTheGiveUp(t))), and the
// publisher its bound on an acknowledgement, so no bucket call, read or publish of the test's
// process that a row needs answered ends at a bound of the bus's. The routes and the delivery
// bounds of the listener processes run in those processes, where no clock of the test reaches them.
func TestAnAgentMessageIsTheSessionConsumersAlone(t *testing.T) {
	t.Parallel()
	rig := startAloneRig(t)

	stopped := func(t *testing.T, sessionID string, stop func(t *testing.T)) {
		postListener(t, rig.a.port, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
		rig.b.awaitSessionMachine(t, sessionID, aloneMachineA)
		stop(t)
		rig.b.awaitInterest(t, sessionID, aloneMachineA)
		item, seq := rig.store(t, sessionID)

		rig.requireAcknowledged(t, rig.b, seq, 1)
		first := rig.requireWaited(t, rig.a, seq)
		requireWakes(t, rig.storedWakes(t, sessionID), 0)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, rig.a, seq, 2)
		requireWakes(t, rig.storedWakes(t, sessionID), 1)
		rig.awaitOutput(t)
		requireOneWakeLine(t, rig.a, item, sessionID)
		requireWakeAfterOneWait(t, rig.a, item)
		if got := aloneLines(rig.b.listenerProcess, "listener agent wake reported", sessionID, ""); got != 0 {
			t.Errorf("listener B, whose row names A, reported the wake of %s %d times, want never", sessionID, got)
		}
		rig.requireQuiet(t, item)
		if t.Failed() {
			return
		}

		standIn := startSessionStandIn(t, rig.uri, sessionID, answerDone)
		postListener(t, rig.a.port, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-2"))
		requireFrames(t, standIn.receive(t, 1), item)
		rig.noneThroughMarkerOnceAcked(t, standIn, sessionID, seq, "a marker after "+item.EventID)
	}

	t.Run("a: a session that stopped cleanly wakes once after the wait", func(t *testing.T) {
		t.Parallel()
		sessionID := "ses_l1_a_" + id.New()
		stopped(t, sessionID, func(t *testing.T) { rig.stopCleanly(t, rig.a, sessionID) })
	})

	t.Run("b: a session whose record lapsed wakes once after the wait", func(t *testing.T) {
		t.Parallel()
		sessionID := "ses_l1_b_" + id.New()
		stopped(t, sessionID, func(t *testing.T) {
			bucket, err := rig.publisher.JS().KeyValue(bus.SessionBucket)
			if err != nil {
				t.Fatalf("open the session bucket: %v", err)
			}
			if err := bucket.Delete(sessionID); err != nil {
				t.Fatalf("delete the record of %s: %v", sessionID, err)
			}
			rig.awaitUnlisted(t, sessionID)
		})
	})

	unowned := func(t *testing.T, sessionID string) {
		item, seq := rig.store(t, sessionID)
		var firsts []ackRecord
		for _, listener := range rig.listeners() {
			firsts = append(firsts, rig.requireWaited(t, listener, seq))
		}
		requireWakes(t, rig.storedWakes(t, sessionID), 0)
		for _, first := range firsts {
			rig.acks.redeliverNow(t, first)
		}
		for _, listener := range rig.listeners() {
			rig.requireAcknowledged(t, listener, seq, 2)
		}
		requireWakes(t, rig.storedWakes(t, sessionID), 1)
		rig.awaitOutput(t)
		for _, listener := range rig.listeners() {
			requireOneWakeLine(t, listener, item, sessionID)
			requireWakeAfterOneWait(t, listener, item)
		}
		rig.requireQuiet(t, item)
	}

	t.Run("c: a session with no record and no row is woken through each listener and stores one wake", func(t *testing.T) {
		t.Parallel()
		unowned(t, "ses_l1_c_"+id.New())
	})

	t.Run("d: a session whose record is past the gone horizon wakes as one with no record", func(t *testing.T) {
		t.Parallel()
		sessionID := "ses_l1_d_" + id.New()
		putRecord(t, rig.publisher, sessionID, session.SessionEntry{
			MachineID: aloneNoListener, SelfSubscribed: true, Delivery: session.DeliveryConsumer, Epoch: "e",
			UpdatedAt: time.Now().Add(-(session.GoneHorizon + 10*time.Minute)).UnixMilli(),
		})
		fence := "ses_l1_d_fence_" + id.New()
		putRecord(t, rig.publisher, fence, session.SessionEntry{MachineID: aloneNoListener, UpdatedAt: time.Now().UnixMilli()})
		rig.a.awaitSessionMachine(t, fence, aloneNoListener)
		rig.b.awaitSessionMachine(t, fence, aloneNoListener)
		unowned(t, sessionID)
	})

	t.Run("e: a session that registers again during the wait raises no wake", func(t *testing.T) {
		t.Parallel()
		sessionID := "ses_l1_e_" + id.New()
		postListener(t, rig.a.port, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
		rig.b.awaitSessionMachine(t, sessionID, aloneMachineA)
		rig.stopCleanly(t, rig.a, sessionID)
		postListener(t, rig.a.port, "/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":[]}`)
		for _, listener := range rig.listeners() {
			listener.awaitInterest(t, sessionID, "")
		}
		item, seq := rig.store(t, sessionID)
		var firsts []ackRecord
		for _, listener := range rig.listeners() {
			firsts = append(firsts, rig.requireWaited(t, listener, seq))
		}

		standIn := startSessionStandIn(t, rig.uri, sessionID, answerDone)
		postListener(t, rig.a.port, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-2"))
		for _, listener := range rig.listeners() {
			listener.awaitSessionMachine(t, sessionID, aloneMachineA)
		}
		rig.b.awaitInterest(t, sessionID, aloneMachineA)
		for _, first := range firsts {
			rig.acks.redeliverNow(t, first)
		}
		rig.requireAcknowledged(t, rig.b, seq, 2)
		rig.requireHeld(t, rig.a, seq, 2)
		requireFrames(t, standIn.receive(t, 1), item)
		rig.requireAcknowledged(t, rig.a, seq, 3)
		requireWakes(t, rig.storedWakes(t, sessionID), 0)
		rig.awaitOutput(t)
		rig.requireQuiet(t, item)
		rig.noneThroughMarkerOnceAcked(t, standIn, sessionID, seq, "a marker after "+item.EventID)
	})

	t.Run("f: a live session whose consumer takes the message, and one whose consumer starts later, raise no wake", func(t *testing.T) {
		t.Parallel()
		live := "ses_l1_f_live_" + id.New()
		later := "ses_l1_f_later_" + id.New()
		standIn := startSessionStandIn(t, rig.uri, live, answerDone)
		postListener(t, rig.a.port, "/v1/interests/subscribe", consumerRegistration(live, "epoch-1"))
		rig.b.awaitSessionMachine(t, live, aloneMachineA)
		rig.b.awaitInterest(t, live, aloneMachineA)
		putRecord(t, rig.publisher, later, session.SessionEntry{
			MachineID: aloneNoListener, SelfSubscribed: true, Delivery: session.DeliveryConsumer, Epoch: "e",
			UpdatedAt: time.Now().UnixMilli(), ConsumerStart: math.MaxUint32,
		})
		rig.a.awaitSessionMachine(t, later, aloneNoListener)
		rig.b.awaitSessionMachine(t, later, aloneNoListener)

		liveItem, liveSeq := rig.store(t, live)
		laterItem, laterSeq := rig.store(t, later)
		rig.requireAcknowledged(t, rig.b, liveSeq, 1)
		rig.requireHeld(t, rig.a, liveSeq, 1)
		for _, listener := range rig.listeners() {
			rig.requireAcknowledged(t, listener, laterSeq, 1)
		}
		requireFrames(t, standIn.receive(t, 1), liveItem)
		rig.requireAcknowledged(t, rig.a, liveSeq, 2)
		rig.awaitOutput(t)
		for _, row := range []struct {
			sessionID string
			item      contracts.Envelope
		}{{live, liveItem}, {later, laterItem}} {
			requireWakes(t, rig.storedWakes(t, row.sessionID), 0)
			rig.requireQuiet(t, row.item)
		}
		rig.noneThroughMarkerOnceAcked(t, standIn, live, liveSeq, "a marker after "+liveItem.EventID)
	})

	t.Run("l: a session whose record stands and whose consumer never takes the message wakes once after the hold", func(t *testing.T) {
		t.Parallel()
		live := "ses_l1_l_live_" + id.New()
		unresponsive := "ses_l1_l_unresponsive_" + id.New()
		putRecord(t, rig.publisher, unresponsive, session.SessionEntry{
			MachineID: aloneNoListener, SelfSubscribed: true, Delivery: session.DeliveryConsumer, Epoch: "e",
			UpdatedAt: time.Now().Add(-(session.LiveWindow + 5*time.Minute)).UnixMilli(),
		})
		putRecord(t, rig.publisher, live, session.SessionEntry{
			MachineID: aloneNoListener, SelfSubscribed: true, Delivery: session.DeliveryConsumer, Epoch: "e",
			UpdatedAt: time.Now().UnixMilli(),
		})
		rig.a.awaitSessionMachine(t, live, aloneNoListener)
		rig.b.awaitSessionMachine(t, live, aloneNoListener)
		for _, sessionID := range []string{live, unresponsive} {
			item, seq := rig.store(t, sessionID)
			for _, listener := range rig.listeners() {
				rig.requireHeld(t, listener, seq, 1)
			}
			for _, listener := range rig.listeners() {
				rig.requireAcknowledged(t, listener, seq, 2)
			}
			requireWakes(t, rig.storedWakes(t, sessionID), 1)
			rig.awaitOutput(t)
			for _, listener := range rig.listeners() {
				requireOneWakeLine(t, listener, item, sessionID)
			}
			rig.requireQuiet(t, item)
		}
	})

	t.Run("i: a send to a stopped session wakes it from the route and its durable stores no second wake", func(t *testing.T) {
		t.Parallel()
		sessionID := "ses_l1_i_" + id.New()
		postListener(t, rig.a.port, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
		rig.b.awaitSessionMachine(t, sessionID, aloneMachineA)
		rig.stopCleanly(t, rig.a, sessionID)
		rig.b.awaitInterest(t, sessionID, aloneMachineA)

		status, body := callListener(t, rig.a.port, http.MethodPost, "/v1/messages/send",
			`{"target_session":"`+sessionID+`","message":"a message while the session is stopped"}`)
		var answer struct {
			EventID string `json:"event_id"`
			State   string `json:"state"`
		}
		if status != http.StatusOK || json.Unmarshal([]byte(body), &answer) != nil || answer.State != "stopped" {
			t.Fatalf("the send to the stopped %s answered %d %s, want 200 with state stopped", sessionID, status, body)
		}
		subject := contracts.LegacyAgentSubject(sessionID)
		storedMsg, err := rig.publisher.JS().GetLastMsg(bus.Stream, subject)
		if err != nil {
			t.Fatalf("read the stored copy on %s: %v", subject, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(storedMsg.Data, &item); err != nil || item.EventID != answer.EventID {
			t.Fatalf("the stream holds %s on %s, want the sent event %s", storedMsg.Data, subject, answer.EventID)
		}
		seq := storedMsg.Sequence
		routeReports := func() int {
			return countRecords(rig.a.listenerProcess, "legion wake report published", func(record map[string]any) bool {
				return record["kind"] == wakeKindAgent && record["session"] == sessionID
			})
		}
		testwait.Until(t, "the send route's line that it published the wake report of "+sessionID, func() (int, bool) {
			reports := routeReports()
			return reports, reports > 0
		})

		rig.requireAcknowledged(t, rig.b, seq, 1)
		first := rig.requireWaited(t, rig.a, seq)
		requireWakes(t, rig.storedWakes(t, sessionID), 1)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, rig.a, seq, 2)
		requireWakes(t, rig.storedWakes(t, sessionID), 1)
		rig.awaitOutput(t)
		if got := routeReports(); got != 1 {
			t.Errorf("the send route reported the wake of %s %d times, want once", sessionID, got)
		}
		if got := countRecords(rig.a.listenerProcess, "legion wake report was already stored", func(record map[string]any) bool {
			return record["kind"] == wakeKindAgent && record["session"] == sessionID
		}); got != 1 {
			t.Errorf("listener A logged the wake of %s already stored %d times, want once: its durable's report is the route's", sessionID, got)
		}
		requireOneWakeLine(t, rig.a, item, sessionID)
		requireWakeAfterOneWait(t, rig.a, item)
		if got := aloneLines(rig.b.listenerProcess, "listener agent wake reported", sessionID, ""); got != 0 {
			t.Errorf("listener B, whose row names A, reported the wake of %s %d times, want never", sessionID, got)
		}
		rig.requireQuiet(t, item, "listener send")
		if t.Failed() {
			return
		}

		standIn := startSessionStandIn(t, rig.uri, sessionID, answerDone)
		postListener(t, rig.a.port, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-2"))
		requireFrames(t, standIn.receive(t, 1), item)
		rig.noneThroughMarkerOnceAcked(t, standIn, sessionID, seq, "a marker after "+item.EventID)
	})

	t.Run("g: a wake report the stream did not store is tried again after the wait", func(t *testing.T) {
		t.Parallel()
		server, uri := testnats.StartConfig(t, listenerGrant(bus.LegionWakeTopic), []string{"-js"}, false)
		uri = asListenerUser(t, uri)
		client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
			bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
		if err != nil {
			t.Fatalf("connect the listener's user: %v", err)
		}
		t.Cleanup(client.Close)
		harness := newListenerDeliveryHarnessOn(t, client)
		acks := watchAcks(t, uri)
		sessionID := "ses_l1_g_" + id.New()
		refused, granted := make(chan struct{}), make(chan struct{})
		run, seen := startAloneDelivery(t, harness, sessionID, holdUntil(t, 3, granted), func(meta *natsgo.MsgMetadata) {
			if meta.NumDelivered == 2 {
				close(refused)
			}
		})

		testwait.Receive(t, "the handler to settle a second delivery, whose report the server refuses", refused)
		if got := storedWakeCount(t, client); got != 0 {
			t.Fatalf("the stream holds %d wake reports while the grant leaves the wake subject out, want none", got)
		}
		for delivered := uint64(1); delivered <= 2; delivered++ {
			if answer := acks.answer(t, run.consumer, run.seq, delivered); !answer.waited(aloneWindow) {
				t.Fatalf("the handler sent %s, want a NAK asking the server to wait the agent wait, %s", answer, aloneWindow)
			}
		}
		if err := server.Reload(t, listenerGrant()); err != nil {
			t.Fatalf("give the listener's user the wake subject: %v", err)
		}
		close(granted)
		if answer := acks.answer(t, run.consumer, run.seq, 3); !answer.acknowledged() {
			t.Fatalf("the handler sent %s, want an acknowledgement of the delivery whose report was stored", answer)
		}
		awaitDurableState(t, client, run.consumer, 0, run.seq)

		seen.awaitSeen(t, 3)
		if got := storedWakeCount(t, client); got != 1 {
			t.Errorf("the stream holds %d wake reports, want the second report's one", got)
		}
		logs := harness.logs.String()
		if reports := deliveryRecords(t, logs, "listener agent wake reported"); len(reports) != 1 || reports[0].SessionID != sessionID || reports[0].EventID != run.item.EventID {
			t.Errorf("want one wake line naming %s and event %s, got %+v", sessionID, run.item.EventID, reports)
		}
		if got := deliveryRecords(t, logs, aloneWakeNotStored); len(got) != 0 {
			t.Errorf("%d lines say a report was not stored, want none below the stream's last delivery", len(got))
		}
		requireNoException(t, run)
	})

	t.Run("h: a wake report the stream never stored is logged once at the stream's last delivery", func(t *testing.T) {
		t.Parallel()
		_, uri := testnats.StartConfig(t, listenerGrant(bus.LegionWakeTopic), []string{"-js"}, false)
		uri = asListenerUser(t, uri)
		client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
			bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
		if err != nil {
			t.Fatalf("connect the listener's user: %v", err)
		}
		t.Cleanup(client.Close)
		harness := newListenerDeliveryHarnessOn(t, client)
		acks := watchAcks(t, uri)
		sessionID := "ses_l1_h_" + id.New()
		run, seen := startAloneDelivery(t, harness, sessionID, func(msg *natsgo.Msg, meta *natsgo.MsgMetadata) bool {
			if meta.NumDelivered < consumerMaxDeliver {
				if err := msg.Nak(); err != nil {
					t.Errorf("send back an early delivery of %s: %v", sessionID, err)
				}
				return false
			}
			return true
		}, nil)
		if answer := acks.answer(t, run.consumer, run.seq, consumerMaxDeliver); !answer.acknowledged() {
			t.Fatalf("the handler sent %s, want an acknowledgement of the stream's last delivery, whose report was not stored", answer)
		}
		seen.awaitSeen(t, 1)

		if got := storedWakeCount(t, client); got != 0 {
			t.Errorf("the stream holds %d wake reports while the grant leaves the wake subject out, want none", got)
		}
		lines := deliveryRecords(t, harness.logs.String(), aloneWakeNotStored)
		if len(lines) != 1 || lines[0].Level != "WARN" || lines[0].SessionID != sessionID || lines[0].EventID != run.item.EventID || lines[0].Error == "" {
			t.Errorf("want one WARN %q naming %s, event %s and the publish's error, got %+v", aloneWakeNotStored, sessionID, run.item.EventID, lines)
		}
		awaitDurableState(t, client, run.consumer, 0, run.seq)
	})

	t.Run("k: a wake report the stream acknowledges late is stored once and its message acknowledged", func(t *testing.T) {
		t.Parallel()
		harness, client, proxy, acks := lateAcknowledgementRig(t)
		sessionID := "ses_l1_k_" + id.New()
		freezeRepliesAtWakeReport(t, proxy, sessionID)
		run, _ := startAloneDelivery(t, harness, sessionID, func(*natsgo.Msg, *natsgo.MsgMetadata) bool { return true }, nil)
		if first := acks.answer(t, run.consumer, run.seq, 1); !first.waited(aloneWindow) {
			t.Fatalf("the handler sent %s, want a NAK asking the server to wait the agent wait, %s", first, aloneWindow)
		}
		lateAcknowledgement(t, client, proxy)
		if second := acks.answer(t, run.consumer, run.seq, 2); !second.acknowledged() {
			t.Fatalf("the handler sent %s to the delivery after the wait, whose report the stream stored and acknowledged late, want its acknowledgement", second)
		}
		awaitDurableState(t, client, run.consumer, 0, run.seq)
		if got := storedWakeCount(t, client); got != 1 {
			t.Errorf("the stream holds %d wake reports, want the one the delivery after the wait stored", got)
		}
	})

	t.Run("m: the listener beside envoy-dispatch reads no session consumer", func(t *testing.T) {
		t.Parallel()
		t.Run("a copy a live session's consumer holds is acknowledged, not held", func(t *testing.T) {
			t.Parallel()
			rig := startDispatchGrantHold(t, "ses_l1_m_live_"+id.New(), true)
			rig.requireAcknowledged(t, 1)
			rig.requireNoWake(t)
			rig.requireNoConsumerRead(t)
		})
		t.Run("a message its session read before its stop reports the wake, as before the read", func(t *testing.T) {
			t.Parallel()
			rig := startDispatchGrantHold(t, "ses_l1_m_gone_"+id.New(), false)
			first := rig.acks.answer(t, rig.consumer, rig.seq, 1)
			if !first.waited(capWait) {
				t.Fatalf("the handler sent %s to the first delivery of a message to a session with no record, want a NAK asking the server to wait the agent wait, %s", first, capWait)
			}
			rig.take(t)
			if _, err := rig.consumers.Delete(testwait.Context(t), rig.target, nil); err != nil {
				t.Fatalf("delete the consumer of %s: %v", rig.target, err)
			}
			rig.acks.redeliverNow(t, first)
			rig.requireAcknowledged(t, 2)
			rig.requireWake(t)
			rig.requireNoConsumerRead(t)
		})
	})

	t.Run("j: an unanswered read of the record sends the message back and decides again", func(t *testing.T) {
		t.Parallel()
		unreadRig := func(t *testing.T, sessionID string, fake *clocktest.Fake) (*testnats.Server, *bus.Client, listenerDeliveryHarness, *ackWatch) {
			t.Helper()
			server, uri := testnats.StartConfig(t, listenerGrant(), []string{"-js"}, false)
			uri = asListenerUser(t, uri)
			client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
				bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
			if err != nil {
				t.Fatalf("connect the listener's user: %v", err)
			}
			t.Cleanup(client.Close)
			harness := newListenerDeliveryHarnessOn(t, client)
			harness.sessions.StopWatch()
			harness.config.clock = fake
			registrar, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
			if err != nil {
				t.Fatalf("open the registering listener's session registry: %v", err)
			}
			if err := registrar.Put(sessionID, session.SessionEntry{
				SelfSubscribed: true, MachineID: aloneNoListener,
			}); err != nil {
				t.Fatalf("register %s: %v", sessionID, err)
			}
			if err := server.Reload(t, sessionReadDenied()); err != nil {
				t.Fatalf("leave the session bucket's reads out of the grant: %v", err)
			}
			return server, client, harness, watchAcks(t, uri)
		}
		unreadLines := func(t *testing.T, harness listenerDeliveryHarness, run unplaceableDeliveryRun, sessionID string) {
			t.Helper()
			lines := deliveryRecords(t, harness.logs.String(), "listener agent record unread")
			if len(lines) != 1 || lines[0].Level != "WARN" || lines[0].SessionID != sessionID || lines[0].EventID != run.item.EventID || lines[0].Error == "" {
				t.Errorf("want one WARN that the record of %s was not read, naming event %s and the read's error, got %+v", sessionID, run.item.EventID, lines)
			}
		}

		t.Run("the read answers with the live record", func(t *testing.T) {
			t.Parallel()
			sessionID := "ses_l1_j_answers_" + id.New()
			fake := clocktest.New(time.Unix(0, 0))
			server, client, harness, acks := unreadRig(t, sessionID, fake)
			third, granted := make(chan struct{}), make(chan struct{})
			run, seen := startAloneDelivery(t, harness, sessionID, holdUntil(t, 4, granted), func(meta *natsgo.MsgMetadata) {
				if meta.NumDelivered == 3 {
					close(third)
				}
			})
			endUnansweredReads(t, fake, 3)
			testwait.Receive(t, "the handler to settle a third delivery while the read fails", third)
			for delivered := uint64(1); delivered <= 3; delivered++ {
				if answer := acks.answer(t, run.consumer, run.seq, delivered); !answer.waited(aloneWindow) {
					t.Fatalf("the handler sent %s while the read failed, want a NAK asking the server to wait the agent wait, %s", answer, aloneWindow)
				}
			}
			if got := storedWakeCount(t, client); got != 0 {
				t.Errorf("the stream holds %d wake reports while the read fails, want none", got)
			}
			if err := server.Reload(t, listenerGrant()); err != nil {
				t.Fatalf("give the session bucket's reads back: %v", err)
			}
			close(granted)
			if answer := acks.answer(t, run.consumer, run.seq, 4); !answer.acknowledged() {
				t.Fatalf("the handler sent %s, want an acknowledgement of the delivery whose read found the live record", answer)
			}
			awaitDurableState(t, client, run.consumer, 0, run.seq)

			seen.awaitSeen(t, 4)
			unreadLines(t, harness, run, sessionID)
			if got := storedWakeCount(t, client); got != 0 {
				t.Errorf("the stream holds %d wake reports for a live session, want none", got)
			}
			body := metricsBody(t, harness)
			if got := counterValue(t, body, deliveredSeries("skipped")); got != 1 {
				t.Errorf("%s = %d, want 1: the read that answered found the live record", deliveredSeries("skipped"), got)
			}
			requireNoException(t, run)
		})

		t.Run("the read still fails at the stream's last delivery", func(t *testing.T) {
			t.Parallel()
			sessionID := "ses_l1_j_fails_" + id.New()
			fake := clocktest.New(time.Unix(0, 0))
			_, client, harness, acks := unreadRig(t, sessionID, fake)
			run, seen := startAloneDelivery(t, harness, sessionID, func(msg *natsgo.Msg, meta *natsgo.MsgMetadata) bool {
				if meta.NumDelivered < consumerMaxDeliver-1 {
					if err := msg.Nak(); err != nil {
						t.Errorf("send back an early delivery of %s: %v", sessionID, err)
					}
					return false
				}
				return true
			}, nil)
			endUnansweredReads(t, fake, 2)
			if answer := acks.answer(t, run.consumer, run.seq, consumerMaxDeliver-1); !answer.waited(aloneWindow) {
				t.Fatalf("the handler sent %s while the read failed, want a NAK asking the server to wait the agent wait, %s", answer, aloneWindow)
			}
			if answer := acks.answer(t, run.consumer, run.seq, consumerMaxDeliver); !answer.acknowledged() {
				t.Fatalf("the handler sent %s, want an acknowledgement of the stream's last delivery, whose report was stored", answer)
			}
			seen.awaitSeen(t, 2)

			unreadLines(t, harness, run, sessionID)
			if got := storedWakeCount(t, client); got != 1 {
				t.Errorf("the stream holds %d wake reports after the last delivery, want one", got)
			}
			if reports := deliveryRecords(t, harness.logs.String(), "listener agent wake reported"); len(reports) != 1 || reports[0].EventID != run.item.EventID {
				t.Errorf("want one wake line for event %s, got %+v", run.item.EventID, reports)
			}
			awaitDurableState(t, client, run.consumer, 0, run.seq)
		})

		t.Run("the first unanswered read is at the stream's last delivery", func(t *testing.T) {
			t.Parallel()
			sessionID := "ses_l1_j_last_" + id.New()
			fake := clocktest.New(time.Unix(0, 0))
			_, client, harness, acks := unreadRig(t, sessionID, fake)
			run, seen := startAloneDelivery(t, harness, sessionID, func(msg *natsgo.Msg, meta *natsgo.MsgMetadata) bool {
				if meta.NumDelivered < consumerMaxDeliver {
					if err := msg.Nak(); err != nil {
						t.Errorf("send back an early delivery of %s: %v", sessionID, err)
					}
					return false
				}
				return true
			}, nil)
			endUnansweredReads(t, fake, 1)
			if answer := acks.answer(t, run.consumer, run.seq, consumerMaxDeliver); !answer.acknowledged() {
				t.Fatalf("the handler sent %s, want an acknowledgement of the stream's last delivery, whose report was stored", answer)
			}
			seen.awaitSeen(t, 1)

			unreadLines(t, harness, run, sessionID)
			if got := storedWakeCount(t, client); got != 1 {
				t.Errorf("the stream holds %d wake reports after the last delivery, want one", got)
			}
			if reports := deliveryRecords(t, harness.logs.String(), "listener agent wake reported"); len(reports) != 1 || reports[0].EventID != run.item.EventID {
				t.Errorf("want one wake line for event %s, got %+v", run.item.EventID, reports)
			}
			awaitDurableState(t, client, run.consumer, 0, run.seq)
		})
	})
}
