package api

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

const architectToken = claim.Token("legion-legion-legion-208-architect")

func spawnBody() SpawnRequest {
	return SpawnRequest{Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleArchitect, Prompt: "Reply ready and wait."}
}

func TestOperatorRoutesRefuseAnythingButTheOperatorBearer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	routes := []struct{ method, target string }{
		{http.MethodPost, "/legion/v1/operator/claims"},
		{http.MethodGet, "/legion/v1/operator/claims"},
		{http.MethodPost, "/legion/v1/operator/claims/" + string(architectToken) + "/deliver"},
		{http.MethodPost, "/legion/v1/operator/claims/" + string(architectToken) + "/stop"},
		{http.MethodPost, "/legion/v1/operator/claims/" + string(architectToken) + "/retry"},
		{http.MethodPost, "/legion/v1/operator/claims/" + string(architectToken) + "/release-names"},
		{http.MethodPost, "/legion/v1/operator/claims/" + string(architectToken) + "/close"},
		{http.MethodPost, "/legion/v1/operator/project/pause"},
		{http.MethodPost, "/legion/v1/operator/project/resume"},
		{http.MethodPost, ProjectReleaseRoute},
		{http.MethodGet, ProjectReleaseRoute},
	}
	for _, route := range routes {
		for name, header := range map[string]http.Header{
			"no bearer":       nil,
			"another scheme":  {"Authorization": {"Basic " + testOperatorToken}},
			"the wrong token": {"Authorization": {"Bearer not-the-operator"}},
			"a prefix of it":  {"Authorization": {"Bearer " + testOperatorToken[:5]}},
			"an empty bearer": {"Authorization": {"Bearer "}},
		} {
			t.Run(route.method+" "+route.target+"/"+name, func(t *testing.T) {
				wantRefusal(t, h.request(route.method, route.target, spawnBody(), header), http.StatusForbidden,
					"Invalid operator token")
			})
		}
	}
	if calls := h.runtime.Calls(); len(calls) != 0 {
		t.Fatalf("refused operator requests reached the runtime: %v", h.runtime.Methods())
	}
}

func TestOperatorRoutesAreClosedWithoutAnOperatorToken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, Steps: config.DesignGateRootIssues.Steps()}).Handler

	for _, header := range []http.Header{nil, {"Authorization": {"Bearer "}}} {
		wantRefusal(t, h.request(http.MethodGet, "/legion/v1/operator/claims", nil, header), http.StatusForbidden,
			"Invalid operator token")
	}
}

func TestSpawnCreatesTheClaimQueuesItsTaskAndLaunchesIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	body := spawnBody()
	body.Task = "Say hello."

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", body)

	if recorder.Code != http.StatusCreated {
		t.Fatalf("spawn = %d, want 201; body %s", recorder.Code, recorder.Body)
	}
	var got OperatorClaim
	decodeInto(t, recorder, &got)
	if got.Token != architectToken || got.Tree != "LEGION-208" || got.Issue != "LEGION-208" ||
		got.Role != claim.RoleArchitect || got.Generation != 1 || got.State != string(ClaimStarting) || got.InTurn {
		t.Fatalf("spawn answered %+v, want the architect claim launched at generation 1, starting and in no turn", got)
	}
	if got.Locator == nil || got.Locator.Claim != architectToken {
		t.Fatalf("spawn answered locator %+v, want the launch's", got.Locator)
	}
	if got.Pending == nil || got.Pending.Task != "Say hello." || got.Pending.DeliveredAt != nil {
		t.Fatalf("spawn answered pending %+v, want the task queued and not yet sent", got.Pending)
	}
	spawns := h.runtime.CallsOf("Spawn")
	if len(spawns) != 1 || spawns[0].Spec.Claim != architectToken || spawns[0].Spec.Project != testProject {
		t.Fatalf("spawns = %+v, want one launch of %s in project %s", spawns, architectToken, testProject)
	}
	if h.supervisor.prompts[architectToken] != body.Prompt {
		t.Errorf("the role prompt handed to the supervisor = %q, want %q", h.supervisor.prompts[architectToken], body.Prompt)
	}
	if stored := h.stored(architectToken); stored.State != supervise.StateLaunching || stored.Pending == nil {
		t.Errorf("stored %+v, want the launched claim with its task", stored)
	}
}

func TestTheOperatorsSpawnLaunchesWhileTheWakeQueueIsSpent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	limiter := wakepace.New(1, 1, nil)
	clock := stillClock{}
	limiter.Reserve(clock.Now())
	pacer := supervise.NewPacer(limiter, clock)
	if waiting := pacer.Join(wakepace.Second); !waiting.Estimate().After(clock.Now()) {
		t.Fatalf("the pacer lets a place out at %s over a spent queue, want a moment after %s", waiting.Estimate(), clock.Now())
	}
	h.supervisor.deps.WakePace = supervise.WakePace{Pacer: pacer, Interval: limiter.Interval(), Rate: 1, Burst: 1}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())

	if recorder.Code != http.StatusCreated {
		t.Fatalf("spawn = %d, want 201; body %s", recorder.Code, recorder.Body)
	}
	var got OperatorClaim
	decodeInto(t, recorder, &got)
	if got.State != string(ClaimStarting) || got.Locator == nil {
		t.Fatalf("spawn answered %s recording %+v, want %s (written launching) recording the process it launched",
			got.State, got.Locator, ClaimStarting)
	}
	if spawns := h.runtime.CallsOf("Spawn"); len(spawns) != 1 || spawns[0].Spec.Claim != architectToken {
		t.Fatalf("spawns = %+v, want the one launch the route made inside the request", spawns)
	}
}

func TestSpawnRefusesARequestItCannotName(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, testCase := range []struct {
		name, wantMessage string
		mutate            func(*SpawnRequest)
	}{
		{"no tree", "tree is required", func(r *SpawnRequest) { r.Tree = "" }},
		{"an issue that is not a key", `issue "legion-208" is not an issue key`, func(r *SpawnRequest) { r.Issue = "legion-208" }},
		{"a tree that is not a key", `tree "208" is not an issue key`, func(r *SpawnRequest) { r.Tree = "208" }},
		{"a role no agent holds", `role "controller" is not one the operator spawns (architect, planner, implementer, tester, reviewer, merger)`, func(r *SpawnRequest) { r.Role = "controller" }},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			body := spawnBody()
			testCase.mutate(&body)
			recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", body)
			wantRefusal(t, recorder, http.StatusBadRequest, testCase.wantMessage)
		})
	}
	if calls := h.runtime.Calls(); len(calls) != 0 {
		t.Fatalf("a refused spawn reached the runtime: %v", h.runtime.Methods())
	}
}

func TestSpawnRefusesARoleThatIsNoneOfLegionsSix(t *testing.T) {
	for _, tc := range []struct {
		name    string
		role    claim.Role
		refusal string
	}{
		{"a role of a step that is no claim's", "acceptance",
			`role "acceptance" is not one the operator spawns (architect, planner, implementer, tester, reviewer, merger)`},
		{"a role an issue's plan may define", "checker",
			`role "checker" is not one the operator spawns (architect, planner, implementer, tester, reviewer, merger)`},
		{"the control: Legion's tester", claim.RoleTester, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessDeps(t, true)
			body := spawnBody()
			body.Role = tc.role
			noDraw := func(context.Context, pgx.Tx) error { return nil }
			if _, err := h.store.OpenOperatorTreeLifecycle(t.Context(), testProject, body.Tree, noDraw); err != nil {
				t.Fatalf("open the tree for the worker: %v", err)
			}
			recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", body)
			if tc.refusal == "" {
				if recorder.Code != http.StatusCreated {
					t.Fatalf("spawn of %s = %d, want 201; body %s", tc.role, recorder.Code, recorder.Body)
				}
				return
			}
			wantRefusal(t, recorder, http.StatusBadRequest, tc.refusal)
			token, err := claim.NewToken(testProject, body.Issue, tc.role)
			if err != nil {
				t.Fatal(err)
			}
			if _, found := h.supervisor.Machine(token); found {
				t.Fatalf("a refused spawn wrote the claim %s", token)
			}
			if calls := h.runtime.Calls(); len(calls) != 0 {
				t.Fatalf("a refused spawn reached the runtime: %v", h.runtime.Methods())
			}
		})
	}
}

func TestSpawnOfALaunchedClaimIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); recorder.Code != http.StatusCreated {
		t.Fatalf("first spawn = %d; body %s", recorder.Code, recorder.Body)
	}

	wantRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()), http.StatusConflict,
		"spawn refused: the claim is launching (the claim is already launched)")
	if spawns := h.runtime.CallsOf("Spawn"); len(spawns) != 1 {
		t.Fatalf("spawns = %d, want the refused one to launch nothing", len(spawns))
	}
}

func TestDeliverQueuesATaskOnTheClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/deliver",
		DeliverRequest{Task: "Review the plan."})

	if recorder.Code != http.StatusOK {
		t.Fatalf("deliver = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var got OperatorClaim
	decodeInto(t, recorder, &got)
	if got.Pending == nil || got.Pending.Task != "Review the plan." {
		t.Fatalf("deliver answered pending %+v, want the task", got.Pending)
	}
	if stored, found, err := h.store.ReadClaim(h.ctx, architectToken); err != nil || !found || stored.Pending == nil || stored.Pending.Reason != "operator task" {
		t.Fatalf("the stored task = %+v (found %t, %v), want it to name the operator as its reason", stored.Pending, found, err)
	}

	wantRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/deliver",
		DeliverRequest{Task: "Another."}), http.StatusConflict,
		"deliver refused: a delivery is already pending")
	recorder = h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/deliver", DeliverRequest{})
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "task is required") {
		t.Fatalf("deliver of no task = %d %s, want 400 naming task", recorder.Code, recorder.Body)
	}
}

func TestStopDrivesTheClaimsMachine(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	route := func(token claim.Token, action string) string {
		return "/legion/v1/operator/claims/" + string(token) + "/" + action
	}
	h.ready(architectToken, "ses_architect", 1)

	worker := spawnBody()
	worker.Issue, worker.Role = "LEGION-209", claim.RoleImplementer
	h.operator(http.MethodPost, "/legion/v1/operator/claims", worker)
	workerToken, err := claim.NewToken("legion", worker.Issue, worker.Role)
	if err != nil {
		t.Fatal(err)
	}
	recorder := h.operator(http.MethodPost, route(workerToken, "stop"), nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("stop = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var got OperatorClaim
	decodeInto(t, recorder, &got)
	if got.State != string(supervise.StateQueued) {
		t.Fatalf("stop answered state %s, want %s", got.State, supervise.StateQueued)
	}
	if releases := h.runtime.CallsOf("Release"); len(releases) != 1 || releases[0].Released.Claim != workerToken {
		t.Fatalf("after the stop the runtime released %+v, want %s alone", releases, workerToken)
	}
	recorder = h.operator(http.MethodPost, route(architectToken, "stop"), nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("stop of the root = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	decodeInto(t, recorder, &got)
	if got.State != string(supervise.StateQueued) {
		t.Fatalf("stop of the root answered state %s, want %s", got.State, supervise.StateQueued)
	}
	if releases := h.runtime.CallsOf("Release"); len(releases) != 2 || releases[1].Released.Claim != architectToken {
		t.Errorf("after the root's stop the runtime released %+v, want the worker, then %s", releases, architectToken)
	}

	for _, action := range []string{"deliver", "stop", "retry", "close"} {
		wantRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims/legion-legion-legion-1-tester/"+action,
			DeliverRequest{Task: "x"}), http.StatusNotFound, "no claim legion-legion-legion-1-tester")
	}
}

func TestTheOperatorsRetryRelaunchesAFailedClaimOnItsKeptSessionWithFreshBudgets(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	h.ready(architectToken, "ses_architect", 1)
	refused := fake.SpawnResult{Err: errors.New("the runtime refused the relaunch")}
	h.runtime.ScriptResume(refused, refused)
	machine, _ := h.supervisor.Machine(architectToken)
	gone := runtime.Observation{Locator: *machine.Claim().Locator, Kind: runtime.Gone}
	if err := machine.Handle(h.ctx, supervise.RuntimeObservation{Observation: gone}); err == nil {
		t.Fatal("the relaunches the runtime refused answered no error")
	}
	failed := h.stored(architectToken)
	if failed.State != supervise.StateFailed || failed.Budgets.LaunchFailures != 3 || failed.SessionFile != "/sessions/ses_architect.jsonl" {
		t.Fatalf("stored %+v, want the architect failed with its launch budget spent and its session file kept", failed)
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/retry", nil)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("retry of the failed claim = %d, want 202: it is answered once its start is written launching; body %s", recorder.Code, recorder.Body)
	}
	var got OperatorClaim
	decodeInto(t, recorder, &got)
	if got.State != string(ClaimStarting) || got.Generation != failed.Generation+1 ||
		got.Budgets != (BudgetsView{}) || got.SessionFile != failed.SessionFile {
		t.Fatalf("retry answered %+v, want the claim starting (written launching) at generation %d with fresh budgets on %s",
			got, failed.Generation+1, failed.SessionFile)
	}
	startEnded(h, architectToken)
	resumes := h.runtime.CallsOf("Resume")
	if last := resumes[len(resumes)-1]; last.Spec.ResumeSessionFile != failed.SessionFile || last.Spec.Generation != got.Generation {
		t.Fatalf("the retry's launch resumed %q at generation %d, want %q at %d",
			last.Spec.ResumeSessionFile, last.Spec.Generation, failed.SessionFile, got.Generation)
	}

	h.ready(architectToken, "ses_architect", got.Generation)

	live := h.stored(architectToken)
	if live.State != supervise.StateReady || live.Session != "ses_architect" || live.SessionFile != failed.SessionFile ||
		live.Budgets != (supervise.Budgets{}) {
		t.Fatalf("stored %+v, want the architect ready on its kept session with fresh budgets", live)
	}
}

func TestTheOperatorsFreshSessionRetryOfAFailedArchitectSpawnsAFreshSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	h.ready(architectToken, "ses_architect", 1)
	refused := fake.SpawnResult{Err: errors.New("the session table holds no such session")}
	h.runtime.ScriptResume(refused, refused)
	machine, _ := h.supervisor.Machine(architectToken)
	if err := machine.Handle(h.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone,
	}}); err == nil {
		t.Fatal("the missing-session relaunches answered no error")
	}
	if failed := h.stored(architectToken); failed.State != supervise.StateFailed || failed.SessionFile == "" {
		t.Fatalf("failed claim = %+v, want failed with its session recorded", failed)
	}

	retried := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/retry", RetryRequest{FreshSession: true})
	if retried.Code != http.StatusAccepted {
		t.Fatalf("retry --fresh-session = %d, want 202: it is answered once its start is written launching; body %s", retried.Code, retried.Body)
	}
	startEnded(h, architectToken)
	if spawns := h.runtime.CallsOf("Spawn"); len(spawns) != 2 || spawns[1].Spec.ResumeSessionFile != "" {
		t.Fatalf("spawns after retry = %+v, want the retry to spawn a fresh session", spawns)
	}
}

