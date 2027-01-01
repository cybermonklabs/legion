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
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/modelreplay"
)

const (
	drainReplayCopies = "testdata/dispatch-kept-copies/TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote.json"
	drainReplayIssue  = "T-1"
	drainReplayRole   = "kept-past-the-drains-cursor"
	drainReplayHolder = "ses_kept_drain_model"

	drainReplayToRole = "legacy-role:r"
	drainReplayToKept = "kept:r"

	drainReplaySteps    = 16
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

type recordedDispatchEvent struct {
	ID       int64  `json:"id"`
	Seq      int    `json:"seq"`
	IssueKey string `json:"issue_key"`
	Payload  struct {
		Omitted bool `json:"payload_omitted"`
	} `json:"payload"`
}

func readRecordedDispatchEvent(item contracts.Envelope) (recordedDispatchEvent, error) {
	var event recordedDispatchEvent
	err := json.Unmarshal([]byte(item.Payload), &event)
	return event, err
}

type drainReplayFrame struct {
	Event            int
	To               string
	MsgID, Key       string
	OffLane, StandIn bool
}

type drainReplay struct {
	t         *testing.T
	harness   listenerDeliveryHarness
	cfg       listenerDeliveryHandlerConfig
	recorded  []contracts.Envelope
	written   map[int]recordedDispatchEvent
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
		recorded: readDispatchKeptCopies(t, drainReplayCopies, 2).Copies,
		written:  map[int]recordedDispatchEvent{}, seen: seen,
	}
	forward := r.cfg.forwardRole
	r.cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		r.forwarded = append(r.forwarded, msgID)
		return forward(ctx, subject, item, msgID, timeout, keep)
	}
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
	case len(now.Flight) < len(was.Flight):
		if copy := addedDrainReplayCopy(now.Flight, was.Flight); !slices.Contains(now.Settled, copy) {
			err = fmt.Errorf("the model gave up on %+v, which this replay cannot do", copy)
		}
	case len(now.Flight) > 0 && (len(now.Kept) > len(was.Kept) || len(now.Stream) > len(was.Stream)):
		err = r.store(now.Flight)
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
	if event > len(r.recorded) {
		return fmt.Errorf("%s holds %d copies, want one of event %d", drainReplayCopies, len(r.recorded), event)
	}
	item := r.recorded[event-1]
	written, err := readRecordedDispatchEvent(item)
	if err != nil {
		return fmt.Errorf("recorded copy %s: %w", item.EventID, err)
	}
	if want := contracts.RoleSubject(contracts.RoleProject(drainReplayRole), drainReplayRole); item.Topic != want {
		return fmt.Errorf("recorded copy %s is on %s, want %s", item.EventID, item.Topic, want)
	}
	if written.Seq != now.Events[event].Seq || written.ID <= r.written[event-1].ID {
		return fmt.Errorf("recorded event %d has id %d and issue sequence %d, want sequence %d under an id past event %d's",
			event, written.ID, written.Seq, now.Events[event].Seq, event-1)
	}
	r.written[event] = written
	return nil
}

func (r *drainReplay) store(flight []drainReplayCopy) error {
	if len(flight) != 1 {
		return fmt.Errorf("the model has %+v in flight, want one copy", flight)
	}
	copy, item := flight[0], r.recorded[flight[0].Event-1]
	switch copy.To {
	case drainReplayToKept:
		keepAsTheOutbox(r.t, r.harness.client, drainReplayRole, item)
		return nil
	case drainReplayToRole:
		item.DedupeKey = contracts.RoleForwardDedupeKey(item, drainReplayHolder)
		subject := contracts.LegacyAgentSubject(drainReplayHolder)
		_, err := r.harness.client.PublishStoredAck(testwait.Context(r.t), subject, item, bus.ForwardMsgID(item.DedupeKey, subject))
		return err
	}
	return fmt.Errorf("this replay has no copy for %s", copy.To)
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
	body, err := readRecordedDispatchEvent(item)
	if err != nil {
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
	}
	for _, behaviour := range []string{"real listener kept drain", "repeated listener kept drain"} {
		if seen[behaviour] == 0 {
			t.Errorf("no trace exercised %s", behaviour)
		}
	}
}
