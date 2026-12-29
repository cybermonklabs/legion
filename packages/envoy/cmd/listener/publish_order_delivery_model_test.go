package main

//ci:reads packages/envoy/internal/dispatch/outbox/publishorder/publish_order_delivery_replay.qnt TestPublishOrderDeliveryModelReplaysRealListenerKeptDrain passes it to Quint to generate an ITF trace
//ci:reads packages/envoy/internal/dispatch/outbox/publishorder/publish_order_delivery.qnt TestPublishOrderDeliveryModelReplaysRealListenerKeptDrain imports it through the replay module

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/modelreplay"
)

const (
	drainReplayIssue  = "T-1"
	drainReplayRole   = "kept-drain-model"
	drainReplayHolder = "ses_kept_drain_model"

	// The model's names for the two destinations of a role's message.
	drainReplayToRole = "legacy-role:r"
	drainReplayToKept = "kept:r"

	drainReplaySteps = 16
	// A drain that finds the lane walked changes no variable of the model but its position, so the
	// position alone tells it from a read.
	drainReplayRepeatAt = 12
)

type drainReplayCopy struct {
	Event int
	To    string
}

type drainReplayState struct {
	At     int
	Events map[int]struct {
		ID, Seq int
	}
	Flight, Settled []drainReplayCopy
	Stream          []struct {
		Copy    drainReplayCopy
		ID      struct{ Event int }
		StandIn bool
	}
	Kept []int
}

func readDrainReplayState(state modelreplay.State) (drainReplayState, error) {
	fields := map[string]any{}
	for name, value := range state.Vars {
		fields[name[strings.LastIndex(name, ":")+1:]] = plainDrainReplayValue(value)
	}
	var read drainReplayState
	encoded, err := json.Marshal(fields)
	if err != nil {
		return read, err
	}
	err = json.Unmarshal(encoded, &read)
	return read, err
}

func plainDrainReplayValue(value modelreplay.Value) any {
	all := func(items []modelreplay.Value) []any {
		plain := make([]any, len(items))
		for i, item := range items {
			plain[i] = plainDrainReplayValue(item)
		}
		return plain
	}
	switch value := value.(type) {
	case modelreplay.Record:
		plain := map[string]any{}
		for name, field := range value {
			plain[name] = plainDrainReplayValue(field)
		}
		return plain
	case modelreplay.Map:
		plain := map[string]any{}
		for _, entry := range value {
			plain[fmt.Sprint(entry.Key)] = plainDrainReplayValue(entry.Value)
		}
		return plain
	case modelreplay.Set:
		return all(value)
	case modelreplay.List:
		return all(value)
	case *big.Int:
		return json.Number(value.String())
	}
	return value
}

func addedDrainReplayCopy(was, now []drainReplayCopy) drainReplayCopy {
	for _, copy := range now {
		if !slices.Contains(was, copy) {
			return copy
		}
	}
	return drainReplayCopy{}
}

// gatedRoleSend is a role send the outbox made and NATS has not been given: write makes it on the
// outbox's own window, and answer gives the outbox what NATS answered.
type gatedRoleSend struct {
	to      string
	item    contracts.Envelope
	write   func() <-chan error
	outcome error
	answer  chan error
}

// gatedRolePublisher holds the outbox's sends to the role's kept lane and to its holder until the
// trace stores them. Every other send, the issue's topics among them, goes straight to NATS.
type gatedRolePublisher struct {
	*bus.Client
	handed chan *gatedRoleSend
}

func (p *gatedRolePublisher) WindowUntil(deadline func() time.Time) bus.Sender {
	return &gatedRoleWindow{Sender: p.Client.WindowUntil(deadline), handed: p.handed}
}

type gatedRoleWindow struct {
	bus.Sender
	handed chan<- *gatedRoleSend

	mu    sync.Mutex
	sends []*gatedRoleSend
}

func (w *gatedRoleWindow) gate(to string, item contracts.Envelope, write func() <-chan error) <-chan error {
	send := &gatedRoleSend{to: to, item: item, write: write, answer: make(chan error, 1)}
	w.mu.Lock()
	w.sends = append(w.sends, send)
	w.mu.Unlock()
	w.handed <- send
	return send.answer
}

