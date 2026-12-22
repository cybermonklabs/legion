package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The cases of this file are what a declared wait's time and its id answer for (v-wait-acceptance
// of Verification v102), each through the daemon's own wait routes on the left rig (newLeftRig):
// the real store, the supervisor and the fake runtime, the workflow and admission the facts apply
// through, the outbox the test drains, and the claim routes on the rig's clock, which each case
// stops once its claims are up, so a deadline moves only when the case moves the clock.

// waitWorker is one phase worker of these cases: its claim, the session its agent registered on
// through the daemon's own route, and the secret that registration issued, which its wait routes
// carry.
type waitWorker struct {
	token   claim.Token
	session string
	secret  string
}

// newWaitRig is the left rig with the supervisor's guards of a declared wait wired as the daemon
// wires them: a send of new work ends a standing wait or is held by it (WaitHolds), and the task of
// a wait's time is sent only while its run, session and declaration stand (WaitTaskCurrent).
func newWaitRig(t *testing.T) *leftRig {
	t.Helper()
	r := newLeftRig(t)
	w := &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, handlers: []intake.Handler{r.engine, r.admission},
		log: quietLogger()}
	r.sup.deps.WaitHolds = w.waitHolds
	r.sup.deps.WaitTaskCurrent = w.waitTaskCurrent
	return r
}

// waitingImplementer records leftRoot implementing at generation 1, holding its slot, and brings
// its implementer up on session through the daemon's own register and ready routes, idle once it
// has worked the task its phase's start gave it (quiesce).
func (r *leftRig) waitingImplementer(session string) waitWorker {
	r.t.Helper()
	r.implementingRecord()
	token := r.launch(leftRoot, leftRoot, claim.RoleImplementer)
	worker := waitWorker{token: token, session: session, secret: r.registersThroughTheAPI(token, session)}
	r.dispatch.lives(session)
	r.runStarts(leftRoot, claim.RoleImplementer)
	r.takeTask(token)
	r.quiesce(token)
	r.openRunOf(token)
	return worker
}

