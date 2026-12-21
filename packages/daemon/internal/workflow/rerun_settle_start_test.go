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

// No SettleStart is raised for a place its task does not stand at unless the workflow core owes or
// holds a start there (CHECK's S3OnMain item D, the copy's HandOffCarried site): the settle before a
// start ends the runs of that place that are over, so one raised for a stale step's place at the
// merge with nothing owed there would leave that rerun with no owe, no held start and no open run,
// the lost-rerun stall. The one start off its task's place is a rerun's, owed at the reviewer's
// place while the task stands at its merge; in Go its settle is startStep's, through the core's
// carrier (StartRerunStep, startWith: an owed start is no hand-off). The test drives that rerun (a
// dismissal at the merge) through the engine with every SettleStart checked, wants at least one
// raised off the task's place, each with its start owed, and logs each with the function that
// raised it. Its plant, s3-d-plant-startstep.patch, has startStep also settle the place before its
// own, where nothing is owed; s3-d-plant.patch, the same in giveStarts, stays green, since no hand-off
// starts the rerun.
func TestNoSettleStartOffItsTasksPlaceWithoutAStartThere(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := approvedAtItsMerge(t, key)
	guard := &settleStartGuard{CoreEvents: r.engine.coreEvents}
	r.engine.coreEvents = guard
	r.at(time.Hour)
	if result := r.apply("dismissal", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 999, State: "dismissed",
		Author: "a-person", SubmittedAt: r.engine.Now()}); result.Refusal != nil {
		t.Fatalf("the dismissal was refused: %+v", result.Refusal)
	}
	if task := taskOf(t, r.pool, r.engine, key); len(task.Reruns) != 1 {
		t.Fatalf("premise: task a after the dismissal has reruns %v, want the reviewer's one", task.Reruns)
	}
	t.Logf("SettleStart raised off its task's place: %v", guard.checked)
	if len(guard.checked) == 0 {
		t.Fatalf("no SettleStart was raised off its task's place, so the check saw nothing: the rerun's start should be one")
	}
	if len(guard.bad) != 0 {
		t.Fatalf("SettleStart raised off its task's place with no start owed or held there: %v", guard.bad)
	}
}
