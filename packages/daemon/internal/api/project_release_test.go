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
	for _, contract := range []int{at - 1, DaemonAPIVersion()} {
		t.Run(fmt.Sprintf("contract %d", contract), func(t *testing.T) {
			h, released := projectReleaseHarness(t)
			token := readyImplementer(t, h)
			wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/stop", "LEGION-209", claim.RoleImplementer),
				http.StatusOK, AgentActionResponse{State: "queued", Claim: string(token)})
			m, found := h.supervisor.Machine(token)
			if !found {
				t.Fatal("the retry fixture has no queued worker")
			}
			overlapped := false
			log := releaseDuringRetryLog{Handler: slog.NewTextHandler(h.serverLog, nil), overlap: func() {
				overlapped = true
				// Model the queued start running just before the project release reaches the claim.
				if err := m.Handle(h.ctx, supervise.RequestAskedRetry{Claim: token, By: supervise.AskedByController}); err != nil {
					t.Fatalf("apply queued retry: %v", err)
				}
				h.ready(token, "ses_implementer", m.View().Generation)
				released.Store(true)
				if err := m.Handle(h.ctx, supervise.RequestEnd{Claim: token, ProjectRelease: true}); err != nil {
					t.Fatalf("stop the worker for the release: %v", err)
				}
			}}
			h.handler = NewServer("127.0.0.1", 8437, Options{
				Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
				Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
				Handlers: []intake.Handler{&phaseRestarter{}}, ProjectReleaseHolds: released.Load, Log: slog.New(log),
			}).Handler
			grant := controllerGrant(t, h)
			answer := h.request(http.MethodPost, "/legion/v1/agents/retry",
				ClaimRequest{GrantID: grant.GrantID, Issue: "LEGION-209", Role: string(claim.RoleImplementer)}, stating(contract))
			keys := keysOf(t, answer.Body.Bytes())
			wantAgentActionAnswer(t, answer, http.StatusAccepted, AgentActionResponse{
				State: "queued", PhaseNotRestarted: string(token) + " stays queued, and the start of its phase implementing " +
					"waits for an admission slot of LEGION-209, which holds none; `read_state` (`legion claims list`) shows its state",
			})
			c := h.stored(token)
			if !overlapped || !c.ProjectReleased() || c.Session != "ses_implementer" || ReleasedClaimEndOf(c) != ReleasedClaimProjectRelease {
				t.Fatalf("after retry overlapped=%t, state=%s, release stop=%t, session=%q; want a queued release stop with its session kept",
					overlapped, c.State, c.ReleaseStopped, c.Session)
			}
			for _, name := range []string{"suspendedBy", "suspensionHeld", "suspensionHeldBy"} {
				if _, ok := keys[name]; ok {
					t.Errorf("retry exposed the removed key %s", name)
				}
			}
		})
	}
}

