package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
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
		RetroWakeHolds:       (&workflowRuntime{pool: pool, records: records}).retroWakeHolds,
		RetroAfterCloseHolds: (&workflowRuntime{pool: pool, records: records}).retroAfterCloseHolds,
		Limits:               supervise.Limits{LaunchFailures: 2},
		Timeouts:             supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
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

func (r *retroOutboxRig) claimOf(issue record.Issue, role claim.Role, state supervise.ClaimState) (*supervise.Machine, claim.Token) {
	r.t.Helper()
	return r.claimOfSession(issue, role, state, retroAgentSession)
}

func (r *retroOutboxRig) claimOfSession(issue record.Issue, role claim.Role, state supervise.ClaimState, session string) (*supervise.Machine, claim.Token) {
	r.t.Helper()
	token := mustClaimToken(r.t, issue.Key, role)
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: role,
		Generation: 1, State: state, Session: session, SessionFile: sessionFileOf(session)})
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
		return r.records.OpenRetroAfterClose(ctx, tx, issue.Key, run, issue.Tree, started, agent, entry)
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

func retroStart(t *testing.T, issue record.Issue, role claim.Role, run uint64) record.OutboxRow {
	t.Helper()
	return mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Generation: issue.Generation,
		RetroRun: run, Task: retroTaskLine(issue)}, time.Now())
}

func (r *retroOutboxRig) starts(row record.OutboxRow) int64 {
	r.t.Helper()
	id := enqueueID(r.t, r.pool, r.records, row)
	runLeased(r.t, r.runner, id)
	return id
}

func (r *retroOutboxRig) saysRetro(id int64, issue record.Issue) {
	r.t.Helper()
	if text, _ := wordsOfStart(r.t, r.runner, id); !strings.HasPrefix(text, retroTaskLine(issue)) {
		r.t.Fatalf("the agent heard %q at start %d, want the retro's task of %s", text, id, issue.Key)
	}
}

func (r *retroOutboxRig) hears(issue, session string) (texts []string) {
	r.t.Helper()
	sent := &storedMessages{}
	r.runner.reportSender = sent.send
	rows, err := r.pool.Query(r.ctx, "select id from outbox where issue = $1 and kind = $2 order by id", issue, string(record.OutboxKindAgentMessage))
	if err != nil {
		r.t.Fatalf("read the messages that wait on %s: %v", issue, err)
	}
	waiting, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		r.t.Fatalf("scan the messages that wait on %s: %v", issue, err)
	}
	for _, id := range waiting {
		runLeased(r.t, r.runner, id)
	}
	for _, msg := range sent.sent {
		if msg.Target == session {
			texts = append(texts, msg.Text)
		}
	}
	return texts
}

func retroTaskLine(issue record.Issue) string {
	return fmt.Sprintf("Working copy: branch %s.\nContinue %s. Issue: %s. Phase: retro.", claim.IssueBranch(issue.Key), issue.Title, issue.Key)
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
			machine, token := r.claimOf(closed, claim.RoleImplementer, supervise.StateQueued)
			run := r.openRetroAfterClose(closed, token)

			start := retroStart(t, closed, claim.RoleImplementer, run)
			start.ID = r.starts(start)
			if got := machine.Claim(); got.LastStartRow != start.ID || got.State == supervise.StateQueued {
				t.Fatalf("the implementer after the retro start = %s with last start %d, want resumed by row %d", got.State, got.LastStartRow, start.ID)
			}
			relaunchedInItsSession(t, r.rt, token)

			if err := executes(r.ctx, r.runner, start); err != nil {
				t.Fatalf("the retro start run again = %v, want it accepted as the same", err)
			}
			relaunchedInItsSession(t, r.rt, token)
			r.saysRetro(start.ID, closed)
		})
	}
}

func TestARetroStartRelaunchesTheRetiredImplementerInItsKeptSession(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
	machine, token := r.claimOf(closed, claim.RoleImplementer, supervise.StateQueued)
	run := r.openRetroAfterClose(closed, token)

	id := r.starts(retroStart(t, closed, claim.RoleImplementer, run))
	if got := machine.Claim(); got.State == supervise.StateQueued || got.LastStartRow != id || got.Session != retroAgentSession {
		t.Fatalf("the implementer after the retro start = %s with last start %d on session %q, want relaunched by row %d on %q",
			got.State, got.LastStartRow, got.Session, id, retroAgentSession)
	}
	if got := r.provisioned.Load(); got != 1 {
		t.Fatalf("the start provisioned %d workspaces, want the one the relaunch runs in", got)
	}
	relaunchedInItsSession(t, r.rt, token)
	r.saysRetro(id, closed)
}

