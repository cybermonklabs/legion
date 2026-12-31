package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The goal view reads Dispatch for the selected plan and the state of its tasks. Every test here
// holds the daemon's own record readable and fails only the Dispatch read, the snapshot it
// answers or the claim read that follows it, so each way the goal view turns a readable record
// into a 502 is named, and the plain record, which every phase worker reads, is shown to answer
// through the same failure.

const (
	goalViewIssue    = "LEGION-208"
	goalViewMember   = "LEGION-209"
	goalViewOutside  = "LEGION-210"
	goalViewProject  = "LEGION"
	goalViewDocument = "0c34d00c-61b9-4844-be6c-1ef49e9b2d8f"
	goalViewRemote   = "192.0.2.1:41000"
	goalViewRoot     = "legion-legion-legion-208-architect"
)

func goalViewState() State {
	return State{Issues: map[string]Issue{
		goalViewIssue: {
			Key: goalViewIssue, Tree: goalViewIssue,
			Plan:  &PlanView{Source: "default"},
			Tasks: []TaskView{{ID: "locally-recorded", State: "running", Role: "tester", Needs: []string{}}},
		},
		goalViewMember: {
			Key: goalViewMember, Tree: goalViewIssue,
			Tasks: []TaskView{{ID: "the-child's-own", State: "running", Role: "implementer", Needs: []string{}}},
		},
		goalViewOutside: {Key: goalViewOutside, Tree: goalViewOutside},
	}}
}

// goalViewSnapshot is the answer Dispatch gives for a selected plan of its own with one task.
func goalViewSnapshot(issue string) dispatch.WorkflowSnapshot {
	return dispatch.WorkflowSnapshot{
		Issue: issue, Project: goalViewProject, Revision: 1,
		Plan: &dispatch.WorkflowPlan{Generation: 1, Source: "owner",
			ArtifactID: new(goalViewDocument), Version: new(7),
			Tasks: []dispatch.WorkflowTask{{ID: "selected", Role: "implementer"}}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: "selected", Key: "plan#selected@1", Role: "implementer", State: "waiting"}},
	}
}

func goalSnapshotAnswer(snapshot dispatch.WorkflowSnapshot) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(snapshot); err != nil {
			panic(err)
		}
	}
}

// goalViewBoard serves the Dispatch workflow route and counts the reads of it.
func goalViewBoard(t *testing.T, answer http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	reads := &atomic.Int32{}
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/workflow") {
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		reads.Add(1)
		answer(w, r)
	}))
	t.Cleanup(board.Close)
	return board, reads
}

// goalTaskRows answers the claim read of readGoalTaskWorkers with no rows, so a test reaches the
// shaping of Dispatch's answer without a Postgres server.
type goalTaskRows struct{}

func (goalTaskRows) Close()                                       {}
func (goalTaskRows) Err() error                                   { return nil }
func (goalTaskRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (goalTaskRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (goalTaskRows) Next() bool                                   { return false }
func (goalTaskRows) Scan(...any) error {
	return errors.New("the goal task claim read answered no rows")
}

func (goalTaskRows) Values() ([]any, error) {
	return nil, errors.New("the goal task claim read answered no rows")
}
func (goalTaskRows) RawValues() [][]byte  { return nil }
func (goalTaskRows) Conn() *pgx.Conn      { return nil }
func (goalTaskRows) TypeMap() *pgtype.Map { return pgtype.NewMap() }

type goalTaskTx struct{ *fakeTx }

func (goalTaskTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return goalTaskRows{}, nil
}

type goalTaskTransactions struct{ tx pgx.Tx }

func (g goalTaskTransactions) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return g.tx, nil
}

func readableTaskClaims() store.TxPool { return goalTaskTransactions{tx: goalTaskTx{&fakeTx{}}} }

func goalViewOptions(state State, board *httptest.Server, transactions store.TxPool, log *lockedLog) Options {
	options := stateOptions(state, nil)
	options.DispatchProject = goalViewProject
	options.Log = slog.New(slog.NewTextHandler(log, nil))
	if transactions != nil {
		options.StateTransactions = transactions
	}
	if board != nil {
		options.Dispatch = dispatch.New(board.URL, DaemonAPIVersion(), board.Client().Transport)
	}
	return options
}

func goalViewHandler(state State, board *httptest.Server, transactions store.TxPool, log *lockedLog) http.Handler {
	return NewServer("127.0.0.1", 8437, goalViewOptions(state, board, transactions, log)).Handler
}

func goalRecord(t *testing.T, handler http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	return asked(t, handler, goalViewRemote, "/legion/v1/issues/"+goalViewIssue+"/record?view=goal", DaemonAPIVersion())
}

func TestThePlainRecordAnswersItsLocalTaskStateWhileTheDispatchReadFails(t *testing.T) {
	t.Parallel()
	board, reads := goalViewBoard(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "the board is down", http.StatusInternalServerError)
	})
	log := &lockedLog{}
	handler := goalViewHandler(goalViewState(), board, readableTaskClaims(), log)

	plain := recordOf(t, handler, goalViewRemote, goalViewIssue, DaemonAPIVersion())

	if !strings.Contains(string(plain), "locally-recorded") {
		t.Fatalf("the plain record = %s, want the task the daemon recorded itself", plain)
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("the plain record read Dispatch %d times, want none", n)
	}
	// The control: the same server and the same Dispatch failure, with the goal view asked.
	if got := goalRecord(t, handler); got.Code != http.StatusBadGateway {
		t.Fatalf("the goal view of the record served %d %s, want 502", got.Code, got.Body)
	}
	if n := reads.Load(); n != 1 {
		t.Errorf("the goal view read Dispatch %d times, want one", n)
	}
	if lines := log.lines("api: record task source failed"); len(lines) != 1 {
		t.Errorf("the log holds %d record task failures, want one: %s", len(lines), log.String())
	}
}

