package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/taskgraph"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pause"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestClaimedDefaultPlanRelaysTheProvenArchitectSession(t *testing.T) {
	t.Parallel()
	const session = "ses-exact-default-plan-architect"
	const attempt = "ef0dc882-ebd1-48c4-8905-adc0abc7a651"
	const issue = custodyTestIssue
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue); err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, issue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken("legion", issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Issue: issue, Tree: issue,
		Role: claim.RoleArchitect, Session: session, Generation: 1, State: supervise.StateReady}); err != nil {
		t.Fatal(err)
	}
	type relay struct {
		PlanAttempt      string              `json:"plan_attempt"`
		ArchitectSession string              `json:"architect_session"`
		Actor            struct{ ID string } `json:"actor"`
	}
	writes := make(chan relay, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("default selection made %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var got relay
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode the default plan relay: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writes <- got
		_ = json.NewEncoder(w).Encode(dispatch.WorkflowPlan{Source: "owner", Generation: 1})
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: records, engine: engine, dispatch: client, dispatchProject: "LEGION", projectID: "legion"}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
		PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", TeamRun: take.TeamRun, Attempt: attempt},
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, Task: "@plan", TaskKey: "@plan", Current: true, TeamRun: take.TeamRun, TeamProject: "LEGION"}},
	}
	defaults := []taskgraph.Role{{Name: "implementer", Type: "implementation"}, {Name: "reviewer", Type: "review"}}
	_ = work.applyTaskSnapshot(ctx, snapshot, client, defaults)
	select {
	case got := <-writes:
		t.Fatalf("default selection wrote before the architect's session was proven: %+v", got)
	default:
	}
	if _, err := st.HoldSessions(ctx, "legion", token, supervise.RecordedHolds(session, "")); err != nil {
		t.Fatal(err)
	}
	ask := dispatch.WorkflowAsk{ID: "3f179884-9fd5-462d-b574-c01c4265fe69", Revision: 5, State: "open", WaitingOn: "human"}
	ask.Link = "dispatch://" + issue + "/ask/" + ask.ID
	snapshot.People = &dispatch.WorkflowPeople{Asks: []dispatch.WorkflowAsk{ask}, Waits: []dispatch.WorkflowWait{{
		ID: "4aec7520-9ab6-4fce-90d0-4e7f8e822512", AskID: ask.ID, Link: ask.Link, AskRevision: ask.Revision, Current: true,
		Declared: &dispatch.WorkflowPeopleSource{EventID: 30, Sequence: 6, Actor: dispatch.Actor{Kind: "session", ID: session}},
	}}}
	if err := work.applyTaskSnapshot(ctx, snapshot, client, defaults); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-writes:
		t.Fatalf("an unanswered issue wait selected a default plan: %+v", got)
	default:
	}
	snapshot.People.Waits[0].Answered = &dispatch.WorkflowPeopleSource{EventID: 32, Sequence: 7, Actor: dispatch.Actor{Kind: "user", ID: "alice"}}
	actor := store.PauseActor{Kind: store.PauseByOperator}
	if _, _, err := st.Pause(ctx, store.PauseRequest{
		Project: "LEGION", By: actor, At: time.Now(), Reason: "hold new native selections while swapping binaries", StopRow: pause.StopRow,
	}); err != nil {
		t.Fatal(err)
	}
	if err := work.applyTaskSnapshot(ctx, snapshot, client, defaults); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-writes:
		t.Fatalf("the paused daemon selected a new native plan: %+v", got)
	default:
	}
	if _, err := st.Resume(ctx, store.ResumeRequest{Project: "LEGION", By: actor, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	recordOutboxWrites(t, st.Pool())
	unselected := snapshot
	unselected.PlanTask, unselected.Attempts, unselected.People = nil, nil, nil
	unchecked := []taskgraph.Role{
		{Name: "implementer", Type: "implementation"},
		{Name: "acceptance", Agent: "owner"},
	}
	for range 2 {
		if err := work.applyTaskSnapshot(ctx, unselected, client, unchecked); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case got := <-writes:
		t.Fatalf("an unchecked default reached Dispatch before plan custody: %+v", got)
	default:
	}
	const reason = "projects.LEGION.default_steps: no task checks implementer. Add a task whose attests names implementer."
	if notices := writtenNotices(t, st.Pool(), issue, "plan-not-taken"); len(notices) != 1 || notices[0].Reason != reason {
		t.Fatalf("notices for the unchecked default = %+v, want one notice with %q", notices, reason)
	}
	if err := work.applyTaskSnapshot(ctx, snapshot, client, defaults); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-writes:
		if got.ArchitectSession != session || got.PlanAttempt != attempt || got.Actor.ID != dispatch.DaemonSession(issue) {
			t.Fatalf("default plan relayed %+v, want exact plan attempt %s and architect %s with the daemon actor", got, attempt, session)
		}
	default:
		t.Fatal("the default plan never reached Dispatch after its architect's session was proven")
	}
}
