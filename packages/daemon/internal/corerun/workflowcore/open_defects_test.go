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

// defectHead is the head of the pull request of the task whose defects the test records.
const defectHead = "0123456789abcdef0123456789abcdef01234567"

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
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: defectHead})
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
			Text: "A role reported this defect.", Role: "tester", Head: defectHead, ReportedAt: epoch})
		return err
	})
	if n := r.count(`select count(*) from defects where issue = $1 and kind = 'defect' and withdrawn_at is null and merged_at is null`, issueKey); n != 4 {
		t.Fatalf("open defects of %s = %d, want 4: the case proves nothing", issueKey, n)
	}
	if got, want := r.load(workflow.NewRestart(0)).OpenDefects, []workflow.Defect{open, carriedBefore}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the core loads the open defects %+v, want %+v", got, want)
	}
}
