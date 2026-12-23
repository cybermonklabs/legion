package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func projectReleaseHarness(t *testing.T) (*harness, *atomic.Bool) {
	t.Helper()
	h := newHarness(t)
	released := &atomic.Bool{}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		Handlers:            []intake.Handler{&phaseRestarter{}},
		ProjectReleaseHolds: released.Load,
		Log:                 slog.New(slog.NewTextHandler(h.serverLog, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}).Handler
	return h, released
}

type releaseDuringRetryLog struct {
	slog.Handler
	overlap func()
}

func (h releaseDuringRetryLog) Handle(ctx context.Context, entry slog.Record) error {
	if entry.Message == "api: a retry restarted a phase, and its start was not run: it waits for the issue's admission slot" {
		h.overlap()
	}
	return h.Handler.Handle(ctx, entry)
}

func TestProjectReleaseOverlapsControllerRetry(t *testing.T) {
	at := entryNumber(projectReleaseContract)
	for _, tc := range []struct {
		name     string
		contract int
		held     bool
		wantBy   string
	}{
		{"current/suspended", at, false, "project_release"},
		{"current/held", at, true, "project_release"},
		{"legacy/suspended", at - 1, false, ""},
		{"legacy/held", at - 1, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, released := projectReleaseHarness(t)
			token := readyImplementer(t, h)
			wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/stop", "LEGION-209", claim.RoleImplementer),
				http.StatusOK, AgentActionResponse{State: "retired", Claim: string(token)})
			m, found := h.supervisor.Machine(token)
			if !found {
				t.Fatal("the retry fixture has no retired worker")
			}
			overlapped := false
			log := releaseDuringRetryLog{Handler: slog.NewTextHandler(h.serverLog, nil), overlap: func() {
				overlapped = true
				// Model the queued start running just before the project release reaches this claim.
				if err := m.Handle(h.ctx, supervise.RequestAskedRetry{Claim: token, By: supervise.SuspendedByController}); err != nil {
					t.Fatalf("apply queued retry: %v", err)
				}
				h.ready(token, "ses_implementer", m.View().Generation)
				if tc.held {
					if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
						t.Fatalf("start worker turn: %v", err)
					}
				}
				released.Store(true)
				err := m.Handle(h.ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByProjectRelease})
				if tc.held && !errors.Is(err, supervise.ErrSuspendHeld) || !tc.held && err != nil {
					t.Fatalf("release's suspension (held=%t): %v", tc.held, err)
				}
			}}
			h.handler = NewServer("127.0.0.1", 8437, Options{
				Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
				Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
				Handlers: []intake.Handler{&phaseRestarter{}}, ProjectReleaseHolds: released.Load, Log: slog.New(log),
			}).Handler
			grant := controllerGrant(t, h)
			answer := h.request(http.MethodPost, "/legion/v1/agents/retry",
				ClaimRequest{GrantID: grant.GrantID, Issue: "LEGION-209", Role: string(claim.RoleImplementer)}, stating(tc.contract))
			if answer.Code != http.StatusAccepted || !overlapped {
				t.Fatalf("retry = %d (overlapped=%t): %s", answer.Code, overlapped, answer.Body)
			}
			var got AgentActionResponse
			decodeInto(t, answer, &got)
			want := AgentActionResponse{State: "suspended", SuspendedBy: tc.wantBy, PhaseNotRestarted: got.PhaseNotRestarted}
			if tc.held {
				want.State, want.SuspendedBy, want.SuspensionHeld, want.SuspensionHeldBy = "working", "", true, tc.wantBy
			}
			if got != want {
				t.Fatalf("retry answer = %+v, want %+v", got, want)
			}
		})
	}
}
func wantReleaseRefusal(t *testing.T, recorder *httptest.ResponseRecorder, request string) {
	t.Helper()
	if recorder.Code != http.StatusConflict {
		t.Fatalf("%s while the project is released = %d, want 409; body %s", request, recorder.Code, recorder.Body)
	}
	var failure Failure
	decodeInto(t, recorder, &failure)
	if failure.Code != projectReleased || failure.Error != request+" refused: "+ProjectReleaseHeldSentence {
		t.Fatalf("%s while the project is released answered %+v, want code %s and %q", request, failure, projectReleased,
			request+" refused: "+ProjectReleaseHeldSentence)
	}
}

