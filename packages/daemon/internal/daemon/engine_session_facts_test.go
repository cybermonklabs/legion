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
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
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

func TestTerminalSessionFactUsesTheSameIDOnlyForTheSameCause(t *testing.T) {
	t.Parallel()
	w, _, _ := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	attempt := record.SessionAttempt{ID: "00000000-0000-4000-8000-000000000020", Issue: "TEST-215",
		Role: "implementer", RunEpoch: 2, ModeEpoch: 1, Revision: 10, LaunchGeneration: 5}
	var posts []engineevent.EngineSessionFactRequest
	lostReply := errors.New("Dispatch committed the terminal fact but its answer was lost")
	w.outbox.dispatch = sessionFactWriter{post: func(_ context.Context, _ string, fact engineevent.EngineSessionFactRequest) error {
		posts = append(posts, fact)
		if len(posts) == 1 {
			return lostReply
		}
		return nil
	}}
	send := func(cause string) error {
		var id string
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			id, err = record.QueueEngineSessionFact(ctx, tx, w.records, attempt, record.SessionFailed, cause, attempt.Revision, w.clockNow(), "")
			return err
		}); err != nil {
			return err
		}
		req, found, err := record.ReadEngineRequest(ctx, w.pool, id)
		if err != nil || !found {
			t.Fatalf("read queued terminal request %s: found %v, err %v", id, found, err)
		}
		return w.outbox.engineRequest(ctx, record.OutboxRow{ID: req.OutboxID, Issue: req.Issue}, record.EngineRequestPost{RequestID: id})
	}
	if err := send("process_lost"); !errors.Is(err, lostReply) {
		t.Fatalf("first post returned %v, want a lost reply", err)
	}
	for _, cause := range []string{"process_lost", "start_timeout"} {
		if err := send(cause); err != nil {
			t.Fatal(err)
		}
	}
	if len(posts) != 3 {
		t.Fatalf("sent %d terminal posts, want the first, its retry and the changed cause", len(posts))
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
	w.outbox.dispatch = sessionFactWriter{post: func(_ context.Context, _ string, fact engineevent.EngineSessionFactRequest) error {
		posted = append(posted, fact)
		return nil
	}}
	rt.ScriptSpawn(fake.SpawnResult{Err: runtime.ErrStaleHandle})
	if err := w.applyA2SessionRequest(ctx, requested); err != nil {
		t.Fatal(err)
	}
	if err := w.startEngineRequests(ctx); !errors.Is(err, runtime.ErrStaleHandle) {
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

type sessionFactWriter struct {
	dispatch.Client
	post func(context.Context, string, engineevent.EngineSessionFactRequest) error
}

func (f sessionFactWriter) PostQueuedEngineRequest(ctx context.Context, issue, kind, id string, body json.RawMessage) (engineevent.EngineHTTPAnswer, error) {
	var fact engineevent.EngineSessionFactRequest
	if err := json.Unmarshal(body, &fact); err != nil {
		return engineevent.EngineHTTPAnswer{}, err
	}
	if kind != "session_fact" || fact.RequestID != id {
		return engineevent.EngineHTTPAnswer{}, fmt.Errorf("unexpected queued %s request %s with body ID %s", kind, id, fact.RequestID)
	}
	if f.post != nil {
		if err := f.post(ctx, issue, fact); err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
	}
	return engineevent.EngineHTTPAnswer{RequestID: id, RequestKind: kind, Answer: "committed"}, nil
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
			opts := tmux.Options{
				Project: spec.Project, StateDir: stateDir, StreamAddress: "unix:///fixture", DaemonURL: "http://127.0.0.1:1",
				EnvoyURL: "http://127.0.0.1:2", Launchers: map[runtime.Backend]tmux.Launcher{runtime.BackendOmp: tmux.NewOmpLauncher(nil, "omp")},
				StopGrace: time.Second, ProbeInterval: time.Second, Conns: fake.NewConns(), TmuxPath: bin,
				DispatchURL: base, DispatchTokenFile: "/unused-pane-token", RuntimeTokenFile: access, PromptComposer: composer,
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
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/issues/" + c.Issue:
			fmt.Fprintf(rw, `{"key":%q,"project":"TEST","status":"in_progress","last_seq":10}`, c.Issue)
		case "POST /api/v2/issues/" + c.Issue + "/session-facts":
			var fact engineevent.EngineSessionFactRequest
			if err := json.NewDecoder(r.Body).Decode(&fact); err != nil {
				http.Error(rw, err.Error(), http.StatusBadRequest)
				return
			}
			posted <- fact
			fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"committed","reason":null,"current_revision":10,"result":null}`, fact.RequestID)
		case "POST /api/v2/issues/" + c.Issue + "/architect-authority":
			var grant engineevent.EngineArchitectAuthorityRequest
			if err := json.NewDecoder(r.Body).Decode(&grant); err != nil || grant.ExpectedRevision != 10 || grant.AuthorityEpoch < 1 {
				t.Errorf("invalid replacement authority grant: %+v (%v)", grant, err)
				rw.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"architect_authority","answer":"committed","current_revision":11,"result":{"authority_epoch":%d}}`, grant.RequestID, grant.AuthorityEpoch)
		default:
			http.NotFound(rw, r)
		}
	}))
	defer server.Close()
	w.dispatch = dispatch.New(server.URL, 1, nil)
	w.outbox.dispatch = w.dispatch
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
	recordtest.Seed(t, w.pool, record.Issue{Key: issue, Tree: issue, Project: "TEST", Title: issue, Generation: 8, DispatchRunEpoch: 3,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Status: "in_progress"}, phase.Implementing)
	start, err := w.prepareEngineLaunch(ctx, c)
	if err != nil || start.Mode != "a1" || start.RunEpoch != 3 || start.ModeEpoch != 2 || start.AttemptID != "" || start.RequestID != "" {
		t.Fatalf("A1 runtime start = %+v, error %v; want Dispatch epoch 3 and no A2 attempt", start, err)
	}
}
