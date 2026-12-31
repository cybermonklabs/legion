package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// A plan selected in Dispatch is written there, and nothing copies it back into the record the
// daemon keeps itself, so the daemon's own record holds the plan it last recorded. These tests
// hold the two answers of one server apart: the plain record answers that older local plan and
// its locally recorded tasks, and the goal view answers the plan Dispatch selected together with
// the state of the tasks of that plan. The second test names the two cases where Dispatch adds
// nothing, and the goal view has to answer the local record unchanged.

const (
	goalViewStaleDocument   = "b7c4e1d2-5a38-4f06-9e71-3c82d5a90f64"
	goalViewStaleVersion    = 3
	goalViewSelectedVersion = 7
	goalViewBuildTask       = "write-the-code"
	goalViewReviewTask      = "review-the-code"
)

// goalViewStaleState is the record of an issue whose plan the architect registered in Dispatch:
// the daemon's own rows still name the document version it recorded before that registration.
func goalViewStaleState() State {
	return State{Issues: map[string]Issue{goalViewIssue: {
		Key: goalViewIssue, Tree: goalViewIssue,
		Plan: &PlanView{Document: goalViewStaleDocument, Version: goalViewStaleVersion, Source: "owner"},
		Tasks: []TaskView{
			{ID: "locally-recorded", State: "running", Role: "tester", Needs: []string{}},
			{ID: "locally-recorded-review", State: "waiting", Role: "reviewer", Needs: []string{"locally-recorded"}},
		},
	}}}
}

func goalViewTaskMoves() (built, reviewed time.Time) {
	return time.Date(2026, time.December, 29, 9, 30, 0, 0, time.UTC),
		time.Date(2026, time.December, 29, 10, 15, 0, 0, time.UTC)
}

// goalViewSelectedSnapshot is Dispatch's answer for the plan the architect registered: another
// document, a later version, and two tasks of its own with their state.
func goalViewSelectedSnapshot() dispatch.WorkflowSnapshot {
	built, reviewed := goalViewTaskMoves()
	return dispatch.WorkflowSnapshot{
		Issue: goalViewIssue, Project: goalViewProject, Revision: 2,
		Plan: &dispatch.WorkflowPlan{Generation: 2, Source: "owner",
			ArtifactID: new(goalViewDocument), Version: new(goalViewSelectedVersion),
			Tasks: []dispatch.WorkflowTask{
				{ID: goalViewBuildTask, Role: "implementer"},
				{ID: goalViewReviewTask, Role: "reviewer", Needs: []string{goalViewBuildTask}},
			}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: goalViewBuildTask, Key: "plan#" + goalViewBuildTask + "@2", Role: "implementer",
				State: "running", LastMovedAt: new(built)},
			{ID: goalViewReviewTask, Key: "plan#" + goalViewReviewTask + "@2", Role: "reviewer",
				State: "waiting", LastMovedAt: new(reviewed)},
		},
	}
}

func goalViewIssueOf(t *testing.T, what string, body []byte) Issue {
	t.Helper()
	var issue Issue
	if err := json.Unmarshal(body, &issue); err != nil {
		t.Fatalf("decode %s %s: %v", what, body, err)
	}
	if issue.Key != goalViewIssue {
		t.Fatalf("%s names the issue %q, want %q; this proves nothing", what, issue.Key, goalViewIssue)
	}
	return issue
}

func goalViewTaskIDs(tasks []TaskView) []string {
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.ID)
	}
	return ids
}

// goalViewLocalRecord fails unless the record holds the plan and tasks the daemon recorded itself.
func goalViewLocalRecord(t *testing.T, what string, issue Issue, body []byte) {
	t.Helper()
	local := goalViewStaleState().Issues[goalViewIssue]
	if issue.Plan == nil || issue.Plan.Document != goalViewStaleDocument || issue.Plan.Version != goalViewStaleVersion {
		t.Fatalf("%s = %s,\nwant the plan the daemon recorded itself, document %s version %d",
			what, body, goalViewStaleDocument, goalViewStaleVersion)
	}
	if got, want := goalViewTaskIDs(issue.Tasks), goalViewTaskIDs(local.Tasks); !slices.Equal(got, want) {
		t.Fatalf("%s holds the tasks %v, want the tasks the daemon recorded itself, %v: %s", what, got, want, body)
	}
}

