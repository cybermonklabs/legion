package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The core's record_defect, a failure that names work already on main (R7), reaches the defects the
// issue's next change carries, through the write a role's report_defect makes: the defect of the
// issue at its generation, for the failed step's role at the head its report names, with the core's
// words, and the owning architect told. A second record_defect of the same failure key (workflow's
// failureKey: one failure of one work at its head on main) is that defect and writes nothing, though
// another role reported it in other words; one of another key is a second defect. The control
// applies the same step with no record_defect, and no defect is written.
func TestARecordedDefectReachesTheIssuesDefects(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	const why = "Step 3 (tester) of task default of LEGION-208 failed task default, whose work is already on main, so no return can take it back. Its report (record rec-test): tests fail"
	const key = "LEGION-208:7:default::" + head
	defect := workflow.Effect{Kind: workflow.EffectRecordDefect, Defect: workflow.Defect{Task: "default", Role: "tester", Head: head, Why: why,
		FailureKey: key}}
	defects := func(r *rig) int {
		return r.count(`select count(*) from defects where issue = $1 and kind = 'defect' and role = 'tester' and head = $2 and text = $3 and generation = 7
			and failure_key = $4`, issueKey, head, why, key)
	}
	t.Run("the carrier writes one defect for each failure key and tells the architect", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Testing, nil)
		r.carry("defect", nil, defect)
		if n := defects(r); n != 1 {
			t.Fatalf("defects of the tester at %s with the core's words and key = %d, want 1", head, n)
		}
		r.carry("defect-again", nil, workflow.Effect{Kind: workflow.EffectRecordDefect, Defect: workflow.Defect{Task: "default", Role: "reviewer",
			Head: head, Why: "Step 4 (reviewer) of task default of LEGION-208 failed task default, in other words", FailureKey: key}})
		if n := r.count(`select count(*) from defects where issue = $1`, issueKey); n != 1 {
			t.Fatalf("defects after a second fail of the same key = %d, want the one", n)
		}
		r.carry("defect-other", nil, workflow.Effect{Kind: workflow.EffectRecordDefect, Defect: workflow.Defect{Task: "default", Role: "tester",
			Head: head, Why: why, FailureKey: key + "-later"}})
		if n := r.count(`select count(*) from defects where issue = $1`, issueKey); n != 2 {
			t.Fatalf("defects after a fail of another key = %d, want two", n)
		}
		notices := payloads[record.Notice](r, "notice")
		if len(notices) != 2 || notices[0].Kind != "defect-reported" || notices[1].Kind != "defect-reported" {
			t.Fatalf("the notices are %+v, want one defect-reported notice to the architect for each defect", notices)
		}
	})
	t.Run("control: the same step with no record_defect writes no defect", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Testing, nil)
		r.carry("no-defect", nil)
		if n := defects(r); n != 0 {
			t.Fatalf("defects written with no record_defect = %d, want 0", n)
		}
	})
}

