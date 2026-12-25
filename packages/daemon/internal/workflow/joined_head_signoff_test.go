package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func approvedAt(t *testing.T, f *attestationFixture, task, input, head string) {
	t.Helper()
	records := record.NewStore()
	onTask(t, f.pool, f.engine, f.issue.Key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		row, err := f.engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		row.Decision = &record.ReviewDecision{State: "approved", Head: head}
		if err := records.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		run, err := f.engine.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		attester, _ := s.plan.TaskOf(task)
		read, _ := s.plan.TaskOf(input)
		if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: s.issue.Key, Generation: s.issue.Generation, Task: input,
			Attester: task, Position: s.walk.Place.Position, Entry: run.Entry.Entry, Attempt: attester.JoinAttempt,
			SourceHead: read.PassedHead, ReadHead: head, Verdict: "read", Report: row.HandoffRecord}); err != nil {
			return err
		}
		ready, err := f.engine.approveAttestation(ctx, tx, s, row)
		if err != nil {
			return err
		}
		if !ready {
			t.Fatalf("the reviewer's approval of %s at %s attests no input", task, head)
		}
		return f.engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, nil, "")
	})
}