func (w *gatedRoleWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	write := func() <-chan error { return w.Sender.PublishStoredAsync(subject, item, msgID) }
	if subject != bus.KeptRoleSubject(drainReplayRole) {
		return write()
	}
	return w.gate(drainReplayToKept, item, write)
}

func (w *gatedRoleWindow) Request(subject string, item contracts.Envelope, opts bus.RequestOptions) <-chan error {
	write := func() <-chan error { return w.Sender.Request(subject, item, opts) }
	if subject != contracts.LegacyAgentSubject(drainReplayHolder) {
		return write()
	}
	return w.gate(drainReplayToRole, item, write)
}

// Stop answers the gated sends a failed replay left, which the outbox's own stop waits for.
func (w *gatedRoleWindow) Stop() {
	w.mu.Lock()
	for _, send := range w.sends {
		select {
		case send.answer <- bus.ErrWindowStopped:
		default:
		}
	}
	w.mu.Unlock()
	w.Sender.Stop()
}

// drainReplayFrame is one message the stream holds for the role, as the model tells them apart.
type drainReplayFrame struct {
	Event      int
	To         string
	MsgID, Key string
	// OffLane is a copy that carries the time the role's lane kept it.
	OffLane, StandIn bool
}

type drainReplay struct {
	t         *testing.T
	harness   listenerDeliveryHarness
	cfg       listenerDeliveryHandlerConfig
	database  *dispatchstore.Store
	broker    *events.Broker
	publisher *gatedRolePublisher
	written   map[int]model.Event
	held      *gatedRoleSend
	claimed   bool
	forwarded []string
	last      drainReplayState
	seen      map[string]int
}

func newDrainReplay(t *testing.T, seen map[string]int) *drainReplay {
	t.Helper()
	harness := newListenerDeliveryHarness(t)
	r := &drainReplay{
		t: t, harness: harness, cfg: harness.config,
		database: migratedDispatchDatabase(t), broker: events.NewBroker(),
		publisher: &gatedRolePublisher{Client: harness.client, handed: make(chan *gatedRoleSend, 16)},
		written:   map[int]model.Event{}, seen: seen,
	}
	forward := r.cfg.forwardRole
	r.cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		r.forwarded = append(r.forwarded, msgID)
		return forward(ctx, subject, item, msgID, timeout, keep)
	}
	// Event ids that start at 1 would equal the issue's own sequence and hide one used for the other.
	if err := events.RaiseIDs(t.Context(), r.database.Pool); err != nil {
		t.Fatal(err)
	}
	outboxRoleIssue(t, r.database, drainReplayIssue, drainReplayRole)
	runOutboxThrough(t, harness, r.database, r.broker, r.publisher, nil)
	return r
}

func (r *drainReplay) step(state modelreplay.State) error {
	now, err := readDrainReplayState(state)
	if err != nil {
		return err
	}
	was := r.last
	r.last = now
	drained := ""
	switch {
	case len(now.Events) > len(was.Events):
		err = r.commit(len(now.Events), now)
	case len(now.Flight) > len(was.Flight):
		err = r.send(addedDrainReplayCopy(was.Flight, now.Flight))
	case len(now.Flight) < len(was.Flight):
		err = r.answer(addedDrainReplayCopy(now.Flight, was.Flight), now)
	case len(now.Flight) > 0 && (len(now.Kept) > len(was.Kept) || len(now.Stream) > len(was.Stream)):
		err = r.store()
	case len(now.Stream) > len(was.Stream):
		drained = "real listener kept drain"
		err = r.drain(1)
	case now.At == drainReplayRepeatAt:
		drained = "repeated listener kept drain"
		err = r.drain(0)
	}
	if err != nil {
		return err
	}
	if err := r.check(now); err != nil {
		return err
	}
	if drained != "" {
		r.seen[drained]++
	}
	return nil
}

func (r *drainReplay) commit(event int, now drainReplayState) error {
	written := outboxIssueEvent(r.t, r.database, r.broker, drainReplayIssue,
		fmt.Sprintf("8f14e45f-ceea-467a-9c1e-%012d", event), "kept drain model")
	if written.Seq != now.Events[event].Seq || written.ID == int64(written.Seq) {
		return fmt.Errorf("event %d has id %d and issue sequence %d, want sequence %d under an id of its own",
			event, written.ID, written.Seq, now.Events[event].Seq)
	}
	r.written[event] = written
	return nil
}

