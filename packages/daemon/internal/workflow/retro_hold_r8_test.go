package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func reviewingWithoutAcceptance(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	seedStepsPlan(t, pool, key, 1, "implementer", "reviewer")
	move(t, pool, engine, key, TriggerFirstPhase, record.TaskPlace{}, record.PhaseRow{})
	walksTodaysLine(t, pool, key, 1)
	move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
}

func approvesReviewOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	row := roleRowOf(t, pool, engine, key, claim.RoleReviewer)
	row.HandoffRecord, row.HandoffVersion, row.HandoffCommit, row.Summary = "review-record", 1, "c0ffee", "approved"
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		pr, err := engine.store.PullRequestOnBranch(ctx, tx, key, claim.IssueBranch(key))
		if err != nil {
			return err
		}
		row.Decision = &record.ReviewDecision{State: "approved", Head: pr.HeadSHA}
		if err := engine.store.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		s, err := firstScope(ctx, tx, engine, issue)
		if err != nil {
			return err
		}
		ready, err := engine.approveAttestation(ctx, tx, s, row)
		if err != nil {
			return err
		}
		if !ready {
			t.Fatal("the reviewer could not attest the current PR head")
		}
		if s.plan.TaskAttestations {
			task, _ := s.plan.TaskOf(s.walk.Task)
			if task.JoinedInputs == nil {
				task.JoinedInputs = map[string]string{}
			}
			evidence, err := engine.store.Attestations(ctx, tx, key, issue.Generation)
			if err != nil {
				return err
			}
			inputs, ready := s.plan.ReadInputs(task.Task, evidence)
			if !ready {
				t.Fatal("the task's inputs are not ready for the read the test writes")
			}
			task.JoinedInputs[record.HeadReadKey(task.Task)] = pr.HeadSHA
			task.JoinedInputs[record.ReadInputsKey(task.Task)] = record.ReadInputsDigest(inputs)
			if err := engine.store.SetJoinedHeads(ctx, tx, key, issue.Generation, task.Task, pr.HeadSHA, task.JoinedInputs); err != nil {
				return err
			}
			s, err = firstScope(ctx, tx, engine, issue)
			if err != nil {
				return err
			}
		}
		return engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, pr, "")
	})
}