func TestARetroStartCreatesTheImplementerThatNeverLaunched(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
	token := mustClaimToken(t, closed.Key, claim.RoleImplementer)
	run := r.openRetroAfterClose(closed, token)

	id := r.starts(retroStart(t, closed, claim.RoleImplementer, run))
	if _, found := r.sup.Machine(token); !found {
		t.Fatal("the retro start created no claim of the implementer")
	}
	if spawns := r.rt.CallsOf("Spawn"); len(spawns) != 1 || spawns[0].Spec.Claim != token {
		t.Fatalf("spawns = %+v, want the implementer spawned once", spawns)
	}
	if got := r.provisioned.Load(); got != 1 {
		t.Fatalf("the start provisioned %d workspaces, want the one the spawn runs in", got)
	}
	r.saysRetro(id, closed)
}

func TestPromotionCannotDelayAnOwedRetro(t *testing.T) {
	t.Parallel()
	queued := retroRunningTree()
	queued.Phase, queued.Status, queued.HandedOver = phase.Admitted, "todo", true
	owedRetroLaunches(t, queued, false)
}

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
	id := r.starts(mustOutboxRow(t, member.Key, record.SuperviseRequest{Op: "start", Tree: member.Tree, Role: claim.RoleImplementer,
		Generation: member.Generation, Phase: phase.Retro, Task: retroTaskLine(member)}, time.Now()))
	if _, found := r.sup.Machine(token); !found {
		t.Fatalf("the owed retro start of %s created no claim of its implementer", member.Key)
	}
	if spawns := r.rt.CallsOf("Spawn"); len(spawns) != 1 || spawns[0].Spec.Claim != token {
		t.Fatalf("spawns = %+v; want the implementer of %s spawned once", spawns, member.Key)
	}
	r.saysRetro(id, member)
}

