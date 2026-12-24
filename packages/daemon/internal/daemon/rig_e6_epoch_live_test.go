//go:build e2e

package daemon

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/enginefault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	legionplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func init() {
	registerEngineContractCase("v-engine-run-epoch", e6DaemonRunEpoch)
	registerEngineContractCase("backlog-return", e6DaemonBacklogReturn)
}

func moveE6Issue(t *testing.T, base, key, status string) {
	t.Helper()
	code, body := dispatchAnswerAs(t, base, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": status}, asPerson)
	if code != http.StatusOK {
		t.Fatalf("set %s to %s: HTTP %d: %s", key, status, code, body)
	}
}

func e6ProcessRuntime(t *testing.T, f *e6DaemonFeed) *localRuntime {
	t.Helper()
	state := t.TempDir()
	local := newLocalRuntime(t, state, "", "", t.TempDir(), "")
	local.standsIn = func(claim.Token) bool { return true }
	sup, _ := newOutboxSupervisor(t, "legion", state)
	prompt := filepath.Join(state, "role.md")
	writeProofFile(t, prompt, "Receive the selected work.\n")
	sup.store, sup.deps.Store = f.store, f.store
	sup.deps.Specs = e6LaunchSpecs{issueLaunchSpecs{prompt: prompt}}
	f.w.attachEngineSessionHooks(&sup.deps)
	sup.deps.EngineOwnsIssue = func(ctx context.Context, issue string) (bool, error) {
		return record.EngineOwnsIssue(ctx, f.w.pool, issue)
	}
	sup.deps.Runtime = local
	f.w.outbox.supervisor = sup
	f.w.outbox.project, f.w.outbox.trees = "legion", f.store
	f.w.outbox.owedDelivered = tellCoreNothing
	return local
}

type e6LaunchSpecs struct{ issueLaunchSpecs }

func (s e6LaunchSpecs) EngineSpawnSpec(ctx context.Context, c supervise.Claim, start runtime.SessionStart) (runtime.SpawnSpec, error) {
	spec, err := s.SpawnSpec(ctx, c)
	spec.Session = start
	return spec, err
}

func launchE6Process(t *testing.T, f *e6DaemonFeed, rt *localRuntime, issue string, role claim.Role, agent claim.Agent, mode string, epoch int64, generation uint64, step string) (supervise.Claim, *localPane) {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, agent)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "prompt.md")
	writeProofFile(t, path, step+"\n")
	spec := runtime.SpawnSpec{Claim: token, Project: "legion", Tree: issue, Issue: issue, Role: role,
		Generation: generation, BootToken: uuid.NewString(), Repository: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main",
		Prompt:  runtime.PromptParts{RolePromptPaths: []string{path}},
		Session: runtime.SessionStart{RunEpoch: epoch, ModeEpoch: 1, Mode: mode, SessionID: uuid.NewString()}}
	loc, err := rt.Spawn(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: role,
		Generation: generation, ServingGeneration: generation, Locator: &loc, State: supervise.StateLaunching,
		BootTokenHash: supervise.HashBootToken(spec.BootToken)}
	if _, created, err := createPinnedForTest(t, f.w.outbox.supervisor, t.Context(), c, ""); err != nil || !created {
		t.Fatalf("attach process %s: created %t, error %v", token, created, err)
	}
	pane := rt.current(token)
	if pane == nil || !pane.running() || !alive(pane.pid) {
		t.Fatalf("UNKNOWN: runtime did not start the process of %s", token)
	}
	return c, pane
}

type e6WorkerRig struct {
	t      *testing.T
	api    *httptest.Server
	stream *stream.Listener
}

func attachE6WorkerRig(t *testing.T, f *e6DaemonFeed) e6WorkerRig {
	t.Helper()
	sup := f.w.outbox.supervisor
	tokens := api.NewBootTokens(f.store)
	sup.deps.Store = tokens.Recording(f.store)
	close(sup.restored)
	ctx, cancel := context.WithCancel(t.Context())
	listener, err := stream.Listen(ctx, "unix://"+filepath.Join(shortTempDir(t), "worker.sock"),
		sup.helloResolver(tokens, 3*time.Second), stream.Options{RPCTimeout: 3 * time.Second, Log: f.w.log})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	sup.deps.Conns = listener
	s := &supervision{stream: listener, supervisor: sup, log: f.w.log}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.pump()
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the worker stream pump to exit", done)
	})
	server := httptest.NewServer(api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, BootTokens: tokens,
		Project: "legion", DispatchProject: "LEGION", Pool: f.w.pool, Record: f.w.records, Trees: f.store, Log: f.w.log}).Handler)
	t.Cleanup(server.Close)
	return e6WorkerRig{t: t, api: server, stream: listener}
}

