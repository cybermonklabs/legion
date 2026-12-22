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
	"sync/atomic"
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
			h := newPauseHarness(t)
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
					_, refusal := effect.Compact(context.Background(), token, supervise.AskedByOperator, RecoveryOptions{})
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

// observeRecoveryAct checks the snapshot and the stored claim before any recovery write or
// runtime call. A start can continue on the machine's goroutine after its caller answers.
func observeRecoveryAct(t *testing.T, h *harness, token claim.Token, wantState supervise.ClaimState) (RecoveryOptions, func()) {
	t.Helper()
	before := h.stored(token)
	if before.State != wantState {
		t.Fatalf("claim starts %s, want %s", before.State, wantState)
	}
	runtimeCalls := len(h.runtime.Calls())
	var calls atomic.Int32
	return RecoveryOptions{BeforeAct: func(ctx context.Context, got supervise.Claim) error {
		calls.Add(1)
		if got.Token != token || got.Generation != before.Generation || got.State != wantState || got.Session != before.Session {
			t.Errorf("BeforeAct saw claim %s launch %d in %s on %q; want %s launch %d in %s on %q",
				got.Token, got.Generation, got.State, got.Session, token, before.Generation, wantState, before.Session)
		}
		stored, found, err := h.store.ReadClaim(ctx, token)
		if err != nil || !found || stored.Generation != before.Generation || stored.State != wantState || stored.Session != before.Session ||
			len(stored.LaunchFailureTimes) != len(before.LaunchFailureTimes) {
			t.Errorf("BeforeAct ran after the claim changed or could not read it: found %v, error %v, claim %s launch %d in %s on %q counting %d failed launches",
				found, err, stored.Token, stored.Generation, stored.State, stored.Session, len(stored.LaunchFailureTimes))
		}
		if got := len(h.runtime.Calls()); got != runtimeCalls {
			t.Errorf("BeforeAct saw %d runtime calls, want the %d from before the recovery", got, runtimeCalls)
		}
		return nil
	}}, func() {
		t.Helper()
		if got := calls.Load(); got != 1 {
			t.Errorf("BeforeAct ran %d times, want once", got)
		}
	}
}

func noRecoveryAct(t *testing.T) RecoveryOptions {
	t.Helper()
	return RecoveryOptions{BeforeAct: func(_ context.Context, got supervise.Claim) error {
		t.Errorf("BeforeAct ran for refused claim %s launch %d in %s", got.Token, got.Generation, got.State)
		return errors.New("a refused recovery must not ask to write its mark")
	}}
}

