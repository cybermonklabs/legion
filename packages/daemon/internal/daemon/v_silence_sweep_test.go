package daemon

// The daemon sends no task on its own because an agent is silent, and the Legion plugin's ask
// recovers a task its agent missed (dispatch://INFRA-3570, R42 of its spec; its verification
// v-silence-sweep).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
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
	// vSilenceIssue is the issue of the quiet worker, implementing, beside the fleet rig's own
	// issues; vSilencePod is the pod its implementer runs in.
	vSilenceIssue = "LEGION-421"
	vSilencePod   = "5e2a7c19-3d84-4b6f-a0c2-8f1e9d47b356"
)

// pluginAsksTask is the Legion plugin of issue's role asking the daemon's own route for its
// agent's task as the plugin asks it (packages/pi-shared's daemon client): the claim, the session
// the claim records and the secret its registration issued, under the plugin contract it states,
// this daemon's. It answers the status, and the answer, read strictly, where the status is 200.
func (r *fleetRig) pluginAsksTask(issue string, role claim.Role, secret string) (int, claimTaskAnswer) {
	return r.pluginTaskRequest(issue, role, secret, "")
}

// pluginCarried is the same plugin telling the route that the turn it starts next carries the
// asked delivery carried (api.ClaimTaskRequest.Carried, supervise.Machine.AskCarried): a turn the
// plugin starts names no delivery itself, so this word is what confirms an asked delivery.
func (r *fleetRig) pluginCarried(issue string, role claim.Role, secret, carried string) (int, claimTaskAnswer) {
	return r.pluginTaskRequest(issue, role, secret, carried)
}

// pluginTaskRequest posts the plugin's claims/task request, with carried where it names one.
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

