package intake

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsversion"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type Handoff = listenerwire.LegionHandoff

type HandoffEnvelope = listenerwire.Envelope

type HandoffSender = listenerwire.EnvelopeSender

func DecodeHandoff(data []byte) (Handoff, error) {
	var h Handoff
	if err := json.Unmarshal(data, &h); err != nil {
		return Handoff{}, fmt.Errorf("decode the hand-off: %w", err)
	}
	switch {
	case h.OriginalTopic == "" || h.TargetSession == "" || h.RoleToken == "" || h.Project == "":
		return Handoff{}, errors.New("the hand-off lacks its original topic, target session, role token or project")
	case h.Envelope.EventID == "" || h.Envelope.Source == "" || h.Envelope.Topic == "" || h.Envelope.DedupeKey == "":
		return Handoff{}, errors.New("the hand-off's envelope lacks its event id, source, topic or dedupe key")
	}
	return h, nil
}

type DispatchActor = dispatch.Actor

type DispatchDelivery struct {
	Attempt   int    `json:"attempt"`
	Mode      string `json:"mode"`
	CommentID string `json:"comment_id,omitempty"`
	Target    string `json:"target,omitempty"`
}

type DispatchMention struct {
	Target    string  `json:"target"`
	SessionID *string `json:"session_id"`
}

type DispatchAnswer struct {
	User     string   `json:"user"`
	Selected []string `json:"selected"`
	Text     *string  `json:"text"`
}

type DispatchPayload struct {
	ID              string            `json:"id"`
	IssueKey        *string           `json:"issue_key"`
	ArtifactID      *string           `json:"artifact_id"`
	DirectSessionID *string           `json:"direct_session_id"`
	Body            string            `json:"body"`
	Author          *DispatchActor    `json:"author"`
	Target          *string           `json:"target"`
	InReplyTo       *string           `json:"in_reply_to"`
	ReplyTo         *string           `json:"reply_to"`
	AskID           *string           `json:"ask_id"`
	Mentions        []DispatchMention `json:"mentions"`
	Deliveries      []json.RawMessage `json:"deliveries"`
	AskWaitingOn    string            `json:"ask_waiting_on"`
	Kind            string            `json:"kind"`
	Answer          *DispatchAnswer   `json:"answer"`
}

type DispatchEvent struct {
	ID           int64           `json:"id"`
	Type         string          `json:"type"`
	Actor        DispatchActor   `json:"actor"`
	IssueKey     *string         `json:"issue_key"`
	Project      string          `json:"project"`
	Payload      DispatchPayload `json:"payload"`
	Delivery     *DispatchDelivery
	AnswerOrigin *listenerwire.AnswerOrigin `json:"-"`
}

func (e DispatchEvent) HandsTurnBack() bool {
	return e.Type == "comment.created" && e.Payload.AskID != nil && e.Actor.Person() && e.Payload.AskWaitingOn != "human"
}

const AnswerMarker = "<!-- legion-answer:"

func DispatchOf(e HandoffEnvelope) (DispatchEvent, error) {
	if e.Source != "dispatch" {
		return DispatchEvent{}, fmt.Errorf("an envelope from %q is not Dispatch's", e.Source)
	}
	var frame struct {
		Event        *DispatchEvent    `json:"event"`
		Delivery     *DispatchDelivery `json:"delivery"`
		AnswerOrigin json.RawMessage   `json:"answer_origin"`
	}
	if err := json.Unmarshal([]byte(e.Payload), &frame); err != nil {
		return DispatchEvent{}, fmt.Errorf("decode the Dispatch payload of %s: %w", e.EventID, err)
	}
	if frame.AnswerOrigin != nil {
		if frame.Event == nil || frame.Delivery == nil {
			return DispatchEvent{}, fmt.Errorf("the Dispatch answer grant of %s has no delivery frame", e.EventID)
		}
		var origin listenerwire.AnswerOrigin
		if err := json.Unmarshal(frame.AnswerOrigin, &origin); err != nil || !origin.Valid() {
			return DispatchEvent{}, fmt.Errorf("the Dispatch answer grant of %s is invalid", e.EventID)
		}
		frame.Event.AnswerOrigin = &origin
	}
	var event DispatchEvent
	if frame.Event != nil && frame.Delivery != nil {
		event = *frame.Event
		event.Delivery = frame.Delivery
	} else if err := json.Unmarshal([]byte(e.Payload), &event); err != nil {
		return DispatchEvent{}, fmt.Errorf("decode the Dispatch event of %s: %w", e.EventID, err)
	}
	if event.Type == "" {
		return DispatchEvent{}, fmt.Errorf("the Dispatch payload of %s names no event type", e.EventID)
	}
	return event, nil
}

