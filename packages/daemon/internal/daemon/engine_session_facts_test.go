package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestEngineLaunchBindsStartingBeforeReady(t *testing.T) {
	w, _, requested := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	const issue = "TEST-215"
	c := supervise.Claim{Token: "legion-test-test-215-implementer", Project: "test", Tree: issue, Issue: issue, Role: claim.RoleImplementer, Generation: 4}
	wanted := record.SessionAttempt{ID: "00000000-0000-4000-8000-000000000003", Issue: issue, Revision: 10,
		RunEpoch: 2, ModeEpoch: 1, Role: string(c.Role), RequestID: requested.Payload.RequestID,
		RuntimeHandle: requested.Payload.RuntimeHandle, Claim: string(c.Token), IntentAt: w.clockNow()}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := record.WantSessionAttempt(ctx, tx, wanted)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	facts := make(chan engineevent.EngineSessionFactRequest, 4)
	var withholdReceiptReply atomic.Bool
	withholdReceiptReply.Store(true)
	var revision atomic.Int64
	revision.Store(wanted.Revision)
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v2/issues/"+issue:
			fmt.Fprintf(rw, `{"key":%q,"project":"TEST","status":"in_progress","last_seq":%d}`, issue, revision.Load())
		case r.Method == "POST" && r.URL.Path == "/api/v2/issues/"+issue+"/session-facts":
			var body json.RawMessage
			var fields map[string]json.RawMessage
			var fact engineevent.EngineSessionFactRequest
			if json.NewDecoder(r.Body).Decode(&body) != nil || json.Unmarshal(body, &fields) != nil || json.Unmarshal(body, &fact) != nil {
				http.Error(rw, "invalid session fact JSON", http.StatusBadRequest)
				return
			}
			for _, key := range []string{"authority_epoch", "request_id_of_session", "session_id", "agent_key", "obligation"} {
				if _, exists := fields[key]; !exists {
					http.Error(rw, "missing "+key, http.StatusBadRequest)
					return
				}
			}
			if string(fields["authority_epoch"]) != "null" || string(fields["obligation"]) != "null" {
				http.Error(rw, "unexpected architect authority or obligation in the ordinary session fact", http.StatusBadRequest)
				return
			}
			switch fact.State {
			case "starting", "running", "waiting":
				if fact.Cause != fact.State {
					http.Error(rw, "cause must match the ordinary session state", http.StatusBadRequest)
					return
				}
			}
			facts <- fact
			if fact.State == "running" && withholdReceiptReply.Swap(false) {
				revision.Add(2)
				rw.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"committed","reason":null,"current_revision":10,"result":null}`, fact.RequestID)
		default:
			http.NotFound(rw, r)
		}
	}))
	defer server.Close()
	client := dispatch.New(server.URL, 1, nil)
	w.dispatch, w.engineFacts = client, client
	start, err := w.prepareEngineLaunch(ctx, c)
	if err != nil || start.AttemptID != wanted.ID || start.SessionID == "" {
		t.Fatalf("prepared attempt: %+v, error %v", start, err)
	}
	c.EngineAttemptID = start.AttemptID
	if len(facts) != 1 {
		t.Fatalf("prepare wrote %d facts, want one starting fact", len(facts))
	}
	starting := <-facts
	if starting.State != "starting" || starting.SessionID == nil || *starting.SessionID != start.SessionID ||
		starting.RequestIDOfSession == nil || *starting.RequestIDOfSession != wanted.RequestID ||
		starting.SessionAttempt != wanted.ID || starting.ExpectedRevision != 10 {
		t.Fatalf("starting did not bind the reserved session: %+v", starting)
	}
	c.Session = "unrelated-session"
	if err := w.recordEngineReceipt(ctx, c); !errors.Is(err, claim.SameAgentRefusal) || len(facts) != 0 {
		t.Fatalf("unrelated session recorded a receipt: err %v, facts %d", err, len(facts))
	}
	c.Session = start.SessionID
	if err := w.recordEngineReceipt(ctx, c); err == nil {
		t.Fatal("a lost Dispatch running reply was accepted as a ready receipt")
	}
	if len(facts) != 1 {
		t.Fatalf("the missing running reply followed %d posts, want one", len(facts))
	}
	pending := <-facts
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		got, found, err := record.ReadSessionAttempt(ctx, tx, wanted.ID)
		if err == nil && (!found || got.State != record.SessionStarting || got.ReceiptAt != nil) {
			t.Fatalf("a lost running reply advanced the attempt: %+v, found %t", got, found)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.recordEngineReceipt(ctx, c); err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 {
		t.Fatalf("receipt wrote %d facts, want one running fact", len(facts))
	}
	running := <-facts
	if running.State != "running" || running.SessionID == nil || *running.SessionID != start.SessionID ||
		running.AgentKey == nil || *running.AgentKey != "fresh:"+wanted.ID || running.RequestID == starting.RequestID {
		t.Fatalf("running fact did not identify the same attempt and a fresh agent: %+v", running)
	}
	if running.RequestID != pending.RequestID {
		t.Fatalf("retry of the receipt changed its request ID from %s to %s", pending.RequestID, running.RequestID)
	}
	if pending.ExpectedRevision != running.ExpectedRevision {
		t.Fatalf("a lost reply changed the fact body: initial revision %d, retried revision %d",
			pending.ExpectedRevision, running.ExpectedRevision)
	}
	if err := w.recordEngineEnd(ctx, c, record.SessionEnded, "voluntary"); err != nil {
		t.Fatal(err)
	}
	if err := w.recordEngineEnd(ctx, c, record.SessionEnded, "voluntary"); err != nil {
		t.Fatal(err)
	}
	if err := w.outbox.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 {
		t.Fatalf("repeated exit wrote %d facts, want one end fact", len(facts))
	}
	ended := <-facts
	if ended.State != "ended" || ended.Cause != "voluntary" || ended.SessionAttempt != wanted.ID ||
		ended.SessionID == nil || *ended.SessionID != start.SessionID {
		t.Fatalf("wrong terminal fact: %+v", ended)
	}
}

func TestEngineProcessDoesNotBecomeReadyWithoutRecordedReceipt(t *testing.T) {
	t.Parallel()
	for _, loseReply := range []bool{false, true} {
		name := "delivered"
		if loseReply {
			name = "lost_running_reply"
		}
		t.Run(name, func(t *testing.T) {
			w, rt, request := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassSupervise)
			sup := w.outbox.supervisor
			clock := &heldClock{}
			sup.deps.Clock = clock
			facts := make(chan engineevent.EngineSessionFactRequest, 4)
			var lose atomic.Bool
			lose.Store(loseReply)
			server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				var fact engineevent.EngineSessionFactRequest
				if r.Method != http.MethodPost || r.URL.Path != "/api/v2/issues/"+request.IssueKey+"/session-facts" ||
					json.NewDecoder(r.Body).Decode(&fact) != nil {
					http.Error(rw, "invalid session fact request", http.StatusBadRequest)
					return
				}
				facts <- fact
				if fact.State == "running" && lose.Swap(false) {
					rw.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				rw.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"committed","reason":null,"current_revision":10,"result":null}`, fact.RequestID)
			}))
			t.Cleanup(server.Close)
			w.engineFacts = dispatch.New(server.URL, 1, nil)
			if err := w.applyA2SessionRequest(ctx, request); err != nil {
				t.Fatal(err)
			}
			startPendingRequests(t, w, ctx)
			calls := rt.CallsOf("Spawn")
			if len(calls) != 1 || len(facts) != 1 {
				t.Fatalf("before connecting: %d spawned processes and %d facts, want one process and one starting fact", len(calls), len(facts))
			}
			spec := calls[0].Spec
			starting := <-facts
			if starting.State != "starting" || starting.SessionAttempt != spec.Session.AttemptID ||
				starting.SessionID == nil || *starting.SessionID != spec.Session.SessionID {
				t.Fatalf("starting fact %+v does not identify the spawned session %+v", starting, spec.Session)
			}
			m, ok := sup.Machine(spec.Claim)
			if !ok {
				t.Fatal("the launched process has no machine")
			}
			if err := m.Handle(ctx, supervise.RequestRegister{Claim: spec.Claim, Generation: spec.Generation,
				Session: spec.Session.SessionID, SessionFile: t.TempDir() + "/session.jsonl", PluginContract: 24}); err != nil {
				t.Fatal(err)
			}
			ready := supervise.RequestReady{Claim: spec.Claim, Generation: spec.Generation, Session: spec.Session.SessionID}
			if loseReply {
				if err := m.Handle(ctx, ready); err == nil {
					t.Fatal("a lost running post was accepted")
				}
				if got, armed := m.View().State, clock.liveOfKind(supervise.TimerRegistration); got != supervise.StateRegistered || armed != 1 {
					t.Errorf("lost running post: machine state %s, registration timers %d; want registered and one armed timer", got, armed)
				}
				if persisted, found, err := sup.deps.Store.ReadClaim(ctx, spec.Claim); err != nil || !found || persisted.State != supervise.StateRegistered {
					t.Errorf("lost running post: stored claim %+v, found %t, error %v; want registered", persisted, found, err)
				}
				if a := readLifecycleAttempt(t, ctx, w, spec.Session.AttemptID); a.State != record.SessionStarting || a.ReceiptAt != nil {
					t.Errorf("lost running post advanced the receipt: %+v", a)
				}
			}
			if err := m.Handle(ctx, ready); err != nil {
				t.Fatalf("deliver recorded receipt: %v", err)
			}
			if got, armed := m.View().State, clock.liveOfKind(supervise.TimerRegistration); got != supervise.StateReady || armed != 0 {
				t.Fatalf("committed running post: machine state %s, registration timers %d; want ready and none", got, armed)
			}
			if a := readLifecycleAttempt(t, ctx, w, spec.Session.AttemptID); a.State != record.SessionRunning || a.ReceiptAt == nil {
				t.Fatalf("ready without a stored receipt: %+v", a)
			}
			want := 1
			if loseReply {
				want = 2
			}
			if len(facts) != want {
				t.Fatalf("got %d running posts, want %d", len(facts), want)
			}
			running := <-facts
			if running.State != "running" || running.SessionAttempt != starting.SessionAttempt || running.SessionID == nil ||
				*running.SessionID != spec.Session.SessionID || running.RequestID == starting.RequestID {
				t.Fatalf("wrong running post: %+v", running)
			}
			if loseReply {
				retried := <-facts
				if retried.RequestID != running.RequestID || retried.ExpectedRevision != running.ExpectedRevision ||
					retried.SessionAttempt != running.SessionAttempt || retried.State != running.State {
					t.Fatalf("the retry did not replay the lost running post: first %+v, retry %+v", running, retried)
				}
			}
		})
	}
}

