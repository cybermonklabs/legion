package daemon

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func openTreeIssue(key, tree string, at phase.Phase, rank string) record.Issue {
	return record.Issue{Key: key, Tree: tree, Project: "CAPTURE", Title: key, Phase: at, Generation: 1,
		Status: "in_progress", Rank: rank, HandedOver: key == tree, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", LastDispatchSeq: catchUpHandout}
}

func TestTheBootsCatchUpHoldsEveryAdmittedRootWithOrWithoutASlot(t *testing.T) {
	t.Parallel()
	pool, w := catchUpRig(t, &awaitingDispatch{}, 2)
	lingering := openTreeIssue("CAPTURE-600", "CAPTURE-600", phase.Admitted, "E")
	until := catchUpClock().Add(time.Hour)
	lingering.LingerUntil = &until
	child := openTreeIssue("CAPTURE-201", "CAPTURE-200", phase.Admitted, "B")
	child.Parent = new("CAPTURE-200")
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		for _, issue := range []record.Issue{
			openTreeIssue("CAPTURE-200", "CAPTURE-200", phase.Admitted, "A"),
			openTreeIssue("CAPTURE-400", "CAPTURE-400", phase.Admitted, "C"),
			child,
			lingering,
		} {
			if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
				return err
			}
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: "CAPTURE-200", Index: 0, AdmittedAt: catchUpClock()})
	})

	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.holdForCatchUp(context.Background(), tx)
	}); err != nil {
		t.Fatalf("hold the roots to catch up: %v", err)
	}

	held := w.admission.CatchUpHeld()
	slices.Sort(held)
	want := []string{"CAPTURE-200", "CAPTURE-400"}
	if !reflect.DeepEqual(held, want) {
		t.Fatalf("the boot holds %v, want %v: each admitted root, the one with a slot and the one without — "+
			"and neither the child of a root nor the lingering root", held, want)
	}
}