func TestTheGoalViewOfARecordRefusesEveryWayItsDispatchReadCanFail(t *testing.T) {
	t.Parallel()
	missing := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		if _, err := w.Write([]byte(`{"error":"no workflow"}`)); err != nil {
			panic(err)
		}
	}
	otherIssue := goalViewSnapshot(goalViewIssue)
	otherIssue.Issue = goalViewMember
	otherProject := goalViewSnapshot(goalViewIssue)
	otherProject.Project = "OTHER"
	unnamedVersion := goalViewSnapshot(goalViewIssue)
	unnamedVersion.Plan.ArtifactID, unnamedVersion.Plan.Version = nil, nil
	unknownTask := goalViewSnapshot(goalViewIssue)
	unknownTask.Tasks[0].ID, unknownTask.Tasks[0].Key = "ghost", "plan#ghost@1"
	omittedState := goalViewSnapshot(goalViewIssue)
	omittedState.Plan.Tasks = append(omittedState.Plan.Tasks, dispatch.WorkflowTask{ID: "other", Role: "tester"})
	omittedState.Tasks = append(omittedState.Tasks, dispatch.WorkflowTaskSlot{ID: "other", Key: "plan#other@1", Role: "tester"})

	for _, tc := range []struct {
		name         string
		answer       http.HandlerFunc
		unreachable  bool
		transactions store.TxPool
		want         int
		cause        string
	}{
		{
			name:   "Dispatch refuses the workflow read",
			answer: func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) },
			want:   http.StatusBadGateway,
			cause:  "read the selected goal plan of " + goalViewIssue,
		},
		{
			name:        "Dispatch does not answer at all",
			answer:      goalSnapshotAnswer(goalViewSnapshot(goalViewIssue)),
			unreachable: true,
			want:        http.StatusBadGateway,
			cause:       "connection refused",
		},
		{
			name:   "Dispatch answers another issue's workflow",
			answer: goalSnapshotAnswer(otherIssue),
			want:   http.StatusBadGateway,
			cause:  "invalid workflow snapshot for " + goalViewIssue,
		},
		{
			name:   "Dispatch answers another project's workflow",
			answer: goalSnapshotAnswer(otherProject),
			want:   http.StatusBadGateway,
			cause:  "Dispatch returned another issue's goal plan for " + goalViewIssue,
		},
		{
			name:   "Dispatch names no document version for the selected plan",
			answer: goalSnapshotAnswer(unnamedVersion),
			want:   http.StatusBadGateway,
			cause:  "Dispatch did not identify the selected document version for " + goalViewIssue,
		},
		{
			name:   "Dispatch answers a task the selected plan does not hold",
			answer: goalSnapshotAnswer(unknownTask),
			want:   http.StatusBadGateway,
			cause:  "Dispatch returned an unexpected selected goal task " + goalViewIssue + "/ghost",
		},
		{
			name:   "Dispatch omits the state of a selected task",
			answer: goalSnapshotAnswer(omittedState),
			want:   http.StatusBadGateway,
			cause:  "Dispatch omitted 1 selected goal tasks for " + goalViewIssue,
		},
		{
			name:         "the daemon cannot read the goal tasks' claims",
			answer:       goalSnapshotAnswer(goalViewSnapshot(goalViewIssue)),
			transactions: &fakeStateTransactions{tx: &fakeTx{}},
			want:         http.StatusBadGateway,
			cause:        "unexpected query",
		},
		{
			name:   "Dispatch holds no workflow for the issue",
			answer: missing,
			want:   http.StatusOK,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board, _ := goalViewBoard(t, tc.answer)
			if tc.unreachable {
				board.Close()
			}
			transactions := tc.transactions
			if transactions == nil {
				transactions = readableTaskClaims()
			}
			log := &lockedLog{}
			state := goalViewState()
			handler := goalViewHandler(state, board, transactions, log)

			plain := recordOf(t, handler, goalViewRemote, goalViewIssue, DaemonAPIVersion())
			got := goalRecord(t, handler)

			if got.Code != tc.want {
				t.Fatalf("the goal view of the record served %d %s, want %d", got.Code, got.Body, tc.want)
			}
			if tc.want == http.StatusOK {
				if body := strings.TrimSpace(got.Body.String()); body != string(plain) {
					t.Fatalf("the goal view answered %s, want the record the daemon holds locally %s", body, plain)
				}
				if lines := log.lines("api: record task source failed"); len(lines) != 0 {
					t.Errorf("the log holds %d record task failures, want none: %s", len(lines), log.String())
				}
				return
			}
			if !strings.Contains(got.Body.String(), "record task state unavailable") {
				t.Errorf("the refusal = %s, want it to name the task state it could not read", got.Body)
			}
			if lines := log.lines("api: record task source failed", tc.cause); len(lines) != 1 {
				t.Errorf("the log holds %d lines naming %q, want one: %s", len(lines), tc.cause, log.String())
			}
			// The record the daemon holds stays readable through the failure the goal view refuses for.
			if !strings.Contains(string(plain), "locally-recorded") {
				t.Errorf("the plain record = %s, want the task the daemon recorded itself", plain)
			}
			after := recordOf(t, handler, goalViewRemote, goalViewIssue, DaemonAPIVersion())
			if string(after) != string(plain) {
				t.Errorf("the plain record after the refusal = %s, want %s", after, plain)
			}
		})
	}
}

