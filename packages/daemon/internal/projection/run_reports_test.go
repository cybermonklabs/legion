package projection

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

const (
	reportedRoot, reportedChild = "LEGION-810", "LEGION-811"
	endedRunReport              = "The report of a run that ended."
)

type stateRead func(tx pgx.Tx) (api.State, error)

func storeOfReportedRuns(t *testing.T) (*store.Store, map[string]stateRead) {
	t.Helper()
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_projection_test")
	records := record.NewStore()
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	second := func(key string, role claim.Role) claim.Token {
		token, err := claim.AgentToken("legion", key, claim.Agent(string(role)+"-2"))
		mustTaskWrite(t, err)
		return token
	}
	line := []claim.Role{claim.RoleImplementer, claim.RoleReviewer}
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		starts := 0
		start := func(key string, generation uint64, task string, position int, token claim.Token, entry int64) record.Run {
			starts++
			return startStepRun(t, tx, records, key, generation, task, position, token, entry, now.Add(time.Duration(starts)*time.Minute))
		}
		ran := func(key string, generation uint64, task string, position int, token claim.Token, entry int64) {
			_, _, err := records.EndRun(ctx, tx, start(key, generation, task, position, token, entry).Ref, "")
			mustTaskWrite(t, err)
		}
		decide := func(key, task string, position int, token claim.Token, state, head string) {
			mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: token, StepTask: task,
				StepPlace: position, Decision: &record.ReviewDecision{State: state, Body: "Reviewed.", Head: head}}))
		}
		open := func(key, branch string, number int, head string) {
			pr := openTaskPullRequest(key, branch, "main", number, head, record.MergeStateBlocked)
			pr.Generation = 2
			mustTaskWrite(t, records.PutPullRequest(ctx, tx, pr))
		}
		for key, task := range map[string]string{reportedRoot: "a", reportedChild: plan.DefaultTask} {
			first := taskIssue(key, reportedRoot, 1)
			mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, first))
			putTaskPlan(t, tx, records, first, now, line, record.PlanTask{Task: task, Merges: true, State: record.TaskRunning, Place: stepAt(2)})
			ran(key, 1, task, 1, realToken(key, claim.RoleImplementer), 1)
			ran(key, 1, task, 2, realToken(key, claim.RoleReviewer), 1)
			for position, role := range line {
				mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, Claim: realToken(key, role), StepTask: task, StepPlace: position + 1}))
			}
			if _, err := records.ClearGeneration(ctx, tx, first, noForget); err != nil {
				return err
			}
		}

		root := taskIssue(reportedRoot, reportedRoot, 2)
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, root))
		putTaskPlan(t, tx, records, root, now, line,
			record.PlanTask{Task: "a", Needs: []string{"b"}, Merges: true, State: record.TaskRunning, Place: stepAt(2), Counts: record.ReturnCounts{Pass: 2}},
			record.PlanTask{Task: "b", State: record.TaskDone, Place: stepAt(2), Counts: record.ReturnCounts{Pass: 5}})
		for number, task := range map[int]string{41: "a", 42: "b"} {
			branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, reportedRoot, 2, task))
			mustTaskWrite(t, err)
			open(reportedRoot, branch, number, "head-"+task)
		}
		ran(reportedRoot, 2, "a", 1, realToken(reportedRoot, claim.RoleImplementer), 2)
		ran(reportedRoot, 2, "a", 2, realToken(reportedRoot, claim.RoleReviewer), 2)
		ran(reportedRoot, 2, "a", 1, realToken(reportedRoot, claim.RoleImplementer), 3)
		ran(reportedRoot, 2, "b", 1, second(reportedRoot, claim.RoleImplementer), 4)
		ran(reportedRoot, 2, "b", 2, second(reportedRoot, claim.RoleReviewer), 3)
		start(reportedRoot, 2, "a", 2, realToken(reportedRoot, claim.RoleReviewer), 4)
		decide(reportedRoot, "a", 2, realToken(reportedRoot, claim.RoleReviewer), "changes_requested", "head-a")
		decide(reportedRoot, "b", 2, second(reportedRoot, claim.RoleReviewer), "approved", "head-b")
		for task, token := range map[string]claim.Token{"a": realToken(reportedRoot, claim.RoleImplementer), "b": second(reportedRoot, claim.RoleImplementer)} {
			mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: reportedRoot, Role: claim.RoleImplementer, Claim: token, StepTask: task,
				StepPlace: 1, HandoffRecord: "implement-" + task, HandoffVersion: 1}))
		}
		if _, err := recordtest.SeedAt(ctx, tx, records, root, phase.Reviewing); err != nil {
			return err
		}

		child := taskIssue(reportedChild, reportedRoot, 2)
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, child))
		open(reportedChild, claim.IssueBranch(reportedChild), 43, "head-child")
		decide(reportedChild, "", 0, realToken(reportedChild, claim.RoleReviewer), "approved", "head-child")
		if _, err := recordtest.SeedAt(ctx, tx, records, child, phase.Admitted); err != nil {
			return err
		}

		_, err := tx.Exec(ctx, `update step_starts set entry_task = said.report, given_task = said.report,
			record = jsonb_set(record, '{report}', to_jsonb(said.report))
			from (values (true, $1::text), (false, $2::text)) said(ended, report) where said.ended = (run = 'ended')`,
			endedRunReport+strings.Repeat(" It names what the step did.", 600), strings.Repeat("The task of a run still open. ", 600))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var claims []supervise.Claim
	for _, key := range []string{reportedRoot, reportedChild} {
		for _, role := range line {
			for _, token := range []claim.Token{realToken(key, role), second(key, role)} {
				claims = append(claims, supervise.Claim{Token: token, Issue: key, Tree: reportedRoot, Role: role, State: supervise.StateIdle, Session: "ses_" + string(token)})
			}
		}
	}
	return st, map[string]stateRead{
		"Project": func(tx pgx.Tx) (api.State, error) {
			return Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Claims: claims, Now: now.Add(time.Hour)})
		},
		"Observe": func(tx pgx.Tx) (api.State, error) {
			return Observe(ctx, ObservedInputs{Tx: tx, Store: records, Project: "LEGION", Claims: claims, Now: now.Add(time.Hour)})
		},
	}
}

