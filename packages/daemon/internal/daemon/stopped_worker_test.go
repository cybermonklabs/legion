package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const stopTickInterval = 20 * time.Millisecond

func stoppedWorkerDaemon(t *testing.T) (*store.Pool, config.Config, overrides, *fake.Runtime) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.ControllerWakeInterval = stopTickInterval
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.controllerFirstWake = stopTickInterval
	return pool, cfg, o, rt
}

func controllerTicks(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var ticks int
	if err := pool.QueryRow(context.Background(),
		`select count(*) from processed_events where source = 'controller'`).Scan(&ticks); err != nil {
		t.Fatalf("count the controller ticks the daemon applied: %v", err)
	}
	return ticks
}

func passed(t *testing.T, pool *store.Pool, what string) {
	t.Helper()
	ticks := controllerTicks(t, pool)
	testwait.Eventually(t, "three admission passes "+what, func() bool {
		return controllerTicks(t, pool) >= ticks+3
	})
}

func startRowsOf(t *testing.T, pool *store.Pool, issue string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select coalesce(payload->>'role', ''), coalesce(payload->>'phase', ''),
		coalesce(payload->>'needsSlot', 'false') from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' order by id`, issue)
	if err != nil {
		t.Fatalf("read the starts %s still owes its workers: %v", issue, err)
	}
	defer rows.Close()
	var owed []string
	for rows.Next() {
		var role, stands, needsSlot string
		if err := rows.Scan(&role, &stands, &needsSlot); err != nil {
			t.Fatalf("read the starts %s still owes its workers: %v", issue, err)
		}
		owed = append(owed, role+" "+stands+" needsSlot="+needsSlot)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the starts %s still owes its workers: %v", issue, err)
	}
	return owed
}

func launchesOf(rt *fake.Runtime, token claim.Token) []fake.Call {
	launches := resumesOf(rt, token)
	for _, call := range rt.CallsOf("Spawn") {
		if call.Spec.Claim == token {
			launches = append(launches, call)
		}
	}
	return launches
}

func nothingStartedTheWorker(t *testing.T, pool *store.Pool, rt *fake.Runtime, issue string, token claim.Token, before int, when string) {
	t.Helper()
	if owed := startRowsOf(t, pool, issue); len(owed) != 0 {
		t.Fatalf("%s %s owes the start rows %v, want none: the operator stopped that worker, so no admission pass writes its phase a start again",
			when, issue, owed)
	}
	if launches := launchesOf(rt, token); len(launches) != before {
		t.Fatalf("%s the runtime was asked for %d launches of %s, want the %d it had been asked for before the stop: a stopped worker is not launched again",
			when, len(launches), token, before)
	}
}

func theOperatorStops(t *testing.T, d *daemon, token claim.Token) {
	t.Helper()
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("the operator's stop of %s = %d; body %s; want 200, the stop made", token, status, body)
	}
	if state := d.claim(token).State; state != string(supervise.StateRetired) {
		t.Fatalf("%s reads %s straight after the stop, want %s: the stop route ends the claim", token, state, supervise.StateRetired)
	}
}

func stopTheWorker(t *testing.T, pool *store.Pool, rt *fake.Runtime, d *daemon, issue string, token claim.Token) int {
	t.Helper()
	launches := len(launchesOf(rt, token))
	passed(t, pool, "before the stop")
	nothingStartedTheWorker(t, pool, rt, issue, token, launches, "before the stop")
	theOperatorStops(t, d, token)
	passed(t, pool, "after the stop")
	nothingStartedTheWorker(t, pool, rt, issue, token, launches, "three passes after the stop")
	return launches
}

func outOfTheLine(t *testing.T, d *daemon, issue, when string) {
	t.Helper()
	state := d.state()
	if slices.Contains(state.Admission.Waiting, issue) {
		t.Fatalf("%s the waiting line is %v, want %s in no part of it: the repair ended the start it was owed, which is what held its place",
			when, state.Admission.Waiting, issue)
	}
	if slices.Contains(state.Admission.Active, issue) {
		t.Fatalf("%s the admission slots are held by %v, want %s to hold none: nothing offers a slot to an issue that owes its worker no start",
			when, state.Admission.Active, issue)
	}
}