// twoImplementers records leftRoot implementing on a plan of two tasks, each running at its
// implementer's step: a on the role's own agent, implementer, and b on its second agent,
// implementer-2 (record.NameAgents), so that b's claim token is a's with "-2" after it. Each step
// has its stored open run under the claim of its own agent, and each agent comes up on its session
// through the daemon's own register and ready routes, idle once it has worked the task its start
// gave it (quiesce). The plan ends with z, which needs both tasks and never starts, as a plan of
// several tasks does (record.HoldPlanSinks).
func (r *leftRig) twoImplementers(sessionA, sessionB string) (waitWorker, waitWorker) {
	r.t.Helper()
	tokenA := mustClaimToken(r.t, leftRoot, claim.RoleImplementer)
	tokenB := agentClaimToken(r.t, leftRoot, "implementer-2")
	now := r.clock.Now().UTC().Truncate(time.Microsecond)
	implType := record.BuiltinDeployment.Roles[string(claim.RoleImplementer)].Type
	reviewType := record.BuiltinDeployment.Roles[string(claim.RoleReviewer)].Type
	v := record.PlanVersion{Issue: leftRoot, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: now}
	tasks := []record.PlanTask{
		{Issue: leftRoot, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
		{Issue: leftRoot, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
		{Issue: leftRoot, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Task z.", State: record.TaskWaiting, Needs: []string{"a", "b"}},
	}
	steps := []record.PlanStep{
		{Issue: leftRoot, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: implType, Agent: "implementer"},
		{Issue: leftRoot, Generation: 1, Task: "a", Position: 2, Role: string(claim.RoleReviewer), Type: reviewType, Agent: "reviewer"},
		{Issue: leftRoot, Generation: 1, Task: "b", Position: 1, Role: string(claim.RoleImplementer), Type: implType, Agent: "implementer-2"},
		{Issue: leftRoot, Generation: 1, Task: "b", Position: 2, Role: string(claim.RoleReviewer), Type: reviewType, Agent: "reviewer-2"},
		{Issue: leftRoot, Generation: 1, Task: "z", Position: 1, Role: string(claim.RoleReviewer), Type: reviewType, Agent: "reviewer-z"},
	}
	workers := map[string]claim.Token{"a": tokenA, "b": tokenB}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := r.records.Plan(ctx, tx, leftRoot, 1)
		if err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			task, found := stored.TaskOf(id)
			if !found {
				return fmt.Errorf("the plan of %s holds no task %s", leftRoot, id)
			}
			if _, err := r.records.AssignTaskBranch(ctx, tx, task.ID); err != nil {
				return err
			}
			if err := r.records.MoveTask(ctx, tx, task.ID, place, record.TaskRunning); err != nil {
				return err
			}
		}
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: leftRoot, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Project: "LEGION", Tree: leftRoot, Title: "root", Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", Rank: "U", HandedOver: true, LastDispatchSeq: 5}, phase.Implementing); err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			task, _ := stored.TaskOf(id)
			token := workers[id]
			if _, err := r.records.StartRun(ctx, tx, task.ID, place, record.RunStart{Claim: token, StartedAt: now,
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()),
						Task: id, Kind: place.Kind, Step: place.Position, Role: string(claim.RoleImplementer), Type: string(implType),
						Agent: string(token), Generation: 1, StartedAt: &now}
				}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("seed %s implementing on tasks a and b: %v", leftRoot, err)
	}
	holdSlot(r.t, r.pool, leftRoot)
	r.launch(leftRoot, leftRoot, claim.RoleImplementer)
	r.launchAgent(leftRoot, leftRoot, claim.RoleImplementer, tokenB)
	a := waitWorker{token: tokenA, session: sessionA, secret: r.registersThroughTheAPI(tokenA, sessionA)}
	r.dispatch.lives(sessionA)
	b := waitWorker{token: tokenB, session: sessionB, secret: r.registersThroughTheAPI(tokenB, sessionB)}
	r.dispatch.lives(sessionB)
	r.runStarts(leftRoot, claim.RoleImplementer)
	r.takeTask(tokenA)
	r.takeTask(tokenB)
	r.quiesce(tokenA, tokenB)
	r.openRunOf(tokenA)
	r.openRunOf(tokenB)
	return a, b
}

// launchAgent is launch for token, a claim of role named for another agent than the role's own:
// the claim, queued, with a connection registered for its agent, and its agent spawned.
func (r *leftRig) launchAgent(issue, tree string, role claim.Role, token claim.Token) {
	r.t.Helper()
	if _, known := r.conns[token]; !known {
		conn := &leftConn{Conn: fake.NewConn()}
		r.conns[token] = conn
		r.sup.deps.Conns.(*fake.Conns).Register(token, conn)
	}
	if _, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: issue, Role: role,
		State: supervise.StateQueued}, ""); err != nil {
		r.t.Fatalf("create the claim %s: %v", token, err)
	}
	r.must(token, supervise.RequestSpawn{Claim: token})
}

// quiesce runs every outbox row the setup left due, then again past the longest backoff a row
// that waited takes (fault.BackoffMost), so no start of the setup is left to reach a worker during
// the case; each of tokens takes any task that reached it; and it stops the rig's clock. It fails
// the test where a start of leftRoot is still queued.
func (r *leftRig) quiesce(tokens ...claim.Token) {
	r.t.Helper()
	r.drain()
	r.clock.advance(fault.BackoffMost + time.Second)
	r.drain()
	for _, token := range tokens {
		r.takeTask(token)
	}
	if left := r.outboxRows(`select id, kind, issue, payload from outbox where issue = $1 and kind = 'supervise' order by id`, leftRoot); len(left) != 0 {
		r.t.Fatalf("the setup left the supervise rows %+v of %s queued, want none before the case", left, leftRoot)
	}
	r.clock.stop()
}