func TestProjectReleaseRefusesRecoveryAtItsLockedBeforeAct(t *testing.T) {
	for _, action := range []string{"compact", "fresh-session"} {
		for _, tc := range []struct {
			name       string
			holdAt     int32
			wantWrites int32
		}{
			{"before the acting mark", 2, 0},
			{"after the acting mark", 3, 1},
		} {
			t.Run(action+"/"+tc.name, func(t *testing.T) {
				h := newPauseHarness(t)
				token := readyImplementer(t, h.harness)
				conn := connected(h.harness, token)
				before := h.stored(token)
				calls := len(h.runtime.Calls())
				var checks, marks atomic.Int32
				opts := h.pauseOptions(h.svc)
				// The first check lets the effect proceed. Set the release at the
				// locked check just before or just after the acting mark write.
				opts.ProjectReleaseHolds = func() bool { return checks.Add(1) >= tc.holdAt }
				r := mustRecoveries(t, opts)
				act := RecoveryOptions{BeforeAct: func(context.Context, supervise.Claim) error {
					marks.Add(1)
					return nil
				}}
				var refusal *Refusal
				var acted bool
				if action == "compact" {
					var answer CompactResponse
					answer, refusal = r.Compact(h.ctx, token, supervise.AskedByDaemon, act)
					acted = answer.Compacted
				} else {
					_, acted, refusal = r.FreshSession(h.ctx, token, supervise.AskedByDaemon, act)
				}
				if acted || refusal == nil || refusal.Code != projectReleased || refusal.Status != http.StatusConflict ||
					refusal.AfterStop || refusal.SessionLeftBehind != "" || marks.Load() != tc.wantWrites || checks.Load() != tc.holdAt {
					t.Fatalf("acted=%t, refusal=%+v, %d mark writes, %d checks; want only PROJECT_RELEASED with %d writes and %d checks",
						acted, refusal, marks.Load(), checks.Load(), tc.wantWrites, tc.holdAt)
				}
				after := h.stored(token)
				if after.State != before.State || after.Session != before.Session || after.Generation != before.Generation ||
					len(h.runtime.Calls()) != calls || len(conn.Compactions()) != 0 {
					t.Fatal("the refused recovery changed the claim, reached the runtime or asked the shim")
				}
			})
		}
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

// A project release refuses routes that start or prompt a role before they change a claim.
// The same request with the mark clear reaches its usual outcome. The route census below
// requires a decision for every route the server serves.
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
			conn := connected(h, token)
			released.Store(true)
			route := "/legion/v1/operator/claims/" + string(token) + "/deliver"
			wantReleaseRefusal(t, h.operator(http.MethodPost, route, DeliverRequest{Task: "Continue implementing."}), "deliver")
			if pending := h.stored(token).Pending; pending != nil {
				t.Fatalf("the refused deliver left the task %+v on the claim", pending)
			}
			released.Store(false)
			if recorder := h.operator(http.MethodPost, route, DeliverRequest{Task: "Continue implementing."}); recorder.Code != http.StatusOK {
				t.Fatalf("deliver with the mark clear = %d, want 200; body %s", recorder.Code, recorder.Body)
			}
			settled(h, token)
			if prompts := conn.Prompts(); len(prompts) != 1 {
				t.Fatalf("the connection was sent %d prompts with the mark clear, want the task", len(prompts))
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

		"the controller's retry and pod update": func(t *testing.T) {
			h, released := projectReleaseHarness(t)
			implementer := readyImplementer(t, h)
			wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/stop", "LEGION-209", claim.RoleImplementer),
				http.StatusOK, AgentActionResponse{State: "queued", Claim: string(implementer)})
			planner, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RolePlanner)
			h.ready(planner, "ses_planner", 1)
			grant := controllerGrant(t, h).GrantID
			released.Store(true)
			before, err := testpg.ClaimSnapshot(h.ctx, h.store, testProject)
			if err != nil {
				t.Fatal(err)
			}
			calls := len(h.runtime.Calls())
			wantReleaseRefusal(t, askAgentAction(t, h, "/legion/v1/agents/retry", "LEGION-209", claim.RoleImplementer), "retry")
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

			// The controller's stop starts nothing, so it still runs.
			wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/stop", "LEGION-209", claim.RolePlanner),
				http.StatusOK, AgentActionResponse{State: "queued", Claim: string(planner)})

			released.Store(false)
			wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/retry", "LEGION-209", claim.RoleImplementer),
				http.StatusAccepted, AgentActionResponse{State: "queued", PhaseNotRestarted: string(implementer) +
					" stays queued, and the start of its phase implementing waits for an admission slot of LEGION-209, " +
					"which holds none; `read_state` (`legion claims list`) shows its state"})
			if got := h.stored(implementer); got.Session != "ses_implementer" {
				t.Fatalf("after the retry with the mark clear the implementer has session %q, want its kept session", got.Session)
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
		"POST /legion/v1/operator/claims/{token}/retry":   {"retry", "fresh session: the operator's retry --fresh-session"},
		"POST /legion/v1/claims/fresh-session":            {"fresh session: the controller's fresh_session"},
		"POST /legion/v1/operator/claims/{token}/compact": {"compaction: the operator's claims compact"},
		"POST /legion/v1/claims/compact":                  {"compaction: the controller's compact"},
		"POST /legion/v1/agents/retry":                    {"the controller's retry and pod update"},
		"POST /legion/v1/issues/pod-update":               {"the controller's retry and pod update"},
	}
	// lets is each route the release lets answer, with why.
	const (
		reads     = "it reads, and starts or prompts no role"
		rolesOwn  = "a role's own report or request: the machines hand no claim a task while the release holds, and a start of the fact it records waits in the outbox until the next boot (record.HeldByProjectRelease)"
		stops     = "it stops processes and starts none"
		hands     = "it hands the controller a grant or a credential, and starts or prompts no role"
		fact      = "it records a fact of the project or of its intake, and a start the fact leads to waits in the outbox until the next boot (record.HeldByProjectRelease)"
		consents  = "it records a person's confirmation and starts or prompts no role"
		names     = "it changes what a claim's record holds of its sessions, and starts or prompts no role"
		gone      = "the removed route refuses every request"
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
		"POST /legion/v1/claims/release-records":                   gone,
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
		"POST /legion/v1/agents/suspend":                           gone,
		"POST /legion/v1/agents/resume":                            gone,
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
		"POST /legion/v1/children/park":                            gone,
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
		"POST /legion/v1/operator/claims/{token}/suspend":          gone,
		"POST /legion/v1/operator/claims/{token}/resume":           gone,
		"POST /legion/v1/operator/claims/{token}/stop":             stops,
		"POST /legion/v1/operator/claims/{token}/forget-session":   gone,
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

// The operator can still stop a running claim while the project release holds new starts.
func TestProjectReleaseLetsTheOperatorStopAClaim(t *testing.T) {
	h, released := projectReleaseHarness(t)
	token := readyImplementer(t, h)
	released.Store(true)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop while the project is released = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	c := h.stored(token)
	if c.State != supervise.StateQueued || c.ProjectReleased() || ReleasedClaimEndOf(c) != ReleasedClaimEnd(supervise.StateQueued) {
		t.Fatalf("after the operator stop: state=%s, release stop=%t; want an ordinary queued claim", c.State, c.ReleaseStopped)
	}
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