func TestTheOperatorsRetryOfAClaimThatHasNotFailedIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	h.ready(architectToken, "ses_architect", 1)
	route := func(token claim.Token, action string) string {
		return "/legion/v1/operator/claims/" + string(token) + "/" + action
	}

	for _, step := range []struct {
		state   supervise.ClaimState
		token   claim.Token
		reach   func(t *testing.T, h *harness, token claim.Token)
		refusal string
	}{
		{supervise.StateReady, architectToken, nil, "retry refused: the claim is ready (the claim has not failed)"},
	} {
		if step.reach != nil {
			step.reach(t, h, step.token)
		}
		before, calls := h.stored(step.token), len(h.runtime.Calls())
		if before.State != step.state {
			t.Fatalf("%s is %s, want %s before its retry", step.token, before.State, step.state)
		}

		wantRefusal(t, h.operator(http.MethodPost, route(step.token, "retry"), nil), http.StatusConflict, step.refusal)

		after := h.stored(step.token)
		if after.State != before.State || after.Generation != before.Generation || after.Budgets != before.Budgets ||
			after.SessionFile != before.SessionFile {
			t.Errorf("the refused retry moved %s: %+v -> %+v", step.token, before, after)
		}
		if got := h.runtime.Calls()[calls:]; len(got) != 0 {
			t.Errorf("the refused retry of the %s claim asked the runtime %+v", step.state, got)
		}
	}
}

func TestTheOperatorsRetryOfAFailedPhaseWorkerWithNoRecordsRelaunchesIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	refused := fake.SpawnResult{Err: errors.New("the runtime refused the launch")}
	h.runtime.ScriptSpawn(refused, refused, refused)
	worker := spawnBody()
	worker.Issue, worker.Role = "LEGION-209", claim.RoleImplementer
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", worker); recorder.Code != http.StatusInternalServerError {
		t.Fatalf("spawn of a worker whose every launch the runtime refused = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
	workerToken, err := claim.NewToken(testProject, worker.Issue, worker.Role)
	if err != nil {
		t.Fatal(err)
	}
	before, spawns := h.stored(workerToken), len(h.runtime.CallsOf("Spawn"))
	if before.State != supervise.StateFailed {
		t.Fatalf("the worker is %s, want failed before its retry", before.State)
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(workerToken)+"/retry", nil)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("retry of a failed worker = %d, want 202: it is answered once its start is written launching; body %s", recorder.Code, recorder.Body)
	}
	startEnded(h, workerToken)
	if after := h.stored(workerToken); after.State != supervise.StateLaunching || after.Budgets != (supervise.Budgets{}) {
		t.Errorf("the retried worker is %+v, want a launching claim with fresh budgets", after)
	}
	if got := len(h.runtime.CallsOf("Spawn")); got != spawns+1 {
		t.Errorf("the retry made %d spawns, want one more than the %d before it", got, spawns)
	}
}

type heldRetrier struct {
	factRecorder
	lingers bool
}

func (r *heldRetrier) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	result, err := r.factRecorder.Apply(ctx, tx, fact)
	retry, ok := fact.(intake.RetryOrEscalate)
	if err != nil || result.Refusal != nil || !ok || retry.Decision != intake.RetryDecision || r.lingers {
		return result, err
	}
	records := record.NewStore()
	issue, err := records.Issue(ctx, tx, retry.Issue)
	if err != nil || issue == nil || issue.Phase != phase.Held || issue.Hold == nil {
		return result, err
	}
	_, err = recordtest.SeedAt(ctx, tx, records, *issue, issue.Hold.From)
	return result, err
}

func heldIssue(t *testing.T, h *harness, from phase.Phase) {
	t.Helper()
	parent := "LEGION-208"
	recordtest.Seed(t, h.store.Pool(), record.Issue{
		Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject,
		Title: "LEGION-209", Parent: &parent, Hold: &record.Hold{From: from}, Generation: 1, Status: "in_progress",
	}, phase.Held)
}

func failedPhaseWorker(t *testing.T, handler intake.Handler, role claim.Role) (*harness, claim.Token) {
	t.Helper()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store, Handlers: []intake.Handler{handler},
	}).Handler
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	refused := fake.SpawnResult{Err: errors.New("the runtime refused the launch")}
	h.runtime.ScriptSpawn(refused, refused, refused)
	worker := spawnBody()
	worker.Issue, worker.Role = "LEGION-209", role
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", worker); recorder.Code != http.StatusInternalServerError {
		t.Fatalf("spawn of a worker whose every launch the runtime refused = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
	token, err := claim.NewToken(testProject, worker.Issue, worker.Role)
	if err != nil {
		t.Fatal(err)
	}
	return h, token
}

func TestTheOperatorsRetryOfAFailedPhaseWorkerOnAHeldIssueRetriesThePhase(t *testing.T) {
	t.Parallel()
	facts := &heldRetrier{}
	h, workerToken := failedPhaseWorker(t, facts, claim.RoleImplementer)
	heldIssue(t, h, phase.Implementing)
	calls := len(h.runtime.Calls())

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(workerToken)+"/retry", nil)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("retry of a failed worker on a held issue = %d, want 202; body %s", recorder.Code, recorder.Body)
	}
	var got OperatorClaim
	decodeInto(t, recorder, &got)
	if got.Token != workerToken || got.State != string(ClaimFailedToStart) {
		t.Errorf("retry answered %+v, want the worker as it is, failed to start, until the phase's start runs", got)
	}
	applied := facts.recorded()
	if len(applied) != 1 {
		t.Fatalf("the retry applied %d facts, want the held phase's retry alone: %#v", len(applied), applied)
	}
	if fact, ok := applied[0].(intake.RetryOrEscalate); !ok || fact.Issue != "LEGION-209" || fact.Decision != intake.RetryDecision {
		t.Errorf("the retry applied %#v, want RetryOrEscalate{LEGION-209, retry}", applied[0])
	}
	if got := h.runtime.Calls()[calls:]; len(got) != 0 {
		t.Errorf("the route asked the runtime %+v itself, want the phase's start to", got)
	}

	heldIssue(t, h, phase.Implementing)
	facts.refusal = &intake.Refusal{Status: http.StatusConflict, Message: "LEGION-209 is not held"}
	wantRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(workerToken)+"/retry", nil), http.StatusConflict, "LEGION-209 is not held")
}

func TestTheOperatorsRetryOfAHeldPhaseThatStaysHeldIsRefused(t *testing.T) {
	t.Parallel()
	facts := &heldRetrier{lingers: true}
	h, workerToken := failedPhaseWorker(t, facts, claim.RoleImplementer)
	heldIssue(t, h, phase.Implementing)

	wantRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(workerToken)+"/retry", nil), http.StatusConflict,
		"LEGION-209 is still held after the retry of its phase implementing, so nothing relaunched "+string(workerToken)+": its tree lingers, and a lingering tree's members stay where they stood")
	if applied := facts.recorded(); len(applied) != 1 {
		t.Errorf("the retry applied %#v, want the held phase's retry alone", applied)
	}
}

type childrenWaiter struct {
	factRecorder
}

func (r *childrenWaiter) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	result, err := r.factRecorder.Apply(ctx, tx, fact)
	retry, ok := fact.(intake.RetryOrEscalate)
	if err != nil || result.Refusal != nil || !ok || retry.Decision != intake.RetryDecision {
		return result, err
	}
	records := record.NewStore()
	issue, err := records.Issue(ctx, tx, retry.Issue)
	if err != nil || issue == nil || issue.Phase != phase.Held || issue.Hold == nil {
		return result, err
	}
	waited := time.Date(2026, 11, 15, 1, 0, 0, 0, time.UTC)
	issue.ChildrenWait = &record.ChildrenWait{Start: issue.Hold.From, Task: "Continue LEGION-209. Phase: implementing.",
		Reason: "retry held phase, while these Dispatch children of LEGION-209 were open: LEGION-301 (todo)", Since: waited}
	issue.ChildrenWaitedAt = &waited
	_, err = recordtest.SeedAt(ctx, tx, records, *issue, phase.AwaitingChildren)
	return result, err
}

