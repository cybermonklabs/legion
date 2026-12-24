package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func retroRunningTree() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
}

func retroClosedChild() record.Issue {
	parent := "LEGION-208"
	return record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Parent: &parent, Title: "child", Phase: phase.Done, Generation: 2, Status: "done", Rank: "V"}
}

const (
	retroAgentSession     = "ses_implementer"
	retroAgentSessionFile = "/sessions/implementer.jsonl"
	retroArchitectSession = "ses_architect"
)

func sessionFileOf(session string) string {
	if session == retroAgentSession {
		return retroAgentSessionFile
	}
	return "/sessions/" + strings.TrimPrefix(session, "ses_") + ".jsonl"
}

type retroOutboxRig struct {
	t           *testing.T
	ctx         context.Context
	pool        *store.Pool
	records     record.Store
	st          *store.Store
	sup         *supervisor
	rt          *fake.Runtime
	runner      *outbox
	facts       *outboxFactHandler
	provisioned atomic.Int32
	removed     atomic.Int32
}

func newRetroOutboxRig(t *testing.T, issues []record.Issue, handlers ...intake.Handler) *retroOutboxRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, issue := range issues {
		putOutboxIssue(t, pool, records, issue)
	}
	st := outboxTreeStore(t, pool, issues[0].Tree)
	rt := fake.NewRuntime()
	sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
		Tasks:                supervisorTasks(sup),
		RootHears:            (&workflowRuntime{pool: pool, records: records}).rootHears,
		RetroWakeHolds:       (&workflowRuntime{pool: pool, records: records}).retroWakeHolds,
		RetroAfterCloseHolds: (&workflowRuntime{pool: pool, records: records}).retroAfterCloseHolds,
		Limits:               supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:             supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract:       24,
		RefreshGate:          supervise.NewRefreshGate(0),
	}
	t.Cleanup(sup.stop)
	r := &retroOutboxRig{t: t, ctx: ctx, pool: pool, records: records, st: st, sup: sup, rt: rt, facts: &outboxFactHandler{}}
	r.runner = &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: st,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
		handlers: append([]intake.Handler{r.facts}, handlers...),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: issues[0].Key, Status: issues[0].Status}}, notices: &outboxPublisher{},
		githubAPI: newBranchGitHub(t, nil, branchExists).url,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				r.provisioned.Add(1)
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + issues[len(issues)-1].Key}, nil
			},
			remove: func(context.Context, workspace.Workspace, sync.Locker) error { r.removed.Add(1); return nil },
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	return r
}

func (r *retroOutboxRig) claimOf(issue record.Issue, role claim.Role, state supervise.ClaimState, by supervise.SuspendSource) (*supervise.Machine, claim.Token) {
	r.t.Helper()
	return r.claimOfSession(issue, role, state, by, retroAgentSession)
}

func (r *retroOutboxRig) claimOfSession(issue record.Issue, role claim.Role, state supervise.ClaimState, by supervise.SuspendSource, session string) (*supervise.Machine, claim.Token) {
	r.t.Helper()
	token := mustClaimToken(r.t, issue.Key, role)
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, TreeEpoch: 1, Issue: issue.Key, Role: role,
		Generation: 1, State: state, SuspendedBy: by, Session: session, SessionFile: sessionFileOf(session)}, "")
	if err != nil {
		r.t.Fatalf("record the %s %s of %s: %v", state, role, issue.Key, err)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	return machine, token
}

func (r *retroOutboxRig) openRetroAfterClose(issue record.Issue, agent claim.Token) uint64 {
	r.t.Helper()
	return r.openRetroOnEntry(issue, agent, 0)
}

func (r *retroOutboxRig) openRetroOnEntry(issue record.Issue, agent claim.Token, entry int64) uint64 {
	r.t.Helper()
	run := issue.Generation
	started := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(ctx, tx, issue.Key, run, issue.Tree, started.Add(-24*time.Hour), true); err != nil {
			return err
		}
		if err := r.records.MarkRetroStarted(ctx, tx, issue.Key, run, started); err != nil {
			return err
		}
		return r.records.OpenRetroAfterClose(ctx, tx, issue.Key, run, issue.Tree, started, started.Add(workflow.RetroAfterCloseBound), agent, entry)
	}); err != nil {
		r.t.Fatalf("open the retro after the close of %s: %v", issue.Key, err)
	}
	return run
}

func (r *retroOutboxRig) endRetroAfterClose(issue record.Issue, run uint64, outcome record.RetroOutcome, cause record.RetroEndCause) {
	r.t.Helper()
	r.endRetroAfterCloseAt(issue, run, time.Now(), outcome, cause)
}

func (r *retroOutboxRig) endRetroAfterCloseAt(issue record.Issue, run uint64, at time.Time, outcome record.RetroOutcome, cause record.RetroEndCause) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, ended, err := r.records.EndRetroAfterClose(ctx, tx, issue.Key, run, at.UTC().Truncate(time.Microsecond), outcome, cause)
		if err == nil && !ended {
			return fmt.Errorf("the retro of run %d was not open", run)
		}
		return err
	}); err != nil {
		r.t.Fatalf("end the retro after the close of %s: %v", issue.Key, err)
	}
}

func (r *retroOutboxRig) wakeEngine() *workflow.Engine {
	r.t.Helper()
	pods, err := r.st.PodRecordsOf("LEGION")
	if err != nil {
		r.t.Fatalf("read the project's pod records: %v", err)
	}
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, Pods: pods}, quietLogger(), workflowtest.Core)
	r.runner.handlers = append(r.runner.handlers, engine)
	return engine
}

func readyUp(ctx context.Context, t *testing.T, machine *supervise.Machine, token claim.Token) {
	t.Helper()
	readyUpAs(ctx, t, machine, token, retroAgentSession)
}

func readyUpAs(ctx context.Context, t *testing.T, machine *supervise.Machine, token claim.Token, session string) {
	t.Helper()
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: session, SessionFile: sessionFileOf(session),
			CapabilityHash: []byte("capability-of-" + session)},
		supervise.RequestReady{Claim: token, Generation: generation, Session: session},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T for %s: %v", ev, token, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
}

func (r *retroOutboxRig) publishedTo(token claim.Token) []rigTask {
	r.t.Helper()
	return tasksOf(r.sup).to(token)
}

func (r *retroOutboxRig) runRetro(issue record.Issue, run uint64) *record.RunRetro {
	r.t.Helper()
	var got *record.RunRetro
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		got, err = r.records.RunRetro(ctx, tx, issue.Key, run)
		return err
	}); err != nil {
		r.t.Fatalf("read the record of run %d of %s: %v", run, issue.Key, err)
	}
	return got
}

func (r *retroOutboxRig) lifecycle(tree string) treelifecycle.Lifecycle {
	r.t.Helper()
	var got treelifecycle.Lifecycle
	var found bool
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		got, found, err = treelifecycle.Read(ctx, tx, "legion", tree)
		return err
	}); err != nil || !found {
		r.t.Fatalf("read the lifecycle of %s = %+v (found %t), %v", tree, got, found, err)
	}
	return got
}

func retroStart(t *testing.T, issue record.Issue, role claim.Role, run uint64, id int64) record.OutboxRow {
	t.Helper()
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Generation: issue.Generation,
		RetroRun: run, Task: retroTaskLine(issue)}, time.Now())
	row.ID = id
	return row
}

func retroTaskLine(issue record.Issue) string {
	return fmt.Sprintf("Working copy: branch %s.\nContinue %s. Issue: %s. Phase: retro.", claim.IssueBranch(issue.Key), issue.Title, issue.Key)
}

func heldRetroTask(t *testing.T, machine *supervise.Machine, id int64, issue record.Issue, run uint64) {
	t.Helper()
	p := machine.Claim().Pending
	if p == nil || p.ID != fmt.Sprintf("outbox:%d", id) || p.Phase != "" || p.Generation != issue.Generation ||
		p.RetroRun != supervise.RetroRun(run) || !strings.HasPrefix(p.Task, retroTaskLine(issue)) {
		t.Fatalf("the agent's pending delivery = %+v, want the retro's task under outbox:%d with no phase at generation %d, carrying run %d",
			p, id, issue.Generation, run)
	}
}

func relaunchedInItsSession(t *testing.T, rt *fake.Runtime, token claim.Token) {
	t.Helper()
	relaunchedInSession(t, rt, token, retroAgentSession)
}

func relaunchedInSession(t *testing.T, rt *fake.Runtime, token claim.Token, session string) {
	t.Helper()
	file := sessionFileOf(session)
	var resumes, spawns int
	for _, call := range rt.Calls() {
		switch {
		case call.Method == "Resume" && call.Spec.Claim == token:
			resumes++
			if call.Spec.ResumeSessionFile != file {
				t.Fatalf("the runtime resumed %s from %q, want the session file it kept, %q", token, call.Spec.ResumeSessionFile, file)
			}
		case call.Method == "Spawn" && call.Spec.Claim == token:
			spawns++
		}
	}
	if resumes != 1 || spawns != 0 {
		t.Fatalf("the runtime resumed %s %d times and spawned it %d times, want it resumed once in its kept session", token, resumes, spawns)
	}
}