func TestEngineProcessThatNeverConnectsDoesNotRecordRunning(t *testing.T) {
	t.Parallel()
	w, rt, request := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	sup := w.outbox.supervisor
	clock := &heldClock{}
	sup.deps.Clock = clock
	sup.deps.Limits.LaunchFailures = 1
	var facts []engineevent.EngineSessionFactRequest
	w.engineFacts = sessionFactWriter(func(_ context.Context, _ string, fact engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error) {
		facts = append(facts, fact)
		return engineevent.EngineHTTPAnswer{Answer: "committed"}, nil
	})
	if err := w.applyA2SessionRequest(ctx, request); err != nil {
		t.Fatal(err)
	}
	startPendingRequests(t, w, ctx)
	calls := rt.CallsOf("Spawn")
	if len(calls) != 1 || len(facts) != 1 || facts[0].State != "starting" {
		t.Fatalf("before the deadline: %d processes, facts %+v", len(calls), facts)
	}
	m, ok := sup.Machine(calls[0].Spec.Claim)
	if !ok || m.View().State != supervise.StateLaunching {
		t.Fatalf("the process did not launch: found machine %t", ok)
	}
	if fired := clock.fireKind(supervise.TimerRegistration); fired != 1 {
		t.Fatalf("ran %d registration deadlines, want one", fired)
	}
	if m.View().State != supervise.StateFailed {
		t.Fatalf("nonconnecting claim state %s, want failed", m.View().State)
	}
	a := readLifecycleAttempt(t, ctx, w, calls[0].Spec.Session.AttemptID)
	if a.State != record.SessionFailed || a.Cause != "start_timeout" || a.ReceiptAt != nil {
		t.Fatalf("nonconnecting process left the wrong attempt: %+v", a)
	}
	if err := w.outbox.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(facts) != 2 || facts[1].State != "failed" || facts[1].Cause != "start_timeout" || facts[1].SessionAttempt != a.ID {
		t.Fatalf("nonconnecting process reported facts %+v; want only starting then failed/start_timeout for %s", facts, a.ID)
	}
}