type reportWatchingTx struct {
	pgx.Tx
	answered []string
}

func (tx *reportWatchingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := tx.Tx.Query(ctx, sql, args...)
	return &reportWatchingRows{Rows: rows, sql: sql, tx: tx}, err
}

type reportWatchingRows struct {
	pgx.Rows
	sql string
	tx  *reportWatchingTx
}

func (r *reportWatchingRows) Next() bool {
	if !r.Rows.Next() {
		return false
	}
	if !slices.Contains(r.tx.answered, r.sql) && slices.ContainsFunc(r.RawValues(), func(value []byte) bool {
		return bytes.Contains(value, []byte(endedRunReport))
	}) {
		r.tx.answered = append(r.tx.answered, r.sql)
	}
	return true
}

func TestTheStateReadsNoReportOfARunThatEnded(t *testing.T) {
	t.Parallel()
	st, reads := storeOfReportedRuns(t)
	if err := store.Transact(t.Context(), st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		control := &reportWatchingTx{Tx: tx}
		if _, err := record.NewStore().EntryRuns(t.Context(), control, []string{reportedRoot, reportedChild}); err != nil {
			return err
		}
		if len(control.answered) != 1 {
			t.Fatalf("the watch saw the report in the rows of %q, want in EntryRuns' one statement: it cannot see a report that is read", control.answered)
		}
		for name, read := range reads {
			watched := &reportWatchingTx{Tx: tx}
			if _, err := read(watched); err != nil {
				return err
			}
			if len(watched.answered) != 0 {
				t.Errorf("%s reads the report of a run that ended, by the statements %q, want by none: the state serves no report", name, watched.answered)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func projectedRuns(runs []record.Run) []record.ProjectedRun {
	projected := make([]record.ProjectedRun, len(runs))
	for i, run := range runs {
		projected[i] = record.ProjectedRun{Ref: run.Ref, Claim: run.Claim, Role: run.Role, Entry: run.Entry.Entry}
	}
	return projected
}

func TestTheStateShowsTheRunsThatEntryRunsAnswers(t *testing.T) {
	t.Parallel()
	st, reads := storeOfReportedRuns(t)
	records := record.NewStore()
	if err := store.Transact(t.Context(), st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		keys := []string{reportedRoot, reportedChild}
		rows, err := records.ProjectionEntryRuns(t.Context(), tx, keys)
		if err != nil {
			return err
		}
		runs, err := records.EntryRuns(t.Context(), tx, keys)
		if err != nil {
			return err
		}
		if want := projectedRuns(runs); !reflect.DeepEqual(rows, want) {
			t.Errorf("the state's own read answers the runs\n%+v\nwant EntryRuns' runs in its order\n%+v", rows, want)
		}
		var entries []string
		for _, run := range rows {
			entries = append(entries, fmt.Sprintf("%s's %s at %s/%d: generation %d, start %d, entry %d, %s", run.Ref.Issue(), run.Role, run.Ref.Task(),
				run.Ref.Position(), run.Ref.Generation(), run.Ref.Starts(), run.Entry, run.Claim))
		}
		if want := []string{
			"LEGION-810's implementer at a/1: generation 2, start 3, entry 3, legion-legion-legion-810-implementer",
			"LEGION-810's implementer at b/1: generation 2, start 1, entry 4, legion-legion-legion-810-implementer-2",
			"LEGION-810's reviewer at a/2: generation 2, start 3, entry 4, legion-legion-legion-810-reviewer",
			"LEGION-810's reviewer at b/2: generation 2, start 1, entry 3, legion-legion-legion-810-reviewer-2",
			"LEGION-811's implementer at default/1: generation 1, start 1, entry 1, legion-legion-legion-811-implementer",
			"LEGION-811's reviewer at default/2: generation 1, start 1, entry 1, legion-legion-legion-811-reviewer",
		}; !slices.Equal(entries, want) {
			t.Errorf("the state's own read answers\n%s\nwant\n%s", strings.Join(entries, "\n"), strings.Join(want, "\n"))
		}
		states := make(map[string]api.State, len(reads))
		for name, read := range reads {
			state, err := read(tx)
			if err != nil {
				return err
			}
			states[name] = state
			if session := state.Issues[reportedRoot].Workers[claim.RoleImplementer].Claim.Session; session != "ses_legion-legion-legion-810-implementer-2" {
				t.Errorf("%s shows %s the implementer of session %q, want the agent of its run at the highest entry, on task b", name, reportedRoot, session)
			}
		}
		root, child := states["Project"].Issues[reportedRoot], states["Project"].Issues[reportedChild]
		if len(root.Tasks) != 2 || root.Tasks[0].PullRequest == nil || root.Tasks[1].PullRequest == nil || child.PullRequest == nil {
			t.Fatalf("the state serves %s's tasks %+v and %s's pull request %+v, want two tasks, each with its pull request, and one", reportedRoot, root.Tasks,
				reportedChild, child.PullRequest)
		}
		decisions := []string{root.Tasks[0].PullRequest.ReviewDecision, root.Tasks[1].PullRequest.ReviewDecision, child.PullRequest.ReviewDecision}
		if want := []string{"changes_requested", "approved", "approved"}; !slices.Equal(decisions, want) {
			t.Errorf("tasks a and b of %s and the issue %s serve the review decisions %q, want %q, each of the reviewer's run on its own task", reportedRoot,
				reportedChild, decisions, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
