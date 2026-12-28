package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The released writer (v34.1.0, 6ca8f1c4) ends a step run in its own table with only `run = 'ended'` and
// `end_commit`; the run's record keeps its start keys. The step's result, report and session go to Dispatch in a
// `step_record` outbox row, which the outbox deletes once Dispatch has it, and the handoff stays in `phases`. The
// import must settle that run, or Dispatch takes the ended step for current work.
func TestTaskWorkflowImportSettlesARunThePredecessorEndedInItsOwnShape(t *testing.T) {
	t.Parallel()
	t.Run("the predecessor's shape: result delivered to Dispatch, handoff in phases", func(t *testing.T) {
		importPredecessorEndedRun(t, predecessorEnd{handoffCommit: predecessorEndHead, settled: true})
	})
	t.Run("control: the run's record carries its result", func(t *testing.T) {
		importPredecessorEndedRun(t, predecessorEnd{recordResult: true, handoffCommit: predecessorEndHead, settled: true})
	})
	t.Run("control: no handoff names the run, so it stays unsettled", func(t *testing.T) {
		importPredecessorEndedRun(t, predecessorEnd{})
	})
	t.Run("control: the handoff is of another head, so it stays unsettled", func(t *testing.T) {
		importPredecessorEndedRun(t, predecessorEnd{handoffCommit: "9f1c2b3a4d5e6f708192a3b4c5d6e7f8091a2b3c"})
	})
	t.Run("a tester's failure, sent back to the implementation's step", func(t *testing.T) {
		importPredecessorEndedRun(t, predecessorEnd{handoffCommit: predecessorEndHead, settled: true, testerFailed: true})
	})
}

const predecessorEndHead = "2525d2338fdba5bb01cae0501669bdbd4de124f9"

type predecessorEnd struct {
	recordResult  bool
	handoffCommit string
	settled       bool
	testerFailed  bool
}