func bringUp(ctx context.Context, t *testing.T, machine *supervise.Machine, token claim.Token) {
	t.Helper()
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: retroAgentSession, SessionFile: retroAgentSessionFile,
			CapabilityHash: []byte("capability-of-" + retroAgentSession)},
		supervise.RequestReady{Claim: token, Generation: generation, Session: retroAgentSession},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T for %s: %v", ev, token, err)
		}
	}
	awaitSent(t, machine)
}

func awaitSent(t *testing.T, machine *supervise.Machine) {
	t.Helper()
	testwait.Eventually(t, "the claim's task to be sent", func() bool {
		p := machine.Claim().Pending
		return p != nil && !p.DeliveredAt.IsZero()
	})
}

func takeHeldTask(ctx context.Context, t *testing.T, machine *supervise.Machine, token claim.Token) {
	t.Helper()
	held := machine.Claim()
	p := held.Pending
	if p == nil {
		t.Fatalf("%s holds no task to take", token)
	}
	for _, ev := range tookAndWorked(token, held.Generation, p.EventID)[:3] {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("take %s's task %s and start its turn: handle %T: %v", token, p.ID, ev, err)
		}
	}
}

func (r *retroOutboxRig) completionRoute() func(machine *supervise.Machine, req api.HandoffCompleteRequest) (int, string) {
	grants := credential.New(nil)
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Steps: config.DesignGateRootIssues.Steps(), Supervisor: r.sup, Project: "legion", DispatchProject: "LEGION",
		Pool: r.pool, Handlers: []intake.Handler{r.facts}, Record: r.records, Grants: grants,
		Dispatch: &fleetHandoffs{handoffs: map[string]dispatch.Handoff{}}, Log: quietLogger(),
	}).Handler
	return func(machine *supervise.Machine, req api.HandoffCompleteRequest) (int, string) {
		r.t.Helper()
		grant, err := grants.Mint(machine.Claim())
		if err != nil {
			r.t.Fatalf("mint the grant of %s: %v", machine.Claim().Token, err)
		}
		req.GrantID = grant.ID
		body, err := json.Marshal(req)
		if err != nil {
			r.t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/legion/v1/handoff/complete", bytes.NewReader(body)))
		return recorder.Code, strings.TrimSpace(recorder.Body.String())
	}
}

func retroReport() api.HandoffCompleteRequest {
	rating, reason := 4, "The plan named the tests the change needed."
	return api.HandoffCompleteRequest{Summary: "the retro of the closed run", PlanRating: &rating, PlanReason: &reason}
}

func TestARetroStartResumesTheSuspendedImplementerOfAClosedIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		issues func() []record.Issue
	}{
		{name: "a closed child of a tree the workflow runs", issues: func() []record.Issue { return []record.Issue{retroRunningTree(), retroClosedChild()} }},
		{name: "a closed root whose tree lingers", issues: func() []record.Issue { return []record.Issue{checkRoot()} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues := tc.issues()
			closed := issues[len(issues)-1]
			r := newRetroOutboxRig(t, issues)
			machine, token := r.claimOf(closed, claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByDaemon)
			run := r.openRetroAfterClose(closed, token)

			if err := r.runner.execute(r.ctx, retroStart(t, closed, claim.RoleImplementer, run, 71)); err != nil {
				t.Fatalf("the retro start of the closed issue = %v, want the implementer resumed", err)
			}
			if got := machine.Claim(); got.LastStartRow != 71 || got.State == supervise.StateSuspended {
				t.Fatalf("the implementer after the retro start = %s with last start %d, want resumed by row 71", got.State, got.LastStartRow)
			}
			relaunchedInItsSession(t, r.rt, token)
			heldRetroTask(t, machine, 71, closed, run)

			if err := r.runner.execute(r.ctx, retroStart(t, closed, claim.RoleImplementer, run, 71)); err != nil {
				t.Fatalf("the retro start run again = %v, want its delivery accepted as the same", err)
			}
			relaunchedInItsSession(t, r.rt, token)
			heldRetroTask(t, machine, 71, closed, run)
		})
	}
}

func TestARetroStartRelaunchesTheRetiredImplementerInItsKeptSession(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
	machine, token := r.claimOf(closed, claim.RoleImplementer, supervise.StateRetired, "")
	run := r.openRetroAfterClose(closed, token)

	if err := r.runner.execute(r.ctx, retroStart(t, closed, claim.RoleImplementer, run, 72)); err != nil {
		t.Fatalf("the retro start of the retired implementer = %v, want it relaunched", err)
	}
	if got := machine.Claim(); got.State == supervise.StateRetired || got.LastStartRow != 72 || got.Session != retroAgentSession {
		t.Fatalf("the implementer after the retro start = %s with last start %d on session %q, want relaunched by row 72 on %q",
			got.State, got.LastStartRow, got.Session, retroAgentSession)
	}
	if got := r.provisioned.Load(); got != 1 {
		t.Fatalf("the start provisioned %d workspaces, want the one the relaunch runs in", got)
	}
	relaunchedInItsSession(t, r.rt, token)
	heldRetroTask(t, machine, 72, closed, run)
}

func TestARetroStartCreatesTheImplementerThatNeverLaunched(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
	token := mustClaimToken(t, closed.Key, claim.RoleImplementer)
	run := r.openRetroAfterClose(closed, token)

	if err := r.runner.execute(r.ctx, retroStart(t, closed, claim.RoleImplementer, run, 73)); err != nil {
		t.Fatalf("the retro start with no claim = %v, want the implementer created and spawned", err)
	}
	machine, found := r.sup.Machine(token)
	if !found {
		t.Fatal("the retro start created no claim of the implementer")
	}
	if spawns := r.rt.CallsOf("Spawn"); len(spawns) != 1 || spawns[0].Spec.Claim != token {
		t.Fatalf("spawns = %+v, want the implementer spawned once", spawns)
	}
	if got := r.provisioned.Load(); got != 1 {
		t.Fatalf("the start provisioned %d workspaces, want the one the spawn runs in", got)
	}
	heldRetroTask(t, machine, 73, closed, run)
}

// An owed retro of a member runs while the root of its tree waits in the line for the promotion
// that opens the tree (record.QueuedRoot, under the design-gate steps the project gates): the
// start of the member's retro phase creates and spawns its implementer, as it does in a tree that
// runs.
func TestPromotionCannotDelayAnOwedRetro(t *testing.T) {
	t.Parallel()
	queued := retroRunningTree()
	queued.Phase, queued.Status, queued.HandedOver = phase.Admitted, "todo", true
	owedRetroLaunches(t, queued, false)
}

// The control: the same owed retro in a tree whose root was promoted and runs.
func TestAnOwedRetroLaunchesInARunningTree(t *testing.T) {
	t.Parallel()
	owedRetroLaunches(t, retroRunningTree(), true)
}

func owedRetroLaunches(t *testing.T, root record.Issue, running bool) {
	t.Helper()
	member := retroClosedChild()
	member.Phase, member.Status = phase.Retro, "in_progress"
	r := newRetroOutboxRig(t, []record.Issue{root, member})
	r.runner.gatedSteps = config.DesignGateRootIssues.Steps()
	r.sup.deps.StepStands = (&workflowRuntime{pool: r.pool, records: r.records}).stepStands
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Issue(ctx, tx, root.Key)
		if err != nil || stored == nil {
			return fmt.Errorf("read the root %s: %v", root.Key, err)
		}
		runs, err := record.TreeRunning(ctx, r.records, tx, *stored, r.runner.gatedSteps)
		if err == nil && runs != running {
			return fmt.Errorf("the tree of %s runs: %t; want %t", root.Key, runs, running)
		}
		return err
	}); err != nil {
		t.Fatalf("the fixture's tree: %v", err)
	}
	token := mustClaimToken(t, member.Key, claim.RoleImplementer)
	row := mustOutboxRow(t, member.Key, record.SuperviseRequest{Op: "start", Tree: member.Tree, Role: claim.RoleImplementer,
		Generation: member.Generation, Phase: phase.Retro, Task: retroTaskLine(member)}, time.Now())
	row.ID = 91

	if err := r.runner.execute(r.ctx, row); err != nil {
		t.Fatalf("the owed retro start of %s = %v; want the implementer created and spawned", member.Key, err)
	}
	machine, found := r.sup.Machine(token)
	if !found {
		t.Fatalf("the owed retro start of %s created no claim of its implementer", member.Key)
	}
	if spawns := r.rt.CallsOf("Spawn"); len(spawns) != 1 || spawns[0].Spec.Claim != token {
		t.Fatalf("spawns = %+v; want the implementer of %s spawned once", spawns, member.Key)
	}
	if p := machine.Claim().Pending; p == nil || p.ID != "outbox:91" || p.Phase != phase.Retro || p.Generation != member.Generation {
		t.Fatalf("the implementer holds %+v; want the retro phase's task of row 91 at generation %d", p, member.Generation)
	}
}

