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

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testrank"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const stopTickInterval = 20 * time.Millisecond

func stoppedWorkerDaemon(t *testing.T) (*store.Pool, config.Config, overrides, *fake.Runtime) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.ControllerWakeInterval = stopTickInterval
	cfg.DispatchURL = startedAgainDispatch(t, cfg.Project, nil)
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.controllerFirstWake = stopTickInterval
	o.outboxSweep = time.Second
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

func launchedAgainOnItsSession(t *testing.T, rt *fake.Runtime, token claim.Token, sessionFile string, before int, start string) {
	t.Helper()
	testwait.Eventually(t, start+" to launch "+string(token)+" again", func() bool {
		return len(launchesOf(rt, token)) > before
	})
	var newest fake.Call
	for _, call := range rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			newest = call
		}
	}
	if newest.Spec.ResumeSessionFile != sessionFile {
		t.Fatalf("%s launched %s by %s resuming %q, want the session file the claim kept at its stop, %q",
			start, token, newest.Method, newest.Spec.ResumeSessionFile, sessionFile)
	}
}

func nothingStartedTheWorker(t *testing.T, pool *store.Pool, rt *fake.Runtime, issue string, token claim.Token, before int, when string) {
	t.Helper()
	if owed := startRowsOf(t, pool, issue); len(owed) != 0 {
		t.Fatalf("%s %s owes the start rows %v, want none: its worker was given the work of the entry its run names, so no admission pass owes it a start",
			when, issue, owed)
	}
	if launches := launchesOf(rt, token); len(launches) != before {
		t.Fatalf("%s the runtime was asked for %d launches of %s, want the %d it had been asked for before: no pass owes the worker a start",
			when, len(launches), token, before)
	}
}

func theOperatorStops(t *testing.T, d *daemon, token claim.Token) {
	t.Helper()
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("the operator's stop of %s = %d; body %s; want 200, the stop made", token, status, body)
	}
	if c := d.claim(token); !claimHeldIn(c, supervise.StateQueued, nil) {
		t.Fatalf("%s reads %s straight after the stop, want %s: the stop route ends the claim's session and leaves it queued", token, c.State, supervise.StateQueued)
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

func standsSlotted(t *testing.T, d *daemon, issue string, stands phase.Phase, when string) {
	t.Helper()
	state := d.state()
	if at := state.Issues[issue].Phase; at != stands {
		t.Fatalf("%s %s stands at %s, want %s: a stop ends the worker's session and moves no issue", when, issue, at, stands)
	}
	if !slices.Contains(state.Admission.Active, issue) {
		t.Fatalf("%s the admission slots are held by %v, want %s among them: the stop leaves the issue its slot for its worker's next start",
			when, state.Admission.Active, issue)
	}
}

func waitsInTheLine(t *testing.T, d *daemon, issue, when string) {
	t.Helper()
	state := d.state()
	if !slices.Contains(state.Admission.Waiting, issue) || slices.Contains(state.Admission.Active, issue) {
		t.Fatalf("%s the waiting line is %v and the slots are held by %v, want %s in the line and holding no slot: it owes its worker a start and holds none",
			when, state.Admission.Waiting, state.Admission.Active, issue)
	}
}

func TestAnOperatorsStopOfASlottedWorkerKeepsItsSlotForItsNextStart(t *testing.T) {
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
	sessionFile := filepath.Join(cfg.StateDir, "implementer.jsonl")
	now := time.Now().UTC()
	seedWorkflowTree(t, cfg.PostgresDSN, project, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: cfg.Project, Tree: root, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", HandedOver: true, Rank: "U"},
		supervise.Claim{Token: implementer, Project: project, Tree: root, Issue: root, Role: claim.RoleImplementer, Generation: 1,
			State: supervise.StateWorking, Session: "ses_implementer", SessionFile: sessionFile,
			PluginContract: api.DaemonAPIVersion(), Locator: workingPane(implementer),
			Pending: &supervise.Delivery{ID: "outbox:11", Task: "Carry on implementing.", Generation: 1, Phase: phase.Implementing,
				QueuedAt: now, DeliveredAt: now, ConfirmedAt: now}})
	writePrompt(t, cfg, implementer)
	d := startDaemon(t, cfg, o)

	passed(t, pool, "before the stop")
	launches := len(launchesOf(rt, implementer))
	theOperatorStops(t, d, implementer)
	passed(t, pool, "after the stop")
	if stored := storedClaim(t, cfg, implementer); stored.Session != "ses_implementer" || stored.SessionFile != sessionFile {
		t.Fatalf("the store holds %s on session %q in %q after the stop, want ses_implementer in %q: a stop ends the session's process and keeps the session for the next start",
			implementer, stored.Session, stored.SessionFile, sessionFile)
	}
	standsSlotted(t, d, root, phase.Implementing, "after the stop")

	d.stop()
	rebindHeldPorts(t, &cfg)
	d = startDaemon(t, cfg, o)
	passed(t, pool, "after the restart")
	notStartedWhileStopped(t, rt, implementer, launches, "three passes after the restart's boot")
	standsSlotted(t, d, root, phase.Implementing, "after the restart")

	theOperatorRetries(t, d, implementer)
	launchedAgainOnItsSession(t, rt, implementer, sessionFile, launches, "the operator's retry")
	standsSlotted(t, d, root, phase.Implementing, "after the operator's retry")
}

// notStartedWhileStopped wants no launch of the worker an operator stopped: no boot, pass or start written before
// the stop starts it while its stop mark holds (spec R36, "No older queued start, wait or retry starts stopped
// work").
func notStartedWhileStopped(t *testing.T, rt *fake.Runtime, token claim.Token, before int, when string) {
	t.Helper()
	if launches := len(launchesOf(rt, token)); launches != before {
		t.Fatalf("%s the runtime was asked for %d launches of %s, want the %d it had been asked for before the stop: "+
			"a stopped worker starts again only after an asked retry, a reopen or a new task (R36)", when, launches, token, before)
	}
}

// theStopHeldTheOwedStart waits until the start rows issue owed its stopped worker have run, then wants no launch
// of the worker: the rows were queued before the stop (R36).
func theStopHeldTheOwedStart(t *testing.T, pool *store.Pool, rt *fake.Runtime, issue string, token claim.Token, before int, when string) {
	t.Helper()
	testwait.Eventually(t, "the start rows "+issue+" owed its stopped worker to run "+when, func() bool {
		return len(startRowsOf(t, pool, issue)) == 0
	})
	passed(t, pool, "after the owed start ran "+when)
	notStartedWhileStopped(t, rt, token, before, "three passes after the owed start ran "+when)
}

func theOperatorRetries(t *testing.T, d *daemon, token claim.Token) {
	t.Helper()
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil, true); status/100 != 2 {
		t.Fatalf("the operator's retry of %s = %d; body %s; want it started", token, status, body)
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

const owedTesterStart = "tester testing needsSlot=true"

func seedWaitingTester(t *testing.T, cfg config.Config, project, root, key, rank string, tester claim.Token) string {
	t.Helper()
	parent := root
	sessionFile := filepath.Join(cfg.StateDir, key+".jsonl")
	seedWaitingMember(t, cfg.PostgresDSN, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: cfg.Project, Tree: root, Parent: &parent, Title: "member " + key, Phase: phase.Testing, Generation: 1,
		Status: "testing", DispatchStatus: "testing", Rank: rank},
		supervise.Claim{Token: tester, Project: project, Tree: root, Issue: key, Role: claim.RoleTester, Generation: 1,
			State: supervise.StateReady, Session: "ses_" + key, SessionFile: sessionFile,
			PluginContract: api.DaemonAPIVersion(), Locator: workingPane(tester)},
		record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing,
			Task: "Test the change.", NeedsSlot: true})
	writePrompt(t, cfg, tester)
	return sessionFile
}