// TestTheGoalViewOfARecordAnswersTheSelectedPlanWhileThePlainReadAnswersTheStaleLocalOne is the
// control for the architect's confirming read: one server, one issue, two reads. It fails if the
// goal view ever stops applying Dispatch's selected plan or the state of that plan's tasks.
func TestTheGoalViewOfARecordAnswersTheSelectedPlanWhileThePlainReadAnswersTheStaleLocalOne(t *testing.T) {
	t.Parallel()
	built, reviewed := goalViewTaskMoves()
	board, reads := goalViewBoard(t, goalSnapshotAnswer(goalViewSelectedSnapshot()))
	log := &lockedLog{}
	handler := goalViewHandler(goalViewStaleState(), board, readableTaskClaims(), log)

	plain := recordOf(t, handler, goalViewRemote, goalViewIssue, DaemonAPIVersion())
	asked := goalRecord(t, handler)

	// The plain read, which every caller that asks for no view gets, holds the older local plan.
	goalViewLocalRecord(t, "the plain record", goalViewIssueOf(t, "the plain record", plain), plain)
	if n := reads.Load(); n != 1 {
		t.Errorf("the two reads read Dispatch %d times, want the one read the goal view makes", n)
	}
	if asked.Code != http.StatusOK {
		t.Fatalf("the goal view of the record served %d %s, want 200", asked.Code, asked.Body)
	}
	body := asked.Body.Bytes()
	issue := goalViewIssueOf(t, "the goal view of the record", body)

	// The plan: the version Dispatch selected, not the version the daemon's own record holds.
	if issue.Plan == nil || issue.Plan.Document != goalViewDocument || issue.Plan.Version != goalViewSelectedVersion {
		got := PlanView{}
		if issue.Plan != nil {
			got = *issue.Plan
		}
		t.Fatalf("the goal view of the record answers the plan document %q version %d,"+
			"\nwant the document Dispatch selected, %q version %d;"+
			"\nthe daemon's own record holds the stale document %q version %d, which no read of the"+
			" daemon's rows can turn into the registered one: %s",
			got.Document, got.Version, goalViewDocument, goalViewSelectedVersion,
			goalViewStaleDocument, goalViewStaleVersion, body)
	}
	if issue.Plan.Source != "owner" {
		t.Errorf("the goal view names the plan source %q, want the source Dispatch answers, %q", issue.Plan.Source, "owner")
	}

	// The tasks: the slots of that same snapshot, with the state Dispatch holds for each of them.
	want := []TaskView{
		{ID: goalViewBuildTask, State: "running", Role: "implementer", Needs: []string{}, LastMovedAt: &built},
		{ID: goalViewReviewTask, State: "waiting", Role: "reviewer", Needs: []string{goalViewBuildTask}, LastMovedAt: &reviewed},
	}
	if len(issue.Tasks) != len(want) {
		t.Fatalf("the goal view of the record holds the tasks %v, want the selected plan's tasks %v: %s",
			goalViewTaskIDs(issue.Tasks), goalViewTaskIDs(want), body)
	}
	for i, task := range issue.Tasks {
		if task.ID != want[i].ID || task.State != want[i].State || task.Role != want[i].Role ||
			!slices.Equal(task.Needs, want[i].Needs) {
			t.Errorf("the goal view's task %d = {id %q state %q role %q needs %v},"+
				"\nwant the slot Dispatch holds, {id %q state %q role %q needs %v}: %s",
				i, task.ID, task.State, task.Role, task.Needs,
				want[i].ID, want[i].State, want[i].Role, want[i].Needs, body)
			continue
		}
		if task.LastMovedAt == nil || !task.LastMovedAt.Equal(*want[i].LastMovedAt) {
			t.Errorf("the goal view's task %s moved last at %v, want the time Dispatch holds, %v: %s",
				task.ID, task.LastMovedAt, *want[i].LastMovedAt, body)
		}
	}
	for _, task := range issue.Tasks {
		if task.ID == "locally-recorded" || task.ID == "locally-recorded-review" {
			t.Errorf("the goal view of the record holds the daemon's own task %s, want the selected plan's tasks alone: %s",
				task.ID, body)
		}
	}
	if lines := log.lines("api: record task source failed"); len(lines) != 0 {
		t.Errorf("the log holds %d record task failures, want none: %s", len(lines), log.String())
	}
	// The plain read answers the same older plan after the goal view read Dispatch.
	after := recordOf(t, handler, goalViewRemote, goalViewIssue, DaemonAPIVersion())
	if string(after) != string(plain) {
		t.Errorf("the plain record after the goal view = %s,\nwant the record it answered before, %s", after, plain)
	}
}

