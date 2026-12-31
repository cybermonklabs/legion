package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

// goalStateAt calls the goal state route as goalState does, for a caller that states the contract
// given.
func goalStateAt(t *testing.T, options Options, root string, contract int) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/legion/v1/state?view=goal", nil)
	request.Header.Set(stateClaimHeader, root)
	request.Header.Set(pluginContractHeader, strconv.Itoa(contract))
	recorder := httptest.NewRecorder()
	newServer(options).stateRoute(recorder, request)
	return recorder
}

// TestTheGoalStateRefusalNamesItsCauseBesideTheErrorTheGoalReaderMatches: where the goal state of a
// tree cannot take the plans and tasks of an imported issue from Dispatch, its 502 keeps `error`
// exactly as the Oh My Pi goal reader matches it (readGoalState in
// packages/pi-shared/src/goal-context.ts) and adds `reason`, the cause the daemon logs, so the
// architect's goal context can say what stands in the way. Each of the four ways the goal view reads
// no task state of the issue, and a failed read of Dispatch, gives its own reason. A caller below the
// plan-moves entry gets the bare refusal it reads already.
func TestTheGoalStateRefusalNamesItsCauseBesideTheErrorTheGoalReaderMatches(t *testing.T) {
	t.Parallel()
	const imported = ", an issue imported into Dispatch's task workflow"
	reasons := map[string]string{
		"Dispatch holds no workflow for the issue":               "Dispatch holds no workflow for " + goalViewIssue + imported + ": no workflow",
		"Dispatch holds no state for the selected plan's tasks":  "Dispatch omitted 2 selected goal tasks for " + goalViewIssue + imported,
		"Dispatch selects a plan in the earlier step-based form": "Dispatch selected a step-based plan for " + goalViewIssue + imported,
		"the daemon has no Dispatch workflow reader":             "no Dispatch workflow reader is configured for " + goalViewIssue + imported,
		"Dispatch refuses the workflow read":                     "read the selected goal plan of " + goalViewIssue + ": boom",
	}
	cases := append(goalViewTasklessAnswers(), goalViewTasklessAnswer{
		name:   "Dispatch refuses the workflow read",
		answer: func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) },
		cause:  "read the selected goal plan of " + goalViewIssue,
	})
	if len(cases) != len(reasons) {
		t.Fatalf("the test names %d reasons for %d cases; this proves nothing", len(reasons), len(cases))
	}
	for _, tc := range cases {
		reason, named := reasons[tc.name]
		if !named {
			t.Fatalf("the test names no reason for %q", tc.name)
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board, _, _ := goalViewTasklessBoard(t, tc.answer)
			log := &lockedLog{}
			options := goalViewOptions(goalViewImportedState(), board, readableTaskClaims(), log)

			got := goalStateAt(t, options, goalViewRoot, DaemonAPIVersion())
			quoted, err := json.Marshal(reason)
			if err != nil {
				t.Fatal(err)
			}
			want := `{"error":"goal task state unavailable","reason":` + string(quoted) + "}\n"
			if got.Code != http.StatusBadGateway || got.Body.String() != want {
				t.Errorf("the goal state served %d %q, want 502 exactly %q", got.Code, got.Body, want)
			}
			if lines := log.lines("api: goal task source failed", tc.cause); len(lines) != 1 {
				t.Errorf("the log holds %d goal task failures naming %q, want one: %s", len(lines), tc.cause, log.String())
			}

			older := goalStateAt(t, options, goalViewRoot, entryNumber(planMovesContract)-1)
			if want := `{"error":"goal task state unavailable"}` + "\n"; older.Code != http.StatusBadGateway || older.Body.String() != want {
				t.Errorf("the goal state served a caller below plan-moves %d %q, want 502 exactly %q", older.Code, older.Body, want)
			}
		})
	}
}
