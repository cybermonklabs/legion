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

// v-silence-sweep's deterministic half, over one daemon: real machines over a real Postgres, the
// runtime faked, the daemon's own HTTP handler and workflow engine, on a clock the test moves.
//
//   - The planner of LEGION-420 takes the first card in a turn. Envoy stores the planner's next
//     card, but no turn takes it before the daemon's wait expires. The claim holds that task.
//     The implementer of LEGION-421 took its entry's work, took a turn and fell silent: it holds
//     no task and owes its phase, the agent the deleted silence sweep sent its task again.
//   - Past the former silence deadline (worker_silence_minutes, the shipped thirty minutes), two
//     whole passes of the orphan sweep, which carries each of supervision's own sweeps, queue no
//     start and publish no task to either.
//   - The planner's plugin asks POST /legion/v1/claims/task as the plugin calls it, with its
//     claim, session and the secret its registration issued, and is answered the stored request:
//     the dropped task with the same delivery ID and no launch. The turn its plugin starts takes
//     the task and completes the phase. The daemon sends no second card.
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
	rig.handle(planned, planner, supervise.RequestDeliver{Claim: plannerToken, Task: "Plan " + planned + ".", ID: first, Phase: phase.Planning, Generation: 1})
	rig.sent(planned, planner)
	sent := rig.published(planned, planner)
	if len(sent) != 1 || sent[0].DeliveryID != first || sent[0].EventID == "" {
		t.Fatalf("Envoy published %+v to the planner, want one stored card for %s", sent, first)
	}
	rig.handle(planned, planner, supervise.StreamCardTaken{Claim: plannerToken, EventID: sent[0].EventID})
	rig.handle(planned, planner, supervise.StreamTurnStart{Claim: plannerToken})
	if c := rig.claimOf(planned, planner); c.Pending == nil || c.Pending.ID != first || c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the planner's first turn left it holding %+v, want %s confirmed by it", c.Pending, first)
	}
	rig.handle(planned, planner, workedAnswered(plannerToken, rig.claimOf(planned, planner).Generation))
	rig.handle(planned, planner, supervise.StreamTurnEnd{Claim: plannerToken})
	if c := rig.claimOf(planned, planner); c.State != supervise.StateIdle || c.Pending != nil {
		t.Fatalf("the planner once its first turn ended = %s holding %+v, want it idle with %s retired", c.State, c.Pending, first)
	}
	rig.handle(planned, planner, supervise.RequestDeliver{Claim: plannerToken, Task: "Plan " + planned + " again: the plan must name its tests.",
		ID: later, Phase: phase.Planning, Generation: 1})
	rig.sent(planned, planner)
	sent = rig.published(planned, planner)
	if len(sent) != 2 || sent[1].DeliveryID != later || sent[1].EventID == "" || sent[1].DedupeKey == "" {
		t.Fatalf("Envoy published %+v to the planner, want a stored card for %s followed by one for %s", sent, first, later)
	}
	dropped := sent[1]
	if c := rig.claimOf(planned, planner); c.Pending == nil || c.Pending.ID != later || c.Pending.EventID != dropped.EventID ||
		c.Pending.PublishedGeneration != c.Generation || !c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the planner holds %+v, want its current-generation publication of card %s, not yet taken", c.Pending, dropped.EventID)
	}
	if status, answer := rig.pluginAsksTask(planned, planner, plannerSecret); status != http.StatusOK || answer != (claimTaskAnswer{}) {
		t.Fatalf("claims/task while card %s can still arrive = %d %+v, want 200 and no task", dropped.EventID, status, answer)
	}
	if fired := rig.clock.fireKind(supervise.TimerTurn); fired != 1 {
		t.Fatalf("fired %d waits for a card take, want the one armed by publication of %s", fired, dropped.EventID)
	}
	rig.sent(planned, planner)
	if c := rig.claimOf(planned, planner); c.Pending == nil || c.Pending.ID != later || !c.Pending.ConfirmedAt.IsZero() ||
		(c.State != supervise.StateReady && c.State != supervise.StateIdle) {
		t.Fatalf("the planner after the wait for its turn ran out = %s holding %+v, want between turns, %s pending, unconfirmed", c.State, c.Pending, later)
	}
	afterLapse := rig.published(planned, planner)
	for _, attempt := range afterLapse[len(sent):] {
		if attempt.EventID != "" || attempt.DeliveryID != later || attempt.DedupeKey != dropped.DedupeKey || attempt.Holder != dropped.Holder {
			t.Fatalf("publication after the timer lapsed = %+v, want only deduplicated attempts for card %s", attempt, dropped.EventID)
		}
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
	rig.sent(planned, planner)
	rig.sent(quiet, implementer)
	if queued := rig.superviseRequestsOf(""); len(queued) != 0 {
		t.Fatalf("past the former silence deadline the daemon queued %+v, want no start: the daemon sends no task on its own because an agent is silent", queued)
	}
	if got := rig.published(planned, planner); len(got) != len(afterLapse) {
		t.Fatalf("past the former silence deadline Envoy published %+v to the planner, want no attempts after %+v", got, afterLapse)
	}
	if got := rig.published(quiet, implementer); len(got) != 0 {
		t.Fatalf("past the former silence deadline Envoy published %+v to the implementer, want nothing", got)
	}

	launches := len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume"))
	status, answer := rig.pluginAsksTask(planned, planner, plannerSecret)
	if status != http.StatusOK || answer.Task != dropped.Message || answer.DeliveryID != later {
		t.Fatalf("claims/task for the planner = %d %+v, want 200 with the text card %s carried, %q, and the same delivery %s",
			status, answer, dropped.EventID, dropped.Message, later)
	}
	if got := len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume")); got != launches {
		t.Fatalf("the answer to the planner's ask launched %d processes, want none", got-launches)
	}
	rig.handle(planned, planner, aliveObservation(rig.machineOf(planned, planner)))
	rig.sent(planned, planner)
	if got := rig.published(planned, planner); len(got) != len(afterLapse) {
		t.Fatalf("the sweep caused another publication after the answer: before %+v, after %+v", afterLapse, got)
	}
	if status, carried := rig.pluginCarried(planned, planner, plannerSecret, later); status != http.StatusOK || carried != (claimTaskAnswer{}) {
		t.Fatalf("the planner's plugin telling claims/task it carries %s = %d %+v, want 200 and no task", later, status, carried)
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
	if got := rig.published(planned, planner); len(got) != len(afterLapse) {
		t.Fatalf("the recovered turn caused another publication: before %+v, after %+v", afterLapse, got)
	}

	const wait = "wait-check"
	run := rig.declareWaitOn(quiet, implementer, wait, rig.clock.Now().Add(2*time.Hour))
	if status, answer := rig.pluginAsksTask(quiet, implementer, implementerSecret); status != http.StatusOK || answer != (claimTaskAnswer{}) {
		t.Fatalf("the implementer whose wait stands asked claims/task and was answered %d %+v, want 200 and no task before the time it named", status, answer)
	}
	rig.clock.advance(time.Hour)
	rig.orphanSweepPasses()
	rig.sent(quiet, implementer)
	if queued := rig.superviseRequestsOf(quiet); len(queued) != 0 {
		t.Fatalf("the daemon queued %+v for %s while its implementer's wait stands, want no start before the time it named", queued, quiet)
	}
	if got := rig.published(quiet, implementer); len(got) != 0 {
		t.Fatalf("Envoy published %+v to the implementer while its wait stands, want nothing before the time it named", got)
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