// TestTheGoalViewOfARecordKeepsTheLocalRecordWhereDispatchSelectsNoTaskState names the two cases
// the overlay steps over for an issue the daemon never imported into Dispatch's task workflow:
// Dispatch holds no workflow for the issue, and Dispatch holds a selected plan whose tasks have no
// state yet. Both answer the record the daemon holds itself, so neither case turns on whether the
// goal view is applied.
func TestTheGoalViewOfARecordKeepsTheLocalRecordWhereDispatchSelectsNoTaskState(t *testing.T) {
	t.Parallel()
	stateless := goalViewSelectedSnapshot()
	for i := range stateless.Tasks {
		stateless.Tasks[i].State, stateless.Tasks[i].LastMovedAt = "", nil
	}
	for _, tc := range []struct {
		name   string
		answer http.HandlerFunc
	}{
		{
			name: "Dispatch holds no workflow for the issue",
			answer: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				if _, err := w.Write([]byte(`{"error":"no workflow"}`)); err != nil {
					panic(err)
				}
			},
		},
		{
			name:   "Dispatch holds no state for the selected plan's tasks",
			answer: goalSnapshotAnswer(stateless),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board, _ := goalViewBoard(t, tc.answer)
			log := &lockedLog{}
			handler := goalViewHandler(goalViewStaleState(), board, readableTaskClaims(), log)

			plain := recordOf(t, handler, goalViewRemote, goalViewIssue, DaemonAPIVersion())
			asked := goalRecord(t, handler)

			if asked.Code != http.StatusOK {
				t.Fatalf("the goal view of the record served %d %s, want 200", asked.Code, asked.Body)
			}
			body := asked.Body.Bytes()
			goalViewLocalRecord(t, "the goal view of the record", goalViewIssueOf(t, "the goal view of the record", body), body)
			goalViewLocalRecord(t, "the plain record", goalViewIssueOf(t, "the plain record", plain), plain)
			if got := asked.Body.String(); got != string(plain)+"\n" && got != string(plain) {
				t.Errorf("the goal view of the record = %s,\nwant the record the daemon holds locally, %s", got, plain)
			}
			if lines := log.lines("api: record task source failed"); len(lines) != 0 {
				t.Errorf("the log holds %d record task failures, want none: %s", len(lines), log.String())
			}
		})
	}
}

// goalViewImportedState is the record of an issue the daemon imported into Dispatch's task
// workflow, as the projection shows it: the plan tasks the import read, with none of the plan's
// moves, and no plan. The root's goal check stands, so the goal state of its tree shows it too.
func goalViewImportedState() State {
	state := goalViewStaleState()
	issue := state.Issues[goalViewIssue]
	issue.Plan = nil
	opened := time.Date(2026, time.December, 29, 8, 0, 0, 0, time.UTC)
	issue.Goal = &GoalView{OpenedAt: opened, NextCheckAt: opened.Add(time.Hour)}
	issue.MarkTaskWorkflowImported()
	state.Issues[goalViewIssue] = issue
	return state
}

// goalViewImportedSnapshot is Dispatch's answer for the selected plan of an imported issue, as the
// Dispatch this change ships gives it: the board names the state and last movement of the slot of
// each task of the selected plan (workflowstore's ProjectGoalTasks), and a slot of a task an earlier
// version cancelled, which the selected plan no longer holds, has none.
func goalViewImportedSnapshot() dispatch.WorkflowSnapshot {
	snapshot := goalViewSelectedSnapshot()
	snapshot.Open = true
	snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: "dropped", Key: "plan#dropped@1", Role: "tester", Cancelled: true})
	return snapshot
}

