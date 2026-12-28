package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestRollbackPreflightReadsTheObservedMerge(t *testing.T) {
	t.Parallel()
	for _, attest := range []bool{true, false} {
		t.Run(fmt.Sprintf("attesting=%t", attest), func(t *testing.T) {
			rig := newWaitRigOn(t, attestationPool(t), "")
			rig.seedRoot(phase.Merging, "retro")
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), record.NewStore()
				began := waitMergedAt.Add(-time.Hour)
				if err := records.MarkRunStarted(ctx, tx, waitRoot, waitGeneration, waitRoot, began, attest); err != nil {
					return err
				}
				if err := records.SetPassedHead(ctx, tx, waitRoot, waitGeneration, defaultTask, headOne); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into flow_runs (project, issue, began_at, began_by)
					values ('LEGION', $1, $2, 'admission')`, waitRoot, began)
				return err
			})
			mustTake(t, "the observed merge", rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitRootNumber,
				Base: "main", HeadSHA: headOne, MergeSHA: waitRootMerge, MergedAt: waitMergedAt}))
			rig.entryStands(waitRoot, waitRootNumber, waitRootMerge, headOne)
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), `update issues set close_wait=close_wait-'independentPassesOwed'-'independentPassHeads' where key=$1`, waitRoot)
				return err
			})

			_, err := RollbackPreflight(t.Context(), testpg.ForProject(rig.pool), map[string]ghrepo.Renames{"LEGION": {}}, false)
			if !attest && err != nil {
				t.Fatalf("the release-compatible legacy delivery was refused: %v", err)
			}
			if attest && (err == nil || !strings.Contains(err.Error(), waitRoot) || !strings.Contains(err.Error(), defaultTask) || !strings.Contains(err.Error(), headOne)) {
				t.Fatalf("the attesting delivery's rollback error = %v, want %s/%s at %s", err, waitRoot, defaultTask, headOne)
			}
			if got := rig.issue(waitRoot); got.Phase != phase.Verifying || got.ClosedOnChecksAt != nil || rig.statusWrites(waitRoot, "done") != 0 {
				t.Fatalf("preflight changed the verifying issue or wrote done: phase=%s checked_close=%t", got.Phase, got.ClosedOnChecksAt != nil)
			}
		})
	}
}