func (r e6WorkerRig) register(pane *localPane) claim.ReadyRequest {
	t := r.t
	t.Helper()
	spec := pane.spec
	session := spec.Session.SessionID
	if session == "" {
		session = uuid.NewString()
	}
	code, wire := dispatchAnswerWithClient(t, r.api.Client(), r.api.URL, http.MethodPost, "/legion/v1/claims/register",
		claim.RegisterRequest{BootToken: spec.BootToken, SessionID: session, OmpSessionFile: filepath.Join(t.TempDir(), "session.jsonl"),
			AgentID: session, PluginContract: api.DaemonAPIVersion()}, func(*http.Request) {})
	var registered claim.RegisterResponse
	if err := json.Unmarshal(wire, &registered); code != http.StatusOK || err != nil ||
		registered.ClaimToken != spec.Claim || registered.Generation != spec.Generation || registered.Secret == "" {
		t.Fatalf("UNKNOWN: worker %s could not register on its real connection: HTTP %d %s (%v)", spec.Claim, code, wire, err)
	}
	return claim.ReadyRequest{ClaimToken: spec.Claim, SessionID: session, Secret: registered.Secret, Generation: spec.Generation}
}

func (r e6WorkerRig) connect(pane *localPane) (claim.ReadyRequest, <-chan shimwire.Prompt) {
	t := r.t
	t.Helper()
	s := dialShim(t, r.stream.Addr(), pane.spec.BootToken)
	ready := r.register(pane)
	prompts := make(chan shimwire.Prompt, 4)
	s.serve(func() {
		for {
			line, err := s.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				t.Errorf("decode the worker frame: %v", err)
				return
			}
			var reply shimwire.Response
			switch f := frame.(type) {
			case shimwire.NegotiateProtocol:
				reply = shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true}
			case shimwire.GetState:
				reply = shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: json.RawMessage(`{"isStreaming":false}`)}
			case shimwire.Prompt:
				select {
				case prompts <- f:
				case <-s.stopping:
					return
				}
				reply = shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true}
			default:
				continue
			}
			if err := s.writer.WriteFrame(reply); err != nil {
				return
			}
		}
	})
	return ready, prompts
}

func (r e6WorkerRig) ready(req claim.ReadyRequest) (int, []byte) {
	r.t.Helper()
	return dispatchAnswerWithClient(r.t, r.api.Client(), r.api.URL, http.MethodPost, "/legion/v1/claims/ready", req, func(*http.Request) {})
}

func e6DaemonRunEpoch(t *testing.T) {
	if os.Getenv(rigLeaveOutEnv) == "skip-receipt-epoch" {
		e6LateReceipt(t)
		return
	}
	t.Run("late-first-work-receipt", e6LateReceipt)
	t.Run("stopped-merge-and-current-work", e6StoppedMergeAndCurrentWork)
}