// While the daemon's project release holds every start, the operator's
// spawn, retry, resume and deliver, either door's fresh session and compaction, and the
// controller's resume, retry and pod update are refused 409 with a sentence naming the release,
// and the claim is asked nothing: no runtime call, no task, no state change. The same request on
// the same claim with the mark clear goes through, so the refusal is the mark's and nothing
// else's. Every route the server serves (server.routes) is named here, among the routes the
// release refuses, with the cases that drive each refusal, or among the routes it lets answer,
// with why, so a route added to the server without that decision fails this test.
func TestProjectReleaseRefusesEveryStartAndPromptOfARole(t *testing.T) {
	refusals := map[string]func(t *testing.T){
		"spawn": func(t *testing.T) {
			h, released := projectReleaseHarness(t)
			released.Store(true)
			wantReleaseRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()), "spawn")
			if _, ok := h.supervisor.Machine(architectToken); ok {
				t.Fatal("the refused spawn created the claim")
			}
			if calls := h.runtime.Methods(); len(calls) != 0 {
				t.Fatalf("the refused spawn asked the runtime %v, want nothing", calls)
			}
			released.Store(false)
			if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); recorder.Code != http.StatusCreated {
				t.Fatalf("spawn with the mark clear = %d, want 201; body %s", recorder.Code, recorder.Body)
			}
			if spawns := h.runtime.CallsOf("Spawn"); len(spawns) != 1 {
				t.Fatalf("spawns with the mark clear = %d, want 1", len(spawns))
			}
		},

		"deliver": func(t *testing.T) {
			h, released := projectReleaseHarness(t)
			token := readyImplementer(t, h)
			connected(h, token)
			released.Store(true)
			route := "/legion/v1/operator/claims/" + string(token) + "/deliver"
			wantReleaseRefusal(t, h.operator(http.MethodPost, route, DeliverRequest{Task: "Continue implementing."}), "deliver")
			if pending := h.stored(token).Pending; pending != nil {
				t.Fatalf("the refused deliver left the task %+v on the claim", pending)
			}
			if published := h.tasks.to(token); len(published) != 0 {
				t.Fatalf("the refused deliver published %#v, want nothing during release", published)
			}
			released.Store(false)
			if recorder := h.operator(http.MethodPost, route, DeliverRequest{Task: "Continue implementing."}); recorder.Code != http.StatusOK {
				t.Fatalf("deliver with the mark clear = %d, want 200; body %s", recorder.Code, recorder.Body)
			}
			settled(h, token)
			if published := h.tasks.to(token); len(published) != 1 || published[0].EventID == "" || published[0].Message != "Continue implementing." {
				t.Fatalf("with the mark clear the daemon published %#v, want the task stored for the claim", published)
			}
		},

		"resume": func(t *testing.T) {
			h, released := projectReleaseHarness(t)
			token := suspendedImplementer(t, h, supervise.SuspendedByOperator)
			resumes := len(h.runtime.CallsOf("Resume"))
			released.Store(true)
			route := "/legion/v1/operator/claims/" + string(token) + "/resume"
			wantReleaseRefusal(t, h.operator(http.MethodPost, route, nil), "resume")
			if got := h.stored(token); got.State != supervise.StateSuspended || len(h.runtime.CallsOf("Resume")) != resumes {
				t.Fatalf("after the refused resume the claim is %s with %d resumes, want it suspended and none", got.State,
					len(h.runtime.CallsOf("Resume"))-resumes)
			}
			released.Store(false)
			if recorder := h.operator(http.MethodPost, route, nil); recorder.Code != http.StatusAccepted {
				t.Fatalf("resume with the mark clear = %d, want 202; body %s", recorder.Code, recorder.Body)
			}
			startEnded(h, token)
			if got := len(h.runtime.CallsOf("Resume")) - resumes; got != 1 {
				t.Fatalf("resumes with the mark clear = %d, want 1", got)
			}
		},

		"retry": func(t *testing.T) {
			h, released := projectReleaseHarness(t)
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
			if failed.State != supervise.StateFailed {
				t.Fatalf("the architect is %s, want failed", failed.State)
			}
			released.Store(true)
			route := "/legion/v1/operator/claims/" + string(architectToken) + "/retry"
			wantReleaseRefusal(t, h.operator(http.MethodPost, route, nil), "retry")
			if got := h.stored(architectToken); got.State != supervise.StateFailed || got.Generation != failed.Generation {
				t.Fatalf("after the refused retry the architect is %s at generation %d, want failed at %d", got.State, got.Generation, failed.Generation)
			}
			released.Store(false)
			if recorder := h.operator(http.MethodPost, route, nil); recorder.Code != http.StatusAccepted {
				t.Fatalf("retry with the mark clear = %d, want 202; body %s", recorder.Code, recorder.Body)
			}
			if got := h.stored(architectToken); got.State != supervise.StateLaunching || got.Generation != failed.Generation+1 {
				t.Fatalf("after the retry the architect is %s at generation %d, want launching at %d", got.State, got.Generation, failed.Generation+1)
			}
		},

		// At the controller's own doors: the controller's resume of an agent it suspended, its
		// retry of an agent its stop retired, and its pod update of an issue are refused 409
		// PROJECT_RELEASED with a sentence naming the release (releaseRefused in resumeAgent's event
		// builder, in retryAgent and in issuePodUpdate), and nothing is asked of a claim: no claim
		// changes and the runtime is asked nothing. The controller's suspend and stop start nothing
		// and still run. With the mark clear the same resume and retry start their agents, and the
		// same pod update reaches this daemon's own answer.
		//
		// The negative control is any of the three releaseRefused calls undone: the resume and the
		// retry reach the agent and are answered 202 with the claim launching, their starts under
		// way, and the pod update is answered 404 NO_POD by this daemon, which runs no pod update
		// rounds.
		"the controller's resume, retry and pod update": func(t *testing.T) {
			h, released := projectReleaseHarness(t)
			// The implementer the controller suspended, which its resume would lift, and the tester
			// its stop retired, which its retry would start.
			implementer := controllerSuspendedImplementer(t, h)
			tester, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleTester)
			h.ready(tester, "ses_tester", 1)
			wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/stop", "LEGION-209", claim.RoleTester),
				http.StatusOK, AgentActionResponse{State: "retired", Claim: string(tester)})
			reviewer, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleReviewer)
			h.ready(reviewer, "ses_reviewer", 1)
			planner, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RolePlanner)
			h.ready(planner, "ses_planner", 1)

			grant := controllerGrant(t, h).GrantID
			released.Store(true)
			before, err := testpg.ClaimSnapshot(h.ctx, h.store, testProject)
			if err != nil {
				t.Fatal(err)
			}
			calls := len(h.runtime.Calls())
			wantReleaseRefusal(t, askAgentAction(t, h, "/legion/v1/agents/resume", "LEGION-209", claim.RoleImplementer), "resume")
			wantReleaseRefusal(t, askAgentAction(t, h, "/legion/v1/agents/retry", "LEGION-209", claim.RoleTester), "retry")
			wantReleaseRefusal(t, askPodUpdate(h, grant, "LEGION-209"), "the pod update of LEGION-209")
			after, err := testpg.ClaimSnapshot(h.ctx, h.store, testProject)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("the refused requests changed the claims:\nbefore %+v\nafter  %+v", before, after)
			}
			if got := len(h.runtime.Calls()); got != calls {
				t.Fatalf("the refused requests reached the runtime: %v", h.runtime.Methods()[calls:])
			}

			// A suspension and a stop start nothing, and still run: the controller's suspend and stop.
			wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/suspend", "LEGION-209", claim.RoleReviewer),
				http.StatusOK, AgentActionResponse{State: "suspended", SuspendedBy: "controller"})
			wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/stop", "LEGION-209", claim.RolePlanner),
				http.StatusOK, AgentActionResponse{State: "retired", Claim: string(planner)})

			released.Store(false)
			resumes := len(h.runtime.CallsOf("Resume"))
			wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/resume", "LEGION-209", claim.RoleImplementer),
				http.StatusAccepted, AgentActionResponse{State: "launching"})
			wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/retry", "LEGION-209", claim.RoleTester),
				http.StatusAccepted, AgentActionResponse{State: "launching"})
			startEnded(h, implementer)
			startEnded(h, tester)
			if got := len(h.runtime.CallsOf("Resume")) - resumes; got != 2 {
				t.Fatalf("the resume and the retry with the mark clear made %d resumes of a session, want 2: the implementer's and the tester's", got)
			}
			if got := h.stored(implementer); got.State != supervise.StateLaunching {
				t.Fatalf("after the resume with the mark clear the implementer is %s, want launching", got.State)
			}
			refused(t, askPodUpdate(h, grant, "LEGION-209"), http.StatusNotFound, "NO_POD")
		},
	}

	for _, door := range freshSessionDoors() {
		refusals["fresh session: "+door.name] = func(t *testing.T) {
			h, released := projectReleaseHarness(t)
			token := idleOnTheLadder(t, h)
			before := h.stored(token)
			released.Store(true)
			// The operator's door is the retry route, which refuses as the retry before its
			// effect is reached; the controller's door reaches the effect, which refuses as the
			// fresh session.
			request := "fresh-session"
			if strings.Contains(door.name, "retry") {
				request = "retry"
			}
			wantReleaseRefusal(t, door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil), request)
			if got := h.stored(token); got.Session != before.Session || got.State != before.State || got.Generation != before.Generation {
				t.Fatalf("after the refused fresh session the claim is %s at generation %d on %q, want it untouched: %s at %d on %q",
					got.State, got.Generation, got.Session, before.State, before.Generation, before.Session)
			}
			released.Store(false)
			if recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil); recorder.Code != http.StatusOK && recorder.Code != http.StatusAccepted {
				t.Fatalf("fresh session with the mark clear = %d, want 200 or 202; body %s", recorder.Code, recorder.Body)
			}
			if got := h.stored(token); got.Session == before.Session {
				t.Fatalf("the fresh session with the mark clear kept session %q", got.Session)
			}
		}
	}

	for _, door := range compactDoors() {
		refusals["compaction: "+door.name] = func(t *testing.T) {
			h, released := projectReleaseHarness(t)
			token := readyImplementer(t, h)
			conn := connected(h, token)
			released.Store(true)
			wantReleaseRefusal(t, door.ask(t, h, "LEGION-209", claim.RoleImplementer), "compact")
			if got := len(conn.Compactions()); got != 0 {
				t.Fatalf("the refused compaction asked Oh My Pi for %d compactions, want none", got)
			}
			released.Store(false)
			if answer := decodeCompaction(t, door.ask(t, h, "LEGION-209", claim.RoleImplementer)); !answer.Compacted {
				t.Fatalf("the compaction with the mark clear answered %+v, want it compacted", answer)
			}
			if got := len(conn.Compactions()); got != 1 {
				t.Fatalf("Oh My Pi was asked for %d compactions with the mark clear, want one", got)
			}
		}
	}

	// refusedBy is each route the release refuses, with the cases above that drive its refusal.
	refusedBy := map[string][]string{
		"POST /legion/v1/operator/claims":                 {"spawn"},
		"POST /legion/v1/operator/claims/{token}/deliver": {"deliver"},
		"POST /legion/v1/operator/claims/{token}/resume":  {"resume"},
		"POST /legion/v1/operator/claims/{token}/retry":   {"retry", "fresh session: the operator's retry --fresh-session"},
		"POST /legion/v1/claims/fresh-session":            {"fresh session: the controller's fresh_session"},
		"POST /legion/v1/operator/claims/{token}/compact": {"compaction: the operator's claims compact"},
		"POST /legion/v1/claims/compact":                  {"compaction: the controller's compact"},
		"POST /legion/v1/agents/resume":                   {"the controller's resume, retry and pod update"},
		"POST /legion/v1/agents/retry":                    {"the controller's resume, retry and pod update"},
		"POST /legion/v1/issues/pod-update":               {"the controller's resume, retry and pod update"},
	}
	// lets is each route the release lets answer, with why.
	const (
		reads     = "it reads, and starts or prompts no role"
		rolesOwn  = "a role's own report or request: the machines hand no claim a task while the release holds, and a start of the fact it records waits in the outbox until the next boot (record.HeldByProjectRelease)"
		stops     = "it stops or suspends processes and starts none, which a release needs of a left pod's claims"
		hands     = "it hands the controller a grant or a credential, and starts or prompts no role"
		fact      = "it records a fact of the project or of its intake, and a start the fact leads to waits in the outbox until the next boot (record.HeldByProjectRelease)"
		consents  = "it records a person's confirmation and starts or prompts no role"
		names     = "it changes what a claim's record holds of its sessions, and starts or prompts no role"
		pauses    = "a project pause, which the store refuses while a release runs (store.ProjectReleasingError), or its resume, whose launches wait in the outbox until the next boot (record.HeldByProjectRelease)"
		ownRoutes = "the project release's own route"
	)
	lets := map[string]string{
		"GET /legion/v1/state":                                     reads,
		"GET /legion/v1/issues/{key}/record":                       reads,
		"GET /healthz":                                             reads,
		"GET /readyz":                                              reads,
		"POST /legion/v1/claims/register":                          rolesOwn,
		"POST /legion/v1/claims/ready":                             rolesOwn,
		"POST /legion/v1/claims/ready-for-update":                  "a role's answer to an update round's ask, the project release's own among them (ProjectRelease.Answer), which the release waits for",
		"POST /legion/v1/claims/exit":                              rolesOwn,
		"POST /legion/v1/claims/turn-outcome":                      rolesOwn,
		"POST /legion/v1/claims/activity":                          rolesOwn,
		"POST /legion/v1/claims/owed":                              reads,
		"POST /legion/v1/claims/release-records":                   reads,
		"POST /legion/v1/claims/wait":                              rolesOwn,
		"POST /legion/v1/claims/wait-news":                         rolesOwn,
		"POST /legion/v1/repositories/visibility":                  reads,
		"POST /legion/v1/reviews/submit":                           rolesOwn,
		"POST /legion/v1/reviews/assign":                           "an architect's own request, which records its assignment; the retry of a failed reviewer it may make is a launch, and the runtime makes no pod while the release holds (sandbox.Options.ProjectReleaseHolds)",
		"POST /legion/v1/grants":                                   hands,
		"POST /legion/v1/controller/secret":                        hands,
		"POST /legion/v1/controller/github-credential":             hands,
		"POST /legion/v1/controller/notice":                        reads,
		"POST /legion/v1/escalations":                              rolesOwn,
		"POST /legion/v1/stall/stopped":                            rolesOwn,
		"POST /legion/v1/handoff/complete":                         rolesOwn,
		"POST /legion/v1/issues/status":                            rolesOwn,
		"POST /legion/v1/agents/stop":                              stops,
		"POST /legion/v1/agents/suspend":                           stops,
		"POST /legion/v1/gates/register":                           rolesOwn,
		"POST /legion/v1/plans/register":                           rolesOwn,
		"POST /legion/v1/tasks/stop":                               rolesOwn,
		"POST /legion/v1/waves/release":                            rolesOwn,
		"POST /legion/v1/phase/backward":                           rolesOwn,
		"POST /legion/v1/phase/retry":                              rolesOwn,
		"POST /legion/v1/signoff":                                  rolesOwn,
		"POST /legion/v1/roots/close":                              rolesOwn,
		"POST /legion/v1/defects/report":                           rolesOwn,
		"POST /legion/v1/defects/withdraw":                         rolesOwn,
		"POST /legion/v1/children/park":                            "the removed route, which refuses every request",
		"POST /legion/v1/children/rerun":                           rolesOwn,
		"POST /legion/v1/intake/replay":                            fact,
		"POST /legion/v1/intake/discard":                           fact,
		"POST /legion/v1/project/pause":                            pauses,
		"POST /legion/v1/project/resume":                           pauses,
		"POST /legion/v1/project/p0-bound":                         fact,
		"POST /legion/v1/project/p0-bound/clear":                   fact,
		"POST /legion/v1/issues/pod-release-confirmation":          consents,
		"GET /legion/v1/issues/pod-release-records":                reads,
		"GET /legion/v1/operator/claims":                           reads,
		"POST /legion/v1/operator/claims/{token}/suspend":          stops,
		"POST /legion/v1/operator/claims/{token}/stop":             stops,
		"POST /legion/v1/operator/claims/{token}/forget-session":   names,
		"POST /legion/v1/operator/claims/{token}/release-names":    names,
		"POST /legion/v1/operator/claims/{token}/close":            stops,
		"POST /legion/v1/operator/intake/replay":                   fact,
		"POST /legion/v1/operator/intake/discard":                  fact,
		"POST /legion/v1/operator/project/pause":                   pauses,
		"POST /legion/v1/operator/project/resume":                  pauses,
		"POST " + ProjectReleaseRoute:                              ownRoutes,
		"GET " + ProjectReleaseRoute:                               ownRoutes,
		"POST /legion/v1/operator/project/p0-bound":                fact,
		"POST /legion/v1/operator/project/p0-bound/clear":          fact,
		"POST /legion/v1/operator/issues/pod-release-confirmation": consents,
		"GET /legion/v1/operator/issues/pod-release-records":       reads,
		"/": "the catch-all, which answers no route",
	}

	served := (&server{}).routes()
	if len(served) == 0 {
		t.Fatal("the server's table holds no route: the test read nothing")
	}
	seen := make(map[string]bool, len(served))
	ran := make(map[string]bool, len(refusals))
	for _, route := range served {
		seen[route.pattern] = true
		cases, isRefused := refusedBy[route.pattern]
		why, isLet := lets[route.pattern]
		switch {
		case isRefused && isLet:
			t.Errorf("the route %q is both refused and let answer (%q); choose one", route.pattern, why)
			continue
		case isLet:
			continue
		case !isRefused:
			t.Errorf("the route %q has no row here: decide whether the project release refuses it", route.pattern)
			continue
		}
		for _, name := range cases {
			run, ok := refusals[name]
			if !ok {
				t.Errorf("the route %q names the case %q, which is no case here", route.pattern, name)
				continue
			}
			if !ran[name] {
				ran[name] = true
				t.Run(name, run)
			}
		}
	}
	for pattern := range refusedBy {
		if !seen[pattern] {
			t.Errorf("the refused route %q is no longer served", pattern)
		}
	}
	for pattern := range lets {
		if !seen[pattern] {
			t.Errorf("the route %q let answer here is no longer served", pattern)
		}
	}
	for name := range refusals {
		if !ran[name] {
			t.Errorf("the case %q drives the refusal of no route served", name)
		}
	}
}

