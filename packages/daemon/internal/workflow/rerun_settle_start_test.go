package workflow

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// settleStartGuard is the core's door with each SettleStart checked before it goes through: one the
// engine raises for a place its task does not stand at must find a start the core owes or holds
// there (an open obligation of that task and place, core_live_obligations). checked names each it
// checked with the engine function that raised it, so a run that raised none reads as an empty
// check, not a pass; bad names each that found none.
type settleStartGuard struct {
	CoreEvents
	checked []string
	bad     []string
}

func (g *settleStartGuard) SettleStart(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace, entry int64, role string) error {
	var kind string
	var position int
	err := tx.QueryRow(ctx, `select t.running_kind, t.position from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
		where t.issue = $1 and t.task = $2`, issue, task).Scan(&kind, &position)
	if err != nil {
		return fmt.Errorf("read where task %s of %s stands: %w", task, issue, err)
	}
	if kind != string(place.Kind) || position != place.Position {
		// The source is the engine function that called settleStart, two frames up.
		source := "unknown"
		if pc, _, _, ok := runtime.Caller(2); ok {
			source = runtime.FuncForPC(pc).Name()
		}
		call := fmt.Sprintf("%s task %s at %s/%d (it stands at %s/%d), from %s", issue, task, place.Kind, place.Position, kind, position, source)
		g.checked = append(g.checked, call)
		var open int
		if err := tx.QueryRow(ctx, `select count(*) from core_live_obligations where core = $1 and issue = $2 and subject like $3`,
			workflowcore.Name, issue, fmt.Sprintf("%s/%s/%d/%%", issue, task, place.Position)).Scan(&open); err != nil {
			return fmt.Errorf("read the obligations of task %s of %s at %d: %w", task, issue, place.Position, err)
		}
		if open == 0 {
			g.bad = append(g.bad, call)
		}
	}
	return g.CoreEvents.SettleStart(ctx, tx, issue, key, task, place, entry, role)
}

// A settle before a start can end the runs at that place. Off the task's standing place,
// the settle must find a start the core owes or holds there, or the stale step could lose
// both its old run and its replacement.
func TestNoSettleStartOffItsTasksPlaceWithoutAStartThere(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := approvedAtItsMerge(t, key)
	guard := &settleStartGuard{CoreEvents: r.engine.coreEvents}
	r.engine.coreEvents = guard
	moveHeadAtMerge(t, r)
	if task := taskOf(t, r.pool, r.engine, key); len(task.Reruns) != 1 || task.Reruns[0] != 2 {
		t.Fatalf("after the head move task a has reruns %v, want the reviewer's one at step 2", task.Reruns)
	}
	t.Logf("SettleStart raised off its task's place: %v", guard.checked)
	if len(guard.checked) == 0 {
		t.Fatalf("no SettleStart was raised off its task's place, so the check saw nothing: the rerun's start should be one")
	}
	if len(guard.bad) != 0 {
		t.Fatalf("SettleStart raised off its task's place with no start owed or held there: %v", guard.bad)
	}
}

// moveHeadAtMerge delivers a non-forward head move for the approved pull request in approvedAtItsMerge:
// the synchronize, then Dispatch's answer that the move is no merge of main alone.
func moveHeadAtMerge(t *testing.T, r *retroRig) {
	t.Helper()
	r.at(time.Hour)
	mustTake(t, "the non-forward head move at the merge", r.apply("synchronize", intake.PullRequestSynchronized{
		Repo: "sjawhar/legion", Number: 42, Base: "main", Before: headOne, HeadSHA: headTwo, UpdatedAt: r.engine.Now(),
	}))
	answerCarry(t, r.pool, r.engine, "LEGION-208", false)
}
