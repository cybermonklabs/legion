package workflowcore_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// returnHead is the head of the last head_failed return the tests keep.
const returnHead = "89abcdef0123456789abcdef0123456789abcdef"

// A task's last head_failed return (design row 1 of INFRA-3570, the repeated settlement) is kept on
// its plan row: Save writes the core's Task.LastReturn (plan_tasks.last_return_head and
// last_return_failing, the failing checks in the order the core grew them) and Load reads it back, so a
// later settlement of that head finds the return already made; the zero return clears it. The control
// is a Load that reads no last return (load.go's read of record.LastReturnsOf), under which the first
// load holds none.
func TestATasksLastReturnIsSavedAndLoadedBack(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing, nil)
	kept := workflow.HeadReturn{Head: returnHead, Failing: []string{"unit", "build"}}
	r.carry("return", func(s *workflow.State) { s.Tasks[0].LastReturn = kept })
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and generation = 7 and task = 'default'
		and last_return_head = $2 and last_return_failing = $3`, issueKey, returnHead, kept.Failing); n != 1 {
		t.Fatalf("plan rows of task default holding the return at %s failing %v = %d, want 1", returnHead, kept.Failing, n)
	}
	if got := coreTaskOf(t, r.load(workflow.NewRestart(0)), "default").LastReturn; !reflect.DeepEqual(got, kept) {
		t.Fatalf("task default loads back with the last return %+v, want %+v", got, kept)
	}
	r.carry("cleared", func(s *workflow.State) { s.Tasks[0].LastReturn = workflow.HeadReturn{} })
	if got := coreTaskOf(t, r.load(workflow.NewRestart(0)), "default").LastReturn; got.Head != "" || len(got.Failing) != 0 {
		t.Fatalf("task default loads back with the last return %+v after the core cleared it, want none", got)
	}
}

// Each defect the core's record_defect recorded whose next change has not started loads as the core's
// OpenDefects (LEGION, 22:33Z), oldest first: its Task, its place on the task's line and its words, so
// a failure that would record it again records nothing new. A defect the issue's own generation
// carries (record.CarriedNow: its next change, or a return of the generation, took it) does not load,
// nor does one a withdrawal ended, nor one a role reported, which names no task's step. A defect an
// earlier generation carried and did not merge loads: its next change has not started again. The
// control is a Load that reads no open defect, under which no defect loads.
func TestTheDefectsTheCoreRecordedLoadUntilTheirNextChangeStarts(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: cancelHead})
	open := workflow.Defect{Task: "default", Place: 3, Why: "the tester's step of task default failed: open."}
	carriedNow := workflow.Defect{Task: "default", Place: 4, Why: "the reviewer's step of task default failed: carried by generation 7."}
	withdrawn := workflow.Defect{Task: "default", Place: 3, Why: "the tester's step of task default failed: withdrawn."}
	carriedBefore := workflow.Defect{Task: "default", Place: 6, Why: "the retro of task default failed: carried by generation 6, never merged."}
	for i, d := range []workflow.Defect{open, carriedNow, withdrawn, carriedBefore} {
		r.carry(fmt.Sprintf("defect-%d", i), nil, workflow.Effect{Kind: workflow.EffectRecordDefect, Defect: d})
	}
	idOf := func(d workflow.Defect) int64 {
		t.Helper()
		var id int64
		if err := r.pool.QueryRow(t.Context(), `select id from defects where issue = $1 and text = $2`, issueKey, d.Why).Scan(&id); err != nil {
			t.Fatalf("read the defect %q: %v", d.Why, err)
		}
		return id
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.CarryDefects(ctx, tx, issueKey, 7, []int64{idOf(carriedNow)}); err != nil {
			return err
		}
		if err := records.CarryDefects(ctx, tx, issueKey, 6, []int64{idOf(carriedBefore)}); err != nil {
			return err
		}
		if _, err := records.WithdrawDefect(ctx, tx, issueKey, idOf(withdrawn), "no defect", epoch); err != nil {
			return err
		}
		_, err := records.PutDefect(ctx, tx, record.Defect{Issue: issueKey, Generation: 7, Kind: record.DefectKindDefect,
			Text: "A role reported this defect.", Role: "tester", Head: cancelHead, ReportedAt: epoch})
		return err
	})
	if n := r.count(`select count(*) from defects where issue = $1 and kind = 'defect' and withdrawn_at is null and merged_at is null`, issueKey); n != 4 {
		t.Fatalf("open defects of %s = %d, want 4: the case proves nothing", issueKey, n)
	}
	if got, want := r.load(workflow.NewRestart(0)).OpenDefects, []workflow.Defect{open, carriedBefore}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the core loads the open defects %+v, want %+v", got, want)
	}
}

// record_defect is recorded once while its next change has not started (LEGION, 22:33Z), end to end:
// the record keeps the defect's task and place, Load gives it back as the core's OpenDefects, and the
// core makes no second record_defect of the same Task, Place and Why. Task default implements nothing
// here (its implementer's step is typed as a test) and reads no task, so head_failed{merge} at its head
// records the defect and cancels the task; its row stands as it stood until the cancellation commits
// (cancelTask), so the same failure applied again reaches the core's cancel arm again. One defect row
// holds, and the second apply carries no record_defect. Its controls: a Load that reads no open defect
// (the second apply carries record_defect again), and that Load with Engine.RecordDefect's match of an
// open defect's words dropped too (two rows).
func TestTheSameDefectTwiceRecordsOneRow(t *testing.T) {
	t.Parallel()
	r := cancelRig(t)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_steps set type = 'testing' where issue = $1 and generation = 7 and task = 'default' and role = 'implementer'`, issueKey)
		return err
	})
	failed := workflow.NewHeadFailed(0, workflow.HeadFailed{Task: "default", Head: cancelHead, Kind: workflow.HeadFailedMerge})
	defectsOf := func(effects []workflow.Effect) []workflow.Defect {
		var found []workflow.Defect
		for _, f := range effects {
			if f.Kind == workflow.EffectRecordDefect {
				found = append(found, f.Defect)
			}
		}
		return found
	}
	first := defectsOf(workflowEffects(r.apply("head_failed:1", failed).Effects))
	if len(first) != 1 || first[0].Task != "default" || first[0].Place != 3 {
		t.Fatalf("the first head_failed records %+v, want one defect of task default at its tester's place, 3", first)
	}
	second := defectsOf(workflowEffects(r.apply("head_failed:2", failed).Effects))
	if n := r.count(`select count(*) from defects where issue = $1 and kind = 'defect' and text = $2`, issueKey, first[0].Why); n != 1 {
		t.Errorf("defects of %s with the core's words = %d, want 1", issueKey, n)
	}
	if len(second) != 0 {
		t.Errorf("the same head_failed again records %+v, want nothing: the defect is open", second)
	}
}
