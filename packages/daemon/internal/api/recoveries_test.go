package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func assertRecoveryRefusal(t *testing.T, refusal *Refusal, status int, code, message string) {
	t.Helper()
	if refusal == nil || refusal.Status != status || refusal.Code != code || refusal.Message != message {
		t.Fatalf("refusal = %+v, want status %d, code %q and message %q", refusal, status, code, message)
	}
}

func mustRecoveries(t *testing.T, opts Options) *Recoveries {
	t.Helper()
	recoveries, err := NewRecoveries(opts)
	if err != nil {
		t.Fatalf("construct recoveries: %v", err)
	}
	return recoveries
}

func TestNewRecoveriesRequiresSharedRouteDecisions(t *testing.T) {
	t.Parallel()
	if got, err := NewRecoveries(Options{}); got != nil || !errors.Is(err, errRecoveryDecisionsRequired) {
		t.Fatalf("without shared decisions, got %v, error %v; want no recovery value and the constructor error", got, err)
	}
	shared := NewRouteDecisions()
	recoveries := mustRecoveries(t, Options{Decisions: shared})
	if recoveries.server.decisions != shared {
		t.Error("the recovery effects did not retain the caller's shared route decisions")
	}
	for _, caller := range []string{"effect", "HTTP route"} {
		t.Run(caller+" holds the shared decision", func(t *testing.T) {
			h := newPauseHarness(t, pauseCapable())
			opts := h.pauseOptions(h.svc)
			decisions := h.decisions
			effect := mustRecoveries(t, opts)
			token := readyImplementer(t, h.harness)
			conn := connected(h.harness, token)
			release := conn.HoldCompact()
			released := false
			defer func() {
				if !released {
					release()
				}
			}()
			done := make(chan *Refusal, 1)
			if caller == "effect" {
				go func() {
					_, refusal := effect.Compact(context.Background(), token, supervise.SuspendedByOperator)
					done <- refusal
				}()
			} else {
				go func() {
					response := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)
					if response.Code != http.StatusOK {
						done <- &Refusal{Status: response.Code, Message: response.Body.String()}
						return
					}
					done <- nil
				}()
			}
			waitForCompacting(t, h.harness, token)
			if !decisions.Holds(token) {
				t.Fatalf("the %s did not hold the shared decision while compaction waited", caller)
			}
			release()
			released = true
			if refusal := <-done; refusal != nil {
				t.Fatalf("the %s refused compaction: %+v", caller, refusal)
			}
			if decisions.Holds(token) {
				t.Fatalf("the %s left its shared decision held after compaction", caller)
			}
		})
	}
}