func TestARetroStartFinishesWithoutActingWhenItsRetroIsNotOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fence func(r *retroOutboxRig, issue record.Issue, implementer claim.Token) record.OutboxRow
	}{
		{name: "no record of the run it names", fence: func(r *retroOutboxRig, issue record.Issue, implementer claim.Token) record.OutboxRow {
			run := r.openRetroAfterClose(issue, implementer)
			return retroStart(r.t, issue, claim.RoleImplementer, run-1)
		}},
		{name: "the retro its report ended", fence: func(r *retroOutboxRig, issue record.Issue, implementer claim.Token) record.OutboxRow {
			run := r.openRetroAfterClose(issue, implementer)
			r.endRetroAfterClose(issue, run, record.RetroOutcomePassed, record.RetroEndReport)
			return retroStart(r.t, issue, claim.RoleImplementer, run)
		}},
		{name: "the issue back in the workflow", fence: func(r *retroOutboxRig, issue record.Issue, implementer claim.Token) record.OutboxRow {
			run := r.openRetroAfterClose(issue, implementer)
			row := retroStart(r.t, issue, claim.RoleImplementer, run)
			r.endRetroAfterClose(issue, run, record.RetroOutcomeStopped, record.RetroEndTodo)
			again := issue
			again.Phase, again.Status, again.Generation = phase.Admitted, "todo", issue.Generation+1
			putOutboxIssue(r.t, r.pool, r.records, again)
			return row
		}},
		{name: "a start of a role that is not the retro's agent", fence: func(r *retroOutboxRig, issue record.Issue, implementer claim.Token) record.OutboxRow {
			run := r.openRetroAfterClose(issue, implementer)
			return retroStart(r.t, issue, claim.RoleTester, run)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed := retroClosedChild()
			r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
			implementer, implementerToken := r.claimOf(closed, claim.RoleImplementer, supervise.StateQueued)
			tester, _ := r.claimOf(closed, claim.RoleTester, supervise.StateQueued)
			wantRowDone(t, r.pool, r.starts(tc.fence(r, closed, implementerToken)))
			for _, machine := range []*supervise.Machine{implementer, tester} {
				if got := machine.Claim(); got.State != supervise.StateQueued || got.LastStartRow != 0 {
					t.Fatalf("%s = %s with last start %d, want left suspended with nothing started", got.Token, got.State, got.LastStartRow)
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
	machine, token := r.claimOf(verifying, claim.RoleImplementer, supervise.StateQueued)
	run := r.openRetroAfterClose(verifying, token)

	id := r.starts(retroStart(t, verifying, claim.RoleImplementer, run))
	if got := machine.Claim(); got.LastStartRow != id || got.State == supervise.StateQueued {
		t.Fatalf("the implementer after the retro start while %s verifies = %s with last start %d, want it resumed by row %d: "+
			"the retro beside the merge goes on through verifying", verifying.Key, got.State, got.LastStartRow, id)
	}
	relaunchedInItsSession(t, r.rt, token)
	r.saysRetro(id, verifying)
}

func TestARetroAfterACloseSurvivesARestart(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
	machine, token := r.claimOf(closed, claim.RoleImplementer, supervise.StateQueued)
	run := r.openRetroAfterClose(closed, token)
	id := r.starts(retroStart(t, closed, claim.RoleImplementer, run))
	r.saysRetro(id, closed)
	if err := machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start the retro's turn: %v", err)
	}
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
	if got := again.Claim(); got.LastStartRow != id || got.Session != retroAgentSession || got.State != supervise.StateIdle {
		t.Fatalf("after the restart the implementer is %s on session %q with last start %d, want it idle on %q with the retro's start %d",
			got.State, got.Session, got.LastStartRow, retroAgentSession, id)
	}
	if heard := r.hears(closed.Key, retroAgentSession); len(heard) != 0 {
		t.Fatalf("after the restart the implementer heard %q, want nothing more: it was told the retro's task", heard)
	}
	if got := r.runRetro(closed, run); got == nil || !got.Open() || got.Agent != token {
		t.Fatalf("the record of run %d after the restart = %+v, want its retro open by %s", run, got, token)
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
	machine, token := r.claimOf(root, claim.RoleImplementer, supervise.StateQueued)
	architect, architectToken := r.claimOfSession(root, claim.RoleArchitect, supervise.StateQueued, retroArchitectSession)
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
	if got, gotArchitect := machine.Claim().State, architect.Claim().State; got != supervise.StateQueued || gotArchitect != supervise.StateQueued {
		t.Fatalf("the implementer and the architect after the linger's end = %s and %s, want both retired", got, gotArchitect)
	}
	if lc := r.lifecycle(root.Tree); !lc.CleanupStarted || lc.CleanupConfirmedAt.IsZero() || lc.Epoch != 1 {
		t.Fatalf("the lifecycle after the linger's end = %+v, want epoch 1's cleanup confirmed", lc)
	}
	removedAtLinger := r.removed.Load()

	root.Status = "done"
	putOutboxIssue(t, r.pool, r.records, root)
	run := r.openRetroAfterClose(root, token)
	startRow := r.starts(retroStart(t, root, claim.RoleImplementer, run))
	if lc := r.lifecycle(root.Tree); !lc.OpenUnderWorkflow() || lc.Epoch != 2 {
		t.Fatalf("the lifecycle after the retro's start = %+v, want epoch 2 open under the workflow", lc)
	}
	if got := machine.Claim(); got.State == supervise.StateQueued || got.OperatorTree || got.LastStartRow != startRow {
		t.Fatalf("the implementer after the retro's start = %s (in the operator's tree %t) with last start %d, want relaunched by row %d in the workflow's tree",
			got.State, got.OperatorTree, got.LastStartRow, startRow)
	}
	if got := r.provisioned.Load(); got != 1 {
		t.Fatalf("the retro's start provisioned %d workspaces, want the one the linger removed, again", got)
	}
	relaunchedInItsSession(t, r.rt, token)
	r.saysRetro(startRow, root)

	applyFact(t, r.pool, "api", fmt.Sprintf("retro-after-close:%s:%d", root.Key, run), intake.RetroReport{Issue: root.Key, Claim: token,
		Generation: run, PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan fit the work."}}, engine)
	applyFact(t, r.pool, "listener", "finding-of-"+root.Key, intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(architectToken),
		At: time.Now(), Report: "finding-of-" + root.Key}, engine)
	drain("the retro's end and the finding's wake")
	if got := machine.Claim().State; got != supervise.StateQueued {
		t.Fatalf("the implementer after the retro's end = %s, want retired", got)
	}
	if got := architect.Claim(); got.State == supervise.StateQueued || got.OperatorTree {
		t.Fatalf("the architect after the finding's wake = %s (in the operator's tree %t), want it relaunched in the workflow's tree",
			got.State, got.OperatorTree)
	}
	relaunchedInSession(t, r.rt, architectToken, retroArchitectSession)
	if lc := r.lifecycle(root.Tree); !lc.OpenUnderWorkflow() || lc.Epoch != 2 {
		t.Fatalf("the lifecycle within the hour after the retro's end = %+v, want epoch 2 still open: the tree's close waits that hour out", lc)
	}
	readyUpAs(r.ctx, t, architect, architectToken, retroArchitectSession)
	if heard := r.hears(root.Key, retroArchitectSession); len(heard) != 1 || !strings.Contains(heard[0], string(architectToken)) {
		t.Fatalf("the woken architect heard %q, want the one wake task naming its role topic token %s", heard, architectToken)
	}

	if err := architect.Handle(r.ctx, supervise.RequestEnd{Claim: architectToken, Reason: "the architect's turn ended"}); err != nil {
		t.Fatalf("end the woken architect's session: %v", err)
	}
	drain("the root's pod suspension")

	clock = clock.Add(pods.RetroWakeWindow + time.Minute)
	for range 10 {
		if _, err := r.pool.Exec(r.ctx, `update outbox set next_at = now() where next_at > now()`); err != nil {
			t.Fatalf("bring the tree's close and the rows ahead of it due: %v", err)
		}
		drain("the tree's close the hour after its last retro ended")
		if lc := r.lifecycle(root.Tree); lc.CleanupStarted && !lc.CleanupConfirmedAt.IsZero() {
			break
		}
	}
	if got := architect.Claim().State; got != supervise.StateQueued {
		t.Fatalf("the architect once the hour has passed = %s, want queued: the tree closed again", got)
	}
	if lc := r.lifecycle(root.Tree); !lc.CleanupStarted || lc.CleanupConfirmedAt.IsZero() || lc.Epoch != 2 {
		t.Fatalf("the lifecycle once the hour has passed = %+v, want epoch 2's cleanup confirmed", lc)
	}
	if got := r.removed.Load(); got <= removedAtLinger {
		t.Fatalf("the tree's close removed no workspace (%d removals, %d at the linger's end), want the one the retro ran in removed", got, removedAtLinger)
	}
}

func TestARetroStartReachesTheSparedAgentInItsRunningTurn(t *testing.T) {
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
	plannerMachine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: planner, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued})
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
	} {
		if err := plannerMachine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the planner's machine's decisions in flight to end", plannerMachine.Wait)
	if err := plannerMachine.Handle(ctx, supervise.StreamTurnStart{Claim: planner}); err != nil {
		t.Fatalf("start the planning turn: %v", err)
	}
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: 24 * time.Hour}, quietLogger(), workflowtest.Core)
	clock := time.Now()
	sent := &storedMessages{}
	runner := &outbox{
		reportSender:    sent.send,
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
	answerLaunch(t, ctx, machine, implementer, "ses-implement")
	run("what the implementer's start says")
	if len(sent.sent) != 1 || !strings.Contains(sent.sent[0].Text, "Phase: implementing.") {
		t.Fatalf("the implementer heard %+v, want its implementing task", sent.sent)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: implementer}); err != nil {
		t.Fatalf("start the implementing turn: %v", err)
	}

	applyFact(t, pool, "dispatch", "ev-done", intake.DispatchIssue{Key: issue.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.closed",
		Status: "done", Title: issue.Title, Rank: "U"}, engine)
	run("the close's effects")
	run("what the retro's start says")
	held := machine.Claim()
	if held.State != supervise.StateWorking {
		t.Fatalf("the implementer after the close is %s, want still working the turn the close found it in", held.State)
	}
	for _, call := range rt.Calls() {
		if (call.Method == "Stop" || call.Method == "Release") && call.Locator.Claim == implementer {
			t.Fatalf("the close stopped the implementer (%s), want it kept for the retro", call.Method)
		}
	}

	endTurn(ctx, t, machine, implementer)
	run("the close's effects after the implementer's turn ends")
	if len(sent.sent) != 2 || sent.sent[1].Target != "ses-implement" || !strings.HasPrefix(sent.sent[1].Text, retroTaskLine(issue)) {
		t.Fatalf("the implementer heard %+v after the close, want its implementing task and then the retro's task once", sent.sent)
	}
	for _, call := range rt.Calls() {
		if (call.Method == "Stop" || call.Method == "Release") && call.Locator.Claim == implementer {
			t.Fatalf("the close's effects after the turn stopped the implementer (%s), want it kept for the retro", call.Method)
		}
	}
}

func TestTheWordsOfARetroThatATodoEndedAreDropped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		written bool
	}{
		{name: "waiting for the ready of the process the retro's start resumed"},
		{name: "written, and every send of them refused", written: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			closed := retroClosedChild()
			r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
			machine, token := r.claimOf(closed, claim.RoleImplementer, supervise.StateQueued)
			run := r.openRetroAfterClose(closed, token)
			id := r.starts(retroStart(t, closed, claim.RoleImplementer, run))
			if tc.written {
				readyUp(r.ctx, t, machine, token)
				r.refusedAt(id, closed)
			}

			confirmOutboxNeverMerged(t, r.pool, closed.Key)
			engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				Linger: time.Hour}, quietLogger(), workflowtest.Core)
			if _, err := intake.ApplyFact(r.ctx, r.pool, "dispatch", "child-todo", intake.DispatchIssue{Key: closed.Key, ResolvedRepo: "acme/widgets",
				Seq: closed.LastDispatchSeq + 1, Type: "issue.updated", Status: "todo", StatusChanged: true,
				Title: closed.Title, Parent: *closed.Parent, Rank: closed.Rank}, engine); err != nil {
				t.Fatalf("apply the person's todo on %s: %v", closed.Key, err)
			}
			if retro := r.runRetro(closed, run); retro == nil || retro.Open() || retro.Outcome != record.RetroOutcomeStopped || retro.EndedBy != record.RetroEndTodo {
				t.Fatalf("the retro of run %d after the todo = %+v, want it ended stopped by the todo", run, retro)
			}

			if text, _ := wordsOfStart(t, r.runner, id); text != "" {
				t.Fatalf("the agent heard %q, want nothing: the todo ended the retro the task is of", text)
			}
			if got := machine.Claim().State; got != supervise.StateReady {
				t.Fatalf("the implementer after the todo = %s, want it ready and told nothing", got)
			}
		})
	}
}

