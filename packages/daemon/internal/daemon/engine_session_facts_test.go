package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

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
	var ledgerMu sync.Mutex
	lastSeq := int64(10)
	type writtenFact struct {
		body     string
		revision int64
	}
	written := make(map[string]writtenFact)
	s := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == path:
			ledgerMu.Lock()
			defer ledgerMu.Unlock()
			fmt.Fprintf(rw, `{"key":%q,"project":"TEST","status":"in_progress","last_seq":%d}`, issue, lastSeq)
		case r.Method == http.MethodPost && r.URL.Path == path+"/session-facts":
			body, err := io.ReadAll(r.Body)
			decoder := json.NewDecoder(bytes.NewReader(body))
			decoder.DisallowUnknownFields()
			var fields map[string]json.RawMessage
			var fact engineevent.EngineSessionFactRequest
			if err != nil || decoder.Decode(&fact) != nil || json.Unmarshal(body, &fields) != nil {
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
			ledgerMu.Lock()
			defer ledgerMu.Unlock()
			previous, found := written[fact.RequestID]
			if found && previous.body != string(body) {
				rw.WriteHeader(http.StatusForbidden)
				fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"refused","reason":"writer_not_permitted","current_revision":%d,"result":null}`, fact.RequestID, lastSeq)
				return
			}
			if !found {
				lastSeq += 2
				previous = writtenFact{body: string(body), revision: lastSeq}
				written[fact.RequestID] = previous
				facts <- fact
			}
			fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"committed","reason":null,"current_revision":%d,"result":null}`, fact.RequestID, previous.revision)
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
	afterCommit func(engineevent.EngineSessionFactRequest) error
}

