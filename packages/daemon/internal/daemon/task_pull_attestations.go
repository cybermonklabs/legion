package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) queueNativePullAttestations(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	pending, err := nativePullAttestations(snapshot)
	if err != nil {
		return fmt.Errorf("prepare native pull attestations of %s: %w", snapshot.Issue, err)
	}
	if len(pending) == 0 {
		return nil
	}
	var queued bool
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, payload := range pending {
			inserted, err := w.records.MarkProcessed(ctx, tx, "native-pull-attestation", payload.RequestKey)
			if err != nil {
				return err
			}
			if !inserted {
				continue
			}
			row, err := record.NewOutboxRow(snapshot.Issue, payload, w.clockNow())
			if err != nil {
				return err
			}
			if err := w.records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
			queued = true
		}
		return nil
	}); err != nil {
		return fmt.Errorf("queue native pull attestations of %s: %w", snapshot.Issue, err)
	}
	if queued {
		w.wakeOutbox(snapshot.Issue, record.OutboxKindAttestationRecord)
	}
	return nil
}

func nativePullAttestations(snapshot dispatch.WorkflowSnapshot) ([]record.AttestationRecord, error) {
	pending := make([]record.AttestationRecord, 0, len(snapshot.PullAttestations))
	for _, decision := range snapshot.PullAttestations {
		payload := record.AttestationRecord{
			Generation: decision.Generation, Task: decision.Task, Attester: decision.Attester,
			TaskBlockID: decision.TaskBlockID, AttesterBlockID: decision.AttesterBlockID,
			Place: 1, Step: decision.Step, Attempt: decision.Attempt, Entry: decision.CheckSerial,
			SourceHead: decision.SourceHead, ReadHead: decision.ReadHead, Verdict: string(decision.Verdict), Report: decision.Handoff,
			PullRequest: &record.StepPullRequest{Repo: decision.Repository, Number: decision.PullRequest},
		}
		request, err := json.Marshal(struct {
			Issue, Receipt, Producer string
			record.AttestationRecord
		}{snapshot.Issue, decision.Receipt, decision.Producer, payload})
		if err != nil {
			return nil, err
		}
		payload.RequestKey = fmt.Sprintf("native-attestation:v2:%x", sha256.Sum256(request))
		pending = append(pending, payload)
	}
	return pending, nil
}
