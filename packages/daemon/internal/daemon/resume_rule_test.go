package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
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

func readyClaimOf(t *testing.T, sup *supervisor, token claim.Token, role claim.Role) {
	t.Helper()
	readyClaimAs(t, sup, token, role, "ses-"+string(role))
}

func readyClaimAs(t *testing.T, sup *supervisor, token claim.Token, role claim.Role, session string) {
	t.Helper()
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	generation := machine.Claim().Generation
	file := "/tmp/" + strings.TrimPrefix(session, "ses-") + ".jsonl"
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: session, SessionFile: file},
		supervise.RequestReady{Claim: token, Generation: generation, Session: session},
	} {
		if err := machine.Handle(context.Background(), ev); err != nil {
			t.Fatalf("handle %T for %s: %v", ev, token, err)
		}
	}
}

func launchedClaim(t *testing.T, sup *supervisor, tree, issue string, role claim.Role) claim.Token {
	t.Helper()
	token := mustClaimToken(t, issue, role)
	launchedClaimAs(t, sup, tree, issue, role, "ses-"+string(role), token)
	return token
}

func launchedClaimAs(t *testing.T, sup *supervisor, tree, issue string, role claim.Role, session string, token claim.Token) *supervise.Machine {
	t.Helper()
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: tree, Issue: issue, Role: role, State: supervise.StateQueued,
	})
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(context.Background(), supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn %s: %v", token, err)
	}
	readyClaimAs(t, sup, token, role, session)
	return machine
}

func resumesOf(rt *fake.Runtime, token claim.Token) []fake.Call {
	var of []fake.Call
	for _, call := range rt.CallsOf("Resume") {
		if call.Spec.Claim == token || call.Locator.Claim == token {
			of = append(of, call)
		}
	}
	return of
}

func resumeTaskOf(t testing.TB, pool *store.Pool, engine *workflow.Engine, key string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the read of the resume task of %s: %v", key, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	issue, err := record.NewStore().Issue(ctx, tx, key)
	if err != nil || issue == nil {
		t.Fatalf("read the record of %s: %+v, %v", key, issue, err)
	}
	s, err := engine.PromotedScope(ctx, tx, *issue, issue.RunWorkerAt(nil, "", issue.Phase))
	if err != nil {
		t.Fatalf("read the scope of %s for its resume task: %v", key, err)
	}
	task, err := engine.ResumeTask(ctx, tx, s)
	if err != nil {
		t.Fatalf("compose the resume task of %s: %v", key, err)
	}
	return task
}

func implementerStartHolds(task, resume, branch string) bool {
	line, rest, ok := strings.Cut(resume, "\n")
	inserted, opened := strings.CutPrefix(task, line+"\n")
	if !ok || !opened || !strings.HasSuffix(inserted, rest) {
		return false
	}
	inserted = strings.TrimSuffix(inserted, rest)
	return strings.HasPrefix(inserted, "Run `legion working-copy --branch "+branch+" ") && !strings.Contains(rest, "`legion working-copy --branch ")
}

func TestABootRuleResumeThatSpendsTheLaunchBudgetFinishes(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	tester := launchedClaim(t, sup, issue.Tree, issue.Key, claim.RoleTester)
	machine, _ := sup.Machine(tester)
	if err := machine.Handle(context.Background(), supervise.RequestSuspend{Claim: tester, Reason: "LEGION-208 is backlog", By: supervise.SuspendedByDaemon}); err != nil {
		t.Fatalf("the daemon's suspend: %v", err)
	}
	unschedulable := errors.New("the pod was never scheduled")
	for range 20 {
		rt.ScriptResume(fake.SpawnResult{Err: unschedulable})
	}
	clock := time.Now()
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	engine := workflow.New(records, workflow.Config{Project: issue.Project}, quietLogger(), workflowtest.Core)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester,
		Generation: 1, Phase: phase.Testing, Task: resumeTaskOf(t, pool, engine, issue.Key), ResumeTask: true, RuleResume: true}, clock))

	for tick := range 6 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		clock = clock.Add(2 * time.Minute)
	}
	limit := sup.deps.Limits.LaunchFailures
	if got := machine.Claim().State; got != supervise.StateFailed || len(resumesOf(rt, tester)) != limit || outboxRows(t, pool) != 0 {
		t.Fatalf("after six ticks the tester is %s after %d launches with %d rows left; want failed after its budget of %d launches and the row finished",
			got, len(resumesOf(rt, tester)), outboxRows(t, pool), limit)
	}
}