// A marker is valid only when the carrier persisted a defect for this report and run. A planted
// in-memory marker without the effect must not survive a reload; a later report supersedes the
// marker without removing the defect the next change still carries.
func TestRecordedFailureMarkerLoadsOnlyWithItsDefect(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	const key = "failure-report-one"
	const why = "the current run failed work on main"
	const failure = "LEGION-208:7:default::" + head

	setup := func(t *testing.T) (*rig, workflow.Run) {
		t.Helper()
		r := newRig(t, phase.Testing, nil)
		r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
		return r, runOf(t, r.load(workflow.Event{}), string(claim.RoleTester))
	}
	putReport := func(run workflow.Run, reportKey string, recorded bool) func(*workflow.State) {
		return func(s *workflow.State) {
			row := workflow.Row{Task: run.Task, Place: run.Place, Role: run.Role, Claim: run.Claim,
				Commit: head, Verdict: workflow.VerdictFail, Summary: why, Record: "rec-test",
				Report: `{"verdict":"fail"}`, Completed: 200, ReportKey: reportKey,
				MainFailureRecorded: recorded, MainFailureEntry: run.Entry}
			for i := range s.Rows {
				if s.Rows[i].Task == run.Task && s.Rows[i].Place == run.Place && s.Rows[i].Role == run.Role {
					s.Rows[i] = row
					return
				}
			}
			s.Rows = append(s.Rows, row)
		}
	}
	read := func(t *testing.T, r *rig, run workflow.Run) workflow.Row {
		t.Helper()
		for _, row := range r.load(workflow.Event{}).Rows {
			if row.Task == run.Task && row.Place == run.Place && row.Role == run.Role {
				return row
			}
		}
		t.Fatal("the reporting step's row was not loaded")
		return workflow.Row{}
	}

	t.Run("carrier links the source run and report to the stored defect", func(t *testing.T) {
		t.Parallel()
		r, run := setup(t)
		effect := workflow.Effect{Kind: workflow.EffectRecordDefect, Defect: workflow.Defect{
			Task: "default", Role: run.Role, Head: head, Why: why, SourceTask: run.Task,
			SourcePlace: run.Place, SourceEntry: run.Entry, SourceAttempt: 0, ReportKey: key, AllOnMain: true, FailureKey: failure,
		}}
		r.carry(key, putReport(run, key, true), effect)
		row := read(t, r, run)
		if !row.MainFailureRecorded || row.ReportKey != key || row.MainFailureEntry != run.Entry || row.MainFailureAttempt != 0 {
			t.Fatalf("loaded report marker = %+v; want defect-backed %q at entry %d, attempt 0", row, key, run.Entry)
		}
		if n := r.count(`select count(*) from defects where issue = $1 and text = $2`, issueKey, why); n != 1 {
			t.Fatalf("recorded defects = %d, want one", n)
		}

		r.carry("failure-report-two", putReport(run, "failure-report-two", false))
		row = read(t, r, run)
		if row.MainFailureRecorded {
			t.Fatalf("a later report inherited the prior report's marker: %+v", row)
		}
		if n := r.count(`select count(*) from defects where issue = $1 and text = $2`, issueKey, why); n != 1 {
			t.Fatalf("superseding the source report removed the defect: count %d, want 1", n)
		}
	})
	t.Run("planted marker without a defect does not load", func(t *testing.T) {
		t.Parallel()
		r, run := setup(t)
		r.carry(key, putReport(run, key, true))
		if row := read(t, r, run); row.MainFailureRecorded {
			t.Fatalf("loaded a marker without a defect: %+v", row)
		}
		if n := r.count(`select count(*) from defects where issue = $1`, issueKey); n != 0 {
			t.Fatalf("planted no-defect control unexpectedly recorded %d defects", n)
		}
	})
	t.Run("a mixed failure records a defect but not an all-main marker", func(t *testing.T) {
		t.Parallel()
		r, run := setup(t)
		effect := workflow.Effect{Kind: workflow.EffectRecordDefect, Defect: workflow.Defect{
			Task: "default", Role: run.Role, Head: head, Why: why, SourceTask: run.Task,
			SourcePlace: run.Place, SourceEntry: run.Entry, ReportKey: key, FailureKey: failure,
		}}
		r.carry(key, putReport(run, key, false), effect)
		if row := read(t, r, run); row.MainFailureRecorded {
			t.Fatalf("mixed failure loaded an all-main marker: %+v", row)
		}
		if n := r.count(`select count(*) from defects where issue = $1 and text = $2`, issueKey, why); n != 1 {
			t.Fatalf("mixed failure recorded %d defects, want one", n)
		}
	})
	// A failure recorded while its step had no run (a held claim's completion) loads with its no-run
	// mark while the step still has none; a run started at that step is not that failure's run, so
	// the mark no longer loads. The defect stays.
	t.Run("a no-run mark loads only while the step has no run", func(t *testing.T) {
		t.Parallel()
		_, run := setup(t)
		r := newRig(t, phase.Testing, nil)
		// The seed at testing opens the tester's run; a held claim's completion finds none.
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `delete from step_starts where issue = $1 and role = 'tester'`, issueKey)
			return err
		})
		if n := r.count(`select count(*) from step_starts where issue = $1 and role = 'tester'`, issueKey); n != 0 {
			t.Fatalf("tester runs before the report = %d, want none", n)
		}
		noRun := workflow.Run{Task: run.Task, Place: run.Place, Role: run.Role, Claim: run.Claim}
		mark := func(s *workflow.State) {
			putReport(noRun, key, true)(s)
			for i := range s.Rows {
				if s.Rows[i].Task == noRun.Task && s.Rows[i].Place == noRun.Place && s.Rows[i].Role == noRun.Role {
					s.Rows[i].MainFailureNoRun = true
				}
			}
		}
		effect := workflow.Effect{Kind: workflow.EffectRecordDefect, Defect: workflow.Defect{
			Task: "default", Role: run.Role, Head: head, Why: why, SourceTask: run.Task,
			SourcePlace: run.Place, ReportKey: key, AllOnMain: true, NoRun: true, FailureKey: failure,
		}}
		r.carry(key, mark, effect)
		if row := read(t, r, noRun); !row.MainFailureRecorded || !row.MainFailureNoRun || row.MainFailureEntry != 0 {
			t.Fatalf("loaded no-run mark = %+v; want recorded with no run at entry 0", row)
		}
		r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
		if row := read(t, r, noRun); row.MainFailureRecorded || row.MainFailureNoRun {
			t.Fatalf("the no-run mark loaded after a run started at its step: %+v", row)
		}
		if n := r.count(`select count(*) from defects where issue = $1 and text = $2`, issueKey, why); n != 1 {
			t.Fatalf("a started run removed the defect: count %d, want 1", n)
		}
	})
	// The defect of the failure's key may have been recorded first by another step's fail of the same
	// work, at another role or head: the tester's mark links to that defect, loads with it, and no
	// second defect is written.
	t.Run("a mark loads with the defect another role recorded for its failure key", func(t *testing.T) {
		t.Parallel()
		r, run := setup(t)
		const other = "1111111111111111111111111111111111111111"
		r.carry("reviewer-first", nil, workflow.Effect{Kind: workflow.EffectRecordDefect, Defect: workflow.Defect{
			Task: "default", Role: "reviewer", Head: other, Why: "the reviewer failed the same work first", FailureKey: failure}})
		r.carry(key, putReport(run, key, true), workflow.Effect{Kind: workflow.EffectRecordDefect, Defect: workflow.Defect{
			Task: "default", Role: run.Role, Head: head, Why: why, SourceTask: run.Task,
			SourcePlace: run.Place, SourceEntry: run.Entry, ReportKey: key, AllOnMain: true, FailureKey: failure,
		}})
		if row := read(t, r, run); !row.MainFailureRecorded || row.ReportKey != key {
			t.Fatalf("loaded report marker = %+v; want it backed by the reviewer's defect of the same key", row)
		}
		if n := r.count(`select count(*) from defects where issue = $1`, issueKey); n != 1 {
			t.Fatalf("defects after two fails of one failure key = %d, want one", n)
		}
	})
}