func TestAStopKeepsTheOwedStartOfAWaitingIssue(t *testing.T) {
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
	sessionFile := seedWaitingTester(t, cfg, project, root, member, "B", tester)
	d := startDaemon(t, cfg, o)

	passed(t, pool, "before the stop")
	waitsInTheLine(t, d, member, "before the stop")
	launches := len(launchesOf(rt, tester))
	theOperatorStops(t, d, tester)

	passed(t, pool, "after the stop")
	if owed := startRowsOf(t, pool, member); !slices.Equal(owed, []string{owedTesterStart}) {
		t.Fatalf("three passes after the stop %s owes the start rows %v, want [%s]: a stop moves neither the issue nor its run, so the start the issue was owed stands",
			member, owed, owedTesterStart)
	}
	waitsInTheLine(t, d, member, "three passes after the stop")
	if got := len(launchesOf(rt, tester)); got != launches {
		t.Fatalf("with both slots held the runtime was asked for %d launches of %s, want the %d it had been asked for before the stop: its issue holds no slot, so the row that starts it has not run",
			got, tester, launches)
	}

	finish(t, pool, record.NewStore(), other)
	theStopHeldTheOwedStart(t, pool, rt, member, tester, launches, "on the slot that came free")
	if held := slotHolders(t, pool); !slices.Contains(held, member) {
		t.Fatalf("the admission slots are held by %v once the owed start of %s ran, want %s among them: the row waited for its issue's slot",
			held, tester, member)
	}

	theOperatorRetries(t, d, tester)
	launchedAgainOnItsSession(t, rt, tester, sessionFile, launches, "the operator's retry")
}

func TestAFreedSlotGoesToTheStoppedIssueInItsTurn(t *testing.T) {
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
	sessionFile := seedWaitingTester(t, cfg, project, root, stopped, "B", stoppedTester)
	seedWaitingTester(t, cfg, project, root, next, "C", nextTester)
	d := startDaemon(t, cfg, o)

	passed(t, pool, "before the stop")
	line := []string{stopped, next}
	if waits := d.state().Admission.Waiting; !slices.Equal(waits, line) {
		t.Fatalf("the waiting line is %v, want %v before the stop: both members owe their tester a start and hold no slot, and the oldest owed row stands first, so the issue about to be stopped is the one the next free slot reaches",
			waits, line)
	}
	launches, nextLaunches := len(launchesOf(rt, stoppedTester)), len(launchesOf(rt, nextTester))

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

	theStopHeldTheOwedStart(t, pool, rt, stopped, stoppedTester, launches, "on the slot that met the stop")
	if held := slotHolders(t, pool); !slices.Contains(held, stopped) || slices.Contains(held, next) {
		t.Fatalf("the admission slots are held by %v, want %s among them and %s not: the freed slot goes to the first issue in the line, and the stopped worker's issue stands first, its owed row the oldest",
			held, stopped, next)
	}
	passed(t, pool, "after the freed slot was given out")
	waitsInTheLine(t, d, next, "after the freed slot was given out")
	if got := len(launchesOf(rt, nextTester)); got != nextLaunches {
		t.Fatalf("the runtime was asked for %d launches of %s, want the %d it had been asked for before the slot came free: its issue still waits for a slot",
			got, nextTester, nextLaunches)
	}

	theOperatorRetries(t, d, stoppedTester)
	launchedAgainOnItsSession(t, rt, stoppedTester, sessionFile, launches, "the operator's retry")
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
