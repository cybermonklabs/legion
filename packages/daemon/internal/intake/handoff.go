package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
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
	ID       int64           `json:"id"`
	Type     string          `json:"type"`
	Actor    DispatchActor   `json:"actor"`
	IssueKey *string         `json:"issue_key"`
	Project  string          `json:"project"`
	Payload  DispatchPayload `json:"payload"`
	Delivery *DispatchDelivery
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
		Event    *DispatchEvent    `json:"event"`
		Delivery *DispatchDelivery `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(e.Payload), &frame); err != nil {
		return DispatchEvent{}, fmt.Errorf("decode the Dispatch payload of %s: %w", e.EventID, err)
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

type Handoffs struct {
	token    string
	stream   jetstream.Stream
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
	stream, err := openIntakeStream(ctx, js, spec)
	if err != nil {
		return nil, err
	}
	consumer, err := openConsumer(ctx, js, stream, pool, spec, remade, jetstream.ConsumerConfig{
		Durable:       logical,
		FilterSubject: listenerwire.LegionHandoffSubject(token, ">"),
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       spec.AckWait,
	})
	if err != nil {
		return nil, fmt.Errorf("open the hand-off durable consumer: %w", err)
	}
	run := consumerRun{spec: spec, pool: pool, maxAge: stream.CachedInfo().Config.MaxAge, names: &issueNames{}, remade: remade}
	return &Handoffs{token: token, stream: stream, consumer: consumer, run: run}, nil
}

func (h *Handoffs) failureSweep() *failureSweep {
	return &failureSweep{spec: h.run.spec, pool: h.run.pool, info: func(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
		consumer, err := h.stream.Consumer(ctx, name)
		eventline.APIError("Handoffs.failureSweep", "CONSUMER.INFO", err)
		if err != nil {
			return nil, err
		}
		return consumer.CachedInfo(), nil
	},
		names: []string{handoffConsumerName(h.token)}}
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
	consuming, err := h.consumer.Consume(func(message jetstream.Msg) {
		metadata, err := message.Metadata()
		if err != nil {
			metadata = nil
		}
		consumeHandoff(ctx, message, metadata, h.run, h.token, handle)
	}, jetstream.PullMaxMessages(consumerFetchBatch))
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		consuming.Stop()
		<-consuming.Closed()
		return nil
	case <-consuming.Closed():
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("durable consumer %s stopped unexpectedly", h.consumer.CachedInfo().Name)
	}
}

func consumeHandoff(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, run consumerRun, token string, handle HandoffHandler) bool {
	handoff, err := handoffOn(message.Subject(), token, message.Data())
	if err != nil {
		return run.undecodable(ctx, message, metadata, err)
	}
	decoded := decodedMessage{Source: handoff.Envelope.Source, EventID: handoff.Envelope.EventID}
	mayHaveFailed := run.mayHaveFailed(metadata)
	if metadata != nil && metadata.NumDelivered >= 2 {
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
	return acknowledged(ctx, message, metadata, run, mayHaveFailed, false)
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