func TestTheLingersSuspensionWaitsForTheArchitectsTurnToEnd(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	until := time.Now().Add(time.Hour)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}
	putOutboxIssue(t, pool, records, root)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	clock := newWaveClock()
	sup.deps.Clock = clock
	architect := launchedClaim(t, sup, root.Key, root.Key, claim.RoleArchitect)
	machine, _ := sup.Machine(architect)
	ctx := context.Background()
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: architect}); err != nil {
		t.Fatalf("the architect's turn: %v", err)
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "suspend", Tree: root.Tree, Role: claim.RoleArchitect,
		Generation: 1, Reason: "the tree of LEGION-208 lingers"}, time.Now()))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the linger's suspend: %v", err)
	}
	clock.advance(3 * sup.deps.Timeouts.Stop)
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if got := machine.Claim().State; got != supervise.StateWorking || len(rt.CallsOf("Suspend")) != 0 {
		t.Fatalf("three stop timeouts into the turn the architect is %s after %d suspensions, want its turn still running",
			got, len(rt.CallsOf("Suspend")))
	}
	endTurn(ctx, t, machine, architect)
	if got := machine.Claim().State; got != supervise.StateSuspended || len(rt.CallsOf("Suspend")) != 1 {
		t.Fatalf("after its turn the architect is %s after %d suspensions, want suspended once", got, len(rt.CallsOf("Suspend")))
	}
}

func operatorSuspend(t *testing.T, sup *supervisor, token claim.Token) {
	t.Helper()
	machine, _ := sup.Machine(token)
	if err := machine.Handle(context.Background(), supervise.RequestSuspend{Claim: token, Reason: "the operator suspended it", By: supervise.SuspendedByOperator}); err != nil {
		t.Fatalf("the operator's suspend of %s: %v", token, err)
	}
	if got := machine.Claim().State; got != supervise.StateSuspended {
		t.Fatalf("%s is %s after the operator's suspend, want suspended", token, got)
	}
}

func TestAStartWaitsForTheOperatorToResumeAClaimItSuspended(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	tester := launchedClaim(t, sup, issue.Tree, issue.Key, claim.RoleTester)
	operatorSuspend(t, sup, tester)
	clock := time.Now()
	var logged bytes.Buffer
	runner := &outbox{log: slog.New(slog.NewJSONHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester,
		Generation: 1, Phase: phase.Testing, Task: "Test it."}, clock))
	ctx := context.Background()
	machine, _ := sup.Machine(tester)

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the start: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if resumes := resumesOf(rt, tester); len(resumes) != 0 || machine.Claim().State != supervise.StateSuspended || outboxRows(t, pool) != 1 {
		t.Fatalf("after the start the tester is %s with %d resumes and %d rows, want it suspended, never resumed, the start waiting",
			machine.Claim().State, len(resumes), outboxRows(t, pool))
	}
	if waits := strings.Count(logged.String(), `"msg":"outbox row waits"`); waits != 1 ||
		!strings.Contains(logged.String(), `"level":"INFO","msg":"outbox row waits"`) ||
		!strings.Contains(logged.String(), "suspended by operator; its agent waits for the operator's resume: the suspension holds until the operator resumes the agent") {
		t.Fatalf("the waiting start logged %q, want one Info line naming the operator's suspension", logged.String())
	}

	if err := machine.Handle(ctx, supervise.RequestResume{Claim: tester, By: supervise.SuspendedByOperator}); err != nil {
		t.Fatalf("the operator's resume: %v", err)
	}
	clock = clock.Add(2 * time.Minute)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the start after the operator's resume: %v", err)
	}
	if pending := machine.Claim().Pending; outboxRows(t, pool) != 0 || pending == nil || pending.Task != "Test it." {
		t.Fatalf("after the operator's resume: %d rows, pending %+v; want the start run and its task held for the tester", outboxRows(t, pool), pending)
	}
}