func TestARetroStartFinishesWithoutActingWhenItsRetroIsNotOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fence func(r *retroOutboxRig, issue record.Issue, implementer claim.Token) record.OutboxRow
	}{
		{name: "no record of the run it names", fence: func(r *retroOutboxRig, issue record.Issue, implementer claim.Token) record.OutboxRow {
			run := r.openRetroAfterClose(issue, implementer)
			return retroStart(r.t, issue, claim.RoleImplementer, run-1, 74)
		}},
		{name: "the retro its report ended", fence: func(r *retroOutboxRig, issue record.Issue, implementer claim.Token) record.OutboxRow {
			run := r.openRetroAfterClose(issue, implementer)
			r.endRetroAfterClose(issue, run, record.RetroOutcomePassed, record.RetroEndReport)
			return retroStart(r.t, issue, claim.RoleImplementer, run, 74)
		}},
		{name: "the issue back in the workflow", fence: func(r *retroOutboxRig, issue record.Issue, implementer claim.Token) record.OutboxRow {
			run := r.openRetroAfterClose(issue, implementer)
			row := retroStart(r.t, issue, claim.RoleImplementer, run, 74)
			r.endRetroAfterClose(issue, run, record.RetroOutcomeStopped, record.RetroEndTodo)
			again := issue
			again.Phase, again.Status, again.Generation = phase.Admitted, "todo", issue.Generation+1
			putOutboxIssue(r.t, r.pool, r.records, again)
			return row
		}},
		{name: "a start of a role that is not the retro's agent", fence: func(r *retroOutboxRig, issue record.Issue, implementer claim.Token) record.OutboxRow {
			run := r.openRetroAfterClose(issue, implementer)
			return retroStart(r.t, issue, claim.RoleTester, run, 74)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed := retroClosedChild()
			r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
			implementer, implementerToken := r.claimOf(closed, claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByDaemon)
			tester, _ := r.claimOf(closed, claim.RoleTester, supervise.StateSuspended, supervise.SuspendedByDaemon)
			row := tc.fence(r, closed, implementerToken)

			if err := r.runner.execute(r.ctx, row); err != nil {
				t.Fatalf("the retro start = %v, want it finished without acting", err)
			}
			for _, machine := range []*supervise.Machine{implementer, tester} {
				if got := machine.Claim(); got.State != supervise.StateSuspended || got.LastStartRow != 0 || got.Pending != nil {
					t.Fatalf("%s = %s with last start %d and pending %+v, want left suspended with nothing started", got.Token, got.State, got.LastStartRow, got.Pending)
				}
			}
			if launches := len(r.rt.CallsOf("Resume")) + len(r.rt.CallsOf("Spawn")); launches != 0 {
				t.Fatalf("the runtime launched %d processes, want none: resumes %+v, spawns %+v", launches, r.rt.CallsOf("Resume"), r.rt.CallsOf("Spawn"))
			}
			if got := r.provisioned.Load(); got != 0 {
				t.Fatalf("the start provisioned %d workspaces, want none", got)
			}
		})
	}
}

func TestARetroStartReachesTheImplementerWhileTheIssueVerifies(t *testing.T) {
	t.Parallel()
	verifying := retroClosedChild()
	verifying.Phase, verifying.Status = phase.Verifying, "testing"
	r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), verifying})
	machine, token := r.claimOf(verifying, claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByReleased)
	run := r.openRetroAfterClose(verifying, token)

	if err := r.runner.execute(r.ctx, retroStart(t, verifying, claim.RoleImplementer, run, 86)); err != nil {
		t.Fatalf("the retro start while %s verifies = %v, want the implementer resumed with the retro's task", verifying.Key, err)
	}
	if got := machine.Claim(); got.LastStartRow != 86 || got.State == supervise.StateSuspended {
		t.Fatalf("the implementer after the retro start while %s verifies = %s by %s with last start %d, want it resumed by row 86: "+
			"the retro beside the merge goes on through verifying", verifying.Key, got.State, got.SuspendedBy, got.LastStartRow)
	}
	relaunchedInItsSession(t, r.rt, token)
	heldRetroTask(t, machine, 86, verifying, run)

	bringUp(r.ctx, t, machine, token)
	_, continueLine, _ := strings.Cut(retroTaskLine(verifying), "\n")
	if tasks := r.publishedTo(token); len(tasks) != 1 || tasks[0].DeliveryID != "outbox:86" || !strings.Contains(tasks[0].Message, continueLine) {
		t.Fatalf("the implementer's role was published %+v, want the retro's task of row 86 once", tasks)
	}
}

func TestARetroBoundRowEndsTheRetroAfterItsClose(t *testing.T) {
	t.Parallel()
	t.Run("the retro is open", func(t *testing.T) {
		closed := retroClosedChild()
		r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
		run := r.openRetroAfterClose(closed, mustClaimToken(t, closed.Key, claim.RoleImplementer))
		bound := mustOutboxRow(t, closed.Key, record.RetroBound{Generation: run}, time.Now())
		bound.ID = 75
		for range 2 {
			if err := r.runner.execute(r.ctx, bound); err != nil {
				t.Fatalf("the retro_bound row = %v", err)
			}
		}
		want := intake.RetroBoundEnded{Issue: closed.Key, Generation: run}
		if got := r.facts.facts(); len(got) != 1 || got[0] != want {
			t.Fatalf("facts applied = %+v, want %+v once: the row run again is the same event", got, want)
		}
	})
	for _, tc := range []struct {
		name  string
		bound func(r *retroOutboxRig, issue record.Issue, run uint64) record.RetroBound
	}{
		{name: "the retro its report ended", bound: func(r *retroOutboxRig, issue record.Issue, run uint64) record.RetroBound {
			r.endRetroAfterClose(issue, run, record.RetroOutcomePassed, record.RetroEndReport)
			return record.RetroBound{Generation: run}
		}},
		{name: "a row of a run the later run replaced", bound: func(_ *retroOutboxRig, _ record.Issue, run uint64) record.RetroBound {
			return record.RetroBound{Generation: run - 1}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed := retroClosedChild()
			r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
			run := r.openRetroAfterClose(closed, mustClaimToken(t, closed.Key, claim.RoleImplementer))
			row := mustOutboxRow(t, closed.Key, tc.bound(r, closed, run), time.Now())
			row.ID = 76
			if err := r.runner.execute(r.ctx, row); err != nil {
				t.Fatalf("the retro_bound row = %v, want it finished without acting", err)
			}
			if got := r.facts.facts(); len(got) != 0 {
				t.Fatalf("facts applied = %+v, want none", got)
			}
		})
	}
}