type HandoffHandler func(ctx context.Context, handoff Handoff, raw []byte) (dropped bool, err error)

// HandoffGate gives the subscription and operator replay the same view of
// restored history. Only a completed, successful restore makes a miss final.
type HandoffGate struct {
	ready   chan struct{}
	mu      sync.Mutex
	err     error
	receive HandoffHandler
}

func NewHandoffGate(receive HandoffHandler) *HandoffGate {
	return &HandoffGate{ready: make(chan struct{}), receive: receive}
}

// Restored publishes each restore attempt until the first success.
func (g *HandoffGate) Restored(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-g.ready:
		if g.err == nil {
			return
		}
	default:
		close(g.ready)
	}
	g.err = err
}

func (g *HandoffGate) Receive(ctx context.Context, h Handoff, raw []byte) (bool, error) {
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-g.ready:
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	g.mu.Lock()
	err := g.err
	g.mu.Unlock()
	if err != nil {
		return false, fmt.Errorf("conversation history unavailable: %w", err)
	}
	return g.receive(ctx, h, raw)
}

type Handoffs struct {
	token    string
	js       jetstream.JetStream
	consumer jetstream.Consumer
	run      consumerRun
}

func OpenHandoffs(ctx context.Context, js jetstream.JetStream, pool store.TxPool, spec ConsumerSpec) (*Handoffs, error) {
	if pool == nil {
		return nil, errors.New("the hand-off consumer needs the Postgres pool its failures are kept in")
	}
	spec, err := normalizedSpec(spec)
	if err != nil {
		return nil, err
	}
	token, err := claim.ProjectToken(spec.Project)
	if err != nil {
		return nil, err
	}
	logical := handoffConsumerName(token)
	remade := &remadeFailures{}
	if err := natsversion.ConnectedRefusal(ctx, js.Conn()); err != nil {
		return nil, fmt.Errorf("open the intake consumers: %w", err)
	}
	consumer, err := openConsumer(ctx, js, pool, spec, remade, jetstream.ConsumerConfig{
		Durable:       logical,
		FilterSubject: listenerwire.LegionHandoffSubject(token, ">"),
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       spec.AckWait,
	}, false)
	if err != nil {
		return nil, fmt.Errorf("open the hand-off durable consumer of %s: %w", notificationStream, err)
	}
	if err := readRemadeFailures(ctx, pool, spec.Project, logical, remade); err != nil {
		return nil, err
	}
	run := consumerRun{spec: spec, pool: pool, names: &issueNames{}, remade: remade}
	return &Handoffs{token: token, js: js, consumer: consumer, run: run}, nil
}

func (h *Handoffs) failureSweep() *failureSweep {
	return &failureSweep{spec: h.run.spec, pool: h.run.pool, names: []string{handoffConsumerName(h.token)},
		info: func(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
			return readConsumerInfo(ctx, h.run.spec.Clock, h.js, name)
		}}
}

func (h *Handoffs) Run(ctx context.Context, handle HandoffHandler) error {
	group, running := errgroup.WithContext(ctx)
	group.Go(func() error { return h.consume(running, handle) })
	group.Go(func() error {
		return h.failureSweep().run(running, failureSweepEvery)
	})
	return group.Wait()
}

func (h *Handoffs) consume(ctx context.Context, handle HandoffHandler) error {
	reading, err := consumeOwn(h.consumer, h.js, h.run.spec, func(message jetstream.Msg, metadata *jetstream.MsgMetadata) {
		consumeHandoff(ctx, message, metadata, h.run, h.token, handle)
	})
	if err != nil {
		return err
	}
	return reading.wait(ctx)
}

func consumeHandoff(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, run consumerRun, token string, handle HandoffHandler) bool {
	handoff, err := handoffOn(message.Subject(), token, message.Data())
	if err != nil {
		return run.undecodable(ctx, message, metadata, err)
	}
	decoded := decodedMessage{Source: handoff.Envelope.Source, EventID: handoff.Envelope.EventID}
	if metadata.NumDelivered >= 2 {
		if decided, handled := run.noteRedelivery(ctx, message, metadata, decoded); decided {
			return handled
		}
	}
	spec := run.spec
	work, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), spec.AckWait)
	defer cancel()
	stop := keepInProgress(work, message, spec.AckWait/3, spec.Logger)
	_, err = handle(work, handoff, message.Data())
	stop()
	if err != nil {
		return run.failed(ctx, message, metadata, decoded, nakOutcome("hand-off not recorded; it is delivered again", "nak hand-off", err))
	}
	return run.acknowledgeUnapplied(ctx, message, metadata, decoded)
}

