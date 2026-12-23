package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	lookEndsRoot        = "LEGION-208"
	lookEndsChild       = "LEGION-209"
	lookEndsFirstLookID = "LOOKIDFIRSTLOOK00000000001"
	lookEndsOldTask     = "Production check of LEGION-209: old look 1 task [LOOKIDFIRSTLOOK00000000001]"
	// lookEndsOlderTask is look 1's task as an older daemon wrote it: it gives no look id.
	lookEndsOlderTask = "Production check of LEGION-209: an older daemon's look 1 task, which gives no look id"
)

// lookEndsRig wires a real Postgres store, workflow engine, admission, outbox runner and supervisor
// with the fake runtime and fake connections, matching the daemon's wiring. clock is the clock the
// workflow and the outbox read, which the test moves.
type lookEndsRig struct {
	t        *testing.T
	ctx      context.Context
	pool     *store.Pool
	st       *store.Store
	records  record.Store
	engine   *workflow.Engine
	handlers []intake.Handler
	answers  *workflowRuntime
	sup      *supervisor
	rt       *fake.Runtime
	conns    *fake.Conns
	runner   *outbox
	clock    rateClock
}

func newLookEndsRig(t *testing.T, base time.Time) *lookEndsRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)

	r := &lookEndsRig{
		t:       t,
		ctx:     ctx,
		pool:    pool,
		st:      st,
		records: record.NewStore(),
		clock:   rateClock{at: base},
	}

	r.engine = workflow.New(r.records, workflow.Config{
		Project:              "LEGION",
		Repositories:         testRepositories,
		Steps:                config.DesignGateRootIssues.Steps(),
		Linger:               time.Hour,
		ProductionCheckRole:  claim.RoleTester,
		ProductionCheckBound: 48 * time.Hour,
		Clock:                r.clock.now,
	}, quietLogger(), workflowtest.Core)
	admission := admit.New(r.records, r.engine, 3, "LEGION", quietLogger())
	r.handlers = []intake.Handler{blockers.NewMirror(r.records, "LEGION"), r.engine, admission}
	r.answers = &workflowRuntime{pool: pool, records: r.records, engine: r.engine, handlers: r.handlers, dispatchProject: "LEGION", log: quietLogger()}

	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	conns := sup.deps.Conns.(*fake.Conns)
	// The daemon's supervisor reads claims through the store its machines write (openSupervision
	// gives newSupervisor the one store): the agent door's fresh session reads the role's claims
	// through it (ambiguousRoleClaims).
	sup.store = st
	sup.deps.Store = st
	sup.deps.StepStands = r.answers.stepStands
	sup.deps.LookHolds = r.answers.lookHolds
	sup.deps.RootHears = r.answers.rootHears
	sup.deps.RootTask = r.answers.rootTask
	sup.OnDurableState(r.answers.terminal)
	r.sup, r.rt, r.conns = sup, rt, conns

	r.runner = &outbox{
		log:             quietLogger(),
		pool:            pool,
		dispatchProject: "LEGION",
		records:         r.records,
		supervisor:      sup,
		trees:           st,
		tokens:          outboxTokens{},
		project:         "legion",
		stateDir:        t.TempDir(),
		githubAPI:       newBranchGitHub(t, nil, branchExists).url,
		dispatch:        &outboxDispatch{issue: dispatch.Issue{Key: lookEndsChild, Status: "done"}, statusApplied: true},
		notices:         &outboxPublisher{},
		handlers:        r.handlers,
		now:             r.clock.now,
		acts: outboxActs{
			provision: func(_ context.Context, req workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + req.Issue}, nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.now,
	}
	return r
}

func (r *lookEndsRig) openTree(tree string) {
	r.t.Helper()
	if _, err := r.st.OpenTreeLifecycle(r.ctx, "legion", tree, treelifecycle.AuthorityWorkflow); err != nil {
		r.t.Fatalf("open tree lifecycle %s: %v", tree, err)
	}
}

func (r *lookEndsRig) apply(id string, fact intake.Fact) {
	r.t.Helper()
	res, err := intake.ApplyFact(r.ctx, r.pool, "test", id, fact, r.handlers...)
	if err != nil || res.Refusal != nil {
		r.t.Fatalf("apply %s = %#v, %v", id, res, err)
	}
	settleOwedPasses(r.t, r.pool, r.handlers...)
}

func (r *lookEndsRig) drain() {
	r.t.Helper()
	for range 12 {
		due, err := r.runner.listDue(r.ctx, "", nil, r.clock.now().UTC())
		if err != nil {
			r.t.Fatalf("list due outbox rows: %v", err)
		}
		if len(due) == 0 {
			break
		}
		if err := r.runner.RunOnce(r.ctx); err != nil {
			r.t.Fatalf("run outbox: %v", err)
		}
		for _, m := range r.sup.supervised() {
			testwait.Returns(r.t, "the machine's decisions in flight to end", m.Wait)
		}
	}
}

