package daemon

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func openTreeIssue(key, tree string, at phase.Phase, rank string) record.Issue {
	return record.Issue{Key: key, Tree: tree, Project: "CAPTURE", Title: key, Phase: at, Generation: 1,
		Status: "in_progress", Rank: rank, HandedOver: key == tree, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", LastDispatchSeq: catchUpHandout}
}

func openSpecGate(root string, version int) record.DesignGate {
	return record.DesignGate{Issue: root, Step: record.DesignStepSpec, ArtifactID: "artifact-" + root,
		LatestVersion: version, ApprovedVersion: &version}
}

func TestTheBootsCatchUpHoldsEveryRootItsOwnStepListOpens(t *testing.T) {
	t.Parallel()
	pool, w := catchUpRig(t, &awaitingDispatch{}, 2)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		for _, issue := range []record.Issue{
			openTreeIssue("CAPTURE-200", "CAPTURE-200", phase.Admitted, "A"),
			openTreeIssue("CAPTURE-400", "CAPTURE-400", phase.Admitted, "C"),
		} {
			if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
				return err
			}
		}
		for _, root := range []string{"CAPTURE-200"} {
			if err := records.PutGate(ctx, tx, openSpecGate(root, 4)); err != nil {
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
	want := []string{"CAPTURE-200"}
	if !reflect.DeepEqual(held, want) {
		t.Fatalf("the boot holds %v, want %v: the root its own list leaves at admitted with an open gate — and not the root that never ran",
			held, want)
	}
}
