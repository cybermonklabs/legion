package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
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

const builderProject = "LEGION"

const (
	builderWaitingRoot   = "LEGION-2602"
	builderLingeringRoot = "LEGION-2603"
	builderMember        = "LEGION-2604"
	builderTestingRoot   = "LEGION-2605"
	builderPlanningRoot  = "LEGION-2606"
)

type builderRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	records   record.Store
	st        *store.Store
	engine    *workflow.Engine
	admission *admit.Admission
	sup       *supervisor
	rt        *fake.Runtime
	runner    *outbox
	workers   map[claim.Token]*fake.Conn
	ran       int64
}

func newBuilderRig(t *testing.T) *builderRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: builderProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, builderProject, quietLogger())
	answers := &workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine, admission}, log: quietLogger()}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = st
	sup.deps.StepStands = answers.stepStands
	sup.deps.RootHears = answers.rootHears
	sup.deps.RootTask = answers.rootTask
	sup.OnDurableState(answers.claimDurableState)
	return &builderRig{
		t: t, ctx: ctx, pool: pool, records: records, st: st, engine: engine, admission: admission, sup: sup, rt: rt,
		workers: map[claim.Token]*fake.Conn{},
		runner: &outbox{
			log: quietLogger(), pool: pool, dispatchProject: builderProject, records: records, supervisor: sup,
			handlers: []intake.Handler{engine, admission}, trees: st, tokens: outboxTokens{}, project: "legion",
			stateDir: t.TempDir(), now: time.Now,
			acts: outboxActs{provision: func(_ context.Context, req workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + req.Issue}, nil
			}},
			owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		},
	}
}

func (r *builderRig) dsn() string { return r.pool.Config().ConnString() }

func (r *builderRig) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	return mustClaimToken(r.t, issue, role)
}

func (r *builderRig) put(issues ...record.Issue) {
	r.t.Helper()
	for _, issue := range issues {
		putOutboxIssue(r.t, r.pool, r.records, issue)
	}
}

func (r *builderRig) openTree(root string) {
	r.t.Helper()
	if _, err := r.st.OpenTreeLifecycle(r.ctx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
		r.t.Fatalf("open the lifecycle of %s: %v", root, err)
	}
}

func builderSession(issue string, role claim.Role) (session, file string) {
	return "ses_" + issue + "_" + string(role), "/sessions/" + issue + "-" + string(role) + ".jsonl"
}

func (r *builderRig) live(tree, issue string, role claim.Role) supervise.Claim {
	r.t.Helper()
	token := r.token(issue, role)
	session, file := builderSession(issue, role)
	return supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: issue, Role: role, Generation: 1,
		State: supervise.StateReady, Session: session, SessionFile: file,
		PluginContract: r.sup.deps.PluginContract, Locator: workingPane(token)}
}

func (r *builderRig) suspended(tree, issue string, role claim.Role) supervise.Claim {
	r.t.Helper()
	c := r.live(tree, issue, role)
	c.State, c.Locator = supervise.StateQueued, nil
	return c
}

func (r *builderRig) admitClaims(claims ...supervise.Claim) {
	r.t.Helper()
	for _, c := range claims {
		if _, err := r.st.AdmitClaim(r.ctx, c); err != nil {
			r.t.Fatalf("admit %s: %v", c.Token, err)
		}
	}
}

func (r *builderRig) restoreClaims() {
	r.t.Helper()
	claims, err := snapshotClaims(r.ctx, r.st, "legion")
	if err != nil {
		r.t.Fatalf("read the seeded claims: %v", err)
	}
	if _, err := r.sup.restore(r.ctx, claims); err != nil {
		r.t.Fatalf("restore the seeded claims: %v", err)
	}
	for _, c := range claims {
		r.worker(c.Token)
	}
}

func (r *builderRig) worker(token claim.Token) *fake.Conn {
	if conn, ok := r.workers[token]; ok {
		return conn
	}
	conn := fake.NewConn()
	r.sup.deps.Conns.(*fake.Conns).Register(token, conn)
	r.workers[token] = conn
	return conn
}

