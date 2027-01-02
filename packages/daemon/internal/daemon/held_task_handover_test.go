package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	heldTaskRoot    = "LEGION-310"
	heldTaskChild   = "LEGION-311"
	heldTaskProject = "LEGION"
)

type heldTaskRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	records   record.Store
	engine    *workflow.Engine
	admission *admit.Admission
	trees     *store.Store
	sup       *supervisor
	runner    *outbox
	conn      *fake.Conn
	token     claim.Token
	root      record.Issue
	child     record.Issue
	at        time.Time
	decided   int
}

type heldTaskOption func(*heldTaskRig)

func newHeldTaskRig(t *testing.T, options ...heldTaskOption) *heldTaskRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: heldTaskProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	trees := outboxTreeStore(t, pool, heldTaskRoot)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = keptClaimStore{Store: trees}

	conn := fake.NewConn()
	token := mustClaimToken(t, heldTaskRoot, claim.RoleArchitect)
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	parent := heldTaskRoot
	rig := &heldTaskRig{
		t: t, ctx: ctx, pool: pool, records: records, engine: engine,
		admission: admit.New(records, engine, 2, heldTaskProject, quietLogger()),
		trees:     trees, sup: sup, conn: conn, token: token,
		at: time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC),
		root: record.Issue{Key: heldTaskRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: heldTaskProject, Tree: heldTaskRoot, Title: "Root", Phase: phase.Admitted, Generation: 1,
			Status: "in_progress", Rank: "A", LastDispatchSeq: 1},
		child: record.Issue{Key: heldTaskChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: heldTaskProject, Tree: heldTaskRoot, Parent: &parent, Title: "Child", Phase: phase.Planning,
			Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1},
	}
	rig.runner = &outbox{
		log: quietLogger(), pool: pool, dispatchProject: heldTaskProject, records: records, supervisor: sup,
		notices: &outboxPublisher{}, handlers: []intake.Handler{engine, rig.admission}, engine: engine, trees: trees,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), gatedSteps: engine.GatedSteps(), now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + heldTaskRoot}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	rig.put(rig.root)
	rig.put(rig.child)
	for _, option := range options {
		option(rig)
	}
	rig.launchArchitect()
	return rig
}

func (r *heldTaskRig) put(issue record.Issue) {
	r.t.Helper()
	putOutboxIssue(r.t, r.pool, r.records, issue)
}

func (r *heldTaskRig) launchArchitect() {
	r.t.Helper()
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: heldTaskRoot,
		Issue: heldTaskRoot, Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		r.t.Fatalf("create the architect claim: %v", err)
	}
	if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: r.token}); err != nil {
		r.t.Fatalf("spawn the architect: %v", err)
	}
	r.bootArchitect(machine, "the architect")
	if got := machine.Claim().State; !supervise.SaidReady(got) {
		r.t.Fatalf("the architect after its ready = %s, want a claim that can be prompted", got)
	}
}

func (r *heldTaskRig) bootArchitect(machine *supervise.Machine, who string) {
	r.t.Helper()
	launch := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: r.token, Generation: launch},
		supervise.RequestRegister{Claim: r.token, Generation: launch, Session: "ses-architect", SessionFile: "/tmp/architect.jsonl"},
		supervise.RequestReady{Claim: r.token, Generation: launch, Session: "ses-architect"},
	} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T for %s: %v", ev, who, err)
		}
	}
	testwait.Returns(r.t, who+"'s machine's decisions in flight to end", machine.Wait)
}

func (r *heldTaskRig) decide(issue string) string {
	r.t.Helper()
	r.decided++
	ref := fmt.Sprintf("dispatch://%s/ask/ask-%04d", issue, r.decided)
	r.at = r.at.Add(time.Minute)
	outcome := record.RelayNone
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Issue(r.ctx, tx, heldTaskRoot)
		if err != nil || stored == nil {
			return err
		}
		outcome, err = record.RelayParkedDecision(r.ctx, tx, r.records, issue, *stored, true,
			record.ParkedDecision{Ref: ref, Decision: record.DecisionAskAnswered,
				Actor: "user:alice", At: r.at}, nil)
		return err
	}); err != nil {
		r.t.Fatalf("keep the decision %s: %v", ref, err)
	}
	if outcome != record.RelayKept && outcome != record.RelayKeptParked {
		r.t.Fatalf("the decision %s on %s was not kept: outcome %v", ref, issue, outcome)
	}
	return ref
}

func (r *heldTaskRig) linger() {
	r.t.Helper()
	until := time.Now()
	r.root.Phase, r.root.Status, r.root.LingerUntil = phase.Done, "done", &until
	r.put(r.root)
}

func (r *heldTaskRig) readmit() {
	r.t.Helper()
	r.root.Generation++
	r.root.TreeGeneration = r.root.Generation
	r.root.Phase, r.root.Status, r.root.LingerUntil = phase.Admitted, "in_progress", nil
	readmitOutboxRoot(r.t, r.pool, r.records, r.root)
}

func (r *heldTaskRig) enqueueStart() int64 {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		task, named, err := r.engine.ParkedDecisionTask(r.ctx, tx, r.root)
		if err != nil {
			return err
		}
		return r.engine.EnqueueNaming(r.ctx, tx, r.root.Key, r.root.Key, record.SuperviseRequest{Op: "start",
			Tree: r.root.Tree, Role: claim.RoleArchitect, Generation: r.root.Generation, Task: task, Kept: named},
			named, time.Now())
	}); err != nil {
		r.t.Fatalf("enqueue the architect start of generation %d: %v", r.root.Generation, err)
	}
	var id int64
	if err := r.pool.QueryRow(r.ctx, "select max(id) from outbox").Scan(&id); err != nil {
		r.t.Fatalf("read the start row just enqueued: %v", err)
	}
	return id
}

func (r *heldTaskRig) runRow(id int64) (said string) {
	r.t.Helper()
	runLeased(r.t, r.runner, id)
	said, _ = wordsOfStart(r.t, r.runner, id)
	if machine, found := r.sup.Machine(r.token); found {
		testwait.Returns(r.t, "the architect's machine's decisions in flight to end", machine.Wait)
	}
	return said
}
