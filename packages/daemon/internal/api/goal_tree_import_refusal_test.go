package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

// treeTasklessAnswer is one of the four ways the goal view reads no task state of one issue, given
// for the named issue of a two-issue goal tree. A nil answer stands for a daemon with no Dispatch
// workflow reader at all.
type treeTasklessAnswer struct {
	name   string
	answer http.HandlerFunc
	cause  string
}

// treeTasklessAnswers are the four answers of goalViewTasklessAnswers, for the issue key given, with
// the cause the goal view logs when it refuses for that issue as an imported one.
func treeTasklessAnswers(key string) []treeTasklessAnswer {
	stateless := goalViewSelectedSnapshot()
	stateless.Issue = key
	for i := range stateless.Tasks {
		stateless.Tasks[i].State, stateless.Tasks[i].LastMovedAt = "", nil
	}
	stepBased := goalViewSelectedSnapshot()
	stepBased.Issue = key
	for i := range stepBased.Plan.Tasks {
		stepBased.Plan.Tasks[i].Role = ""
	}
	const imported = ", an issue imported into Dispatch's task workflow"
	return []treeTasklessAnswer{
		{name: "Dispatch holds no workflow", answer: goalViewMissingAnswer,
			cause: "Dispatch holds no workflow for " + key + imported},
		{name: "Dispatch holds no state for the selected plan's tasks", answer: goalSnapshotAnswer(stateless),
			cause: "Dispatch omitted 2 selected goal tasks for " + key + imported},
		{name: "Dispatch selects a step-based plan", answer: goalSnapshotAnswer(stepBased),
			cause: "Dispatch selected a step-based plan for " + key + imported},
		{name: "the daemon has no Dispatch workflow reader",
			cause: "no Dispatch workflow reader is configured for " + key + imported},
	}
}

// treeBoard serves the two members' answers as Dispatch, or no Dispatch at all where the taskless
// member's answer is nil (the daemon then has no workflow reader for either member).
func treeBoard(t *testing.T, key string, taskless http.HandlerFunc, other http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	if taskless == nil {
		return nil, &atomic.Int32{}
	}
	return goalViewBoard(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, key) {
			taskless(w, r)
			return
		}
		other(w, r)
	})
}

// TestTheGoalStateOfATreeRefusesWholeWhereOneImportedMemberReadsNoTaskStateFromDispatch: in a goal
// tree of a positional issue and an imported one, where the goal view reads no task state of the
// imported issue from Dispatch (any of the four ways), the goal state of the whole tree refuses with
// 502 and logs the imported issue as the cause. It answers no task of either member: not the copy of
// the imported one, and not the positional one's own tasks either. The root's plain record still
// holds the goal, which is what the goal-context hook falls back to on that refusal. It is tried with
// the imported issue as the member and as the root.
func TestTheGoalStateOfATreeRefusesWholeWhereOneImportedMemberReadsNoTaskStateFromDispatch(t *testing.T) {
	t.Parallel()
	for _, importedRoot := range []bool{false, true} {
		key, other := goalViewMember, goalViewIssue
		if importedRoot {
			key, other = goalViewIssue, goalViewMember
		}
		withoutAPlan := goalSnapshotAnswer(dispatch.WorkflowSnapshot{Issue: other, Project: goalViewProject, Revision: 1, Open: true})
		for _, tc := range treeTasklessAnswers(key) {
			t.Run(map[bool]string{false: "imported member: ", true: "imported root: "}[importedRoot]+tc.name, func(t *testing.T) {
				t.Parallel()
				board, reads := treeBoard(t, key, tc.answer, withoutAPlan)
				log := &lockedLog{}
				options := goalViewOptions(goalViewTreeState(importedRoot, !importedRoot), board, readableTaskClaims(), log)
				handler := NewServer("127.0.0.1", 8437, options).Handler

				whole := goalState(t, options, goalViewRoot)
				if whole.Code != http.StatusBadGateway {
					t.Fatalf("the goal state served %d %s, want 502: %s's tasks are the copy the import read", whole.Code, whole.Body, key)
				}
				if !strings.Contains(whole.Body.String(), "goal task state unavailable") {
					t.Errorf("the goal state refused with %s, want it to name the task state it could not read", whole.Body)
				}
				for _, id := range []string{"root-copy", "member-copy"} {
					if strings.Contains(whole.Body.String(), id) {
						t.Errorf("the refused goal state answers the task %s: %s", id, whole.Body)
					}
				}
				if lines := log.lines("api: goal task source failed", tc.cause); len(lines) != 1 {
					t.Errorf("the log holds %d goal task failures naming %q, want one: %s", len(lines), tc.cause, log.String())
				}
				if n := reads.Load(); tc.answer != nil && (n < 1 || n > 2) {
					t.Errorf("the goal state read Dispatch %d times, want one or two reads", n)
				}

				// The hook's fallback reads the root's plain record for the goal.
				plain := recordOf(t, handler, goalViewRemote, goalViewIssue, DaemonAPIVersion())
				var root Issue
				if err := json.Unmarshal(plain, &root); err != nil {
					t.Fatalf("decode the root's plain record %s: %v", plain, err)
				}
				if root.Key != goalViewIssue || root.Goal == nil {
					t.Errorf("the root's plain record = %s, want %s with its goal: the goal-context hook falls back to it", plain, goalViewIssue)
				}
			})
		}
	}
}

// TestTheGoalStateOfATreeWhoseMembersWereNeverImportedKeepsEachMembersOwnTasks is the pair of the
// test above: the same tree and the same four answers, with neither member imported, answers 200
// with each member's own tasks and logs no failure.
func TestTheGoalStateOfATreeWhoseMembersWereNeverImportedKeepsEachMembersOwnTasks(t *testing.T) {
	t.Parallel()
	withoutAPlan := goalSnapshotAnswer(dispatch.WorkflowSnapshot{Issue: goalViewIssue, Project: goalViewProject, Revision: 1, Open: true})
	for _, tc := range treeTasklessAnswers(goalViewMember) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board, _ := treeBoard(t, goalViewMember, tc.answer, withoutAPlan)
			log := &lockedLog{}
			whole := goalState(t, goalViewOptions(goalViewTreeState(false, false), board, readableTaskClaims(), log), goalViewRoot)
			if whole.Code != http.StatusOK {
				t.Fatalf("the goal state served %d %s, want 200", whole.Code, whole.Body)
			}
			var tree State
			if err := json.Unmarshal(whole.Body.Bytes(), &tree); err != nil {
				t.Fatalf("decode the goal state %s: %v", whole.Body, err)
			}
			for key, id := range map[string]string{goalViewIssue: "root-copy", goalViewMember: "member-copy"} {
				if ids := goalViewTaskIDs(tree.Issues[key].Tasks); len(ids) != 1 || ids[0] != id {
					t.Errorf("the goal state shows %s with the tasks %v, want its own [%s]: %s", key, ids, id, whole.Body)
				}
			}
			if lines := log.lines("task source failed"); len(lines) != 0 {
				t.Errorf("the log holds %d task source failures, want none: %s", len(lines), log.String())
			}
		})
	}
}