// runOf is the stored run token's claim works at generation 1, open or ended, as the wait route
// reads it (record.Store.RunOfClaim).
func (r *leftRig) runOf(token claim.Token) record.Run {
	r.t.Helper()
	var run record.Run
	var found bool
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, found, err = r.records.RunOfClaim(ctx, tx, leftRoot, 1, token)
		return err
	}); err != nil {
		r.t.Fatalf("read the run %s works: %v", token, err)
	}
	if !found || run.Claim != token {
		r.t.Fatalf("%s works %+v (found %t), want a run of its own", token, run, found)
	}
	return run
}

// openRunOf is runOf, which must be the claim's own open run of an implementer's step.
func (r *leftRig) openRunOf(token claim.Token) record.Run {
	r.t.Helper()
	run := r.runOf(token)
	if run.Mark != record.RunOpen || run.Role != claim.RoleImplementer {
		r.t.Fatalf("%s works %+v, want its own open run of an implementer's step", token, run)
	}
	return run
}

// declares is w's declaration of a wait on waitingOn until wakeAt through POST
// /legion/v1/claims/wait, which must answer 200 with the wait it recorded.
func (r *leftRig) declares(w waitWorker, waitingOn string, wakeAt time.Time) *api.WaitView {
	r.t.Helper()
	response := r.call(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{ClaimToken: w.token, SessionID: w.session,
		Secret: w.secret, WaitingOn: waitingOn, WakeAt: wakeAt.Format(time.RFC3339Nano)}, "")
	if response.Code != http.StatusOK {
		r.t.Fatalf("%s's declaration of a wait until %s = %d, want 200; body %s", w.token, wakeAt, response.Code, response.Body)
	}
	var answer api.WaitResponse
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		r.t.Fatalf("decode %s's declaration: %v", w.token, err)
	}
	if answer.Wait == nil || answer.Wait.ID == "" {
		r.t.Fatalf("%s's declaration answered %+v, naming no wait", w.token, answer)
	}
	return answer.Wait
}

// news is w's report through POST /legion/v1/claims/wait-news that news reached its session about
// its wait id, which must answer 200.
func (r *leftRig) news(w waitWorker, id string) api.WaitNewsResponse {
	r.t.Helper()
	response := r.call(http.MethodPost, "/legion/v1/claims/wait-news", api.WaitNewsRequest{ClaimToken: w.token, SessionID: w.session,
		Secret: w.secret, WaitID: id}, "")
	if response.Code != http.StatusOK {
		r.t.Fatalf("%s's news of the wait %q = %d, want 200; body %s", w.token, id, response.Code, response.Body)
	}
	var answer api.WaitNewsResponse
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		r.t.Fatalf("decode %s's news of the wait %q: %v", w.token, id, err)
	}
	return answer
}

// owedWait is the standing wait w's owed answer names (POST /legion/v1/claims/owed), nil for none.
func (r *leftRig) owedWait(w waitWorker) *api.WaitView {
	r.t.Helper()
	response := r.call(http.MethodPost, "/legion/v1/claims/owed", api.OwedRequest{ClaimToken: w.token, SessionID: w.session, Secret: w.secret}, "")
	if response.Code != http.StatusOK {
		r.t.Fatalf("%s's owed answer = %d, want 200; body %s", w.token, response.Code, response.Body)
	}
	var told api.OwedResponse
	if err := json.Unmarshal(response.Body.Bytes(), &told); err != nil {
		r.t.Fatalf("decode %s's owed answer: %v", w.token, err)
	}
	return told.Wait
}

// seedWait writes the wait id on w's open run as the declaration writes it (workflow's
// waitDeclared): declared at the clock's moment in w's session, taking the entry its run took, and
// its timer (wait_due) due at wakeAt.
func (r *leftRig) seedWait(w waitWorker, id string, wakeAt time.Time) {
	r.t.Helper()
	run := r.openRunOf(w.token)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutRunWait(ctx, tx, run.Ref, w.token, record.RunWait{ID: id, WaitingOn: "the check " + id + " names",
			WakeAt: wakeAt, DeclaredAt: r.clock.Now(), Session: w.session, TakenEntry: run.Entry.Entry}); err != nil {
			return err
		}
		row, err := record.NewOutboxRow(leftRoot, record.WaitDue{ID: id}, wakeAt)
		if err != nil {
			return err
		}
		return r.records.Enqueue(ctx, tx, row)
	}); err != nil {
		r.t.Fatalf("seed the wait %q on %s's run: %v", id, w.token, err)
	}
}