func TestTheOperatorsRetryThatMovesTheIssueToAwaitingChildrenSaysItWaits(t *testing.T) {
	t.Parallel()
	const pastImplementing = "the daemon takes it back by itself to the first step of its walk after implementing, where that step stands at or before that start (testing on today's line)," +
		" or to that start where the walk holds none or its pull request merged during the wait (a merge into another issue's branch is no merge of it),"
	for _, tc := range []struct {
		role claim.Role
		from phase.Phase
		back string
	}{
		{role: claim.RoleImplementer, from: phase.Implementing, back: "the daemon goes back to that start by itself"},
		{role: claim.RoleTester, from: phase.Testing, back: pastImplementing},
		{role: claim.RoleReviewer, from: phase.Reviewing, back: pastImplementing},
	} {
		t.Run(string(tc.from), func(t *testing.T) {
			facts := &childrenWaiter{}
			h, workerToken := failedPhaseWorker(t, facts, tc.role)
			heldIssue(t, h, tc.from)

			wantRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(workerToken)+"/retry", nil), http.StatusConflict,
				"LEGION-209 waits on its open children after the retry of its phase "+string(tc.from)+", so no phase of it was started for "+string(workerToken)+
					": the retry moved it to awaiting_children, holding the start of "+string(tc.from)+
					" (retry held phase, while these Dispatch children of LEGION-209 were open: LEGION-301 (todo)), and "+tc.back+
					" once no Dispatch child of LEGION-209 is open")
			if applied := facts.recorded(); len(applied) != 1 {
				t.Errorf("the retry applied %#v, want the held phase's retry alone", applied)
			}
		})
	}
}

func TestTheOperatorsRetryOfAFailedPhaseWorkerHeldForAnotherRoleStartsNoPhase(t *testing.T) {
	t.Parallel()
	facts := &heldRetrier{}
	h, workerToken := failedPhaseWorker(t, facts, claim.RoleImplementer)
	heldIssue(t, h, phase.Testing)
	spawns := len(h.runtime.CallsOf("Spawn"))

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(workerToken)+"/retry", nil)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("retry of a worker held for the tester's phase = %d, want 202: it is answered once its start is written launching; body %s", recorder.Code, recorder.Body)
	}
	startEnded(h, workerToken)
	if applied := facts.recorded(); len(applied) != 0 {
		t.Errorf("the retry applied %#v, want nothing: the issue is held for the tester", applied)
	}
	if got := len(h.runtime.CallsOf("Spawn")); got != spawns+1 {
		t.Errorf("the retry made %d spawns, want one more than the %d before it", got, spawns)
	}
}

type phaseRestarter struct{ factRecorder }

func workingIssue(t *testing.T, h *harness, at phase.Phase) {
	t.Helper()
	parent := "LEGION-208"
	h.recordIssue(record.Issue{
		Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject,
		Title: "LEGION-209", Parent: &parent, Phase: at, Generation: 1, Status: "in_progress",
	})
}

func stoppedImplementer(t *testing.T, handler intake.Handler) (*harness, claim.Token) {
	t.Helper()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store, Handlers: []intake.Handler{handler},
	}).Handler
	token, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	h.ready(token, "ses_implementer", 1)
	workingIssue(t, h, phase.Implementing)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if got := h.stored(token); got.State != supervise.StateQueued || got.Session != "ses_implementer" {
		t.Fatalf("the stopped worker is %s on session %q, want it queued on ses_implementer", got.State, got.Session)
	}
	return h, token
}

func TestTheOperatorsRetryOfAStoppedPhaseWorkerRestartsItsPhase(t *testing.T) {
	t.Parallel()
	facts := &phaseRestarter{}
	h, workerToken := stoppedImplementer(t, facts)
	calls := len(h.runtime.Calls())

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(workerToken)+"/retry", nil)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("retry of a stopped worker = %d, want 202; body %s", recorder.Code, recorder.Body)
	}
	var got OperatorClaim
	decodeInto(t, recorder, &got)
	if got.Token != workerToken || got.State != string(supervise.StateQueued) {
		t.Errorf("retry answered %+v, want the worker as it is until the phase's start runs", got)
	}
	applied := facts.recorded()
	if len(applied) != 1 {
		t.Fatalf("the retry applied %d facts, want the phase's restart alone: %#v", len(applied), applied)
	}
	if fact, ok := applied[0].(intake.RestartPhase); !ok || fact.Issue != "LEGION-209" || fact.Role != claim.RoleImplementer {
		t.Errorf("the retry applied %#v, want RestartPhase{LEGION-209, implementer}", applied[0])
	}
	if after := h.stored(workerToken); after.Session != "ses_implementer" {
		t.Errorf("the retry left session %q on the claim, want the recorded one: no --fresh-session was asked for", after.Session)
	}
	if got := h.runtime.Calls()[calls:]; len(got) != 0 {
		t.Errorf("the route asked the runtime %+v itself, want the phase's start to", got)
	}
}

func TestTheOperatorsFreshSessionRetryForgetsTheSession(t *testing.T) {
	t.Parallel()
	facts := &phaseRestarter{}
	h, workerToken := stoppedImplementer(t, facts)

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(workerToken)+"/retry", RetryRequest{FreshSession: true})

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("fresh-session retry = %d, want 202; body %s", recorder.Code, recorder.Body)
	}
	after := h.stored(workerToken)
	if after.Session != "" || after.SessionFile != "" {
		t.Errorf("the fresh-session retry left session %q (%q) on the claim, want both forgotten", after.Session, after.SessionFile)
	}
	if applied := facts.recorded(); len(applied) != 1 {
		t.Fatalf("the fresh-session retry applied %#v, want the phase's restart alone", applied)
	}
}

type sessionAtApply struct {
	phaseRestarter
	read func() supervise.Claim
	seen string
	saw  bool
}

func (r *sessionAtApply) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	r.seen, r.saw = r.read().Session, true
	return r.phaseRestarter.Apply(ctx, tx, fact)
}

func TestTheOperatorsFreshSessionRetryForgetsTheSessionBeforeTheRestartIsApplied(t *testing.T) {
	t.Parallel()
	facts := &sessionAtApply{}
	h, workerToken := stoppedImplementer(t, facts)
	m, ok := h.supervisor.Machine(workerToken)
	if !ok {
		t.Fatalf("the supervisor holds no machine for %s", workerToken)
	}
	facts.read = m.Claim

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(workerToken)+"/retry", RetryRequest{FreshSession: true})

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("fresh-session retry = %d, want 202; body %s", recorder.Code, recorder.Body)
	}
	if !facts.saw {
		t.Fatal("the fresh-session retry applied no fact at all")
	}
	if facts.seen != "" {
		t.Errorf("the phase's restart was applied while the claim still recorded session %q, want the forget before the fact: the lane the fact wakes would relaunch that session", facts.seen)
	}
}

func TestAnOperatorRetryOfAStoppedArchitectRelaunchesItThroughItsMachine(t *testing.T) {
	t.Parallel()
	facts := &phaseRestarter{}
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store, Handlers: []intake.Handler{facts},
	}).Handler
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	sub := spawnBody()
	sub.Issue = "LEGION-209"
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", sub); recorder.Code != http.StatusCreated {
		t.Fatalf("spawn the sub-architect = %d, want 201; body %s", recorder.Code, recorder.Body)
	}
	token := freshSessionToken(t, sub.Issue, sub.Role)
	h.ready(token, "ses_sub_architect", 1)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	workingIssue(t, h, phase.Admitted)
	resumes := len(h.runtime.CallsOf("Resume"))

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("retry of a stopped architect = %d, want 202: it is answered once its start is written launching; body %s", recorder.Code, recorder.Body)
	}
	startEnded(h, token)
	if applied := facts.recorded(); len(applied) != 0 {
		t.Errorf("the retry applied %#v, want nothing: no phase start reaches an architect", applied)
	}
	if after := h.stored(token); after.State != supervise.StateLaunching || after.Budgets != (supervise.Budgets{}) {
		t.Errorf("the retried architect is %+v, want a launching claim with fresh budgets", after)
	}
	if got := len(h.runtime.CallsOf("Resume")); got != resumes+1 {
		t.Errorf("the retry made %d resumes, want one more than the %d before it", got, resumes)
	}
}