func (d engineReceiptInterposer) PostEngineSessionFact(ctx context.Context, issue string, fact engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error) {
	answer, err := d.engineSessionFactWriter.PostEngineSessionFact(ctx, issue, fact)
	if err == nil && answer.Answer == "committed" {
		err = d.afterCommit(fact)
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
				w.engineFacts = engineReceiptInterposer{engineSessionFactWriter: w.engineFacts, afterCommit: func(engineevent.EngineSessionFactRequest) error {
					cancel()
					return nil
				}}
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
	facts, _ := attachEngineFactSink(t, w, issue)
	lostReply := errors.New("Dispatch committed the running receipt but lost its answer")
	var receiptPosts []engineevent.EngineSessionFactRequest
	w.engineFacts = engineReceiptInterposer{engineSessionFactWriter: w.engineFacts, afterCommit: func(fact engineevent.EngineSessionFactRequest) error {
		if fact.State == "running" {
			receiptPosts = append(receiptPosts, fact)
			if len(receiptPosts) == 1 {
				return lostReply
			}
		}
		return nil
	}}
	start, err := w.prepareEngineLaunch(ctx, c)
	if err != nil || start.AttemptID != wanted.ID || start.SessionID == "" {
		t.Fatalf("prepared attempt: %+v, error %v", start, err)
	}
	if len(facts) != 1 {
		t.Fatalf("prepare wrote %d facts, want one starting fact", len(facts))
	}
	starting := <-facts
	if starting.State != "starting" || starting.Cause != "starting" || starting.SessionID == nil || *starting.SessionID != start.SessionID ||
		starting.RequestIDOfSession == nil || *starting.RequestIDOfSession != wanted.RequestID ||
		starting.SessionAttempt != wanted.ID || starting.ExpectedRevision != 10 {
		t.Fatalf("starting did not bind the reserved session: %+v", starting)
	}
	c.Session = "unrelated-session"
	if err := w.recordEngineReceipt(ctx, c); !errors.Is(err, claim.SameAgentRefusal) || len(facts) != 0 {
		t.Fatalf("unrelated session recorded a receipt: err %v, facts %d", err, len(facts))
	}
	c.Session = start.SessionID
	if err := w.recordEngineReceipt(ctx, c); !errors.Is(err, lostReply) {
		t.Fatalf("the committed receipt's lost response did not reach the caller: %v", err)
	}
	if len(facts) != 1 {
		t.Fatalf("the missing running reply followed %d posts, want one", len(facts))
	}
	pending := <-facts
	if pending.ExpectedRevision != starting.ExpectedRevision+2 {
		t.Fatalf("first running receipt did not use the newer Dispatch revision: starting %d, running %d", starting.ExpectedRevision, pending.ExpectedRevision)
	}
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
	if len(facts) != 0 || len(receiptPosts) != 2 {
		t.Fatalf("running receipt replay: %d new facts and %d posts", len(facts), len(receiptPosts))
	}
	running := receiptPosts[1]
	if running.State != "running" || running.Cause != "running" || running.SessionID == nil || *running.SessionID != start.SessionID ||
		running.AgentKey == nil || *running.AgentKey != "fresh:"+wanted.ID || running.RequestID == starting.RequestID {
		t.Fatalf("running fact did not identify the same attempt and a fresh agent: %+v", running)
	}
	if running.RequestID != pending.RequestID || running.ExpectedRevision != pending.ExpectedRevision {
		t.Fatalf("the receipt retry did not retain its identity and revision: first %+v, retry %+v", pending, running)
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
	t.Run("acknowledged", func(t *testing.T) { testA2AgentKeyLostStartsFresh(t, false) })
	t.Run("lost_answer", func(t *testing.T) { testA2AgentKeyLostStartsFresh(t, true) })
}

func testA2AgentKeyLostStartsFresh(t *testing.T, loseAnswer bool) {
	t.Helper()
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
	lostReply := errors.New("Dispatch committed the keyed loss but lost its answer")
	writer := w.engineFacts
	if loseAnswer {
		w.engineFacts = engineReceiptInterposer{engineSessionFactWriter: writer, afterCommit: func(fact engineevent.EngineSessionFactRequest) error {
			if fact.Cause == record.SessionKeyLost {
				return lostReply
			}
			return nil
		}}
	}
	fresh, err := w.prepareEngineLaunch(ctx, c)
	if loseAnswer {
		if !errors.Is(err, lostReply) {
			t.Fatalf("expected a lost answer after committing the loss notice, got %v", err)
		}
		w = &workflowRuntime{pool: w.pool, dispatch: w.dispatch, engineFacts: writer, dispatchProject: w.dispatchProject}
	} else if err != nil || fresh.SessionID == "" || fresh.SessionID == prior.SessionID || fresh.AttemptID != prior.AttemptID {
		t.Fatalf("a missing keyed session did not reserve a fresh session for the same attempt: prior %+v, fresh %+v, error %v", prior, fresh, err)
	}
	if len(facts) != 1 {
		t.Fatalf("losing the keyed session committed %d facts, want one loss notice", len(facts))
	}
	lost := <-facts
	if lost.State != "starting" || lost.Cause != "keyed_session_lost" ||
		lost.RequestIDOfSession == nil || *lost.RequestIDOfSession != requested.Payload.RequestID ||
		lost.SessionAttempt != prior.AttemptID || lost.SessionID == nil || *lost.SessionID == "" || *lost.SessionID == prior.SessionID ||
		(!loseAnswer && *lost.SessionID != fresh.SessionID) ||
		lost.AgentKey == nil || *lost.AgentKey != "builder" || lost.RequestID == reserved.RequestID {
		t.Fatalf("wrong keyed-session loss fact: %+v", lost)
	}
	c.Generation++
	next, err := w.prepareEngineLaunch(ctx, c)
	if err != nil || next.SessionID != *lost.SessionID || next.AttemptID != prior.AttemptID || len(facts) != 1 {
		t.Fatalf("retry did not reserve the replacement: %+v, new facts %d, error %v", next, len(facts), err)
	}
	if retried := <-facts; retried.State != "starting" || retried.Cause != "starting" ||
		retried.RequestID == lost.RequestID || retried.SessionID == nil || *retried.SessionID != next.SessionID {
		t.Fatalf("retry did not commit a plain new reservation: %+v", retried)
	}
	if repeated, err := w.prepareEngineLaunch(ctx, c); err != nil || repeated != next || len(facts) != 0 {
		t.Fatalf("repeating the new generation did not replay its plain reservation: %+v, new facts %d, error %v", repeated, len(facts), err)
	}
	c.Session = prior.SessionID
	if err := w.recordEngineReceipt(ctx, c); !errors.Is(err, claim.SameAgentRefusal) || len(facts) != 0 {
		t.Fatalf("old session took the replacement's work: facts %d, error %v", len(facts), err)
	}
	c.Session = next.SessionID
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
	posted, _ := attachEngineFactSink(t, w, c.Issue)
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
	if len(posted) != 2 {
		t.Fatalf("relaunch posted %d facts, want failed then starting", len(posted))
	}
	lost, replacing := <-posted, <-posted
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

func TestA2RelaunchKeepsPendingTerminationAndDoesNotRepeatFirstTurn(t *testing.T) {
	for _, mode := range []string{"cancellation", "credited completion", "ordinary retry", "first turn still owed"} {
		t.Run(mode, func(t *testing.T) {
			w, rt, req := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			facts, turns := attachEngineFactSink(t, w, req.IssueKey)
			const session = "resumed-worker"
			c := supervise.Claim{Token: "legion-test-test-215-implementer", Project: "test", Tree: req.IssueKey, Issue: req.IssueKey,
				Role: claim.RoleImplementer, Generation: 1, Session: session, SessionFile: t.TempDir() + "/worker.jsonl",
				State: supervise.StateWorking}
			at := w.clockNow().Truncate(time.Microsecond)
			a := record.SessionAttempt{ID: "00000000-0000-4000-8000-000000000051", Issue: c.Issue, Role: string(c.Role),
				RequestID: req.Payload.RequestID, Claim: string(c.Token), AgentKey: "worker", Revision: 10, RunEpoch: 2, ModeEpoch: 1, IntentAt: at}
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, _, err := record.WantSessionAttempt(ctx, tx, a); err != nil {
					return err
				}
				if _, _, err := record.StartSessionAttempt(ctx, tx, a.ID, c.Generation, session); err != nil {
					return err
				}
				_, _, err := record.RunSessionAttempt(ctx, tx, a.ID, c.Generation, session, at)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			retries := make(engineDeliveryRetries)
			checkFirstTurn := func() {
				t.Helper()
				if err := w.deliverEngineFirstTurns(ctx, retries); err != nil || len(turns) != 1 {
					t.Fatalf("initial request: %d first turns, error %v", len(turns), err)
				}
				if got := <-turns; got.Key != "engine-first-turn:"+a.ID || got.Session != session {
					t.Fatalf("wrong initial turn: %+v", got)
				}
			}
			if mode != "first turn still owed" {
				checkFirstTurn()
			}
			due := at.Add(time.Hour)
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				switch mode {
				case "cancellation":
					return record.ScheduleEngineCancellation(ctx, tx, a.Issue, a.RequestID, a.RunEpoch, a.ModeEpoch, due)
				case "credited completion":
					return record.MarkEngineReportCompleted(ctx, tx, a.Issue, a.RequestID, a.ID, a.RunEpoch, a.ModeEpoch, at)
				default:
					return nil
				}
			}); err != nil {
				t.Fatal(err)
			}
			loc, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: c.Token, Project: c.Project, Issue: c.Issue, Tree: c.Tree,
				Role: c.Role, Generation: c.Generation})
			if err != nil {
				t.Fatal(err)
			}
			c.Locator = &loc
			machine, release, _, err := w.outbox.supervisor.Create(ctx, c, "")
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			err = machine.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: loc, Kind: runtime.Gone, At: at}})
			if err != nil {
				t.Fatal(err)
			}
			var replacement record.SessionAttempt
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				row, found, err := record.LiveSessionAttemptForClaim(ctx, tx, string(c.Token))
				if err == nil && !found {
					t.Fatal("no live replacement after process loss")
				}
				replacement = row
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if replacement.ID == a.ID || replacement.RequestID != a.RequestID {
				t.Fatalf("replacement did not keep the request: %+v", replacement)
			}
			if mode == "ordinary retry" || mode == "first turn still owed" {
				restarts := rt.CallsOf("Resume")
				if len(restarts) != 1 || restarts[0].Spec.ResumeSessionID != session {
					t.Fatalf("ordinary retry did not resume the original conversation: %+v", restarts)
				}
				if err := machine.Handle(ctx, supervise.RequestRegister{Claim: c.Token, Generation: replacement.LaunchGeneration,
					Session: session, SessionFile: c.SessionFile, PluginContract: 24}); err != nil {
					t.Fatal(err)
				}
				if err := machine.Handle(ctx, supervise.RequestReady{Claim: c.Token, Generation: replacement.LaunchGeneration, Session: session}); err != nil {
					t.Fatal(err)
				}
				if mode == "first turn still owed" {
					checkFirstTurn()
				}
				if err := w.deliverEngineFirstTurns(ctx, retries); err != nil || len(turns) != 0 {
					t.Fatalf("a retry of the same request sent %d new first turns, error %v", len(turns), err)
				}
				return
			}
			if mode == "cancellation" && (replacement.CancelDueAt == nil || !replacement.CancelDueAt.Equal(due)) {
				t.Fatalf("replacement lost the cancellation deadline: %+v", replacement)
			}
			if mode == "credited completion" && (replacement.CompletedAt == nil || !replacement.CompletedAt.Equal(at)) {
				t.Fatalf("replacement lost the credited completion: %+v", replacement)
			}
			got := machine.Claim()
			if got.Budgets.Deaths != 1 || got.Budgets.LaunchFailures != 1 || got.LastStartFailure != "" ||
				len(rt.CallsOf("Spawn")) != 1 || len(rt.CallsOf("Resume")) != 0 {
				t.Fatalf("termination should need no launch after the recorded death: state %s, budgets %+v, start failure %q",
					got.State, got.Budgets, got.LastStartFailure)
			}
			cause := "voluntary"
			if mode == "cancellation" {
				if next, err := w.settleEngineCancellations(ctx); err != nil || next == nil || !next.Equal(due) {
					t.Fatalf("cancellation did not wait for its original deadline: %v, %v", next, err)
				}
				w.now = func() time.Time { return due }
				_, err = w.settleEngineCancellations(ctx)
				cause = "cancelled"
			} else {
				err = w.settleEngineCompletions(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			if machine.View().State != supervise.StateRetired || len(facts) != 2 {
				t.Fatalf("the replacement did not retire with a terminal fact: state %s, %d facts", machine.View().State, len(facts))
			}
			failed, ended := <-facts, <-facts
			if failed.SessionAttempt != a.ID || failed.State != record.SessionFailed ||
				ended.SessionAttempt != replacement.ID || ended.State != record.SessionEnded || ended.Cause != cause ||
				ended.RequestIDOfSession == nil || *ended.RequestIDOfSession != a.RequestID {
				t.Fatalf("wrong process-loss and terminal facts: %+v then %+v", failed, ended)
			}
		})
	}
}

