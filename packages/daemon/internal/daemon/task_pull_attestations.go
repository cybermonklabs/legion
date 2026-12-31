package daemon

import (
	"context"
	"fmt"
	"slices"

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
	if len(snapshot.Attempts) < 2 {
		return nil
	}
	byID := make(map[string]dispatch.WorkflowAttempt, len(snapshot.Attempts))
	for _, attempt := range snapshot.Attempts {
		byID[attempt.ID] = attempt
	}
	var pending []record.AttestationRecord
	for _, attempt := range snapshot.Attempts {
		if attempt.Decision != string(report.TaskPass) && attempt.Decision != string(report.TaskFail) {
			continue
		}
		step, receipt := attempt.Step, attempt.Report
		if step == nil || receipt == nil || step.ID != attempt.ID || step.Step < 1 || step.Generation < 1 ||
			step.Attempt < 1 || step.Session != receipt.Session || len(attempt.Inputs) == 0 {
			continue
		}
		launch := launchOfAcceptedReport(snapshot.Issue, attempt)
		if launch == nil || launch.Placement == nil {
			continue
		}
		pull := launch.Placement
		if pull.Repository == "" || pull.PullRequest < 1 || pull.Revision == "" || pull.Revision != receipt.Commit {
			continue
		}
		for _, input := range attempt.Inputs {
			if !input.Attests {
				continue
			}
			producer := byID[input.Attempt]
			if producer.Task == "" || launchOfAcceptedReport(snapshot.Issue, producer) == nil || producer.Report.Commit == "" {
				continue
			}
			pending = append(pending, record.AttestationRecord{
				Generation: uint64(step.Generation), Task: producer.Task, Attester: attempt.Task,
				TaskBlockID: producer.Definition.BlockID, AttesterBlockID: attempt.Definition.BlockID,
				Place: step.Step, Step: step.ID, Attempt: step.Attempt, SourceHead: producer.Report.Commit,
				ReadHead: pull.Revision, Verdict: attempt.Decision, Report: receipt.HandoffID,
				PullRequest: &record.StepPullRequest{Repo: pull.Repository, Number: pull.PullRequest},
				RequestKey:  "native-attestation:" + receipt.ID + ":" + producer.ID,
			})
		}
	}
	return pending
}

func launchOfAcceptedReport(issue string, attempt dispatch.WorkflowAttempt) *dispatch.WorkflowLaunch {
	receipt := attempt.Report
	if receipt == nil || receipt.Status != "accepted" || receipt.Session == "" || receipt.Launch == 0 {
		return nil
	}
	at := slices.IndexFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
		return receipt.ForLaunch(issue, attempt.ID, launch.Number, launch.Session)
	})
	if at < 0 {
		return nil
	}
	return &attempt.Launches[at]
}