func TestTheGoalViewOfARecordShowsDispatchsSelectedPlan(t *testing.T) {
	t.Parallel()
	board, _ := goalViewBoard(t, goalSnapshotAnswer(goalViewSnapshot(goalViewIssue)))
	log := &lockedLog{}
	handler := goalViewHandler(goalViewState(), board, readableTaskClaims(), log)

	got := goalRecord(t, handler)

	if got.Code != http.StatusOK {
		t.Fatalf("the goal view of the record served %d %s, want 200", got.Code, got.Body)
	}
	var issue Issue
	if err := json.Unmarshal(got.Body.Bytes(), &issue); err != nil {
		t.Fatal(err)
	}
	if issue.Plan == nil || issue.Plan.Document != goalViewDocument || issue.Plan.Version != 7 {
		t.Fatalf("the goal view = %s, want the plan document Dispatch selected", got.Body)
	}
	if len(issue.Tasks) != 1 || issue.Tasks[0].ID != "selected" || issue.Tasks[0].State != "waiting" {
		t.Fatalf("the goal view = %s, want the one task Dispatch holds the state of", got.Body)
	}
}

// goalState calls the route without the state read's credential check: the header that names the
// goal's root is admitted only for a registered claim, whose registration needs the Postgres-backed
// supervisor of the daemon harness.
func goalState(t *testing.T, options Options, root string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/legion/v1/state?view=goal", nil)
	request.Header.Set(stateClaimHeader, root)
	request.Header.Set(pluginContractHeader, strconv.Itoa(DaemonAPIVersion()))
	recorder := httptest.NewRecorder()
	newServer(options).stateRoute(recorder, request)
	return recorder
}