func e6LateReceipt(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch()
	key := createScratchDispatchIssue(t, d.base)
	moveE6Issue(t, d.base, key, "todo")
	f := newE6DaemonFeed(t, r)
	stop := f.start()
	first := f.view(key)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	legacy := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", Generation: 1, LastDispatchSeq: first.Revision, HandedOver: true, Phase: phase.Implementing}
	putOutboxIssue(t, f.w.pool, f.w.records, legacy)
	if err := store.Transact(ctx, f.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return openTreeTx(ctx, tx, "LEGION", key)
	}); err != nil {
		t.Fatal(err)
	}
	rt := e6ProcessRuntime(t, f)
	reached := make(chan error, 4)
	f.w.outbox.supervisor.deps.RecordEngineReceipt = func(ctx context.Context, c supervise.Claim) error {
		err := f.w.recordEngineReceipt(ctx, c)
		reached <- err
		return err
	}
	worker := attachE6WorkerRig(t, f)
	old, pane := launchE6Process(t, f, rt, key, claim.RoleImplementer, "implementer", first.Mode, first.RunEpoch, 1, "old epoch")
	lateReady, oldPrompts := worker.connect(pane)
	const oldTask = "Old epoch must not receive this work."
	queueE6Work(t, f, old.Token, oldTask)
	if len(oldPrompts) != 0 {
		t.Fatal("UNKNOWN: the old connection was prompted before the test released its ready request")
	}
	stop()
	moveE6Issue(t, d.base, key, "backlog")
	moveE6Issue(t, d.base, key, "todo")
	if !pane.running() || !alive(pane.pid) {
		t.Fatalf("UNKNOWN: the old launch %d did not survive the disconnected interval", pane.pid)
	}
	f.start()
	after := f.view(key)
	if after.Status != "todo" || after.RunEpoch != first.RunEpoch+1 {
		t.Fatalf("restart did not read the resumed issue: %+v; old epoch %d", after, first.RunEpoch)
	}
	ids := e6RunStopIDs(t, f, key)
	if len(ids) != 1 || !pane.running() {
		t.Fatalf("UNKNOWN: expected one queued stop held behind the live receipt, got %v", ids)
	}
	if os.Getenv(rigLeaveOutEnv) == "skip-receipt-epoch" {
		t.Setenv("LEGION_ENGINEFAULT_POINT", "skip-receipt-epoch")
		if !enginefault.SkipReceiptEpoch() {
			t.Fatal("UNKNOWN: the late-receipt control requires a driver built with enginefault")
		}
	}
	code, body := worker.ready(lateReady)
	if len(reached) != 1 {
		t.Fatalf("UNKNOWN: late ready did not reach the engine receipt check: HTTP %d %s", code, body)
	}
	receipt := <-reached
	if code == http.StatusNoContent && receipt == nil {
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case first := <-oldPrompts:
			if first.Message != oldTask {
				t.Fatalf("UNKNOWN: the accepted old receipt sent unrelated work: %q", first.Message)
			}
		case <-timer.C:
			t.Fatal("UNKNOWN: the old receipt was accepted, but no work reached its connection")
		}
		t.Fatalf("ENGINE_CASE_FAIL skip-receipt-epoch: retired connection %s at epoch %d took work", old.Token, first.RunEpoch)
	}
	if !errors.Is(receipt, claim.SameAgentRefusal) || code != claim.SameAgentRefusal.Status || len(oldPrompts) != 0 || !pane.running() {
		t.Fatalf("late ready did not refuse at the live receipt barrier: HTTP %d %s, receipt %v, prompts %d", code, body, receipt, len(oldPrompts))
	}
	drainE6RunStops(t, f, key, 1)
	if !waitGone(pane, 3*time.Second) || alive(pane.pid) {
		t.Fatalf("ENGINE_CASE_FAIL retired-process: old process %d remains live after epoch %d retired", pane.pid, first.RunEpoch)
	}
	if row := e6RunStopIDs(t, f, key); len(row) != 0 {
		t.Fatalf("old run still owes stops after its process exited: %v", row)
	}
	legacy.Generation, legacy.LastDispatchSeq = 2, after.Revision
	putOutboxIssue(t, f.w.pool, f.w.records, legacy)
	current, currentPane := launchE6Process(t, f, rt, key, claim.RoleImplementer, "current-implementer",
		after.Mode, after.RunEpoch, 2, "current epoch")
	ready, prompts := worker.connect(currentPane)
	const currentTask = "The current run receives this work."
	queueE6Work(t, f, current.Token, currentTask)
	if code, body := worker.ready(ready); code != http.StatusNoContent || len(reached) != 1 {
		t.Fatalf("current ready did not reach and pass the same receipt boundary: HTTP %d %s", code, body)
	}
	if err := <-reached; err != nil {
		t.Fatalf("current receipt was refused: %v", err)
	}
	if prompt := testwait.Receive(t, "the current worker's first work", prompts); prompt.Message != currentTask {
		t.Fatalf("current worker received %q, want %q", prompt.Message, currentTask)
	}
	t.Logf("old process %d ended; late receipt refused; %s advanced from epoch %d to %d", pane.pid, key, first.RunEpoch, after.RunEpoch)
}

func queueE6Work(t *testing.T, f *e6DaemonFeed, token claim.Token, task string) {
	t.Helper()
	machine, ok := f.w.outbox.supervisor.Machine(token)
	if !ok {
		t.Fatal("UNKNOWN: the registered worker lost its machine")
	}
	if err := machine.Handle(pg.Worker(t.Context(), pg.ClassFacts), supervise.RequestDeliver{Claim: token, Task: task}); err != nil {
		t.Fatalf("UNKNOWN: could not queue first work for %s: %v", token, err)
	}
}