func readLifecycleAttempt(t *testing.T, ctx context.Context, w *workflowRuntime, id string) record.SessionAttempt {
	t.Helper()
	var attempt record.SessionAttempt
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		attempt, found, err = record.ReadSessionAttempt(ctx, tx, id)
		if err == nil && !found {
			return fmt.Errorf("no stored attempt %s", id)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return attempt
}

func TestEngineAttemptEndsLocallyWhenDispatchTerminalPostIsLost(t *testing.T) {
	t.Parallel()
	w, rt, requested := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	now := time.Now().UTC().Truncate(time.Microsecond)
	w.now = func() time.Time { return now }
	var terminal []engineevent.EngineSessionFactRequest
	var starting engineevent.EngineSessionFactRequest
	w.engineFacts = sessionFactWriter(func(_ context.Context, _ string, fact engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error) {
		if fact.State == "failed" {
			terminal = append(terminal, fact)
			if len(terminal) == 1 {
				return engineevent.EngineHTTPAnswer{}, errors.New("lost terminal reply")
			}
			return engineevent.EngineHTTPAnswer{Answer: "committed"}, nil
		}
		starting = fact
		return engineevent.EngineHTTPAnswer{Answer: "committed"}, nil
	})
	rt.ScriptSpawn(fake.SpawnResult{Err: runtime.ErrStaleHandle})
	if err := w.applyA2SessionRequest(ctx, requested); err != nil {
		t.Fatal(err)
	}
	if err := w.startEngineRequests(ctx, make(map[string]int)); !errors.Is(err, runtime.ErrStaleHandle) {
		t.Fatalf("the runtime refused the handle as %v, want stale_handle", err)
	}
	if starting.State != "starting" || starting.SessionAttempt == "" {
		t.Fatalf("failed launch did not have an attempt: %+v", starting)
	}
	a := readLifecycleAttempt(t, ctx, w, starting.SessionAttempt)
	if a.State != record.SessionFailed || a.EndedAt == nil || a.Cause != "stale_handle" {
		t.Errorf("the claim stopped but its exact attempt stayed live after a lost terminal reply: %+v", a)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var rows int
		err := tx.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'engine_session_terminal'`,
			requested.IssueKey).Scan(&rows)
		if err == nil && rows != 1 {
			t.Errorf("the failed process has %d durable terminal retries, want one", rows)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if t.Failed() {
		return
	}
	if err := w.outbox.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(terminal) != 1 {
		t.Fatalf("outbox sent %d terminal facts before retry, want one", len(terminal))
	}
	const next = "00000000-0000-4000-8000-000000000019"
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		seed := record.SessionAttempt{ID: next, Issue: a.Issue, Revision: a.Revision,
			Role: a.Role, RunEpoch: a.RunEpoch, ModeEpoch: a.ModeEpoch, Claim: a.Claim, IntentAt: now}
		_, added, err := record.WantSessionAttempt(ctx, tx, seed)
		if err == nil && !added {
			t.Fatal("the old attempt did not free the claim for a new attempt")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	m, found := w.outbox.supervisor.Machine(claim.Token(a.Claim))
	if !found {
		t.Fatal("the failed claim has no machine")
	}
	if err := w.recordClaimEnd(ctx, m.Claim(), supervise.ClaimEndStaleHandle); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := w.outbox.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(terminal) != 2 || terminal[0].RequestID != terminal[1].RequestID ||
		terminal[0].SessionAttempt != a.ID || terminal[1].SessionAttempt != a.ID ||
		terminal[0].Cause != a.Cause || terminal[1].Cause != a.Cause {
		t.Fatalf("the outbox did not replay the exact terminal fact: %+v", terminal)
	}
	if newer := readLifecycleAttempt(t, ctx, w, next); newer.State != record.SessionWanted || newer.EndedAt != nil {
		t.Fatalf("retrying the old terminal fact changed the newer attempt: %+v", newer)
	}
}

func TestEngineLaunchTransportAndLeftRefusalsDoNotCharge(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"transport", "left"} {
		t.Run(name, func(t *testing.T) {
			w, rt, request := newEngineRequestFixture(t)
			sup := w.outbox.supervisor
			clock := &heldClock{}
			sup.deps.Clock = clock
			sup.deps.Limits.LaunchFailures = 1
			ctx := pg.Worker(t.Context(), pg.ClassSupervise)
			lost := errors.New("Dispatch did not answer the starting post")
			allow := false
			w.engineFacts = sessionFactWriter(func(_ context.Context, _ string, fact engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error) {
				if fact.State == "starting" && !allow {
					return engineevent.EngineHTTPAnswer{}, lost
				}
				return engineevent.EngineHTTPAnswer{Answer: "committed"}, nil
			})
			c := supervise.Claim{Token: "legion-test-test-215-architect", Project: "test", Tree: request.IssueKey,
				Issue: request.IssueKey, Role: claim.RoleArchitect, State: supervise.StateQueued}
			m, release, _, err := sup.Create(ctx, c, "")
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			if name == "left" {
				if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := record.ApplyEngineIssueStatus(ctx, tx, record.EngineIssue{
						IssueKey: request.IssueKey, Project: request.Project, Status: "done", Revision: 11, AppliedEventSeq: 10,
						Mode: request.Mode, RunEpoch: request.RunEpoch, ModeEpoch: request.ModeEpoch,
					})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			want := lost
			if name == "left" {
				want = supervise.ErrStartLeft
			}
			if err := m.Handle(ctx, supervise.RequestSpawn{Claim: c.Token}); !errors.Is(err, want) {
				t.Fatalf("start returned %v, want %v", err, want)
			}
			if got := m.Claim(); got.Budgets.LaunchFailures != 0 || got.State == supervise.StateFailed || len(rt.CallsOf("Spawn")) != 0 {
				t.Errorf("no process was launched but the claim charged or failed: %+v", got)
			}
			if name == "transport" {
				allow = true
				if fired := clock.fireKind(supervise.TimerRelaunch); fired != 1 {
					t.Fatalf("fired %d transport retry timers, want one", fired)
				}
				if calls := rt.CallsOf("Spawn"); len(calls) != 1 || calls[0].Spec.Session.AttemptID == "" {
					t.Fatalf("recovering Dispatch did not permit the one typed launch: %+v", calls)
				}
			}
		})
	}
}

func TestEngineClaimEndsItsWantedAttemptWhenTheRunLeavesDuringTheWrite(t *testing.T) {
	t.Parallel()
	w, rt, request := newEngineRequestFixture(t)
	sup := w.outbox.supervisor
	sup.deps.Limits.LaunchFailures = 1
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	if err := w.applyA2SessionRequest(ctx, request); err != nil {
		t.Fatal(err)
	}
	var wanted record.EngineRequestedStart
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.PendingEngineRequestedStarts(ctx, tx, request.Project)
		if err == nil && len(rows) != 1 {
			t.Fatalf("expected one persisted wanted attempt, got %+v", rows)
		}
		if err == nil {
			wanted = rows[0]
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var projected bool
	sup.deps.Store.(*outboxClaimStore).afterPut(func(c supervise.Claim) {
		if projected || c.State != supervise.StateLaunching || c.Generation == 0 {
			return
		}
		projected = true
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := record.ApplyEngineIssueStatus(ctx, tx, record.EngineIssue{
				IssueKey: request.IssueKey, Project: request.Project, Status: "icebox", Revision: 11, AppliedEventSeq: 10,
				Mode: request.Mode, RunEpoch: request.RunEpoch, ModeEpoch: request.ModeEpoch,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})
	if err := w.startEngineRequests(ctx, make(map[string]int)); !errors.Is(err, supervise.ErrStartLeft) {
		t.Fatalf("left while committing the claim generation: err %v, want ErrStartLeft", err)
	}
	if !projected || len(rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("the issue did not leave during the claim write or a process started: projected %t", projected)
	}
	a := readLifecycleAttempt(t, ctx, w, wanted.ID)
	if a.State != record.SessionEnded || a.Cause != "cancelled" || a.ReceiptAt != nil || a.EndedAt == nil {
		t.Fatalf("the claim advanced while its wanted attempt was left live: %+v", a)
	}
}

func TestBootDoesNotReleaseAnA2ClaimWithoutPersistedLaunchIdentity(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"a1", "a2"} {
		t.Run(mode, func(t *testing.T) {
			w, rt, request := newEngineRequestFixture(t)
			sup := w.outbox.supervisor
			ctx := pg.Worker(t.Context(), pg.ClassSupervise)
			if mode == "a1" {
				if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := record.ApplyEngineIssueStatus(ctx, tx, record.EngineIssue{IssueKey: request.IssueKey,
						Project: request.Project, Status: "in_progress", Mode: mode, ModeEpoch: 2,
						RunEpoch: request.RunEpoch, Revision: 11, AppliedEventSeq: 10})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			c := supervise.Claim{Token: "legion-test-test-215-architect", Project: "test", Tree: request.IssueKey,
				Issue: request.IssueKey, Role: claim.RoleArchitect, Generation: 4, State: supervise.StateLaunching}
			unfinished, err := sup.restore(ctx, []supervise.Claim{c})
			if err != nil {
				t.Fatal(err)
			}
			m, found := sup.Machine(c.Token)
			if !found {
				t.Fatal("boot did not restore the claim")
			}
			if mode == "a1" {
				if len(unfinished) != 1 || unfinished[0] != c.Token || m.Claim().State != supervise.StateLaunchUncertain {
					t.Fatalf("legacy boot lost its unfinished launch: %+v, %v", m.Claim(), unfinished)
				}
			} else if len(unfinished) != 0 || m.Claim().State == supervise.StateLaunchUncertain || len(rt.CallsOf("Spawn")) != 0 {
				t.Fatalf("an A2 claim with no durable attempt or process was queued for legacy release: %+v, %v", m.Claim(), unfinished)
			}
		})
	}
}

func TestTerminalSessionFactUsesTheSameIDOnlyForTheSameCause(t *testing.T) {
	t.Parallel()
	attempt := record.SessionAttempt{ID: "00000000-0000-4000-8000-000000000020", Issue: "TEST-215",
		Role: "implementer", RunEpoch: 2, ModeEpoch: 1, Revision: 10, LaunchGeneration: 5}
	var posts []engineevent.EngineSessionFactRequest
	lostReply := errors.New("Dispatch committed the terminal fact but its answer was lost")
	w := workflowRuntime{engineFacts: sessionFactWriter(func(_ context.Context, _ string, fact engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error) {
		posts = append(posts, fact)
		if len(posts) == 1 {
			return engineevent.EngineHTTPAnswer{}, lostReply
		}
		return engineevent.EngineHTTPAnswer{Answer: "committed"}, nil
	})}
	if err := w.postEngineSessionFact(t.Context(), attempt, record.SessionFailed, "process_lost"); !errors.Is(err, lostReply) {
		t.Fatalf("first post returned %v, want a lost reply", err)
	}
	for _, cause := range []string{"process_lost", "start_timeout"} {
		if err := w.postEngineSessionFact(t.Context(), attempt, record.SessionFailed, cause); err != nil {
			t.Fatal(err)
		}
	}
	first, retry, changed := posts[0], posts[1], posts[2]
	if first.RequestID == "" || first.RequestID != retry.RequestID || first.Cause != retry.Cause {
		t.Fatalf("exact retry changed the terminal fact: first %+v, retry %+v", first, retry)
	}
	if changed.Cause != "start_timeout" || changed.RequestID == first.RequestID {
		t.Fatalf("terminal cause %q reused the request ID for %q: %s", changed.Cause, first.Cause, first.RequestID)
	}
}

func TestStaleHandleEndRecordsTheFailedAttempt(t *testing.T) {
	t.Parallel()
	w, rt, requested := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	var posted []engineevent.EngineSessionFactRequest
	w.engineFacts = sessionFactWriter(func(_ context.Context, _ string, fact engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error) {
		posted = append(posted, fact)
		return engineevent.EngineHTTPAnswer{Answer: "committed"}, nil
	})
	rt.ScriptSpawn(fake.SpawnResult{Err: runtime.ErrStaleHandle})
	if err := w.applyA2SessionRequest(ctx, requested); err != nil {
		t.Fatal(err)
	}
	if err := w.startEngineRequests(ctx, make(map[string]int)); !errors.Is(err, runtime.ErrStaleHandle) {
		t.Fatalf("the runtime refused the handle as %v, want stale_handle", err)
	}
	if err := w.outbox.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(posted) != 2 || posted[0].State != "starting" || posted[1].State != "failed" ||
		posted[1].Cause != "stale_handle" || posted[1].SessionAttempt != posted[0].SessionAttempt {
		t.Fatalf("the claim end did not post starting then failed/stale_handle for the same attempt: %+v", posted)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		got, found, err := record.ReadSessionAttempt(ctx, tx, posted[1].SessionAttempt)
		if err == nil && (!found || got.State != record.SessionFailed || got.Cause != "stale_handle") {
			t.Fatalf("the attempt did not end locally as stale_handle: %+v, found %t", got, found)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

type sessionFactWriter func(context.Context, string, engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error)

func (f sessionFactWriter) PostEngineSessionFact(ctx context.Context, issue string, fact engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error) {
	return f(ctx, issue, fact)
}

type engineLaunchFinder func(context.Context, runtime.EngineLaunch) (runtime.LocatedEngineLaunch, bool, error)

func (f engineLaunchFinder) FindEngineLaunch(ctx context.Context, launch runtime.EngineLaunch) (runtime.LocatedEngineLaunch, bool, error) {
	return f(ctx, launch)
}

func TestBootAdoptsAnUnreceiptedEngineLaunchBeforeOrphanReaping(t *testing.T) {
	t.Parallel()
	w, rt, requested := newEngineRequestFixture(t)
	sup := w.outbox.supervisor
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	c := supervise.Claim{Token: "legion-test-test-215-implementer", Project: "test", Tree: requested.IssueKey,
		Issue: requested.IssueKey, Role: claim.RoleImplementer, Generation: 4, State: supervise.StateLaunching}
	wanted := record.SessionAttempt{ID: "00000000-0000-4000-8000-000000000003", Issue: c.Issue, Revision: 10,
		RunEpoch: 2, ModeEpoch: 1, Role: string(c.Role), RequestID: requested.Payload.RequestID,
		RuntimeHandle: requested.Payload.RuntimeHandle, Claim: string(c.Token), IntentAt: w.clockNow()}
	const session = "00000000-0000-4000-8000-000000000014"
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := record.WantSessionAttempt(ctx, tx, wanted); err != nil {
			return err
		}
		_, _, err := record.StartSessionAttempt(ctx, tx, wanted.ID, c.Generation, session)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	locator := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "50:10",
		Tmux: &runtime.TmuxLocator{Pane: "%5", Window: "@4"}}
	var looked int
	finder := engineLaunchFinder(func(_ context.Context, launch runtime.EngineLaunch) (runtime.LocatedEngineLaunch, bool, error) {
		looked++
		if launch != (runtime.EngineLaunch{Claim: c.Token, Generation: c.Generation, AttemptID: wanted.ID, SessionID: session}) {
			t.Fatalf("recovery looked for the wrong process: %+v", launch)
		}
		return runtime.LocatedEngineLaunch{Locator: locator, Repository: ghrepo.MustParse("acme/widgets")}, true, nil
	})
	sup.findEngineLaunch = func(ctx context.Context, c supervise.Claim) (runtime.LocatedEngineLaunch, bool, error) {
		return w.findEngineLaunch(ctx, c, finder)
	}
	claims := []supervise.Claim{c}
	unfinished, err := sup.restore(ctx, claims)
	if err != nil || len(unfinished) != 0 || looked != 1 {
		t.Fatalf("boot scheduled a replacement or skipped recovery: unfinished %v, looked %d, err %v", unfinished, looked, err)
	}
	m, ok := sup.Machine(c.Token)
	if !ok {
		t.Fatal("the adopted claim has no machine")
	}
	for _, saved := range []supervise.Claim{m.Claim(), claims[0]} {
		if saved.Locator == nil || saved.Locator.Incarnation != locator.Incarnation ||
			saved.Locator.Tmux.Pane != locator.Tmux.Pane || saved.Generation != c.Generation || saved.State != supervise.StateLaunching {
			t.Fatalf("boot did not keep the same process in the launch: %+v", saved)
		}
	}
	stored, exists, err := sup.deps.Store.ReadClaim(ctx, c.Token)
	if err != nil || !exists || stored.Locator == nil || stored.Locator.Incarnation != locator.Incarnation {
		t.Fatalf("the adopted locator was not saved before orphan processing: %+v, %t, %v", stored, exists, err)
	}
	if len(rt.CallsOf("Spawn")) != 0 || len(rt.CallsOf("Resume")) != 0 {
		t.Fatal("boot started a second process for an unreceipted engine attempt")
	}
}

func TestBootTmuxConstructorUsesTheLateCheckoutProvisioner(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.DispatchURL, cfg.DispatchRuntimeTokenFile = engineCheckoutHandle(t, "other/tools")
	cfg.DispatchTokenBroker = true
	cfg.DispatchTokenFile = cfg.OperatorTokenFile
	omp := executable(t, t.TempDir(), "omp")
	client := filepath.Join(t.TempDir(), "tmux")
	if err := execfile.Write(client, []byte("#!/bin/sh\nprintf 'no server running on /fixture\\n' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	p, err := prepare(cfg, quietLogger(), bootEnviron(cfg, overrides{
		environ: tmuxBootEnviron(cfg.StateDir, "LEGION_TMUX_PATH="+client),
		getenv: func(name string) string {
			if name == "LEGION_OMP_PATH" {
				return omp
			}
			return ""
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	issued := errors.New("the late workspace provisioner received the verified checkout")
	p.tmuxLaunch.prepareEngineWorkspace = func(_ context.Context, issue string, repo ghrepo.Repository) (string, error) {
		if issue != "TEST-215" || repo.String() != "other/tools" {
			t.Fatalf("late provisioner got %s %s, want TEST-215 other/tools", issue, repo)
		}
		return "", issued
	}
	rt, err := p.newRuntime(t.Context(), &stream.Listener{}, p.stream, nil, appauth.RoleApps{}, nil, nil, nil, p.release.held)
	if err != nil {
		t.Fatal(err)
	}
	spec := checkoutRecoverySpec()
	if _, err := rt.Spawn(t.Context(), spec); !errors.Is(err, issued) {
		t.Fatalf("launch through the boot's tmux constructor did not reach the late provisioner: %v", err)
	}
}

func TestBootRecoversTheVerifiedCheckoutAfterTmuxLosesItsLaunchReply(t *testing.T) {
	t.Parallel()
	for _, checkout := range []string{"other/tools", "issue/widgets"} {
		t.Run(checkout, func(t *testing.T) {
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			w, _, requested := newEngineRequestFixture(t)
			sup := w.outbox.supervisor
			spec := checkoutRecoverySpec()
			spec.Session.RuntimeHandle = requested.Payload.RuntimeHandle
			st := openClaimsStore(t, w.pool)
			sup.store, sup.deps.Store = st, st
			c := supervise.Claim{Token: spec.Claim, Issue: spec.Issue, Tree: spec.Tree, Project: spec.Project,
				Role: spec.Role, Generation: spec.Generation, State: supervise.StateLaunching, Session: spec.Session.SessionID}
			if err := st.PutClaim(ctx, supervise.StoredClaim(c)); err != nil {
				t.Fatal(err)
			}
			wanted := record.SessionAttempt{ID: spec.Session.AttemptID, Issue: c.Issue, Revision: 10,
				RunEpoch: spec.Session.RunEpoch, ModeEpoch: spec.Session.ModeEpoch, Role: string(c.Role), RequestID: spec.Session.RequestID,
				RuntimeHandle: spec.Session.RuntimeHandle, Claim: string(c.Token), IntentAt: w.clockNow()}
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, _, err := record.WantSessionAttempt(ctx, tx, wanted); err != nil {
					return err
				}
				_, _, err := record.StartSessionAttempt(ctx, tx, wanted.ID, c.Generation, c.Session)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			stateDir := t.TempDir()
			target := ghrepo.MustParse(checkout)
			located, err := workspace.Location(stateDir, target, spec.Issue)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(located.Dir, 0o700); err != nil {
				t.Fatal(err)
			}
			composer, err := prompts.New(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			base, access := engineCheckoutHandle(t, checkout)
			bin, recorded := tmuxWithLostCheckoutReply(t)
			git := filepath.Join(t.TempDir(), "git")
			if err := execfile.Write(git, []byte(`#!/bin/sh
case " $* " in
  *" init "*|*" fetch "*" HEAD "|*" ls-tree "*) ;;
  *" rev-parse "*) printf '1111111111111111111111111111111111111111\n' ;;
  *) exit 1 ;;
