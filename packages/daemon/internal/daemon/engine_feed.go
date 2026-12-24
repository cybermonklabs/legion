package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const engineFeedStream = "ENVOY_NOTIFICATIONS"

const engineFeedApplyTimeout = 25 * time.Second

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

func (w *workflowRuntime) runEngineFeed(ctx context.Context, replayed chan<- struct{}) error {
	for failures := 1; ctx.Err() == nil; failures++ {
		work, cancel := context.WithTimeout(ctx, engineFeedApplyTimeout)
		err := w.replayEngineJournal(work, 0)
		cancel()
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return nil
		}
		w.log.Error("could not replay Dispatch engine journal on startup", "error", err)
		if backoff.Sleep(ctx, backoff.Wait(time.Second, failures)) != nil {
			return nil
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	close(replayed)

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
		work, cancel := context.WithTimeout(ctx, engineFeedApplyTimeout)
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
	return w.replayEngineJournal(ctx, target)
}

func (w *workflowRuntime) replayEngineJournal(ctx context.Context, target int64) error {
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
	event, err := intake.DecodeEngineEvent(wire)
	if errors.Is(err, intake.ErrUnknownEngineEvent) {
		return nil
	}
	if err != nil {
		return err
	}
	if event.Project != w.dispatchProject || claim.ProjectOfKey(event.IssueKey) != w.dispatchProject {
		return nil
	}
	switch fact := event.Value.(type) {
	case *engineevent.WorkSessionRequestedEngine:
		return w.applyA2SessionRequest(ctx, fact)
	}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := projectEngineEvent(ctx, tx, event); err != nil {
			return err
		}
		if fact, ok := event.Value.(*engineevent.RequestAnsweredEngine); ok {
			at, err := time.Parse(time.RFC3339Nano, fact.CommittedAt)
			if err != nil {
				return fmt.Errorf("decode Dispatch request answer time: %w", err)
			}
			return w.outbox.applyEngineAnswer(ctx, tx, fact.IssueKey, fact.Payload, at)
		}
		switch event.Value.(type) {
		case *engineevent.IssueStatusChangedEngine, *engineevent.IssueLabelsChangedEngine:
			if status, ok := event.Value.(*engineevent.IssueStatusChangedEngine); ok {
				if err := record.ObserveA1Close(ctx, tx, status); err != nil {
					return err
				}
			}
			return record.RetireEngineRuns(ctx, tx, w.records, w.dispatchProject, event.IssueKey, w.clockNow(), w.wakeEngineStop)
		}
		return nil
	}); err != nil {
		return err
	}
	if event.Type == engineevent.EngineEventWorkObligationOpened {
		w.signalEngineWait()
	}
	if fact, ok := event.Value.(*engineevent.RequestAnsweredEngine); ok {
		if fact.Payload.Answer == "refused" {
			w.outbox.wake(fact.IssueKey, record.OutboxKindRoleMessage)
		}
		w.signalEngineWait()
	}
	return nil
}

func (w *workflowRuntime) wakeEngineStop(issue string) {
	if w.outbox != nil {
		w.outbox.wake(issue, record.OutboxKindEngineRunStop)
	}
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

func projectEngineEvent(ctx context.Context, tx pgx.Tx, event intake.EngineEvent) error {
	issue := record.EngineIssue{
		IssueKey: event.IssueKey, Project: event.Project, Revision: event.Revision, RunEpoch: event.RunEpoch,
		Mode: event.Mode, ModeEpoch: event.ModeEpoch, AppliedEventSeq: event.EventSeq,
	}
	obligation := record.EngineObligation{IssueKey: event.IssueKey, AppliedEventSeq: event.EventSeq}
	switch fact := event.Value.(type) {
	case *engineevent.IssueStatusChangedEngine:
		issue.Status = fact.Payload.NewStatus
		_, err := record.ApplyEngineIssueStatus(ctx, tx, issue)
		return err
	case *engineevent.IssueLabelsChangedEngine:
		issue.Legion = fact.Payload.Legion
		_, err := record.ApplyEngineIssueLabels(ctx, tx, issue)
		return err
	case *engineevent.IssueModeChangedEngine, *engineevent.IssueParentChangedEngine:
		_, err := record.ApplyEngineIssueIdentity(ctx, tx, issue)
		return err
	case *engineevent.WorkReportRecordedEngine:
		if event.Mode != "a2" || fact.Payload.Late {
			return nil
		}
		return record.SettleUnstartedEngineRequest(ctx, tx, event.IssueKey, fact.Payload.RequestID, event.RunEpoch, event.ModeEpoch, "reported")
	case *engineevent.WorkSessionCancelledEngine:
		if event.Mode != "a2" {
			return nil
		}
		return record.SettleUnstartedEngineRequest(ctx, tx, event.IssueKey, fact.Payload.RequestID, event.RunEpoch, event.ModeEpoch, "cancelled")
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
	default:
		return nil
	}
	_, err := record.PutEngineObligation(ctx, tx, obligation)
	return err
}