func suspendedBefore0038(t *testing.T, sup *supervisor, tree, issue string, role claim.Role) claim.Token {
	t.Helper()
	token := claim.ControllerToken("legion")
	if role != claim.RoleController {
		token = mustClaimToken(t, issue, role)
	}
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: issue, Role: role,
		Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByUnknown,
		Session: "ses-" + string(role), SessionFile: "/tmp/" + string(role) + ".jsonl"}); err != nil {
		t.Fatalf("create the pre-0038 suspended %s: %v", role, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	return token
}

func TestAStartResumesAClaimSuspendedBeforeItsSourceWasRecorded(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	tester := suspendedBefore0038(t, sup, issue.Tree, issue.Key, claim.RoleTester)
	clock := time.Now()
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester,
		Generation: 1, Phase: phase.Testing, Task: "Test it."}, clock))

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the start: %v", err)
	}
	machine, _ := sup.Machine(tester)
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if got := machine.Claim(); len(resumesOf(rt, tester)) != 1 || got.State != supervise.StateLaunching || outboxRows(t, pool) != 0 ||
		got.Pending == nil || got.Pending.Task != "Test it." {
		t.Fatalf("after the start the tester is %s with %d resumes, %d rows and pending %+v; want its session relaunched once, the start run and its task held",
			got.State, len(resumesOf(rt, tester)), outboxRows(t, pool), got.Pending)
	}
}

func TestTheControllerKeeperResumesEveryControllerButOneTheOperatorSuspended(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		by      supervise.SuspendSource
		resumed bool
	}{
		{name: "suspended before 0038", by: supervise.SuspendedByUnknown, resumed: true},
		{name: "the operator's", by: supervise.SuspendedByOperator},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			token := suspendedBefore0038(t, sup, "", "", claim.RoleController)
			machine, _ := sup.Machine(token)
			if tc.by == supervise.SuspendedByOperator {
				if err := machine.Handle(context.Background(), supervise.RequestSuspend{Claim: token, Reason: "the operator suspended it", By: supervise.SuspendedByOperator}); err != nil {
					t.Fatalf("the operator's suspend: %v", err)
				}
			}
			keeper := newControllerKeeper(context.Background(), sup, "legion", time.Minute, 0, quietLogger())
			if err := keeper.keep(); err != nil {
				t.Fatalf("keep the controller: %v", err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
			if resumed := len(resumesOf(rt, token)) == 1 && machine.Claim().State == supervise.StateLaunching; resumed != tc.resumed {
				t.Fatalf("the keeper left the controller %s after %d resumes, want resumed %t", machine.Claim().State, len(resumesOf(rt, token)), tc.resumed)
			}
		})
	}
}

func readmissionRig(t *testing.T, suspend func(*supervisor, claim.Token)) (rt *fake.Runtime, sup *supervisor, architect, implementer claim.Token, readmit func(), tick func(time.Duration)) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	until := time.Now().Add(time.Hour)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 3, Status: "done", Rank: "U",
		LingerUntil: &until, LastDispatchSeq: 5, HandedOver: true}
	putOutboxIssue(t, pool, records, root)
	parent := root.Key
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "Child",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V"})
	sup, rt = newOutboxSupervisor(t, "legion", t.TempDir())
	architect = launchedClaim(t, sup, root.Key, root.Key, claim.RoleArchitect)
	implementer = launchedClaim(t, sup, root.Key, "LEGION-209", claim.RoleImplementer)
	suspend(sup, architect)
	suspend(sup, implementer)
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", quietLogger())
	var clock time.Time
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, root.Key), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		githubAPI: newBranchGitHub(t, nil, branchExists).url,
		dispatch:  &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Status: "todo"}}, handlers: []intake.Handler{engine, admission},
		now: func() time.Time { return clock }, log: quietLogger(),
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	tick = func(by time.Duration) {
		t.Helper()
		clock = time.Now().Add(by)
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
		for _, token := range []claim.Token{architect, implementer} {
			machine, _ := sup.Machine(token)
			testwait.Returns(t, "the decisions in flight of "+string(token)+"'s machine to end", machine.Wait)
		}
	}
	readmit = func() {
		t.Helper()
		confirmOutboxNeverMerged(t, pool, root.Key)
		applyFact(t, pool, "dispatch", "todo-again", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "todo",
			Title: root.Title, Rank: root.Rank, HandedOver: true}, engine, admission)
		applyFact(t, pool, "controller", "tick-after-the-readmission", intake.ControllerTick{}, engine, admission)
		tick(0)
		tick(0)
	}
	return rt, sup, architect, implementer, readmit, tick
}

func TestReadmissionResumesTheClaimsTheTreesCloseSuspended(t *testing.T) {
	t.Parallel()
	rt, sup, architect, implementer, readmit, _ := readmissionRig(t, func(sup *supervisor, token claim.Token) {
		machine, _ := sup.Machine(token)
		if err := machine.Handle(context.Background(), supervise.RequestSuspend{Claim: token, Reason: "the tree of LEGION-208 lingers", By: supervise.SuspendedByDaemon}); err != nil {
			t.Fatalf("the linger's suspend of %s: %v", token, err)
		}
	})
	readmit()
	for _, token := range []claim.Token{architect, implementer} {
		machine, _ := sup.Machine(token)
		if got := machine.Claim().State; got != supervise.StateLaunching || len(resumesOf(rt, token)) != 1 {
			t.Fatalf("after re-admission %s is %s with %d resumes, want its session relaunched once", token, got, len(resumesOf(rt, token)))
		}
	}
}

