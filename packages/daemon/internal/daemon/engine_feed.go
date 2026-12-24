package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const engineFeedStream = "ENVOY_NOTIFICATIONS"

type engineEventReader interface {
	EngineEventsAfter(context.Context, string, int64) (engineevent.EngineEventsPage, error)
}

func openEngineFeed(ctx context.Context, js jetstream.JetStream, project string) (jetstream.Consumer, error) {
	return js.CreateOrUpdateConsumer(ctx, engineFeedStream, jetstream.ConsumerConfig{
		Durable:       "legion-go-" + project + "-engine",
		FilterSubject: "notifications.dispatch.engine." + project + ".>",
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       30 * time.Second,
		MaxAckPending: 1,
	})
}

func (w *workflowRuntime) runEngineFeed(ctx context.Context) error {
	messages, err := w.engineFeed.Messages(jetstream.PullMaxMessages(1))
	if err != nil {
		return fmt.Errorf("start engine feed: %w", err)
	}
	defer messages.Stop()
	stop := context.AfterFunc(ctx, messages.Stop)
	defer stop()
	for ctx.Err() == nil {
		message, err := messages.Next()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("read engine feed: %w", err)
		}
		work, cancel := context.WithTimeout(ctx, 25*time.Second)
		err = w.applyEngineDelivery(work, message.Data())
		cancel()
		var deliveryErr error
		if err != nil {
			w.log.Error("could not apply Dispatch engine fact", "subject", message.Subject(), "error", err)
			deliveryErr = message.NakWithDelay(time.Second)
		} else {
			deliveryErr = message.Ack()
		}
		if deliveryErr != nil {
			w.log.Warn("could not settle Dispatch engine delivery", "subject", message.Subject(), "error", deliveryErr)
		}
	}
	return nil
}

func (w *workflowRuntime) applyEngineDelivery(ctx context.Context, wire []byte) error {
	var hint struct {
		EventSeq int64  `json:"event_seq"`
		Project  string `json:"project"`
	}
	if payload, err := engineEventPayload(wire); err == nil {
		_ = json.Unmarshal(payload, &hint)
	}
	target := int64(0)
	if hint.Project == w.dispatchProject {
		target = hint.EventSeq
	}
	if w.engineEvents == nil {
		return errors.New("Dispatch engine replay has no reader")
	}
	after, err := record.EngineFeedCursor(ctx, w.pool, w.dispatchProject)
	if err != nil {
		return err
	}
	for target <= 0 || after < target {
		page, err := w.engineEvents.EngineEventsAfter(ctx, w.dispatchProject, after)
		if err != nil {
			return err
		}
		if len(page.Events) == 0 {
			return nil
		}
		if page.NextAfter <= after {
			return fmt.Errorf("Dispatch replay page did not advance: cursor %d, next %d", after, page.NextAfter)
		}
		for _, fact := range page.Events {
			if err := w.applySequencedEngineEvent(ctx, fact); err != nil {
				return err
			}
		}
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.AdvanceEngineFeedCursor(ctx, tx, w.dispatchProject, page.NextAfter)
		}); err != nil {
			return err
		}
		after = page.NextAfter
	}
	return nil
}

func (w *workflowRuntime) applySequencedEngineEvent(ctx context.Context, wire []byte) error {
	event, err := applyEngineFeedEvent(ctx, w.pool, w.dispatchProject, wire)
	if err != nil {
		return err
	}
	switch fact := event.Value.(type) {
	case *engineevent.WorkObligationOpenedEngine, *engineevent.ReviewReadyChangedEngine,
		*engineevent.EvidenceStandingChangedEngine, *engineevent.AskAnsweredEngine,
		*engineevent.IssueStatusChangedEngine, *engineevent.WorkSessionCancelledEngine,
		*engineevent.WorkSessionCancelDeliveredEngine, *engineevent.MergeQueueEntryChangedEngine,
		*engineevent.IssueCloseBasisEngine:
		w.signalEngineWait()
	case *engineevent.SessionFactRecordedEngine:
		if event.Mode == "a2" && fact.Payload.RequestID != nil {
			w.signalEngineWait()
		}
	case *engineevent.WorkReportRecordedEngine:
		if !fact.Payload.Late && fact.Payload.SessionAttempt != nil {
			w.signalEngineWait()
		}
	case *engineevent.WorkSessionRequestedEngine:
		return w.applyA2SessionRequest(ctx, fact)
	}
	return nil
}