func handoffOn(subject, token string, data []byte) (Handoff, error) {
	handoff, err := DecodeHandoff(data)
	if err != nil {
		return Handoff{}, err
	}
	session, ok := strings.CutPrefix(subject, listenerwire.LegionHandoffSubject(token, ""))
	switch {
	case handoff.Project != token:
		return Handoff{}, fmt.Errorf("the hand-off names project %q on this daemon's subject", handoff.Project)
	case !ok || session != handoff.TargetSession:
		return Handoff{}, fmt.Errorf("the hand-off for session %q came on subject %s", handoff.TargetSession, subject)
	}
	return handoff, nil
}

func handoffConsumerName(token string) string {
	return consumernames.DaemonHandoffName(token)
}

// WakePosition reads the notification history boundary before an exact-session send.
func (c *Consumers) WakePosition(ctx context.Context) (time.Time, uint64, error) {
	if c == nil {
		return time.Time{}, 0, errors.New("wake receipt: no notification reader")
	}
	stream, err := c.js.Stream(ctx, notificationStream)
	if err != nil {
		return time.Time{}, 0, err
	}
	info := stream.CachedInfo()
	return info.Created, info.State.LastSeq, nil
}

// StoredWake searches for positive evidence of an earlier direct send. A miss, even over a
// retained interval, cannot exclude a publisher that has not yet committed.
func (c *Consumers) StoredWake(ctx context.Context, first record.FirstPublish, project, session, sender string) (bool, error) {
	if c == nil {
		return false, errors.New("wake receipt: no notification reader")
	}
	stream, err := c.js.Stream(ctx, notificationStream)
	if err != nil {
		return false, fmt.Errorf("open wake receipt stream: %w", err)
	}
	info := stream.CachedInfo()
	legacy := "notifications.agent." + session
	key := "agent." + session + "." + first.DedupeKey
	start := first.StreamSeq + 1
	if first.StreamCreated != "" && info.Created.UTC().Format(time.RFC3339Nano) != first.StreamCreated {
		return false, errors.New("wake receipt: notification stream was replaced")
	}
	for _, topic := range []string{legacy, "notifications.agent." + project + "." + session} {
		for seq := start; seq <= info.State.LastSeq; {
			msg, err := stream.GetMsg(ctx, seq, jetstream.WithGetMsgSubject(topic))
			if errors.Is(err, jetstream.ErrMsgNotFound) {
				break
			}
			if err != nil {
				return false, fmt.Errorf("read stored wake: %w", err)
			}
			if msg.Subject != topic || msg.Sequence < seq {
				return false, errors.New("wake receipt: wrong subject or sequence")
			}
			var got HandoffEnvelope
			if err := json.Unmarshal(msg.Data, &got); err != nil {
				return false, fmt.Errorf("decode stored wake: %w", err)
			}
			if got.DedupeKey == key && got.SourceSession == sender && got.Source == "agent" && got.Role == "" &&
				cmp.Or(got.Payload, got.PayloadSummary) == first.Message &&
				(got.Topic == legacy || got.Topic == topic) && got.EventID != "" {
				return true, nil
			}
			seq = msg.Sequence + 1
		}
	}
	// Retention can remove messages and an earlier listener request can
	// commit while these subject reads are in flight. Neither interval
	// proves absence. Retry from the saved cursor on the next lease.
	end, err := stream.Info(ctx)
	if err != nil {
		return false, fmt.Errorf("verify wake receipt interval: %w", err)
	}
	if first.StreamCreated == "" || !end.Created.Equal(info.Created) || end.State.FirstSeq > start ||
		end.State.LastSeq < first.StreamSeq || end.State.NumDeleted != 0 {
		return false, errors.New("wake receipt: incomplete notification history")
	}
	if end.State.LastSeq != info.State.LastSeq {
		return false, fmt.Errorf("wake receipt: stream changed during lookup from %d to %d", info.State.LastSeq, end.State.LastSeq)
	}
	return false, nil
}