// TestRecoveriesAnswerAsTheRoutesDo compares the same refusal at the effect and the route.
// It catches a recovery that omits a refusal, or changes its status or code when called by the daemon.
func TestRecoveriesAnswerAsTheRoutesDo(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, response *httptest.ResponseRecorder, refusal *Refusal, status int, code string) {
		t.Helper()
		if response.Code != status {
			t.Fatalf("route status = %d, want %d: %s", response.Code, status, response.Body)
		}
		var body Failure
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode route refusal: %v", err)
		}
		if body.Code != code {
			t.Fatalf("route code = %q, want %q", body.Code, code)
		}
		if refusal == nil || refusal.Status != status || refusal.Code != code {
			t.Fatalf("effect refusal = %+v, want status %d and code %q", refusal, status, code)
		}
		if refusal.Message != body.Error {
			t.Errorf("effect message = %q, route message = %q", refusal.Message, body.Error)
		}
	}

	t.Run("compact succeeds", func(t *testing.T) {
		h := newPauseHarness(t, pauseCapable())
		token := readyImplementer(t, h.harness)
		conn := connected(h.harness, token)
		response := compactDoors()[0].ask(t, h.harness, "LEGION-209", claim.RoleImplementer)
		if answer := decodeCompaction(t, response); !answer.Compacted {
			t.Fatalf("route did not compact: %+v", answer)
		}
		answer, refusal := mustRecoveries(t, h.pauseOptions(h.svc)).Compact(context.Background(), token, supervise.SuspendedByOperator)
		if refusal != nil || !answer.Compacted {
			t.Fatalf("effect compacted = %+v, refusal = %+v", answer, refusal)
		}
		if count := len(conn.Compactions()); count != 2 {
			t.Fatalf("session received %d compactions, want one from each caller", count)
		}
	})

	t.Run("compact on another backend", func(t *testing.T) {
		h := newPauseHarness(t, pauseCapable())
		opts := h.pauseOptions(h.svc)
		opts.Backend = byRole(func(claim.Role) runtime.Backend { return runtime.BackendClaude })
		h.handler = NewServer("127.0.0.1", 8437, opts).Handler
		token := readyImplementer(t, h.harness)
		response := compactDoors()[0].ask(t, h.harness, "LEGION-209", claim.RoleImplementer)
		_, refusal := mustRecoveries(t, opts).Compact(context.Background(), token, supervise.SuspendedByOperator)
		check(t, response, refusal, http.StatusConflict, "CLAIM_NOT_ON_OMP")
	})
	t.Run("compact whose harness read fails", func(t *testing.T) {
		h := newPauseHarness(t, pauseCapable())
		opts := h.pauseOptions(h.svc)
		opts.Backend = func(context.Context, string, claim.Role) (runtime.Backend, error) {
			return "", errors.New("the plan of the claim's issue could not be read")
		}
		h.handler = NewServer("127.0.0.1", 8437, opts).Handler
		token := readyImplementer(t, h.harness)
		conn := connected(h.harness, token)
		before := h.stored(token)
		response := compactDoors()[0].ask(t, h.harness, "LEGION-209", claim.RoleImplementer)
		_, refusal := mustRecoveries(t, opts).Compact(context.Background(), token, supervise.SuspendedByOperator)
		check(t, response, refusal, http.StatusInternalServerError, "RECORD_UNAVAILABLE")
		if want := "could not read the harness of " + string(token); refusal.Message != want {
			t.Errorf("effect message = %q, want %q", refusal.Message, want)
		}
		if count := len(conn.Compactions()); count != 0 {
			t.Errorf("session received %d compactions, want none from a refused compaction", count)
		}
		if after := h.stored(token); after.State != before.State || after.Session != before.Session {
			t.Errorf("claim is %s on session %q after the refusals, want it as it was: %s on %q",
				after.State, after.Session, before.State, before.Session)
		}
	})
	t.Run("compact under any caller's context carries the deployment's roles", func(t *testing.T) {
		h := newPauseHarness(t, pauseCapable())
		opts := h.pauseOptions(h.svc)
		opts.Deployment = deploymentWithChecker()
		opts.Backend = func(ctx context.Context, _ string, _ claim.Role) (runtime.Backend, error) {
			if !pods.ClaimNameReserved(ctx, "checker", claim.RoleImplementer) {
				return "", errors.New("the read carried no claim-role catalogue of the deployment")
			}
			return runtime.BackendOmp, nil
		}
		h.handler = NewServer("127.0.0.1", 8437, opts).Handler
		token := readyImplementer(t, h.harness)
		conn := connected(h.harness, token)
		response := compactDoors()[0].ask(t, h.harness, "LEGION-209", claim.RoleImplementer)
		if answer := decodeCompaction(t, response); !answer.Compacted {
			t.Fatalf("route did not compact: %+v", answer)
		}
		for name, ctx := range map[string]context.Context{
			"a bare context":                   context.Background(),
			"a context of Legion's roles only": pods.WithClaimRoles(context.Background(), claim.Roles),
		} {
			answer, refusal := mustRecoveries(t, opts).Compact(ctx, token, supervise.SuspendedByOperator)
			if refusal != nil || !answer.Compacted {
				t.Fatalf("effect under %s compacted = %+v, refusal = %+v; want the route's compaction", name, answer, refusal)
			}
		}
		if count := len(conn.Compactions()); count != 3 {
			t.Fatalf("session received %d compactions, want one from each of the three callers", count)
		}
	})
	t.Run("compact a stopped claim", func(t *testing.T) {
		h := newPauseHarness(t, pauseCapable())
		token := suspendedImplementer(t, h.harness, supervise.SuspendedByDaemon)
		response := compactDoors()[0].ask(t, h.harness, "LEGION-209", claim.RoleImplementer)
		_, refusal := mustRecoveries(t, h.pauseOptions(h.svc)).Compact(context.Background(), token, supervise.SuspendedByOperator)
		check(t, response, refusal, http.StatusConflict, "CLAIM_NOT_RUNNING")
	})
	t.Run("fresh session of controller", func(t *testing.T) {
		h := newPauseHarness(t, pauseCapable())
		token, _ := h.launchController()
		response := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", RetryRequest{FreshSession: true})
		_, _, refusal := mustRecoveries(t, h.pauseOptions(h.svc)).FreshSession(context.Background(), token, supervise.SuspendedByOperator)
		check(t, response, refusal, http.StatusConflict, "NOT_THE_CONTROLLER")
	})
	t.Run("missing claim", func(t *testing.T) {
		h := newPauseHarness(t, pauseCapable())
		token := freshSessionToken(t, "LEGION-777", claim.RoleTester)
		grant := h.controllerSession()
		for _, action := range []string{"compact", "fresh-session"} {
			response := h.request(http.MethodPost, "/legion/v1/claims/"+action,
				ClaimRequest{GrantID: grant, Issue: "LEGION-777", Role: string(claim.RoleTester)}, nil)
			r := mustRecoveries(t, h.pauseOptions(h.svc))
			var refusal *Refusal
			if action == "compact" {
				_, refusal = r.Compact(context.Background(), token, supervise.SuspendedByController)
			} else {
				_, _, refusal = r.FreshSession(context.Background(), token, supervise.SuspendedByController)
			}
			check(t, response, refusal, http.StatusNotFound, "NO_CLAIM")
		}
		for _, action := range []string{"compact", "retry"} {
			response := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+action, nil)
			var body map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode operator refusal: %v", err)
			}
			if response.Code != http.StatusNotFound || len(body) != 1 || body["error"] != "no claim "+string(token) {
				t.Fatalf("operator %s answered %d %v; want the sentence-only missing-claim refusal", action, response.Code, body)
			}
		}
	})
	t.Run("paused project", func(t *testing.T) {
		h := newPauseHarness(t, pauseCapable())
		token := readyImplementer(t, h.harness)
		began := beganPause(t, h.pauseOK(operatorPauseRoute, OperatorPauseRequest{Reason: "a provider outage"}, bearer))
		for _, action := range []string{"compact", "retry"} {
			var body any
			if action == "retry" {
				body = RetryRequest{FreshSession: true}
			}
			response := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+action, body)
			var pause PauseFailure
			if err := json.Unmarshal(response.Body.Bytes(), &pause); err != nil {
				t.Fatalf("decode pause refusal: %v", err)
			}
			if pause.Pause == nil || pause.Pause.ID != began.ID {
				t.Fatalf("route lost standing pause: %+v", pause)
			}
			r := mustRecoveries(t, h.pauseOptions(h.svc))
			var refusal *Refusal
			if action == "compact" {
				_, refusal = r.Compact(context.Background(), token, supervise.SuspendedByOperator)
			} else {
				_, _, refusal = r.FreshSession(context.Background(), token, supervise.SuspendedByOperator)
			}
			check(t, response, refusal, http.StatusConflict, "PROJECT_PAUSED")
			if refusal.pause == nil || refusal.pause.Pause == nil || refusal.pause.Pause.ID != began.ID {
				t.Fatalf("effect lost standing pause: %+v", refusal)
			}
		}
	})
	t.Run("fresh session starts again", func(t *testing.T) {
		h := freshSessionHarness(t, &phaseRestarter{})
		token := suspendedImplementer(t, h, supervise.SuspendedByDaemon)
		after, started, refusal := mustRecoveries(t, Options{
			Supervisor: h.supervisor, Pool: h.store.Pool(), Record: record.NewStore(), Decisions: h.decisions,
			Handlers: []intake.Handler{&phaseRestarter{}},
		}).FreshSession(h.ctx, token, supervise.SuspendedByOperator)
		if refusal != nil || !started {
			t.Fatalf("fresh session = %+v, started %v, refusal %+v", after, started, refusal)
		}
	})
	t.Run("fresh session starts while its phase task waits for a slot", func(t *testing.T) {
		records := record.NewStore()
		engine := workflow.New(records, workflow.Config{Project: testDispatchProject, Repositories: testRepositories,
			Steps: config.DesignGateRootIssues.Steps()}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
		h := freshSessionHarness(t, engine)
		waitingTree(t, h)
		token := controllerSuspendedImplementer(t, h)
		spawns, resumes := len(h.runtime.CallsOf("Spawn")), len(h.runtime.CallsOf("Resume"))
		answer, started, refusal := mustRecoveries(t, Options{
			Supervisor: h.supervisor, Project: testProject, DispatchProject: testDispatchProject,
			Pool: h.store.Pool(), Record: records, Releaser: h.runtime, Trees: h.store, Decisions: h.decisions,
			Handlers: []intake.Handler{engine},
		}).FreshSession(h.ctx, token, supervise.SuspendedByController)
		if !started || refusal != nil {
			t.Fatalf("fresh session started = %v, refusal = %+v; want a started claim", started, refusal)
		}
		want := string(token) + " is back in a new session, and the task of its phase implementing " +
			"waits for an admission slot of LEGION-209, which holds none; `read_state` (`legion claims list`) shows its state"
		if answer.PhaseNotRestarted != want {
			t.Errorf("effect answer says %q, want %q", answer.PhaseNotRestarted, want)
		}
		m, _ := h.supervisor.Machine(token)
		if after := m.View().Claim; after.State != supervise.StateLaunching || after.Session != "" {
			t.Fatalf("claim is %s with session %q, want it launching in a new session", after.State, after.Session)
		}
		startEnded(h, token)
		if got := len(h.runtime.CallsOf("Spawn")); got != spawns+1 {
			t.Errorf("fresh session made %d spawns, want %d", got, spawns+1)
		}
		if got := len(h.runtime.CallsOf("Resume")); got != resumes {
			t.Errorf("fresh session made %d resumes, want %d: the new session must be spawned", got, resumes)
		}
	})
	t.Run("fresh session waits for an admission slot", func(t *testing.T) {
		h := freshSessionHarness(t, &phaseRestarter{})
		token := stoppedWaitingImplementer(t, h)
		answer, started, refusal := mustRecoveries(t, Options{
			Supervisor: h.supervisor, Pool: h.store.Pool(), Record: record.NewStore(), Decisions: h.decisions,
			Handlers: []intake.Handler{&phaseRestarter{}},
		}).FreshSession(h.ctx, token, supervise.SuspendedByOperator)
		if refusal != nil || started || !strings.Contains(answer.PhaseNotRestarted, "waits for an admission slot") {
			t.Fatalf("fresh session = %+v, started %v, refusal %+v; want a start waiting for its slot", answer, started, refusal)
		}
	})
	t.Run("fresh session under any caller's context carries the deployment's roles", func(t *testing.T) {
		callers := map[string]context.Context{
			"route":                       nil,
			"effect under a bare context": context.Background(),
			"effect under a context of Legion's roles only": pods.WithClaimRoles(context.Background(), claim.Roles),
		}
		notes := map[string]string{}
		for caller, ctx := range callers {
			facts := &catalogueRequired{}
			h := newHarness(t)
			opts := Options{
				Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
				Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store, Decisions: h.decisions,
				Handlers: []intake.Handler{facts}, Deployment: deploymentWithChecker(),
			}
			h.handler = NewServer("127.0.0.1", 8437, opts).Handler
			token, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
			h.ready(token, "ses_implementer", 1)
			workingIssue(t, h, phase.Implementing)
			if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
				t.Fatalf("stop = %d, want 200; body %s", recorder.Code, recorder.Body)
			}
			if caller == "route" {
				response := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", RetryRequest{FreshSession: true})
				if response.Code != http.StatusAccepted {
					t.Fatalf("route answered %d: %s; want 202", response.Code, response.Body)
				}
				notes[caller] = freshSessionNote(t, response)
			} else {
				answer, _, refusal := mustRecoveries(t, opts).FreshSession(ctx, token, supervise.SuspendedByOperator)
				if refusal != nil {
					t.Fatalf("%s = %+v, refusal %+v; want the route's start, not a refusal", caller, answer, refusal)
				}
				notes[caller] = answer.PhaseNotRestarted
			}
			if got := len(facts.recorded()); got != 1 {
				t.Fatalf("%s: the workflow took %d facts, want the one restart of the phase", caller, got)
			}
		}
		for caller, note := range notes {
			if note != notes["route"] || !strings.Contains(note, "waits for an admission slot") {
				t.Errorf("%s says %q, the route says %q; want the route's restart waiting for its slot", caller, note, notes["route"])
			}
		}
	})
	t.Run("fresh session refused after stop", func(t *testing.T) {
		h := compactHarness(t, nil)
		token := workingAfterTheRelaunchWasRefused(t, h, aDeath())
		h.runtime.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
		answer, started, refusal := mustRecoveries(t, Options{
			Supervisor: h.supervisor, Pool: h.store.Pool(), Record: record.NewStore(), Decisions: h.decisions,
		}).FreshSession(h.ctx, token, supervise.SuspendedByOperator)
		if started || refusal == nil || !refusal.AfterStop ||
			!strings.Contains(answer.PhaseNotRestarted, "was stopped for a fresh session") {
			t.Fatalf("fresh session = %+v, started %v, refusal %+v; want a refusal after the stop", answer, started, refusal)
		}
	})
}