// boot runs the boot's pass over the open production checks as the daemon's boot runs it before
// any fact (workflowRuntime.repairOpenChecks).
func (r *lookEndsRig) boot() {
	r.t.Helper()
	r.answers.bootRecord = recordedBoot(r.t, r.pool)
	if err := r.answers.repairOpenChecks(r.ctx); err != nil {
		r.t.Fatalf("repair the open checks at the boot: %v", err)
	}
}

// seedChildCheck creates a running root (with slot and open lifecycle), a done child LEGION-209
// with an open look 1 production check of pull request 42 carrying lookEndsFirstLookID, and a
// ready tester claim on the child.
func (r *lookEndsRig) seedChildCheck(opened time.Time) (claim.Token, *supervise.Machine, record.ProductionCheck) {
	r.t.Helper()
	return r.seedChildCheckOf(opened, 42)
}

// seedChildCheckOf is seedChildCheck with a check of pull request number: 0 names none, so the
// check is no evidence of a merge (record.MergeHistoryOf).
func (r *lookEndsRig) seedChildCheckOf(opened time.Time, number int) (claim.Token, *supervise.Machine, record.ProductionCheck) {
	r.t.Helper()
	r.openTree(lookEndsRoot)
	putOutboxIssue(r.t, r.pool, r.records, record.Issue{
		Key: lookEndsRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: lookEndsRoot, Title: "root", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true, LastDispatchSeq: 1,
	})
	holdSlot(r.t, r.pool, lookEndsRoot)
	parent := lookEndsRoot
	putOutboxIssue(r.t, r.pool, r.records, record.Issue{
		Key: lookEndsChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: lookEndsRoot, Parent: &parent, Title: "child", Phase: phase.Done,
		Generation: 1, Status: "done", DispatchStatus: "done", Rank: "V", LastDispatchSeq: 1,
	})
	check := record.ProductionCheck{
		Issue: lookEndsChild, Project: "LEGION", Tree: lookEndsRoot, Repo: "acme/widgets",
		Number: number, MergeSHA: "merge-42", Role: claim.RoleTester,
		OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour),
		Looks: 1, LookOpen: true, LookWakeAt: &opened,
		LastWakeKind: "merge", LastWakeDetail: "merge-42", LastWakeAt: &opened,
		LookID: lookEndsFirstLookID, LookIDLook: 1, LookIDOpenedAt: opened, OpenedGeneration: 1,
	}
	putProductionCheck(r.t, r.pool, r.records, check)
	token, machine := r.readyTester(lookEndsRoot, lookEndsChild, "ses-tester-1")
	return token, machine, check
}

// seedRootCheck creates the lingering root, closed at generation 1, its tree open, with
// an open look 1 production check of pull request number (0 names none, so the check is no
// evidence of a merge) carrying lookEndsFirstLookID, and answers that check.
func (r *lookEndsRig) seedRootCheck(opened time.Time, number int) record.ProductionCheck {
	r.t.Helper()
	until := opened.Add(2 * time.Hour)
	r.openTree(lookEndsRoot)
	putOutboxIssue(r.t, r.pool, r.records, record.Issue{
		Key: lookEndsRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: lookEndsRoot, Title: "root", Phase: phase.Done,
		Generation: 1, Status: "done", DispatchStatus: "done", Rank: "A",
		LingerUntil: &until, HandedOver: true, LastDispatchSeq: 1,
	})
	check := record.ProductionCheck{
		Issue: lookEndsRoot, Project: "LEGION", Tree: lookEndsRoot, Repo: "acme/widgets",
		Number: number, MergeSHA: "merge-42", Role: claim.RoleTester,
		OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour),
		Looks: 1, LookOpen: true, LookWakeAt: &opened,
		LastWakeKind: "merge", LastWakeDetail: "merge-42", LastWakeAt: &opened,
		LookID: lookEndsFirstLookID, LookIDLook: 1, LookIDOpenedAt: opened, OpenedGeneration: 1,
	}
	putProductionCheck(r.t, r.pool, r.records, check)
	return check
}

// recordMerge records issue's merge whole on its record (its final head and base), the merge of
// check's pull request, as a merge leaves it.
func (r *lookEndsRig) recordMerge(issue string, check record.ProductionCheck) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.PutMergeSnapshot(ctx, tx, issue, record.Merge{Number: check.Number, Head: "head-42", SHA: check.MergeSHA,
			Base: "main", Repo: check.Repo, MergedAt: check.OpenedAt.Add(-time.Hour)})
		return err
	}); err != nil {
		r.t.Fatalf("record the merge of %s: %v", issue, err)
	}
}