// v-silence-sweep's deterministic half, over one daemon: real machines over a real Postgres, the
// runtime faked, the daemon's own HTTP handler and workflow engine, on a clock the test moves.
//
//   - The planner of LEGION-420 takes its first work, its start prompt, in a turn. Its next
//     delivery is the one dropped: Oh My Pi acknowledges the prompt and no turn takes it, and the
//     claim sits between turns holding that task.
//     The implementer of LEGION-421 took its entry's work, took a turn and fell silent: it holds
//     no task and owes its phase, the agent the deleted silence sweep sent its task again.
//   - Past the former silence deadline (worker_silence_minutes, the shipped thirty minutes), two
//     whole passes of the orphan sweep, which carries each of supervision's own sweeps, queue no
//     start and send no prompt to either.
//   - The planner's plugin asks POST /legion/v1/claims/task as the plugin calls it, with its
//     claim, session and the secret its registration issued, and is answered the stored request:
//     the dropped task with its delivery id, with no plan read and no launch. The turn its plugin
//     starts takes the task and completes the phase, and the daemon sends no second prompt of it.
//   - The implementer declares a wait of two hours. Before that time its ask is answered no task
//     and nothing is sent to it, sweep after sweep. Once the wait ends, the same ask is answered
//     its step's resume task: the wait was what held it back, and the record owes this agent the
//     task the deleted sweep would have sent it.
//
// Its controls (v125 of v-silence-sweep): the task route answering every ask no task, past the
// former deadline, leaves the planner with no task and fails its recovery (vsil-ctl1); that, with
// the deleted sweep restored for the quiet implementer (through the boot's older-plugin task
// applier, supervision.olderPluginTasks), sends that agent its task, and fails the deadline's
// check of no unasked start (vsil-ctl2).
func TestNoTaskGoesUnaskedPastTheFormerSilenceDeadline(t *testing.T) {
	t.Parallel()
	planned, planner := fleetIssueB, claim.RolePlanner
	quiet, implementer := vSilenceIssue, claim.RoleImplementer
	rig := newFleetRig(t,
		fleetIssue{key: planned, phase: phase.Planning, pod: fleetPodB, roles: []claim.Role{claim.RoleArchitect, planner}})
	engine := rig.daemonWorkflow()
	const plannerSecret, implementerSecret = "the planner's secret", "the implementer's secret"
	rig.registerSecret(planned, planner, plannerSecret)
	rig.seedQuietWorker(implementerSecret)

	const first, later = "outbox:1", "outbox:2"
	plannerToken := rig.token(planned, planner)
	// The session's first work is its start prompt, and a turn takes it.
	rig.handle(planned, planner, supervise.RequestDeliver{Claim: plannerToken, Task: "Plan " + planned + ".", ID: first, Phase: phase.Planning, Generation: 1})
	rig.sent(planned, planner)
	rig.handle(planned, planner, supervise.StreamTurnStart{Claim: plannerToken})
	if c := rig.claimOf(planned, planner); c.Pending == nil || c.Pending.ID != first || c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the planner's first turn left it holding %+v, want %s confirmed by it", c.Pending, first)
	}
	rig.handle(planned, planner, supervise.StreamTurnEnd{Claim: plannerToken})
	if c := rig.claimOf(planned, planner); c.State == supervise.StateWorking || c.Pending == nil || c.Pending.ID != first || c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the planner once its first turn ended = %s holding %+v, want it between turns, %s still held as the task its turn took", c.State, c.Pending, first)
	}
	// Its next authorized request is the delivery that is dropped. It takes the place of the task
	// the turn took (supervise's TestANewerTaskTakesThePlaceOfOneATurnHasTaken), Oh My Pi
	// acknowledges its prompt, and no turn takes it.
	rig.handle(planned, planner, supervise.RequestDeliver{Claim: plannerToken, Task: "Plan " + planned + " again: the plan must name its tests.",
		ID: later, Phase: phase.Planning, Generation: 1})
	rig.sent(planned, planner)
	sent := rig.prompts(planned, planner)
	if len(sent) != 2 || sent[0].DeliveryID != first || sent[1].DeliveryID != later {
		t.Fatalf("the daemon sent the planner %+v, want the start prompt of %s and then one prompt of %s", sent, first, later)
	}
	if fired := rig.clock.fireKind(supervise.TimerTurn); fired != 1 {
		t.Fatalf("fired %d waits for the later prompt's turn, want the one its acknowledgement armed", fired)
	}
	if c := rig.claimOf(planned, planner); c.Pending == nil || c.Pending.ID != later || !c.Pending.ConfirmedAt.IsZero() ||
		(c.State != supervise.StateReady && c.State != supervise.StateIdle) {
		t.Fatalf("the planner after the wait for its turn ran out = %s holding %+v, want between turns, %s pending, unconfirmed", c.State, c.Pending, later)
	}

	implementerToken := rig.token(quiet, implementer)
	rig.handle(quiet, implementer, supervise.StreamTurnStart{Claim: implementerToken})
	rig.handle(quiet, implementer, supervise.StreamTurnEnd{Claim: implementerToken})
	testwait.Eventually(t, "the implementer's turn to end", func() bool {
		return rig.claimOf(quiet, implementer).State != supervise.StateWorking
	})

	rig.clock.advance(podUpdateSilence + time.Minute)
	if c := rig.storedClaimOf(quiet, implementer); (c.State != supervise.StateReady && c.State != supervise.StateIdle) || supervise.HoldsTask(c.Pending) ||
		!workflow.PastBound(c.Step.LastStep(), rig.s.cfg.WorkerSilence, rig.clock.Now()) {
		t.Fatalf("the implementer as the store holds it = %s holding %+v, its last step at %s, want it between turns holding no task, past the former silence deadline of %s at %s",
			c.State, c.Pending, c.Step.LastStep(), rig.s.cfg.WorkerSilence, rig.clock.Now())
	}
	rig.orphanSweepPasses()
	if queued := rig.superviseRequestsOf(""); len(queued) != 0 {
		t.Fatalf("past the former silence deadline the daemon queued %+v, want no start: the daemon sends no task on its own because an agent is silent", queued)
	}
	if got := rig.prompts(planned, planner); len(got) != 2 {
		t.Fatalf("past the former silence deadline the daemon sent the planner %+v, want the start prompt and the dropped later prompt alone", got)
	}
	if got := rig.prompts(quiet, implementer); len(got) != 0 {
		t.Fatalf("past the former silence deadline the daemon sent the implementer %+v, want nothing", got)
	}

	// The answer is the stored request with the same attempt identity, its delivery id: no plan
	// read and no other launch (D3 of the task route).
	launches := len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume"))
	status, answer := rig.pluginAsksTask(planned, planner, plannerSecret)
	if status != http.StatusOK || answer.Task != sent[1].Message || answer.DeliveryID != later {
		t.Fatalf("the planner's plugin asking claims/task was answered %d %+v, want 200 with the text the dropped prompt carried, %q, and the delivery %s",
			status, answer, sent[1].Message, later)
	}
	if got := len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume")); got != launches {
		t.Fatalf("the answer to the planner's ask launched %d processes, want none", got-launches)
	}
	rig.handle(planned, planner, aliveObservation(rig.machineOf(planned, planner)))
	rig.sent(planned, planner)
	if got := rig.prompts(planned, planner); len(got) != 2 {
		t.Fatalf("the daemon sent the planner %+v by the sweep's finding after the answer, want the two prompts alone", got)
	}
	// The plugin tells the route that the turn it starts carries the asked delivery (carried), as
	// the real plugin does, and the turn it starts names no delivery itself (shimwire's AgentStart
	// carries a delivery id only on the shim's replay of a start it already saw): the carried word
	// is what confirms the asked delivery.
	if status, _ := rig.pluginCarried(planned, planner, plannerSecret, later); status != http.StatusOK {
		t.Fatalf("the planner's plugin telling claims/task it carries %s = %d, want 200", later, status)
	}
	rig.handle(planned, planner, supervise.StreamTurnStart{Claim: plannerToken})
	if c := rig.claimOf(planned, planner); c.Pending == nil || c.Pending.ID != later || c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the turn the plugin started left the planner holding %+v, want %s confirmed by it", c.Pending, later)
	}
	if status, body := rig.complete(planned, planner, "planned"); status != http.StatusOK {
		t.Fatalf("the planner's completion in that turn = %d %s, want 200", status, body)
	}
	if moved := readIssue(t, rig.pool, planned); moved == nil || moved.Phase != phase.Implementing {
		t.Fatalf("%s after the planner's completion = %+v, want it moved on to implementing", planned, moved)
	}
	rig.handle(planned, planner, supervise.StreamTurnEnd{Claim: plannerToken})
	if c := rig.claimOf(planned, planner); c.Pending != nil || c.State == supervise.StateWorking {
		t.Fatalf("the planner once its turn ended = %s holding %+v, want the task retired at the turn's end", c.State, c.Pending)
	}
	rig.sent(planned, planner)
	if got := rig.prompts(planned, planner); len(got) != 2 {
		t.Fatalf("the daemon sent the planner %+v by the end of its turn, want the two prompts alone", got)
	}

	const wait = "wait-check"
	run := rig.declareWaitOn(quiet, implementer, wait, rig.clock.Now().Add(2*time.Hour))
	if status, answer := rig.pluginAsksTask(quiet, implementer, implementerSecret); status != http.StatusOK || answer != (claimTaskAnswer{}) {
		t.Fatalf("the implementer whose wait stands asked claims/task and was answered %d %+v, want 200 and no task before the time it named", status, answer)
	}
	rig.clock.advance(time.Hour)
	rig.orphanSweepPasses()
	if queued := rig.superviseRequestsOf(quiet); len(queued) != 0 {
		t.Fatalf("the daemon queued %+v for %s while its implementer's wait stands, want no start before the time it named", queued, quiet)
	}
	if got := rig.prompts(quiet, implementer); len(got) != 0 {
		t.Fatalf("the daemon sent the implementer %+v while its wait stands, want nothing before the time it named", got)
	}
	if status, answer := rig.pluginAsksTask(quiet, implementer, implementerSecret); status != http.StatusOK || answer != (claimTaskAnswer{}) {
		t.Fatalf("the implementer whose wait stands an hour on asked claims/task and was answered %d %+v, want 200 and no task before the time it named", status, answer)
	}

	rig.endWaitOn(run, wait)
	want := resumeTaskOf(t, rig.pool, engine, quiet)
	if status, answer := rig.pluginAsksTask(quiet, implementer, implementerSecret); status != http.StatusOK || answer.Task != want || answer.DeliveryID != "" {
		t.Fatalf("the implementer whose wait ended asked claims/task and was answered %d %+v, want 200 with its step's resume task %q and no delivery", status, answer, want)
	}
}

