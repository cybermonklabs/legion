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
		var event intake.EngineEvent
		event, err = applyEngineFeedEvent(work, w.pool, w.dispatchProject, message.Data())
		if err == nil {
			switch fact := event.Value.(type) {
			case *engineevent.WorkObligationOpenedEngine, *engineevent.AskAnsweredEngine,
				*engineevent.IssueStatusChangedEngine, *engineevent.WorkSessionCancelledEngine, *engineevent.WorkSessionCancelDeliveredEngine:
				w.signalEngineWait()
			case *engineevent.WorkReportRecordedEngine:
				if !fact.Payload.Late && fact.Payload.SessionAttempt != nil {
					w.signalEngineWait()
				}
			case *engineevent.WorkSessionRequestedEngine:
				err = w.applyA2SessionRequest(work, fact)
			}
		}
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

func applyEngineFeedEvent(ctx context.Context, pool store.TxPool, project string, wire []byte) (intake.EngineEvent, error) {
	var outer struct {
		Type    string          `json:"type"`
		Source  string          `json:"source"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(wire, &outer); err != nil {
		return intake.EngineEvent{}, fmt.Errorf("decode engine feed message: %w", err)
	}
	if outer.Type == "" && outer.Source == "dispatch" {
		wire = outer.Payload
		if len(wire) > 0 && wire[0] == '"' {
			var body string
			if err := json.Unmarshal(wire, &body); err != nil {
				return intake.EngineEvent{}, fmt.Errorf("decode engine feed message payload: %w", err)
			}
			wire = []byte(body)
		}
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
		*engineevent.WorkObligationCancelledEngine, *engineevent.AskAnsweredEngine,
		*engineevent.WorkSessionCancelledEngine, *engineevent.WorkSessionCancelDeliveredEngine,
		*engineevent.WorkReportRecordedEngine:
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