// TestTheGoalViewOfAnImportedIssueTakesItsPlanAndTasksFromDispatchAlone: the daemon's own rows of
// an issue it imported into Dispatch's task workflow are the copy the import read, and its record
// shows no plan for it. The goal view answers the plan Dispatch selected and that plan's open tasks
// in the state and with the last movement Dispatch names for each, and not the copy. Where Dispatch
// selects no plan for the issue it holds no task of it, and the goal view answers no plan, no task
// and `noPlanSelected`, so a reader does not take the missing plan for the default task. Both the
// goal view of the record and the goal state of the tree answer so, and the plain record keeps
// answering the daemon's own rows, with no such mark.
func TestTheGoalViewOfAnImportedIssueTakesItsPlanAndTasksFromDispatchAlone(t *testing.T) {
	t.Parallel()
	built, reviewed := goalViewTaskMoves()
	withoutAPlan := dispatch.WorkflowSnapshot{Issue: goalViewIssue, Project: goalViewProject, Revision: 1, Open: true}
	for _, tc := range []struct {
		name   string
		read   dispatch.WorkflowSnapshot
		plan   *PlanView
		tasks  []TaskView
		noPlan bool
	}{
		{
			name: "Dispatch selects a plan and names the state of its tasks",
			read: goalViewImportedSnapshot(),
			plan: &PlanView{Document: goalViewDocument, Version: goalViewSelectedVersion, Source: "owner"},
			tasks: []TaskView{
				{ID: goalViewBuildTask, State: "running", Role: "implementer", Needs: []string{}, LastMovedAt: &built},
				{ID: goalViewReviewTask, State: "waiting", Role: "reviewer", Needs: []string{goalViewBuildTask}, LastMovedAt: &reviewed},
			},
		},
		{name: "Dispatch selects no plan for the issue", read: withoutAPlan, noPlan: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board, reads := goalViewBoard(t, goalSnapshotAnswer(tc.read))
			log := &lockedLog{}
			options := goalViewOptions(goalViewImportedState(), board, readableTaskClaims(), log)
			handler := NewServer("127.0.0.1", 8437, options).Handler

			plain := recordOf(t, handler, goalViewRemote, goalViewIssue, DaemonAPIVersion())
			if got, want := goalViewTaskIDs(goalViewIssueOf(t, "the plain record", plain).Tasks), goalViewTaskIDs(goalViewStaleState().Issues[goalViewIssue].Tasks); !slices.Equal(got, want) {
				t.Fatalf("the plain record holds the tasks %v, want the copy the daemon keeps, %v: %s", got, want, plain)
			}
			if goalViewIssueOf(t, "the plain record", plain).NoPlanSelected {
				t.Errorf("the plain record says Dispatch selects no plan for the issue, a mark only the goal view gives: %s", plain)
			}
			asked := goalRecord(t, handler)
			if asked.Code != http.StatusOK {
				t.Fatalf("the goal view of the record served %d %s, want 200", asked.Code, asked.Body)
			}
			whole := goalState(t, options, goalViewRoot)
			if whole.Code != http.StatusOK {
				t.Fatalf("the goal state served %d %s, want 200", whole.Code, whole.Body)
			}
			var tree State
			if err := json.Unmarshal(whole.Body.Bytes(), &tree); err != nil {
				t.Fatalf("decode the goal state %s: %v", whole.Body, err)
			}
			if _, shown := tree.Issues[goalViewIssue]; !shown || len(tree.Issues) != 1 {
				t.Fatalf("the goal state holds %d issues, want the root %s alone; this proves nothing: %s", len(tree.Issues), goalViewIssue, whole.Body)
			}
			if n := reads.Load(); n != 2 {
				t.Errorf("the two goal views read Dispatch %d times, want one read each", n)
			}
			for what, issue := range map[string]Issue{
				"the goal view of the record":       goalViewIssueOf(t, "the goal view of the record", asked.Body.Bytes()),
				"the goal state of the root's tree": tree.Issues[goalViewIssue],
			} {
				if (issue.Plan == nil) != (tc.plan == nil) || issue.Plan != nil && *issue.Plan != *tc.plan {
					t.Errorf("%s answers the plan %+v, want Dispatch's %+v", what, issue.Plan, tc.plan)
				}
				if issue.NoPlanSelected != tc.noPlan {
					t.Errorf("%s says Dispatch selects no plan for the issue = %t, want %t", what, issue.NoPlanSelected, tc.noPlan)
				}
				if got, want := goalViewTaskIDs(issue.Tasks), goalViewTaskIDs(tc.tasks); !slices.Equal(got, want) {
					t.Errorf("%s holds the tasks %v, want the tasks of Dispatch's plan, %v, and not the copy the daemon keeps", what, got, want)
					continue
				}
				for i, task := range issue.Tasks {
					if want := tc.tasks[i]; task.State != want.State || task.Role != want.Role || !slices.Equal(task.Needs, want.Needs) {
						t.Errorf("%s holds task %s {state %q role %q needs %v}, want {state %q role %q needs %v}",
							what, task.ID, task.State, task.Role, task.Needs, want.State, want.Role, want.Needs)
					} else if task.LastMovedAt == nil || !task.LastMovedAt.Equal(*want.LastMovedAt) {
						t.Errorf("%s holds task %s last moved at %v, want the time Dispatch names, %s", what, task.ID, task.LastMovedAt, *want.LastMovedAt)
					}
				}
			}
			if lines := log.lines("task source failed"); len(lines) != 0 {
				t.Errorf("the log holds %d task source failures, want none: %s", len(lines), log.String())
			}
		})
	}
}