func importPredecessorEndedRun(t *testing.T, shape predecessorEnd) {
	t.Helper()
	ctx := t.Context()
	st, err := testpg.OpenStore(ctx, testpg.Clone(t, "legion_predecessor_end"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	const issue = "LEGION-311"
	const implementer, tester = "legion-legion-legion-311-implementer", "legion-legion-legion-311-tester"
	const session, testerSession = "c686f429d9450b0d", "e805141d74183bcc"
	const handoff, testerHandoff = "33d2f0a6-9e0d-46fa-8266-36f24a54796b", "4cda2edb-7c1e-4f0a-9b52-6d1e2f3a4b5c"
	const head = predecessorEndHead
	if _, err := st.Pool().Exec(ctx, `insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq)
		values ($1,$1,'LEGION','Change the widget','testing',1,'in_progress','A',1)`, issue); err != nil {
		t.Fatal(err)
	}
	back, err := migrations.WayBack(migrations.RetainedTaskHistory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, back); err != nil {
		t.Fatal(err)
	}
	started := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	place, role, claimToken, claimSession, report, verdict, completed := 1, "implementer", implementer, session, handoff, "", started.Add(9*time.Minute)
	if shape.testerFailed {
		place, role, claimToken, claimSession, report, verdict, completed = 2, "tester", tester, testerSession, testerHandoff, "fail", started.Add(19*time.Minute)
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: issue, Generation: 1, Source: record.PlanSourceDefault, GivenAt: started}
		task := record.PlanTask{Issue: issue, Generation: 1, Task: "default", State: record.TaskRunning,
			Branch: "legion/LEGION-311", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, BlockText: "Change the widget."}
		implement := record.PlanStep{Issue: issue, Generation: 1, Task: task.Task, Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"}
		test := record.PlanStep{Issue: issue, Generation: 1, Task: task.Task, Position: 2, Role: "tester", Type: "testing", Agent: "tester"}
		if err := putLegacyPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{implement, test}); err != nil {
			return err
		}
		if err := putLegacyStepRun(ctx, tx, version, task.Branch, legacyStepRun{Step: implement, Claim: implementer,
			Entry: record.RunEntry{Entry: 1}, StartedAt: started, Starts: 1, Mark: record.RunEnded,
			PullRequest: &record.RunPullRequest{Repo: "acme/widgets", Number: 1}, EndCommit: head}); err != nil {
			return err
		}
		testRun := legacyStepRun{Step: test, Claim: tester, Entry: record.RunEntry{Entry: 2}, StartedAt: started.Add(10 * time.Minute),
			Starts: 1, Mark: record.RunOpen, PullRequest: &record.RunPullRequest{Repo: "acme/widgets", Number: 1}, StartCommit: head}
		if shape.testerFailed {
			testRun.Mark, testRun.EndCommit = record.RunEnded, head
		}
		if err := putLegacyStepRun(ctx, tx, version, task.Branch, testRun); err != nil {
			return err
		}
		for _, c := range []struct {
			token, role, session, state string
			entry                       int
		}{{implementer, "implementer", session, "idle", 1}, {tester, "tester", testerSession, "working", 2}} {
			if _, err := tx.Exec(ctx, `insert into claims (token,project,tree,issue,role,generation,session,session_file,state,
				launch_failures,prompt_failures,prompt_retires,uncertain_streak,serving_generation,served_entry,given_entry)
				values ($1,'legion',$2,$2,$3,1,$4,'',$5,0,0,0,0,1,$6,$6)`, c.token, issue, c.role, c.session, c.state, c.entry); err != nil {
				return err
			}
		}
		if shape.handoffCommit == "" {
			return nil
		}
		_, err := tx.Exec(ctx, `insert into phases (issue, role, claim, entry, step_task, step_place, verdict, handoff_commit,
			handoff_record, handoff_version, handoff_report, handoff_session, summary, completed_at)
			values ($1,$2,$3,0,'default',$4,$5,$6,$7,1,$8,$9,'The step is done.',$10)`,
			issue, role, claimToken, place, verdict, shape.handoffCommit, report,
			`{"summary":"The step is done.","head":"`+shape.handoffCommit+`"}`, claimSession, completed)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := st.Pool().QueryRow(ctx, `select record->>'id' from step_starts where issue = $1 and place = $2 and run = 'ended'
		and not record ? 'result'`, issue, place).Scan(&id); err != nil || id == "" {
		t.Fatalf("read the ended step's ID: %q, %v", id, err)
	}
	if shape.recordResult {
		if _, err := st.Pool().Exec(ctx, `update step_starts set record = record || jsonb_build_object('result','passed',
			'session',$2::text,'report',$3::text,'ended_at',$4::timestamptz,'endCommit',$5::text) where issue = $1 and place = 1`,
			issue, session, handoff, completed, head); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	stage, err := store.ReadTaskWorkflowImport(ctx, st.Pool(), issue)
	if err != nil || stage.ID == "" || stage.Imported {
		t.Fatalf("read the captured import: %+v, %v", stage, err)
	}
	var source legacyTaskWorkflow
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		t.Fatal(err)
	}
	bindings, err := store.ReadLegacyTaskBindings(ctx, st.Pool(), issue)
	if err != nil {
		t.Fatal(err)
	}
	team, err := store.ReserveImportedTaskTeam(ctx, st.Pool(), issue)
	if err != nil {
		t.Fatal(err)
	}
	input, err := convertTaskWorkflow(issue, stage, team, source, bindings)
	if err != nil {
		t.Fatalf("convert the captured issue: %v", err)
	}
	for _, attempt := range input.Attempts {
		if attempt.ID != id {
			continue
		}
		if !shape.settled {
			if attempt.Report != nil {
				t.Fatalf("an ended run no handoff of its own end names was settled: %+v", attempt.Report)
			}
			return
		}
		want := "pass"
		if shape.testerFailed {
			want = "fail"
		}
		if attempt.Report == nil || attempt.Report.Facts.Verdict != want || attempt.Report.Facts.Commit != head ||
			attempt.Report.HandoffID != report || attempt.Report.Session != claimSession || len(attempt.Launches) == 0 {
			t.Fatalf("the %s step the released writer ended reaches Dispatch unsettled or misread: current %t, launches %d, report %+v; want verdict %s at %s, handoff %s, session %s",
				role, attempt.Current, len(attempt.Launches), attempt.Report, want, head, report, claimSession)
		}
		if shape.testerFailed && (attempt.Report.Facts.ReturnTo == nil || *attempt.Report.Facts.ReturnTo != 1) {
			t.Fatalf("the tester's failure returns to %v, want the implementation's step 1", attempt.Report.Facts.ReturnTo)
		}
		return
	}
	t.Fatalf("the import lost the ended step %s: %+v", id, input.Attempts)
}