func e6StoppedMergeAndCurrentWork(t *testing.T) {
	r := startEngineContract(t)
	github := newDoneByChecksGitHub(t)
	d := r.startDispatchWithGitHub(github.url)
	tap := r.startTap(true)
	key := createScratchDispatchIssue(t, d.base)
	db, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	if _, err := db.Exec(t.Context(), `update issues set mode='a2' where key=$1`, key); err != nil {
		t.Fatal(err)
	}
	moveE6Issue(t, d.base, key, "todo")
	f := newE6DaemonFeed(t, r)
	stop := f.start()
	first := f.view(key)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	putOutboxIssue(t, f.w.pool, f.w.records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
		Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main", Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", Generation: 1, LastDispatchSeq: first.Revision, HandedOver: true, Phase: phase.Implementing})
	if err := store.Transact(ctx, f.w.pool, func(ctx context.Context, tx pgx.Tx) error { return openTreeTx(ctx, tx, "LEGION", key) }); err != nil {
		t.Fatal(err)
	}
	rt := e6ProcessRuntime(t, f)
	f.w.outbox.supervisor.deps.Runtime = e6HandleRuntime{localRuntime: rt, work: newE6SessionWork(t, r)}
	worker := attachE6WorkerRig(t, f)
	dir := t.TempDir()
	received := filepath.Join(dir, "work-received")
	rt.standsIn, rt.stream, rt.legion = nil, worker.stream.Addr(), buildLegion(t)
	rt.omp = filepath.Join(dir, "worker")
	rt.environment = append(rt.environment, "E6_WORK_RECEIVED="+received)
	if err := os.WriteFile(rt.omp, []byte(`#!/bin/sh
set -eu
[ "$3" = --append-system-prompt ]
cat "$4" >"$E6_WORK_RECEIVED.tmp"
mv "$E6_WORK_RECEIVED.tmp" "$E6_WORK_RECEIVED"
exec sleep 86400
`), 0o700); err != nil {
		t.Fatal(err)
	}
	stop()
	moveE6Issue(t, d.base, key, "backlog")
	merged := e6MergeWhileStopped(t, r, db, github, tap, key, first.RunEpoch+1)
	moveE6Issue(t, d.base, key, "todo")
	f.start()
	e6CurrentArchitectAndWorker(t, f, worker, rt, f.view(key), first.RunEpoch, merged, db, received)
}

type e6HandleRuntime struct {
	*localRuntime
	work handle.SessionWork
}

func (r e6HandleRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	work, err := r.work.Resolve(ctx, &spec)
	if err != nil {
		return runtime.Locator{}, err
	}
	if err := r.work.Compose(ctx, &spec, work); err != nil {
		return runtime.Locator{}, err
	}
	return r.localRuntime.Spawn(ctx, spec)
}

func newE6SessionWork(t *testing.T, r *engineContractRig) handle.SessionWork {
	t.Helper()
	dir := t.TempDir()
	grant, ok := r.grants.EngineCredentials["runtime"]
	if !ok {
		t.Fatal("UNKNOWN: the rig has no runtime credential for the current worker")
	}
	if strings.HasSuffix(grant.Session, ":") {
		grant.Session += "LEGION"
	}
	credentials := rankCredentials{t: t}
	token, key, _ := credentials.mintWithKey(ciphertest.Introspection{
		Session: grant.Session, Scope: grant.Scope, Person: "smoke@example.test", ProjectScope: "named", Projects: []string{"LEGION"},
	})
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(map[string]string{
		"access_token": token, "dpop_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "runtime-credential")
	writeProofFile(t, path, string(wire))
	composer, err := prompts.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	return handle.SessionWork{
		Resolver: handle.New(r.dispatch.base, path), Prompts: composer,
		ReadRole: func(context.Context, ghrepo.Repository, string, string) (string, error) { return "", nil },
	}
}

func e6MergeWhileStopped(t *testing.T, r *engineContractRig, db *pgx.Conn, github *doneByChecksGitHub, tap *engineTapProcess, key string, epoch int64) engineevent.EngineWorkFinalized {
	t.Helper()
	dispatchCall(t, r.dispatch.base, http.MethodPut, "/api/v1/projects/LEGION/default-repository", map[string]any{"repo": liveRepo}, nil)
	dispatchCall(t, r.dispatch.base, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo": liveRepo, "deploy_workflow_path": ".github/workflows/deploy.yaml", "production_job_names": []string{"deploy"},
		"pr_checks_workflow_path": ".github/workflows/ci.yaml", "population_authors": []string{stepRecordsPerson},
	}, nil)
	const number = 43
	head, merged := strings.Repeat("5", 40), strings.Repeat("6", 40)
	github.openOn(number, "engine-finalized/stopped", head, "main")
	publish := func(action string) {
		t.Helper()
		pull, ok := github.pullRequest(number)
		if !ok {
			t.Fatalf("UNKNOWN: missing GitHub fixture pull request %d", number)
		}
		subject, body := rigPullEvent(t, pull.rigGitHubPull, key+" original work", key, action)
		publishEnvelopeOn(t, r.nats.js, subject, "github", "e6-epoch-"+action, body)
	}
	publish("opened")
	github.merge(number, merged)
	publish("closed")
	var id string
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "Dispatch finalization while the issue is stopped", func() bool {
		return db.QueryRow(t.Context(), `select e.payload->>'event_id' from events e join issues i on i.key=e.issue_key
			where i.key=$1 and i.status='backlog' and i.run_epoch=$2 and e.type='pull_request.finalized'
				and (e.payload->'payload'->>'number')::bigint=$3 and e.payload->'payload'->>'outcome'='merged'`, key, epoch, number).Scan(&id) == nil
	})
	tap.await("notifications.dispatch.issue.LEGION."+key+".pull_request.finalized", id)
	row := readE6WorkRecord(t, r, key, r.token("runtime", "LEGION"))
	if row.RunEpoch != epoch || len(row.Finalized) != 1 || len(row.SessionRequests) != 0 {
		t.Fatalf("stopped work record did not retain exactly the merge and no session request: %+v", row)
	}
	merge := row.Finalized[0]
	if merge.Number != number || merge.MergedCommit == nil || *merge.MergedCommit != merged ||
		merge.ProtectedBase == nil || !*merge.ProtectedBase || merge.ObligationID == nil {
		t.Fatalf("wrong finalization while stopped: %+v", merge)
	}
	return merge
}