func TestReadmissionSpawnsAFreshArchitectAfterForgettingItsSession(t *testing.T) {
	t.Parallel()
	rootArchitect := mustClaimToken(t, "LEGION-208", claim.RoleArchitect)
	var rt *fake.Runtime
	var sup *supervisor
	var architect claim.Token
	var readmit func()
	rt, sup, architect, _, readmit, _ = readmissionRig(t, func(sup *supervisor, token claim.Token) {
		machine, _ := sup.Machine(token)
		if token == rootArchitect {
			refused := fake.SpawnResult{Err: errors.New("the session table holds no such session")}
			sup.deps.Runtime.(*fake.Runtime).ScriptResume(refused, refused, refused)
			if err := machine.Handle(context.Background(), supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *machine.Claim().Locator, Kind: runtime.Gone,
			}}); err == nil {
				t.Fatal("the missing-session relaunches answered no error")
			}
			return
		}
		if err := machine.Handle(context.Background(), supervise.RequestSuspend{
			Claim: token, Reason: "the tree of LEGION-208 is parked", By: supervise.SuspendedByDaemon,
		}); err != nil {
			t.Fatalf("park %s: %v", token, err)
		}
	})
	architectMachine, _ := sup.Machine(architect)
	if failed := architectMachine.Claim(); failed.State != supervise.StateFailed || failed.SessionFile == "" {
		t.Fatalf("parked architect = %+v, want failed with its session still recorded", failed)
	}
	if err := architectMachine.Handle(context.Background(), supervise.RequestForgetSession{
		Claim: architect, Session: architectMachine.Claim().Session, By: supervise.SuspendedByOperator,
	}); err != nil {
		t.Fatalf("forget the architect session: %v", err)
	}
	if cleared := architectMachine.Claim(); cleared.Session != "" || cleared.SessionFile != "" {
		t.Fatalf("architect after forget = %+v, want no recorded session", cleared)
	}
	before := len(rt.CallsOf("Spawn"))
	resumed := len(resumesOf(rt, architect))

	readmit()

	var fresh []fake.Call
	for _, call := range rt.CallsOf("Spawn")[before:] {
		if call.Spec.Claim == architect {
			fresh = append(fresh, call)
		}
	}
	if len(fresh) != 1 || fresh[0].Spec.ResumeSessionFile != "" {
		t.Fatalf("re-admission spawned the architect %+v, want one fresh spawn carrying no session to resume", fresh)
	}
	if again := len(resumesOf(rt, architect)) - resumed; again != 0 {
		t.Fatalf("re-admission resumed the architect %d times, want none: the session it would resume was forgotten", again)
	}
}

func TestReadmissionWaitsForTheOperatorToResumeTheClaimsItSuspended(t *testing.T) {
	t.Parallel()
	rt, sup, architect, implementer, readmit, tick := readmissionRig(t, func(sup *supervisor, token claim.Token) { operatorSuspend(t, sup, token) })
	readmit()
	for _, token := range []claim.Token{architect, implementer} {
		machine, _ := sup.Machine(token)
		if got := machine.Claim().State; got != supervise.StateSuspended || len(resumesOf(rt, token)) != 0 {
			t.Fatalf("after re-admission %s is %s with %d resumes, want it held suspended for the operator", token, got, len(resumesOf(rt, token)))
		}
	}
	for _, token := range []claim.Token{architect, implementer} {
		machine, _ := sup.Machine(token)
		if err := machine.Handle(context.Background(), supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator}); err != nil {
			t.Fatalf("the operator's resume of %s: %v", token, err)
		}
	}
	tick(2 * time.Minute)
	machine, _ := sup.Machine(implementer)
	if pending := machine.Claim().Pending; pending == nil || pending.Phase != phase.Implementing {
		t.Fatalf("after the operator's resume the implementer holds %+v, want its phase's resume task", pending)
	}
}

func seedWorkflowTree(t *testing.T, dsn, project string, root record.Issue, claims ...supervise.Claim) {
	t.Helper()
	st, err := testpg.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	seedWorkflowTreeIn(t, st, project, root, claims...)
}