// waitTimerDue is when the one timer (wait_due) of wait id is due.
func (r *leftRig) waitTimerDue(id string) time.Time {
	r.t.Helper()
	var timers int
	var due *time.Time
	if err := r.pool.QueryRow(r.ctx, `select count(*), min(next_at) from outbox where kind = $1 and payload->>'id' = $2`,
		string(record.OutboxKindWaitDue), id).Scan(&timers, &due); err != nil {
		r.t.Fatalf("read the timer of the wait %q: %v", id, err)
	}
	if timers != 1 || due == nil {
		r.t.Fatalf("the wait %q has %d timers, want one", id, timers)
	}
	return *due
}

// runsTimeOf runs the timer of wait id as the issue's lifecycle lane runs it, once it is the one
// wait_due row due on the rig's clock.
func (r *leftRig) runsTimeOf(id string) {
	r.t.Helper()
	due, err := r.runner.listDue(r.ctx, "", []record.OutboxKind{record.OutboxKindWaitDue}, r.clock.Now().UTC())
	if err != nil {
		r.t.Fatalf("list the due wait timers: %v", err)
	}
	if len(due) != 1 {
		r.t.Fatalf("at %s the due wait timers are %+v, want the one of %q", r.clock.Now(), due, id)
	}
	if payload, err := record.DecodeOutboxPayload(due[0]); err != nil || payload != (record.WaitDue{ID: id}) {
		r.t.Fatalf("the due wait timer is %+v (%v), want the one of %q", payload, err, id)
	}
	if !r.runLifecycle(due[0]) {
		r.t.Fatalf("the timer of %q waited, want it run", id)
	}
}

// waitTimeStarts is every start row the outbox holds of the time of wait id.
func (r *leftRig) waitTimeStarts(id string) []record.OutboxRow {
	r.t.Helper()
	return r.outboxRows(`select id, kind, issue, payload from outbox where kind = 'supervise' and payload->>'waitId' = $1 order by id`, id)
}

// waitTimeText is the line the task of the time of wait id opens with (workflow's waitDue).
func waitTimeText(id string) string { return "The time of your wait " + id + " came." }

// requireWaitStands fails the test unless w's wait id stands after what happened: on w's stored
// run with no end, in w's owed answer, with no task of its time queued, pending or sent.
func (r *leftRig) requireWaitStands(w waitWorker, id, after string) {
	r.t.Helper()
	if run := r.runOf(w.token); run.Wait == nil || run.Wait.ID != id || run.Wait.EndedAt != nil || run.Wait.EndCause != "" {
		r.t.Fatalf("after %s, %s's stored wait is %+v, want %q standing", after, w.token, run.Wait, id)
	}
	if told := r.owedWait(w); told == nil || told.ID != id {
		r.t.Fatalf("after %s, %s's owed answer names the wait %+v, want %q", after, w.token, told, id)
	}
	if starts := r.waitTimeStarts(id); len(starts) != 0 {
		r.t.Fatalf("after %s, the outbox holds the starts %+v of the time of %q, want none", after, starts, id)
	}
	if pending := r.machine(w.token).Claim().Pending; pending != nil && pending.WaitID != "" {
		r.t.Fatalf("after %s, %s holds the task %+v of a wait's time, want none", after, w.token, pending)
	}
	if slices.ContainsFunc(r.conns[w.token].Prompts(), func(p fake.Prompt) bool { return strings.Contains(p.Message, waitTimeText(id)) }) {
		r.t.Fatalf("after %s, %s was sent the task of the time of %q, want nothing", after, w.token, id)
	}
}

