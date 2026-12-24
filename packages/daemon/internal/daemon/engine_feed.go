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

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/enginefault"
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
	defer w.engineProjectionLive.Store(false)
	watermark := w.recoverEngineFeed(ctx)
	if ctx.Err() != nil {
		return nil
	}
	w.engineProjectionLive.Store(true)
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

type engineFeedPosition struct {
	Type     string `json:"type"`
	EventID  string `json:"event_id"`
	EventSeq int64  `json:"event_seq"`
	Project  string `json:"project"`
}

func (w *workflowRuntime) recoverEngineFeed(ctx context.Context) int64 {
	for failures := 1; ctx.Err() == nil; failures++ {
		attempt, cancel := context.WithTimeout(ctx, engineFeedApplyTimeout)
		watermark, err := w.readEngineSnapshotAtBoot(attempt)
		cancel()
		if err == nil {
			return watermark
		}
		if ctx.Err() != nil {
			break
		}
		w.log.Error("could not recover Dispatch engine feed", "error", err)
		if backoff.Sleep(ctx, backoff.Wait(time.Second, failures)) != nil {
			break
		}
	}
	return 0
}

func (w *workflowRuntime) readEngineSnapshotAtBoot(ctx context.Context) (int64, error) {
	minimum, err := record.EngineFeedCursor(ctx, w.pool, w.dispatchProject)
	if err != nil {
		return 0, fmt.Errorf("read saved engine watermark: %w", err)
	}
	watermark, err := w.loadEngineSnapshot(ctx, minimum)
	if err != nil {
		return 0, err
	}
	err = w.replayEngineJournal(ctx, &watermark, 0)
	return watermark, err
}

type engineSnapshotReader interface {
	Snapshot(context.Context, string) (engineevent.EngineSnapshot, error)
}

func (w *workflowRuntime) loadEngineSnapshot(ctx context.Context, minimum int64) (int64, error) {
	snapshot, err := w.projectEngineSnapshot(ctx, minimum)
	if err != nil {
		return 0, err
	}
	if err := w.wantSnapshotSessions(ctx, snapshot); err != nil {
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
	proof, err := w.readEngineSnapshotProof(ctx, snapshot)
	if err != nil {
		return engineevent.EngineSnapshot{}, err
	}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := record.ReplaceEngineSnapshot(ctx, tx, snapshot); err != nil {
			return err
		}
		if err := record.ApplyA1CloseProof(ctx, tx, proof.closes); err != nil {
			return err
		}
		for _, event := range proof.sessionEnds {
			if err := projectEngineEvent(ctx, tx, event); err != nil {
				return err
			}
		}
		return record.RetireEngineRuns(ctx, tx, w.records, w.dispatchProject, "", w.clockNow())
	}); err != nil {
		return engineevent.EngineSnapshot{}, err
	}
	return snapshot, nil
}

func (w *workflowRuntime) consumeEngineDelivery(ctx context.Context, watermark *int64, subject string, wire []byte) error {
	if strings.HasSuffix(subject, "."+engineevent.EngineEventCheckStateChanged) {
		return nil
	}
	var hint engineFeedPosition
	if payload, err := engineEventPayload(wire); err == nil {
		_ = json.Unmarshal(payload, &hint)
	}
	if hint.Type == engineevent.EngineEventCheckStateChanged {
		return nil
	}
	target := int64(0)
	if hint.Project == w.dispatchProject {
		target = hint.EventSeq
	}
	if err := w.replayEngineJournal(ctx, watermark, target); err != nil {
		return err
	}
	if w.engineRecoveryThrough == 0 && !w.engineProjectionLive.Swap(true) {
		w.signalEngineWait()
		w.signalEngineStart()
	}
	return nil
}

func (w *workflowRuntime) replayEngineJournal(ctx context.Context, watermark *int64, target int64) error {
	if w.engineEvents == nil {
		return errors.New("Dispatch engine replay has no reader")
	}
	if w.engineRecoveryThrough != 0 {
		if err := w.recoverEngineGap(ctx, watermark, *watermark, target); err != nil {
			return err
		}
	}
pages:
	for target <= 0 || *watermark < target {
		page, err := w.engineEvents.EngineEventsAfter(ctx, w.dispatchProject, *watermark)
		if err != nil {
			return err
		}
		if len(page.Events) == 0 {
			return nil
		}
		if page.NextAfter <= *watermark {
			return fmt.Errorf("Dispatch replay page did not advance: cursor %d, next %d", *watermark, page.NextAfter)
		}
		through := *watermark
		for _, wire := range page.Events {
			var fact engineFeedPosition
			if err := json.Unmarshal(wire, &fact); err != nil {
				return err
			}
			if enginefault.DropEngineEvents(fact.Type, fact.EventID) {
				continue
			}
			if fact.EventSeq > through+1 && !enginefault.SkipSnapshotAfterGap() {
				if err := w.recoverEngineGap(ctx, watermark, through, max(page.NextAfter, target)); err != nil {
					return err
				}
				continue pages
			}
			if err := w.applySequencedEngineEvent(ctx, wire); err != nil {
				return err
			}
			through = fact.EventSeq
		}
		if through > *watermark {
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.AdvanceEngineFeedCursor(ctx, tx, w.dispatchProject, through)
			}); err != nil {
				return err
			}
			*watermark = through
		}
		if through < page.NextAfter {
			return nil
		}
	}
	return nil
}

func (w *workflowRuntime) recoverEngineGap(ctx context.Context, watermark *int64, through, target int64) error {
	w.engineProjectionLive.Store(false)
	w.engineRecoveryThrough = max(w.engineRecoveryThrough, target)
	sequence, err := w.loadEngineSnapshot(ctx, w.engineRecoveryThrough)
	if err != nil {
		return fmt.Errorf("recover engine sequence after %d: %w", through, err)
	}
	w.engineRecoveryThrough = 0
	*watermark = sequence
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
	if event.Project != w.dispatchProject ||
		(event.Type != engineevent.EngineEventRankCommitted && claim.ProjectOfKey(event.IssueKey) != w.dispatchProject) {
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
			return record.RetireEngineRuns(ctx, tx, w.records, w.dispatchProject, event.IssueKey, w.clockNow())
		}
		return nil
	}); err != nil {
		return err
	}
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
