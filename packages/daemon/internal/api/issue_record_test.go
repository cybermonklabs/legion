package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

const recordGoldenIssue = "LEGION-208"

func recordAsked(t *testing.T, handler http.Handler, remote, key string, contract int) *httptest.ResponseRecorder {
	t.Helper()
	return asked(t, handler, remote, "/legion/v1/issues/"+key+"/record", contract)
}

func recordOf(t *testing.T, handler http.Handler, remote, key string, contract int) []byte {
	t.Helper()
	recorder := recordAsked(t, handler, remote, key, contract)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the record of %s = %d, want 200; body %s", key, recorder.Code, recorder.Body)
	}
	return []byte(strings.TrimSpace(recorder.Body.String()))
}

func issuesOf(t *testing.T, state []byte) map[string]json.RawMessage {
	t.Helper()
	var body struct {
		Issues map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(state, &body); err != nil {
		t.Fatalf("decode the state %s: %v", state, err)
	}
	if len(body.Issues) == 0 {
		t.Fatalf("the state %s records no issue; this proves nothing", state)
	}
	return body.Issues
}

func TestTheRecordEqualsTheIssuesRecordInTheWholeProjectBody(t *testing.T) {
	t.Parallel()
	handler := stateServer(t, populatedState(t), podClaims(DaemonAPIVersion()))
	issues := issuesOf(t, stateAsked(t, handler, statePodAddr+":41000"))

	for key, inState := range issues {
		t.Run(key, func(t *testing.T) {
			record := recordOf(t, handler, statePodAddr+":41000", key, 0)

			if string(record) != string(inState) {
				t.Errorf("the record of %s = %s,\nwant the record the whole-project body holds %s", key, record, inState)
			}
		})
	}
}

func TestTheRecordIsShapedAsTheIssueInsideTheStateIs(t *testing.T) {
	t.Parallel()
	for _, contract := range SupportedContracts() {
		t.Run(strconv.Itoa(contract), func(t *testing.T) {
			handler := stateServer(t, populatedState(t), podClaims(DaemonAPIVersion()))
			issues := issuesOf(t, stateStating(t, handler, "192.0.2.1:41000", contract))

			for key, inState := range issues {
				record := recordOf(t, handler, "192.0.2.1:41000", key, contract)

				if string(record) != string(inState) {
					t.Errorf("the record of %s at contract %d = %s,\nwant the record the state at that contract holds %s",
						key, contract, record, inState)
				}
			}
		})
	}
}

func TestTheRecordRouteRefusesAnIssueItHoldsNoRecordFor(t *testing.T) {
	t.Parallel()
	const unknown = "LEGION-999"
	handler := stateServer(t, populatedState(t), podClaims(DaemonAPIVersion()))
	if _, recorded := issuesOf(t, stateAsked(t, handler, statePodAddr+":41000"))[unknown]; recorded {
		t.Fatalf("the fixture records %s; this proves nothing", unknown)
	}

	recorder := recordAsked(t, handler, statePodAddr+":41000", unknown, 0)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("the record of an unrecorded issue = %d, want 404; body %s", recorder.Code, recorder.Body)
	}
	var refusal Failure
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal %s: %v", recorder.Body, err)
	}
	if refusal.Code != recordNotFound {
		t.Errorf("the refusal's code = %q, want %q", refusal.Code, recordNotFound)
	}
	if want := "The daemon has no record for " + unknown; refusal.Error != want {
		t.Errorf("the refusal = %q, want the words read_record answers today, %q", refusal.Error, want)
	}
}

func TestTheRecordRouteAnswersACallerNoPodClaims(t *testing.T) {
	t.Parallel()
	handler := stateServer(t, populatedState(t), podClaims(ServingFloor))

	record := recordAsked(t, handler, "192.0.2.1:41000", recordGoldenIssue, 0)

	if record.Code != http.StatusOK {
		t.Fatalf("the record = %d, want 200; body %s", record.Code, record.Body)
	}
	written, err := json.Marshal(populatedState(t).Issues[recordGoldenIssue])
	if err != nil {
		t.Fatalf("marshal the fixture's record: %v", err)
	}
	if got := strings.TrimSpace(record.Body.String()); got != string(written) {
		t.Errorf("the record = %s,\nwant the record this contract writes %s", got, written)
	}
}

