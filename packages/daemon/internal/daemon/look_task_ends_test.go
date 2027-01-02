package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const (
	lookEndsRoot        = "LEGION-208"
	lookEndsChild       = "LEGION-209"
	lookEndsFirstLookID = "LOOKIDFIRSTLOOK00000000001"
)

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
		Project:             "LEGION",
		Repositories:        testRepositories,
		Steps:               config.DesignGateRootIssues.Steps(),
		Linger:              time.Hour,
		ProductionCheckRole: claim.RoleTester,
		Clock:               r.clock.now,
	}, quietLogger(), workflowtest.Core)
	admission := admit.New(r.records, r.engine, 3, "LEGION", quietLogger())
	r.handlers = []intake.Handler{blockers.NewMirror(r.records, "LEGION"), r.engine, admission}
	r.answers = &workflowRuntime{pool: pool, records: r.records, engine: r.engine, handlers: r.handlers, dispatchProject: "LEGION", log: quietLogger()}

	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	conns := sup.deps.Conns.(*fake.Conns)
	sup.store = st
	sup.deps.Store = st
	sup.deps.StepStands = r.answers.stepStands
	sup.deps.LookHolds = r.answers.lookHolds
	sup.deps.RootHears = r.answers.rootHears
	sup.deps.RootTask = r.answers.rootTask
	sup.OnDurableState(r.answers.claimDurableState)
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

func (r *lookEndsRig) seedChildCheckOf(opened time.Time, number int) (claim.Token, *supervise.Machine, *fake.Conn, record.ProductionCheck) {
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
		OpenedAt: opened, BoundAt: opened,
		Looks: 1, LookOpen: true, LookWakeAt: &opened,
		LastWakeKind: "merge", LastWakeDetail: "merge-42", LastWakeAt: &opened,
		LookID: lookEndsFirstLookID, LookIDLook: 1, LookIDOpenedAt: opened, OpenedGeneration: 1,
	}
	putProductionCheck(r.t, r.pool, r.records, check)
	token, machine, conn := r.readyTester(lookEndsRoot, lookEndsChild, "ses-tester-1")
	return token, machine, conn, check
}

func (r *lookEndsRig) readyTester(tree, issue, session string) (claim.Token, *supervise.Machine, *fake.Conn) {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, claim.RoleTester)
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{
		Token: token, Project: "legion", Tree: tree, Issue: issue, Role: claim.RoleTester,
		State: supervise.StateQueued,
	})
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
	return token, machine, conn
}