// requireTimeCame fails the test unless w's wait id ended at at because its time came, by its
// timer, and the one start that time queued reaches w's claim with the wait's next check.
func (r *leftRig) requireTimeCame(w waitWorker, id string, at time.Time) {
	r.t.Helper()
	if run := r.runOf(w.token); run.Wait == nil || run.Wait.ID != id || run.Wait.EndedAt == nil || !run.Wait.EndedAt.Equal(at) ||
		run.Wait.EndCause != "its time came" || run.Wait.EndedBy != "wait-due:"+id {
		r.t.Fatalf("%s's stored wait is %+v, want %q ended at %s by its timer, its time came", w.token, run.Wait, id, at)
	}
	starts := r.waitTimeStarts(id)
	if len(starts) != 1 {
		r.t.Fatalf("the time of %q queued the starts %+v, want one", id, starts)
	}
	payload, err := record.DecodeOutboxPayload(starts[0])
	if err != nil {
		r.t.Fatalf("decode the start of the time of %q: %v", id, err)
	}
	start, ok := payload.(record.SuperviseRequest)
	if !ok {
		r.t.Fatalf("the row of the time of %q holds %+v, want a start", id, payload)
	}
	target, err := start.ClaimOf("legion", leftRoot)
	if err != nil || start.Op != "start" || target != w.token || start.Role != claim.RoleImplementer || start.WaitID != id ||
		!strings.Contains(start.Task, waitTimeText(id)) {
		r.t.Fatalf("the time of %q queued %+v for %s (%v), want the start of its next check for %s", id, start, target, err, w.token)
	}
}

// requireTimeTaskSent fails the test unless w's claim holds the task of the time of wait id and
// its agent was sent it.
func (r *leftRig) requireTimeTaskSent(w waitWorker, id string) {
	r.t.Helper()
	if pending := r.machine(w.token).Claim().Pending; pending == nil || pending.WaitID != id || !strings.Contains(pending.Task, waitTimeText(id)) {
		r.t.Fatalf("%s holds the task %+v, want the task of the time of %q", w.token, pending, id)
	}
	if !slices.ContainsFunc(r.conns[w.token].Prompts(), func(p fake.Prompt) bool { return strings.Contains(p.Message, waitTimeText(id)) }) {
		r.t.Fatalf("%s was sent %+v, want the task of the time of %q among them", w.token, r.conns[w.token].Prompts(), id)
	}
	if told := r.owedWait(w); told != nil {
		r.t.Fatalf("%s's owed answer names the wait %+v once its time came, want none", w.token, told)
	}
}

// An implementer that waits on its CI run declares, through the daemon's own route, a wait due 30
// seconds after its declaration, under the minute an earlier release asked for. The route takes it
// for the worker's own run: 200, with the declaration and wake times it was given, the wait stored
// on that run and its timer due at the wake time. At 29 seconds on the rig's clock the wait stands
// and nothing of its time reaches the worker. At 30 seconds its timer runs: the wait ends because
// its time came, and the start that time queues gives the worker the task of its next check.
func TestAWaitDueThirtySecondsAfterItsDeclarationIsTakenAndEndsAtItsTime(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t)
	worker := r.waitingImplementer("ses-implementer-thirty")
	run := r.openRunOf(worker.token)
	declared := r.clock.Now()
	wakeAt := declared.Add(30 * time.Second)

	wait := r.declares(worker, "the CI run of the head", wakeAt)

	if !wait.DeclaredAt.Equal(declared) || !wait.WakeAt.Equal(wakeAt) || wait.Claim != worker.token || wait.Task != run.Ref.Task().String() ||
		wait.Attempt != run.Ref.Starts() {
		t.Fatalf("the declaration answered %+v, want a wait on %s's run %v declared at %s until %s", wait, worker.token, run.Ref, declared, wakeAt)
	}
	if stored := r.runOf(worker.token); stored.Ref != run.Ref || stored.Wait == nil || stored.Wait.ID != wait.ID || !stored.Wait.WakeAt.Equal(wakeAt) {
		t.Fatalf("the worker's run after the declaration is %+v, want the wait %s until %s on %v", stored, wait.ID, wakeAt, run.Ref)
	}
	if due := r.waitTimerDue(wait.ID); !due.Equal(wakeAt) {
		t.Fatalf("the timer of %s is due at %s, want its wake time %s", wait.ID, due, wakeAt)
	}
	r.requireWaitStands(worker, wait.ID, "the declaration")

	r.clock.advance(29 * time.Second)
	r.drain()
	r.requireWaitStands(worker, wait.ID, "29 seconds")

	r.clock.advance(time.Second)
	r.runsTimeOf(wait.ID)
	r.requireTimeCame(worker, wait.ID, wakeAt)
	r.drain()
	r.requireTimeTaskSent(worker, wait.ID)
}