// goalViewMissingAnswer is Dispatch's answer for an issue it holds no workflow for.
func goalViewMissingAnswer(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	if _, err := w.Write([]byte(`{"error":"no workflow"}`)); err != nil {
		panic(err)
	}
}

// goalViewTasklessAnswer is one way the goal view reads no state of an issue's tasks from Dispatch,
// with the cause it logs when it refuses for an imported issue. A nil answer stands for a daemon with
// no Dispatch workflow reader configured.
type goalViewTasklessAnswer struct {
	name   string
	answer http.HandlerFunc
	cause  string
}

// goalViewTasklessAnswers are the four ways the goal view reads no state of an issue's tasks:
// Dispatch holds no workflow for the issue, it selects a plan none of whose tasks has a state yet, it
// selects a plan in the earlier step-based form, whose tasks name no role, and the daemon has no
// Dispatch workflow reader at all.
func goalViewTasklessAnswers() []goalViewTasklessAnswer {
	stateless := goalViewSelectedSnapshot()
	for i := range stateless.Tasks {
		stateless.Tasks[i].State, stateless.Tasks[i].LastMovedAt = "", nil
	}
	stepBased := goalViewSelectedSnapshot()
	for i := range stepBased.Plan.Tasks {
		stepBased.Plan.Tasks[i].Role = ""
	}
	const imported = ", an issue imported into Dispatch's task workflow"
	return []goalViewTasklessAnswer{
		{
			name:   "Dispatch holds no workflow for the issue",
			answer: goalViewMissingAnswer,
			cause:  "Dispatch holds no workflow for " + goalViewIssue + imported,
		},
		{
			name:   "Dispatch holds no state for the selected plan's tasks",
			answer: goalSnapshotAnswer(stateless),
			cause:  "Dispatch omitted 2 selected goal tasks for " + goalViewIssue + imported,
		},
		{
			name:   "Dispatch selects a plan in the earlier step-based form",
			answer: goalSnapshotAnswer(stepBased),
			cause:  "Dispatch selected a step-based plan for " + goalViewIssue + imported,
		},
		{
			name:  "the daemon has no Dispatch workflow reader",
			cause: "no Dispatch workflow reader is configured for " + goalViewIssue + imported,
		},
	}
}

// goalViewTasklessBoard serves the answer as Dispatch, or no Dispatch at all for a nil answer. It
// returns the read counter and how many reads the two goal views of a test make.
func goalViewTasklessBoard(t *testing.T, answer http.HandlerFunc) (*httptest.Server, *atomic.Int32, int32) {
	t.Helper()
	if answer == nil {
		return nil, &atomic.Int32{}, 0
	}
	board, reads := goalViewBoard(t, answer)
	return board, reads, 2
}