func (r *drainReplay) send(copy drainReplayCopy) error {
	r.held = testwait.Receive(r.t, fmt.Sprintf("the outbox's send of %+v", copy), r.publisher.handed)
	if want := fmt.Sprint(r.written[copy.Event].ID); r.held.to != copy.To || r.held.item.SourceEventID != want {
		return fmt.Errorf("the outbox sent event %s to %s, want event %s to %s", r.held.item.SourceEventID, r.held.to, want, copy.To)
	}
	return nil
}

func (r *drainReplay) store() error {
	r.held.outcome = testwait.Receive(r.t, "NATS's answer to the outbox's send to "+r.held.to, r.held.write())
	return r.held.outcome
}

func (r *drainReplay) answer(copy drainReplayCopy, now drainReplayState) error {
	if !slices.Contains(now.Settled, copy) {
		return fmt.Errorf("the model gave up on %+v, which this replay cannot do", copy)
	}
	r.held.answer <- r.held.outcome
	r.held = nil
	written := r.written[copy.Event]
	testwait.Eventually(r.t, fmt.Sprintf("the outbox to publish event %d", copy.Event), func() bool {
		return publishedEventAt(r.t, r.database, written.ID) != nil
	})
	for _, subject := range []string{
		contracts.LegacyDispatchIssueSubject(drainReplayIssue, written.Type),
		contracts.DispatchIssueSubject("TT", drainReplayIssue, written.Type),
	} {
		frames, _, err := r.frames(subject, "topic")
		if err != nil {
			return err
		}
		copies := 0
		for _, frame := range frames {
			if frame.Event == copy.Event {
				copies++
			}
		}
		if copies != 1 {
			return fmt.Errorf("event %d was published with %d copies on %s, want 1", copy.Event, copies, subject)
		}
	}
	return nil
}