// checkClosedNotRun fails unless issue's production check is closed not_run, as a next change
// closes it (D6).
func (r *lookEndsRig) checkClosedNotRun(issue string) {
	r.t.Helper()
	if got := readProductionCheck(r.t, r.pool, r.records, issue); got.Open() || got.Outcome != record.CheckNotRun {
		r.t.Fatalf("the check of %s after its next change started = %+v, want it closed not_run", issue, got)
	}
}

func (r *lookEndsRig) readyTester(tree, issue, session string) (claim.Token, *supervise.Machine) {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, claim.RoleTester)
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{
		Token: token, Project: "legion", Tree: tree, Issue: issue, Role: claim.RoleTester,
		State: supervise.StateQueued,
	}, "")
	if err != nil {
		r.t.Fatalf("create %s: %v", token, err)
	}
	conn := fake.NewConn()
	r.conns.Register(token, conn)
	if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		r.t.Fatalf("spawn %s: %v", token, err)
	}
	readyClaimAs(r.t, r.sup, token, claim.RoleTester, session)
	testwait.Returns(r.t, "the machine's decisions in flight to end", machine.Wait)
	return token, machine
}

// deliverUnconfirmedLook queues look 1's task on machine so that no card takes it: Pending holds
// lookEndsOldTask with ConfirmedAt zero.
func (r *lookEndsRig) deliverUnconfirmedLook(machine *supervise.Machine, token claim.Token, opened time.Time) {
	r.t.Helper()
	if err := machine.Handle(r.ctx, supervise.RequestDeliver{
		Claim:      token,
		ID:         "outbox:look-1",
		Task:       lookEndsOldTask,
		Generation: 1,
		CheckLook:  supervise.CheckLook{Look: 1, OpenedAt: opened},
		LookID:     lookEndsFirstLookID,
	}); err != nil {
		r.t.Fatalf("deliver look 1 task to %s: %v", token, err)
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", machine.Wait)
	p := machine.Claim().Pending
	if p == nil || p.Task != lookEndsOldTask || !p.ConfirmedAt.IsZero() {
		r.t.Fatalf("pending after look 1 deliver = %+v, want unconfirmed %q", p, lookEndsOldTask)
	}
}

// reconnectAndReady registers a fresh fake connection for token's newly launched generation and
// drives StreamHello -> RequestRegister -> RequestReady.
func (r *lookEndsRig) reconnectAndReady(machine *supervise.Machine, token claim.Token, session string) {
	r.t.Helper()
	r.conns.Register(token, fake.NewConn())
	readyClaimAs(r.t, r.sup, token, claim.RoleTester, session)
	testwait.Returns(r.t, "the machine's decisions in flight to end", machine.Wait)
}

// unheld makes the listener refuse every publish to a role as one no live session holds
// (notify.ErrNoHolder), which the daemon charges nothing for and leaves the task unsent for its
// next send (supervise's publishTask); held gives every role its holder back.
func (r *lookEndsRig) unheld() {
	tasksOf(r.sup).answerWith(func(rigTask) (string, error) { return "", notify.ErrNoHolder })
}

func (r *lookEndsRig) held() { tasksOf(r.sup).answerWith(nil) }

// published is every task published to token's role so far.
func (r *lookEndsRig) published(token claim.Token) []rigTask { return tasksOf(r.sup).to(token) }

// assertOldTaskGone fails if oldTask appeared in any task published after the end (tasksAfter) or
// if machine's pending task is still oldTask.
func assertOldTaskGone(t *testing.T, place string, machine *supervise.Machine, oldTask string, tasksAfter []rigTask) {
	t.Helper()
	for i, task := range tasksAfter {
		if strings.Contains(task.Message, oldTask) {
			t.Errorf("%s: ended look's task was published after the end (task[%d] id=%s)", place, i, task.DeliveryID)
		}
	}
	if p := machine.Claim().Pending; p != nil && p.Task == oldTask {
		t.Errorf("%s: claim still holds the ended look's task as Pending (id=%s, look=%+v, lookID=%q)",
			place, p.ID, p.CheckLook, p.LookID)
	}
}

// TestALooksTaskEndsAtEveryPlace holds the R4 inventory of every place where a production-check
// look's task can go out or stay. Each row sends a look's task that no card takes, ends the look
// that way, and passes only when that task's text is never published after the end and the
// claim's pending task is not that task once the rows have run. The boot's re-issue of the same
// look also passes only when the new task of that look, which gives the look id the boot made, is
// published (R6).
func TestALooksTaskEndsAtEveryPlace(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)

	t.Run("the send to an idle claim", func(t *testing.T) {
		t.Parallel()
		r := newLookEndsRig(t, base)
		opened := base.Add(-time.Hour)
		token, machine, check := r.seedChildCheck(opened)

		// Put the tester in a turn while the role has no live holder, so queuing look 1's task
		// leaves it queued, unsent and unconfirmed: its publish is refused.
		if err := machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
			t.Fatalf("start turn: %v", err)
		}
		r.unheld()
		r.deliverUnconfirmedLook(machine, token, opened)
		if p := machine.Claim().Pending; p == nil || !p.DeliveredAt.IsZero() {
			t.Fatalf("pending after look 1 deliver to a role nobody holds = %+v, want it unsent", p)
		}
		before := len(r.published(token))

		// Look 1 ends in the store before the claim becomes idle and sends the queued task, and
		// the role has its holder again.
		check.LookOpen = false
		putProductionCheck(r.t, r.pool, r.records, check)
		r.held()

		// The turn ends, making the claim idle and triggering sendPending.
		if err := machine.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
			t.Fatalf("end turn: %v", err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		assertOldTaskGone(t, "the send to an idle claim", machine, lookEndsOldTask, r.published(token)[before:])
	})

	t.Run("the ready after a process death", func(t *testing.T) {
		t.Parallel()
		r := newLookEndsRig(t, base)
		opened := base.Add(-time.Hour)
		token, machine, check := r.seedChildCheck(opened)
		r.deliverUnconfirmedLook(machine, token, opened)
		before := len(r.published(token))

		// Look 1 ends before the process dies and comes back ready.
		check.LookOpen = false
		putProductionCheck(r.t, r.pool, r.records, check)

		loc := *machine.Claim().Locator
		if err := machine.Handle(r.ctx, supervise.RuntimeObservation{
			Observation: runtime.Observation{Locator: loc, Kind: runtime.Gone, At: r.clock.now()},
		}); err != nil {
			t.Fatalf("report process death: %v", err)
		}
		r.reconnectAndReady(machine, token, "ses-tester-1")
		assertOldTaskGone(t, "the ready after a process death", machine, lookEndsOldTask, r.published(token)[before:])
	})

	t.Run("the ready after fresh_session", func(t *testing.T) {
		t.Parallel()
		r := newLookEndsRig(t, base)
		opened := base.Add(-time.Hour)
		token, machine, check := r.seedChildCheck(opened)
		r.deliverUnconfirmedLook(machine, token, opened)
		before := len(r.published(token))

		// Look 1 ends before the controller asks for a fresh session (the carried live case of INFRA-3084).
		check.LookOpen = false
		putProductionCheck(r.t, r.pool, r.records, check)

		tokens := api.NewBootTokens(r.st)
		grants := credential.New(nil)
		const opToken = "operator-token-for-look-ends"
		srv := api.NewServer("127.0.0.1", 0, api.Options{
			Steps:         config.DesignGateRootIssues.Steps(),
			Supervisor:    r.sup,
			BootTokens:    tokens,
			Project:       "legion",
			OperatorToken: opToken,
			Controller:    r.st,
			Grants:        grants,
			Pool:          r.pool,
			Record:        r.records,
			Releaser:      r.rt,
			Trees:         r.st,
			Handlers:      r.handlers,
		})
		// Mint a controller grant and invoke POST /legion/v1/claims/fresh-session.
		grantReq := httptest.NewRequest(http.MethodPost, "/legion/v1/grants", bytes.NewBufferString("{}"))
		grantReq.Header.Set("Authorization", "Bearer "+opToken)
		grantRec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(grantRec, grantReq)
		if grantRec.Code != http.StatusOK {
			t.Fatalf("mint controller grant = %d: %s", grantRec.Code, grantRec.Body)
		}
		var grant api.GrantResponse
		if err := json.Unmarshal(grantRec.Body.Bytes(), &grant); err != nil {
			t.Fatalf("decode grant: %v", err)
		}
		body, _ := json.Marshal(api.ClaimRequest{GrantID: grant.GrantID, Issue: lookEndsChild, Role: string(claim.RoleTester)})
		fsRec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(fsRec, httptest.NewRequest(http.MethodPost, "/legion/v1/claims/fresh-session", bytes.NewReader(body)))
		if fsRec.Code != http.StatusOK && fsRec.Code != http.StatusAccepted {
			t.Fatalf("fresh_session = %d: %s", fsRec.Code, fsRec.Body)
		}

		r.reconnectAndReady(machine, token, "ses-tester-fresh")
		assertOldTaskGone(t, "the ready after fresh_session", machine, lookEndsOldTask, r.published(token)[before:])
	})

	t.Run("the resume after an operator's suspension", func(t *testing.T) {
		t.Parallel()
		r := newLookEndsRig(t, base)
		opened := base.Add(-time.Hour)
		token, machine, _ := r.seedChildCheck(opened)
		r.deliverUnconfirmedLook(machine, token, opened)
		before := len(r.published(token))

		// Operator suspends the claim while look 1's unconfirmed task is pending.
		if err := machine.Handle(r.ctx, supervise.RequestSuspend{
			Claim: token, By: supervise.SuspendedByOperator, Reason: "operator inspection",
		}); err != nil {
			t.Fatalf("operator suspend: %v", err)
		}

		// Look 1 ends while the claim is suspended by the operator, and the outbox runs.
		r.clock.set(opened.Add(workflow.CheckLookBound))
		r.apply("look-bound", intake.CheckLookEnded{
			Issue: lookEndsChild, Look: 1, OpenedAt: opened, Cause: "look bound",
		})
		r.drain()

		// Operator resumes the claim and the agent comes back ready.
		if err := machine.Handle(r.ctx, supervise.RequestResume{
			Claim: token, By: supervise.SuspendedByOperator,
		}); err != nil {
			t.Fatalf("operator resume: %v", err)
		}
		r.reconnectAndReady(machine, token, "ses-tester-1")
		assertOldTaskGone(t, "the resume after an operator's suspension", machine, lookEndsOldTask, r.published(token)[before:])
	})

	t.Run("the live checker after a look ended by its bound", func(t *testing.T) {
		t.Parallel()
		r := newLookEndsRig(t, base)
		opened := base.Add(-time.Hour)
		token, machine, _ := r.seedChildCheck(opened)
		r.deliverUnconfirmedLook(machine, token, opened)
		before := len(r.published(token))
		kept := machine.Claim()

		// Look 1's bound comes due: the workflow ends the look and queues its retire_look row, and
		// the outbox retires the look's task on the tester's claim, which stays live in its saved
		// session between looks.
		r.clock.set(opened.Add(workflow.CheckLookBound))
		r.apply("look-bound", intake.CheckLookEnded{
			Issue: lookEndsChild, Look: 1, OpenedAt: opened, Cause: "look bound",
		})
		r.drain()
		if got := machine.Claim(); got.State != supervise.StateReady || got.Generation != kept.Generation || got.Session != kept.Session || got.SessionFile != kept.SessionFile {
			t.Fatalf("tester after the look's bound = %s at generation %d in session %q (%q), want it still %s at generation %d in its saved session %q (%q)",
				got.State, got.Generation, got.Session, got.SessionFile, supervise.StateReady, kept.Generation, kept.Session, kept.SessionFile)
		}
		assertOldTaskGone(t, "the live checker after a look ended by its bound", machine, lookEndsOldTask, r.published(token)[before:])
	})

	t.Run("a failed claim and the next look's retry", func(t *testing.T) {
		t.Parallel()
		r := newLookEndsRig(t, base)
		opened := base.Add(-time.Hour)
		token, machine, _ := r.seedChildCheck(opened)
		r.deliverUnconfirmedLook(machine, token, opened)
		before := len(r.published(token))

		// Process dies and its relaunch fails, spending LaunchFailures (1) and failing the claim.
		// answers.terminal applies intake.ClaimFailed, ending look 1 and naming look 2's wake.
		r.rt.ScriptResume(fake.SpawnResult{Err: errors.New("pod could not start")})
		loc := *machine.Claim().Locator
		if err := machine.Handle(r.ctx, supervise.RuntimeObservation{
			Observation: runtime.Observation{Locator: loc, Kind: runtime.Gone, At: r.clock.now()},
		}); err == nil {
			t.Fatal("death whose relaunch failed returned nil, want refusal")
		}
		if got := machine.Claim().State; got != supervise.StateFailed {
			t.Fatalf("claim state after failed relaunch = %s, want failed", got)
		}
		r.drain()

		// Advance to look 2's wake and drain the outbox so look 2 retries the failed claim. The death
		// and the refused relaunch filled the claim's hour of failed launches, and look 2's start is
		// the workflow's, which does not clear it, so it comes after the hour.
		afterFail := readProductionCheck(t, r.pool, r.records, lookEndsChild)
		if afterFail.LookOpen || afterFail.WakeAt == nil {
			t.Fatalf("check after failed claim = %+v, want look 1 ended with WakeAt named for look 2", afterFail)
		}
		r.sup.deps.Clock.(*hourClock).pass(time.Hour)
		r.clock.set(afterFail.WakeAt.Add(time.Second))
		r.drain()

		if got := machine.Claim().State; got != supervise.StateLaunching {
			t.Fatalf("claim state after look 2 retry = %s, want launching", got)
		}
		r.reconnectAndReady(machine, token, "ses-tester-1")
		assertOldTaskGone(t, "a failed claim and the next look's retry", machine, lookEndsOldTask, r.published(token)[before:])
	})

	// A child whose check names no pull request, and whose work a person confirmed never merged,
	// takes today's re-entry on its todo (D17): the re-entry keeps the check open and ends the
	// look's task (RetireOpenLook).
	t.Run("a child's re-entry", func(t *testing.T) {
		t.Parallel()
		r := newLookEndsRig(t, base)
		opened := base.Add(-time.Hour)
		token, machine, _ := r.seedChildCheckOf(opened, 0)
		confirmOutboxNeverMerged(t, r.pool, lookEndsChild)
		r.deliverUnconfirmedLook(machine, token, opened)
		before := len(r.published(token))

		r.apply("child-reenter", intake.DispatchIssue{
			Key: lookEndsChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "todo", Title: "child", Parent: lookEndsRoot, Rank: "V",
		})
		r.drain()
		if got := readProductionCheck(t, r.pool, r.records, lookEndsChild); !got.Open() {
			t.Fatalf("the check after the child's re-entry = %+v, want it open: a check outlives a re-entry", got)
		}
		assertOldTaskGone(t, "a child's re-entry", machine, lookEndsOldTask, r.published(token)[before:])
	})

	// A lingering root whose check names no pull request, and whose work a person confirmed never
	// merged, takes today's re-admission on its todo, which ends the look's task (RetireOpenLook).
	t.Run("a root's re-admission", func(t *testing.T) {
		t.Parallel()
		r := newLookEndsRig(t, base)
		opened := base.Add(-time.Hour)
		r.seedRootCheck(opened, 0)
		confirmOutboxNeverMerged(t, r.pool, lookEndsRoot)
		token, machine := r.readyTester(lookEndsRoot, lookEndsRoot, "ses-root-tester")
		r.deliverUnconfirmedLook(machine, token, opened)
		before := len(r.published(token))

		r.apply("root-readmit", intake.DispatchIssue{
			Key: lookEndsRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "todo", Title: "root", Rank: "A", HandedOver: true,
		})
		r.drain()
		if got := readProductionCheck(t, r.pool, r.records, lookEndsRoot); !got.Open() {
			t.Fatalf("the check after the root's re-admission = %+v, want it open: the re-admission keeps it and ends only the look's task", got)
		}
		assertOldTaskGone(t, "a root's re-admission", machine, lookEndsOldTask, r.published(token)[before:])
	})

	// A child with a check is a child whose work merged, so its todo is a request for new work that
	// starts its next change (D17), and the change closes the check not_run (D6), which ends the
	// look's task. The child's record holds the merge whole, as a merge leaves it: with the check
	// alone, the request would wait for the merge read of its final head and base.
	t.Run("a child's request for new work", func(t *testing.T) {
		t.Parallel()
		r := newLookEndsRig(t, base)
		opened := base.Add(-time.Hour)
		token, machine, check := r.seedChildCheck(opened)
		r.recordMerge(lookEndsChild, check)
		r.deliverUnconfirmedLook(machine, token, opened)
		before := len(r.published(token))

		r.apply("child-request", intake.DispatchIssue{
			Key: lookEndsChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "todo", Title: "child", Parent: lookEndsRoot, Rank: "V",
		})
		r.drain()
		r.checkClosedNotRun(lookEndsChild)
		assertOldTaskGone(t, "a child's request for new work", machine, lookEndsOldTask, r.published(token)[before:])
	})

	// A lingering root with a check is a root whose work merged: its todo starts its next change, as
	// the child's does above.
	t.Run("a root's request for new work", func(t *testing.T) {
		t.Parallel()
		r := newLookEndsRig(t, base)
		opened := base.Add(-time.Hour)
		rootCheck := r.seedRootCheck(opened, 42)
		r.recordMerge(lookEndsRoot, rootCheck)
		token, machine := r.readyTester(lookEndsRoot, lookEndsRoot, "ses-root-tester")
		r.deliverUnconfirmedLook(machine, token, opened)
		before := len(r.published(token))

		r.apply("root-request", intake.DispatchIssue{
			Key: lookEndsRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "todo", Title: "root", Rank: "A", HandedOver: true,
		})
		r.drain()
		r.checkClosedNotRun(lookEndsRoot)
		assertOldTaskGone(t, "a root's request for new work", machine, lookEndsOldTask, r.published(token)[before:])
	})

	t.Run("a check closed by its bound while the issue runs again", func(t *testing.T) {
		t.Parallel()
		r := newLookEndsRig(t, base)
		opened := base.Add(-time.Hour)
		r.openTree(lookEndsRoot)
		running := record.Issue{
			Key: lookEndsRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: lookEndsRoot, Title: "root", Phase: phase.Implementing,
			Generation: 2, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 2,
		}
		check := record.ProductionCheck{
			Issue: lookEndsRoot, Project: "LEGION", Tree: lookEndsRoot, Repo: "acme/widgets",
			Number: 42, MergeSHA: "merge-42", Role: claim.RoleTester,
			OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour),
			Looks: 1, LookOpen: true, LookWakeAt: &opened,
			LastWakeKind: "merge", LastWakeDetail: "merge-42", LastWakeAt: &opened,
			LookID: lookEndsFirstLookID, LookIDLook: 1, LookIDOpenedAt: opened, OpenedGeneration: 1,
		}
		// Look 1's task is queued while the root is done at generation 1 and the look is open, so
		// the look holds and the send keeps it; the root then runs again at generation 2.
		done := running
		done.Phase, done.Generation, done.Status, done.DispatchStatus, done.LastDispatchSeq = phase.Done, 1, "done", "done", 1
		putOutboxIssue(r.t, r.pool, r.records, done)
		putProductionCheck(r.t, r.pool, r.records, check)
		token, machine := r.readyTester(lookEndsRoot, lookEndsRoot, "ses-root-tester")
		r.deliverUnconfirmedLook(machine, token, opened)
		before := len(r.published(token))
		putOutboxIssue(r.t, r.pool, r.records, running)
		holdSlot(r.t, r.pool, lookEndsRoot)
		// Check is still open from generation 1 with look 1 already closed so CheckBound closes it.
		check.LookOpen = false
		putProductionCheck(r.t, r.pool, r.records, check)

		r.clock.set(opened.Add(48 * time.Hour))
		r.apply("check-bound", intake.CheckBound{Issue: lookEndsRoot})
		r.drain()
		if check := readProductionCheck(t, r.pool, r.records, lookEndsRoot); check.Open() || check.Outcome != record.CheckNotRun {
			t.Fatalf("check after bound while running again = %+v, want closed as not_run", check)
		}
		assertOldTaskGone(t, "a check closed by its bound while the issue runs again", machine, lookEndsOldTask, r.published(token)[before:])
	})

	t.Run("a check replaced by a later merge", func(t *testing.T) {
		t.Parallel()
		r := newLookEndsRig(t, base)
		oldOpened := base.Add(-24 * time.Hour)
		r.openTree(lookEndsRoot)
		putOutboxIssue(r.t, r.pool, r.records, record.Issue{
			Key: lookEndsRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: lookEndsRoot, Title: "root", Phase: phase.Implementing,
			Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true, LastDispatchSeq: 1,
		})
		holdSlot(r.t, r.pool, lookEndsRoot)
		parent := lookEndsRoot
		merging := record.Issue{
			Key: lookEndsChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: lookEndsRoot, Parent: &parent, Title: "child", Phase: phase.Merging,
			Generation: 2, Status: "retro", Rank: "V", LastDispatchSeq: 2,
		}
		// Look 1's task of the earlier check is queued while the child is done at generation 1 and
		// the look is open, so the look holds and the send keeps it; the child then runs again at
		// generation 2 and reaches merging.
		done := merging
		done.Phase, done.Generation, done.Status, done.DispatchStatus, done.LastDispatchSeq = phase.Done, 1, "done", "done", 1
		putOutboxIssue(r.t, r.pool, r.records, done)
		putProductionCheck(r.t, r.pool, r.records, record.ProductionCheck{
			Issue: lookEndsChild, Project: "LEGION", Tree: lookEndsRoot, Repo: "acme/widgets",
			Number: 42, MergeSHA: "merge-42", Role: claim.RoleTester,
			OpenedAt: oldOpened, BoundAt: oldOpened.Add(48 * time.Hour),
			Looks: 1, LookOpen: true, LookWakeAt: &oldOpened,
			LastWakeKind: "merge", LastWakeDetail: "merge-42", LastWakeAt: &oldOpened,
			LookID: lookEndsFirstLookID, LookIDLook: 1, LookIDOpenedAt: oldOpened, OpenedGeneration: 1,
		})
		token, machine := r.readyTester(lookEndsRoot, lookEndsChild, "ses-tester-1")
		r.deliverUnconfirmedLook(machine, token, oldOpened)
		before := len(r.published(token))
		putOutboxIssue(r.t, r.pool, r.records, merging)
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := r.records.PutPhase(ctx, tx, record.PhaseRow{
				Issue: lookEndsChild, Role: claim.RoleMerger, Claim: "child-merger", HandoffCommit: "head-44",
			}); err != nil {
				return err
			}
			return r.records.PutPullRequest(ctx, tx, record.PullRequest{
				State: record.PullRequestOpen, Issue: lookEndsChild, Repo: "acme/widgets",
				Number: 44, Branch: "legion/" + lookEndsChild, Base: "main", HeadSHA: "head-44", Failing: []string{},
			})
		}); err != nil {
			t.Fatalf("seed merging child PR: %v", err)
		}

		// Merging PR #44 stands the child in verifying, and the first read of its checks that counts
		// after the merge opens the check of that merge, which replaces the earlier check and starts
		// look 1 of the new check (workflow's openCheckAtRead).
		r.apply("later-merge", intake.PullRequestMerged{
			Repo: "acme/widgets", Number: 44, MergeSHA: "merge-44",
		})
		r.apply("read-after-the-merge", intake.CloseChecksRead{Issue: lookEndsChild, Generation: 2, ReadAt: r.clock.now().Add(time.Second),
			Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: lookEndsChild}}})
		r.drain()
		assertOldTaskGone(t, "a check replaced by a later merge", machine, lookEndsOldTask, r.published(token)[before:])
	})

	t.Run("a start row an older binary queued", func(t *testing.T) {
		t.Parallel()
		r := newLookEndsRig(t, base)
		opened := base.Add(-time.Hour)
		token, machine, _ := r.seedChildCheck(opened)

		// Execute a check start row with no LookID (as queued by an older binary).
		olderRow := mustOutboxRow(t, lookEndsChild, record.SuperviseRequest{
			Op:            "start",
			Tree:          lookEndsRoot,
			Role:          claim.RoleTester,
			Generation:    1,
			CheckLook:     1,
			CheckOpenedAt: opened,
			Task:          lookEndsOldTask,
		}, r.clock.now())
		olderRow.ID = 77
		if err := r.runner.execute(r.ctx, olderRow); err != nil {
			t.Fatalf("execute older check start row: %v", err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		assertOldTaskGone(t, "a start row an older binary queued", machine, lookEndsOldTask, r.published(token))
	})

	t.Run("the boot's re-issue of the same look", func(t *testing.T) {
		t.Parallel()
		r := newLookEndsRig(t, base)
		opened := base.Add(-time.Hour)
		token, machine, check := r.seedChildCheck(opened)
		// Leave the old delivery pending without a shim. With a live shim the send would
		// check the look before publishing, and would drop a task that has no look id.
		check.LookID, check.LookIDLook, check.LookIDOpenedAt = "", 0, time.Time{}
		putProductionCheck(r.t, r.pool, r.records, check)
		if err := machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
			t.Fatalf("start turn: %v", err)
		}
		r.conns.Remove(token)
		if err := machine.Handle(r.ctx, supervise.RequestDeliver{Claim: token, ID: "outbox:older-look-1", Task: lookEndsOlderTask, Generation: 1,
			CheckLook: supervise.CheckLook{Look: 1, OpenedAt: opened}}); err != nil {
			t.Fatalf("deliver the older daemon's look 1 task: %v", err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		if p := machine.Claim().Pending; p == nil || p.Task != lookEndsOlderTask || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
			t.Fatalf("pending after the older daemon's deliver = %+v, want its unsent, unconfirmed task", p)
		}
		before := len(r.published(token))

		// The boot gives look 1 its own id and starts it, replacing the old delivery before
		// the tester reconnects. The next send must carry the new id, not the old task.
		r.boot()
		r.drain()
		r.conns.Register(token, fake.NewConn())
		if err := machine.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
			t.Fatalf("end turn: %v", err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		sent := r.published(token)[before:]
		assertOldTaskGone(t, "the boot's re-issue of the same look", machine, lookEndsOlderTask, sent)
		id := readProductionCheck(t, r.pool, r.records, lookEndsChild).CurrentLookID()
		reached := false
		for _, task := range sent {
			reached = reached || id != "" && task.EventID != "" && strings.Contains(task.Message, intake.LookIDLine(id))
		}
		if p := machine.Claim().Pending; id == "" || !reached || p == nil || p.LookID != id || p.CheckLook.Look != 1 {
			t.Errorf("the boot's re-issue of the same look: look 1's id after the boot = %q, its new task sent %t, pending %+v; want an id, and its task carrying it sent and pending",
				id, reached, p)
		}
	})
}
