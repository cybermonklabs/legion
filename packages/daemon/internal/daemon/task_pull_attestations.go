package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) queueNativePullAttestations(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	pending := nativePullAttestations(snapshot)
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

func nativePullAttestations(snapshot dispatch.WorkflowSnapshot) []record.AttestationRecord {
	pending := make([]record.AttestationRecord, 0, len(snapshot.PullAttestations))
	for _, decision := range snapshot.PullAttestations {
		requestKey := "native-attestation:" + decision.Receipt + ":" + decision.Producer
		if decision.CheckSerial != 0 || decision.Verdict == report.TaskFail {
			requestKey = fmt.Sprintf("%s:%d:%s", requestKey, decision.CheckSerial, decision.Verdict)
		}
		pending = append(pending, record.AttestationRecord{
			Generation: decision.Generation, Task: decision.Task, Attester: decision.Attester,
			TaskBlockID: decision.TaskBlockID, AttesterBlockID: decision.AttesterBlockID,
			Place: 1, Step: decision.Step, Attempt: decision.Attempt, Entry: decision.CheckSerial,
			SourceHead: decision.SourceHead, ReadHead: decision.ReadHead, Verdict: string(decision.Verdict), Report: decision.Handoff,
			PullRequest: &record.StepPullRequest{Repo: decision.Repository, Number: decision.PullRequest},
			RequestKey:  requestKey,
		})
	}
	return pending
}
