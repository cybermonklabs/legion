package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The workflow core's loader reads, task by task, whose merger completion is owed (INFRA-3570's R12
// and R22; CHECK's note for the several merges, section 3): a and b each merge by themselves and are
// done at their merges; a's merger was started on its merge (a run given its task there, no
// completed row), and b's merge was taken with no merger started. The core's state owes a's
// completion alone, while the issue's mark, which the loader no longer reads for a plan, says none.
//
// The fault is the loader of the release before, which read MergerOwed from the issue's one mark
// (record.Issue.MergerCompletionOwed): one value for the issue, false here, so a's merger's later
// completion would be refused.
func TestTheLoaderReadsEachTasksMergerCompletionOwed(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Merging)
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: merge, merges: true},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskDone, place: merge, merges: true})
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceMerge},
		agentClaim(t, root.Key, "merger"), record.RunEntry{Entry: 1, Task: "merge a", Given: "merge a"}, stepClock, true)
	if issueOf(t, pool, engine, root.Key).MergerCompletionOwed {
		t.Fatalf("%s's mark says a merger's completion is owed: this case proves nothing", root.Key)
	}
	var owed []string
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		s, err := workflowcore.New(adapterStore(engine), engine).Load(ctx, tx, issue.Key, coreflow.NewSettle(0), corerun.Kept[coreflow.Effect]{})
		owed = s.MergerOwed
		return err
	})
	if !slices.Equal(owed, []string{"a"}) {
		t.Fatalf("the core's state owes the merger completions of %q, want a's alone: b's merge started no merger", owed)
	}
}