// TestTheGoalViewOfAnImportedIssueRefusesRatherThanAnswerTheCopyWhereItReadsNoTaskStateFromDispatch:
// the daemon's own rows of an issue it imported into Dispatch's task workflow are the stale copy the
// import read, so where the goal view reads no state of the issue's tasks from Dispatch it has no
// tasks to answer. It refuses with 502 and logs the cause, as it does where Dispatch omits the state
// of some of the selected tasks, on the goal view of the record and on the goal state of the tree
// alike, and neither answers a task of the copy. The plain record keeps answering the daemon's own
// rows at 200.
func TestTheGoalViewOfAnImportedIssueRefusesRatherThanAnswerTheCopyWhereItReadsNoTaskStateFromDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range goalViewTasklessAnswers() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board, reads, wantReads := goalViewTasklessBoard(t, tc.answer)
			log := &lockedLog{}
			options := goalViewOptions(goalViewImportedState(), board, readableTaskClaims(), log)
			handler := NewServer("127.0.0.1", 8437, options).Handler
			copied := goalViewTaskIDs(goalViewStaleState().Issues[goalViewIssue].Tasks)

			plain := recordOf(t, handler, goalViewRemote, goalViewIssue, DaemonAPIVersion())
			if got := goalViewTaskIDs(goalViewIssueOf(t, "the plain record", plain).Tasks); !slices.Equal(got, copied) {
				t.Fatalf("the plain record holds the tasks %v, want the copy the daemon keeps, %v: %s", got, copied, plain)
			}

			asked := goalRecord(t, handler)
			if asked.Code != http.StatusBadGateway {
				t.Errorf("the goal view of the record served %d %s, want 502: the daemon's tasks %v are the copy the import read",
					asked.Code, asked.Body, copied)
			} else if !strings.Contains(asked.Body.String(), "record task state unavailable") {
				t.Errorf("the goal view of the record refused with %s, want it to name the task state it could not read", asked.Body)
			}
			if lines := log.lines("api: record task source failed", tc.cause); len(lines) != 1 {
				t.Errorf("the log holds %d record task failures naming %q, want one: %s", len(lines), tc.cause, log.String())
			}

			whole := goalState(t, options, goalViewRoot)
			if whole.Code != http.StatusBadGateway {
				t.Errorf("the goal state served %d %s, want 502: the daemon's tasks %v are the copy the import read",
					whole.Code, whole.Body, copied)
			} else if !strings.Contains(whole.Body.String(), "goal task state unavailable") {
				t.Errorf("the goal state refused with %s, want it to name the task state it could not read", whole.Body)
			}
			if lines := log.lines("api: goal task source failed", tc.cause); len(lines) != 1 {
				t.Errorf("the log holds %d goal task failures naming %q, want one: %s", len(lines), tc.cause, log.String())
			}

			for what, body := range map[string]string{
				"the goal view of the record": asked.Body.String(),
				"the goal state of the tree":  whole.Body.String(),
			} {
				for _, id := range copied {
					if strings.Contains(body, `"`+id+`"`) {
						t.Errorf("%s of the imported issue %s answers the task %s of the copy the import read: %s", what, goalViewIssue, id, body)
					}
				}
			}
			if n := reads.Load(); n != wantReads {
				t.Errorf("the two goal views read Dispatch %d times, want %d", n, wantReads)
			}
			after := recordOf(t, handler, goalViewRemote, goalViewIssue, DaemonAPIVersion())
			if string(after) != string(plain) {
				t.Errorf("the plain record after the refusals = %s,\nwant the record it answered before, %s", after, plain)
			}
		})
	}
}