esac
`), 0o700); err != nil {
				t.Fatal(err)
			}
			opts := tmux.Options{
				Project: spec.Project, StateDir: stateDir, StreamAddress: "unix:///fixture", DaemonURL: "http://127.0.0.1:1",
				EnvoyURL: "http://127.0.0.1:2", Launchers: map[runtime.Backend]tmux.Launcher{runtime.BackendOmp: tmux.NewOmpLauncher(nil, "omp")},
				StopGrace: time.Second, ProbeInterval: time.Second, Conns: fake.NewConns(), TmuxPath: bin,
				DispatchURL: base, DispatchTokenFile: "/unused-pane-token", RuntimeTokenFile: access, PromptComposer: composer,
				OverlayGit: git, OverlayReadToken: func(_ context.Context, repo ghrepo.Repository) (string, error) {
					if repo != target {
						return "", fmt.Errorf("read role from %s, want %s", repo, target)
					}
					return "fixture-read-lease", nil
				},
				PrepareEngineWorkspace: func(_ context.Context, issue string, repo ghrepo.Repository) (string, error) {
					if issue != spec.Issue || repo != target {
						t.Fatalf("prepare workspace for %s %s, want %s %s", issue, repo, spec.Issue, target)
					}
					return "main", nil
				},
			}
			rt, err := tmux.New(opts)
			if err != nil {
				t.Fatal(err)
			}
			loc, err := rt.Spawn(ctx, spec)
			if err == nil || !strings.Contains(err.Error(), "new-window reply lost") || loc.Tmux != nil {
				t.Fatalf("launch = %+v, %v, want a lost reply with no locator", loc, err)
			}
			command, err := os.ReadFile(recorded)
			if err != nil || !strings.Contains(string(command), located.Dir) {
				t.Fatalf("the lost reply did not follow a pane launch in %s: %v", located.Dir, err)
			}
			if err := os.Remove(access); err != nil {
				t.Fatal(err)
			}
			restarted, err := tmux.New(opts)
			if err != nil {
				t.Fatal(err)
			}
			sup.deps.Runtime = restarted
			sup.findEngineLaunch = func(ctx context.Context, c supervise.Claim) (runtime.LocatedEngineLaunch, bool, error) {
				return w.findEngineLaunch(ctx, c, restarted)
			}
			claims, err := st.LiveClaims(ctx, c.Project)
			if err != nil || len(claims) != 1 || claims[0].Locator != nil {
				t.Fatalf("before boot the claim still needs its launch receipt: %+v, %v", claims, err)
			}
			if checkout == "other/tools" {
				reservation, rest, ok := strings.Cut(string(command), " repository=other/tools && ")
				if !ok {
					t.Fatal("the live pane's start command has no checkout identity to remove or corrupt")
				}
				for _, bad := range []struct{ name, field string }{
					{"missing repository", ""},
					{"incorrect repository", " repository=other/tools/unexpected"},
				} {
					t.Run(bad.name, func(t *testing.T) {
						if err := os.WriteFile(recorded, []byte(reservation+bad.field+" && "+rest), 0o600); err != nil {
							t.Fatal(err)
						}
						if _, err := sup.restore(ctx, claims); err == nil || !strings.Contains(err.Error(), "repository") {
							t.Fatalf("boot accepted a pane without an authenticated repository: %v", err)
						}
						got, found, err := st.ReadClaim(ctx, c.Token)
						if err != nil || !found || got.Locator != nil || got.WorkingRepository != nil {
							t.Fatalf("boot recorded an unverifiable pane for credential refresh: %+v, found %t, err %v", got, found, err)
						}
					})
				}
				if err := os.WriteFile(recorded, command, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			unfinished, err := sup.restore(ctx, claims)
			if err != nil || len(unfinished) != 0 {
				t.Fatalf("the original pane was not recovered: unfinished %v, err %v", unfinished, err)
			}
			if err := restarted.ReconcileOrphans(ctx, []runtime.Known{{Claim: c.Token, Locator: claims[0].Locator}}, 0); err != nil {
				t.Fatal(err)
			}
			persisted, found, err := st.ReadClaim(ctx, c.Token)
			if err != nil || !found || persisted.Locator == nil || persisted.Locator.Tmux.Pane != "%5" ||
				persisted.Generation != c.Generation || persisted.State != supervise.StateLaunching {
				t.Fatalf("boot did not persist the original pane and generation: %+v, found %t, err %v", persisted, found, err)
			}
			repository := claimRepository(st.ReadClaim, func(context.Context, string) (ghrepo.Repository, string, error) {
				return spec.Repository, "main", nil
			})
			got, err := repository(ctx, c.Token)
			if got != target || err != nil {
				t.Errorf("credential refresh selected %s, %v; want the verified checkout %s", got, err, target)
			}
			if persisted.WorkingRepository == nil || *persisted.WorkingRepository != target {
				t.Errorf("the durable launch receipt has repository %v; want %s", persisted.WorkingRepository, target)
			}
		})
	}
}

func checkoutRecoverySpec() runtime.SpawnSpec {
	return runtime.SpawnSpec{Claim: "legion-test-test-215-implementer", Project: "test", Tree: "TEST-215",
		Issue: "TEST-215", Role: claim.RoleImplementer, Generation: 4, BootToken: "boot-fixture-token",
		Repository: ghrepo.MustParse("issue/widgets"), DefaultBranch: "main",
		Session: runtime.SessionStart{Issue: "TEST-215", Role: "implementer", Mode: "a2", RunEpoch: 2, ModeEpoch: 1,
			RequestID: "00000000-0000-4000-8000-000000000001", RuntimeHandle: "rh_00000000-0000-4000-8000-000000000009",
			AttemptID: "00000000-0000-4000-8000-000000000003", SessionID: "00000000-0000-4000-8000-000000000014"},
	}
}

func engineCheckoutHandle(t *testing.T, checkout string) (string, string) {
	t.Helper()
	start := checkoutRecoverySpec().Session
	const token = "runtime-fixture-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/runtime-handles/"+start.RuntimeHandle ||
			r.Header.Get("Authorization") != "DPoP "+token || r.Header.Get("DPoP") == "" {
			t.Error("the runtime did not authenticate its own handle read")
			http.Error(w, "unverified handle request", http.StatusForbidden)
			return
		}
		fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":%q,"request_id":%q,"role":%q,"state":"open","run_epoch":2,"mode_epoch":1,"brief":"Work on the verified repository.","checkout":{"repo":%q,"ref":"main"}}`,
			start.RuntimeHandle, start.Issue, start.RequestID, start.Role, checkout)
	}))
	t.Cleanup(server.Close)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{"access_token": token, "dpop_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}))})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "runtime-token")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return server.URL, path
}

