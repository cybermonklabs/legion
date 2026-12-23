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
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestEngineLaunchBindsStartingBeforeReady(t *testing.T) {
	w, _, requested := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	now := time.Now().UTC()
	w.now = func() time.Time { return now }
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
	w.outbox.dispatch = dispatch.New(server.URL, 1, nil)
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
	revision.Store(11)
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: issue, Project: "TEST",
			Status: "in_progress", Revision: 11, RunEpoch: 2, Mode: "a2", ModeEpoch: 1, Legion: true, AppliedEventSeq: 10})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := w.outbox.RunOnce(ctx); err != nil {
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
	w.outbox.dispatch = dispatch.New(server.URL, 1, nil)
	sup := w.outbox.supervisor
	sup.deps.EngineSpecs = specs{}
	sup.deps.PrepareEngineLaunch = w.prepareEngineLaunch
	sup.deps.RecordEngineReceipt = w.recordEngineReceipt
	sup.deps.RecordClaimEnd = w.recordClaimEnd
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

func TestA1RuntimeStartCarriesTheDispatchEpochWithoutAnA2Request(t *testing.T) {
	t.Parallel()
	w, _, _ := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	const issue = "TEST-215"
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: issue, Project: "TEST",
			Status: "in_progress", Revision: 11, RunEpoch: 3, Mode: "a1", ModeEpoch: 2, Legion: true, AppliedEventSeq: 11})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Issue: issue, Role: claim.RoleImplementer, ServingGeneration: 8}
	if _, err := w.prepareEngineLaunch(ctx, c); !errors.Is(err, supervise.ErrStartLeft) {
		t.Fatalf("unbound A1 runtime start = %v, want ErrStartLeft", err)
	}
	recordtest.Seed(t, w.pool, record.Issue{Key: issue, Tree: issue, Project: "TEST", Title: issue, Generation: 8,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Status: "in_progress"}, phase.Implementing)
	start, err := w.prepareEngineLaunch(ctx, c)
	if err != nil || start.Mode != "a1" || start.RunEpoch != 3 || start.ModeEpoch != 2 || start.AttemptID != "" || start.RequestID != "" {
		t.Fatalf("A1 runtime start = %+v, error %v; want Dispatch epoch 3 and no A2 attempt", start, err)
	}
}