func (r *retroOutboxRig) refusedAt(id int64, issue record.Issue) {
	r.t.Helper()
	refusing := &storedMessages{refuse: errors.New("Envoy refused the message")}
	r.runner.reportSender = refusing.send
	runLeased(r.t, r.runner, id)
	row, _, held := rowUnder(r.t, r.pool, id)
	if !held || len(refusing.tries) != 1 || row.FirstPublish == nil || !strings.HasPrefix(row.FirstPublish.Message, retroTaskLine(issue)) {
		r.t.Fatalf("UNKNOWN: after %d refused sends start %d holds %+v, want the retro's task written and not sent", len(refusing.tries), id, row.FirstPublish)
	}
}

func TestARetroWakeOfTheRootArchitectOfALingeringTreeIsSentNotHeld(t *testing.T) {
	t.Parallel()
	root := checkRoot()
	r := newRetroOutboxRig(t, []record.Issue{root})
	machine, token := r.claimOf(root, claim.RoleArchitect, supervise.StateQueued)
	r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
	wakeTask := "Your tree left the workflow, and the daemon stopped your session with it. A retro Legion runs after the close of an issue of your tree is open."
	id := r.starts(mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
		Generation: root.Generation, WakeKind: pods.WakeRoleMessage, RetroWake: true, Task: wakeTask}, time.Now()))
	if got := machine.Claim(); got.LastStartRow != id || got.State == supervise.StateQueued {
		t.Fatalf("the architect after the retro wake = %s with last start %d, want resumed by row %d", got.State, got.LastStartRow, id)
	}
	relaunchedInItsSession(t, r.rt, token)
	if text, _ := wordsOfStart(t, r.runner, id); text != wakeTask {
		t.Errorf("the resumed architect heard %q, want the wake task", text)
	}
}