func readE6WorkRecord(t *testing.T, r *engineContractRig, key string, who func(*http.Request)) engineevent.EngineWorkRecord {
	t.Helper()
	code, body := dispatchAnswerWith(t, r.dispatch.base, http.MethodGet, "/api/v2/issues/"+key+"/work-record", nil, who)
	var row engineevent.EngineWorkRecord
	if err := json.Unmarshal(body, &row); code != http.StatusOK || err != nil || row.IssueKey != key {
		t.Fatalf("UNKNOWN: Dispatch work record for %s: HTTP %d %s (%v)", key, code, body, err)
	}
	return row
}

func e6CurrentArchitectAndWorker(t *testing.T, f *e6DaemonFeed, worker e6WorkerRig, rt *localRuntime,
	resumed record.EngineIssue, oldEpoch int64, merged engineevent.EngineWorkFinalized, db *pgx.Conn, received string,
) {
	t.Helper()
	r := f.r
	key := resumed.IssueKey
	moveE6Issue(t, r.dispatch.base, key, "in_progress")
	f.await(key, "in_progress", resumed.AppliedEventSeq+1)
	architect := r.token("architect", "LEGION")
	architectID := r.caller(architect).Session
	path := "/api/v2/issues/" + key
	if code, body := dispatchAnswerWith(t, r.dispatch.base, http.MethodGet, path+"/work-record", nil, architect); code != http.StatusForbidden {
		t.Fatalf("UNKNOWN: next architect was not fenced before taking custody: HTTP %d %s", code, body)
	}
	if code, body := dispatchAnswerWith(t, r.dispatch.base, http.MethodPut, path+"/claim",
		map[string]any{"actor": map[string]string{"kind": "session", "id": architectID}}, architect); code != http.StatusOK {
		t.Fatalf("UNKNOWN: the next architect could not take custody: HTTP %d %s", code, body)
	}
	row := readE6WorkRecord(t, r, key, architect)
	if row.Custodian == nil || *row.Custodian != architectID || row.RunEpoch != resumed.RunEpoch || len(row.Finalized) != 1 ||
		row.Finalized[0].Number != merged.Number || row.Finalized[0].MergedCommit == nil ||
		*row.Finalized[0].MergedCommit != *merged.MergedCommit || row.Finalized[0].ObligationID == nil ||
		*row.Finalized[0].ObligationID != *merged.ObligationID {
		t.Fatalf("the next architect did not receive the stopped run's finalization: %+v", row)
	}
	const work = "Continue from the pull request that merged while the issue was stopped."
	decide := func(epoch int64) (int, engineevent.EngineHTTPAnswer) {
		t.Helper()
		var revision int64
		if err := db.QueryRow(t.Context(), `select last_seq from issues where key=$1`, key).Scan(&revision); err != nil {
			t.Fatal(err)
		}
		action, err := json.Marshal(engineevent.EngineSessionRequestAction{ActionID: uuid.NewString(), Kind: "session_request",
			TaskID: "continue", Role: "implementer", WorkLabel: "Continue current work", AgentKey: new("continue-build"), Brief: work,
			Checkout: engineevent.EngineCheckout{Repo: liveRepo, Ref: "main"}, Inputs: []string{}})
		if err != nil {
			t.Fatal(err)
		}
		in := engineevent.EngineWorkDecisionRequest{RequestID: uuid.NewString(), RunEpoch: epoch, ModeEpoch: resumed.ModeEpoch,
			ExpectedRevision: revision, AuthorityEpoch: new(row.AuthorityEpoch), ExpectedRecordRevision: row.RecordRevision,
			ObligationIDs: []string{}, Defer: []engineevent.EngineObligationDeferral{}, Actions: []json.RawMessage{action}}
		code, body := dispatchAnswerWith(t, r.dispatch.base, http.MethodPost, path+"/work-record/decisions", in, architect)
		var answer engineevent.EngineHTTPAnswer
		if err := json.Unmarshal(body, &answer); err != nil || answer.RequestID != in.RequestID {
			t.Fatalf("UNKNOWN: could not read the architect's decision at epoch %d: HTTP %d %s (%v)", epoch, code, body, err)
		}
		return code, answer
	}
	if code, stale := decide(oldEpoch); code != http.StatusConflict || stale.Answer != "refused" ||
		stale.Reason == nil || *stale.Reason != "run_epoch_stale" {
		t.Fatalf("old-epoch session request did not receive its refusal: HTTP %d %+v", code, stale)
	}
	if row := readE6WorkRecord(t, r, key, architect); len(row.SessionRequests) != 0 {
		t.Fatalf("refused old-epoch decision created a session request: %+v", row.SessionRequests)
	}
	code, current := decide(resumed.RunEpoch)
	var decision engineevent.EngineRequestWorkDecisionResult
	if err := json.Unmarshal(current.Result, &decision); code != http.StatusOK || err != nil || current.Answer != "committed" ||
		len(decision.Actions) != 1 || decision.Actions[0].RequestID == nil || decision.Actions[0].RuntimeHandle == nil {
		t.Fatalf("current decision did not create exactly one session request: HTTP %d %+v (%v)", code, current, err)
	}
	request := decision.Actions[0]
	var pane *localPane
	testwait.Eventually(t, "the current session request's process", func() bool {
		for _, p := range rt.startedPanes() {
			if p.spec.Session.RequestID == *request.RequestID {
				pane = p
				return true
			}
		}
		return false
	})
	if pane.spec.Session.RunEpoch != resumed.RunEpoch || pane.spec.Session.RuntimeHandle != *request.RuntimeHandle || !pane.running() {
		t.Fatalf("the launched worker does not serve the current request: %+v", pane.spec.Session)
	}
	var actual []byte
	testwait.Eventually(t, "the actual worker-shim connection and its child reading the runtime prompt", func() bool {
		if _, connected := worker.stream.Conn(pane.spec.Claim); !connected {
			return false
		}
		var err error
		actual, err = os.ReadFile(received)
		return err == nil
	})
	if !strings.Contains(string(actual), work) || len(rt.startedPanes()) != 1 {
		t.Fatalf("current worker did not read the committed brief, or a stale request started another process: launches %d", len(rt.startedPanes()))
	}
	ready := worker.register(pane)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	if code, body := worker.ready(ready); code != http.StatusNoContent {
		t.Fatalf("current worker's first receipt: HTTP %d %s", code, body)
	}
	if err := store.Transact(ctx, f.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		a, found, err := record.ReadSessionAttempt(ctx, tx, pane.spec.Session.AttemptID)
		if err != nil || !found || a.State != record.SessionRunning || a.ReceiptAt == nil || a.SessionID != ready.SessionID {
			return fmt.Errorf("current receipt was not stored against its actual session: %+v, %t, %v", a, found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func e6DaemonBacklogReturn(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch()
	key := createScratchDispatchIssue(t, d.base)
	moveE6Issue(t, d.base, key, "todo")
	moveE6Issue(t, d.base, key, "in_progress")
	f := newE6DaemonFeed(t, r)
	f.start()
	first := f.view(key)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	const repository = "acme/widgets"
	arch, err := claim.NewToken("legion", key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	type cursor struct {
		task string
		step int
		role claim.Role
	}
	open := []cursor{{"a", 2, claim.RoleImplementer}, {"b", 3, claim.RoleReviewer}}
	positions := make(map[string]int, len(open))
	records := f.w.records
	if err := store.Transact(ctx, f.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, c := range open {
			positions[c.task] = c.step
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, PlanVersion: 1, Task: c.task,
				State: record.TaskRunning, BlockText: "Work on " + c.task + ".",
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: c.step}})
			for pos := 1; pos <= c.step; pos++ {
				role := c.role
				if pos < c.step {
					role = claim.RolePlanner
				}
				steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: c.task, Position: pos, Role: string(role),
					Type: legionplan.BuiltinRoles()[string(role)].Type, Agent: claim.Agent(fmt.Sprintf("%s-%s-%d", role, c.task, pos))})
			}
		}
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, PlanVersion: 1, Task: "join",
			Needs: []string{"a", "b"}, State: record.TaskWaiting, BlockText: "Join both tasks."})
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "join", Position: 1, Role: string(claim.RoleTester),
			Type: legionplan.BuiltinRoles()[string(claim.RoleTester)].Type, Agent: "join-tester"})
		return records.PutPlan(ctx, tx, record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "a1-plan",
			Source: record.PlanSourceOwner, GivenBy: arch, GivenAt: time.Now()}, tasks, steps)
	}); err != nil {
		t.Fatal(err)
	}
	putOutboxIssue(t, f.w.pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
		Repo: repository, GitHubRepo: repository, DefaultBranch: "main", Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", Generation: 1, LastDispatchSeq: first.Revision, HandedOver: true, Phase: phase.Implementing})
	if err := store.Transact(ctx, f.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: 0, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, "LEGION", key)
	}); err != nil {
		t.Fatal(err)
	}
	rt := e6ProcessRuntime(t, f)
	old := make(map[string]*localPane, len(open))
	for _, c := range open {
		agent := claim.Agent(fmt.Sprintf("%s-%s-%d", c.role, c.task, c.step))
		_, pane := launchE6Process(t, f, rt, key, c.role, agent, first.Mode, first.RunEpoch, 1, fmt.Sprintf("task %s step %d", c.task, c.step))
		old[c.task] = pane
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, f.w.log, workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", f.w.log)
	f.w.outbox.engine = engine
	f.w.outbox.handlers = []intake.Handler{engine, admission}
	worker := attachE6WorkerRig(t, f)
	move := func(status string) record.EngineIssue {
		t.Helper()
		moveE6Issue(t, d.base, key, status)
		f.await(key, status, first.AppliedEventSeq+1)
		row := f.view(key)
		update := intake.DispatchIssue{Key: key, Seq: row.Revision, Type: "issue.updated", Status: row.Status,
			Title: key, ResolvedRepo: repository, Rank: "A", HandedOver: true}
		if _, err := intake.ApplyFact(ctx, f.w.pool, "dispatch", fmt.Sprintf("e6-backlog-%d", row.Revision), update, engine, admission); err != nil {
			t.Fatal(err)
		}
		return row
	}
	parked := move("backlog")
	if parked.RunEpoch != first.RunEpoch+1 {
		t.Fatalf("backlog epoch %d, want %d", parked.RunEpoch, first.RunEpoch+1)
	}
	drainE6RunStops(t, f, key, len(open))
	for task, pane := range old {
		if !waitGone(pane, 3*time.Second) || alive(pane.pid) {
			t.Fatalf("ENGINE_CASE_FAIL retired-process: backlog left the old %s process %d live", task, pane.pid)
		}
	}
	if os.Getenv(rigLeaveOutEnv) == "park-old-cursor" {
		t.Setenv("LEGION_ENGINEFAULT_POINT", "park-old-cursor")
		if !enginefault.ParkOldCursor() {
			t.Fatal("UNKNOWN: the cursor control requires a driver built with enginefault")
		}
	}
	returned := move("todo")
	if returned.RunEpoch != parked.RunEpoch {
		t.Fatalf("the todo return opened another epoch: %d, want %d", returned.RunEpoch, parked.RunEpoch)
	}
	drainFixtureRank(t, f.w.pool, admission, f.client, engine, admission)
	for _, c := range open {
		var pos, epoch int64
		err := f.w.pool.QueryRow(ctx, `select p.position, p.run_epoch from plan_tasks p join issues i on i.key=p.issue
			where p.issue=$1 and p.generation=i.generation and p.task=$2 and p.state='running'`, key, c.task).Scan(&pos, &epoch)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("UNKNOWN: could not read returned task %s: %v", c.task, err)
		}
		if err != nil || pos != int64(positions[c.task]) || epoch != returned.RunEpoch {
			t.Fatalf("ENGINE_CASE_FAIL park-old-cursor: returned task %s at step %d epoch %d: %v; want step %d epoch %d", c.task, pos, epoch, err, c.step, returned.RunEpoch)
		}
	}
	starts, err := f.w.pool.Query(ctx, `select id, payload->>'planTask', payload->>'task', run_epoch
		from outbox where issue=$1 and kind='supervise' and payload->>'op'='start' and payload ? 'planTask'
		and coalesce(payload->>'task','') <> '' order by id`, key)
	if err != nil {
		t.Fatal(err)
	}
	type queued struct {
		id    int64
		task  string
		text  string
		epoch int64
	}
	queuedStarts, err := pgx.CollectRows(starts, func(row pgx.CollectableRow) (queued, error) {
		var v queued
		err := row.Scan(&v.id, &v.task, &v.text, &v.epoch)
		return v, err
	})
	if err != nil {
		t.Fatalf("UNKNOWN: could not read the returned starts: %v", err)
	}
	if len(queuedStarts) != len(open) {
		t.Fatalf("ENGINE_CASE_FAIL returned-start-count: return offered %d work starts, want %d", len(queuedStarts), len(open))
	}
	seen := map[string]bool{}
	for _, s := range queuedStarts {
		step, ok := taskStepOf(shimwire.Prompt{Message: s.text})
		if !ok || seen[s.task] || step.task != s.task || step.place != positions[s.task] || s.epoch != returned.RunEpoch {
			t.Fatalf("ENGINE_CASE_FAIL returned-start: task %s offered %+v, prompt %q; want only one start at step %d in epoch %d", s.task, s, s.text, positions[s.task], returned.RunEpoch)
		}
		seen[s.task] = true
		if err := f.w.outbox.runRow(ctx, record.OutboxRow{ID: s.id, Issue: key, Kind: record.OutboxKindSupervise}); err != nil {
			t.Fatal(err)
		}
		token := old[s.task].spec.Claim
		pane := rt.current(token)
		if pane == nil || pane == old[s.task] || pane.pid == old[s.task].pid || !pane.running() ||
			pane.spec.Session.RunEpoch != returned.RunEpoch || len(rt.LaunchesOf(token)) != 2 {
			t.Fatalf("ENGINE_CASE_FAIL returned-launch: queued start %d did not launch exactly one current-epoch process for %s: %+v", s.id, s.task, rt.LaunchesOf(token))
		}
		ready, prompts := worker.connect(pane)
		if code, body := worker.ready(ready); code != http.StatusNoContent {
			t.Fatalf("ENGINE_CASE_FAIL returned-receipt: task %s could not receive its returned work: HTTP %d %s", s.task, code, body)
		}
		got := testwait.Receive(t, "the returned worker's first prompt", prompts)
		place, parsed := taskStepOf(got)
		if !parsed || place.task != s.task || place.place != positions[s.task] || len(prompts) != 0 {
			t.Fatalf("ENGINE_CASE_FAIL returned-first-work: task %s received the wrong first work: %q", s.task, got.Message)
		}
		if err := f.w.outbox.runRow(ctx, record.OutboxRow{ID: s.id, Issue: key, Kind: record.OutboxKindSupervise}); err != nil {
			t.Fatal(err)
		}
		if len(rt.LaunchesOf(token)) != 2 || len(prompts) != 0 {
			t.Fatalf("ENGINE_CASE_FAIL returned-retry: retry of start %d started or prompted task %s twice", s.id, s.task)
		}
		t.Logf("task %s received step %d under epoch %d in process %d (was %d)", s.task, place.place, s.epoch, pane.pid, old[s.task].pid)
	}
}

func e6RunStopIDs(t *testing.T, f *e6DaemonFeed, key string) []int64 {
	t.Helper()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	rows, err := f.w.pool.Query(ctx, `select id from outbox where issue=$1 and kind='engine_run_stop' order by id`, key)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func drainE6RunStops(t *testing.T, f *e6DaemonFeed, key string, want int) {
	t.Helper()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	ids := e6RunStopIDs(t, f, key)
	if len(ids) != want {
		t.Fatalf("stop rows = %v; want %d", ids, want)
	}
	for _, id := range ids {
		if err := f.w.outbox.runRow(ctx, record.OutboxRow{ID: id, Issue: key, Kind: record.OutboxKindEngineRunStop}); err != nil {
			t.Fatal(err)
		}
	}
}