// daemonWorkflow builds the workflow engine as the daemon configures it
// (workflow_configuration.go): the rig's steps and repositories, on the rig's clock, with the
// plugin floor a phase worker's task needs (api.TaskPluginFloor). The rig then serves the daemon's
// HTTP handler over it as daemon_api.go wires it, the task route answered from the record
// (Options.ClaimTasks) beside the completion route, on the rig's clock; its supervision applies
// the boot's older-plugin task facts through it as workflowRuntime.attach wires them
// (supervision.olderPluginTasks); and it reads the shipped worker_silence_minutes
// (podUpdateSilence), which the daemon keeps for readers that send no task.
func (r *fleetRig) daemonWorkflow() *workflow.Engine {
	r.t.Helper()
	engine := workflow.New(r.records, workflow.Config{Project: podUpdateProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: r.clock.Now, TaskPluginFloor: api.TaskPluginFloor()}, quietLogger(), workflowtest.Core)
	r.api = api.NewServer("127.0.0.1", 0, api.Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: r.sup, Project: podUpdateProject, DispatchProject: "LEGION", PluginRelaunchable: true,
		Pool: r.pool, Handlers: []intake.Handler{engine}, Completions: completionRunner(r.pool, engine), Record: r.records,
		Grants: r.grants, Log: quietLogger(), Dispatch: r.handoffs, ClaimTasks: engine, Now: r.clock.Now,
	}).Handler
	r.s.cfg.WorkerSilence = podUpdateSilence
	r.s.olderPluginTasks = (&workflowRuntime{pool: r.pool, records: r.records, dispatchProject: "LEGION", log: quietLogger(),
		engine: engine, handlers: []intake.Handler{engine}}).olderPluginTasks
	return engine
}