const retroWakeTask = "Your tree left the workflow, and the daemon stopped your session with it. Somebody published a message to your role topic."

func retroWakeRow(t *testing.T, root record.Issue) record.OutboxRow {
	t.Helper()
	return mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
		Generation: root.GenerationOf("start", claim.RoleArchitect), WakeKind: pods.WakeRoleMessage, RetroWake: true, Task: retroWakeTask}, time.Now())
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
			architect, token := r.claimOf(root, claim.RoleArchitect, supervise.StateQueued)
			run := r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
			root = tc.fence(r, root, run)

			id := r.starts(retroWakeRow(t, root))
			got := architect.Claim()
			if !tc.acts {
				if got.State != supervise.StateQueued || got.LastStartRow != 0 || len(r.rt.CallsOf("Resume")) != 0 {
					t.Fatalf("the architect after the retro wake = %s with last start %d, resumes %+v; want it left suspended with nothing started",
						got.State, got.LastStartRow, r.rt.CallsOf("Resume"))
				}
				wantRowDone(t, r.pool, id)
				return
			}
			if got.State == supervise.StateQueued || got.LastStartRow != id {
				t.Fatalf("the architect after the retro wake = %s with last start %d, want it resumed by row %d", got.State, got.LastStartRow, id)
			}
			relaunchedInItsSession(t, r.rt, token)
			if text, _ := wordsOfStart(t, r.runner, id); text != retroWakeTask {
				t.Fatalf("the resumed architect heard %q, want the wake's task", text)
			}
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
			architect, token := r.claimOf(root, claim.RoleArchitect, supervise.StateQueued)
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

			if got := architect.Claim(); got.State == supervise.StateQueued {
				t.Fatalf("the root architect after its retro's finding and report = %s, want it resumed by the wake", got.State)
			}
			relaunchedInItsSession(t, r.rt, token)
			readyUp(r.ctx, t, architect, token)
			if got := architect.Claim(); got.State == supervise.StateQueued {
				t.Fatalf("the root architect at its ready = %s, want it up: no suspension stops it before its task", got.State)
			}
			if heard := r.hears(root.Key, retroAgentSession); len(heard) != 1 || !strings.Contains(heard[0], string(token)) {
				t.Fatalf("the woken architect heard %q, want the one wake task naming its role topic token %s", heard, token)
			}
		})
	}
}