// TestRecoveriesAnswerAsTheRoutesDo drives the HTTP handler and recovery methods independently.
// A refusal must keep its status, code and message, and a successful recovery must act on the claim.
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
		h := newPauseHarness(t)
		token := readyImplementer(t, h.harness)
		conn := connected(h.harness, token)
		response := compactDoors()[0].ask(t, h.harness, "LEGION-209", claim.RoleImplementer)
		if answer := decodeCompaction(t, response); !answer.Compacted {
			t.Fatalf("route did not compact: %+v", answer)
		}
		opts, checked := observeRecoveryAct(t, h.harness, token, supervise.StateReady)
		answer, refusal := mustRecoveries(t, h.pauseOptions(h.svc)).Compact(context.Background(), token, supervise.AskedByDaemon, opts)
		checked()
		if refusal != nil || !answer.Compacted {
			t.Fatalf("effect compacted = %+v, refusal = %+v", answer, refusal)
		}
		if count := len(conn.Compactions()); count != 2 {
			t.Fatalf("session received %d compactions, want one from each caller", count)
		}
	})

	t.Run("compact on another backend", func(t *testing.T) {
		h := newPauseHarness(t)
		opts := h.pauseOptions(h.svc)
		opts.Backend = byRole(func(claim.Role) runtime.Backend { return runtime.BackendClaude })
		h.handler = NewServer("127.0.0.1", 8437, opts).Handler
		token := readyImplementer(t, h.harness)
		response := compactDoors()[0].ask(t, h.harness, "LEGION-209", claim.RoleImplementer)
		_, refusal := mustRecoveries(t, opts).Compact(context.Background(), token, supervise.AskedByOperator, noRecoveryAct(t))
		check(t, response, refusal, http.StatusConflict, "CLAIM_NOT_ON_OMP")
	})
	t.Run("compact whose harness read fails", func(t *testing.T) {
		h := newPauseHarness(t)
		opts := h.pauseOptions(h.svc)
		opts.Backend = func(context.Context, string, claim.Role) (runtime.Backend, error) {
			return "", errors.New("the plan of the claim's issue could not be read")
		}
		h.handler = NewServer("127.0.0.1", 8437, opts).Handler
		token := readyImplementer(t, h.harness)
		conn := connected(h.harness, token)
		before := h.stored(token)
		response := compactDoors()[0].ask(t, h.harness, "LEGION-209", claim.RoleImplementer)
		_, refusal := mustRecoveries(t, opts).Compact(context.Background(), token, supervise.AskedByOperator, noRecoveryAct(t))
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
		h := newPauseHarness(t)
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
			answer, refusal := mustRecoveries(t, opts).Compact(ctx, token, supervise.AskedByOperator, RecoveryOptions{})
			if refusal != nil || !answer.Compacted {
				t.Fatalf("effect under %s compacted = %+v, refusal = %+v; want the route's compaction", name, answer, refusal)
			}
		}
		if count := len(conn.Compactions()); count != 3 {
			t.Fatalf("session received %d compactions, want one from each of the three callers", count)
		}
	})
	t.Run("compact a queued claim whose session ended", func(t *testing.T) {
		h := newPauseHarness(t)
		token := endedImplementer(t, h.harness)
		response := compactDoors()[0].ask(t, h.harness, "LEGION-209", claim.RoleImplementer)
		_, refusal := mustRecoveries(t, h.pauseOptions(h.svc)).Compact(context.Background(), token, supervise.AskedByOperator, noRecoveryAct(t))
		check(t, response, refusal, http.StatusConflict, "CLAIM_NOT_RUNNING")
	})
	t.Run("compact without a shim", func(t *testing.T) {
		h := newPauseHarness(t)
		token := readyImplementer(t, h.harness)
		response := compactDoors()[0].ask(t, h.harness, "LEGION-209", claim.RoleImplementer)
		_, refusal := mustRecoveries(t, h.pauseOptions(h.svc)).Compact(context.Background(), token, supervise.AskedByOperator, noRecoveryAct(t))
		check(t, response, refusal, http.StatusConflict, "COMPACTION_FAILED")
	})
	t.Run("fresh session of controller", func(t *testing.T) {
		h := newPauseHarness(t)
		token, _ := h.launchController()
		response := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", RetryRequest{FreshSession: true})
		_, _, refusal := mustRecoveries(t, h.pauseOptions(h.svc)).FreshSession(context.Background(), token, supervise.AskedByOperator, noRecoveryAct(t))
		check(t, response, refusal, http.StatusConflict, "NOT_THE_CONTROLLER")
	})
	t.Run("missing claim", func(t *testing.T) {
		h := newPauseHarness(t)
		token := freshSessionToken(t, "LEGION-777", claim.RoleTester)
		grant := h.controllerSession()
		for _, action := range []string{"compact", "fresh-session"} {
			response := h.request(http.MethodPost, "/legion/v1/claims/"+action,
				ClaimRequest{GrantID: grant, Issue: "LEGION-777", Role: string(claim.RoleTester)}, nil)
			r := mustRecoveries(t, h.pauseOptions(h.svc))
			var refusal *Refusal
			if action == "compact" {
				_, refusal = r.Compact(context.Background(), token, supervise.AskedByController, noRecoveryAct(t))
			} else {
				_, _, refusal = r.FreshSession(context.Background(), token, supervise.AskedByController, noRecoveryAct(t))
			}
			check(t, response, refusal, http.StatusNotFound, "NO_CLAIM")
		}
		for _, action := range []string{"compact", "retry"} {
			var request any
			if action == "retry" {
				request = RetryRequest{FreshSession: true}
			}
			response := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+action, request)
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
		h := newPauseHarness(t)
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
				_, refusal = r.Compact(context.Background(), token, supervise.AskedByOperator, noRecoveryAct(t))
			} else {
				_, _, refusal = r.FreshSession(context.Background(), token, supervise.AskedByOperator, noRecoveryAct(t))
			}
			check(t, response, refusal, http.StatusConflict, "PROJECT_PAUSED")
			if refusal.pause == nil || refusal.pause.Pause == nil || refusal.pause.Pause.ID != began.ID {
				t.Fatalf("effect lost standing pause: %+v", refusal)
			}
		}
	})
	t.Run("stopping daemon", func(t *testing.T) {
		h := newPauseHarness(t)
		token := readyImplementer(t, h.harness)
		connected(h.harness, token)
		stopping, stop := context.WithCancel(context.Background())
		stop()
		opts := h.pauseOptions(h.svc)
		opts.Stopping = stopping
		r := mustRecoveries(t, opts)
		_, compact := r.Compact(h.ctx, token, supervise.AskedByOperator, noRecoveryAct(t))
		_, _, fresh := r.FreshSession(h.ctx, token, supervise.AskedByOperator, noRecoveryAct(t))
		for name, refusal := range map[string]*Refusal{"compact": compact, "fresh session": fresh} {
			if refusal == nil || refusal.Status != http.StatusServiceUnavailable {
				t.Errorf("%s refusal = %+v, want 503 before BeforeAct", name, refusal)
			}
		}
	})
	t.Run("fresh session of a running claim", func(t *testing.T) {
		facts := &phaseRestarter{}
		h := freshSessionHarness(t, facts)
		token := readyImplementer(t, h)
		slotOf(t, h, "LEGION-209")
		spawns := len(h.runtime.CallsOf("Spawn"))
		opts, checked := observeRecoveryAct(t, h, token, supervise.StateReady)
		answer, started, refusal := mustRecoveries(t, Options{
			Supervisor: h.supervisor, Project: testProject, Pool: h.store.Pool(), Record: record.NewStore(), Decisions: h.decisions,
			Handlers: []intake.Handler{facts},
		}).FreshSession(h.ctx, token, supervise.AskedByDaemon, opts)
		checked()
		if refusal != nil || !started || answer.PhaseNotRestarted != "" {
			t.Fatalf("running fresh session = %+v, started %v, refusal %+v", answer, started, refusal)
		}
		if after := startEnded(h, token); after.Session != "" || after.Abandoned.Session != "ses_implementer" {
			t.Fatalf("running fresh session kept %q and abandoned %q, want only ses_implementer abandoned", after.Session, after.Abandoned.Session)
		}
		if got := len(h.runtime.CallsOf("Spawn")); got != spawns+1 {
			t.Errorf("running fresh session made %d spawns, want %d", got, spawns+1)
		}
	})
	t.Run("fresh session refused for a turn started before the machine took it", func(t *testing.T) {
		facts := &phaseRestarter{}
		decisions := NewRouteDecisions()
		race := &turnStartingStop{Context: context.Background(), decisions: decisions}
		h := freshSessionHarnessStopping(t, facts, race, decisions)
		token := readyImplementer(t, h)
		m, _ := h.supervisor.Machine(token)
		race.token = token
		race.startTurn = func() error { return m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}) }
		h.runtime.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})
		_, started, refusal := mustRecoveries(t, Options{
			Supervisor: h.supervisor, Pool: h.store.Pool(), Record: record.NewStore(), Decisions: decisions, Stopping: race,
		}).FreshSession(h.ctx, token, supervise.AskedByOperator, noRecoveryAct(t))
		if race.failed != nil {
			t.Fatalf("start the turn under the effect: %v", race.failed)
		}
		if started || refusal == nil || refusal.Code != "CLAIM_IN_A_TURN" {
			t.Fatalf("fresh session started %v, refusal %+v, want the turn refusal", started, refusal)
		}
		if after := h.stored(token); after.State != supervise.StateWorking || after.Session != "ses_implementer" {
			t.Fatalf("refused fresh session left claim %s on %q, want the working session untouched", after.State, after.Session)
		}
	})
	t.Run("fresh session starts again", func(t *testing.T) {
		for _, caller := range []string{"route", "effect"} {
			facts := &phaseRestarter{}
			h := freshSessionHarness(t, facts)
			token := endedImplementer(t, h)
			slotOf(t, h, "LEGION-209")
			spawns, resumes := len(h.runtime.CallsOf("Spawn")), len(h.runtime.CallsOf("Resume"))
			if caller == "route" {
				door := freshSessionDoors()[0]
				response := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)
				door.wantStartAnswered(t, response)
				if note := freshSessionNote(t, response); note != "" {
					t.Fatalf("route says %q, want no note when the claim and phase start", note)
				}
			} else {
				opts, checked := observeRecoveryAct(t, h, token, supervise.StateQueued)
				answer, started, refusal := mustRecoveries(t, Options{
					Supervisor: h.supervisor, Project: testProject, Pool: h.store.Pool(), Record: record.NewStore(), Decisions: h.decisions,
					Handlers: []intake.Handler{facts},
				}).FreshSession(h.ctx, token, supervise.AskedByDaemon, opts)
				checked()
				if refusal != nil || !started || answer.PhaseNotRestarted != "" {
					t.Fatalf("effect fresh session = %+v, started %v, refusal %+v", answer, started, refusal)
				}
			}
			if after := startEnded(h, token); after.State != supervise.StateLaunching || after.Session != "" || after.SessionFile != "" {
				t.Fatalf("%s left the claim %s on session %q (%q), want a new session launching",
					caller, after.State, after.Session, after.SessionFile)
			}
			if got := len(h.runtime.CallsOf("Spawn")); got != spawns+1 {
				t.Errorf("%s made %d spawns, want %d", caller, got, spawns+1)
			}
			if got := len(h.runtime.CallsOf("Resume")); got != resumes {
				t.Errorf("%s made %d resumes, want %d: the new session must be spawned", caller, got, resumes)
			}
		}
	})
	t.Run("fresh session starts while its phase task waits for a slot", func(t *testing.T) {
		records := record.NewStore()
		engine := workflow.New(records, workflow.Config{Project: testDispatchProject, Repositories: testRepositories,
			Steps: config.DesignGateRootIssues.Steps()}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
		h := freshSessionHarness(t, engine)
		waitingTree(t, h)
		token := endedImplementer(t, h)
		spawns, resumes := len(h.runtime.CallsOf("Spawn")), len(h.runtime.CallsOf("Resume"))
		answer, started, refusal := mustRecoveries(t, Options{
			Supervisor: h.supervisor, Project: testProject, DispatchProject: testDispatchProject,
			Pool: h.store.Pool(), Record: records, Releaser: h.runtime, Trees: h.store, Decisions: h.decisions,
			Handlers: []intake.Handler{engine},
		}).FreshSession(h.ctx, token, supervise.AskedByController, RecoveryOptions{})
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
		facts := &phaseRestarter{}
		h := freshSessionHarness(t, facts)
		token := failedWorkerInPhase(t, h, claim.RoleImplementer, phase.Implementing)
		spawns, resumes := len(h.runtime.CallsOf("Spawn")), len(h.runtime.CallsOf("Resume"))
		opts, checked := observeRecoveryAct(t, h, token, supervise.StateFailed)
		answer, started, refusal := mustRecoveries(t, Options{
			Supervisor: h.supervisor, Project: testProject, DispatchProject: testDispatchProject,
			Pool: h.store.Pool(), Record: record.NewStore(), Decisions: h.decisions,
			Handlers: []intake.Handler{facts},
		}).FreshSession(h.ctx, token, supervise.AskedByDaemon, opts)
		checked()
		want := string(token) + " stays failed with its recorded session ses_implementer left behind, and the start of its phase implementing " +
			"waits for an admission slot of LEGION-209, which holds none; `read_state` (`legion claims list`) shows its state"
		if refusal != nil || started || answer.PhaseNotRestarted != want {
			t.Fatalf("fresh session = %+v, started %v, refusal %+v; want %q without a start", answer, started, refusal, want)
		}
		if after := h.stored(token); after.State != supervise.StateFailed || after.Session != "" {
			t.Errorf("claim is %s with session %q, want it failed without a session", after.State, after.Session)
		}
		if got := len(h.runtime.CallsOf("Spawn")) + len(h.runtime.CallsOf("Resume")); got != spawns+resumes {
			t.Errorf("the runtime was asked for %d launches, want the %d before the fresh session", got, spawns+resumes)
		}
		applied := facts.recorded()
		if len(applied) != 1 {
			t.Fatalf("fresh session applied %#v; want one phase restart", applied)
		}
		if restart, ok := applied[0].(intake.RestartPhase); !ok || restart.Asker != supervise.AskedByDaemon || restart.Claim != token {
			t.Errorf("fresh session applied %#v; want the daemon's phase restart of %s", applied[0], token)
		}
	})
	t.Run("daemon phase restart does not release a held phase", func(t *testing.T) {
		facts := &heldRetrier{}
		h, token := failedImplementer(t, facts)
		heldIssue(t, h, phase.Implementing)
		_, started, refusal := mustRecoveries(t, Options{
			Supervisor: h.supervisor, Project: testProject, Pool: h.store.Pool(), Record: record.NewStore(), Decisions: h.decisions,
			Handlers: []intake.Handler{facts},
		}).FreshSession(h.ctx, token, supervise.AskedByDaemon, RecoveryOptions{})
		if started || refusal == nil || refusal.Status != http.StatusConflict {
			t.Fatalf("daemon fresh session started %v, refusal %+v; want a refusal, not a release of the hold", started, refusal)
		}
		applied := facts.recorded()
		if len(applied) != 1 {
			t.Fatalf("fresh session applied %#v; want one phase restart", applied)
		}
		if restart, ok := applied[0].(intake.RestartPhase); !ok || restart.Asker != supervise.AskedByDaemon || restart.Claim != token {
			t.Errorf("fresh session applied %#v; want the daemon's phase restart, not a retry or escalation", applied[0])
		}
	})
	t.Run("fresh session of a launch held for its failures", func(t *testing.T) {
		facts := &phaseRestarter{}
		h, token := failedPhaseWorker(t, facts, claim.RoleImplementer)
		m, _ := h.supervisor.Machine(token)
		if err := m.Handle(h.ctx, supervise.RequestRetry{Claim: token}); err != nil {
			t.Fatalf("hold the workflow retry after its failed launches: %v", err)
		}
		if wake := m.View().WakeWaiting; wake == nil || wake.Kind != supervise.WakeLaunchHeld {
			t.Fatalf("workflow retry has wake %+v, want a held launch", wake)
		}
		spawns := len(h.runtime.CallsOf("Spawn"))
		opts, checked := observeRecoveryAct(t, h, token, supervise.StateLaunching)
		_, started, refusal := mustRecoveries(t, Options{
			Supervisor: h.supervisor, Project: testProject, Pool: h.store.Pool(), Record: record.NewStore(), Decisions: h.decisions,
			Handlers: []intake.Handler{facts},
		}).FreshSession(h.ctx, token, supervise.AskedByDaemon, opts)
		checked()
		if refusal != nil || !started {
			t.Fatalf("held launch fresh session started %v, refusal %+v", started, refusal)
		}
		if after := startEnded(h, token); after.Locator == nil || len(after.LaunchFailureTimes) != 0 {
			t.Fatalf("held launch fresh session left locator %+v and %d launch failures, want a process and no failures",
				after.Locator, len(after.LaunchFailureTimes))
		}
		if got := len(h.runtime.CallsOf("Spawn")); got != spawns+1 {
			t.Errorf("held launch fresh session made %d spawns, want %d", got, spawns+1)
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
			token := failedWorkerInPhase(t, h, claim.RoleImplementer, phase.Implementing)
			if caller == "route" {
				response := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", RetryRequest{FreshSession: true})
				if response.Code != http.StatusAccepted {
					t.Fatalf("route answered %d: %s; want 202", response.Code, response.Body)
				}
				notes[caller] = freshSessionNote(t, response)
			} else {
				answer, _, refusal := mustRecoveries(t, opts).FreshSession(ctx, token, supervise.AskedByOperator, RecoveryOptions{})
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
		setup := func() (*harness, claim.Token) {
			h := compactHarness(t, nil)
			token := workingAfterTheRelaunchWasRefused(t, h, aDeath())
			h.runtime.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			return h, token
		}
		h, token := setup()
		response := freshSessionDoors()[0].ask(t, h, "LEGION-209", claim.RoleImplementer, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("route answered %d: %s; want 200 after the stop", response.Code, response.Body)
		}
		note := freshSessionNote(t, response)
		if !strings.Contains(note, "was stopped for a fresh session") ||
			!strings.Contains(note, "check the launch of "+string(token)+": the store did not answer") ||
			!strings.HasSuffix(note, wantQueuedClaim) {
			t.Fatalf("route says %q, want the failed launch after its stop, leaving the claim queued", note)
		}
		h, token = setup()
		answer, started, refusal := mustRecoveries(t, Options{
			Supervisor: h.supervisor, Pool: h.store.Pool(), Record: record.NewStore(), Decisions: h.decisions,
		}).FreshSession(h.ctx, token, supervise.AskedByOperator, RecoveryOptions{})
		if started || refusal == nil || !refusal.AfterStop || answer.PhaseNotRestarted != note {
			t.Fatalf("effect fresh session = %+v, started %v, refusal %+v; want the refusal after the stop and the route's note %q",
				answer, started, refusal, note)
		}
	})
}

func TestRecoveryMarkErrorLeavesTheClaimUntouched(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"compact", "fresh session"} {
		t.Run(action, func(t *testing.T) {
			h := newPauseHarness(t)
			token := readyImplementer(t, h.harness)
			conn := connected(h.harness, token)
			before := h.stored(token)
			runtimeCalls := len(h.runtime.Calls())
			markErr := errors.New("the recovery mark could not commit")
			opts, checked := observeRecoveryAct(t, h.harness, token, supervise.StateReady)
			observe := opts.BeforeAct
			opts.BeforeAct = func(ctx context.Context, c supervise.Claim) error {
				return errors.Join(observe(ctx, c), markErr)
			}
			r := mustRecoveries(t, h.pauseOptions(h.svc))
			var refusal *Refusal
			var acted bool
			if action == "compact" {
				var answer CompactResponse
				answer, refusal = r.Compact(h.ctx, token, supervise.AskedByOperator, opts)
				acted = answer.Compacted
			} else {
				_, acted, refusal = r.FreshSession(h.ctx, token, supervise.AskedByOperator, opts)
			}
			checked()
			if acted || refusal == nil || refusal.Status != http.StatusInternalServerError ||
				refusal.Code != "RECOVERY_MARK_UNWRITTEN" || refusal.AfterStop || refusal.SessionLeftBehind != "" {
				t.Fatalf("%s acted %v, refusal %+v; want 500 RECOVERY_MARK_UNWRITTEN with no partial effect", action, acted, refusal)
			}
			if after := h.stored(token); after.State != before.State || after.Generation != before.Generation ||
				after.Session != before.Session || after.Abandoned.Session != before.Abandoned.Session {
				t.Errorf("%s left the claim %s at launch %d on %q, want it unchanged: %s at launch %d on %q",
					action, after.State, after.Generation, after.Session, before.State, before.Generation, before.Session)
			}
			if got := len(h.runtime.Calls()); got != runtimeCalls {
				t.Errorf("%s reached the runtime: %d calls, want the previous %d", action, got, runtimeCalls)
			}
			if got := len(conn.Compactions()); got != 0 {
				t.Errorf("%s sent %d compactions to the live shim, want none", action, got)
			}
		})
	}
}

func TestFreshSessionDoesNotStartWhenTheDaemonStopsDuringBeforeAct(t *testing.T) {
	t.Parallel()
	h := newPauseHarness(t)
	token := readyImplementer(t, h.harness)
	before := h.stored(token)
	calls := len(h.runtime.Calls())
	stopping, stop := context.WithCancel(context.Background())
	defer stop()
	opts := h.pauseOptions(h.svc)
	opts.Stopping = stopping
	act, checked := observeRecoveryAct(t, h.harness, token, supervise.StateReady)
	observe := act.BeforeAct
	act.BeforeAct = func(ctx context.Context, c supervise.Claim) error {
		err := observe(ctx, c)
		stop()
		return err
	}
	_, started, refusal := mustRecoveries(t, opts).FreshSession(h.ctx, token, supervise.AskedByDaemon, act)
	checked()
	if started || refusal == nil || refusal.Status != http.StatusServiceUnavailable || refusal.AfterStop || refusal.SessionLeftBehind != "" {
		t.Fatalf("fresh session started %v, refusal %+v; want 503 after the mark and before the effect", started, refusal)
	}
	if after := h.stored(token); after.State != before.State || after.Generation != before.Generation || after.Session != before.Session {
		t.Errorf("fresh session left the claim %s at launch %d on %q, want it unchanged: %s at launch %d on %q",
			after.State, after.Generation, after.Session, before.State, before.Generation, before.Session)
	}
	if got := len(h.runtime.Calls()); got != calls {
		t.Errorf("fresh session reached the runtime: %d calls, want the previous %d", got, calls)
	}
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

// A daemon caller can tell which changes survived a refused fresh session from Refusal alone:
// the failed-claim retry can forget the session without stopping anything, while the fresh
// decision can stop the claim with or without leaving the recorded session behind.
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
			facts := &failingRestarter{}
			h, token := failedImplementer(t, facts)
			_, _, refusal := recoveries(h, facts).FreshSession(h.ctx, token, supervise.AskedByOperator, RecoveryOptions{})
			return refusal
		}, "ses_implementer", false},
		{"the workflow's refusal after the forget", func(t *testing.T) *Refusal {
			facts := &heldRetrier{lingers: true}
			h, token := failedImplementer(t, facts)
			heldIssue(t, h, phase.Implementing)
			_, _, refusal := recoveries(h, facts).FreshSession(h.ctx, token, supervise.AskedByOperator, RecoveryOptions{})
			return refusal
		}, "ses_implementer", false},
		{"a refusal after this request's stop and forget", func(t *testing.T) *Refusal {
			h := compactHarness(t, nil)
			token := workingAfterTheRelaunchWasRefused(t, h, aDeath())
			h.runtime.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			_, _, refusal := recoveries(h, &phaseRestarter{}).FreshSession(h.ctx, token, supervise.AskedByOperator, RecoveryOptions{})
			return refusal
		}, "ses_implementer", true},
		{"a refusal after this request's stop but before it left the session behind", func(t *testing.T) *Refusal {
			h := compactHarness(t, nil)
			writes := failingClaimWrites(h)
			token := workingAfterTheRelaunchWasRefused(t, h, aDeath())
			h.runtime.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			writes.refusing(func(c supervise.Claim) bool { return c.Session == "" })
			_, _, refusal := recoveries(h, &phaseRestarter{}).FreshSession(h.ctx, token, supervise.AskedByOperator, RecoveryOptions{})
			if after := h.stored(token); after.State != supervise.StateQueued || after.Session != "ses_implementer" {
				t.Fatalf("claim is %s on session %q, want it queued with its session kept", after.State, after.Session)
			}
			return refusal
		}, "", true},
		{"the controller's refusal before anything changed", func(t *testing.T) *Refusal {
			h := newHarness(t)
			token, _ := h.launchController()
			_, _, refusal := recoveries(h, &phaseRestarter{}).FreshSession(h.ctx, token, supervise.AskedByOperator, RecoveryOptions{})
			return refusal
		}, "", false},
		{"an admission refusal before an ended claim changes", func(t *testing.T) *Refusal {
			facts := &phaseRestarter{}
			h := freshSessionHarness(t, facts)
			token := endedImplementer(t, h)
			if _, err := h.store.Pool().Exec(h.ctx, "update tree_lifecycles set cleanup_started = true where tree = 'LEGION-208'"); err != nil {
				t.Fatalf("reserve the tree's cleanup: %v", err)
			}
			_, _, refusal := recoveries(h, facts).FreshSession(h.ctx, token, supervise.AskedByController, RecoveryOptions{})
			if after := h.stored(token); after.State != supervise.StateQueued || after.Session != "ses_implementer" {
				t.Fatalf("claim is %s on session %q, want it unchanged", after.State, after.Session)
			}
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