func TestEngineLaunchFailureBeforeRegisterEndsTheCurrentReservation(t *testing.T) {
	w, _, req := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	facts, _ := attachEngineFactSink(t, w, req.IssueKey)
	c := supervise.Claim{Token: "legion-test-test-215-implementer", Issue: req.IssueKey, Role: claim.RoleImplementer,
		Generation: 2, Session: "previous-session", FailureCause: supervise.CauseNeverRegistered}
	a := record.SessionAttempt{ID: "00000000-0000-4000-8000-000000000052", Issue: c.Issue, Role: string(c.Role),
		RequestID: req.Payload.RequestID, Claim: string(c.Token), Revision: 10, RunEpoch: 2, ModeEpoch: 1, IntentAt: w.clockNow()}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := record.WantSessionAttempt(ctx, tx, a); err != nil {
			return err
		}
		_, _, err := record.StartSessionAttempt(ctx, tx, a.ID, c.Generation, "reserved-session")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stale := c
	stale.Generation--
	if err := w.recordClaimEnd(ctx, stale, supervise.ClaimEndFailed); err != nil || len(facts) != 0 {
		t.Fatalf("a stale generation ended a newer reservation: %d facts, %v", len(facts), err)
	}
	if err := w.recordClaimEnd(ctx, c, supervise.ClaimEndFailed); err != nil || len(facts) != 1 {
		t.Fatalf("the current generation did not end its unregistered reservation: %d facts, %v", len(facts), err)
	}
	if got := <-facts; got.SessionAttempt != a.ID || got.State != record.SessionFailed || got.Cause != "start_timeout" ||
		got.SessionID == nil || *got.SessionID != "reserved-session" {
		t.Fatalf("wrong launch failure fact: %+v", got)
	}
}
