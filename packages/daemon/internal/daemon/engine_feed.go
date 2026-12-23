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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/enginefault"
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
	watermark := w.recoverEngineFeed(ctx)
	defer w.engineProjectionLive.Store(false)
	if ctx.Err() != nil {
		return nil
	}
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
		err = w.consumeEngineDelivery(work, &watermark, message.Subject(), message.Data())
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

func (w *workflowRuntime) recoverEngineFeed(ctx context.Context) int64 {
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 25*time.Second)
		watermark, err := w.readEngineSnapshotAtBoot(attempt)
		cancel()
		if err == nil {
			return watermark
		}
		if ctx.Err() != nil {
			break
		}
		w.log.Error("could not recover Dispatch engine feed", "error", err)
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	return 0
}

func (w *workflowRuntime) readEngineSnapshotAtBoot(ctx context.Context) (int64, error) {
	minimum, err := record.EngineWatermark(ctx, w.pool, w.dispatchProject)
	if err != nil {
		return 0, fmt.Errorf("read saved engine watermark: %w", err)
	}
	return w.loadEngineSnapshot(ctx, minimum)
}

type engineSnapshotReader interface {
	Snapshot(context.Context, string) (engineevent.EngineSnapshot, error)
}

func (w *workflowRuntime) loadEngineSnapshot(ctx context.Context, minimum int64) (int64, error) {
	snapshot, err := w.projectEngineSnapshot(ctx, minimum)
	if err != nil {
		return 0, err
	}
	w.engineProjectionLive.Store(true)
	if err := w.wantSnapshotSessions(ctx, snapshot); err != nil {
		w.engineProjectionLive.Store(false)
		return 0, fmt.Errorf("recover engine session requests: %w", err)
	}
	return snapshot.Watermark, nil
}

func (w *workflowRuntime) wantSnapshotSessions(ctx context.Context, snapshot engineevent.EngineSnapshot) error {
	for _, request := range snapshot.SessionRequests {
		if err := w.wantA2Session(ctx, request); err != nil {
			return err
		}
	}
	w.signalEngineWait()
	return nil
}

func (w *workflowRuntime) projectEngineSnapshot(ctx context.Context, minimum int64) (engineevent.EngineSnapshot, error) {
	reader, ok := w.dispatch.(engineSnapshotReader)
	if !ok {
		return engineevent.EngineSnapshot{}, errors.New("Dispatch client does not read engine snapshots")
	}
	snapshot, err := reader.Snapshot(ctx, w.dispatchProject)
	if err != nil {
		return engineevent.EngineSnapshot{}, err
	}
	if snapshot.Watermark < minimum {
		return engineevent.EngineSnapshot{}, fmt.Errorf("Dispatch snapshot watermark %d does not cover sequence %d", snapshot.Watermark, minimum)
	}
	proof, err := w.readA1CloseProof(ctx, snapshot)
	if err != nil {
		return engineevent.EngineSnapshot{}, err
	}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := record.ReplaceEngineSnapshot(ctx, tx, snapshot); err != nil {
			return err
		}
		if err := record.ApplyA1CloseProof(ctx, tx, proof); err != nil {
			return err
		}
		return record.RetireEngineRuns(ctx, tx, w.records, w.dispatchProject, "", w.clockNow())
	}); err != nil {
		return engineevent.EngineSnapshot{}, err
	}
	return snapshot, nil
}

func (w *workflowRuntime) consumeEngineDelivery(ctx context.Context, watermark *int64, subject string, wire []byte) error {
	event, err := decodeEngineFeedDelivery(wire)
	if errors.Is(err, intake.ErrUnknownEngineEvent) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("decode %s: %w", subject, err)
	}
	if event.Project != w.dispatchProject ||
		(event.Type != engineevent.EngineEventRankCommitted && claim.ProjectOfKey(event.IssueKey) != w.dispatchProject) ||
		event.EventSeq <= *watermark || enginefault.DropEngineEvents(event.Type) {
		return nil
	}
	if (event.EventSeq-*watermark > 1 || w.engineRecoveryThrough != 0) && !enginefault.SkipSnapshotAfterGap() {
		w.engineProjectionLive.Store(false)
		w.engineRecoveryThrough = max(w.engineRecoveryThrough, event.EventSeq)
		sequence, err := w.loadEngineSnapshot(ctx, w.engineRecoveryThrough)
		if err != nil {
			return fmt.Errorf("recover engine sequence after %d: %w", *watermark, err)
		}
		w.engineRecoveryThrough = 0
		*watermark = sequence
		return nil
	}
	if fact, ok := event.Value.(*engineevent.WorkSessionRequestedEngine); ok {
		if err := w.applyA2SessionRequest(ctx, fact); err != nil {
			return err
		}
	}
	err = store.Transact(pg.InClass(ctx, pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := projectEngineEvent(ctx, tx, event); err != nil {
			return err
		}
		if fact, ok := event.Value.(*engineevent.RequestAnsweredEngine); ok {
			at, err := time.Parse(time.RFC3339Nano, fact.CommittedAt)
			if err != nil {
				return fmt.Errorf("decode Dispatch request answer time: %w", err)
			}
			if err := w.outbox.applyEngineAnswer(ctx, tx, fact.IssueKey, fact.Payload, at); err != nil {
				return err
			}
		}
		switch event.Value.(type) {
		case *engineevent.IssueStatusChangedEngine, *engineevent.IssueLabelsChangedEngine:
			if status, ok := event.Value.(*engineevent.IssueStatusChangedEngine); ok {
				if err := record.ObserveA1Close(ctx, tx, status); err != nil {
					return err
				}
			}
			if err := record.RetireEngineRuns(ctx, tx, w.records, w.dispatchProject, event.IssueKey, w.clockNow()); err != nil {
				return err
			}
		}
		_, err := record.AdvanceEngineWatermark(ctx, tx, w.dispatchProject, event.EventSeq)
		return err
	})
	if err != nil {
		return err
	}
	*watermark = event.EventSeq
	if w.outbox != nil {
		switch event.Value.(type) {
		case *engineevent.IssueStatusChangedEngine, *engineevent.IssueLabelsChangedEngine:
			w.outbox.wake(event.IssueKey, record.OutboxKindEngineRunStop)
		}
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

func decodeEngineFeedDelivery(wire []byte) (intake.EngineEvent, error) {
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
	return intake.DecodeEngineEvent(wire)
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
	case *engineevent.IssueModeChangedEngine:
		issue.ModeState = fact.Payload.ModeState
		_, err := record.ApplyEngineIssueMode(ctx, tx, issue)
		return err
	case *engineevent.IssueParentChangedEngine:
		_, err := record.ApplyEngineIssueIdentity(ctx, tx, issue)
		return err
	case *engineevent.IssueEligibilityChangedEngine:
		issue.Eligible, issue.EligibilityRevision = fact.Payload.Eligible, fact.Payload.EligibilityRevision
		_, err := record.ApplyEngineIssueEligibility(ctx, tx, issue)
		return err
	case *engineevent.IssueCloseBasisEngine:
		issue.CloseBasisHolds, issue.BasisRevision = fact.Payload.Holds, fact.Payload.BasisRevision
		_, err := record.ApplyEngineIssueCloseBasis(ctx, tx, issue)
		return err
	case *engineevent.RankCommittedEngine:
		return record.PutEngineRank(ctx, tx, event.Project, engineevent.EngineSnapshotRank{
			RankRevision: fact.Payload.RankRevision, OrderedKeys: fact.Payload.OrderedKeys,
		})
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
