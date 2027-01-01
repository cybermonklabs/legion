package admit

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

// TestNativeRetractionWithdrawsOnlyTheExactRetainedCheckDefect withdraws two of three failures of one check: one by its result and its
// commit, and one by its result alone, as Dispatch gives the withdrawal to a reader who may not see the issue that recorded it.
// Controls: another result's id, or another commit, withdraws nothing.
func TestNativeRetractionWithdrawsOnlyTheExactRetainedCheckDefect(t *testing.T) {
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const root, check, head = "LEGION-RETRACT", "document", "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
	putIssue(t, pool, record.Issue{
		Key: root, Tree: root, Project: testProject, Title: "retraction", Rank: "A", HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Done,
		Generation: 3, Status: "done", DispatchStatus: "done", LastDispatchSeq: 15, ClosedOnChecksAt: new(fixedNow),
	})
	records := record.NewStore()
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		for _, result := range []string{"mistaken-reading", "unseen-reading", "independent-reading"} {
			id, err := records.PutDefect(ctx, tx, record.Defect{
				Issue: root, Generation: 3, Kind: record.DefectKindCheck, Text: "Failed result " + result,
				Check: check, Result: result, Head: head, ReportedAt: fixedNow.Add(time.Minute),
			})
			if err != nil {
				return err
			}
			if changed, err := records.WithdrawDefect(ctx, tx, root, id, "Arbitrary withdrawal", fixedNow.Add(2*time.Minute)); err != nil || changed {
				t.Fatalf("ordinary withdrawal changed a check defect: changed=%t, err=%v", changed, err)
			}
		}
		at := fixedNow.Add(3 * time.Minute)
		for _, retraction := range []struct {
			result, commit string
			open           []string
		}{
			{"another-reading", "", []string{"mistaken-reading", "unseen-reading", "independent-reading"}},
			{"unseen-reading", "0db27b98c1f2a3d4e5f60718293a4b5c6d7e8f90", []string{"mistaken-reading", "unseen-reading", "independent-reading"}},
			{"mistaken-reading", head, []string{"unseen-reading", "independent-reading"}},
			{"unseen-reading", "", []string{"independent-reading"}},
		} {
			if err := admission.engine.KeepClosedCheckFailure(ctx, tx, intake.DispatchResultChanged{
				Key: root, Seq: 19, Check: check, ResultID: retraction.result, Commit: retraction.commit, RecordedAt: at, Retracted: true,
			}); err != nil {
				return err
			}
			kept, err := records.Defects(ctx, tx, root)
			if err != nil {
				return err
			}
			var open []string
			for _, defect := range kept {
				if defect.Open() {
					open = append(open, defect.Result)
				} else if defect.WithdrawnAt == nil || !defect.WithdrawnAt.Equal(at) {
					t.Errorf("%s was withdrawn at %v, want %s", defect.Result, defect.WithdrawnAt, at)
				}
			}
			if len(kept) != 3 || !slices.Equal(open, retraction.open) {
				t.Errorf("the withdrawal of %s at commit %q leaves %v of %d failures open, want %v of 3", retraction.result, retraction.commit, open, len(kept), retraction.open)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
