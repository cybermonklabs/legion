package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	vSilenceIssue = "LEGION-421"
	vSilencePod   = "5e2a7c19-3d84-4b6f-a0c2-8f1e9d47b356"
)

func (r *fleetRig) pluginAsksTask(issue string, role claim.Role, secret string) (int, claimTaskAnswer) {
	return r.pluginTaskRequest(issue, role, secret, "")
}

func (r *fleetRig) pluginCarried(issue string, role claim.Role, secret, carried string) (int, claimTaskAnswer) {
	return r.pluginTaskRequest(issue, role, secret, carried)
}

func (r *fleetRig) pluginTaskRequest(issue string, role claim.Role, secret, carried string) (int, claimTaskAnswer) {
	r.t.Helper()
	c := r.claimOf(issue, role)
	body, err := json.Marshal(api.ClaimTaskRequest{ClaimToken: c.Token, SessionID: c.Session, Secret: secret, Carried: carried})
	if err != nil {
		r.t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/legion/v1/claims/task", bytes.NewReader(body))
	request.Header.Set("Legion-Plugin-Contract", strconv.Itoa(api.DaemonAPIVersion()))
	recorder := httptest.NewRecorder()
	r.api.ServeHTTP(recorder, request)
	var answer claimTaskAnswer
	if recorder.Code == http.StatusOK {
		decoder := json.NewDecoder(recorder.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&answer); err != nil {
			r.t.Fatalf("decode the task answer: %v", err)
		}
	}
	return recorder.Code, answer
}

func (r *fleetRig) daemonWorkflow() *workflow.Engine {
	r.t.Helper()
	engine := workflow.New(r.records, workflow.Config{Project: podUpdateProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: r.clock.Now, TaskPluginFloor: api.TaskPluginFloor()}, quietLogger(), workflowtest.Core)
	r.api = api.NewServer("127.0.0.1", 0, api.Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: r.sup, Project: podUpdateProject, DispatchProject: "LEGION", PluginRelaunchable: true,
		Pool: r.pool, Handlers: []intake.Handler{engine}, Completions: completionRunner(r.pool, engine), Record: r.records,
		Grants: r.grants, Log: quietLogger(), Dispatch: r.handoffs, Now: r.clock.Now,
	}).Handler
	r.s.olderPluginTasks = (&workflowRuntime{pool: r.pool, records: r.records, dispatchProject: "LEGION", log: quietLogger(),
		engine: engine, handlers: []intake.Handler{engine}}).olderPluginTasks
	return engine
}

func (r *fleetRig) seedQuietWorker(secret string) {
	r.t.Helper()
	role := claim.RoleImplementer
	token := mustClaimToken(r.t, vSilenceIssue, role)
	capability := sha256.Sum256([]byte(secret))
	seedWorkflowTree(r.t, r.pool.Config().ConnString(), podUpdateProject, record.Issue{
		Key: vSilenceIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: vSilenceIssue, Title: "The quiet worker", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U",
	}, supervise.Claim{
		Token: token, Project: podUpdateProject, Tree: vSilenceIssue, Issue: vSilenceIssue, Role: role,
		Generation: 1, State: supervise.StateReady, PluginContract: api.DaemonAPIVersion(),
		Session: "ses_" + vSilenceIssue + "_" + string(role), SessionFile: "/sessions/" + vSilenceIssue + "-" + string(role) + ".jsonl",
		CapabilityHash: capability[:], ServingGeneration: 1, GivenEntry: silenceEntry,
		Locator: podUpdateLocator(token, vSilenceIssue, vSilencePod),
	})
	stored, err := r.sup.IssueClaims(r.ctx, vSilenceIssue)
	if err != nil {
		r.t.Fatalf("read the seeded claims of %s: %v", vSilenceIssue, err)
	}
	if _, err := r.sup.restore(r.ctx, stored); err != nil {
		r.t.Fatalf("restore the claims of %s: %v", vSilenceIssue, err)
	}
	conn := fake.NewConn()
	r.sup.deps.Conns.(*fake.Conns).Register(token, conn)
	r.tokens[fleetClaim{issue: vSilenceIssue, role: role}] = token
	r.workers[token] = conn
	r.pods[vSilenceIssue] = vSilencePod
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: vSilenceIssue, Role: role, Claim: token}); err != nil {
			return err
		}
		_, err := recordtest.SeedEntry(ctx, tx, r.records, vSilenceIssue, role, record.RunEntry{Entry: silenceEntry, Task: silenceEntryTask}, fleetStart)
		return err
	}); err != nil {
		r.t.Fatalf("record the phase row and the entry of %s's %s: %v", vSilenceIssue, role, err)
	}
}

func (r *fleetRig) orphanSweepPasses() {
	r.t.Helper()
	r.s.plan.orphanSweep = 10 * time.Millisecond
	before := len(r.rt.CallsOf("ReconcileOrphans"))
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		r.s.reconcileOrphans(pg.Worker(ctx, pg.ClassSupervise))
	}()
	testwait.Eventually(r.t, "two whole passes of the orphan sweep", func() bool {
		return len(r.rt.CallsOf("ReconcileOrphans")) >= before+3
	})
	cancel()
	<-stopped
}

func (r *fleetRig) superviseRequestsOf(issue string) []record.SuperviseRequest {
	r.t.Helper()
	var requests []record.SuperviseRequest
	for _, row := range r.rows(record.OutboxKindSupervise) {
		if issue != "" && row.Issue != issue {
			continue
		}
		var request record.SuperviseRequest
		if err := json.Unmarshal(row.Payload, &request); err != nil {
			r.t.Fatalf("decode supervise row %d: %v", row.ID, err)
		}
		requests = append(requests, request)
	}
	return requests
}

func (r *fleetRig) storedClaimOf(issue string, role claim.Role) supervise.Claim {
	r.t.Helper()
	token := r.token(issue, role)
	stored, err := r.sup.LiveClaims(r.ctx)
	if err != nil {
		r.t.Fatalf("read the live claims: %v", err)
	}
	for _, c := range stored {
		if c.Token == token {
			return c
		}
	}
	r.t.Fatalf("the store holds no claim %s of %s's %s", token, issue, role)
	return supervise.Claim{}
}

func (r *fleetRig) declareWaitOn(issue string, role claim.Role, id string, wakeAt time.Time) record.Run {
	r.t.Helper()
	c := r.claimOf(issue, role)
	stood := readIssue(r.t, r.pool, issue)
	if stood == nil {
		r.t.Fatalf("%s is not recorded", issue)
	}
	var run record.Run
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		found, ok, err := r.records.RunOfClaim(ctx, tx, issue, stood.Generation, c.Token)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("the claim %s works no run of %s", c.Token, issue)
		}
		run = found
		return r.records.PutRunWait(ctx, tx, run.Ref, c.Token, record.RunWait{ID: id, WaitingOn: "the check result",
			Session: c.Session, TakenEntry: run.Entry.Entry, DeclaredAt: r.clock.Now(), WakeAt: wakeAt})
	}); err != nil {
		r.t.Fatalf("declare a wait on the run of %s's %s: %v", issue, role, err)
	}
	return run
}

func (r *fleetRig) endWaitOn(run record.Run, id string) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		ended, err := r.records.EndRunWait(ctx, tx, run.Ref, id, "news", "test-news", r.clock.Now())
		if err == nil && !ended {
			err = fmt.Errorf("the wait %s was not standing", id)
		}
		return err
	}); err != nil {
		r.t.Fatalf("end the wait %s: %v", id, err)
	}
}