func TestTheGoalStateServesTheTreesGoalViewAndRefusesWhenDispatchFails(t *testing.T) {
	t.Parallel()
	opened := time.Now().UTC().Truncate(time.Second)
	state := goalViewState()
	root := state.Issues[goalViewIssue]
	root.Goal = &GoalView{OpenedAt: opened, NextCheckAt: opened.Add(time.Hour)}
	state.Issues[goalViewIssue] = root

	t.Run("the goal view of the whole tree", func(t *testing.T) {
		t.Parallel()
		withoutAPlan := dispatch.WorkflowSnapshot{Issue: goalViewMember, Project: goalViewProject, Revision: 1}
		board, reads := goalViewBoard(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, goalViewMember) {
				goalSnapshotAnswer(withoutAPlan)(w, r)
				return
			}
			goalSnapshotAnswer(goalViewSnapshot(goalViewIssue))(w, r)
		})
		log := &lockedLog{}

		got := goalState(t, goalViewOptions(state, board, readableTaskClaims(), log), goalViewRoot)

		if got.Code != http.StatusOK {
			t.Fatalf("the goal state served %d %s, want 200", got.Code, got.Body)
		}
		var answer State
		if err := json.Unmarshal(got.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if _, outside := answer.Issues[goalViewOutside]; outside || len(answer.Issues) != 2 {
			t.Fatalf("the goal state holds %d issues, want the two of the root's tree: %s", len(answer.Issues), got.Body)
		}
		shown := answer.Issues[goalViewIssue]
		if shown.Plan == nil || shown.Plan.Document != goalViewDocument || len(shown.Tasks) != 1 ||
			shown.Tasks[0].ID != "selected" {
			t.Fatalf("the root's goal state = %s, want the plan and task Dispatch holds", got.Body)
		}
		if member := answer.Issues[goalViewMember]; len(member.Tasks) != 1 || member.Tasks[0].ID != "the-child's-own" {
			t.Fatalf("the member's goal state = %s, want the tasks the daemon recorded for an issue Dispatch selects no plan of", got.Body)
		}
		if n := reads.Load(); n != 2 {
			t.Errorf("the goal state read Dispatch %d times, want one read for each issue of the tree", n)
		}
	})

	t.Run("Dispatch holds no workflow for one member of the tree", func(t *testing.T) {
		t.Parallel()
		board, _ := goalViewBoard(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, goalViewMember) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				if _, err := w.Write([]byte(`{"error":"no workflow"}`)); err != nil {
					panic(err)
				}
				return
			}
			goalSnapshotAnswer(goalViewSnapshot(goalViewIssue))(w, r)
		})
		log := &lockedLog{}

		got := goalState(t, goalViewOptions(state, board, readableTaskClaims(), log), goalViewRoot)

		if got.Code != http.StatusOK {
			t.Fatalf("the goal state served %d %s, want 200: one member Dispatch holds no workflow for takes the goal state of the whole tree away", got.Code, got.Body)
		}
		var answer State
		if err := json.Unmarshal(got.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		shown := answer.Issues[goalViewIssue]
		if shown.Plan == nil || shown.Plan.Document != goalViewDocument || len(shown.Tasks) != 1 ||
			shown.Tasks[0].ID != "selected" {
			t.Fatalf("the root's goal state = %s, want the plan and task Dispatch holds for it", got.Body)
		}
		if member := answer.Issues[goalViewMember]; len(member.Tasks) != 1 || member.Tasks[0].ID != "the-child's-own" {
			t.Fatalf("the member's goal state = %s, want the tasks the daemon recorded for it", got.Body)
		}
		if lines := log.lines("api: goal task source failed"); len(lines) != 0 {
			t.Errorf("the log holds %d goal task failures, want none: %s", len(lines), log.String())
		}
	})

	t.Run("Dispatch refuses the workflow read", func(t *testing.T) {
		t.Parallel()
		board, _ := goalViewBoard(t, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		})
		log := &lockedLog{}

		got := goalState(t, goalViewOptions(state, board, readableTaskClaims(), log), goalViewRoot)

		if got.Code != http.StatusBadGateway {
			t.Fatalf("the goal state served %d %s, want 502", got.Code, got.Body)
		}
		// The Oh My Pi goal reader (readGoalState in packages/pi-shared/src/goal-context.ts) takes only
		// this body, a 502 with no code and this `error`, as the refusal it reads the root's goal
		// around, and shows its `reason` where the plans and tasks would stand. The members are read
		// in key order, so the root is the one named. The reason gives Dispatch's status, and the log
		// alone keeps the body Dispatch answered.
		if want := `{"error":"goal task state unavailable","reason":"read the selected goal plan of ` + goalViewIssue +
			`: GET /api/v2/issues/` + goalViewIssue + `/workflow: HTTP 500 Internal Server Error"}` + "\n"; got.Body.String() != want {
			t.Errorf("the refusal = %q, want exactly %q", got.Body, want)
		}
		if lines := log.lines("api: goal task source failed", "read the selected goal plan of", "boom"); len(lines) != 1 {
			t.Errorf("the log holds %d goal task failures with Dispatch's answer, want one: %s", len(lines), log.String())
		}
	})

	t.Run("a daemon with no Dispatch serves the state it holds", func(t *testing.T) {
		t.Parallel()
		log := &lockedLog{}

		got := goalState(t, goalViewOptions(state, nil, readableTaskClaims(), log), goalViewRoot)

		if got.Code != http.StatusOK {
			t.Fatalf("the goal state served %d %s, want 200", got.Code, got.Body)
		}
		var answer State
		if err := json.Unmarshal(got.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if shown := answer.Issues[goalViewIssue]; len(shown.Tasks) != 1 || shown.Tasks[0].ID != "locally-recorded" {
			t.Fatalf("the goal state = %s, want the tasks the daemon recorded itself", got.Body)
		}
	})
}