// An implementer declares a wait whose wake time had passed a minute before the declaration. The
// route takes it for the worker's own run: 200, the wait stored with the wake time the worker named,
// and its timer due at the declaration. Without the clock moving, the timer runs: the wait ends
// because its time came, and the start it queues gives the worker the task of its next check.
func TestAWaitWhoseTimeHadPassedIsTakenAndIsDueAtOnce(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t)
	worker := r.waitingImplementer("ses-implementer-overdue")
	run := r.openRunOf(worker.token)
	declared := r.clock.Now()
	wakeAt := declared.Add(-time.Minute)

	wait := r.declares(worker, "the review that was due a minute ago", wakeAt)

	if !wait.DeclaredAt.Equal(declared) || !wait.WakeAt.Equal(wakeAt) || wait.Claim != worker.token || wait.Task != run.Ref.Task().String() {
		t.Fatalf("the declaration answered %+v, want a wait on %s's run %v declared at %s until %s", wait, worker.token, run.Ref, declared, wakeAt)
	}
	if stored := r.runOf(worker.token); stored.Ref != run.Ref || stored.Wait == nil || stored.Wait.ID != wait.ID || !stored.Wait.WakeAt.Equal(wakeAt) ||
		stored.Wait.EndedAt != nil {
		t.Fatalf("the worker's run after the declaration is %+v, want the wait %s until %s standing on %v", stored, wait.ID, wakeAt, run.Ref)
	}
	if due := r.waitTimerDue(wait.ID); !due.Equal(declared) {
		t.Fatalf("the timer of %s is due at %s, want the declaration %s: its wake time %s had passed", wait.ID, due, declared, wakeAt)
	}

	r.runsTimeOf(wait.ID)
	r.requireTimeCame(worker, wait.ID, declared)
	r.drain()
	r.requireTimeTaskSent(worker, wait.ID)
}