func engineEventPayload(wire []byte) ([]byte, error) {
	var outer struct {
		Type    string          `json:"type"`
		Source  string          `json:"source"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(wire, &outer); err != nil {
		return nil, fmt.Errorf("decode engine feed message: %w", err)
	}
	if outer.Type == "" && outer.Source == "dispatch" {
		wire = outer.Payload
		if len(wire) > 0 && wire[0] == '"' {
			var body string
			if err := json.Unmarshal(wire, &body); err != nil {
				return nil, fmt.Errorf("decode engine feed message payload: %w", err)
			}
			wire = []byte(body)
		}
	}
	return wire, nil
}

func applyEngineFeedEvent(ctx context.Context, pool store.TxPool, project string, wire []byte) (intake.EngineEvent, error) {
	wire, err := engineEventPayload(wire)
	if err != nil {
		return intake.EngineEvent{}, err
	}
	event, err := intake.DecodeEngineEvent(wire)
	if errors.Is(err, intake.ErrUnknownEngineEvent) {
		return intake.EngineEvent{}, nil
	}
	if err != nil {
		return intake.EngineEvent{}, err
	}
	if event.Project != project || event.IssueKey == "" || !strings.HasPrefix(event.IssueKey, project+"-") {
		return intake.EngineEvent{}, nil
	}
	switch event.Value.(type) {
	case *engineevent.IssueStatusChangedEngine, *engineevent.IssueLabelsChangedEngine,
		*engineevent.IssueModeChangedEngine, *engineevent.IssueParentChangedEngine,
		*engineevent.WorkObligationOpenedEngine, *engineevent.WorkObligationDecidedEngine,
		*engineevent.WorkObligationCancelledEngine, *engineevent.ReviewReadyChangedEngine,
		*engineevent.EvidenceStandingChangedEngine, *engineevent.SessionFactRecordedEngine,
		*engineevent.AskAnsweredEngine, *engineevent.WorkSessionCancelledEngine,
		*engineevent.WorkSessionCancelDeliveredEngine, *engineevent.WorkReportRecordedEngine,
		*engineevent.MergeQueueEntryChangedEngine, *engineevent.IssueCloseBasisEngine:
	default:
		return event, nil
	}
	err = store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		return projectEngineEvent(ctx, tx, event)
	})
	return event, err
}

func projectEngineEvent(ctx context.Context, tx pgx.Tx, event intake.EngineEvent) error {
	issue := record.EngineIssue{
		IssueKey: event.IssueKey, Project: event.Project, Revision: event.Revision, RunEpoch: event.RunEpoch,
		Mode: event.Mode, ModeEpoch: event.ModeEpoch, AppliedEventSeq: event.EventSeq,
	}
	obligation := record.EngineObligation{IssueKey: event.IssueKey, AppliedEventSeq: event.EventSeq}
	switch fact := event.Value.(type) {
	case *engineevent.ReviewReadyChangedEngine:
		return record.PutEngineWaitSignal(ctx, tx, issue, event.Type, fact.Payload.RoundID)
	case *engineevent.EvidenceStandingChangedEngine:
		return record.PutEngineWaitSignal(ctx, tx, issue, event.Type, fact.Payload.EvidenceID)
	case *engineevent.MergeQueueEntryChangedEngine:
		return record.PutEngineWaitSignal(ctx, tx, issue, event.Type, fact.Payload.EntryID)
	case *engineevent.IssueCloseBasisEngine:
		return record.PutEngineWaitSignal(ctx, tx, issue, event.Type, "")
	case *engineevent.SessionFactRecordedEngine:
		if event.Mode != "a2" || fact.Payload.RequestID == nil {
			return nil
		}
		match := strings.ToLower(*fact.Payload.RequestID) + ":" + string(fact.Payload.State)
		return record.PutEngineWaitSignal(ctx, tx, issue, event.Type, match)
	case *engineevent.IssueStatusChangedEngine:
		issue.Status = fact.Payload.NewStatus
		changed, err := record.ApplyEngineIssueStatus(ctx, tx, issue)
		if err != nil || !changed {
			return err
		}
		return record.PutEngineWaitSignal(ctx, tx, issue, event.Type, "")
	case *engineevent.AskAnsweredEngine:
		return record.PutEngineWaitSignal(ctx, tx, issue, event.Type, fact.Payload.AskID)
	case *engineevent.WorkSessionCancelledEngine:
		return scheduleEngineCancellation(ctx, tx, event, fact.Payload.RequestID, fact.CommittedAt, engineCancelGrace)
	case *engineevent.WorkSessionCancelDeliveredEngine:
		return scheduleEngineCancellation(ctx, tx, event, fact.Payload.RequestID, fact.CommittedAt, 0)
	case *engineevent.WorkReportRecordedEngine:
		if event.Mode != "a2" || fact.Payload.Late || fact.Payload.SessionAttempt == nil {
			return nil
		}
		at, err := time.Parse(time.RFC3339Nano, fact.CommittedAt)
		if err != nil {
			return fmt.Errorf("decode report committed_at: %w", err)
		}
		return record.MarkEngineReportCompleted(ctx, tx, event.IssueKey, fact.Payload.RequestID,
			*fact.Payload.SessionAttempt, event.RunEpoch, event.ModeEpoch, at)
	case *engineevent.IssueLabelsChangedEngine:
		issue.Legion = fact.Payload.Legion
		_, err := record.ApplyEngineIssueLabels(ctx, tx, issue)
		return err
	case *engineevent.IssueModeChangedEngine, *engineevent.IssueParentChangedEngine:
		_, err := record.ApplyEngineIssueIdentity(ctx, tx, issue)
		return err
	case *engineevent.WorkObligationOpenedEngine:
		owed, err := time.Parse(time.RFC3339Nano, fact.Payload.OwedSince)
		if err != nil {
			return fmt.Errorf("decode obligation owed_since: %w", err)
		}
		deadline, err := time.Parse(time.RFC3339Nano, fact.Payload.Deadline)
		if err != nil {
			return fmt.Errorf("decode obligation deadline: %w", err)
		}
		obligation.ID, obligation.State = fact.Payload.ObligationID, "open"
		obligation.OwedSince, obligation.Deadline = &owed, &deadline
	case *engineevent.WorkObligationDecidedEngine:
		obligation.ID, obligation.State = fact.Payload.ObligationID, "decided"
	case *engineevent.WorkObligationCancelledEngine:
		obligation.ID, obligation.State = fact.Payload.ObligationID, "cancelled"
	}
	_, err := record.PutEngineObligation(ctx, tx, obligation)
	return err
}
