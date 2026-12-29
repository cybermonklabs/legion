package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

func (w commandWitness) carryOutAll(t *testing.T, words string, changes ...agentwire.PlanChange) string {
	t.Helper()
	path, _ := w.propose(t, words, changes...)
	ticks := make([]commandTick, len(changes))
	for i := range changes {
		ticks[i] = commandTick{Row: i, Tick: true}
	}
	requireCommandStatus(t, "approve "+words, w.review(t, path, w.readPlan(t, path), ticks...), http.StatusOK)
	w.plannerCarriesOut(t, time.Hour)
	w.requireRowsDone(t, w.reaches(t, path, "done"), len(changes))
	return path
}

func (w commandWitness) undo(t *testing.T, path string, status int) goingplan.Undo {
	t.Helper()
	return w.undoKeyed(t, path, "", status)
}

func (w commandWitness) undoKeyed(t *testing.T, path, key string, status int) goingplan.Undo {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
	if key != "" {
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	res := httptest.NewRecorder()
	w.alice.ServeHTTP(res, req)
	requireCommandStatus(t, "undo the run", res, status)
	if replayed(res) {
		t.Fatalf("the Undo under %q was answered from its key: %s", key, res.Body)
	}
	if status != http.StatusOK {
		return goingplan.Undo{}
	}
	return decodeBody[goingplan.Undo](t, res)
}

func undoLineOf(t *testing.T, undone goingplan.Undo, row int) goingplan.UndoLine {
	t.Helper()
	at := slices.IndexFunc(undone.Lines, func(line goingplan.UndoLine) bool { return line.Row == row })
	if at < 0 {
		t.Fatalf("the undo has no line for change %d: %+v", row+1, undone)
	}
	return undone.Lines[at]
}

func requireUndoField(t *testing.T, line goingplan.UndoLine, field string, ok bool, message string) {
	t.Helper()
	if len(line.Fields) != 1 || line.Fields[0].Field != field || line.Fields[0].OK != ok || line.Fields[0].Message != message {
		t.Fatalf("change %d undid %+v, want %s ok=%t %q", line.Row+1, line.Fields, field, ok, message)
	}
}

func TestUndoKeepsAChangeWhoseReversalIsRefusedForGoodAndUndoesTheOlderOnes(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	blocked := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	blocker, renamed := w.fileIssue(t, "Harbour work"), w.fileIssue(t, "Pier work")
	requireCommandStatus(t, "make the ferry work wait on the harbour work", dispatchRequest(t, w.alice, http.MethodPatch,
		"/api/v2/issues/"+blocked, map[string]any{"needs_add": []string{blocker}}, ""), http.StatusOK)
	path := w.carryOutAll(t, "rename the pier work and let the ferry work stop waiting",
		e4Rename(t, renamed, "Renamed pier work"),
		agentwire.PlanChange{Tool: "dispatch_issue_blocker_remove", Arguments: commandJSON(t, map[string]any{"issue": blocked, "blocked_by": []string{blocker}})})
	requireCommandStatus(t, "Bob makes the harbour work wait on the ferry work", dispatchRequest(t, w.bob, http.MethodPatch,
		"/api/v2/issues/"+blocker, map[string]any{"needs_add": []string{blocked}}, ""), http.StatusOK)

	const cycle = "kept; putting the blocker back would make issues wait on each other in a loop"
	for _, press := range []string{"first", "second"} {
		undone := w.undo(t, path, http.StatusOK)
		requireUndoField(t, undoLineOf(t, undone, 1), "blocked_by", false, cycle)
		requireUndoField(t, undoLineOf(t, undone, 0), "title", true, "reversed")
		e4IssueTitle(t, w.alice, renamed, "", "Pier work")
		var waits bool
		if err := w.db.Pool.QueryRow(t.Context(), `select exists (select from issue_links
			where issue_key = $1 and target_key = $2 and kind = 'blocked_by')`, blocked, blocker).Scan(&waits); err != nil || waits {
			t.Fatalf("after the %s Undo the ferry work waits on the harbour work again (%v)", press, err)
		}
	}
}

func TestUndoKeepsAStatusThatOnlyTheIssuesArchitectMayPutBack(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	renamed := w.fileIssue(t, "Pier work")
	requireCommandStatus(t, "move the ferry work to testing", dispatchRequest(t, w.alice, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]any{"status": "testing"}, ""), http.StatusOK)
	requireCommandStatus(t, "give the ferry work to Legion", dispatchRequest(t, w.alice, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]any{"labels_add": []string{"legion"}}, ""), http.StatusOK)
	path := w.carryOutAll(t, "rename the pier work and move the ferry work back to todo",
		e4Rename(t, renamed, "Renamed pier work"),
		agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]any{"issue": issue, "status": "todo"})})

	words := "kept; Dispatch refused to reverse it: " + issue + " stays todo: only the issue architect's proven session can move it to testing."
	for range 2 {
		undone := w.undo(t, path, http.StatusOK)
		requireUndoField(t, undoLineOf(t, undone, 1), "status", false, words)
		requireUndoField(t, undoLineOf(t, undone, 0), "title", true, "reversed")
		e4IssueTitle(t, w.alice, renamed, "", "Pier work")
	}
}

func TestUndoTriesAgainAReversalWhoseRefusalPassesByItselfAndKeepsOneThatLasts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		code   apicode.Code
		status int
	}{
		{"a contended rank", apicode.RankContended, http.StatusInternalServerError},
		{"a contended parent", apicode.ParentContended, http.StatusInternalServerError},
		{"a full edit queue", apicode.EditQueueFull, http.StatusInternalServerError},
		{"an ended sign-in", apicode.NoIdentity, http.StatusConflict},
		{"a plan that changed", apicode.GoingPlanChanged, http.StatusConflict},
		{"a run that has not ended", apicode.GoingRunNotEnded, http.StatusConflict},
		{"a fault of the server", apicode.InternalError, http.StatusInternalServerError},
		{"a refusal that lasts", apicode.ParentStatusConflict, http.StatusOK},
	} {
		t.Run(strings.ReplaceAll(tc.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			path := w.carryOutAll(t, "rename the ferry work", e4Rename(t, issue, "Renamed ferry work"))
			routes := w.server.goingWrites
			w.answerWritesTo(issue, tc.code.Status(), errorBody{Code: tc.code.Name(), Error: "the write was refused"})
			if tc.status == http.StatusOK {
				for _, key := range []string{"first-undo", "second-undo"} {
					requireUndoField(t, undoLineOf(t, w.undoKeyed(t, path, key, http.StatusOK), 0), "title", false,
						"kept; Dispatch refused to reverse it: the write was refused")
					w.server.goingWrites = routes
					e4IssueTitle(t, w.alice, issue, "", "Renamed ferry work")
				}
				return
			}
			w.undoKeyed(t, path, "first-undo", tc.status)
			e4IssueTitle(t, w.alice, issue, "", "Renamed ferry work")
			w.server.goingWrites = routes
			again := "first-undo"
			if tc.status == http.StatusConflict {
				again = "second-undo"
			}
			requireUndoField(t, undoLineOf(t, w.undoKeyed(t, path, again, http.StatusOK), 0), "title", true, "reversed")
			e4IssueTitle(t, w.alice, issue, "", "Original ferry work")
		})
	}
}
