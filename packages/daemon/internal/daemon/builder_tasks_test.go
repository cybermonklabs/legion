package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/taskgraph"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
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

type phaseTaskBoard struct {
	*readmitTaskBoard
	store          *store.Store
	issue          string
	task           string
	attempt        string
	team           string
	confirmed      map[uint64]report.Binding
	retiredThrough uint64
}

func (b *phaseTaskBoard) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	key := claim.TaskLaunch{Issue: issue, Task: b.task, Attempt: attempt, Launch: number}
	saved, err := b.store.ReadTaskLaunch(ctx, key, b.team)
	b.mu.Lock()
	defer b.mu.Unlock()
	if issue != b.issue || attempt != b.attempt || binding.TeamRun != b.team || binding.ReadinessRevision != 6 ||
		binding.BindingID != saved.BindingID || saved.EndedAt != nil || err != nil || number != b.retiredThrough+1 {
		return report.Confirmation{}, fmt.Errorf("unexpected confirmation for %v: binding=%+v retired through %d read error=%v",
			key, binding, b.retiredThrough, err)
	}
	b.confirmed[number] = binding
	return report.Confirmation{Placement: &b.placement}, nil
}

func (b *phaseTaskBoard) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	key := claim.TaskLaunch{Issue: issue, Task: b.task, Attempt: attempt, Launch: number}
	saved, err := b.store.ReadTaskLaunch(ctx, key, b.team)
	b.mu.Lock()
	defer b.mu.Unlock()
	if issue != b.issue || attempt != b.attempt || saved.EndedAt == nil || err != nil ||
		b.confirmed[number].BindingID != saved.BindingID || number != b.retiredThrough+1 {
		return report.Retirement{}, fmt.Errorf("unexpected retirement for %v: launch=%+v retired through %d read error=%v",
			key, saved, b.retiredThrough, err)
	}
	b.retiredThrough = number
	return report.Retirement{}, nil
}

func (b *phaseTaskBoard) confirmation(number uint64) (report.Binding, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	binding, found := b.confirmed[number]
	return binding, found
}

type phaseTaskFixture struct {
	t        *testing.T
	work     *workflowRuntime
	board    *phaseTaskBoard
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
	token    claim.Token
	machine  *supervise.Machine
}

type phaseTaskSpecs struct {
	supervise.Specs
}

func (s phaseTaskSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := s.Specs.SpawnSpec(ctx, c)
	if err != nil {
		return spec, err
	}
	repository := "acme/fallback"
	if task, ok := taskLaunchFrom(ctx); ok && task.Placement.Repository != "" {
		repository = task.Placement.Repository
	}
	spec.Repository, err = ghrepo.Parse("task placement repository", repository)
	return spec, err
}

func setPhaseTaskDeps(st *store.Store, sup *supervisor) {
	sup.deps.TaskClaim, sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	sup.deps.TaskSessionOwed = st.TaskSessionOwed
	sup.deps.Specs = phaseTaskSpecs{Specs: sup.deps.Specs}
}

func newPhaseTaskFixture(t *testing.T, st *store.Store, runner *outbox, issue string, definition dispatch.WorkflowTask) *phaseTaskFixture {
	t.Helper()
	board := &phaseTaskBoard{readmitTaskBoard: newReadmitTaskBoard("LEGION"), store: st, issue: issue, task: definition.ID,
		confirmed: make(map[uint64]report.Binding)}
	board.placement = report.Placement{Workspace: "issue", PlaceKey: issue, Repository: definition.Repository}
	r := &phaseTaskFixture{t: t, board: board,
		work: &workflowRuntime{pool: st.Pool(), records: runner.records, bootStore: st, dispatch: board,
			dispatchProject: "LEGION", projectID: "legion", outbox: runner, log: quietLogger()},
		snapshot: dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
			Plan: &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{definition}}},
		slot:  dispatch.WorkflowTaskSlot{ID: definition.ID, Key: definition.ID, Ready: true, ReadinessRevision: 5},
		token: mustClaimToken(t, issue, claim.Role(definition.Role)),
	}
	sup := runner.supervisor
	r.reconcile()
	granted := board.granted()
	team, err := st.TaskTeamRun(t.Context(), issue)
	if err != nil || team == "" || len(granted) != 1 {
		t.Fatalf("take %s of %s: team=%q attempts=%v error=%v, want one granted attempt", definition.ID, issue, team, granted, err)
	}
	board.attempt, board.team = granted[0], team
	r.snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: granted[0], TaskKey: definition.ID,
		TeamRun: team, Current: true, Definition: definition}}
	r.slot = dispatch.WorkflowTaskSlot{ID: definition.ID, Key: definition.ID, TeamRun: team, Attempt: granted[0], LaunchReady: true, ReadinessRevision: 6}
	r.reconcile()
	m, unpin, found, err := sup.MachineOf(t.Context(), r.token)
	if err != nil || !found {
		t.Fatalf("load the machine for %s: found=%t error=%v", r.token, found, err)
	}
	t.Cleanup(unpin)
	r.machine = m
	return r
}