// seedQuietWorker seeds vSilenceIssue, implementing in a pod of its own, with an implementer that
// has taken the work of its run's entry silenceEntry and retired it, as every phase worker given
// its phase's work and taken it has (no_silence_task_test.go's silentWorker), registered on this
// daemon's contract with the capability its registration issued secret for. It restores the claim
// as the boot does and records the phase row and the run of its entry.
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

// orphanSweepPasses runs the daemon's orphan sweep (reconcileOrphans), each pass of which carries
// supervision's own sweeps over the claims it read (the stale-plugin refresh, the update rounds,
// the stalled-turn backstop, and before this release the silence sweep), on a period a test can
// wait out, at the rig's clock, for two whole passes, and stops it. Each pass asks the runtime to
// reconcile its orphans before anything else, so the third such call comes after two passes have
// run to their end.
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

// superviseRequestsOf is every supervise row queued for issue, decoded, oldest first; "" reads
// every issue's.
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

// storedClaimOf is the claim of issue's role as the store holds it, read as the orphan sweep reads
// its claims (store.LiveClaims, sweepClaims): a turn's start is written there alone, through the
// store's narrow step call (supervise's putStep), so the claim its machine holds does not carry it.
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

// declareWaitOn records a wait id that the claim of issue's role declared on its own open run,
// waking at wakeAt (record.RunWait, which the task route reads), and answers that run.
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

// endWaitOn ends the wait id declared on run, as news the agent waited for ends it.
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