// An operator's `legion claims stop` of a phase worker holds, over the whole daemon and over the
// route an operator uses: POST /legion/v1/operator/claims/{token}/stop. The claim retires, and
// from then on nothing of the daemon's starts that worker again — not the admission pass the
// controller tick makes, not the next one, and not the pass a restart makes on its boot.
//
// The repair this locks is the one that used to undo the stop (admit's resumeSlottedWorkers). A
// slot whose worker holds no task is a slot with nobody in it, so the repair starts that issue's
// phase again; a stopped worker's slot reads exactly so, and the start it wrote reached the
// outbox, which met the retired claim, provisioned its workspace and relaunched it. The operator
// had their worker back about a second after they stopped it.
//
// The fixture is one the repair acts on but for the stop. The member holds a slot, stands in a
// worker phase of a tree that runs, and its implementer works the task of that phase confirmed —
// which is why no pass before the stop writes it anything (supervise.Delivery.StillWorked is true
// for a confirmed task only while the claim works it). The stop is the one thing that changes, and
// after it the same task is a task the claim no longer works.
//
// What the stop costs is read here too: the issue keeps its phase and keeps its admission slot,
// with nobody in it, until a start of the workflow's own — the held phase's retry, the tree's
// re-admission — or a person moves it. TestAStopEndsTheOwedStartOfAWaitingIssue drives that retry.
func TestAnOperatorsStopOfASlottedWorkerHolds(t *testing.T) {
	t.Parallel()
	pool, cfg, o, rt := stoppedWorkerDaemon(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root := cfg.Project + "-1"
	implementer, err := claim.NewToken(project, root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	seedWorkflowTree(t, cfg.PostgresDSN, project, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: cfg.Project, Tree: root, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", HandedOver: true, Rank: "U"},
		supervise.Claim{Token: implementer, Project: project, Tree: root, Issue: root, Role: claim.RoleImplementer, Generation: 1,
			State: supervise.StateWorking, Session: "ses_implementer", SessionFile: filepath.Join(cfg.StateDir, "implementer.jsonl"),
			PluginContract: api.DaemonAPIVersion(), Locator: workingPane(implementer),
			Pending: &supervise.Delivery{ID: "outbox:11", Task: "Carry on implementing.", Generation: 1, Phase: phase.Implementing,
				QueuedAt: now, DeliveredAt: now, ConfirmedAt: now}})
	writePrompt(t, cfg, implementer)
	d := startDaemon(t, cfg, o)

	launches := stopTheWorker(t, pool, rt, d, root, implementer)

	d.stop()
	rebindHeldPorts(t, &cfg)
	d = startDaemon(t, cfg, o)
	passed(t, pool, "after the restart")
	nothingStartedTheWorker(t, pool, rt, root, implementer, launches, "three passes after the restart")

	if state := d.claim(implementer).State; state != string(supervise.StateRetired) {
		t.Fatalf("the daemon serves %s as %s, want %s: nothing of a restart brings a stopped worker back", implementer, state, supervise.StateRetired)
	}
	if state := storedClaim(t, cfg, implementer).State; state != supervise.StateRetired {
		t.Fatalf("the store holds %s as %s, want %s: the stop is what the next boot reads", implementer, state, supervise.StateRetired)
	}
	state := d.state()
	if stands := state.Issues[root].Phase; stands != phase.Implementing {
		t.Fatalf("%s stands at %s, want %s: a stop ends the worker and moves no issue", root, stands, phase.Implementing)
	}
	if !slices.Contains(state.Admission.Active, root) {
		t.Fatalf("the admission slots are held by %v, want %s among them: the stop leaves the slot held with nobody in it until a start of the workflow's own",
			state.Admission.Active, root)
	}
}

func workingPane(token claim.Token) *runtime.Locator {
	return &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "pane-" + string(token),
		Tmux: &runtime.TmuxLocator{Window: "legion", Pane: "%1"}}
}

func seedWaitingMember(t *testing.T, dsn string, member record.Issue, worker supervise.Claim, owed record.SuperviseRequest) {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	records := record.NewStore()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, member, member.Phase); err != nil {
			return err
		}
		row, err := record.NewOutboxRow(member.Key, owed, time.Now().UTC())
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("record %s and the start it owes its %s: %v", member.Key, owed.Role, err)
	}
	if _, err := st.AdmitClaim(ctx, worker); err != nil {
		t.Fatalf("put %s: %v", worker.Token, err)
	}
}