func (r *builderRig) apply(id string, fact intake.Fact) {
	r.t.Helper()
	applyFact(r.t, r.pool, "test", id, fact, r.engine, r.admission)
}

func (r *builderRig) complete(id string, fact intake.HandoffComplete) {
	r.t.Helper()
	applyCompletion(r.t, r.pool, id, fact, r.engine, r.admission)
}

func (r *builderRig) run() {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, kind, issue, payload from outbox
		where kind = 'supervise' and payload->>'op' = 'start' and id > $1 order by id`, r.ran)
	if err != nil {
		r.t.Fatalf("read the start rows: %v", err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		return out, row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload)
	})
	if err != nil {
		r.t.Fatalf("scan the start rows: %v", err)
	}
	if len(queued) == 0 {
		r.t.Fatalf("no start row past row %d: the builder wrote none", r.ran)
	}
	for _, row := range queued {
		row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
		if err := r.runner.execute(r.ctx, row); err != nil {
			r.t.Fatalf("run the start row %d of %s: %v", row.ID, row.Issue, err)
		}
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.FinishOutbox(r.ctx, tx, row.ID, row.LeaseToken)
		}); err != nil {
			r.t.Fatalf("finish the start row %d: %v", row.ID, err)
		}
		r.ran = row.ID
	}
	r.settle()
}

func (r *builderRig) settle() {
	for _, m := range r.sup.supervised() {
		testwait.Returns(r.t, "the machine's decisions in flight to end", m.Wait)
	}
}

func (r *builderRig) machine(issue string, role claim.Role) *supervise.Machine {
	r.t.Helper()
	m, ok := r.sup.Machine(r.token(issue, role))
	if !ok {
		r.t.Fatalf("%s holds no claim of its %s", issue, role)
	}
	return m
}

func (r *builderRig) claimOf(issue string, role claim.Role) supervise.Claim {
	r.t.Helper()
	return r.machine(issue, role).Claim()
}

func (r *builderRig) handle(issue string, role claim.Role, ev supervise.Event) {
	r.t.Helper()
	m := r.machine(issue, role)
	if err := m.Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("%s's %s handled %T: %v", issue, role, ev, err)
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", m.Wait)
}

func (r *builderRig) boot(issue string, role claim.Role) {
	r.t.Helper()
	token := r.token(issue, role)
	r.worker(token)
	c := r.claimOf(issue, role)
	session, file := c.Session, c.SessionFile
	if session == "" {
		session, file = builderSession(issue, role)
	}
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: c.Generation},
		supervise.RequestRegister{Claim: token, Generation: c.Generation, Session: session, SessionFile: file},
		supervise.RequestReady{Claim: token, Generation: c.Generation, Session: session},
	} {
		r.handle(issue, role, ev)
	}
	if got := r.claimOf(issue, role).State; !supervise.SaidReady(got) {
		r.t.Fatalf("%s's %s after its ready is %s, want a claim that can be prompted", issue, role, got)
	}
}

func (r *builderRig) delivered(issue string, role claim.Role) []string {
	r.t.Helper()
	conn, ok := r.workers[r.token(issue, role)]
	if !ok {
		return nil
	}
	var ids []string
	for _, prompt := range conn.Prompts() {
		ids = append(ids, prompt.DeliveryID)
	}
	return ids
}

func (r *builderRig) wantSent(issue string, role claim.Role, id string) {
	r.t.Helper()
	if got := r.delivered(issue, role); !slices.Equal(got, []string{id}) {
		r.t.Errorf("%s's %s was prompted with %v, want its task %s once", issue, role, got, id)
	}
}

func (r *builderRig) wantNothingSent(issue string, role claim.Role) {
	r.t.Helper()
	if held := r.claimOf(issue, role).Pending; held != nil {
		r.t.Errorf("%s's %s holds %+v, want no task", issue, role, held)
	}
	if got := r.delivered(issue, role); len(got) != 0 {
		r.t.Errorf("%s's %s was prompted with %v, want nothing sent", issue, role, got)
	}
}

func (r *builderRig) heldTask(issue string, role claim.Role) supervise.Delivery {
	r.t.Helper()
	held := r.claimOf(issue, role).Pending
	if held == nil {
		r.t.Fatalf("%s's %s holds no task after the builder's start row ran", issue, role)
	}
	return *held
}

func TestEachBuildersTaskReachesItsOwnRoleOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(r *builderRig)
	}{
		{"a production check's look reaches its role naming no phase", aLookNamesNoPhase},
		{"the root architect's start from admission reaches the architect naming no phase", theArchitectsStartNamesNoPhase},
		{"a mid-phase re-admission sends the phase owner alone its task", aReadmissionSendsThePhaseOwnerAlone},
		{"the resume task of a phase owner that comes back ready is sent once", aReadyOwnersResumeTaskIsSentOnce},
		{"a transition's phase start goes at once beside another role's turn", aPhaseStartGoesAtOnceBesideATurn},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.run(newBuilderRig(t)) })
	}
}

func aLookNamesNoPhase(r *builderRig) {
	root := checkRoot()
	check := openCheck(root, "a1b2c3d4")
	check.LookOpen = false
	r.put(root)
	putProductionCheck(r.t, r.pool, r.records, check)
	r.openTree(root.Key)
	r.admitClaims(r.suspended(root.Key, root.Key, claim.RoleImplementer))
	r.restoreClaims()

	r.apply("check-wake", intake.CheckWakeDue{Issue: root.Key, Look: 1, OpenedAt: check.OpenedAt, Reason: "the deploy has not carried the merge"})
	r.run()
	r.boot(root.Key, claim.RoleImplementer)

	look := r.heldTask(root.Key, claim.RoleImplementer)
	if look.Phase != "" || look.CheckLook.Look != 2 || !strings.HasPrefix(look.Task, "Production check of ") {
		r.t.Fatalf("the implementer holds %+v, want look 2 of the check, naming no phase", look)
	}
	r.wantSent(root.Key, claim.RoleImplementer, look.ID)
}

func theArchitectsStartNamesNoPhase(r *builderRig) {
	const ask = "ask-1"
	r.put(record.Issue{Key: builderWaitingRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: builderProject, Tree: builderWaitingRoot, Title: "root", Phase: phase.Admitted, Generation: 1,
		Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 5})
	r.apply("ask-answered", intake.DispatchAskClosed{Key: builderWaitingRoot, Ask: ask, Kind: record.AskQuestion, State: "answered",
		Actor: alice, Mark: record.EventMark{Seq: 11}})
	r.apply("tick", intake.ControllerTick{})
	r.run()
	r.boot(builderWaitingRoot, claim.RoleArchitect)

	start := r.heldTask(builderWaitingRoot, claim.RoleArchitect)
	if ref := fmt.Sprintf("dispatch://%s/ask/%s", builderWaitingRoot, ask); start.Phase != "" || !strings.Contains(start.Task, ref) {
		r.t.Fatalf("the architect holds %+v, want admission's start naming %s and no phase", start, ref)
	}
	r.wantSent(builderWaitingRoot, claim.RoleArchitect, start.ID)
}

func aReadmissionSendsThePhaseOwnerAlone(r *builderRig) {
	const (
		owner      = claim.RoleImplementer
		taskKey    = "default/build"
		branch     = "legion/LEGION-2604"
		branchHead = "0123456789abcdef0123456789abcdef01234567"
		work       = "Finish the decoder's cancellation handling."
	)
	others := []claim.Role{claim.RolePlanner, claim.RoleTester}
	until := time.Now().Add(time.Hour)
	root := record.Issue{Key: builderLingeringRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: builderProject, Tree: builderLingeringRoot, Title: "Workflow", Phase: phase.Done, Generation: 3, Status: "done",
		Rank: "U", LingerUntil: &until, LastDispatchSeq: 5, HandedOver: true}
	parent := root.Key
	child := record.Issue{Key: builderMember, Repo: root.Repo, DefaultBranch: root.DefaultBranch, GitHubRepo: root.GitHubRepo,
		Project: builderProject, Tree: root.Key, Parent: &parent, Title: "Child", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "V"}
	r.put(root, child)
	r.openTree(root.Key)
	onTheClaimsStore(r.sup, r.st, false)
	r.sup.deps.TaskClaim = r.st.HasTaskClaim
	r.sup.deps.TaskProcessHeld = r.st.TaskProcessHeld
	r.sup.deps.TaskSessionOwed = r.st.TaskSessionOwed
	r.admitClaims(r.suspended(root.Key, root.Key, claim.RoleArchitect), r.suspended(root.Key, child.Key, owner))
	for _, role := range others {
		r.admitClaims(r.suspended(root.Key, child.Key, role))
	}
	r.restoreClaims()

	childRead := make(chan struct{}, 1)
	r.admission.UseTaskReader(func(issue string) {
		if issue == child.Key {
			select {
			case childRead <- struct{}{}:
			default:
			}
		}
	})
	confirmOutboxNeverMerged(r.t, r.pool, root.Key)
	move := root.LastDispatchSeq + 1
	r.apply("todo-again", asTheIssueWorkerReads(r.t, r.pool, intake.DispatchIssue{
		Key: root.Key, ResolvedRepo: root.Repo, Seq: move, Type: "issue.updated",
		Status: "todo", Title: root.Title, Rank: root.Rank, HandedOver: true,
	}))
	r.apply("tick-after-the-readmission", intake.ControllerTick{})
	if got := readIssue(r.t, r.pool, root.Key); got == nil || got.Generation != root.Generation+1 || got.ReadmittedSeq != move {
		r.t.Fatalf("root after the move to Todo = %+v, want generation %d re-admitted at revision %d", got, root.Generation+1, move)
	}
	if got := readIssue(r.t, r.pool, child.Key); got == nil || got.Tree != root.Key || got.Phase != child.Phase {
		r.t.Fatalf("returning child = %+v, want it still %s under %s", got, child.Phase, root.Key)
	}
	select {
	case <-childRead:
	default:
		r.t.Fatalf("readmission did not request a current task read for %s", child.Key)
	}

	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutSlot(ctx, tx, record.Slot{Issue: child.Key, Index: 1, AdmittedAt: time.Now()})
	}); err != nil {
		r.t.Fatalf("record native admission of the active child: %v", err)
	}
	pull := dispatch.WorkflowPull{Repository: child.Repo, Number: 17, Head: branchHead, State: "open", Base: child.DefaultBranch}
	definition := dispatch.WorkflowTask{ID: "build", Role: string(owner), Agent: string(owner), Type: "implementation",
		Text: work + " Continue on branch " + branch + ".", Repository: pull.Repository, PullRequest: pull.Number}
	board := newReadmitTaskBoard(builderProject)
	board.placement = report.Placement{Workspace: "issue", PlaceKey: child.Key, Repository: pull.Repository, Revision: pull.Head, PullRequest: pull.Number}
	workflow := &workflowRuntime{pool: r.pool, bootStore: r.st, dispatch: board, dispatchProject: builderProject,
		projectID: "legion", outbox: r.runner, log: quietLogger()}
	snapshot := dispatch.WorkflowSnapshot{Issue: child.Key, Project: builderProject, Open: true, Status: child.Status, Revision: 1,
		Parent: &dispatch.WorkflowTaskReference{Issue: root.Key}, Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan: &dispatch.WorkflowPlan{Source: "default", Tasks: []dispatch.WorkflowTask{
			{ID: "plan", Role: string(claim.RolePlanner)}, definition, {ID: "test", Role: string(claim.RoleTester), Needs: []string{definition.ID}},
		}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "plan", Key: "default/plan", Role: string(claim.RolePlanner), CompletedWithoutCommit: true},
			{ID: definition.ID, Key: taskKey, Role: definition.Role, Ready: true, ReadinessRevision: 1},
			{ID: "test", Key: "default/test", Role: string(claim.RoleTester)},
		},
		PullRequests: []dispatch.WorkflowPull{pull},
	}
	reconcile := func(stage string) {
		r.t.Helper()
		if err := workflow.applyTaskSnapshot(r.ctx, snapshot, nil, nil); err != nil {
			r.t.Fatalf("%s: %v", stage, err)
		}
		r.settle()
	}
	reconcile("take the ready task")
	grants := board.granted()
	if len(grants) != 1 || len(r.rt.CallsOf("Spawn"))+len(r.rt.CallsOf("Resume")) != 0 {
		r.t.Fatalf("the ready snapshot gave %d grants, %d spawns and %d resumes, want one grant and no process before launch authority",
			len(grants), len(r.rt.CallsOf("Spawn")), len(r.rt.CallsOf("Resume")))
	}
	team, err := r.st.TaskTeamRun(r.ctx, child.Key)
	if err != nil || team == "" {
		r.t.Fatalf("read the child's task team: %q, %v", team, err)
	}
	snapshot.Revision++
	snapshot.Tasks[1] = dispatch.WorkflowTaskSlot{ID: definition.ID, Key: taskKey, Role: definition.Role,
		TeamRun: team, Attempt: grants[0], LaunchReady: true, ReadinessRevision: snapshot.Revision}
	snapshot.Attempts = []dispatch.WorkflowAttempt{{
		ID: grants[0], Task: definition.ID, TaskKey: taskKey, TeamRun: team, Definition: definition, Current: true,
	}}
	reconcile("start the confirmed task")
	identity := claim.TaskLaunch{Issue: child.Key, Task: taskKey, Attempt: grants[0], Launch: 1}
	launch, err := r.st.ReadTaskLaunch(r.ctx, identity, team)
	worker := r.token(child.Key, owner)
	if err != nil || launch.Claim != worker || launch.ProcessLocator == nil || launch.BindingID == "" {
		r.t.Fatalf("launch of the child's implementation = %+v (%v), want a bound process for %s", launch, err, worker)
	}
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: identity.Launch, BindingID: launch.BindingID, Placement: &board.placement}}
	r.boot(child.Key, owner)
	reconcile("deliver to the ready implementer")
	reconcile("reconcile the same authorized attempt again")

	resume := r.heldTask(child.Key, owner)
	if resume.TaskLaunch == nil || *resume.TaskLaunch != identity || resume.TaskLaunchProof != launch.TaskLaunchProof {
		r.t.Fatalf("the implementer holds %+v, want task %+v under binding %s", resume, identity, launch.BindingID)
	}
	r.wantSent(child.Key, owner, launch.BindingID)
	for _, prompt := range r.workers[worker].Prompts() {
		for _, want := range []string{work, branch, pull.Repository, pull.Head, fmt.Sprintf("#%d", pull.Number)} {
			if !strings.Contains(prompt.Message, want) {
				r.t.Errorf("the implementer's task omitted %q: %s", want, prompt.Message)
			}
		}
	}
	restored, _ := builderSession(child.Key, owner)
	bound, err := r.st.ReadTaskLaunch(r.ctx, identity, team)
	if err != nil || bound.Session != restored {
		r.t.Fatalf("the task launch bound session %q (%v), want the retained session %q", bound.Session, err, restored)
	}
	if resumes := resumesOf(r.rt, worker); len(resumes) != 1 || len(r.rt.CallsOf("Resume")) != 1 || len(r.rt.CallsOf("Spawn")) != 0 {
		r.t.Fatalf("the child resumed its implementer %d times, resumed %d processes and spawned %d, want only the implementer's one resume",
			len(resumes), len(r.rt.CallsOf("Resume")), len(r.rt.CallsOf("Spawn")))
	}
	for _, role := range others {
		r.wantNothingSent(child.Key, role)
	}
}

func aReadyOwnersResumeTaskIsSentOnce(r *builderRig) {
	issue := record.Issue{Key: builderTestingRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: builderProject, Tree: builderTestingRoot, Title: "Workflow", Phase: phase.Testing, Generation: 1,
		Status: "in_progress", Rank: "U", HandedOver: true}
	seedWorkflowTree(r.t, r.dsn(), "legion", issue, r.live(issue.Key, issue.Key, claim.RoleImplementer),
		r.live(issue.Key, issue.Key, claim.RoleTester))
	r.restoreClaims()

	tester := r.claimOf(issue.Key, claim.RoleTester)
	r.handle(issue.Key, claim.RoleTester, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *tester.Locator, Kind: runtime.Gone, At: time.Now()}})
	r.boot(issue.Key, claim.RoleTester)
	if resumed := len(resumesOf(r.rt, tester.Token)); resumed != 1 {
		r.t.Fatalf("the tester's death relaunched its session %d times, want once", resumed)
	}
	start := theOneStartRow(r.t, r.pool, issue.Key)
	if start.role != claim.RoleTester || start.stands != phase.Testing || start.task != resumeTaskOf(r.t, r.pool, r.engine, issue.Key) {
		r.t.Fatalf("the ready wrote the start %+v, want the tester's testing resume task", start)
	}
	r.run()

	resume := r.heldTask(issue.Key, claim.RoleTester)
	if want := fmt.Sprintf("%s%d", outboxDeliveryPrefix, start.row.ID); resume.ID != want {
		r.t.Fatalf("the tester holds %+v, want the task of the ready's start row, %s", resume, want)
	}
	r.wantSent(issue.Key, claim.RoleTester, resume.ID)
	r.wantNothingSent(issue.Key, claim.RoleImplementer)
}

func aPhaseStartGoesAtOnceBesideATurn(r *builderRig) {
	issue := record.Issue{Key: builderPlanningRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: builderProject, Tree: builderPlanningRoot, Title: "Workflow", Phase: phase.Planning, Generation: 1,
		Status: "in_progress", Rank: "U", HandedOver: true}
	planner := r.token(issue.Key, claim.RolePlanner)
	seedWorkflowTree(r.t, r.dsn(), "legion", issue, r.live(issue.Key, issue.Key, claim.RolePlanner))
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RolePlanner, Claim: planner})
	}); err != nil {
		r.t.Fatalf("record the planner's phases row: %v", err)
	}
	r.restoreClaims()

	r.handle(issue.Key, claim.RolePlanner, supervise.StreamTurnStart{Claim: planner})
	r.complete("plan-complete", intake.HandoffComplete{Generation: 1, Issue: issue.Key, Role: claim.RolePlanner, Claim: planner,
		Summary: "planned", HandoffRecord: "plan-1", HandoffVersion: 1})
	start := theOneStartRow(r.t, r.pool, issue.Key)
	if start.role != claim.RoleImplementer || start.stands != phase.Implementing || start.task == "" {
		r.t.Fatalf("the planner's completion wrote the start %+v, want the implementer's, carrying its implementing task", start)
	}
	r.run()
	r.boot(issue.Key, claim.RoleImplementer)

	task := r.heldTask(issue.Key, claim.RoleImplementer)
	if want := fmt.Sprintf("%s%d", outboxDeliveryPrefix, start.row.ID); task.ID != want {
		r.t.Fatalf("the implementer holds %+v, want the task of the transition's start row, %s", task, want)
	}
	r.wantSent(issue.Key, claim.RoleImplementer, task.ID)
	if c := r.claimOf(issue.Key, claim.RolePlanner); c.State != supervise.StateWorking {
		r.t.Errorf("the planner is %s once the implementer's task went, want its turn still open", c.State)
	}
	if got := r.delivered(issue.Key, claim.RolePlanner); len(got) != 0 {
		r.t.Errorf("the planner was prompted with %v, want nothing: it was sent no task", got)
	}
}