func TestARetroAfterACloseSurvivesARestart(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
	machine, token := r.claimOf(closed, claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByDaemon)
	run := r.openRetroAfterClose(closed, token)
	if err := r.runner.execute(r.ctx, retroStart(t, closed, claim.RoleImplementer, run, 77)); err != nil {
		t.Fatalf("the retro start = %v, want the implementer resumed", err)
	}
	bringUp(r.ctx, t, machine, token)
	takeHeldTask(r.ctx, t, machine, token)
	endTurn(r.ctx, t, machine, token)

	stored, err := snapshotClaims(r.ctx, r.st, "legion")
	if err != nil {
		t.Fatalf("read the stored claims: %v", err)
	}
	restarted := newSupervisor(r.ctx, r.st, "legion", "LEGION", t.TempDir(), quietLogger())
	restarted.deps = r.sup.deps
	t.Cleanup(restarted.stop)
	if _, err := restarted.restore(r.ctx, stored); err != nil {
		t.Fatalf("restore the stored claims: %v", err)
	}
	again, found := restarted.Machine(token)
	if !found {
		t.Fatal("the restarted daemon holds no claim of the implementer")
	}
	if got := again.Claim().ServingRetro(); got != supervise.RetroRun(run) {
		t.Fatalf("after the restart the implementer serves retro run %d, want run %d", got, run)
	}

	r.sup = restarted
	complete := r.completionRoute()
	if status, body := complete(again, retroReport()); status != http.StatusOK {
		t.Fatalf("the retro's report after the restart = %d %s, want 200", status, body)
	}
	want := intake.RetroReport{Issue: closed.Key, Claim: token, Generation: run,
		PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan named the tests the change needed."}}
	if got := r.facts.facts(); len(got) != 1 || !reflect.DeepEqual(got[0], intake.Fact(want)) {
		t.Fatalf("facts after the report = %+v, want the one report %+v", got, want)
	}
	if got := r.runRetro(closed, run); got == nil || !got.Open() || got.Agent != token {
		t.Fatalf("the record of run %d after the restart = %+v, want its retro open by %s", run, got, token)
	}
}

// A legacy production check can share the implementer with a retro. New checks can use only
// the tester. The second task is published during the first turn and replaces its delivery, but
// its card is taken only after that turn ends. Reports still route by what they name: the look
// report names the check's opening time and look ID, while the retro report names neither.
func TestARetroAndALookOfOneClaimAreServedInTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		retroFirst bool
	}{
		{name: "the retro's start first, then the look's", retroFirst: true},
		{name: "the look's start first, then the retro's"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := checkRoot()
			r := newRetroOutboxRig(t, []record.Issue{root})
			check := openCheck(root, "a1b2c3d4")
			putProductionCheck(t, r.pool, r.records, check)
			machine, token := r.claimOf(root, claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByDaemon)
			run := r.openRetroAfterClose(root, token)
			complete := r.completionRoute()

			retroRow := retroStart(t, root, claim.RoleImplementer, run, 78)
			lookRow := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer,
				Generation: root.Generation, CheckLook: 1, CheckOpenedAt: check.OpenedAt, LookID: checkLookID, Task: "Production check of " + root.Key}, time.Now())
			lookRow.ID = 79
			first, second := lookRow, retroRow
			if tc.retroFirst {
				first, second = retroRow, lookRow
			}
			opened := check.OpenedAt
			lookReport := api.HandoffCompleteRequest{Summary: "production carries the merge", Verdict: "pass", CheckOpenedAt: &opened, LookID: checkLookID}
			report := func(row record.OutboxRow) api.HandoffCompleteRequest {
				if row.ID == retroRow.ID {
					return retroReport()
				}
				return lookReport
			}
			takenAs := func(row record.OutboxRow, fact intake.Fact) bool {
				if row.ID == retroRow.ID {
					_, ok := fact.(intake.RetroReport)
					return ok
				}
				_, ok := fact.(intake.CheckReport)
				return ok
			}

			if err := r.runner.execute(r.ctx, first); err != nil {
				t.Fatalf("the first start = %v, want the implementer resumed with its task", err)
			}
			bringUp(r.ctx, t, machine, token)
			takeHeldTask(r.ctx, t, machine, token)
			if err := r.runner.execute(r.ctx, second); err != nil {
				t.Fatalf("the second start during the running turn = %v, want its task delivered", err)
			}
			awaitSent(t, machine)
			if tasks := r.publishedTo(token); len(tasks) != 2 || tasks[0].DeliveryID != fmt.Sprintf("outbox:%d", first.ID) ||
				tasks[1].DeliveryID != fmt.Sprintf("outbox:%d", second.ID) || tasks[1].Replaces != tasks[0].DeliveryID || tasks[1].EventID == "" {
				t.Fatalf("publications before the first turn ended = %+v, want both tasks, with the second replacing the first", tasks)
			}
			if p := machine.Claim().Pending; p == nil || p.ID != fmt.Sprintf("outbox:%d", second.ID) || !p.ConfirmedAt.IsZero() {
				t.Fatalf("the implementer's pending delivery = %+v, want the second start's task, not taken, in the place of the first", p)
			}
			if status, body := complete(machine, report(first)); status != http.StatusOK {
				t.Fatalf("the first turn's report = %d %s, want 200", status, body)
			}
			if got := r.facts.facts(); len(got) != 1 || !takenAs(first, got[0]) {
				t.Fatalf("facts after the first turn's report = %+v, want it taken as the report of its own task (row %d)", got, first.ID)
			}

			endTurn(r.ctx, t, machine, token)
			awaitSent(t, machine)
			takeHeldTask(r.ctx, t, machine, token)
			if status, body := complete(machine, report(second)); status != http.StatusOK {
				t.Fatalf("the second turn's report = %d %s, want 200", status, body)
			}
			if got := r.facts.facts(); len(got) != 2 || !takenAs(second, got[1]) {
				t.Fatalf("facts after the second turn's report = %+v, want it taken as the report of its own task (row %d)", got, second.ID)
			}
		})
	}
}