func (r *drainReplay) drain(forwards int) error {
	if !r.claimed {
		claimRoleWith(r.t, r.harness, drainReplayHolder, drainReplayRole, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
		r.claimed = true
	}
	r.forwarded = nil
	if err := drainKeptRole(testwait.Context(r.t), r.cfg, drainReplayRole, time.Now); err != nil {
		return fmt.Errorf("drain role %s's kept lane: %w", drainReplayRole, err)
	}
	if len(r.forwarded) != forwards {
		return fmt.Errorf("the drain forwarded %v, want %d copies", r.forwarded, forwards)
	}
	return nil
}

// frames reads what the stream holds on subject, in its order, and each message's sequence.
func (r *drainReplay) frames(subject, to string) ([]drainReplayFrame, []uint64, error) {
	ctx := testwait.Context(r.t)
	var frames []drainReplayFrame
	var sequences []uint64
	for seq := uint64(1); ; {
		stored, err := r.harness.client.NextStoredMessage(ctx, subject, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return frames, sequences, nil
		}
		if err != nil {
			return nil, nil, fmt.Errorf("read %s from %d: %w", subject, seq, err)
		}
		frame, err := r.frame(stored, to)
		if err != nil {
			return nil, nil, fmt.Errorf("the message at %d on %s: %w", stored.Sequence, subject, err)
		}
		frames, sequences = append(frames, frame), append(sequences, stored.Sequence)
		seq = stored.Sequence + 1
	}
}

func (r *drainReplay) frame(stored bus.StoredMessage, to string) (drainReplayFrame, error) {
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		return drainReplayFrame{}, err
	}
	var body struct {
		ID       int64  `json:"id"`
		Seq      int    `json:"seq"`
		IssueKey string `json:"issue_key"`
		Payload  struct {
			Omitted bool `json:"payload_omitted"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &body); err != nil {
		return drainReplayFrame{}, err
	}
	for event, written := range r.written {
		if item.SourceEventID != fmt.Sprint(written.ID) {
			continue
		}
		if item.EventID != fmt.Sprintf("dispatch-%d", written.ID) || body.ID != written.ID || body.Seq != written.Seq || body.IssueKey != drainReplayIssue {
			return drainReplayFrame{}, fmt.Errorf("envelope %s carries event %d, sequence %d of %s, want event %d, sequence %d of %s",
				item.EventID, body.ID, body.Seq, body.IssueKey, written.ID, written.Seq, drainReplayIssue)
		}
		return drainReplayFrame{
			Event: event, To: to, MsgID: stored.MsgID, Key: item.DedupeKey,
			OffLane: item.KeptAt != nil, StandIn: body.Payload.Omitted,
		}, nil
	}
	return drainReplayFrame{}, fmt.Errorf("source event %q was never committed", item.SourceEventID)
}

// check holds the holder's mailbox, the role's kept lane and the lane's drain cursor to the model.
func (r *drainReplay) check(now drainReplayState) error {
	keyOf := func(event int) string { return fmt.Sprintf("dispatch-%d", r.written[event].ID) }

	var wantLane []drainReplayFrame
	for _, event := range slices.Sorted(slices.Values(now.Kept)) {
		wantLane = append(wantLane, drainReplayFrame{
			Event: event, To: drainReplayToKept, MsgID: bus.KeptMsgID(keyOf(event), drainReplayRole), Key: keyOf(event),
		})
	}
	lane, sequences, err := r.frames(bus.KeptRoleSubject(drainReplayRole), drainReplayToKept)
	if err != nil {
		return err
	}
	if !slices.Equal(lane, wantLane) {
		return fmt.Errorf("the role's kept lane holds %+v, want %+v", lane, wantLane)
	}

	subject := contracts.LegacyAgentSubject(drainReplayHolder)
	var wantMailbox []drainReplayFrame
	var walked uint64
	for _, message := range now.Stream {
		named := 0
		for event, committed := range now.Events {
			if committed.ID == message.ID.Event {
				named = event
			}
		}
		key := contracts.RoleForwardDedupeKey(contracts.Envelope{DedupeKey: keyOf(named)}, drainReplayHolder)
		index := slices.Index(slices.Sorted(slices.Values(now.Kept)), message.Copy.Event)
		if index >= 0 {
			walked = sequences[index]
		}
		wantMailbox = append(wantMailbox, drainReplayFrame{
			Event: message.Copy.Event, To: message.Copy.To, MsgID: bus.ForwardMsgID(key, subject), Key: key,
			OffLane: index >= 0, StandIn: message.StandIn,
		})
	}
	mailbox, _, err := r.frames(subject, drainReplayToRole)
	if err != nil {
		return err
	}
	if !slices.Equal(mailbox, wantMailbox) {
		return fmt.Errorf("the holder's mailbox holds %+v, want %+v", mailbox, wantMailbox)
	}

	cursor, err := r.harness.client.ReadKeptRoleCursor(testwait.Context(r.t), drainReplayRole)
	if err != nil {
		return err
	}
	if cursor.Cursor.Kept != walked || cursor.Cursor.Claiming != 0 {
		return fmt.Errorf("the lane's drain cursor is %+v, want it at %d with no claim", cursor.Cursor, walked)
	}
	return nil
}

func TestPublishOrderDeliveryModelReplaysRealListenerKeptDrain(t *testing.T) {
	t.Parallel()
	traces := modelreplay.Quint(t).Run(t, modelreplay.RunOptions{
		Main:   "packages/envoy/internal/dispatch/outbox/publishorder/publish_order_delivery_replay.qnt",
		Module: "publish_order_delivery_drain_replay", Seed: "0x717b", Traces: 1, Samples: 1, Steps: drainReplaySteps,
	})
	seen := map[string]int{}
	for _, trace := range traces {
		replay := newDrainReplay(t, seen)
		modelreplay.Replay(t, trace, replay.step)
		if replay.last.At != drainReplaySteps {
			t.Fatalf("trace %s ended at step %d, want %d", trace.Name, replay.last.At, drainReplaySteps)
		}
		if replay.held != nil || len(replay.publisher.handed) != 0 {
			t.Fatalf("the outbox left %d role sends the model does not make", len(replay.publisher.handed))
		}
	}
	for _, behaviour := range []string{"real listener kept drain", "repeated listener kept drain"} {
		if seen[behaviour] == 0 {
			t.Errorf("no trace exercised %s", behaviour)
		}
	}
}