func seedWorkflowTreeIn(t *testing.T, st *store.Store, project string, root record.Issue, claims ...supervise.Claim) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, root, root.Phase); err != nil {
			return err
		}
		if !record.KeepsSlot(root) {
			return nil
		}
		taken, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		index := 0
		for _, slot := range taken {
			if slot.Index >= index {
				index = slot.Index + 1
			}
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: index, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatalf("record the tree of %s: %v", root.Key, err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, project, root.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", root.Key, err)
	}
	for _, c := range claims {
		if _, err := st.AdmitClaim(ctx, c); err != nil {
			t.Fatalf("put %s: %v", c.Token, err)
		}
		if c.Pending != nil {
			if err := st.PutDelivery(ctx, c.Token, *c.Pending); err != nil {
				t.Fatalf("put the pending delivery of %s: %v", c.Token, err)
			}
		}
	}
}

func TestABootResumesASuspendedClaimThatOwnsItsIssuesPhase(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	ctx := t.Context()
	root := r.key(1)
	r.seedRoot(r.rootAt(root, phase.Admitted))
	holdSlot(t, r.st.Pool(), root)
	worker, err := claim.NewToken(r.project, root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	sessionFile := filepath.Join(r.cfg.StateDir, "implementer.jsonl")
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: worker, Project: r.project, Tree: root, Issue: root, Role: claim.RoleImplementer, Generation: 1,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon, Session: "ses_implementer", SessionFile: sessionFile,
	}); err != nil {
		t.Fatal(err)
	}
	writePrompt(t, r.cfg, worker)
	hostWorkspace(t, r.cfg.StateDir, liveRepo, root)

	const task, attempt = "build", custodyTestAttempt
	take, err := r.st.ReserveTaskTake(ctx, root, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	key := claim.TaskLaunch{Issue: root, Task: task, Attempt: attempt, Launch: 1}
	saved, err := r.st.ReserveTaskLaunch(ctx, key, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	definition := dispatch.WorkflowTask{ID: task, Role: string(claim.RoleImplementer), Type: "implementation"}
	snapshot := dispatch.WorkflowSnapshot{
		Issue: root, Project: r.cfg.Project, Open: true, Labeled: true, Status: "in_progress", Revision: 6,
		Repository: new(liveRepo),
		Plan:       &dispatch.WorkflowPlan{ID: "selected", Generation: 1, Source: "owner", Tasks: []dispatch.WorkflowTask{definition}},
		Tasks:      []dispatch.WorkflowTaskSlot{{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: attempt, ReadinessRevision: 6, LaunchReady: true}},
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: task, Task: task, Definition: definition,
			TeamRun: take.TeamRun, TeamProject: r.cfg.Project, PlanID: "selected", Current: true}},
	}
	launchPath := "/api/v2/issues/" + root + "/runs/" + attempt + "/launches/1"
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		var body any
		switch {
		case cutoverSnapshot(req, root):
			body = snapshot
		case req.Method == http.MethodPut && req.URL.Path == launchPath:
			var binding report.Binding
			if err := json.NewDecoder(req.Body).Decode(&binding); err != nil || binding.TeamRun != take.TeamRun ||
				binding.BindingID != saved.BindingID || binding.ReadinessRevision != 6 {
				t.Errorf("confirm suspended worker launch = %+v, %v, want its retained task binding", binding, err)
				w.WriteHeader(http.StatusConflict)
				return true
			}
			body = map[string]any{"placement": report.Placement{
				Workspace: "issue", PlaceKey: root, Repository: liveRepo, Revision: "0123456789abcdef0123456789abcdef01234567",
			}}
		default:
			return false
		}
		writeOutsideTaskTestJSON(t, w, body)
		return true
	})

	r.boot()
	resume := testwait.Until(t, "the booted daemon to resume the selected task's suspended claim", func() (fake.Call, bool) {
		if calls := resumesOf(r.rt, worker); len(calls) > 0 {
			return calls[0], true
		}
		return fake.Call{}, false
	})
	if resume.Spec.ResumeSessionFile != sessionFile || resume.Spec.ResumeSessionID != "ses_implementer" {
		t.Fatalf("resumed %+v, want the suspended worker's own session and file", resume.Spec)
	}
	launch, found, err := r.st.LatestTaskLaunch(ctx, root, task, attempt)
	if err != nil || !found || launch.BindingID != saved.BindingID || launch.Claim != worker || launch.ProcessGeneration != resume.Spec.Generation {
		t.Fatalf("boot bound the resumed process to %+v, found %t, %v, want the original task launch and process generation %d",
			launch, found, err, resume.Spec.Generation)
	}
}
