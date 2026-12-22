package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A next change's carry names no task: a reported defect that a return of generation 2 carried for
// task a, a generation that never merged, is carried by the next change after the merge of
// generation 3, and the first start of that change's task a names it once, in the change's list of
// its reasons, and not a second time as a defect a return of a carries.
func TestANextChangeNamesADefectAnEarlierReturnCarriedOnce(t *testing.T) {
	t.Parallel()
	const text, checkID = "carried-defect-marker: the widget's retry never stops", "c-after"
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	var id int64
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		id, err = record.NewStore().PutDefect(t.Context(), tx, record.Defect{Issue: waitRoot, Generation: waitGeneration - 1, Kind: record.DefectKindDefect,
			Text: text, Role: claim.RoleImplementer, Head: headOne, ReportedAt: rig.now, CarriedBy: waitGeneration - 1, CarriedTask: "a"})
		return err
	})
	rig.read(waitRoot, answerOf(waitRoot, nil, failing(checkID, waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	if rows := rig.defectRows(waitRoot); len(rows) != 2 || rows[0].id != id || rows[0].carriedBy != changeGeneration {
		t.Fatalf("the reasons of the change = %+v, want defect %d carried by generation %d beside the check's reason", rows, id, changeGeneration)
	}
	seedTasks(t, rig.pool, waitRoot, changeGeneration,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting})

	firstStep(t, rig.pool, rig.engine, waitRoot)

	starts := startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a")
	if len(starts) != 1 || starts[0].Generation != changeGeneration {
		t.Fatalf("a's implementer starts at the change's first step = %+v, want one at generation %d", starts, changeGeneration)
	}
	var task string
	if err := rig.pool.QueryRow(t.Context(), `select carried_task from defects where id = $1`, id).Scan(&task); err != nil || task != "" {
		t.Fatalf("defect %d's carried task once the change carries it = %q, %v; want none, since a change's carry names no task", id, task, err)
	}
	named := fmt.Sprintf("- %d (defect) %s", id, text)
	if got := strings.Count(starts[0].Task, named); got != 1 {
		t.Fatalf("a's first start of the change names defect %d's reason line %d times, want once: %q", id, got, starts[0].Task)
	}
	lines := strings.Split(starts[0].Task, "\n")
	at := slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, named) })
	var beside []string
	if at > 0 {
		beside = append(beside, lines[at-1])
	}
	if at+1 < len(lines) {
		beside = append(beside, lines[at+1])
	}
	if !slices.ContainsFunc(beside, func(line string) bool { return strings.Contains(line, checkID) }) {
		t.Fatalf("a's first start of the change names defect %d's reason line beside %q, not beside the reason of check %s: %q",
			id, beside, checkID, starts[0].Task)
	}
}
