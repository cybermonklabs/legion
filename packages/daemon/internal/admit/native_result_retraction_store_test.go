package admit

import (
	"context"
	"io"
	"log/slog"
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
		for _, result := range []string{"mistaken-reading", "independent-reading"} {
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
		retracted := intake.DispatchResultChanged{Key: root, Seq: 19, Check: check, ResultID: "mistaken-reading", Commit: head,
			RecordedAt: fixedNow.Add(3 * time.Minute), Retracted: true}
		if err := admission.engine.KeepClosedCheckFailure(ctx, tx, retracted); err != nil {
			return err
		}
		kept, err := records.Defects(ctx, tx, root)
		if err != nil {
			return err
		}
		if len(kept) != 2 || kept[0].Result != "mistaken-reading" || kept[0].Open() || kept[0].WithdrawnAt == nil ||
			!kept[0].WithdrawnAt.Equal(retracted.RecordedAt) || kept[1].Result != "independent-reading" || !kept[1].Open() {
			t.Fatalf("the exact retraction lost evidence or withdrew the other failure: %+v", kept)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