// TestTheGoalViewOfAnIssueNeverImportedKeepsItsOwnTasksWhereItReadsNoTaskStateFromDispatch is the
// pair of the test above: in the same four cases, an issue the daemon never imported into Dispatch's
// task workflow keeps the plan and tasks the daemon recorded itself, on the goal view of the record
// and on the goal state of the tree, and nothing is logged as a failure.
func TestTheGoalViewOfAnIssueNeverImportedKeepsItsOwnTasksWhereItReadsNoTaskStateFromDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range goalViewTasklessAnswers() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := goalViewStaleState()
			root := state.Issues[goalViewIssue]
			opened := time.Date(2026, time.December, 29, 8, 0, 0, 0, time.UTC)
			root.Goal = &GoalView{OpenedAt: opened, NextCheckAt: opened.Add(time.Hour)}
			state.Issues[goalViewIssue] = root
			board, reads, wantReads := goalViewTasklessBoard(t, tc.answer)
			log := &lockedLog{}
			options := goalViewOptions(state, board, readableTaskClaims(), log)
			handler := NewServer("127.0.0.1", 8437, options).Handler

			plain := recordOf(t, handler, goalViewRemote, goalViewIssue, DaemonAPIVersion())
			asked := goalRecord(t, handler)
			if asked.Code != http.StatusOK {
				t.Fatalf("the goal view of the record served %d %s, want 200", asked.Code, asked.Body)
			}
			body := asked.Body.Bytes()
			goalViewLocalRecord(t, "the goal view of the record", goalViewIssueOf(t, "the goal view of the record", body), body)
			if got := strings.TrimSpace(asked.Body.String()); got != string(plain) {
				t.Errorf("the goal view of the record = %s,\nwant the record the daemon holds locally, %s", got, plain)
			}

			whole := goalState(t, options, goalViewRoot)
			if whole.Code != http.StatusOK {
				t.Fatalf("the goal state served %d %s, want 200", whole.Code, whole.Body)
			}
			var tree State
			if err := json.Unmarshal(whole.Body.Bytes(), &tree); err != nil {
				t.Fatalf("decode the goal state %s: %v", whole.Body, err)
			}
			shown, ok := tree.Issues[goalViewIssue]
			if !ok || len(tree.Issues) != 1 {
				t.Fatalf("the goal state holds %d issues, want the root %s alone; this proves nothing: %s", len(tree.Issues), goalViewIssue, whole.Body)
			}
			goalViewLocalRecord(t, "the goal state of the root's tree", shown, whole.Body.Bytes())

			if n := reads.Load(); n != wantReads {
				t.Errorf("the two goal views read Dispatch %d times, want %d", n, wantReads)
			}
			if lines := log.lines("task source failed"); len(lines) != 0 {
				t.Errorf("the log holds %d task source failures, want none: %s", len(lines), log.String())
			}
		})
	}
}

// goalViewTreeState is a goal tree of two issues as the projection shows them: the root, which holds
// the goal, and one member. An imported issue is marked and shows no plan, and its tasks are the
// copy the import read; a positional issue shows the plan and tasks the daemon runs.
func goalViewTreeState(rootImported, memberImported bool) State {
	opened := time.Date(2026, time.December, 29, 8, 0, 0, 0, time.UTC)
	root := Issue{Key: goalViewIssue, Tree: goalViewIssue,
		Plan:  &PlanView{Document: goalViewStaleDocument, Version: goalViewStaleVersion, Source: "owner"},
		Tasks: []TaskView{{ID: "root-copy", State: "running", Role: "tester", Needs: []string{}}},
		Goal:  &GoalView{OpenedAt: opened, NextCheckAt: opened.Add(time.Hour)}}
	member := Issue{Key: goalViewMember, Tree: goalViewIssue,
		Plan:  &PlanView{Source: "default"},
		Tasks: []TaskView{{ID: "member-copy", State: "running", Role: "implementer", Needs: []string{}}}}
	if rootImported {
		root.Plan = nil
		root.MarkTaskWorkflowImported()
	}
	if memberImported {
		member.Plan = nil
		member.MarkTaskWorkflowImported()
	}
	return State{Issues: map[string]Issue{goalViewIssue: root, goalViewMember: member}}
}