func seedCappedRoots(t *testing.T, cfg config.Config, project string, roots ...string) {
	t.Helper()
	for _, at := range roots {
		seedWorkflowTree(t, cfg.PostgresDSN, project, record.Issue{Key: at, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: cfg.Project, Tree: at, Title: "root " + at, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", HandedOver: true, Rank: "A"})
	}
}

func seedWaitingTester(t *testing.T, cfg config.Config, project, root, key, rank string, tester claim.Token) {
	t.Helper()
	parent := root
	seedWaitingMember(t, cfg.PostgresDSN, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: cfg.Project, Tree: root, Parent: &parent, Title: "member " + key, Phase: phase.Testing, Generation: 1,
		Status: "testing", DispatchStatus: "testing", Rank: rank},
		supervise.Claim{Token: tester, Project: project, Tree: root, Issue: key, Role: claim.RoleTester, Generation: 1,
			State: supervise.StateReady, Session: "ses_" + key, SessionFile: filepath.Join(cfg.StateDir, key+".jsonl"),
			PluginContract: api.DaemonAPIVersion(), Locator: workingPane(tester)},
		record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing,
			Task: "Test the change.", NeedsSlot: true})
	writePrompt(t, cfg, tester)
}

// A stop ends the start its issue was still owed. An issue waiting for an admission slot holds
// the row that carries its worker's task in the outbox, and that row would start the worker the
// operator stopped the moment a slot came. The repair of a start that can no longer act ends it
// instead (admit's finishFencedStarts), so the stop holds for a waiting issue as it holds for a
// slotted one.
//
// The fixture is that row waiting. The member stands in a worker phase with no slot of its own,
// its one start row stands in the outbox unrun — a row held for a slot is claimable by nothing
// until the slot comes — and its tester is ready with no task. Two roots hold the cap's two
// slots, so the member is in the line and nothing is granted it. The stop is made over the
// operator's own route, which is what stamps the claim with the write mark its retirement took
// (store's putClaim): the row's payload was written before the stop was recorded, so its mark
// is below the claim's and the stop outlived it.
//
// What the passes after the stop do is read twice, because the cap would explain the first read
// on its own. First with both slots still held: the issue owes its tester nothing, the runtime is
// asked for no launch of it, and it stands in no part of the waiting line, since what put it
// there was the row the repair has now ended (record.Waiting's first part is the issues that owe
// their worker a start). Then with a slot freed, which is the read that says the stop and not the
// cap is what holds: a slot stands free pass after pass and the stopped worker is still not
// started, and the issue takes none of it — an issue that owes nothing is offered nothing.
//
// The operator can retry the phase's worker after the stop. The retry owes the same step entry
// again and queues its start. The issue then waits for and takes the free slot, and the daemon
// launches the tester. The stop ends one start, not the issue's ability to run again.
func TestAStopEndsTheOwedStartOfAWaitingIssue(t *testing.T) {
	t.Parallel()
	pool, cfg, o, rt := stoppedWorkerDaemon(t)
	cfg.AdmissionCap = 2
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root, member, other := cfg.Project+"-1", cfg.Project+"-2", cfg.Project+"-3"
	tester, err := claim.NewToken(project, member, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	seedCappedRoots(t, cfg, project, root, other)
	seedWaitingTester(t, cfg, project, root, member, "B", tester)
	d := startDaemon(t, cfg, o)

	passed(t, pool, "before the stop")
	if line := d.state().Admission.Waiting; !slices.Contains(line, member) {
		t.Fatalf("the waiting line is %v, want %s in it before the stop: the member owes its tester a start and holds no slot, which is what puts an issue in the line's first part",
			line, member)
	}
	launches := len(launchesOf(rt, tester))
	theOperatorStops(t, d, tester)

	passed(t, pool, "after the stop")
	nothingStartedTheWorker(t, pool, rt, member, tester, launches, "three passes after the stop")
	outOfTheLine(t, d, member, "after the stop")

	finish(t, pool, record.NewStore(), other)
	passed(t, pool, "after the slot came free")
	nothingStartedTheWorker(t, pool, rt, member, tester, launches, "three passes after the slot came free")
	outOfTheLine(t, d, member, "once a slot stood free")

	hold := holdFacts(t, pool)
	retriedByTheOperator(t, hold.pool, d, startedAgainEngine(cfg), member, claim.RoleTester)
	if owed := startRowsOf(t, pool, member); len(owed) == 0 {
		t.Fatalf("after the operator's retry %s owes the start rows %v, want the one row the retry writes: the retry is the way back the repair leaves",
			member, owed)
	}
	if line := d.state().Admission.Waiting; !slices.Contains(line, member) {
		t.Fatalf("after the retry the waiting line is %v, want %s in it: it holds no slot and owes its tester a start again", line, member)
	}
	hold.release(t)
	testwait.Eventually(t, "the retried phase to launch its tester once a slot comes", func() bool {
		return len(launchesOf(rt, tester)) > launches
	})
}

// A slot freed by the pass that meets a stop goes past the stopped issue to the next issue in
// the line. The stop ends the start its issue was owed, and the issue is out of the line of that
// same pass, so the one free slot reaches the issue behind it and the stopped issue holds no
// slot after it.
//
// This is what the repair's place in the pass decides (admit's promoteHolds). The line offers a
// slot to any unslotted issue that owes its worker a start, and reads no claim at all
// (record.Waiting), so a stopped worker's issue stands in it exactly as it stood before the stop
// — and stands first, its row being the oldest. Ending the rows after the line was judged
// therefore granted that issue the free slot and then deleted the row it was granted for: a slot
// held with nobody in it, and the issue behind it still waiting for one. The repair runs before
// the line is judged now, and the pass re-reads what it ended.
//
// The fixture is TestAStopEndsTheOwedStartOfAWaitingIssue's with a second waiting member behind
// the stopped one: two roots hold the cap's two slots, and two members of the first root's tree
// each owe their tester the task half of a start. Their order in the line is read before the
// stop, since the whole test is which of the two the one free slot reaches.
//
// The stop and the slot coming free have to reach the daemon as one state: a pass that met the
// stop with the cap still full would end the owed row with no slot to give out, and the pass
// that freed the slot would have nothing left to decide. So the test makes both while it holds
// the lock every fact applies under (the project barrier, which boot_replay_test.go's live
// fact holds in the same way). The daemon's own ticks wait on that lock, and the first pass to
// take it once the test lets it go is the pass this test is about: one pass, with the retired
// claim and the free slot both in front of it.
func TestAFreedSlotGoesPastTheStoppedIssueToTheNextInLine(t *testing.T) {
	t.Parallel()
	pool, cfg, o, rt := stoppedWorkerDaemon(t)
	cfg.AdmissionCap = 2
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root, stopped, next, other := cfg.Project+"-1", cfg.Project+"-2", cfg.Project+"-3", cfg.Project+"-4"
	stoppedTester, err := claim.NewToken(project, stopped, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	nextTester, err := claim.NewToken(project, next, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	seedCappedRoots(t, cfg, project, root, other)
	seedWaitingTester(t, cfg, project, root, stopped, "B", stoppedTester)
	seedWaitingTester(t, cfg, project, root, next, "C", nextTester)
	d := startDaemon(t, cfg, o)

	passed(t, pool, "before the stop")
	line := []string{stopped, next}
	if waits := d.state().Admission.Waiting; !slices.Equal(waits, line) {
		t.Fatalf("the waiting line is %v, want %v before the stop: both members owe their tester a start and hold no slot, and the oldest owed row stands first, so the issue about to be stopped is the one the next free slot would reach",
			waits, line)
	}
	launches := len(launchesOf(rt, stoppedTester))

	lock, err := pool.BeginTx(pg.InClass(context.Background(), pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("open the transaction the fact lock is held in: %v", err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if err := testpg.TakeExclusive(context.Background(), lock); err != nil {
		t.Fatalf("take the project barrier exclusive, which holds the daemon's passes: %v", err)
	}
	theOperatorStops(t, d, stoppedTester)
	finish(t, pool, record.NewStore(), other)
	if err := lock.Rollback(context.Background()); err != nil {
		t.Fatalf("let the daemon's passes have the fact lock back: %v", err)
	}

	passed(t, pool, "after the stop and the freed slot")
	nothingStartedTheWorker(t, pool, rt, stopped, stoppedTester, launches, "three passes after the stop that freed a slot")
	outOfTheLine(t, d, stopped, "after the pass that met the stop with a slot free")
	held := slotHolders(t, pool)
	if !slices.Contains(held, next) {
		t.Fatalf("the admission slots are held by %v, want %s among them: the pass that ended the stopped issue's owed start judged the line after it, so the slot the other root gave back goes to the issue behind it",
			held, next)
	}
	if slices.Contains(held, stopped) {
		t.Fatalf("the admission slots are held by %v, want %s to hold none: the pass ended the start it was owed before it judged the line, so nothing offered it the freed slot",
			held, stopped)
	}
}

func applyFact(t *testing.T, pool store.TxPool, source, eventID string, fact intake.Fact, handlers ...intake.Handler) {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), pool, source, eventID, fact, handlers...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s = %+v, %v; want it accepted", eventID, result.Refusal, err)
	}
	settleOwedPasses(t, pool, handlers...)
	testrank.Drain(t, pool, handlers...)
}

func applyCompletion(t *testing.T, pool *store.Pool, eventID string, fact intake.HandoffComplete, handlers ...intake.Handler) {
	t.Helper()
	result, err := complete(t, context.Background(), pool, eventID, fact, handlers...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("complete %s = %+v, %v; want it accepted", eventID, result.Refusal, err)
	}
	settleOwedPasses(t, pool, handlers...)
	testrank.Drain(t, pool, handlers...)
}

func complete(t testing.TB, ctx context.Context, pool *store.Pool, eventID string, fact intake.HandoffComplete, handlers ...intake.Handler) (intake.Result, error) {
	t.Helper()
	for _, handler := range handlers {
		if engine, ok := handler.(*workflow.Engine); ok {
			built, err := routeFact(ctx, pool, fact)
			if err != nil {
				return intake.Result{}, err
			}
			through := append([]intake.Handler{workflowcore.Completion(completionRunner(pool, engine), eventID)}, handlers...)
			return intake.ApplyFact(ctx, pool, "api", eventID, built, through...)
		}
	}
	t.Fatalf("the handlers of completion %s hold no workflow engine for the runner to write through", eventID)
	return intake.Result{}, nil
}

func routeFact(ctx context.Context, pool store.TxPool, fact intake.HandoffComplete) (intake.HandoffComplete, error) {
	if fact.Task == "" {
		if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			issue, err := records.Issue(ctx, tx, fact.Issue)
			if err != nil || issue == nil {
				return err
			}
			stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil || stored == nil {
				return err
			}
			run, ran, err := records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, fact.Claim)
			if err != nil {
				return err
			}
			id := run.Ref.Task().String()
			if !ran {
				id, _ = stored.MergingTask()
			}
			if task, ok := stored.TaskOf(id); ok {
				fact.Task = task.Task
			}
			return nil
		}); err != nil {
			return fact, fmt.Errorf("read the task of completion of %s: %w", fact.Issue, err)
		}
	}
	if fact.Serving == 0 {
		fact.Serving = fact.Generation
	}
	if project, ok := fact.Claim.Project(); ok {
		own, err := claim.NewToken(project, fact.Issue, fact.Role)
		fact.OwnClaim = err == nil && own == fact.Claim
	}
	if fact.HandoffRecord != "" && fact.Report == "" {
		report, _ := json.Marshal(map[string]string{"record": fact.HandoffRecord})
		fact.Report = string(report)
	}
	return fact, nil
}

func completionRunner(pool *store.Pool, engine *workflow.Engine) workflowcore.CompletionRunner {
	return workflowcore.Runner(pool, workflowcore.New(record.NewStore(), engine)).WithClock(engine)
}

func retriedByTheOperator(t *testing.T, pool store.TxPool, d *daemon, engine *workflow.Engine, issue string, role claim.Role) {
	t.Helper()
	stood := d.state().Issues[issue].Phase
	applyFact(t, pool, "api", "retry:"+issue, intake.RestartPhase{Issue: issue, Role: role}, engine)
	if stands := d.state().Issues[issue].Phase; stands != stood {
		t.Fatalf("%s stands at %s after the operator's retry, want %s: the retry starts the worker of the phase it stands in", issue, stands, stood)
	}
}

type factHold struct {
	pool *store.Pool
	key  int64
}

func holdFacts(t *testing.T, pool *store.Pool) *factHold {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	config := pool.Config().Copy()
	config.MaxConns = 1
	config.MinConns = 0
	raw, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the pool the fact lock is held on: %v", err)
	}
	counted := testpg.ForProject(raw).(*store.Pool)
	t.Cleanup(counted.Close)
	hold := &factHold{pool: counted}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), counted, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select (classid::bigint << 32) | objid::bigint from pg_locks
			where locktype = 'advisory' and objsubid = 1 and granted and pid = pg_backend_pid()`).Scan(&hold.key); err != nil {
			return fmt.Errorf("read the fact lock's key: %w", err)
		}
		_, err := tx.Exec(ctx, "select pg_advisory_lock($1)", hold.key)
		return err
	}); err != nil {
		t.Fatalf("hold the lock every fact applies under, which holds the daemon's passes: %v", err)
	}
	return hold
}

func (h *factHold) release(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	var released bool
	if err := h.pool.QueryRow(ctx, "select pg_advisory_unlock($1)", h.key).Scan(&released); err != nil || !released {
		t.Fatalf("give the daemon's passes the fact lock back: released %t, %v", released, err)
	}
}
