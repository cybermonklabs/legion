package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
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

// goalRefusalCanary stands for bytes that only Dispatch's answer holds: the text of a gateway's
// error page, the error text in Dispatch's JSON, or the id Dispatch gives a task. The daemon's log
// keeps them. The goal state's refusal never gives them to its caller.
const goalRefusalCanary = "private-upstream-canary-51c7e0"

// goalRefusalAnswer answers the Dispatch read with the status, content type and body given.
func goalRefusalAnswer(status int, contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		if _, err := w.Write([]byte(body)); err != nil {
			panic(err)
		}
	}
}

// TestTheGoalStateRefusalNamesItsCauseBesideTheErrorTheGoalReaderMatches: where the goal state of a
// tree cannot take the plans and tasks of its issues from Dispatch, its 502 keeps `error` exactly as
// the Oh My Pi goal reader matches it (readGoalState in packages/pi-shared/src/goal-context.ts) and
// adds `reason`, so the architect's goal context can say what stands in the way. Each way the goal
// view refuses gives its own reason, in the daemon's own words. The reason names the issue whose read
// failed, and names no issue where the failed read covers all of them. It holds no bytes of
// Dispatch's answer, such as a gateway's plain-text error page: the daemon's log keeps those. A
// caller below the plan-moves entry gets the bare refusal it reads already.
func TestTheGoalStateRefusalNamesItsCauseBesideTheErrorTheGoalReaderMatches(t *testing.T) {
	t.Parallel()
	const imported = ", an issue imported into Dispatch's task workflow"
	const readFailed = "read the selected goal plan of " + goalViewIssue + ": "
	const workflowRead = "GET /api/v2/issues/" + goalViewIssue + "/workflow: "
	taskless := make(map[string]goalViewTasklessAnswer)
	for _, tc := range goalViewTasklessAnswers() {
		taskless[tc.name] = tc
	}
	used := make(map[string]bool)
	from := func(name string) goalViewTasklessAnswer {
		t.Helper()
		tc, found := taskless[name]
		if !found {
			t.Fatalf("goalViewTasklessAnswers has no answer %q; this proves nothing", name)
		}
		used[name] = true
		return tc
	}
	otherIssue := goalViewSnapshot(goalViewIssue)
	otherIssue.Issue = goalViewMember
	otherProject := goalViewSnapshot(goalViewIssue)
	otherProject.Project = "OTHER"
	unnamedVersion := goalViewSnapshot(goalViewIssue)
	unnamedVersion.Plan.ArtifactID, unnamedVersion.Plan.Version = nil, nil
	unknownTask := goalViewSnapshot(goalViewIssue)
	unknownTask.Tasks[0].ID, unknownTask.Tasks[0].Key = goalRefusalCanary, "plan#"+goalRefusalCanary+"@1"
	omittedState := goalViewSnapshot(goalViewIssue)
	omittedState.Plan.Tasks = append(omittedState.Plan.Tasks, dispatch.WorkflowTask{ID: "other", Role: "tester"})
	omittedState.Tasks = append(omittedState.Tasks, dispatch.WorkflowTaskSlot{ID: "other", Key: "plan#other@1", Role: "tester"})

	cases := []struct {
		name string
		// answer is Dispatch's answer to the workflow read; nil stands for a daemon with no Dispatch
		// workflow reader.
		answer http.HandlerFunc
		// unreachable closes Dispatch before the read.
		unreachable bool
		// transactions serve the claim read; nil stands for a claim read that answers no rows.
		transactions store.TxPool
		// cause is what the log line of the failure holds.
		cause string
		// reason is the whole reason the caller is served.
		reason string
		// issue is the issue the reason names; empty where the reason must name none.
		issue string
		// status is the HTTP status of Dispatch's answer that the reason gives, where it gives one.
		status string
		// upstream says Dispatch's answer holds goalRefusalCanary, which the log keeps.
		upstream bool
	}{
		{
			name:     "Dispatch holds no workflow for the issue",
			answer:   goalRefusalAnswer(http.StatusNotFound, "application/json", `{"error":"no workflow: `+goalRefusalCanary+`"}`),
			cause:    from("Dispatch holds no workflow for the issue").cause,
			reason:   "Dispatch holds no workflow for " + goalViewIssue + imported,
			issue:    goalViewIssue,
			upstream: true,
		},
		{
			name:   "Dispatch holds no state for the selected plan's tasks",
			answer: from("Dispatch holds no state for the selected plan's tasks").answer,
			cause:  from("Dispatch holds no state for the selected plan's tasks").cause,
			reason: "Dispatch omitted 2 selected goal tasks for " + goalViewIssue + imported,
			issue:  goalViewIssue,
		},
		{
			name:   "Dispatch selects a plan in the earlier step-based form",
			answer: from("Dispatch selects a plan in the earlier step-based form").answer,
			cause:  from("Dispatch selects a plan in the earlier step-based form").cause,
			reason: "Dispatch selected a step-based plan for " + goalViewIssue + imported,
			issue:  goalViewIssue,
		},
		{
			name:   "the daemon has no Dispatch workflow reader",
			answer: from("the daemon has no Dispatch workflow reader").answer,
			cause:  from("the daemon has no Dispatch workflow reader").cause,
			reason: "no Dispatch workflow reader is configured for " + goalViewIssue + imported,
			issue:  goalViewIssue,
		},
		{
			name: "Dispatch refuses the workflow read",
			answer: func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "the gateway's page: "+goalRefusalCanary, http.StatusInternalServerError)
			},
			cause:    readFailed + "the gateway's page: " + goalRefusalCanary,
			reason:   readFailed + workflowRead + "HTTP 500 Internal Server Error",
			issue:    goalViewIssue,
			status:   "HTTP 500",
			upstream: true,
		},
		{
			name:        "Dispatch does not answer at all",
			answer:      goalSnapshotAnswer(goalViewSnapshot(goalViewIssue)),
			unreachable: true,
			cause:       "connection refused",
			reason:      readFailed + workflowRead + "connection refused",
			issue:       goalViewIssue,
		},
		{
			name:   "Dispatch answers another issue's workflow",
			answer: goalSnapshotAnswer(otherIssue),
			cause:  "invalid workflow snapshot for " + goalViewIssue,
			reason: readFailed + "no further detail is available",
			issue:  goalViewIssue,
		},
		{
			name:   "Dispatch answers another project's workflow",
			answer: goalSnapshotAnswer(otherProject),
			cause:  "Dispatch returned another issue's goal plan for " + goalViewIssue,
			reason: "Dispatch returned another issue's goal plan for " + goalViewIssue,
			issue:  goalViewIssue,
		},
		{
			name:   "Dispatch names no document version for the selected plan",
			answer: goalSnapshotAnswer(unnamedVersion),
			cause:  "Dispatch did not identify the selected document version for " + goalViewIssue,
			reason: "Dispatch did not identify the selected document version for " + goalViewIssue,
			issue:  goalViewIssue,
		},
		{
			name:     "Dispatch answers a task the selected plan does not hold",
			answer:   goalSnapshotAnswer(unknownTask),
			cause:    "Dispatch returned an unexpected selected goal task " + goalViewIssue + "/" + goalRefusalCanary,
			reason:   "Dispatch returned the state of a task that is not in the selected plan of " + goalViewIssue,
			issue:    goalViewIssue,
			upstream: true,
		},
		{
			name:   "Dispatch omits the state of a selected task",
			answer: goalSnapshotAnswer(omittedState),
			cause:  "Dispatch omitted 1 selected goal tasks for " + goalViewIssue,
			reason: "Dispatch omitted 1 selected goal tasks for " + goalViewIssue,
			issue:  goalViewIssue,
		},
		{
			name:         "the daemon cannot read the goal tasks' claims",
			answer:       goalSnapshotAnswer(goalViewSnapshot(goalViewIssue)),
			transactions: &fakeStateTransactions{tx: &fakeTx{}},
			cause:        "unexpected query",
			reason:       "the daemon could not read the claims of the goal tasks' workers from its database",
		},
	}
	if len(used) != len(taskless) {
		t.Fatalf("the test gives a reason for %d of the %d answers of goalViewTasklessAnswers; this proves nothing", len(used), len(taskless))
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var board *httptest.Server
			if tc.answer != nil {
				board, _ = goalViewBoard(t, tc.answer)
			}
			if tc.unreachable {
				board.Close()
			}
			transactions := tc.transactions
			if transactions == nil {
				transactions = readableTaskClaims()
			}
			log := &lockedLog{}
			options := goalViewOptions(goalViewImportedState(), board, transactions, log)

			got := goalStateAt(t, options, goalViewRoot, DaemonAPIVersion())
			if got.Code != http.StatusBadGateway {
				t.Fatalf("the goal state served %d %q, want 502", got.Code, got.Body)
			}
			var refusal GoalTasksRefusal
			if err := json.Unmarshal(got.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("decode the refusal %q: %v", got.Body, err)
			}
			if strings.Contains(refusal.Reason, goalRefusalCanary) {
				t.Errorf("the reason %q holds bytes of Dispatch's answer (%s), which only the log may hold", refusal.Reason, goalRefusalCanary)
			}
			if tc.issue == "" {
				for key := range goalViewImportedState().Issues {
					if strings.Contains(refusal.Reason, key) {
						t.Errorf("the reason %q names %s, but the failed read covers every issue of the tree", refusal.Reason, key)
					}
				}
			} else if !strings.Contains(refusal.Reason, tc.issue) {
				t.Errorf("the reason %q does not name the issue %s", refusal.Reason, tc.issue)
			}
			if tc.status != "" && !strings.Contains(refusal.Reason, tc.status) {
				t.Errorf("the reason %q does not give Dispatch's status %s", refusal.Reason, tc.status)
			}
			quoted, err := json.Marshal(tc.reason)
			if err != nil {
				t.Fatal(err)
			}
			want := `{"error":"goal task state unavailable","reason":` + string(quoted) + "}\n"
			if got.Body.String() != want {
				t.Errorf("the goal state served %q, want exactly %q", got.Body, want)
			}
			if lines := log.lines("api: goal task source failed", tc.cause); len(lines) != 1 {
				t.Errorf("the log holds %d goal task failures naming %q, want one: %s", len(lines), tc.cause, log.String())
			}
			if lines := log.lines("api: goal task source failed", goalRefusalCanary); tc.upstream && len(lines) != 1 {
				t.Errorf("the log holds %d goal task failures with Dispatch's answer (%s), want one: %s", len(lines), goalRefusalCanary, log.String())
			}

			older := goalStateAt(t, options, goalViewRoot, entryNumber(planMovesContract)-1)
			if want := `{"error":"goal task state unavailable"}` + "\n"; older.Code != http.StatusBadGateway || older.Body.String() != want {
				t.Errorf("the goal state served a caller below plan-moves %d %q, want 502 exactly %q", older.Code, older.Body, want)
			}
		})
	}
}