// TestTheGoalStateOfATreeTreatsEachMemberByItsOwnImport: in one goal tree, an imported member that
// Dispatch selects no plan for shows no plan, no task and `noPlanSelected`, while a positional member
// that Dispatch holds no workflow or no plan for keeps the plan and tasks the daemon runs, with no
// such mark, and so does an imported member that Dispatch selects a plan for. It is tried with the
// imported issue as the member and as the root.
func TestTheGoalStateOfATreeTreatsEachMemberByItsOwnImport(t *testing.T) {
	t.Parallel()
	withoutAPlan := func(issue string) http.HandlerFunc {
		return goalSnapshotAnswer(dispatch.WorkflowSnapshot{Issue: issue, Project: goalViewProject, Revision: 1, Open: true})
	}
	type shown struct {
		plan   *PlanView
		tasks  []string
		noPlan bool
	}
	stale := &PlanView{Document: goalViewStaleDocument, Version: goalViewStaleVersion, Source: "owner"}
	for _, tc := range []struct {
		name                         string
		rootImported, memberImported bool
		root, member                 http.HandlerFunc
		want                         map[string]shown
	}{
		{
			name: "a positional root Dispatch holds no workflow for, an imported member Dispatch selects no plan for",
			root: goalViewMissingAnswer, member: withoutAPlan(goalViewMember), memberImported: true,
			want: map[string]shown{
				goalViewIssue:  {plan: stale, tasks: []string{"root-copy"}},
				goalViewMember: {noPlan: true},
			},
		},
		{
			name: "an imported root Dispatch selects no plan for, a positional member Dispatch selects no plan for",
			root: withoutAPlan(goalViewIssue), member: withoutAPlan(goalViewMember), rootImported: true,
			want: map[string]shown{
				goalViewIssue:  {noPlan: true},
				goalViewMember: {plan: &PlanView{Source: "default"}, tasks: []string{"member-copy"}},
			},
		},
		{
			name: "an imported root with Dispatch's plan, an imported member Dispatch selects no plan for",
			root: goalSnapshotAnswer(goalViewImportedSnapshot()), member: withoutAPlan(goalViewMember), rootImported: true, memberImported: true,
			want: map[string]shown{
				goalViewIssue:  {plan: &PlanView{Document: goalViewDocument, Version: goalViewSelectedVersion, Source: "owner"}, tasks: []string{goalViewBuildTask, goalViewReviewTask}},
				goalViewMember: {noPlan: true},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board, reads := goalViewBoard(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, goalViewMember) {
					tc.member(w, r)
					return
				}
				tc.root(w, r)
			})
			log := &lockedLog{}
			got := goalState(t, goalViewOptions(goalViewTreeState(tc.rootImported, tc.memberImported), board, readableTaskClaims(), log), goalViewRoot)
			if got.Code != http.StatusOK {
				t.Fatalf("the goal state served %d %s, want 200", got.Code, got.Body)
			}
			var tree State
			if err := json.Unmarshal(got.Body.Bytes(), &tree); err != nil {
				t.Fatalf("decode the goal state %s: %v", got.Body, err)
			}
			if len(tree.Issues) != 2 {
				t.Fatalf("the goal state holds %d issues, want the two of the tree: %s", len(tree.Issues), got.Body)
			}
			if n := reads.Load(); n != 2 {
				t.Errorf("the goal state read Dispatch %d times, want one read for each member", n)
			}
			for key, want := range tc.want {
				issue := tree.Issues[key]
				if (issue.Plan == nil) != (want.plan == nil) || issue.Plan != nil && *issue.Plan != *want.plan {
					t.Errorf("the goal state shows %s with the plan %+v, want %+v: %s", key, issue.Plan, want.plan, got.Body)
				}
				if ids := goalViewTaskIDs(issue.Tasks); !slices.Equal(ids, want.tasks) && (len(ids) != 0 || len(want.tasks) != 0) {
					t.Errorf("the goal state shows %s with the tasks %v, want %v: %s", key, ids, want.tasks, got.Body)
				}
				if issue.NoPlanSelected != want.noPlan {
					t.Errorf("the goal state says Dispatch selects no plan for %s = %t, want %t: %s", key, issue.NoPlanSelected, want.noPlan, got.Body)
				}
			}
			if lines := log.lines("task source failed"); len(lines) != 0 {
				t.Errorf("the log holds %d task source failures, want none: %s", len(lines), log.String())
			}
		})
	}
}