func (r *phaseTaskFixture) reconcile() {
	r.t.Helper()
	ctx := r.t.Context()
	if err := r.work.settleTaskDeliveries(ctx, r.snapshot); err != nil {
		r.t.Fatalf("settle launches of %s: %v", r.slot.Key, err)
	}
	r.snapshot.Tasks = []dispatch.WorkflowTaskSlot{r.slot}
	facts, slots, _ := taskGraphInputs(r.snapshot, taskIssueFacts{admitted: true}, r.slot.TeamRun, time.Now())
	actions := taskgraph.Decide(facts)
	if len(actions) != 1 || actions[0].Kind != taskgraph.Launch {
		r.t.Fatalf("actions for %s = %+v, want exactly one launch", r.snapshot.Issue, actions)
	}
	if err := r.work.launchSelectedTask(ctx, r.snapshot, slots[actions[0].Task]); err != nil {
		r.t.Fatalf("reconcile launches of %s: %v", r.slot.Key, err)
	}
	if r.machine != nil {
		testwait.Returns(r.t, "the task worker's decisions in flight to end", r.machine.Wait)
	}
}

func (r *phaseTaskFixture) latest(number uint64) store.SavedTaskLaunch {
	r.t.Helper()
	l, found, err := r.work.bootStore.LatestTaskLaunch(r.t.Context(), r.snapshot.Issue, r.slot.Key, r.slot.Attempt)
	if err != nil || !found || l.Launch != number || l.Claim != r.token || l.ProcessGeneration == 0 || l.EndedAt != nil {
		r.t.Fatalf("latest launch = %+v (found=%t error=%v), want live launch %d of %s bound to a process", l, found, err, number, r.token)
	}
	return l
}

func (r *phaseTaskFixture) give(number uint64, session string) store.SavedTaskLaunch {
	r.t.Helper()
	r.latest(number)
	if _, found := r.board.confirmation(number); !found {
		r.t.Fatalf("the board never confirmed launch %d", number)
	}
	attempt := &r.snapshot.Attempts[0]
	attempt.Launches = append(attempt.Launches, dispatch.WorkflowLaunch{Number: number, Placement: &r.board.placement})
	r.reconcile()
	l := r.latest(number)
	c := r.machine.Claim()
	if p := c.Pending; l.Session != session || c.Session != session || c.Generation != l.ProcessGeneration ||
		p == nil || p.ID != l.BindingID || p.TaskLaunch == nil || *p.TaskLaunch != l.TaskLaunch {
		r.t.Fatalf("claim %s in session %q holds %+v, want delivery for session %q under launch %+v", c.Token, c.Session, p, session, l)
	}
	binding, found := r.board.confirmation(number)
	if !found || binding.Session != session || binding.BindingID != l.BindingID {
		r.t.Fatalf("Dispatch confirmed %+v (found=%t), want session %q on launch %+v", binding, found, session, l)
	}
	attempt.Launches[len(attempt.Launches)-1].Session = binding.Session
	return l
}

func (r *phaseTaskFixture) relaunch(first store.SavedTaskLaunch) {
	r.t.Helper()
	r.reconcile()
	ended, err := r.work.bootStore.ReadTaskLaunch(r.t.Context(), first.TaskLaunch, first.TeamRun)
	if err != nil || ended.EndedAt == nil {
		r.t.Fatalf("read the dead process's launch: %+v, error=%v, want its durable end", ended, err)
	}
	if next := r.latest(first.Launch + 1); next.ProcessGeneration <= first.ProcessGeneration {
		r.t.Fatalf("the replacement launch reuses process generation %d", next.ProcessGeneration)
	}
	r.snapshot.Attempts[0].Launches[0].Retired = true
}