func TestARetroAfterTheLingerReopensAndClosesTheTree(t *testing.T) {
	t.Parallel()
	until := time.Now().Add(-time.Minute)
	root := checkRoot()
	root.Status, root.LingerUntil = "backlog", &until
	r := newRetroOutboxRig(t, []record.Issue{root})
	podRecords, err := r.st.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatalf("read the project's pod records: %v", err)
	}
	clock := time.Now()
	engine := workflow.New(r.records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, Pods: podRecords, Clock: func() time.Time { return clock }}, quietLogger(), workflowtest.Core)
	r.runner.handlers = append(r.runner.handlers, engine)
	machine, token := r.claimOf(root, claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByDaemon)
	architect, architectToken := r.claimOfSession(root, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByDaemon, retroArchitectSession)
	drain := func(what string) {
		t.Helper()
		for range 3 {
			if err := r.runner.RunOnce(r.ctx); err != nil {
				t.Fatalf("run %s: %v", what, err)
			}
		}
	}

	applyFact(t, r.pool, "outbox", "linger:LEGION-208:1", intake.LingerExpired{Issue: root.Key, Generation: root.Generation}, engine)
	drain("the linger's end")
	for range 10 {
		var left int
		if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'tree_close'`).Scan(&left); err != nil {
			t.Fatalf("count the close rows left: %v", err)
		}
		if left == 0 {
			break
		}
		if _, err := r.pool.Exec(r.ctx, `update outbox set next_at = now() where kind = 'supervise' and payload->>'op' = 'tree_close'`); err != nil {
			t.Fatalf("bring the close rows due: %v", err)
		}
		drain("the close rows that waited")
	}
	if got, gotArchitect := machine.Claim().State, architect.Claim().State; got != supervise.StateRetired || gotArchitect != supervise.StateRetired {
		t.Fatalf("the implementer and the architect after the linger's end = %s and %s, want both retired", got, gotArchitect)
	}
	if lc := r.lifecycle(root.Tree); !lc.CleanupStarted || lc.CleanupConfirmedAt.IsZero() || lc.Epoch != 1 {
		t.Fatalf("the lifecycle after the linger's end = %+v, want epoch 1's cleanup confirmed", lc)
	}
	removedAtLinger := r.removed.Load()

	root.Status = "done"
	putOutboxIssue(t, r.pool, r.records, root)
	run := r.openRetroAfterClose(root, token)
	const startRow = 1
	if err := r.runner.execute(r.ctx, retroStart(t, root, claim.RoleImplementer, run, startRow)); err != nil {
		t.Fatalf("the retro start in the tree past its linger = %v, want the lifecycle reopened and the implementer relaunched", err)
	}
	if lc := r.lifecycle(root.Tree); !lc.OpenUnderWorkflow() || lc.Epoch != 2 {
		t.Fatalf("the lifecycle after the retro's start = %+v, want epoch 2 open under the workflow", lc)
	}
	if got := machine.Claim(); got.State == supervise.StateRetired || got.TreeEpoch != 2 || got.LastStartRow != startRow {
		t.Fatalf("the implementer after the retro's start = %s in epoch %d with last start %d, want relaunched by row %d in epoch 2",
			got.State, got.TreeEpoch, got.LastStartRow, startRow)
	}
	if got := r.provisioned.Load(); got != 1 {
		t.Fatalf("the retro's start provisioned %d workspaces, want the one the linger removed, again", got)
	}
	relaunchedInItsSession(t, r.rt, token)
	heldRetroTask(t, machine, startRow, root, run)
	bringUp(r.ctx, t, machine, token)

	applyFact(t, r.pool, "api", fmt.Sprintf("retro-after-close:%s:%d", root.Key, run), intake.RetroReport{Issue: root.Key, Claim: token,
		Generation: run, PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan fit the work."}}, engine)
	applyFact(t, r.pool, "listener", "finding-of-"+root.Key, intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(architectToken),
		At: time.Now(), Report: "finding-of-" + root.Key}, engine)
	drain("the retro's end and the finding's wake")
	if got := machine.Claim().State; got != supervise.StateRetired {
		t.Fatalf("the implementer after the retro's end = %s, want retired", got)
	}
	if got := architect.Claim(); got.State == supervise.StateRetired || got.TreeEpoch != 2 || got.Pending == nil || !got.Pending.RetroWake() {
		t.Fatalf("the architect after the finding's wake = %s in epoch %d holding %+v, want it relaunched in epoch 2 holding the wake's task",
			got.State, got.TreeEpoch, got.Pending)
	}
	relaunchedInSession(t, r.rt, architectToken, retroArchitectSession)
	if lc := r.lifecycle(root.Tree); !lc.OpenUnderWorkflow() || lc.Epoch != 2 {
		t.Fatalf("the lifecycle within the hour after the retro's end = %+v, want epoch 2 still open: the tree's close waits that hour out", lc)
	}
	readyUpAs(r.ctx, t, architect, architectToken, retroArchitectSession)
	awaitSent(t, architect)
	if tasks := r.publishedTo(architectToken); len(tasks) != 1 || !strings.Contains(tasks[0].Message, string(architectToken)) {
		t.Fatalf("the woken architect's role was published %+v, want the one wake task naming its role topic token %s", tasks, architectToken)
	}

	if err := architect.Handle(r.ctx, supervise.RequestSuspend{Claim: architectToken, Reason: "the issue's pod is released", By: supervise.SuspendedByReleased}); err != nil {
		t.Fatalf("release the woken architect: %v", err)
	}
	drain("the root's pod suspension")

	clock = clock.Add(pods.RetroWakeWindow + time.Minute)
	for range 10 {
		if _, err := r.pool.Exec(r.ctx, `update outbox set next_at = now() where next_at > now()`); err != nil {
			t.Fatalf("bring the tree's close and the rows ahead of it due: %v", err)
		}
		drain("the tree's close the hour after its last retro ended")
		if architect.Claim().State == supervise.StateRetired {
			break
		}
	}
	if got := architect.Claim().State; got != supervise.StateRetired {
		t.Fatalf("the architect once the hour has passed = %s, want retired: the tree closed again", got)
	}
	if lc := r.lifecycle(root.Tree); !lc.CleanupStarted || lc.CleanupConfirmedAt.IsZero() || lc.Epoch != 2 {
		t.Fatalf("the lifecycle once the hour has passed = %+v, want epoch 2's cleanup confirmed", lc)
	}
	if got := r.removed.Load(); got <= removedAtLinger {
		t.Fatalf("the tree's close removed no workspace (%d removals, %d at the linger's end), want the one the retro ran in removed", got, removedAtLinger)
	}
}

// claim working, so its turn finishes, and the retro's start, which the outbox runs during the
// running turn, queues the retro's task on the claim, published into that turn, rather than
// stopping or replacing the turn. Once the turn ends the retro's task is the next one taken. The
// issue is recorded mid-run, in planning, with its run's start on record, and the planner's
// completion moves it to implementing, so the close reads that run as one that started and had
// no retro.
func TestARetroTaskFollowsTheRunningTurnOfTheSparedAgent(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208",
		Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, issue)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, time.Now().Add(-time.Hour).UTC(), true)
	}); err != nil {
		t.Fatalf("mark the run of %s started: %v", issue.Key, err)
	}
	holdSlot(t, pool, issue.Key)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	planner := mustClaimToken(t, issue.Key, claim.RolePlanner)
	implementer := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	sup.deps.Conns.(*fake.Conns).Register(planner, fake.NewConn())
	sup.deps.Conns.(*fake.Conns).Register(implementer, fake.NewConn())
	plannerMachine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: planner, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := plannerMachine.Handle(ctx, supervise.RequestSpawn{Claim: planner}); err != nil {
		t.Fatalf("spawn the planner: %v", err)
	}
	generation := plannerMachine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: planner, Generation: generation},
		supervise.RequestRegister{Claim: planner, Generation: generation, Session: "ses-plan", SessionFile: "/tmp/plan.jsonl", CapabilityHash: []byte("planner-capability")},
		supervise.RequestReady{Claim: planner, Generation: generation, Session: "ses-plan"},
		supervise.RequestDeliver{Claim: planner, Task: "Continue Workflow. Issue: LEGION-208. Phase: planning.", Phase: phase.Planning, Generation: 1},
	} {
		if err := plannerMachine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the planner's machine's decisions in flight to end", plannerMachine.Wait)
	for _, ev := range []supervise.Event{
		supervise.StreamCardTaken{Claim: planner, EventID: tasksOf(sup).eventOf(plannerMachine.Claim().Pending.ID)},
		supervise.StreamTurnStart{Claim: planner},
	} {
		if err := plannerMachine.Handle(ctx, ev); err != nil {
			t.Fatalf("take the planning task and start its turn: handle %T: %v", ev, err)
		}
	}
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: 24 * time.Hour}, quietLogger(), workflowtest.Core)
	clock := time.Now()
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: issue.Key, Status: "in_progress"}}, notices: &outboxPublisher{},
		handlers: []intake.Handler{engine}, now: func() time.Time { return clock }, log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	run := func(what string) {
		t.Helper()
		clock = clock.Add(time.Hour)
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run %s: %v", what, err)
		}
	}

	applyCompletion(t, pool, "handoff:planner:planning", intake.HandoffComplete{Generation: 1, Issue: issue.Key, Role: claim.RolePlanner,
		Claim: planner, HandoffRecord: "plan-1", HandoffVersion: 1}, engine)
	run("the transition's effects")
	machine, started := sup.Machine(implementer)
	if !started {
		t.Fatal("the move into implementing started no implementer")
	}
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
	generation = machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: implementer, Generation: generation},
		supervise.RequestRegister{Claim: implementer, Generation: generation, Session: "ses-implement", SessionFile: "/tmp/implement.jsonl",
			CapabilityHash: []byte("implementer-capability")},
		supervise.RequestReady{Claim: implementer, Generation: generation, Session: "ses-implement"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	awaitSent(t, machine)
	implementing := machine.Claim().Pending
	if implementing.Phase != phase.Implementing {
		t.Fatalf("the implementer's first task = %+v, want its implementing task", implementing)
	}
	takeHeldTask(ctx, t, machine, implementer)

	applyFact(t, pool, "dispatch", "ev-done", intake.DispatchIssue{Key: issue.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.closed",
		Status: "done", Title: issue.Title, Rank: "U"}, engine)
	run("the close's effects")
	held := machine.Claim()
	if held.State != supervise.StateWorking {
		t.Fatalf("the implementer after the close is %s, want still working the turn the close found it in", held.State)
	}
	for _, call := range rt.Calls() {
		if (call.Method == "Suspend" || call.Method == "Release") && call.Locator.Claim == implementer {
			t.Fatalf("the close stopped the implementer (%s), want it kept for the retro", call.Method)
		}
	}
	p := held.Pending
	if p == nil || p.ID == implementing.ID || p.RetroRun != 1 || p.Phase != "" || !p.ConfirmedAt.IsZero() ||
		!strings.HasPrefix(p.Task, retroTaskLine(issue)) {
		t.Fatalf("the implementer's pending delivery after the close = %+v, want the retro's task of run 1, of no phase, not taken during the running turn", p)
	}

	endTurn(ctx, t, machine, implementer)
	awaitSent(t, machine)
	takeHeldTask(ctx, t, machine, implementer)
	if got := machine.Claim(); got.ServingRetro() != 1 || got.Pending == nil || got.Pending.ID != p.ID {
		t.Fatalf("the implementer's next turn serves retro run %d on %+v, want run 1 on the retro's task %s", got.ServingRetro(), got.Pending, p.ID)
	}
}

// claim of the child. The task waits for the ready of the process the retro's start resumed. When
// that wait ends the task is dropped rather than sent (workflowRuntime.retroAfterCloseHolds): its
// text says the issue is closed and the retro moves it nowhere, which the todo made false, and the
// report it asks for would be refused. No task is published to the agent, and the claim, in
// memory and in the store, holds no task, free for the new run's.
func TestTheTaskOfARetroATodoEndedIsDroppedRatherThanSent(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
	machine, token := r.claimOf(closed, claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByDaemon)
	run := r.openRetroAfterClose(closed, token)

	if err := r.runner.execute(r.ctx, retroStart(t, closed, claim.RoleImplementer, run, 85)); err != nil {
		t.Fatalf("the retro start of the closed child = %v, want its task delivered", err)
	}
	heldRetroTask(t, machine, 85, closed, run)
	if p := machine.Claim().Pending; !p.DeliveredAt.IsZero() {
		t.Fatalf("the retro's task was sent at %s before the todo, want it waiting unsent", p.DeliveredAt)
	}

	confirmOutboxNeverMerged(t, r.pool, closed.Key)
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour}, quietLogger(), workflowtest.Core)
	if _, err := intake.ApplyFact(r.ctx, r.pool, "dispatch", "child-todo", intake.DispatchIssue{Key: closed.Key, ResolvedRepo: "acme/widgets",
		Seq: closed.LastDispatchSeq + 1, Type: "issue.updated", Status: "todo", Title: closed.Title, Parent: *closed.Parent, Rank: closed.Rank}, engine); err != nil {
		t.Fatalf("apply the person's todo on %s: %v", closed.Key, err)
	}
	if retro := r.runRetro(closed, run); retro == nil || retro.Open() || retro.Outcome != record.RetroOutcomeStopped || retro.EndedBy != record.RetroEndTodo {
		t.Fatalf("the retro of run %d after the todo = %+v, want it ended stopped by the todo", run, retro)
	}

	readyUp(r.ctx, r.t, machine, token)
	if tasks := r.publishedTo(token); len(tasks) != 0 {
		t.Fatalf("the agent's role was published %+v, want nothing: the retro the task is of was ended by the todo", tasks)
	}
	if got := machine.Claim(); got.Pending != nil || got.State != supervise.StateReady {
		t.Fatalf("the implementer after its ready = %s holding %+v, want it ready holding nothing", got.State, got.Pending)
	}
	stored, found, err := r.st.ReadClaim(r.ctx, token)
	if err != nil || !found {
		t.Fatalf("read the implementer's stored claim: found %t, error %v", found, err)
	}
	if stored.Pending != nil {
		t.Fatalf("the store still holds the implementer's delivery %+v, want it retired", stored.Pending)
	}
}

func TestARetroWakeOfTheRootArchitectOfALingeringTreeIsSentNotHeld(t *testing.T) {
	t.Parallel()
	root := checkRoot()
	r := newRetroOutboxRig(t, []record.Issue{root})
	machine, token := r.claimOf(root, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByDaemon)
	r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
	if _, ok := r.sup.deps.Conns.Conn(token); !ok {
		t.Fatalf("no fake connection registered for %s", token)
	}

	wakeTask := "Your tree left the workflow, and the daemon stopped your session with it. A retro Legion runs after the close of an issue of your tree is open."
	row := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
		Generation: root.Generation, WakeKind: pods.WakeRoleMessage, RetroWake: true, Task: wakeTask}, time.Now())
	row.ID = 79

	if err := r.runner.execute(r.ctx, row); err != nil {
		t.Fatalf("the retro wake of %s's architect = %v, want the architect resumed", root.Key, err)
	}
	if got := machine.Claim(); got.LastStartRow != 79 || got.State == supervise.StateSuspended {
		t.Fatalf("the architect after the retro wake = %s with last start %d, want resumed by row 79", got.State, got.LastStartRow)
	}
	relaunchedInItsSession(t, r.rt, token)

	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	launch := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: launch},
		supervise.RequestRegister{Claim: token, Generation: launch, Session: retroAgentSession, SessionFile: retroAgentSessionFile,
			CapabilityHash: []byte("capability-of-" + retroAgentSession)},
		supervise.RequestReady{Claim: token, Generation: launch, Session: retroAgentSession},
	} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			t.Fatalf("handle %T for %s: %v", ev, token, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)

	p := machine.Claim().Pending
	if p == nil || p.ID != supervise.RetroWakeTaskID("outbox:79") || !p.RetroWake() || p.Phase != "" || p.Task != wakeTask {
		t.Fatalf("the architect's pending delivery = %+v, want outbox:79 with no phase carrying the wake task", p)
	}
	if p.Generation != 0 {
		t.Errorf("the retro wake delivery names generation %d, want 0 (a task of no run)", p.Generation)
	}
	if tasks := r.publishedTo(token); len(tasks) != 1 || tasks[0].DeliveryID != p.ID || tasks[0].Message != wakeTask {
		t.Errorf("the resumed architect's role was published %+v, want the one wake task outbox:79 sent rather than held", tasks)
	}
	if p.DeliveredAt.IsZero() {
		t.Errorf("the retro wake delivery %s has zero DeliveredAt, want it sent to the resumed architect", p.ID)
	}
}

func TestARetroWakeLeavesAStepSuspendedArchitectSuspended(t *testing.T) {
	t.Parallel()
	root := checkRoot()
	r := newRetroOutboxRig(t, []record.Issue{root})
	token := mustClaimToken(t, root.Key, claim.RoleArchitect)
	machine, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Tree, TreeEpoch: 1, Issue: root.Key,
		Role: claim.RoleArchitect, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon,
		StepSuspended: true, Session: retroAgentSession, SessionFile: sessionFileOf(retroAgentSession)}, "")
	if err != nil {
		t.Fatalf("record the step-suspended architect of %s: %v", root.Key, err)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
	spawns, resumes := len(r.rt.CallsOf("Spawn")), len(r.rt.CallsOf("Resume"))

	if err := r.runner.execute(r.ctx, retroWakeRow(t, root, 79)); err != nil {
		t.Fatalf("the retro wake of the step-suspended architect = %v, want it finished without acting", err)
	}
	if c := machine.Claim(); c.State != supervise.StateSuspended || !c.StepSuspended {
		t.Fatalf("after the retro wake the architect is %+v, want it still step-suspended", c)
	}
	if nowSpawns, nowResumes := len(r.rt.CallsOf("Spawn")), len(r.rt.CallsOf("Resume")); nowSpawns != spawns || nowResumes != resumes {
		t.Fatalf("the retro wake made %d spawns and %d resumes, want none", nowSpawns-spawns, nowResumes-resumes)
	}
}

const retroWakeTask = "Your tree left the workflow, and the daemon stopped your session with it. Somebody published a message to your role topic."

func retroWakeRow(t *testing.T, root record.Issue, id int64) record.OutboxRow {
	t.Helper()
	row := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
		Generation: root.GenerationOf("start", claim.RoleArchitect), WakeKind: pods.WakeRoleMessage, RetroWake: true, Task: retroWakeTask}, time.Now())
	row.ID = id
	return row
}

func TestARetroWakeStartIsFencedOnTheHourAfterTheTreesLastRetroEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fence func(r *retroOutboxRig, root record.Issue, run uint64) record.Issue
		acts  bool
	}{
		{name: "a retro of the tree is open", acts: true, fence: func(_ *retroOutboxRig, root record.Issue, _ uint64) record.Issue { return root }},
		{name: "the tree's last retro ended a minute ago", acts: true, fence: func(r *retroOutboxRig, root record.Issue, run uint64) record.Issue {
			r.endRetroAfterCloseAt(root, run, time.Now().Add(-time.Minute), record.RetroOutcomePassed, record.RetroEndReport)
			return root
		}},
		{name: "the root's next change raised its generation, a retro of the tree is open", acts: true, fence: func(r *retroOutboxRig, root record.Issue, _ uint64) record.Issue {
			root.Generation, root.TreeGeneration = 2, 1
			putOutboxIssue(r.t, r.pool, r.records, root)
			return root
		}},
		{name: "the tree's last retro ended over an hour ago", fence: func(r *retroOutboxRig, root record.Issue, run uint64) record.Issue {
			r.endRetroAfterCloseAt(root, run, time.Now().Add(-time.Hour-time.Minute), record.RetroOutcomePassed, record.RetroEndReport)
			return root
		}},
		{name: "the tree is past its linger, its last retro ended a minute ago", acts: true, fence: func(r *retroOutboxRig, root record.Issue, run uint64) record.Issue {
			r.endRetroAfterCloseAt(root, run, time.Now().Add(-time.Minute), record.RetroOutcomePassed, record.RetroEndReport)
			until := time.Now().Add(-30 * time.Second)
			root.LingerUntil = &until
			putOutboxIssue(r.t, r.pool, r.records, root)
			return root
		}},
		{name: "the tree runs again", fence: func(r *retroOutboxRig, root record.Issue, run uint64) record.Issue {
			r.endRetroAfterCloseAt(root, run, time.Now().Add(-time.Minute), record.RetroOutcomeStopped, record.RetroEndTodo)
			root.Phase, root.Status, root.LingerUntil = phase.Planning, "in_progress", nil
			putOutboxIssue(r.t, r.pool, r.records, root)
			return root
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := checkRoot()
			r := newRetroOutboxRig(t, []record.Issue{root})
			architect, token := r.claimOf(root, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByDaemon)
			run := r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
			root = tc.fence(r, root, run)

			if err := r.runner.execute(r.ctx, retroWakeRow(t, root, 79)); err != nil {
				t.Fatalf("the retro wake of %s's architect = %v, want it run", root.Key, err)
			}
			got := architect.Claim()
			if !tc.acts {
				if got.State != supervise.StateSuspended || got.LastStartRow != 0 || got.Pending != nil || len(r.rt.CallsOf("Resume")) != 0 {
					t.Fatalf("the architect after the retro wake = %s with last start %d and pending %+v, resumes %+v; want it left suspended with nothing started",
						got.State, got.LastStartRow, got.Pending, r.rt.CallsOf("Resume"))
				}
				return
			}
			if got.State == supervise.StateSuspended || got.LastStartRow != 79 || got.Pending == nil || got.Pending.Task != retroWakeTask {
				t.Fatalf("the architect after the retro wake = %s with last start %d and pending %+v, want it resumed by row 79 holding the wake's task",
					got.State, got.LastStartRow, got.Pending)
			}
			relaunchedInItsSession(t, r.rt, token)
		})
	}
}

func TestARootArchitectWithAQueuedRetroWakeIsNotSuspended(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		wakeFirst bool
	}{
		{name: "the report before the outbox runs the wake"},
		{name: "the report after the wake resumed the architect", wakeFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := checkRoot()
			r := newRetroOutboxRig(t, []record.Issue{root})
			engine := r.wakeEngine()
			architect, token := r.claimOf(root, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByDaemon)
			agent := mustClaimToken(t, root.Key, claim.RoleImplementer)
			run := r.openRetroAfterClose(root, agent)
			drain := func(what string) {
				t.Helper()
				for range 2 {
					if err := r.runner.RunOnce(r.ctx); err != nil {
						t.Fatalf("run %s: %v", what, err)
					}
				}
			}

			applyFact(t, r.pool, "listener", "finding-of-"+root.Key, intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token),
				At: time.Now(), Report: "finding-of-" + root.Key}, engine)
			if tc.wakeFirst {
				drain("the wake")
			}
			applyFact(t, r.pool, "api", fmt.Sprintf("retro-after-close:%s:%d", root.Key, run), intake.RetroReport{Issue: root.Key, Claim: agent,
				Generation: run, PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan fit the work."}}, engine)
			drain("the rows of the finding and the report")

			if got := architect.Claim(); got.State == supervise.StateSuspended || got.Pending == nil {
				t.Fatalf("the root architect after its retro's finding and report = %s holding %+v, want it resumed by the wake, holding the wake's task",
					got.State, got.Pending)
			}
			relaunchedInItsSession(t, r.rt, token)
			readyUp(r.ctx, t, architect, token)
			if got := architect.Claim(); got.State == supervise.StateSuspended || got.Pending == nil {
				t.Fatalf("the root architect at its ready = %s holding %+v, want it up with the wake's task: no suspension stops it before its task",
					got.State, got.Pending)
			}
			awaitSent(t, architect)
			if tasks := r.publishedTo(token); len(tasks) != 1 || !strings.Contains(tasks[0].Message, string(token)) {
				t.Fatalf("the woken architect's role was published %+v, want the one wake task naming its role topic token %s", tasks, token)
			}
		})
	}
}

func TestARetroWakeTaskIsNotSentAtTheTreesReadmission(t *testing.T) {
	t.Parallel()
	root := checkRoot()
	r := newRetroOutboxRig(t, []record.Issue{root})
	architect, token := r.claimOf(root, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByDaemon)
	r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
	if err := r.runner.execute(r.ctx, retroWakeRow(t, root, 79)); err != nil {
		t.Fatalf("the retro wake of %s's architect = %v, want the architect resumed", root.Key, err)
	}
	suspend := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "suspend", Tree: root.Tree, Role: claim.RoleArchitect,
		Generation: root.Generation, Reason: "the tree of " + root.Key + " lingers"}, time.Now())
	suspend.ID = 80
	_ = r.runner.execute(r.ctx, suspend)
	readyUp(r.ctx, t, architect, token)
	if got := architect.Claim(); got.State != supervise.StateSuspended || got.Pending == nil || got.Pending.Task != retroWakeTask {
		t.Fatalf("the architect after its suspension = %s holding %+v, want it suspended holding the wake's task", got.State, got.Pending)
	}
	sent := len(r.publishedTo(token))

	readmitted := root
	readmitted.Phase, readmitted.Status, readmitted.Generation, readmitted.LingerUntil = phase.Planning, "in_progress", root.Generation+1, nil
	readmitOutboxRoot(t, r.pool, r.records, readmitted)
	const readmissionTask = "Continue root. Issue: LEGION-208. The tree runs again."
	start := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
		Generation: readmitted.Generation, Task: readmissionTask}, time.Now())
	start.ID = 81
	_ = r.runner.execute(r.ctx, start)
	readyUp(r.ctx, t, architect, token)
	if err := r.runner.execute(r.ctx, start); err != nil {
		t.Fatalf("the readmission's start of the architect = %v, want its task delivered", err)
	}
	awaitSent(t, architect)
	var tasks []string
	for _, task := range r.publishedTo(token)[sent:] {
		tasks = append(tasks, task.Message)
	}
	if len(tasks) != 1 || tasks[0] != readmissionTask {
		t.Fatalf("the architect's process was sent %q after the readmission, want the readmission's task alone and never the stale wake's", tasks)
	}
}

func retroIdleChild() record.Issue {
	child := retroClosedChild()
	child.Phase, child.Status, child.LastDispatchSeq = phase.Implementing, "in_progress", 1
	return child
}

func newRetroIdleRig(t *testing.T) (*idleRig, record.Issue, uint64) {
	t.Helper()
	ctx := context.Background()
	rig := newIdleRigOf(t, retroIdleChild(), retroRunningTree())
	rig.w.releaseIdlePod(ctx, rig.issue.Key)
	holdTeardownBack(t, rig)
	rig.drain(t)
	if got := rig.machine.Claim(); !got.Released() || !rig.marked(t) {
		t.Fatalf("the implementer = %s by %s and the mark stands = %t, want it released under a release still running",
			got.State, got.SuspendedBy, rig.marked(t))
	}
	closed := rig.issue
	closed.Phase, closed.Status = phase.Done, "done"
	putOutboxIssue(t, rig.pool, rig.issues, closed)
	run := closed.Generation
	started := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.issues.MarkRunStarted(ctx, tx, closed.Key, run, closed.Tree, started.Add(-24*time.Hour), true); err != nil {
			return err
		}
		if err := rig.issues.MarkRetroStarted(ctx, tx, closed.Key, run, started); err != nil {
			return err
		}
		return rig.issues.OpenRetroAfterClose(ctx, tx, closed.Key, run, closed.Tree, started, started.Add(workflow.RetroAfterCloseBound), rig.token, 0)
	}); err != nil {
		t.Fatalf("open the retro after the close of %s: %v", closed.Key, err)
	}
	return rig, closed, run
}

func wakeRetroAgent(t *testing.T, rig *idleRig, closed record.Issue, run uint64) {
	t.Helper()
	if taken, err := rig.st.TakePodWake(context.Background(), "legion", closed.Key, rig.token, claim.RoleImplementer, pods.WakeRoleMessage, time.Now().UTC(), 0); err != nil || !taken {
		t.Fatalf("take the role message's wake = %t, %v; want it taken", taken, err)
	}
	enqueueOutbox(t, rig.pool, rig.issues, mustOutboxRow(t, closed.Key, record.SuperviseRequest{Op: "start", Tree: closed.Tree,
		Role: claim.RoleImplementer, Generation: closed.Generation, Task: workflow.WakeTask(pods.WakeRoleMessage, string(rig.token), workflow.StoppedByRelease),
		WakeKind: pods.WakeRoleMessage, WakeDetail: string(rig.token), RetroRun: run}, time.Now().UTC()))
}

func implementerStarts(t *testing.T, rig *idleRig, issue string) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, start := range startRequestsOf(t, rig.pool, issue) {
		if start.Role == claim.RoleImplementer {
			starts = append(starts, start)
		}
	}
	return starts
}

func resumedOnceInThePodThatStayed(t *testing.T, rig *idleRig) {
	t.Helper()
	resumes := len(rig.rt.CallsOf("Resume"))
	if _, err := rig.pool.Exec(context.Background(), `update outbox set next_at = now() where issue = $1`, rig.issue.Key); err != nil {
		t.Fatalf("make the issue's rows due: %v", err)
	}
	rig.drain(t)
	if got := rig.machine.Claim(); got.Released() {
		t.Fatalf("the implementer after the drain = %s by %s, want the cancel's resume to have brought it back in the pod that stayed",
			got.State, got.SuspendedBy)
	}
	if n := len(rig.rt.CallsOf("Resume")) - resumes; n != 1 {
		t.Fatalf("the implementer was resumed %d times after the cancel, want once", n)
	}
}

func TestACancelledReleaseResumesTheRetrosAgentWhetherOrNotItDroppedAWakeOfIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		woken bool
	}{
		{name: "a wake of the agent dropped", woken: true},
		{name: "no wake of the agent dropped", woken: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, closed, run := newRetroIdleRig(t)
			if tc.woken {
				wakeRetroAgent(t, rig, closed, run)
			}
			const lookTask = "Production check of LEGION-209: the look the merge's deploy woke."
			enqueueOutbox(t, rig.pool, rig.issues, mustOutboxRow(t, closed.Key, record.SuperviseRequest{Op: "start", Tree: closed.Tree,
				Role: claim.RoleTester, Generation: closed.Generation, Task: lookTask, CheckLook: 1,
				CheckOpenedAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)}, time.Now().UTC()))
			var teardown int64
			if err := rig.pool.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'issue_release'`, closed.Key).Scan(&teardown); err != nil {
				t.Fatalf("read the teardown row: %v", err)
			}
			decision, err := rig.st.IssueRelease(ctx, "legion", store.IssueReleased{Issue: closed.Key, Tree: closed.Tree,
				IssueGeneration: closed.Generation, TreeGeneration: retroRunningTree().Generation, Row: teardown}, record.OutOfWorkflow)
			if err != nil || decision.Act != store.ReleaseCancel || decision.Cause != store.ReleaseCauseOvertaken {
				t.Fatalf("the teardown's decision = %s for %s, %v; want a cancel, the release overtaken by the look", decision.Act, decision.Cause, err)
			}

			rig.runRow(t, "issue_release", "")
			if rig.marked(t) {
				t.Fatal("the teardown left the release marked, want it cancelled")
			}
			if starts := implementerStarts(t, rig, closed.Key); len(starts) != 1 || starts[0].RetroRun != run || starts[0].Task != "" ||
				starts[0].WakeKind != "" || starts[0].Generation != closed.Generation {
				t.Fatalf("queued starts of the implementer = %+v, want the cancel's one resume at generation %d, carrying run %d of the retro after the close and no task",
					starts, closed.Generation, run)
			}
			resumedOnceInThePodThatStayed(t, rig)
		})
	}
}

