package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

var retroStepStartedAt = time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)

func seedRetroAfterClose(t *testing.T, h *harness, key string, agent claim.Token, entry int64) uint64 {
	t.Helper()
	run := issueGeneration(t, h, key)
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, key, run, key, retroStepStartedAt.Add(-24*time.Hour), true); err != nil {
			return err
		}
		if err := records.MarkRetroStarted(ctx, tx, key, run, retroStepStartedAt); err != nil {
			return err
		}
		return records.OpenRetroAfterClose(ctx, tx, key, run, key, retroStepStartedAt.Add(time.Minute), agent, entry)
	}); err != nil {
		t.Fatalf("open the retro after the close of %s: %v", key, err)
	}
	return run
}

func (c liveClaim) worksRetro(t *testing.T, run uint64) {
	t.Helper()
	machine := c.worksTask(t, supervise.RequestDeliver{Task: retroTaskOf(c.issue), ID: fmt.Sprintf("outbox:retro:%s:%d", c.token, run),
		Generation: issueGeneration(t, c.h, c.issue), RetroRun: supervise.RetroRun(run)})
	if got := machine.Claim().ServingRetro(); got != supervise.RetroRun(run) {
		t.Fatalf("the claim serves retro run %d, want run %d", got, run)
	}
}

func retroTaskOf(key string) string {
	return fmt.Sprintf("Continue %s. Issue: %s. Phase: retro.", key, key)
}

func newRetroAfterCloseClaim(t *testing.T, h *harness) (liveClaim, uint64) {
	t.Helper()
	return newRetroAfterCloseClaimOf(t, h, "LEGION-208")
}

// newRetroAfterCloseClaimOf closes key and has its implementer serve the
// retro after that close.
func newRetroAfterCloseClaimOf(t *testing.T, h *harness, key string) (liveClaim, uint64) {
	t.Helper()
	seedIssueAt(t, h, key, phase.Done)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	run := seedRetroAfterClose(t, h, key, implementer.token, 0)
	implementer.worksRetro(t, run)
	return implementer, run
}

func seedRetroStepRun(t *testing.T, h *harness, worker liveClaim, generation uint64, task string, ended bool) record.StepRef {
	t.Helper()
	var ref record.StepRef
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, worker.issue, generation, task),
			record.TaskPlace{Kind: record.PlaceRetro}, record.RunStart{Claim: worker.token, StartedAt: retroStepStartedAt,
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(worker.issue, generation, ref.Place(), ref.Starts()),
						Task: task, Kind: record.PlaceRetro, Role: string(claim.RoleImplementer), Agent: string(worker.token),
						Generation: generation, StartedAt: &retroStepStartedAt}
				}})
		if err != nil {
			return err
		}
		ref = run.Ref
		if ended {
			_, _, err = records.EndRun(ctx, tx, ref, "")
		}
		return err
	}); err != nil {
		t.Fatalf("record the retro step of task %s on %s run %d: %v", task, worker.issue, generation, err)
	}
	return ref
}
