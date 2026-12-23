package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type engineTurnMessage struct {
	Session string `json:"target_session"`
	Text    string `json:"message"`
	Key     string `json:"idempotency_key"`
}

func attachEngineFactSink(t *testing.T, w *workflowRuntime, issue string) (<-chan engineevent.EngineSessionFactRequest, <-chan engineTurnMessage) {
	t.Helper()
	facts := make(chan engineevent.EngineSessionFactRequest, 16)
	turns := make(chan engineTurnMessage, 16)
	path := "/api/v2/issues/" + issue
	s := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == path:
			fmt.Fprintf(rw, `{"key":%q,"project":"TEST","status":"in_progress","last_seq":10}`, issue)
		case r.Method == http.MethodPost && r.URL.Path == path+"/session-facts":
			var fact engineevent.EngineSessionFactRequest
			if err := decoder.Decode(&fact); err != nil {
				http.Error(rw, err.Error(), http.StatusBadRequest)
				return
			}
			facts <- fact
			fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"committed","reason":null,"current_revision":10,"result":null}`, fact.RequestID)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var turn engineTurnMessage
			if err := json.NewDecoder(r.Body).Decode(&turn); err != nil {
				http.Error(rw, err.Error(), http.StatusBadRequest)
				return
			}
			turns <- turn
			fmt.Fprint(rw, `{"event_id":"work-delivered"}`)
		default:
			http.NotFound(rw, r)
		}
	}))
	t.Cleanup(s.Close)
	client := dispatch.New(s.URL, 1, nil)
	w.dispatch, w.engineFacts = client, client
	sup := w.outbox.supervisor
	sup.deps.EngineSpecs = engineTestSpecs{}
	w.attach(&supervision{cfg: config.Config{EnvoyURL: s.URL}, supervisor: sup, runtime: sup.deps.Runtime, log: w.log})
	return facts, turns
}

type engineTestSpecs struct{ outboxSpecs }

func (engineTestSpecs) EngineSpawnSpec(_ context.Context, _ supervise.Claim, start runtime.SessionStart) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Session: start}, nil
}

type engineReceiptInterposer struct {
	engineSessionFactWriter
	beforeReturn func()
}

func (d engineReceiptInterposer) PostEngineSessionFact(ctx context.Context, issue string, fact engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error) {
	answer, err := d.engineSessionFactWriter.PostEngineSessionFact(ctx, issue, fact)
	if err == nil {
		d.beforeReturn()
	}
	return answer, err
}

func TestEngineReceiptAcceptsWhileCancellationIsPending(t *testing.T) {
	for _, when := range []string{"before_write", "during_write"} {
		t.Run(when, func(t *testing.T) {
			w, _, requested := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			facts, turns := attachEngineFactSink(t, w, requested.IssueKey)
			const session = "cancelled-before-receipt"
			const attemptID = "00000000-0000-4000-8000-000000000031"
			c := supervise.Claim{Token: "legion-test-test-215-implementer", Issue: requested.IssueKey,
				Role: claim.RoleImplementer, Generation: 1, Session: session}
			transact := func(fn func(context.Context, pgx.Tx) error) {
				t.Helper()
				if err := store.Transact(ctx, w.pool, fn); err != nil {
					t.Fatal(err)
				}
			}
			transact(func(ctx context.Context, tx pgx.Tx) error {
				a := record.SessionAttempt{ID: attemptID, Issue: c.Issue, Role: string(c.Role), RequestID: requested.Payload.RequestID,
					Claim: string(c.Token), Revision: 10, RunEpoch: 2, ModeEpoch: 1, IntentAt: w.clockNow()}
				if _, _, err := record.WantSessionAttempt(ctx, tx, a); err != nil {
					return err
				}
				_, _, err := record.StartSessionAttempt(ctx, tx, a.ID, c.Generation, c.Session)
				return err
			})
			cancel := func() {
				transact(func(ctx context.Context, tx pgx.Tx) error {
					return record.ScheduleEngineCancellation(ctx, tx, c.Issue, requested.Payload.RequestID, 2, 1, w.clockNow())
				})
			}
			if when == "before_write" {
				cancel()
			} else {
				w.engineFacts = engineReceiptInterposer{engineSessionFactWriter: w.engineFacts, beforeReturn: cancel}
			}
			if err := w.recordEngineReceipt(ctx, c); err != nil || len(facts) != 1 {
				t.Fatalf("pending cancellation refused the take: error %v, wrote %d session facts", err, len(facts))
			}
			transact(func(ctx context.Context, tx pgx.Tx) error {
				a, found, err := record.ReadSessionAttempt(ctx, tx, attemptID)
				if err == nil && (!found || a.CancelDueAt == nil || a.ReceiptAt == nil || a.State != record.SessionRunning) {
					t.Fatalf("the worker did not take its pending-cancel attempt: %+v, found %t", a, found)
				}
				return err
			})
			if err := w.deliverEngineFirstTurns(ctx, make(engineDeliveryRetries)); err != nil || len(turns) != 0 {
				t.Fatalf("pending cancellation let work reach the worker: %v, %d turns", err, len(turns))
			}
		})
	}
}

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
				// Dispatch committed the fact and advanced its issue sequence before losing the reply.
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
	if len(facts) != 1 {
		t.Fatalf("repeated exit wrote %d facts, want one end fact", len(facts))
	}
	ended := <-facts
	if ended.State != "ended" || ended.Cause != "voluntary" || ended.SessionAttempt != wanted.ID ||
		ended.SessionID == nil || *ended.SessionID != start.SessionID {
		t.Fatalf("wrong terminal fact: %+v", ended)
	}
}

func TestA2ArchitectLaunchBeforeStatusDelivery(t *testing.T) {
	for _, status := range []string{"in_progress", "todo"} {
		t.Run(status, func(t *testing.T) {
			w, rt, req := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			facts, _ := attachEngineFactSink(t, w, req.IssueKey)
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				applied, err := record.ApplyEngineIssueStatus(ctx, tx, record.EngineIssue{IssueKey: req.IssueKey, Project: "TEST",
					Status: status, Mode: "a2", Revision: 10, RunEpoch: 2, ModeEpoch: 1, AppliedEventSeq: 10})
				if err == nil && !applied {
					t.Fatalf("the engine issue did not project %s", status)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			const token claim.Token = "legion-test-test-215-architect"
			m, release, _, err := w.outbox.supervisor.Create(ctx, supervise.Claim{Token: token, Project: "test", Tree: req.IssueKey,
				Issue: req.IssueKey, Role: claim.RoleArchitect, State: supervise.StateQueued}, "")
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			err = m.Handle(ctx, supervise.RequestSpawn{Claim: token})
			c := m.Claim()
			spawns := rt.CallsOf("Spawn")
			if err != nil || len(spawns) != 1 || c.Budgets.LaunchFailures != 0 || len(facts) != 1 {
				t.Fatalf("%s architect launch: spawns %d, failures %d, facts %d, error %v", status, len(spawns), c.Budgets.LaunchFailures, len(facts), err)
			}
			start := spawns[0].Spec.Session
			locator := runtime.Locator{Claim: token, Incarnation: "started-architect"}
			got, found, err := w.findEngineLaunch(ctx, c, engineLaunchFinder(func(_ context.Context, launch runtime.EngineLaunch) (runtime.Locator, bool, error) {
				if launch != (runtime.EngineLaunch{Claim: token, Generation: c.Generation, AttemptID: start.AttemptID, SessionID: start.SessionID}) {
					t.Fatalf("wrong architect launch to recover: %+v", launch)
				}
				return locator, true, nil
			}))
			if err != nil || !found || got.Incarnation != locator.Incarnation {
				t.Fatalf("%s architect recovery: locator %+v, found %t, error %v", status, got, found, err)
			}
		})
	}
}

func TestA2AgentKeyLostStartsFresh(t *testing.T) {
	w, _, requested := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	c := supervise.Claim{Token: "legion-test-test-215-implementer", Project: "test", Tree: requested.IssueKey,
		Issue: requested.IssueKey, Role: claim.RoleImplementer, Generation: 4, Session: "prior-keyed-session"}
	attempt := record.SessionAttempt{ID: "00000000-0000-4000-8000-000000000029", Issue: c.Issue, AgentKey: "builder",
		Revision: 10, RunEpoch: 2, ModeEpoch: 1, Role: string(c.Role), RequestID: requested.Payload.RequestID,
		RuntimeHandle: requested.Payload.RuntimeHandle, Claim: string(c.Token), IntentAt: w.clockNow()}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := record.WantSessionAttempt(ctx, tx, attempt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	facts, _ := attachEngineFactSink(t, w, c.Issue)
	prior, err := w.prepareEngineLaunch(ctx, c)
	if err != nil || prior.SessionID != c.Session || len(facts) != 1 {
		t.Fatalf("initial keyed reservation: %+v, facts %d, error %v", prior, len(facts), err)
	}
	original := <-facts
	c.Generation++
	if next, err := w.prepareEngineLaunch(ctx, c); err != nil || next != prior || len(facts) != 1 {
		t.Fatalf("next keyed reservation did not keep the session: %+v, facts %d, error %v", next, len(facts), err)
	}
	reserved := <-facts
	if reserved.Cause != "starting" || reserved.RequestID == original.RequestID {
		t.Fatalf("the ordinary reservation collapsed across generations: %+v", reserved)
	}
	c.Session, c.SessionLost = "", supervise.SessionLossGone
	fresh, err := w.prepareEngineLaunch(ctx, c)
	if err != nil || fresh.SessionID == "" || fresh.SessionID == prior.SessionID || fresh.AttemptID != prior.AttemptID || len(facts) != 1 {
		t.Fatalf("a missing keyed session did not reserve a fresh session for the same attempt: prior %+v, fresh %+v, facts %d, error %v", prior, fresh, len(facts), err)
	}
	lost := <-facts
	if lost.State != "starting" || lost.Cause != "keyed_session_lost" ||
		lost.RequestIDOfSession == nil || *lost.RequestIDOfSession != requested.Payload.RequestID ||
		lost.SessionAttempt != prior.AttemptID || lost.SessionID == nil || *lost.SessionID != fresh.SessionID ||
		lost.AgentKey == nil || *lost.AgentKey != "builder" || lost.RequestID == original.RequestID {
		t.Fatalf("wrong keyed-session loss fact: %+v", lost)
	}
	c.Generation++
	next, err := w.prepareEngineLaunch(ctx, c)
	if err != nil || next != fresh || len(facts) != 1 {
		t.Fatalf("retry did not preserve the replacement: %+v, facts %d, error %v", next, len(facts), err)
	}
	if retried := <-facts; retried.RequestID != lost.RequestID {
		t.Fatalf("retry recorded a second notice for the same lost session: %s then %s", lost.RequestID, retried.RequestID)
	}
	c.Session = prior.SessionID
	if err := w.recordEngineReceipt(ctx, c); !errors.Is(err, claim.SameAgentRefusal) || len(facts) != 0 {
		t.Fatalf("old session took the replacement's work: facts %d, error %v", len(facts), err)
	}
	c.Session = fresh.SessionID
	if err := w.recordEngineReceipt(ctx, c); err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 || (<-facts).State != "running" {
		t.Fatal("the fresh session did not record a running receipt")
	}
}

type engineLaunchFinder func(context.Context, runtime.EngineLaunch) (runtime.Locator, bool, error)

func (f engineLaunchFinder) FindEngineLaunch(ctx context.Context, launch runtime.EngineLaunch) (runtime.Locator, bool, error) {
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
	finder := engineLaunchFinder(func(_ context.Context, launch runtime.EngineLaunch) (runtime.Locator, bool, error) {
		looked++
		if launch != (runtime.EngineLaunch{Claim: c.Token, Generation: c.Generation, AttemptID: wanted.ID, SessionID: session}) {
			t.Fatalf("recovery looked for the wrong process: %+v", launch)
		}
		return locator, true, nil
	})
	sup.findEngineLaunch = func(ctx context.Context, c supervise.Claim) (runtime.Locator, bool, error) {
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

func TestEngineRelaunchFailsTheReceiptedArchitectAttempt(t *testing.T) {
	w, _, requested := newEngineRequestFixture(t)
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
	c.Generation++
	c.Session = oldSession
	start, err := w.prepareEngineLaunch(ctx, c)
	if err != nil || start.AttemptID == "" || start.AttemptID == old.ID || start.SessionID == oldSession {
		t.Fatalf("replacement did not reserve a fresh attempt/session: %+v, %v", start, err)
	}
	if len(posted) != 2 {
		t.Fatalf("relaunch posted %d facts, want failed then starting", len(posted))
	}
	lost, replacing := <-posted, <-posted
	if lost.SessionAttempt != old.ID || lost.State != "failed" || lost.Cause != "process_lost" ||
		lost.SessionID == nil || *lost.SessionID != oldSession || replacing.SessionAttempt != start.AttemptID || replacing.State != "starting" {
		t.Fatalf("wrong replacement facts: lost %+v, replacement %+v", lost, replacing)
	}
}