func TestACancelAfterTheRetrosIssueWentBackToTodoResumesTheRoleWithNoRetroMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig, closed, run := newRetroIdleRig(t)
	wakeRetroAgent(t, rig, closed, run)

	confirmOutboxNeverMerged(t, rig.pool, closed.Key)
	engine := workflow.New(rig.issues, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour}, quietLogger(), workflowtest.Core)
	if _, err := intake.ApplyFact(ctx, rig.pool, "dispatch", "child-todo", intake.DispatchIssue{Key: closed.Key, ResolvedRepo: "acme/widgets",
		Seq: closed.LastDispatchSeq + 1, Type: "issue.updated", Status: "todo", Title: closed.Title, Parent: *closed.Parent, Rank: closed.Rank}, engine); err != nil {
		t.Fatalf("apply the person's todo on %s: %v", closed.Key, err)
	}
	var retro *record.RunRetro
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		retro, err = rig.issues.RunRetro(ctx, tx, closed.Key, run)
		return err
	}); err != nil {
		t.Fatalf("read the record of run %d of %s: %v", run, closed.Key, err)
	}
	if again := readIssue(t, rig.pool, closed.Key); again == nil || again.Generation != run+1 || retro == nil || retro.Open() || retro.EndedBy != record.RetroEndTodo {
		t.Fatalf("after the todo the child = %+v and its retro of run %d = %+v, want the child at generation %d and the retro ended by the todo",
			again, run, retro, run+1)
	}

	rig.runRow(t, "issue_release", "")
	if rig.marked(t) {
		t.Fatal("the teardown left the release marked, want it cancelled")
	}
	if starts := implementerStarts(t, rig, closed.Key); len(starts) != 1 || starts[0].Generation != run+1 || starts[0].RetroRun != 0 ||
		starts[0].RetroWake || starts[0].WakeKind != "" || starts[0].Task != "" {
		t.Fatalf("queued starts of the implementer = %+v, want the cancel's one resume at generation %d with no mark of the retro that ended and no task",
			starts, run+1)
	}
	resumedOnceInThePodThatStayed(t, rig)
}