func TestARetroWakeTaskIsNotSentAtTheTreesReadmission(t *testing.T) {
	t.Parallel()
	root := checkRoot()
	r := newRetroOutboxRig(t, []record.Issue{root})
	architect, token := r.claimOf(root, claim.RoleArchitect, supervise.StateQueued)
	r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
	wake := r.starts(retroWakeRow(t, root))
	wantRowDone(t, r.pool, r.starts(mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "end_session", Tree: root.Tree, Role: claim.RoleArchitect,
		Generation: root.Generation, Reason: "the tree of " + root.Key + " lingers"}, time.Now())))
	if got := architect.Claim(); got.State != supervise.StateQueued {
		t.Fatalf("the architect after its end = %s, want it queued", got.State)
	}

	readmitted := root
	readmitted.Phase, readmitted.Status, readmitted.Generation, readmitted.LingerUntil = phase.Planning, "in_progress", root.Generation+1, nil
	readmitOutboxRoot(t, r.pool, r.records, readmitted)
	const readmissionTask = "Continue root. Issue: LEGION-208. The tree runs again."
	start := r.starts(mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
		Generation: readmitted.Generation, Task: readmissionTask}, time.Now()))
	readyUp(r.ctx, t, architect, token)
	if text, _ := wordsOfStart(t, r.runner, wake); text != "" {
		t.Fatalf("the architect heard the stale wake %q after the readmission, want nothing of it", text)
	}
	if text, _ := wordsOfStart(t, r.runner, start); text != readmissionTask {
		t.Fatalf("the architect heard %q after the readmission, want the readmission's task", text)
	}
}

const retroPhaseEntry = 5

func TestTheWordsOfARetroThatGoesOnAfterTheCloseStillReachItsAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		written bool
	}{
		{name: "waiting for the ready of the process that the retro's start resumed"},
		{name: "written, and every send of them refused", written: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inRetro := retroClosedChild()
			inRetro.Phase, inRetro.Status = phase.Retro, "in_progress"
			r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), inRetro})
			r.sup.deps.StepStands = (&workflowRuntime{pool: r.pool, records: r.records}).stepStands
			machine, token := r.claimOf(inRetro, claim.RoleImplementer, supervise.StateQueued)
			id := r.starts(mustOutboxRow(t, inRetro.Key, record.SuperviseRequest{Op: "start", Tree: inRetro.Tree, Role: claim.RoleImplementer,
				Generation: inRetro.Generation, Phase: phase.Retro, Entry: retroPhaseEntry, Task: retroTaskLine(inRetro)}, time.Now()))
			if tc.written {
				readyUp(r.ctx, t, machine, token)
				r.refusedAt(id, inRetro)
			}

			closed := retroClosedChild()
			putOutboxIssue(t, r.pool, r.records, closed)
			run := r.openRetroOnEntry(closed, token, retroPhaseEntry)

			r.saysRetro(id, closed)
			if got := r.runRetro(closed, run); got == nil || !got.Open() || got.Agent != token {
				t.Fatalf("the record of run %d = %+v, want its retro open by %s", run, got, token)
			}
		})
	}
}