func TestTheOperatorClosesATreeNoWorkflowIssueBacks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		reach    func(t *testing.T, h *harness)
		releases int
	}{
		{"launching", func(*testing.T, *harness) {}, 1},
		{"already closed", func(t *testing.T, h *harness) {
			if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil); recorder.Code != http.StatusOK {
				t.Fatalf("first close = %d; body %s", recorder.Code, recorder.Body)
			}
		}, 2},
		{"its session ended", func(t *testing.T, h *harness) {
			h.ready(architectToken, "ses_architect", 1)
			ended(t, h, architectToken)
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
			tc.reach(t, h)
			before := h.stored(architectToken)

			recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil)

			if recorder.Code != http.StatusOK {
				t.Fatalf("close = %d, want 200; body %s", recorder.Code, recorder.Body)
			}
			var got OperatorClaim
			decodeInto(t, recorder, &got)
			if got.State != string(supervise.StateQueued) {
				t.Fatalf("close answered state %s, want queued", got.State)
			}
			releases := h.runtime.CallsOf("Release")
			if len(releases) != tc.releases {
				t.Fatalf("releases = %+v, want the root released %d times", releases, tc.releases)
			}
			for _, release := range releases {
				if release.Released.Claim != architectToken {
					t.Fatalf("releases = %+v, want the root's alone", releases)
				}
			}
			if after := h.stored(architectToken); before.State == supervise.StateQueued && after.Session != before.Session {
				t.Errorf("the close of the ended root left session %q, want the session it kept, %q", after.Session, before.Session)
			}
		})
	}
}

func TestOperatorCloseReleasesTheTreeAndConfirmsItsCleanupWithoutAWorkflowRecord(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("close = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if cleanups := h.runtime.CallsOf("CleanupTree"); len(cleanups) != 1 || cleanups[0].Tree != "LEGION-208" {
		t.Fatalf("tree releases = %+v, want LEGION-208 released once", cleanups)
	}
	if started, confirmed := h.treeCleanup("LEGION-208"); !started || !confirmed {
		t.Fatalf("tree cleanup started %t, confirmed %t; want it confirmed", started, confirmed)
	}
}

func TestOperatorCloseSurfacesAFailedReleaseAndItsRetryResumesIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	h.runtime.FailCleanupTree(errors.New("foreground Sandbox delete conflicted"))
	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil)
	if recorder.Code != http.StatusInternalServerError || !strings.Contains(recorder.Body.String(), "durable resource cleanup is pending") {
		t.Fatalf("close after a failed release = %d %s, want 500 naming durable cleanup pending", recorder.Code, recorder.Body)
	}
	if started, confirmed := h.treeCleanup("LEGION-208"); !started || confirmed {
		t.Fatalf("after the failed release: cleanup started %t, confirmed %t; want reserved and unconfirmed", started, confirmed)
	}
	h.runtime.FailCleanupTree(nil)
	recorder = h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("retried close = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if started, confirmed := h.treeCleanup("LEGION-208"); !started || !confirmed {
		t.Fatalf("after the retried close: cleanup started %t, confirmed %t; want it confirmed", started, confirmed)
	}
}

type cleanupWaiter struct{ told int }

func (*cleanupWaiter) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

func (w *cleanupWaiter) TreeCleanupConfirmed() { w.told++ }

func TestTheOperatorsCloseTellsTheHandlersWhenItConfirmsTheTreesCleanup(t *testing.T) {
	t.Parallel()
	waiter := &cleanupWaiter{}
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store, Handlers: []intake.Handler{waiter},
	}).Handler
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); recorder.Code != http.StatusCreated {
		t.Fatalf("spawn = %d, want 201; body %s", recorder.Code, recorder.Body)
	}
	route := "/legion/v1/operator/claims/" + string(architectToken) + "/close"

	h.runtime.FailCleanupTree(errors.New("foreground Sandbox delete conflicted"))
	if recorder := h.operator(http.MethodPost, route, nil); recorder.Code != http.StatusInternalServerError {
		t.Fatalf("close after a failed release = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
	if waiter.told != 0 {
		t.Fatalf("a close whose release failed told the handlers %d times, want none: the cleanup did not confirm", waiter.told)
	}

	h.runtime.FailCleanupTree(nil)
	if recorder := h.operator(http.MethodPost, route, nil); recorder.Code != http.StatusOK {
		t.Fatalf("retried close = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if started, confirmed := h.treeCleanup("LEGION-208"); !started || !confirmed {
		t.Fatalf("after the retried close: cleanup started %t, confirmed %t; want it confirmed", started, confirmed)
	}
	if waiter.told != 1 {
		t.Fatalf("the close that confirmed the cleanup told the handlers %d times, want once: a root waiting for it waits for the next tick or sweep", waiter.told)
	}

	if recorder := h.operator(http.MethodPost, route, nil); recorder.Code != http.StatusOK {
		t.Fatalf("close after the confirmed cleanup = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if waiter.told != 1 {
		t.Fatalf("a close after the confirmed cleanup told the handlers again (%d times in all), want once: it confirmed nothing", waiter.told)
	}
}

func TestOperatorSpawnsWaitForTheirTreesReservedCleanup(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	h.runtime.FailCleanupTree(errors.New("foreground Sandbox delete conflicted"))
	h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil)
	spawns := len(h.runtime.CallsOf("Spawn"))
	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "waiting for durable cleanup") {
		t.Fatalf("root spawn during the reserved cleanup = %d %s, want 409 naming the cleanup", recorder.Code, recorder.Body)
	}
	worker := SpawnRequest{Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer, Prompt: "Reply ready and wait."}
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", worker); recorder.Code/100 == 2 {
		t.Fatalf("worker spawn during the reserved cleanup = %d, want it refused; body %s", recorder.Code, recorder.Body)
	}
	if now := len(h.runtime.CallsOf("Spawn")); now != spawns {
		t.Fatalf("spawns during the reserved cleanup = %d, want none", now-spawns)
	}
	var stored int
	if err := h.store.Pool().QueryRow(h.ctx, `select count(*) from claims where token = 'legion-legion-legion-209-implementer'`).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("the refused worker left %d claim rows (err %v)", stored, err)
	}
}

func TestOperatorSpawnOfATreeTheWorkflowHoldsIsNotAWaitForCleanup(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, "LEGION-208", treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	if recorder.Code != http.StatusInternalServerError || strings.Contains(recorder.Body.String(), "waiting for durable cleanup") ||
		!strings.Contains(recorder.Body.String(), "current authority is workflow") {
		t.Fatalf("operator root spawn of a workflow tree = %d %s, want 500 naming the workflow's authority", recorder.Code, recorder.Body)
	}
	if spawns := h.runtime.CallsOf("Spawn"); len(spawns) != 0 {
		t.Fatalf("spawns = %d, want none", len(spawns))
	}
}

func TestOperatorCloseAfterConfirmedCleanupAnswersWithoutCleaning(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	for range 2 {
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil); recorder.Code != http.StatusOK {
			t.Fatalf("close = %d, want 200; body %s", recorder.Code, recorder.Body)
		}
	}
	if cleanups := h.runtime.CallsOf("CleanupTree"); len(cleanups) != 1 {
		t.Fatalf("tree releases = %d, want the first close's one", len(cleanups))
	}
}