func tmuxWithLostCheckoutReply(t *testing.T) (client, recorded string) {
	t.Helper()
	agent := exec.Command("/bin/sh", "-c", "while :; do read -r line || exit; done", "omp")
	input, err := agent.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = input.Close()
		_ = agent.Wait()
	})
	dir := t.TempDir()
	client, recorded = filepath.Join(dir, "tmux"), filepath.Join(dir, "pane-start-command")
	script := fmt.Sprintf(`#!/bin/sh
while [ "$1" = "-L" ] || [ "$1" = "-u" ]; do
  if [ "$1" = "-L" ]; then shift; fi
  shift
done
case "$1:$2" in
  has-session:*) ;;
  new-window:*) for arg do command="$arg"; done
    printf '%%s' "$command" > %s
    echo 'new-window reply lost' >&2; exit 73 ;;
  list-panes:-a) case "$4" in
    *pane_pid*) printf '%%s\t%%s\t%%d\t0\t/bin/sh -c "%%s"\n' '%%5' '@4' %d "$(cat %s)" ;;
    *) printf '%%s\t%%s\t%%s\t%%s\t0\n' '%%5' '@4' 'legion-test' "$(cat %s)" ;;
  esac ;;
  list-panes:-t) printf '%%s %%d\n' '%%5' %d ;;
  list-windows:-t) printf '%%s\t%%s\t0\n' '@4' 'legion-test' ;;
  *) printf 'unexpected tmux call: %%s\n' "$*" >&2; exit 74 ;;
esac
`, shellprefix.Word(recorded), agent.Process.Pid, shellprefix.Word(recorded), shellprefix.Word(recorded), agent.Process.Pid)
	if err := execfile.Write(client, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return client, recorded
}