func TestACancelsResumeOfTheRootArchitectARetrosFindingWokeResumesIt(t *testing.T) {
	t.Parallel()
	nextChange := checkRoot()
	nextChange.Generation, nextChange.TreeGeneration = 2, 1
	for _, tc := range []struct {
		name string
		root record.Issue
	}{
		{name: "the root at its tree's run", root: checkRoot()},
		{name: "the root after its next change", root: nextChange},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := tc.root
			r := newRetroOutboxRig(t, []record.Issue{root})
			architect, token := r.claimOf(root, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByReleased)
			r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
			dropped := workflow.WakeTask(pods.WakeRoleMessage, string(token), workflow.StoppedByRelease)
			resume, err := r.runner.releaseResume(root.Key, root.Tree)(token, claim.RoleArchitect,
				store.IssueRun{Tree: root.Tree, Generation: root.Generation, TreeGeneration: root.TreeGeneration},
				store.DroppedWake{Kind: pods.WakeRoleMessage, Detail: string(token), Task: dropped, RetroWake: true})
			if err != nil {
				t.Fatalf("build the cancel's resume of the root architect: %v", err)
			}
			row := record.OutboxRow{ID: 83, Kind: record.OutboxKind(resume.Kind), Issue: root.Key, Payload: resume.Payload}
			if err := r.runner.execute(r.ctx, row); err != nil {
				t.Fatalf("the cancel's resume of the root architect = %v, want the architect resumed", err)
			}
			got := architect.Claim()
			if got.State == supervise.StateSuspended || got.LastStartRow != 83 {
				t.Fatalf("the root architect after the cancel's resume = %s by %s with last start %d, want it resumed by row 83",
					got.State, got.SuspendedBy, got.LastStartRow)
			}
			want := workflow.TakenOverWakeTask(pods.WakeRoleMessage, string(token), dropped)
			if p := got.Pending; p == nil || p.ID != supervise.RetroWakeTaskID("outbox:83") || !p.RetroWake() || p.Task != want || p.Generation != 0 {
				t.Fatalf("the root architect's pending delivery = %+v, want the retro wake's task of row 83, %q, at generation 0", p, want)
			}
			if strings.Contains(want, "while your pod was gone") {
				t.Fatalf("the resume's task %q says the pod went away, which the cancel made false", want)
			}
			relaunchedInItsSession(t, r.rt, token)
		})
	}
}