// The routes the project release does not hold still answer while it holds: an operator's suspend
// and stop end processes and start none, which is what a release needs of a left pod's claims.
func TestProjectReleaseLeavesTheSuspendOfAClaimToTheOperator(t *testing.T) {
	t.Run("suspend", func(t *testing.T) {
		h, released := projectReleaseHarness(t)
		token := readyImplementer(t, h)
		released.Store(true)
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil); recorder.Code != http.StatusOK {
			t.Fatalf("suspend while the project is released = %d, want 200; body %s", recorder.Code, recorder.Body)
		}
		if got := h.stored(token); got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByOperator {
			t.Fatalf("after the suspend the claim is %s by %q, want suspended by the operator", got.State, got.SuspendedBy)
		}
	})
	t.Run("stop", func(t *testing.T) {
		h, released := projectReleaseHarness(t)
		token := readyImplementer(t, h)
		released.Store(true)
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
			t.Fatalf("stop while the project is released = %d, want 200; body %s", recorder.Code, recorder.Body)
		}
		if state := h.stored(token).State; state != supervise.StateRetired {
			t.Fatalf("after the stop the claim is %s, want it retired", state)
		}
	})
}

// A start the project release refuses at the runtime after the route's own check let it through:
// the operator's retry of a failed architect is answered under way, 202, and its start then meets
// runtime.ErrProjectReleased, which the machine answers marked routine (supervise's
// startWaitsForRelease). Nobody has to act on that refusal, since the operator who released the
// project asked for it, so the line of the start's end is at Debug (logStartEnded,
// supervise.DecisionErrorLevel), where any other failure of the start is at Error.
//
// The negative control is logStartEnded logging every error through logFailure:
// the end of the start the release refused is logged at Error.
func TestAStartTheReleaseRefusesAtTheRuntimeAfterTheRouteAnsweredLogsNoError(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refusal error
		level   string
	}{
		{"the release's refusal", fmt.Errorf("sandbox runtime: create sandbox: %w", runtime.ErrProjectReleased), "level=DEBUG "},
		{"any other refusal", errors.New("the runtime refused the start"), "level=ERROR "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := projectReleaseHarness(t)
			token := failedRoot(t, h)
			before := h.stored(token).Generation
			hung := hangStarts(t, h, tc.refusal)

			recorder := answerWithin(t, "the retry of the failed architect", func() *httptest.ResponseRecorder {
				return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
			})

			operatorLaunching(t, recorder, before)
			hung.release()
			ended := testwait.Until(t, "the line of the end of the start the route answered under way", func() ([]string, bool) {
				lines := h.serverLog.lines("api: a start answered while it ran ended in an error")
				return lines, len(lines) > 0
			})
			if len(ended) != 1 || !strings.Contains(ended[0], tc.level) || !strings.Contains(ended[0], "claim="+string(token)) {
				t.Fatalf("the start's end was logged as %q, want one line at %q naming %s", ended, tc.level, token)
			}
			if tc.level == "level=DEBUG " {
				if errorLines := h.serverLog.lines("level=ERROR"); len(errorLines) != 0 {
					t.Fatalf("the start the release refused at the runtime logged %q at Error, want nothing", errorLines)
				}
			}
		})
	}
}