func TestEngineRelaunchFailsTheReceiptedArchitectAttempt(t *testing.T) {
	w, rt, requested := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	c := supervise.Claim{Token: "legion-test-test-215-architect", Project: "test", Tree: requested.IssueKey,
		Issue: requested.IssueKey, Role: claim.RoleArchitect, Generation: 4}
	old := record.SessionAttempt{ID: "00000000-0000-4000-8000-000000000020", Issue: c.Issue,
		Revision: 10, RunEpoch: 2, ModeEpoch: 1, Role: string(c.Role), Claim: string(c.Token), IntentAt: w.clockNow()}
	const oldSession = "00000000-0000-4000-8000-000000000021"
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := record.WantSessionAttempt(ctx, tx, old); err != nil {
			return err
		}
		if _, _, err := record.StartSessionAttempt(ctx, tx, old.ID, c.Generation, oldSession); err != nil {
			return err
		}
		_, _, err := record.RunSessionAttempt(ctx, tx, old.ID, c.Generation, oldSession, w.clockNow())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	posted := make(chan engineevent.EngineSessionFactRequest, 3)
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		if r.Method != "POST" || r.URL.Path != "/api/v2/issues/"+c.Issue+"/session-facts" {
			http.NotFound(rw, r)
			return
		}
		var fact engineevent.EngineSessionFactRequest
		if err := json.NewDecoder(r.Body).Decode(&fact); err != nil {
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}
		posted <- fact
		fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"committed","reason":null,"current_revision":10,"result":null}`, fact.RequestID)
	}))
	defer server.Close()
	w.engineFacts = dispatch.New(server.URL, 1, nil)
	sup := w.outbox.supervisor
	loc, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: c.Token, Project: c.Project, Issue: c.Issue, Tree: c.Tree,
		Role: c.Role, Generation: c.Generation})
	if err != nil {
		t.Fatal(err)
	}
	c.Session, c.SessionFile, c.State, c.Locator = oldSession, t.TempDir()+"/architect.jsonl", supervise.StateWorking, &loc
	machine, release, _, err := sup.Create(ctx, c, "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := machine.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: loc, Kind: runtime.Gone, At: w.clockNow(),
	}}); err != nil {
		t.Fatal(err)
	}
	resumes := rt.CallsOf("Resume")
	if len(resumes) != 1 {
		t.Fatalf("runtime resumed %d times, want one", len(resumes))
	}
	start := resumes[0].Spec.Session
	if start.AttemptID == "" || start.AttemptID == old.ID || start.SessionID != oldSession ||
		resumes[0].Spec.ResumeSessionID != oldSession {
		t.Fatalf("replacement did not reserve a new attempt in the resumed session: %+v", resumes[0].Spec)
	}
	if len(posted) != 1 {
		t.Fatalf("the runtime start waited for terminal publication or recorded an extra fact: %d posts", len(posted))
	}
	replacing := <-posted
	if a := readLifecycleAttempt(t, ctx, w, old.ID); a.State != record.SessionFailed || a.Cause != "process_lost" {
		t.Fatalf("the runtime started without settling the previous local attempt: %+v", a)
	}
	if err := w.outbox.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(posted) != 1 {
		t.Fatalf("outbox posted %d prior terminal facts, want one", len(posted))
	}
	lost := <-posted
	if lost.SessionAttempt != old.ID || lost.State != "failed" || lost.Cause != "process_lost" ||
		lost.SessionID == nil || *lost.SessionID != oldSession || replacing.SessionAttempt != start.AttemptID || replacing.State != "starting" {
		t.Fatalf("wrong replacement facts: lost %+v, replacement %+v", lost, replacing)
	}
	replacement := machine.Claim()
	if err := machine.Handle(ctx, supervise.RequestRegister{Claim: c.Token, Generation: replacement.Generation,
		Session: oldSession, SessionFile: c.SessionFile, PluginContract: 24}); err != nil {
		t.Fatalf("register resumed session: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: c.Token, Generation: replacement.Generation, Session: oldSession}); err != nil {
		t.Fatalf("the replacement's existing session could not take ready: %v", err)
	}
	if len(posted) != 1 {
		t.Fatalf("replacement ready posted %d facts, want one", len(posted))
	}
	if running := <-posted; running.State != record.SessionRunning || running.SessionAttempt != start.AttemptID {
		t.Fatalf("wrong replacement ready: %+v", running)
	}
}