type retroWindow struct {
	t       *testing.T
	r       *retroOutboxRig
	issue   record.Issue
	machine *supervise.Machine
	token   claim.Token
	conn    *fake.Conn
	clock   *heldClock
}

const retroPhaseEntry = 5

func (w *retroWindow) resume() {
	w.t.Helper()
	if err := w.machine.Handle(w.r.ctx, supervise.RequestRuleResume{Claim: w.token, Reason: "start row 81 of " + w.issue.Key + ` (phase "retro")`}); err != nil {
		w.t.Fatalf("resume %s: %v", w.token, err)
	}
}

func (w *retroWindow) deliver() {
	w.t.Helper()
	err := w.machine.Handle(w.r.ctx, supervise.RequestDeliver{Claim: w.token, Task: retroTaskLine(w.issue), Phase: phase.Retro,
		Generation: w.issue.Generation, Entry: retroPhaseEntry, ID: "outbox:81", Row: 81})
	if err != nil {
		w.t.Fatalf("deliver the retro's task to %s: %v", w.token, err)
	}
	testwait.Returns(w.t, "the machine's decisions in flight to end", w.machine.Wait)
}

// booting after the resume, the task published into a turn of the agent's own that has not taken
// it, its publish lost by the transport and waiting for the next sweep, and a turn that took it
// before the close and ended in a provider error after it, which takes the task back to be sent
// again. Each window ends with the task sent and taken, and its completion is the retro's report,
// answered 200 with the rating.
func TestARetroTaskOfTheClosedRunIsHeldNotDropped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		before, after func(w *retroWindow)
	}{
		{name: "booting after the resume", before: func(w *retroWindow) {
			w.resume()
			w.deliver()
		}, after: func(w *retroWindow) {
			readyUp(w.r.ctx, w.t, w.machine, w.token)
		}},
		{name: "published into a turn of the agent's own that has not taken it", before: func(w *retroWindow) {
			w.resume()
			readyUp(w.r.ctx, w.t, w.machine, w.token)
			w.conn.SetStreaming(true)
			if err := w.machine.Handle(w.r.ctx, supervise.StreamTurnStart{Claim: w.token}); err != nil {
				w.t.Fatalf("start the agent's own turn: %v", err)
			}
			w.deliver()
		}, after: func(w *retroWindow) {
			w.conn.SetStreaming(false)
			endTurn(w.r.ctx, w.t, w.machine, w.token)
		}},
		{name: "waiting for the next sweep after the transport lost its publish", before: func(w *retroWindow) {
			w.resume()
			readyUp(w.r.ctx, w.t, w.machine, w.token)
			tasksOf(w.r.sup).answerWith(func(rigTask) (string, error) { return "", errors.New("the connection to the listener dropped") })
			w.deliver()
		}, after: func(w *retroWindow) {
			tasksOf(w.r.sup).answerWith(nil)
			if err := w.machine.Handle(w.r.ctx, aliveObservation(w.machine)); err != nil {
				w.t.Fatalf("post the sweep's observation: %v", err)
			}
		}},
		{name: "sent again after a turn that ended in a provider error", before: func(w *retroWindow) {
			w.resume()
			readyUp(w.r.ctx, w.t, w.machine, w.token)
			w.deliver()
			awaitSent(w.t, w.machine)
			takeHeldTask(w.r.ctx, w.t, w.machine, w.token)
		}, after: func(w *retroWindow) {
			if err := w.machine.Handle(w.r.ctx, supervise.StreamAnswered{Claim: w.token, Model: workedProvider + "/" + workedModel,
				StopReason: "error", Generation: w.machine.Claim().Generation}); err != nil {
				w.t.Fatalf("report the turn's provider error: %v", err)
			}
			if err := w.machine.Handle(w.r.ctx, supervise.StreamTurnEnd{Claim: w.token}); err != nil {
				w.t.Fatalf("end the turn: %v", err)
			}
			testwait.Returns(w.t, "the machine's decisions in flight to end", w.machine.Wait)
			if fired := w.clock.fire(30 * time.Second); fired != 1 {
				w.t.Fatalf("firing the ladder's first wait ran %d timers, want 1", fired)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inRetro := retroClosedChild()
			inRetro.Phase, inRetro.Status = phase.Retro, "in_progress"
			r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), inRetro})
			clock := &heldClock{}
			r.sup.deps.Clock = clock
			r.sup.deps.StepStands = (&workflowRuntime{pool: r.pool, records: r.records}).stepStands
			machine, token := r.claimOf(inRetro, claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByDaemon)
			conn, _ := r.sup.deps.Conns.Conn(token)
			w := &retroWindow{t: t, r: r, issue: inRetro, machine: machine, token: token, conn: conn.(*fake.Conn), clock: clock}
			tc.before(w)

			closed := retroClosedChild()
			putOutboxIssue(t, r.pool, r.records, closed)
			run := r.openRetroOnEntry(closed, token, retroPhaseEntry)
			tc.after(w)

			testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
			if p := machine.Claim().Pending; p == nil || p.Phase != phase.Retro || p.Generation != run {
				t.Fatalf("the implementer holds %+v once the window ends, want the retro's task of run %d held: its retro after the close is open", p, run)
			}
			awaitSent(t, machine)
			takeHeldTask(r.ctx, t, machine, token)
			if status, body := r.completionRoute()(machine, retroReport()); status != http.StatusOK {
				t.Fatalf("the retro's report = %d %s, want 200", status, body)
			}
			want := intake.RetroReport{Issue: closed.Key, Claim: token, Generation: run,
				PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan named the tests the change needed."}}
			if got := r.facts.facts(); len(got) != 1 || !reflect.DeepEqual(got[0], intake.Fact(want)) {
				t.Fatalf("facts after the report = %+v, want the one report %+v", got, want)
			}
		})
	}
}
