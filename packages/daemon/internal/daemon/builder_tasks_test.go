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
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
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
		supervise.RequestRegister{Claim: token, Generation: c.Generation, Session: session, SessionFile: file,
			PluginContract: r.sup.deps.PluginContract},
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
	until := time.Now().Add(time.Hour)
	root := record.Issue{Key: builderLingeringRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: builderProject, Tree: builderLingeringRoot, Title: "Workflow", Phase: phase.Done, Generation: 3, Status: "done",
		Rank: "U", LingerUntil: &until, LastDispatchSeq: 5, HandedOver: true}
	parent := root.Key
	r.put(root, record.Issue{Key: builderMember, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: builderProject, Tree: root.Key, Parent: &parent, Title: "Child", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 7, HandedOver: true})
	r.openTree(root.Key)
	otherRoles := []claim.Role{claim.RolePlanner, claim.RoleTester}
	onTheClaimsStore(r.sup, r.st, false)
	for _, role := range otherRoles {
		r.admitClaims(r.live(root.Key, builderMember, role))
	}
	r.restoreClaims()
	for _, role := range otherRoles {
		observer := r.claimOf(builderMember, role)
		if observer.State != supervise.StateReady || observer.Session == "" || observer.Locator == nil {
			r.t.Fatalf("the observing %s must already be ready: %+v", role, observer)
		}
	}

	confirmOutboxNeverMerged(r.t, r.pool, root.Key)
	r.apply("todo-again", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated",
		Status: "todo", StatusChanged: true, Title: root.Title, Rank: root.Rank, HandedOver: true})
	r.apply("tick-after-the-readmission", intake.ControllerTick{})
	back := readIssue(r.t, r.pool, root.Key)
	if back == nil || back.Generation != 4 || back.ReadmittedSeq != 6 || back.Status != "in_progress" {
		r.t.Fatalf("the root after its move to todo at 6 = %+v, want generation 4 admitted at 6", back)
	}
	if open, err := store.ReadOnly(r.ctx, r.pool, "check the returning root's design gate", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		_, gate, err := record.RootFacts(ctx, r.records, tx, *back, r.engine.GatedSteps())
		return gate.Open(), err
	}); err != nil || open {
		r.t.Fatalf("the re-admitted root's design gate is open=%t, err=%v, want a closed gate", open, err)
	}

	const (
		task  = "default/implementation"
		brief = "Finish the child's already approved implementation."
		model = "old-provider/old-model"
		head  = "0123456789abcdef0123456789abcdef01234567"
	)
	definition := dispatch.WorkflowTask{ID: "implementation", Role: "implementer", Type: "implementation",
		Agent: "implementer", Text: brief, Repository: "acme/widgets", Model: model}
	snapshot := dispatch.WorkflowSnapshot{
		Issue: builderMember, Project: builderProject, Revision: 7, Open: true, Labeled: true, Status: "in_progress",
		Parent:    &dispatch.WorkflowTaskReference{Issue: root.Key, TaskKey: "child-work"},
		Admission: dispatch.WorkflowAdmission{Eligible: true},
		Approval:  dispatch.WorkflowApprovalBasis{Required: true, Approved: true},
		Plan:      &dispatch.WorkflowPlan{Generation: 1, Source: "default", Tasks: []dispatch.WorkflowTask{definition}},
		Tasks:     []dispatch.WorkflowTaskSlot{{ID: "implementation", Key: task, Role: "implementer", Ready: true, ReadinessRevision: 7}},
	}
	board := newReadmitTaskBoard(builderProject)
	placement := report.Placement{Workspace: "issue", PlaceKey: builderMember, Repository: "acme/widgets", Revision: head}
	board.placement = placement
	spawnedAt := make(chan report.Placement, 1)
	r.rt.OnSpawn = func(ctx context.Context) error {
		spec, found := taskLaunchFrom(ctx)
		if !found {
			return fmt.Errorf("the implementer's start has no native task placement")
		}
		select {
		case spawnedAt <- spec.Placement:
			return nil
		default:
			return fmt.Errorf("the runtime started another process for %+v", spec.Placement)
		}
	}
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = r.st.HasTaskClaim, r.st.TaskProcessHeld
	r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{model}}}
	w := &workflowRuntime{pool: r.pool, records: r.records, bootStore: r.st, dispatch: board, admission: r.admission,
		dispatchProject: builderProject, projectID: "legion", outbox: r.runner, log: quietLogger(), now: time.Now}
	r.admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		if key != builderMember {
			return dispatch.WorkflowSnapshot{}, fmt.Errorf("unexpected task admission read for %s", key)
		}
		return snapshot, nil
	}, func(string) {})
	r.admission.UseTaskWorkReadiness(w.taskWorkNeedsSlot)
	var checked []record.SlotReservation
	var checkRevision int64
	r.admission.UseTaskGrantFence(func(_ context.Context, reservation record.SlotReservation) (int64, error) {
		checked = append(checked, reservation)
		return checkRevision, nil
	})
	seedFixtureRank(r.t, r.pool, builderProject, []string{builderMember}, nil, nil)
	ctx := r.admission.ReadTaskAdmission(r.ctx, []string{builderMember})
	ctx = blockers.WithNativeAdmission(ctx, r.admission.UsesTypedAdmission)
	admitMember := func(ctx context.Context) {
		r.t.Helper()
		if err := store.TransactAdmission(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := r.admission.Apply(ctx, tx, intake.ControllerTick{})
			return err
		}); err != nil {
			r.t.Fatalf("admit the active child under its current Dispatch eligibility: %v", err)
		}
		if err := testrank.DrainAdmission(ctx, r.pool, r.admission, r.engine, r.admission); err != nil {
			r.t.Fatal(err)
		}
	}
	reserve := func() record.SlotReservation {
		r.t.Helper()
		admitMember(ctx)
		if got := slotHolders(r.t, r.pool); !slices.Equal(got, []string{builderLingeringRoot}) {
			r.t.Fatalf("the admitted issues before the Dispatch check are %v, want only the root", got)
		}
		pending, err := store.ReadOnly(ctx, r.pool, "read the child's admission reservation", r.records.SlotReservations)
		if err != nil || len(pending) != 1 || pending[0].ID == "" || pending[0].Issue != builderMember ||
			pending[0].Revision != 7 || pending[0].MoveToActive {
			r.t.Fatalf("the admission reservations are %+v, err %v, want one for the active child at revision 7", pending, err)
		}
		return pending[0]
	}
	check := func(reservation record.SlotReservation) context.Context {
		r.t.Helper()
		count := len(checked)
		after, err := r.admission.ReadTaskGrantChecks(ctx, []record.SlotReservation{reservation})
		if err != nil || len(checked) != count+1 || checked[count].ID != reservation.ID || checked[count].Revision != 7 {
			r.t.Fatalf("the Dispatch check used %+v, err %v, want reservation %s at revision 7 exactly once", checked[count:], err, reservation.ID)
		}
		return after
	}

	reconcile := func() {
		r.t.Helper()
		if err := w.applyTaskSnapshot(r.ctx, snapshot, nil, nil); err != nil {
			r.t.Fatalf("reconcile the child's task: %v", err)
		}
	}
	refused := reserve()
	admitMember(check(refused))
	reconcile()
	if slots, grants, spawns := slotHolders(r.t, r.pool), board.granted(), r.rt.CallsOf("Spawn"); !slices.Equal(slots, []string{builderLingeringRoot}) ||
		len(grants) != 0 || len(spawns) != 0 {
		r.t.Fatalf("after Dispatch refused the slot, holders=%v grants=%v spawns=%+v, want only the root's slot and no attempt or process",
			slots, grants, spawns)
	}
	retry := reserve()
	if retry.ID == refused.ID {
		r.t.Fatalf("the child's retry kept refused reservation %s, want a new reservation", refused.ID)
	}
	checkRevision = 7
	admitMember(check(retry))
	if got := slotHolders(r.t, r.pool); !slices.Equal(got, []string{builderLingeringRoot, builderMember}) {
		r.t.Fatalf("the admitted issues are %v, want the returning root and its eligible child on separate slots", got)
	}
	reconcile()
	granted := board.granted()
	team, err := r.st.TaskTeamRun(r.ctx, builderMember)
	if len(granted) != 1 || team == "" || err != nil {
		r.t.Fatalf("the child has %d granted attempts and team %q, err %v, want one granted attempt and its own team", len(granted), team, err)
	}
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: granted[0], TaskKey: task, TeamRun: team, Definition: definition, Current: true}}
	snapshot.Tasks[0].Ready, snapshot.Tasks[0].LaunchReady = false, true
	snapshot.Tasks[0].Attempt, snapshot.Tasks[0].TeamRun = granted[0], team
	reconcile()
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Agent: "implementer", Placement: &board.placement}}
	r.boot(builderMember, claim.RoleImplementer)
	ready := r.claimOf(builderMember, claim.RoleImplementer)
	if ready.State != supervise.StateReady || ready.Session != "ses_LEGION-2604_implementer" ||
		ready.WorkingRepository == nil || ready.WorkingRepository.StringOrEmpty() != "acme/widgets" {
		r.t.Fatalf("the child's started implementer is %s in session %q with repository %v, want the ready worker on acme/widgets",
			ready.State, ready.Session, ready.WorkingRepository)
	}
	reconcile()
	reconcile()

	launch, found, err := r.st.LatestTaskLaunch(r.ctx, builderMember, task, granted[0])
	if err != nil || !found || launch.Launch != 1 || launch.Claim != r.token(builderMember, claim.RoleImplementer) ||
		launch.Session != "ses_LEGION-2604_implementer" || launch.EndedAt != nil {
		r.t.Fatalf("the child's task launch is %+v, found %t, err %v, want one live launch bound to its implementer's session", launch, found, err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 || calls[0].Spec.Claim != launch.Claim ||
		calls[0].Spec.Role != claim.RoleImplementer || calls[0].Spec.Issue != builderMember {
		r.t.Errorf("the runtime started %+v, want only the child's implementer", calls)
	}
	select {
	case got := <-spawnedAt:
		if got != placement {
			r.t.Errorf("the runtime started at %+v, want the child's issue workspace at %+v", got, placement)
		}
	default:
		r.t.Error("the runtime did not receive the implementer's task placement")
	}
	r.settle()
	for _, role := range otherRoles {
		r.wantNothingSent(builderMember, role)
	}
	if starts := entryStartRows(r.t, r.pool, builderMember); len(starts) != 0 {
		r.t.Errorf("the child has queued starts %+v, want only the native task launch", starts)
	}
	prompts := r.worker(launch.Claim).Prompts()
	if len(prompts) != 1 || prompts[0].DeliveryID != launch.BindingID || !strings.Contains(prompts[0].Message, brief) {
		r.t.Errorf("the implementer received %+v, want its approved implementation brief once on the confirmed launch", prompts)
	}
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