func TestTheOperatorsCloseStopsEveryClaimOfTheTree(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	for _, spawn := range []SpawnRequest{
		{Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer, Prompt: "Reply ready and wait."},
		{Tree: "LEGION-208", Issue: "LEGION-210", Role: claim.RoleTester, Prompt: "Reply ready and wait."},
		{Tree: "LEGION-300", Issue: "LEGION-300", Role: claim.RoleArchitect, Prompt: "Reply ready and wait."},
		{Tree: "LEGION-300", Issue: "LEGION-301", Role: claim.RoleImplementer, Prompt: "Reply ready and wait."},
	} {
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawn); recorder.Code != http.StatusCreated {
			t.Fatalf("spawn %s %s = %d; body %s", spawn.Issue, spawn.Role, recorder.Code, recorder.Body)
		}
	}
	h.registered(h.bootToken("legion-legion-legion-210-tester"), "ses_tester")

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil)

	if recorder.Code != http.StatusOK {
		t.Fatalf("close = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var released []claim.Token
	for _, call := range h.runtime.CallsOf("Release") {
		released = append(released, call.Released.Claim)
	}
	if len(released) != 3 || released[0] != architectToken {
		t.Fatalf("released %v, want the root first and then the tree's two workers", released)
	}
	for _, token := range []claim.Token{architectToken, "legion-legion-legion-209-implementer", "legion-legion-legion-210-tester"} {
		if state := h.stored(token).State; state != supervise.StateQueued {
			t.Errorf("%s is %s after its tree closed, want retired", token, state)
		}
	}
	for _, token := range []claim.Token{"legion-legion-legion-300-architect", "legion-legion-legion-301-implementer"} {
		if state := h.stored(token).State; state == supervise.StateQueued {
			t.Errorf("%s, of another tree, was retired by this tree's close", token)
		}
	}
}

func TestTheOperatorsCloseNamesTheWorkersItCouldNotStop(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	workers := []claim.Token{"legion-legion-legion-209-implementer", "legion-legion-legion-210-tester"}
	for _, spawn := range []SpawnRequest{
		{Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer, Prompt: "Reply ready and wait."},
		{Tree: "LEGION-208", Issue: "LEGION-210", Role: claim.RoleTester, Prompt: "Reply ready and wait."},
	} {
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawn); recorder.Code != http.StatusCreated {
			t.Fatalf("spawn %s %s = %d; body %s", spawn.Issue, spawn.Role, recorder.Code, recorder.Body)
		}
	}
	for _, worker := range workers {
		h.runtime.FailReleaseOf(worker, errors.New("the API server timed out"))
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("close = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
	for _, want := range []string{"closed LEGION-208's root claim " + string(architectToken), string(workers[0]), string(workers[1]), "the API server timed out", "legion claims stop"} {
		if !strings.Contains(recorder.Body.String(), want) {
			t.Errorf("the refusal %s does not say %q", recorder.Body, want)
		}
	}
	if state := h.stored(architectToken).State; state != supervise.StateQueued {
		t.Errorf("the root is %s, want it closed", state)
	}
	for _, worker := range workers {
		if state := h.stored(worker).State; state == supervise.StateQueued {
			t.Errorf("%s retired although its stop failed", worker)
		}
		h.runtime.FailReleaseOf(worker, nil)
	}

	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil); recorder.Code != http.StatusOK {
		t.Fatalf("the second close = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	for _, worker := range workers {
		if state := h.stored(worker).State; state != supervise.StateQueued {
			t.Errorf("%s is %s after the second close, want retired", worker, state)
		}
	}
}

func TestTheOperatorsCloseAskedAgainWritesAWorkerStopTheStoreRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	const worker = claim.Token("legion-legion-legion-209-implementer")
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims",
		SpawnRequest{Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer, Prompt: "Reply ready and wait."}); recorder.Code != http.StatusCreated {
		t.Fatalf("spawn the worker = %d; body %s", recorder.Code, recorder.Body)
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := h.store.Pool().Exec(h.ctx, statement); err != nil {
			t.Fatalf("exec %q: %v", statement, err)
		}
	}
	exec(`create or replace function acc_refuse_worker_stop() returns trigger language plpgsql as $$
		begin raise exception 'acceptance: the store refuses this claim write'; end $$`)
	exec(`create trigger acc_refuse_worker_stop before update on claims for each row
		when (new.token = '` + string(worker) + `' and new.state = 'queued') execute function acc_refuse_worker_stop()`)

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil)
	if recorder.Code != http.StatusInternalServerError || !strings.Contains(recorder.Body.String(), string(worker)) {
		t.Fatalf("close with the worker's stop refused = %d %s, want 500 naming %s", recorder.Code, recorder.Body, worker)
	}
	if state := h.stored(worker).State; state == supervise.StateQueued {
		t.Fatalf("the store holds %s queued though it refused that write", worker)
	}

	exec(`drop trigger acc_refuse_worker_stop on claims`)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil); recorder.Code != http.StatusOK {
		t.Fatalf("the close asked again = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if state := h.stored(worker).State; state != supervise.StateQueued {
		t.Fatalf("after the close asked again the store holds %s %s, want queued: the tree's cleanup waits on it", worker, state)
	}
}

func TestTheOperatorsCloseNamesAClaimItCannotFindToStop(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	worker := spawnBody()
	worker.Issue, worker.Role = "LEGION-209", claim.RoleImplementer
	h.operator(http.MethodPost, "/legion/v1/operator/claims", worker)
	h.supervisor.mu.Lock()
	delete(h.supervisor.machines, "legion-legion-legion-209-implementer")
	h.supervisor.mu.Unlock()

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("close = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
	for _, want := range []string{"legion-legion-legion-209-implementer (the claim is no longer stored)", "Stop each now with legion claims stop"} {
		if !strings.Contains(recorder.Body.String(), want) {
			t.Errorf("the refusal %s does not say %q", recorder.Body, want)
		}
	}
	if state := h.stored(architectToken).State; state != supervise.StateQueued {
		t.Errorf("the root is %s, want it closed", state)
	}
}

func TestTheOperatorsCloseRefusesAWorkflowTreeAndAWorker(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	worker := spawnBody()
	worker.Issue, worker.Role = "LEGION-209", claim.RoleImplementer
	h.operator(http.MethodPost, "/legion/v1/operator/claims", worker)

	wantRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims/legion-legion-legion-209-implementer/close", nil),
		http.StatusConflict, "close refused: legion-legion-legion-209-implementer is not its tree's root claim; stop it instead")

	h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	wantRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil),
		http.StatusConflict, "close refused: LEGION-208 is a workflow issue's tree, which closes when its linger expires")

	if releases := h.runtime.CallsOf("Release"); len(releases) != 0 {
		t.Errorf("a refused close reached the runtime: %+v", releases)
	}
	for _, token := range []claim.Token{architectToken, "legion-legion-legion-209-implementer"} {
		if state := h.stored(token).State; state != supervise.StateLaunching {
			t.Errorf("%s is %s after a refused close, want it left launching", token, state)
		}
	}
}

func TestAClosedWorkersRetiredClaimStillRefusesAndStopsNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	worker := spawnBody()
	worker.Issue, worker.Role = "LEGION-209", claim.RoleImplementer
	h.operator(http.MethodPost, "/legion/v1/operator/claims", worker)
	tester := spawnBody()
	tester.Issue, tester.Role = "LEGION-210", claim.RoleTester
	h.operator(http.MethodPost, "/legion/v1/operator/claims", tester)
	const implementer = claim.Token("legion-legion-legion-209-implementer")
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(implementer)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop = %d; body %s", recorder.Code, recorder.Body)
	}
	if state := h.stored(implementer).State; state != supervise.StateQueued {
		t.Fatalf("the stopped implementer is %s, want retired", state)
	}

	wantRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(implementer)+"/close", nil),
		http.StatusConflict, "close refused: legion-legion-legion-209-implementer is not its tree's root claim; stop it instead")

	if state := h.stored("legion-legion-legion-210-tester").State; state == supervise.StateQueued {
		t.Error("the tree's tester was retired by a close of a retired worker's claim")
	}
	if state := h.stored(architectToken).State; state != supervise.StateLaunching {
		t.Errorf("the root is %s after the refused close, want it left launching", state)
	}
}

func TestACloseOfARetiredRootStillAsksWhetherAWorkflowIssueBacksTheTree(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil); recorder.Code != http.StatusOK {
		t.Fatalf("first close = %d; body %s", recorder.Code, recorder.Body)
	}
	h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"})

	wantRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil),
		http.StatusConflict, "close refused: LEGION-208 is a workflow issue's tree, which closes when its linger expires")
}

func TestListAnswersEveryClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	worker := spawnBody()
	worker.Issue, worker.Role = "LEGION-209", claim.RoleImplementer
	h.operator(http.MethodPost, "/legion/v1/operator/claims", worker)

	recorder := h.operator(http.MethodGet, "/legion/v1/operator/claims", nil)

	if recorder.Code != http.StatusOK {
		t.Fatalf("list = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var got OperatorClaims
	decodeInto(t, recorder, &got)
	want := []string{string(architectToken), "legion-legion-legion-209-implementer"}
	if tokens := sortedTokens(got.Claims); !slices.Equal(tokens, want) {
		t.Fatalf("list answered %v, want %v", tokens, want)
	}
}

func TestListShowsAClaimsDeathsAndItsInterruptedTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := claim.Token("legion-legion-legion-209-implementer")
	if _, err := h.store.PutClaim(h.ctx, supervise.Claim{Token: token, Project: testProject, Tree: "LEGION-208", Issue: "LEGION-209",
		Role: claim.RoleImplementer, State: supervise.StateLaunching, Budgets: supervise.Budgets{Deaths: 2}}); err != nil {
		t.Fatalf("put the claim: %v", err)
	}
	if err := h.store.PutDelivery(h.ctx, token, supervise.Delivery{ID: "delivery-1", Task: "implement the plan",
		QueuedAt: time.Date(2026, 9, 26, 7, 0, 0, 0, time.UTC), Interrupted: true}); err != nil {
		t.Fatalf("put the delivery: %v", err)
	}

	recorder := h.operator(http.MethodGet, "/legion/v1/operator/claims", nil)

	var got OperatorClaims
	decodeInto(t, recorder, &got)
	if len(got.Claims) != 1 || got.Claims[0].Budgets.Deaths != 2 || got.Claims[0].Pending == nil || !got.Claims[0].Pending.Interrupted {
		t.Fatalf("list answered %+v, want the claim with 2 deaths and its task interrupted", got.Claims)
	}
}

func TestListShowsTheStoredStepOfASupervisedClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	if _, supervised := h.supervisor.Machine(architectToken); !supervised {
		t.Fatal("the spawned claim has no machine: this case is about what a supervised claim shows")
	}
	began := time.Date(2026, 9, 22, 11, 0, 0, 0, time.UTC)
	stepped := supervise.StepRecord{At: began.Add(time.Minute), TurnStartedAt: began, Tool: "bash",
		CallID: "toolu_turn3_1", ArgsBytes: 128, ArgsHash: "9f2b7c0d1e3a4b5c", StartedAt: began.Add(time.Minute)}
	if known, err := h.store.PutClaimStep(h.ctx, architectToken, stepped); err != nil || !known {
		t.Fatalf("put the step of the supervised claim = %t, %v", known, err)
	}

	recorder := h.operator(http.MethodGet, "/legion/v1/operator/claims", nil)

	var got OperatorClaims
	decodeInto(t, recorder, &got)
	if len(got.Claims) != 1 {
		t.Fatalf("list answered %+v, want the one claim", got.Claims)
	}
	want := StepViewOf(stepped)
	step := got.Claims[0].Step
	if step == nil || !reflect.DeepEqual(step, want) {
		t.Fatalf("the listed step = %+v, want the record the store holds, %+v", step, want)
	}
}

func TestEveryOperatorAnswerAboutOneClaimCarriesItsStoredStep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	conn := fake.NewConn()
	h.conns.Register(architectToken, conn)
	h.ready(architectToken, "ses_architect", 1)
	m, supervised := h.supervisor.Machine(architectToken)
	if !supervised {
		t.Fatal("the spawned claim has no machine: this case is about what a supervised claim's answers show")
	}
	if err := m.Handle(h.ctx, supervise.StreamToolStep{Claim: architectToken, Tool: "bash",
		CallID: "toolu_turn7_2", ArgsBytes: 128, ArgsHash: "9f2b7c0d1e3a4b5c", ConnSequence: conn.Sequence()}); err != nil {
		t.Fatalf("the agent's tool step: %v", err)
	}
	stored, err := h.store.ClaimStep(h.ctx, architectToken)
	if err != nil {
		t.Fatalf("read the stored step: %v", err)
	}
	if stored.CallID != "toolu_turn7_2" {
		t.Fatalf("the stored record = %+v, want the call the agent is in", stored)
	}
	if held := m.Claim().Step; held.CallID != "" {
		t.Fatalf("the machine's own copy of the record = %+v, want it as the machine was built: this case is about the answer the routes build from the store", held)
	}

	spawnWorker := spawnBody()
	spawnWorker.Issue, spawnWorker.Role = "LEGION-209", claim.RoleImplementer
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnWorker)
	workerToken, err := claim.NewToken(testProject, spawnWorker.Issue, spawnWorker.Role)
	if err != nil {
		t.Fatal(err)
	}
	began := time.Date(2026, 9, 22, 11, 0, 0, 0, time.UTC)
	workerStep := supervise.StepRecord{At: began.Add(time.Minute), TurnStartedAt: began, Tool: "bash",
		CallID: "toolu_turn2_4", ArgsBytes: 64, ArgsHash: "1a2b3c4d5e6f7a8b", StartedAt: began.Add(time.Minute)}
	if known, err := h.store.PutClaimStep(h.ctx, workerToken, workerStep); err != nil || !known {
		t.Fatalf("put the worker's step = %t, %v", known, err)
	}

	fresh := spawnBody()
	fresh.Issue, fresh.Role = "LEGION-210", claim.RoleTester
	created := h.operator(http.MethodPost, "/legion/v1/operator/claims", fresh)
	if created.Code != http.StatusCreated {
		t.Fatalf("spawn = %d, want 201; body %s", created.Code, created.Body)
	}
	var spawned OperatorClaim
	decodeInto(t, created, &spawned)
	if spawned.Step != nil {
		t.Fatalf("spawn answered step %+v, want none: the claim it created has not stepped", spawned.Step)
	}

	failArchitect := func() {
		t.Helper()
		refused := fake.SpawnResult{Err: errors.New("the runtime refused the relaunch")}
		h.runtime.ScriptResume(refused, refused)
		locator := m.Claim().Locator
		if locator == nil {
			t.Fatalf("the architect records no process, and this step fails it through the one it runs")
		}
		if err := m.Handle(h.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
			Locator: *locator, Kind: runtime.Gone}}); err == nil {
			t.Fatal("the relaunches the runtime refused were taken, want the refusal")
		}
		if failed := h.stored(architectToken); failed.State != supervise.StateFailed {
			t.Fatalf("the architect is %s, want it failed before its retry", failed.State)
		}
	}

	for _, answer := range []struct {
		route  string
		target string
		body   any
		token  claim.Token
		step   supervise.StepRecord
		before func()
		status int
	}{
		{route: "deliver", target: "/legion/v1/operator/claims/" + string(architectToken) + "/deliver",
			body: DeliverRequest{Task: "carry on"}, token: architectToken, step: stored, status: http.StatusOK},
		{route: "retry", target: "/legion/v1/operator/claims/" + string(architectToken) + "/retry",
			token: architectToken, step: stored, before: failArchitect, status: http.StatusAccepted},
		{route: "stop", target: "/legion/v1/operator/claims/" + string(workerToken) + "/stop",
			token: workerToken, step: workerStep, status: http.StatusOK},
		{route: "close", target: "/legion/v1/operator/claims/" + string(architectToken) + "/close",
			token: architectToken, step: stored, status: http.StatusOK},
	} {
		if answer.before != nil {
			answer.before()
		}
		recorder := h.operator(http.MethodPost, answer.target, answer.body)
		if recorder.Code != answer.status {
			t.Fatalf("%s = %d, want %d; body %s", answer.route, recorder.Code, answer.status, recorder.Body)
		}
		startEnded(h, answer.token)
		var got OperatorClaim
		decodeInto(t, recorder, &got)
		if got.Token != answer.token {
			t.Fatalf("%s answered for %s, want %s", answer.route, got.Token, answer.token)
		}
		want := StepViewOf(answer.step)
		if got.Step == nil || got.Step.Tool != want.Tool || got.Step.CallID != want.CallID ||
			got.Step.ArgsBytes != want.ArgsBytes || got.Step.ArgsHash != want.ArgsHash ||
			got.Step.At == nil || !got.Step.At.Equal(*want.At) ||
			got.Step.StartedAt == nil || !got.Step.StartedAt.Equal(*want.StartedAt) {
			t.Fatalf("%s answered step %+v, want the record the store holds, %+v", answer.route, got.Step, want)
		}
	}
}