// A wait whose id holds a slash is matched by its whole id. Implementer a's current wait is
// news/for-a and implementer-2's (b's) is due/for-b, each seeded on its own open run as the
// declaration writes it, timer and all. a's news of news, the part before the slash, and of
// news/for-a/x, the id and more, end nothing; its news of news/for-a ends exactly that wait. At the
// time of due/for-b its timer ends that wait because its time came, and the start it queues gives b
// the task of its next check; a is given nothing of it.
func TestNewsAndTheTimeOfAWaitWhoseIDHoldsASlashEndExactlyThatWait(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t)
	a, b := r.twoImplementers("ses-implementer-a", "ses-implementer-b")
	seeded := r.clock.Now()
	r.seedWait(a, "news/for-a", seeded.Add(time.Hour))
	r.seedWait(b, "due/for-b", seeded.Add(10*time.Minute))

	for _, id := range []string{"news", "news/for-a/x"} {
		if answer := r.news(a, id); answer.Ended {
			t.Fatalf("a's news of %q = %+v, want no wait ended: no wait's whole id is %q", id, answer, id)
		}
		r.requireWaitStands(a, "news/for-a", "a's news of "+id)
	}
	if answer := r.news(a, "news/for-a"); !answer.Ended {
		t.Fatalf("a's news of news/for-a = %+v, want its wait ended", answer)
	}
	if run := r.runOf(a.token); run.Wait == nil || run.Wait.ID != "news/for-a" || run.Wait.EndedAt == nil || !run.Wait.EndedAt.Equal(seeded) ||
		run.Wait.EndCause != "news reached the session" || run.Wait.EndedBy != "news:news/for-a" {
		t.Fatalf("a's stored wait after its news is %+v, want news/for-a ended by that news", run.Wait)
	}
	r.requireWaitStands(b, "due/for-b", "a's news of news/for-a")

	r.clock.advance(10 * time.Minute)
	r.runsTimeOf("due/for-b")
	r.requireTimeCame(b, "due/for-b", seeded.Add(10*time.Minute))
	r.drain()
	r.requireTimeTaskSent(b, "due/for-b")
	if starts := r.waitTimeStarts("news/for-a"); len(starts) != 0 {
		t.Fatalf("the outbox holds the starts %+v of the time of a's ended wait, want none", starts)
	}
	if pending := r.machine(a.token).Claim().Pending; pending != nil && pending.WaitID != "" {
		t.Fatalf("a holds the task %+v of a wait's time, want none", pending)
	}
}

// Two claims of one issue: implementer a and implementer-2 (b), whose token is a's with "-2" after
// it. a's current wait is 2-ci and b's is ci, so a fact id that joined claim and wait id by "-" would
// be one for a's 2-ci and b's ci, and a read that split a key at its last slash would read a's
// 2/ci as b's ci. a's news of ci, b's whole id, and of 2/ci end nothing of b's. The time of a's
// wait ends a's wait alone and queues and sends its task to a alone. a's late news of its own 2-ci
// ends nothing. Through all of it b's wait stands, with no task of its time queued or sent; then
// b's own news of ci ends it: no report of a's spent the fact id of b's.
func TestAnotherClaimsNewsAndTimeEndAndDeliverNothingOfAWaitTheirKeysCouldBeConfusedWith(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t)
	a, b := r.twoImplementers("ses-implementer-a", "ses-implementer-b")
	if string(b.token) != string(a.token)+"-2" {
		t.Fatalf("b's claim is %s, want a's %s with -2 after it", b.token, a.token)
	}
	seeded := r.clock.Now()
	r.seedWait(a, "2-ci", seeded.Add(10*time.Minute))
	r.seedWait(b, "ci", seeded.Add(time.Hour))

	for _, id := range []string{"ci", "2/ci"} {
		if answer := r.news(a, id); answer.Ended {
			t.Fatalf("a's news of %q = %+v, want no wait ended: a holds no wait %q", id, answer, id)
		}
		r.requireWaitStands(b, "ci", "a's news of "+id)
		r.requireWaitStands(a, "2-ci", "a's news of "+id)
	}

	r.clock.advance(10 * time.Minute)
	r.runsTimeOf("2-ci")
	r.requireTimeCame(a, "2-ci", seeded.Add(10*time.Minute))
	r.drain()
	r.requireTimeTaskSent(a, "2-ci")
	r.requireWaitStands(b, "ci", "the time of a's wait")

	if answer := r.news(a, "2-ci"); answer.Ended {
		t.Fatalf("a's late news of its own 2-ci = %+v, want nothing ended: its time ended it", answer)
	}
	r.requireWaitStands(b, "ci", "a's late news of 2-ci")

	if answer := r.news(b, "ci"); !answer.Ended {
		t.Fatalf("b's news of its own ci = %+v, want its wait ended: a report of a's spent its fact id", answer)
	}
	if run := r.runOf(b.token); run.Wait == nil || run.Wait.ID != "ci" || run.Wait.EndedAt == nil ||
		run.Wait.EndCause != "news reached the session" || run.Wait.EndedBy != "news:ci" {
		t.Fatalf("b's stored wait after its news is %+v, want ci ended by that news", run.Wait)
	}
}