func TestTheGoalRecordWorksWithAndWithoutDispatchTaskState(t *testing.T) {
	t.Parallel()
	const remote, document = "192.0.2.1:41000", "0c34d00c-61b9-4844-be6c-1ef49e9b2d8f"
	const workflowPath = "/api/v2/issues/" + recordGoldenIssue + "/workflow"
	pool := testpg.CloneStore(t, "legion_api_test").Pool()
	kept := State{Issues: map[string]Issue{recordGoldenIssue: {
		Key: recordGoldenIssue, Tree: recordGoldenIssue,
		Plan:  &PlanView{Source: "default"},
		Tasks: []TaskView{{ID: "locally-recorded", State: "running", Role: "tester", Needs: []string{}}},
	}}}
	for _, tc := range []struct {
		name, state string
		partial     bool
	}{
		{name: "before Dispatch added task state"},
		{name: "with Dispatch task state", state: "waiting"},
		{name: "with incomplete Dispatch task state", state: "waiting", partial: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := dispatch.WorkflowSnapshot{
				Issue: recordGoldenIssue, Project: "LEGION", Revision: 1,
				Plan: &dispatch.WorkflowPlan{Generation: 1, Source: "owner", ArtifactID: new(document), Version: new(7),
					Tasks: []dispatch.WorkflowTask{{ID: "selected", Role: "implementer"}}},
				Tasks: []dispatch.WorkflowTaskSlot{{ID: "selected", Key: "plan#selected@1", Role: "implementer", State: tc.state}},
			}
			if tc.partial {
				snapshot.Plan.Tasks = append(snapshot.Plan.Tasks, dispatch.WorkflowTask{ID: "other", Role: "tester"})
				snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: "other", Key: "plan#other@1", Role: "tester"})
			}
			board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != workflowPath {
					t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(snapshot); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(board.Close)
			options := stateOptions(kept, nil)
			options.StateTransactions, options.DispatchProject = pool, "LEGION"
			options.Dispatch = dispatch.New(board.URL, DaemonAPIVersion(), board.Client().Transport)
			handler := NewServer("127.0.0.1", 8437, options).Handler
			plain := recordOf(t, handler, remote, recordGoldenIssue, DaemonAPIVersion())
			got := asked(t, handler, remote, "/legion/v1/issues/"+recordGoldenIssue+"/record?view=goal", DaemonAPIVersion())
			if tc.partial {
				if got.Code != http.StatusBadGateway {
					t.Fatalf("partial task projection served %d %s, want 502", got.Code, got.Body)
				}
				return
			}
			if got.Code != http.StatusOK {
				t.Fatalf("record served %d %s, want 200", got.Code, got.Body)
			}
			if tc.state == "" {
				if strings.TrimSpace(got.Body.String()) != string(plain) {
					t.Fatalf("record lost local task data: %s, want %s", got.Body, plain)
				}
				return
			}
			var issue Issue
			if err := json.Unmarshal(got.Body.Bytes(), &issue); err != nil {
				t.Fatal(err)
			}
			if issue.Plan == nil || issue.Plan.Document != document || issue.Plan.Version != 7 ||
				len(issue.Tasks) != 1 || issue.Tasks[0].ID != "selected" || issue.Tasks[0].State != "waiting" {
				t.Fatalf("record does not show the selected Dispatch plan and task: %s", got.Body)
			}
		})
	}
}

func TestHealthNamesTheDaemonsProject(t *testing.T) {
	t.Parallel()
	server := NewServer("127.0.0.1", 8437, Options{
		Steps: config.DesignGateRootIssues.Steps(),
		State: fakeSource{}, StateTransactions: &fakeStateTransactions{tx: &fakeTx{}},
		Project: testProject,
	})
	recorder := httptest.NewRecorder()

	server.Handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("healthz = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var health Health
	if err := json.Unmarshal(recorder.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode the health body %s: %v", recorder.Body, err)
	}
	if health.Status != "ok" || health.Project != testProject {
		t.Errorf("the health body = %+v, want the daemon's own project %q and a status of ok", health, testProject)
	}
}