func TestAnOperatorAnswerWhoseStepReadFailsCarriesNoRecordRatherThanTheMachinesCopy(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	logs := &bytes.Buffer{}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Log: slog.New(slog.NewJSONHandler(logs, nil)), Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
	}).Handler
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	h.registered(h.bootToken(architectToken), "ses_architect")
	began := time.Date(2026, 9, 22, 11, 0, 0, 0, time.UTC)
	booted := supervise.StepRecord{At: began.Add(time.Minute), TurnStartedAt: began, Tool: "bash",
		CallID: "toolu_turn3_1", ArgsBytes: 128, ArgsHash: "9f2b7c0d1e3a4b5c", StartedAt: began.Add(time.Minute)}
	if known, err := h.store.PutClaimStep(h.ctx, architectToken, booted); err != nil || !known {
		t.Fatalf("put the step the machine is built with = %t, %v", known, err)
	}
	m := h.supervisor.restart(t, architectToken)
	if held := m.Claim().Step; held.CallID != booted.CallID {
		t.Fatalf("the machine's own copy of the record = %+v, want the call it was built with: this case is about an answer that must not serve it", held)
	}
	refusal := errors.New("read the claim's step record: connection refused")
	h.supervisor.refuseStep(refusal)

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/deliver", DeliverRequest{Task: "carry on"})

	if recorder.Code != http.StatusOK {
		t.Fatalf("deliver = %d, want 200: the task is queued and a failed read of the record beside it must not fail the request; body %s",
			recorder.Code, recorder.Body)
	}
	var got OperatorClaim
	decodeInto(t, recorder, &got)
	if got.Step != nil {
		t.Fatalf("the answered step = %+v, want none: the store refused the read and the machine's own copy is the boot-time one", got.Step)
	}
	if got.Pending == nil || got.Pending.Task != "carry on" {
		t.Fatalf("the answered task = %+v, want the delivery the request made", got.Pending)
	}
	logged := logs.String()
	if !strings.Contains(logged, `"level":"WARN"`) || !strings.Contains(logged, `"claim":"`+string(architectToken)+`"`) ||
		!strings.Contains(logged, `"error":"`+refusal.Error()+`"`) {
		t.Fatalf("logs %s do not carry one Warn naming the claim and the read's error", logged)
	}
}

func TestClaimViewCarriesTheSendFailures(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := claim.Token("legion-legion-legion-209-implementer")
	queued := time.Date(2026, 9, 26, 7, 0, 0, 0, time.UTC)
	failedAt := queued.Add(30 * time.Second)
	if _, err := h.store.PutClaim(h.ctx, supervise.Claim{Token: token, Project: testProject, Tree: "LEGION-208", Issue: "LEGION-209",
		Role: claim.RoleImplementer, State: supervise.StateReady}); err != nil {
		t.Fatalf("put the claim: %v", err)
	}
	failing := supervise.Delivery{ID: "delivery-1", Task: "implement the plan", QueuedAt: queued,
		SendFailures: 4, LastSendFailureAt: failedAt,
		LastSendError: "worker-stream: " + string(token) + " refused adopt-working-copy: " +
			"the git lock /legion/workspaces/acme/widgets/legion-209/.git/index.lock was last written 31m ago"}
	if err := h.store.PutDelivery(h.ctx, token, failing); err != nil {
		t.Fatalf("put the delivery: %v", err)
	}

	var got OperatorClaims
	decodeInto(t, h.operator(http.MethodGet, "/legion/v1/operator/claims", nil), &got)

	if len(got.Claims) != 1 || got.Claims[0].Pending == nil {
		t.Fatalf("list answered %+v, want the claim with its pending task", got.Claims)
	}
	pending := got.Claims[0].Pending
	if pending.SendFailures != failing.SendFailures || pending.LastSendFailureAt == nil ||
		!pending.LastSendFailureAt.Equal(failedAt) || pending.LastSendError != failing.LastSendError {
		t.Fatalf("pending %+v, want %d failed sends, the last at %v, with its error", pending, failing.SendFailures, failedAt)
	}
	if !pending.QueuedAt.Equal(queued) || pending.DeliveredAt != nil || pending.ConfirmedAt != nil {
		t.Fatalf("pending %+v, want the record beside the three times, of which only the queue has happened", pending)
	}

	confirmed := failing
	confirmed.DeliveredAt, confirmed.MarkedBy, confirmed.ConfirmedAt = failedAt.Add(time.Second), failing.ID, failedAt.Add(2*time.Second)
	confirmed.SendFailures, confirmed.LastSendFailureAt, confirmed.LastSendError = 0, time.Time{}, ""
	if err := h.store.PutDelivery(h.ctx, token, confirmed); err != nil {
		t.Fatalf("put the confirmed delivery: %v", err)
	}

	recorder := h.operator(http.MethodGet, "/legion/v1/operator/claims", nil)

	body := recorder.Body.String()
	for _, key := range []string{"sendFailures", "lastSendFailureAt", "lastSendError"} {
		if strings.Contains(body, key) {
			t.Errorf("the wire carries %q for a task no send has failed for: %s", key, body)
		}
	}
	got = OperatorClaims{}
	decodeInto(t, recorder, &got)
	if len(got.Claims) != 1 || got.Claims[0].Pending == nil || got.Claims[0].Pending.ConfirmedAt == nil {
		t.Fatalf("list answered %+v, want the confirmed task the cleared record belongs to", got.Claims)
	}
}

func TestClaimsListPodUpdateLine(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, testCase := range []struct {
		name   string
		rounds PodUpdateRounds
		want   string
	}{
		{
			name: "both limits set, with issues in a round and issues waiting",
			rounds: PodUpdateRounds{
				Swept: true, MaxOpenRounds: new(2), RoundsPerMinute: new(1),
				InRound: []string{"INFRA-10", "INFRA-1000"}, WaitingOnMaxOpenRounds: []string{"INFRA-2"},
			},
			want: `{"claims":[],"pod_update_rounds":{"swept":true,"max_open_rounds":2,"rounds_per_minute":1,` +
				`"in_round":["INFRA-10","INFRA-1000"],"waiting_on_max_open_rounds":["INFRA-2"],"waiting_on_rounds_per_minute":[]}}`,
		},
		{
			name:   "a project that sets neither key",
			rounds: PodUpdateRounds{Swept: true, WaitingOnRoundsPerMinute: []string{"INFRA-2"}},
			want: `{"claims":[],"pod_update_rounds":{"swept":true,"max_open_rounds":null,"rounds_per_minute":null,` +
				`"in_round":[],"waiting_on_max_open_rounds":[],"waiting_on_rounds_per_minute":["INFRA-2"]}}`,
		},
		{
			name:   "a daemon that has not swept",
			rounds: PodUpdateRounds{},
			want: `{"claims":[],"pod_update_rounds":{"swept":false,"max_open_rounds":null,"rounds_per_minute":null,` +
				`"in_round":[],"waiting_on_max_open_rounds":[],"waiting_on_rounds_per_minute":[]}}`,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			*h.podUpdateRounds = testCase.rounds

			list := h.operator(http.MethodGet, "/legion/v1/operator/claims", nil)

			if list.Code != http.StatusOK {
				t.Fatalf("list = %d; body %s", list.Code, list.Body)
			}
			if got := strings.TrimSpace(list.Body.String()); got != testCase.want {
				t.Fatalf("the listing is %s, want %s", got, testCase.want)
			}
		})
	}
}