// deploymentWithChecker is Legion's roles and checker, a role of the deployment's own, whose name
// the claim-role catalogue reserves (pods.ClaimRolesOf) and Legion's built-in roles do not.
func deploymentWithChecker() plan.Deployment {
	deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
	deployment.Roles["checker"] = plan.RoleDef{Name: "checker", Type: plan.TypeTesting}
	return deployment
}

// catalogueRequired reads the context the recovery hands the workflow's handlers: it refuses a fact
// applied under a context that does not reserve checker's name (pods.ClaimNameReserved), and
// records every other fact. The production workflow sets its own catalogue when it opens a fact
// (workflow.Engine.OpenFact), so this checks what the recovery passes on, for any handler that
// reads it.
type catalogueRequired struct{ factRecorder }

func (c *catalogueRequired) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if !pods.ClaimNameReserved(ctx, "checker", claim.RoleTester) {
		return intake.Result{Refusal: &intake.Refusal{Status: http.StatusConflict,
			Message: "the fact carried no claim-role catalogue of the deployment"}}, nil
	}
	return c.factRecorder.Apply(ctx, tx, fact)
}

// A daemon caller of FreshSession tells what a refused fresh session had already done to the claim
// by the Refusal's typed fields alone, as the routes tell it by answering a current caller 200: a
// failure of the daemon's own after the forget, the workflow's refusal after it, a refusal after
// this request both stopped the claim and left its session behind, and two refusals before
// anything changed: the controller's, and the operator's suspension holding a claim that records a
// session, which the request did not leave behind.
func TestAFreshSessionRefusalSaysWhatItHadDoneToTheClaim(t *testing.T) {
	recoveries := func(h *harness, handler intake.Handler) *Recoveries {
		return mustRecoveries(t, Options{
			Supervisor: h.supervisor, Project: testProject, Controller: h.store, Pool: h.store.Pool(),
			Record: record.NewStore(), Releaser: h.runtime, Trees: h.store, Decisions: h.decisions,
			Handlers: []intake.Handler{handler},
		})
	}
	for _, tc := range []struct {
		name       string
		refused    func(t *testing.T) *Refusal
		leftBehind string
		afterStop  bool
	}{
		{"a failure of the daemon's own after the forget", func(t *testing.T) *Refusal {
			h, token := stoppedImplementer(t, &failingRestarter{})
			_, _, refusal := recoveries(h, &failingRestarter{}).FreshSession(h.ctx, token, supervise.SuspendedByOperator)
			return refusal
		}, "ses_implementer", false},
		{"the workflow's refusal after the forget", func(t *testing.T) *Refusal {
			facts := &heldRetrier{lingers: true}
			h, token := stoppedImplementer(t, facts)
			heldIssue(t, h, phase.Implementing)
			_, _, refusal := recoveries(h, facts).FreshSession(h.ctx, token, supervise.SuspendedByOperator)
			return refusal
		}, "ses_implementer", false},
		{"a refusal after this request's stop and forget", func(t *testing.T) *Refusal {
			h := compactHarness(t, nil)
			token := workingAfterTheRelaunchWasRefused(t, h, aDeath())
			h.runtime.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			_, _, refusal := recoveries(h, &phaseRestarter{}).FreshSession(h.ctx, token, supervise.SuspendedByOperator)
			return refusal
		}, "ses_implementer", true},
		{"the controller's refusal before anything changed", func(t *testing.T) *Refusal {
			h := newHarness(t)
			token, _ := h.launchController()
			_, _, refusal := recoveries(h, &phaseRestarter{}).FreshSession(h.ctx, token, supervise.SuspendedByOperator)
			return refusal
		}, "", false},
		{"the operator's suspension before the forget of a recorded session", func(t *testing.T) *Refusal {
			h := freshSessionHarness(t, &phaseRestarter{})
			token := suspendedImplementer(t, h, supervise.SuspendedByOperator)
			if session := h.stored(token).Session; session == "" {
				t.Fatal("the suspended implementer records no session, so this case could not tell one left behind")
			}
			_, _, refusal := recoveries(h, &phaseRestarter{}).FreshSession(h.ctx, token, supervise.SuspendedByController)
			return refusal
		}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusal := tc.refused(t)
			if refusal == nil {
				t.Fatal("the fresh session returned no refusal")
			}
			if refusal.SessionLeftBehind != tc.leftBehind || refusal.AfterStop != tc.afterStop {
				t.Fatalf("refusal says it left session %q behind, stopped %v; want %q, stopped %v",
					refusal.SessionLeftBehind, refusal.AfterStop, tc.leftBehind, tc.afterStop)
			}
		})
	}
}