func (r *phaseTaskFixture) retireRelaunchNotice() string {
	r.t.Helper()
	notice := r.machine.Claim().Pending
	if notice == nil {
		return ""
	}
	if !notice.Relaunch() || notice.TaskLaunch != nil {
		r.t.Fatalf("the returned worker holds %+v, want only a relaunch notice before its task is given", notice)
	}
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: r.token, DeliveryID: notice.ID},
		supervise.StreamTurnEnd{Claim: r.token},
		supervise.StreamPromptResult{Claim: r.token, DeliveryID: notice.ID, AgentInvoked: true, Status: "completed"},
	} {
		if err := r.machine.Handle(r.t.Context(), ev); err != nil {
			r.t.Fatalf("retire the relaunch notice with %T: %v", ev, err)
		}
	}
	testwait.Returns(r.t, "the relaunch notice to retire", r.machine.Wait)
	if p := r.machine.Claim().Pending; p != nil {
		r.t.Fatalf("the returned worker still holds %+v after its relaunch notice", p)
	}
	return notice.ID
}

func wantPhaseTaskPrompts(t *testing.T, conn *fake.Conn, text, notice string, launches ...store.SavedTaskLaunch) {
	t.Helper()
	var want, given []string
	byID := make(map[string]store.SavedTaskLaunch, len(launches))
	for _, launch := range launches {
		want = append(want, launch.BindingID)
		byID[launch.BindingID] = launch
	}
	notices := 0
	for _, prompt := range conn.Prompts() {
		if notice != "" && prompt.DeliveryID == notice {
			notices++
			continue
		}
		body, raw, marked := strings.Cut(prompt.Message, "\n\nTask report identity: ")
		if !marked {
			t.Errorf("unexpected prompt %s: %s", prompt.DeliveryID, prompt.Message)
			continue
		}
		given = append(given, prompt.DeliveryID)
		launch := byID[prompt.DeliveryID]
		var identity reportTaskIdentity
		if err := json.Unmarshal([]byte(raw), &identity); err != nil || identity.Run != launch.Attempt ||
			identity.Launch != launch.Launch || identity.BindingID != launch.BindingID {
			t.Errorf("prompt %s has task identity %s, want %s launch %d binding %s", prompt.DeliveryID, raw,
				launch.Attempt, launch.Launch, launch.BindingID)
		}
		if !strings.Contains(body, text) {
			t.Errorf("prompt %s did not carry %q: %s", prompt.DeliveryID, text, body)
		}
	}
	if notice != "" && notices != 1 {
		t.Errorf("prompted with recovery notice %s %d times, want once", notice, notices)
	}
	if !slices.Equal(given, want) {
		t.Errorf("task prompts = %v, want %v in order", given, want)
	}
}

func aReadmissionSendsThePhaseOwnerAlone(r *builderRig) {
	others := []claim.Role{claim.RolePlanner, claim.RoleTester}
	until := time.Now().Add(time.Hour)
	root := record.Issue{Key: builderLingeringRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: builderProject, Tree: builderLingeringRoot, Title: "Workflow", Phase: phase.Done, Generation: 3, Status: "done",
		Rank: "U", LingerUntil: &until, LastDispatchSeq: 5, HandedOver: true}
	parent := root.Key
	r.put(root, record.Issue{Key: builderMember, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: builderProject, Tree: root.Key, Parent: &parent, Title: "Child", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "V"})
	r.openTree(root.Key)
	putOutboxGate(r.t, r.pool, r.records, record.DesignGate{Issue: root.Key, Step: record.DesignStepSpec,
		ArtifactID: "approved-spec", LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	r.admitClaims(r.suspended(root.Key, root.Key, claim.RoleArchitect), r.suspended(root.Key, builderMember, claim.RoleImplementer))
	for _, role := range others {
		r.admitClaims(r.suspended(root.Key, builderMember, role))
	}
	onTheClaimsStore(r.sup, r.st, false)
	setPhaseTaskDeps(r.st, r.sup)
	r.restoreClaims()

	var childReads []string
	r.admission.UseTaskReader(func(key string) {
		if key != root.Key {
			childReads = append(childReads, key)
		}
	})
	r.apply("tick-while-lingering", intake.ControllerTick{})
	if len(childReads) != 0 || len(launchesSince(r.rt, r.token(builderMember, claim.RoleImplementer), 0)) != 0 {
		r.t.Fatal("while its root lingers, the child's task was read or its implementer was launched")
	}

	confirmOutboxNeverMerged(r.t, r.pool, root.Key)
	move := asTheIssueWorkerReads(r.t, r.pool, intake.DispatchIssue{Key: root.Key, ResolvedRepo: root.Repo, Seq: 6, Type: "issue.updated",
		Status: "todo", Title: root.Title, Rank: root.Rank, HandedOver: true, PersonActor: alice.ID, Labels: []string{"legion"}})
	r.apply("todo-again", move)
	readmitted := readIssue(r.t, r.pool, root.Key)
	if readmitted == nil || readmitted.Readmitted() == nil || readmitted.Readmitted().Seq != move.Seq {
		r.t.Fatalf("after todo the root is %+v, want re-admission at revision %d", readmitted, move.Seq)
	}
	if !slices.Equal(childReads, []string{builderMember}) {
		r.t.Fatalf("re-admission asked to read the tasks of %v, want one read of %s", childReads, builderMember)
	}
	const text = "Continue implementing the child."
	task := newPhaseTaskFixture(r.t, r.st, r.runner, childReads[0], dispatch.WorkflowTask{
		ID: "build", Role: "implementer", Agent: "implementer", Type: "implementation", Repository: root.Repo, Text: text})
	r.boot(builderMember, claim.RoleImplementer)
	session, _ := builderSession(builderMember, claim.RoleImplementer)
	first := task.give(1, session)
	task.reconcile()
	wantPhaseTaskPrompts(r.t, r.worker(task.token), text, "", first)
	if rows := startRowsOf(r.t, r.pool, builderMember); len(rows) != 0 {
		r.t.Errorf("re-admission left legacy starts for the child: %v", rows)
	}
	if starts := launchesSince(r.rt, task.token, 0); len(starts) != 1 || starts[0].Spec.Repository.String() != root.Repo {
		r.t.Errorf("the child's implementer launched %+v, want one launch in %s", starts, root.Repo)
	}
	for _, role := range others {
		if got := launchesSince(r.rt, r.token(builderMember, role), 0); len(got) != 0 {
			r.t.Errorf("re-admission launched the child's %s: %+v", role, got)
		}
		r.wantNothingSent(builderMember, role)
	}
}

func aReadyOwnersResumeTaskIsSentOnce(r *builderRig) {
	issue := record.Issue{Key: builderTestingRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: builderProject, Tree: builderTestingRoot, Title: "Workflow", Phase: phase.Testing, Generation: 1,
		Status: "in_progress", Rank: "U", HandedOver: true}
	seedWorkflowTree(r.t, r.dsn(), "legion", issue, r.live(issue.Key, issue.Key, claim.RoleImplementer))
	onTheClaimsStore(r.sup, r.st, false)
	setPhaseTaskDeps(r.st, r.sup)
	r.restoreClaims()
	const text = "Finish testing the change."
	task := newPhaseTaskFixture(r.t, r.st, r.runner, issue.Key, dispatch.WorkflowTask{
		ID: "test", Role: "tester", Agent: "tester", Type: "testing", Repository: issue.Repo, Text: text})
	r.boot(issue.Key, claim.RoleTester)
	session, _ := builderSession(issue.Key, claim.RoleTester)
	first := task.give(1, session)
	tester := r.claimOf(issue.Key, claim.RoleTester)
	calls := len(r.rt.Calls())
	r.handle(issue.Key, claim.RoleTester, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *tester.Locator, Kind: runtime.Gone, At: time.Now()}})
	task.relaunch(first)
	r.boot(issue.Key, claim.RoleTester)
	notice := task.retireRelaunchNotice()
	second := task.give(2, session)
	task.reconcile()
	if resumes := launchesSince(r.rt, tester.Token, calls); len(resumes) != 1 || resumes[0].Method != "Resume" ||
		resumes[0].Spec.ResumeSessionID != session || resumes[0].Spec.ResumeSessionFile != tester.SessionFile {
		r.t.Fatalf("the tester's death resumed %+v, want one resume of %s", resumes, tester.SessionFile)
	}
	wantPhaseTaskPrompts(r.t, r.worker(tester.Token), text, notice, first, second)
	if rows := startRowsOf(r.t, r.pool, issue.Key); len(rows) != 0 {
		r.t.Errorf("the returning tester's issue has legacy starts: %v", rows)
	}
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
