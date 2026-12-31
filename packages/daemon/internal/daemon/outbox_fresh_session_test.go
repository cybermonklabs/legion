package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const (
	earlierAgent stepplan.AgentID = "step:1:a"
	laterAgent   stepplan.AgentID = "key:b"
)

type agentStartRig struct {
	t       *testing.T
	ctx     context.Context
	issue   record.Issue
	token   claim.Token
	machine *supervise.Machine
	rt      *fake.Runtime
	runner  *outbox
}

func newAgentStartRig(t *testing.T, ended bool) *agentStartRig {
	t.Helper()
	return newAgentStartRigOf(t, ended, earlierAgent)
}

func newAgentStartRigOf(t *testing.T, ended bool, agent stepplan.AgentID) *agentStartRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	seedEntryRun(t, pool, issue.Key, claim.RoleImplementer, record.RunEntry{Entry: 2}, time.Time{})
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatalf("create the claim: %v", err)
	}
	r := &agentStartRig{t: t, ctx: ctx, issue: issue, token: token, machine: machine, rt: rt,
		runner: &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, notices: &outboxPublisher{},
			trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
			acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			}},
			owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		}}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token, Exempt: true, Start: supervise.StartWork{Agent: agent}}); err != nil {
		t.Fatalf("spawn the earlier agent: %v", err)
	}
	r.comesUp("ses-earlier")
	if ended {
		if err := machine.Handle(ctx, supervise.RequestEnd{Claim: token, Reason: "its claim's next work is another agent's"}); err != nil {
			t.Fatalf("end the earlier agent's session: %v", err)
		}
	}
	if got := machine.Claim().SessionAgent; got != agent {
		t.Fatalf("the claim spawned for %q records the agent %q of its session, want %q", agent, got, agent)
	}
	return r
}

func (r *agentStartRig) comesUp(session string) {
	r.t.Helper()
	launch := r.machine.Claim().Generation
	if err := r.machine.Handle(r.ctx, supervise.RequestRegister{Claim: r.token, Generation: launch, Session: session, SessionFile: "/tmp/" + session + ".jsonl"}); err != nil {
		r.t.Fatalf("register %s: %v", session, err)
	}
	if err := r.machine.Handle(r.ctx, supervise.RequestReady{Claim: r.token, Generation: launch, Session: session}); err != nil {
		r.t.Fatalf("ready %s: %v", session, err)
	}
}

func (r *agentStartRig) start(id int64, agent stepplan.AgentID, generation uint64) record.OutboxRow {
	r.t.Helper()
	row := mustOutboxRow(r.t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree, Role: claim.RoleImplementer, Phase: phase.Implementing,
		Entry: 3, Task: "Build the manual.", Generation: generation, Agent: agent}, time.Now())
	row.ID = id
	return row
}

func (r *agentStartRig) launches() (spawns, resumes int) {
	return len(r.rt.CallsOf("Spawn")), len(r.rt.CallsOf("Resume"))
}

func putTwoStepPlan(t *testing.T, r *agentStartRig) {
	t.Helper()
	steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
		{Issue: r.issue.Key, Generation: 1, Task: "p", Position: 1, Role: "implementer", Type: stepplan.TypeImplementation},
		{Issue: r.issue.Key, Generation: 1, Task: "p", Position: 2, Role: "reviewer", Type: stepplan.TypeReview},
	})
	v := record.PlanVersion{Issue: r.issue.Key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
		Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, r.issue.Key, claim.RoleArchitect), GivenAt: time.Now()}
	task := record.PlanTask{Issue: r.issue.Key, Generation: 1, Task: "p", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
	if err := store.Transact(r.ctx, r.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		runs, err := r.runner.records.OpenRuns(ctx, tx, []string{r.issue.Key})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if _, _, err := r.runner.records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := r.runner.records.DeletePlan(ctx, tx, r.issue.Key, r.issue.Generation); err != nil {
			return err
		}
		if err := r.runner.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		_, err = seedIssueAt(ctx, tx, r.runner.records, r.issue, r.issue.Phase)
		return err
	}); err != nil {
		t.Fatalf("write the two-step plan: %v", err)
	}
	seedEntryRun(t, r.runner.pool, r.issue.Key, claim.RoleImplementer, record.RunEntry{Entry: 2}, time.Time{})
}

func TestAStartForAnotherAgentStartsTheClaimInANewSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		agent     stepplan.AgentID
		suspended bool
		fresh     bool
	}{
		{name: "a suspended claim", agent: laterAgent, suspended: true, fresh: true},
		{name: "a claim that runs the other agent's process", agent: laterAgent, fresh: true},
		{name: "control: a start of the agent whose session the claim holds", agent: earlierAgent, suspended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAgentStartRig(t, tc.suspended)
			spawns, resumes := r.launches()

			if err := r.runner.execute(r.ctx, r.start(81, tc.agent, 1)); err != nil {
				t.Fatalf("the start = %v, want it to start the claim", err)
			}
			nowSpawns, nowResumes := r.launches()
			spawned, resumed := nowSpawns-spawns, nowResumes-resumes
			if got := r.machine.Claim().SessionAgent; got != tc.agent {
				t.Errorf("the claim records the agent %q of its session after the start for %s, want %s", got, tc.agent, tc.agent)
			}
			if !tc.fresh {
				if resumed != 1 || spawned != 0 {
					t.Fatalf("the start asked %d spawns and %d resumes, want the recorded session resumed once", spawned, resumed)
				}
				return
			}
			if spawned != 1 || resumed != 0 {
				t.Errorf("the start asked %d spawns and %d resumes, want one spawn of a new session", spawned, resumed)
			}
			if got := r.machine.Claim().Session; got == "ses-earlier" {
				t.Errorf("the claim still records the session %s, want the earlier agent's session forgotten", got)
			}
		})
	}
}

func TestAStartRunAgainAfterItsFreshLaunchKeepsTheNewSession(t *testing.T) {
	t.Parallel()
	r := newAgentStartRig(t, true)
	start := r.start(81, laterAgent, 1)
	if err := r.runner.execute(r.ctx, start); err != nil {
		t.Fatalf("the start = %v, want it to start the claim in a new session", err)
	}
	r.comesUp("ses-later")
	spawns, resumes := r.launches()

	if err := r.runner.execute(r.ctx, start); err != nil {
		t.Fatalf("the start run again = %v, want it to finish with the claim as it stands", err)
	}

	got := r.machine.Claim()
	if got.State != supervise.StateReady || got.Session != "ses-later" || got.SessionAgent != laterAgent {
		t.Fatalf("after the row ran again the claim is %s in session %q of agent %q, want it ready in ses-later, %s's",
			got.State, got.Session, got.SessionAgent, laterAgent)
	}
	if nowSpawns, nowResumes := r.launches(); nowSpawns != spawns || nowResumes != resumes {
		t.Fatalf("the row run again made %d spawns and %d resumes, want none", nowSpawns-spawns, nowResumes-resumes)
	}
}

func TestAFreshStartThatFinishedWithoutActingLeavesTheNextStartFresh(t *testing.T) {
	t.Parallel()
	r := newAgentStartRig(t, true)
	spawns, resumes := r.launches()

	if err := r.runner.execute(r.ctx, r.start(81, laterAgent, 2)); err != nil {
		t.Fatalf("the start of a run the issue has left = %v, want it finished without acting", err)
	}
	if got := r.machine.Claim(); got.Session != "ses-earlier" || got.SessionAgent != earlierAgent || got.State != supervise.StateQueued {
		t.Fatalf("after the start that finished without acting the claim is %s in session %q of agent %q, want it queued in ses-earlier, %s's",
			got.State, got.Session, got.SessionAgent, earlierAgent)
	}
	if nowSpawns, nowResumes := r.launches(); nowSpawns != spawns || nowResumes != resumes {
		t.Fatalf("the start that finished without acting made %d spawns and %d resumes, want none", nowSpawns-spawns, nowResumes-resumes)
	}

	if err := r.runner.execute(r.ctx, r.start(82, laterAgent, 1)); err != nil {
		t.Fatalf("the next start = %v, want it to start the claim", err)
	}
	if nowSpawns, nowResumes := r.launches(); nowSpawns-spawns != 1 || nowResumes != resumes {
		t.Fatalf("the next start of the new agent made %d spawns and %d resumes, want one spawn of a new session", nowSpawns-spawns, nowResumes-resumes)
	}
	if got := r.machine.Claim(); got.Session == "ses-earlier" || got.SessionAgent != laterAgent {
		t.Fatalf("after the next start the claim records session %q of agent %q, want the earlier session left and %s recorded", got.Session, got.SessionAgent, laterAgent)
	}
}

func TestAClaimThatRecordsNoAgentTakesTheFirstStartsAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		agent stepplan.AgentID
		task  string
		fresh bool
	}{
		{name: "a second start of another agent", agent: laterAgent, task: "Build the index.", fresh: true},
		{name: "control: a second start of the first agent", agent: earlierAgent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAgentStartRigOf(t, false, "")
			r.runner.supervisor.deps.Conns.(*fake.Conns).Register(r.token, fake.NewConn())
			spawns, resumes := r.launches()

			if err := r.runner.execute(r.ctx, r.start(81, earlierAgent, 1)); err != nil {
				t.Fatalf("the first start = %v, want its task given to the running claim", err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
			if got := r.machine.Claim(); got.SessionAgent != earlierAgent || got.Session != "ses-earlier" {
				t.Fatalf("after the first start the claim records session %q of agent %q, want ses-earlier, %s's", got.Session, got.SessionAgent, earlierAgent)
			}
			if nowSpawns, nowResumes := r.launches(); nowSpawns != spawns || nowResumes != resumes {
				t.Fatalf("the first start made %d spawns and %d resumes, want its task given to the running process", nowSpawns-spawns, nowResumes-resumes)
			}

			second := mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree, Role: claim.RoleImplementer,
				Phase: phase.Implementing, Entry: 4, Task: tc.task, Generation: 1, Agent: tc.agent}, time.Now())
			second.ID = 82
			if err := r.runner.execute(r.ctx, second); err != nil {
				t.Fatalf("the second start = %v, want it to start the claim", err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
			nowSpawns, nowResumes := r.launches()
			got := r.machine.Claim()
			if tc.fresh {
				if nowSpawns-spawns != 1 || nowResumes != resumes || got.Session == "ses-earlier" || got.SessionAgent != tc.agent {
					t.Fatalf("the start of %s made %d spawns and %d resumes, the claim in session %q of agent %q; want one spawn of a new session, %s's",
						tc.agent, nowSpawns-spawns, nowResumes-resumes, got.Session, got.SessionAgent, tc.agent)
				}
				return
			}
			if nowSpawns != spawns || got.Session != "ses-earlier" || got.SessionAgent != earlierAgent {
				t.Fatalf("the second start of %s made %d spawns, the claim in session %q of agent %q; want the session ses-earlier kept",
					tc.agent, nowSpawns-spawns, got.Session, got.SessionAgent)
			}
		})
	}
}

func TestAStaleStartRecordsNoAgentOnARunningClaimThatRecordsNone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		moves bool
	}{
		{name: "a later entry commits before the task is queued", moves: true},
		{name: "control: no later entry commits", moves: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAgentStartRigOf(t, false, "")
			r.runner.supervisor.deps.Conns.(*fake.Conns).Register(r.token, fake.NewConn())
			claims := r.runner.supervisor.deps.Store.(*outboxClaimStore)
			var later sync.Once
			claims.afterPut(func(c supervise.Claim) {
				if !tc.moves || c.LastStartRow != 81 {
					return
				}
				later.Do(func() {
					seedEntryRun(t, r.runner.pool, r.issue.Key, claim.RoleImplementer, record.RunEntry{Entry: 4}, time.Time{})
				})
			})
			spawns, resumes := r.launches()

			if err := r.runner.execute(r.ctx, r.start(81, laterAgent, 1)); err != nil {
				t.Fatalf("the start = %v, want it finished or its task given to the running claim", err)
			}
			claims.afterPut(nil)
			testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
			got := r.machine.Claim()
			if nowSpawns, nowResumes := r.launches(); nowSpawns != spawns || nowResumes != resumes || got.Session != "ses-earlier" {
				t.Fatalf("the start made %d spawns and %d resumes, the claim in session %q; want the running process kept in ses-earlier",
					nowSpawns-spawns, nowResumes-resumes, got.Session)
			}
			if !tc.moves {
				if got.SessionAgent != laterAgent {
					t.Fatalf("the start whose work holds left the claim recording the agent %q, want %s", got.SessionAgent, laterAgent)
				}
				return
			}
			if got.SessionAgent != "" {
				t.Fatalf("the start whose run a later one left recorded the agent %q of the claim's session, want none", got.SessionAgent)
			}
		})
	}
}

func TestAnEntryZeroResumeForAnotherAgentStartsTheClaimInANewSession(t *testing.T) {
	t.Parallel()
	r := newAgentStartRig(t, false)
	spawns, resumes := r.launches()
	start := mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree, Role: claim.RoleImplementer,
		Phase: phase.Implementing, Entry: 0, ResumeTask: true, Task: "Continue. Reason: the pod came back.", Generation: 1, Agent: laterAgent}, time.Now())
	start.ID = 81
	if err := r.runner.execute(r.ctx, start); err != nil {
		t.Fatalf("the entry-0 resume = %v, want it to suspend the running claim and start the new agent", err)
	}
	got := r.machine.Claim()
	if nowSpawns, nowResumes := r.launches(); nowSpawns-spawns != 1 || nowResumes != resumes {
		t.Fatalf("the entry-0 resume made %d spawns and %d resumes, want one spawn of a new session for %s", nowSpawns-spawns, nowResumes-resumes, laterAgent)
	}
	if got.SessionAgent != laterAgent || got.Session == "ses-earlier" {
		t.Fatalf("after the entry-0 resume the claim records session %q of agent %q, want the earlier session left and %s recorded", got.Session, got.SessionAgent, laterAgent)
	}
}

func TestAStartForAnotherAgentWaitsForTheRunningClaimsTurnToEnd(t *testing.T) {
	t.Parallel()
	r := newAgentStartRig(t, false)
	if err := r.machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: r.token}); err != nil {
		t.Fatalf("start a turn: %v", err)
	}
	if got := r.machine.Claim().State; got != supervise.StateWorking {
		t.Fatalf("the claim is %s, want it working in a turn", got)
	}
	spawns, resumes := r.launches()
	start := r.start(81, laterAgent, 1)

	if err := r.runner.execute(r.ctx, start); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the start of another agent on a claim in a turn = %v, want it waiting for the turn to end", err)
	}
	if got := r.machine.Claim(); got.State != supervise.StateWorking || got.SessionAgent != earlierAgent || got.Session != "ses-earlier" {
		t.Fatalf("while the start waits the claim is %s in session %q of agent %q, want ses-earlier, %s's still working",
			got.State, got.Session, got.SessionAgent, earlierAgent)
	}
	if nowSpawns, nowResumes := r.launches(); nowSpawns != spawns || nowResumes != resumes {
		t.Fatalf("the waiting start made %d spawns and %d resumes, want none", nowSpawns-spawns, nowResumes-resumes)
	}

	if err := r.machine.Handle(r.ctx, supervise.StreamTurnEnd{Claim: r.token}); err != nil {
		t.Fatalf("end the turn: %v", err)
	}
	if c := r.machine.Claim(); c.State == supervise.StateWorking || c.Session != "ses-earlier" {
		t.Fatalf("after the turn ended the claim is %+v, want its turn over and the earlier session kept", c)
	}
	if err := r.runner.execute(r.ctx, start); err != nil {
		t.Fatalf("the start's next try = %v, want it to start the new agent in a new session", err)
	}
	got := r.machine.Claim()
	if nowSpawns, nowResumes := r.launches(); nowSpawns-spawns != 1 || nowResumes != resumes {
		t.Fatalf("the start after the turn made %d spawns and %d resumes, want one spawn of a new session", nowSpawns-spawns, nowResumes-resumes)
	}
	if got.SessionAgent != laterAgent || got.Session == "ses-earlier" {
		t.Fatalf("after the turn the claim records session %q of agent %q, want the earlier session left and %s recorded",
			got.Session, got.SessionAgent, laterAgent)
	}
}

func TestAQueuedClaimOfALeftIssueStartsOnlyOnceItsIssueIsBack(t *testing.T) {
	t.Parallel()
	r := newAgentStartRig(t, true)
	st, ok := r.runner.trees.(*store.Store)
	if !ok {
		t.Fatalf("the rig's tree store is %T, want *store.Store", r.runner.trees)
	}
	if _, err := st.PutClaim(r.ctx, r.machine.Claim()); err != nil {
		t.Fatalf("write the claim's row: %v", err)
	}
	over := func() bool {
		t.Helper()
		var over bool
		if err := r.runner.pool.QueryRow(r.ctx, `select over from claims where token = $1`, string(r.token)).Scan(&over); err != nil {
			t.Fatalf("read the claim's over mark: %v", err)
		}
		return over
	}
	spawns, resumes := r.launches()
	left := r.issue
	left.Status = "done"
	putOutboxIssue(t, r.runner.pool, r.runner.records, left)
	if !over() {
		t.Fatal("the queued claim of the done issue is not over, want it out of the live reads")
	}
	if err := r.runner.execute(r.ctx, r.start(81, earlierAgent, 1)); err != nil {
		t.Fatalf("the start of the done issue = %v, want it finished without acting", err)
	}
	if nowSpawns, nowResumes := r.launches(); nowSpawns != spawns || nowResumes != resumes {
		t.Fatalf("the start of the done issue made %d spawns and %d resumes, want none", nowSpawns-spawns, nowResumes-resumes)
	}
	if c := r.machine.Claim(); c.State != supervise.StateQueued || c.Session != "ses-earlier" {
		t.Fatalf("after the start of the done issue the claim is %s in session %q, want queued with ses-earlier kept", c.State, c.Session)
	}

	putOutboxIssue(t, r.runner.pool, r.runner.records, r.issue)
	if over() {
		t.Fatal("the claim of the issue back in the workflow is still over, want it live again")
	}
	if err := r.runner.execute(r.ctx, r.start(82, earlierAgent, 1)); err != nil {
		t.Fatalf("the start of the issue back in the workflow = %v, want it to resume the claim", err)
	}
	if nowSpawns, nowResumes := r.launches(); nowSpawns != spawns || nowResumes != resumes+1 {
		t.Fatalf("the start of the issue back in the workflow made %d spawns and %d resumes, want its session resumed once",
			nowSpawns-spawns, nowResumes-resumes)
	}
}

func TestANoAgentResumeLeavesAClaimOnAnotherAgentsSessionQueued(t *testing.T) {
	t.Parallel()
	standing := stepplan.AgentOf(stepplan.DefaultTask, 2, stepplan.Step{}).ID()
	for _, tc := range []struct {
		name            string
		agent           stepplan.AgentID
		otherAgentsStep bool
		wantResumed     bool
	}{
		{name: "the boot's rule resume leaves a claim on another agent's session queued", agent: earlierAgent, otherAgentsStep: true},
		{name: "control: the boot's rule resume resumes a claim on its standing step's own agent's session", agent: standing, wantResumed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAgentStartRigOf(t, true, tc.agent)
			if tc.otherAgentsStep {
				putTwoStepPlan(t, r)
			}
			if c := r.machine.Claim(); c.State != supervise.StateQueued {
				t.Fatalf("the claim is %+v, want it queued", c)
			}
			spawns, resumes := r.launches()
			start := mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree, Role: claim.RoleImplementer,
				Phase: phase.Implementing, ResumeTask: true, RuleResume: true, Task: "Continue. Reason: the boot resumed it.", Generation: 1, Agent: ""}, time.Now())
			start.ID = 81
			if err := r.runner.execute(r.ctx, start); err != nil {
				t.Fatalf("the no-agent resume = %v, want it to finish without error", err)
			}
			nowSpawns, nowResumes := r.launches()
			resumed := nowResumes != resumes || nowSpawns != spawns
			if resumed != tc.wantResumed {
				t.Fatalf("the no-agent resume resumed=%v (spawns +%d, resumes +%d), want resumed=%v",
					resumed, nowSpawns-spawns, nowResumes-resumes, tc.wantResumed)
			}
			if c := r.machine.Claim(); !tc.wantResumed && c.State != supervise.StateQueued {
				t.Fatalf("after the no-agent resume the claim is %s, want it still queued", c.State)
			}
		})
	}
}

func TestANoAgentStartThatMustActWaitsOnItsRolesStepAndActsWhenTheIssueHasMovedPast(t *testing.T) {
	t.Parallel()

	t.Run("an owner step waits while the issue stands at its role's step whose agent differs", func(t *testing.T) {
		r := newAgentStartRig(t, true)
		putTwoStepPlan(t, r)
		if c := r.machine.Claim(); c.State != supervise.StateQueued {
			t.Fatalf("the claim is %+v, want it queued", c)
		}
		spawns, resumes := r.launches()
		start := mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree, Role: claim.RoleImplementer,
			Phase: phase.Implementing, Entry: 3, Task: "Build the manual.", Generation: 1, Agent: ""}, time.Now())
		start.ID = 81
		if err := r.runner.execute(r.ctx, start); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the owner step = %v, want it waiting while the issue stands at the implementer's step", err)
		}
		if nowSpawns, nowResumes := r.launches(); nowSpawns != spawns || nowResumes != resumes {
			t.Fatalf("the waiting start made %d spawns and %d resumes, want none", nowSpawns-spawns, nowResumes-resumes)
		}
		if c := r.machine.Claim(); c.State != supervise.StateQueued {
			t.Fatalf("after the waiting start the claim is %+v, want it still queued", c)
		}
	})

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, r *agentStartRig) record.OutboxRow
	}{
		{
			name: "a check look acts once the issue has moved past the step the end served",
			setup: func(t *testing.T, r *agentStartRig) record.OutboxRow {
				putProductionCheck(t, r.runner.pool, r.runner.records, openCheck(r.issue, "a1b2c3d4"))
				moved := r.issue
				until := time.Now().Add(time.Hour)
				moved.Phase, moved.Status, moved.LingerUntil = phase.Done, "done", &until
				putOutboxIssue(t, r.runner.pool, r.runner.records, moved)
				look := mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree, Role: claim.RoleImplementer,
					Generation: 1, CheckLook: 1, LookID: checkLookID, Task: "Production check of " + r.issue.Key}, time.Now())
				look.ID = 81
				return look
			},
		},
		{
			name: "an implementer start acts while the issue stands at another role's step",
			setup: func(t *testing.T, r *agentStartRig) record.OutboxRow {
				moved := r.issue
				moved.Phase = phase.Reviewing
				putOutboxIssue(t, r.runner.pool, r.runner.records, moved)
				start := mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree, Role: claim.RoleImplementer,
					Generation: 1, Task: "Build the manual.", Agent: ""}, time.Now())
				start.ID = 81
				return start
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAgentStartRig(t, true)
			putTwoStepPlan(t, r)
			row := tc.setup(t, r)
			spawns, resumes := r.launches()
			if err := r.runner.execute(r.ctx, row); err != nil {
				t.Fatalf("the start on the moved issue = %v, want it to act and bring the claim back", err)
			}
			if nowSpawns, nowResumes := r.launches(); nowSpawns+nowResumes <= spawns+resumes {
				t.Fatalf("the start made %d spawns and %d resumes, want it to launch the claim", nowSpawns-spawns, nowResumes-resumes)
			}
			if c := r.machine.Claim(); c.State == supervise.StateQueued {
				t.Fatalf("after acting the claim is %+v, want it brought back", c)
			}
		})
	}
}

func TestAStartOfALeftIssueLeavesBothRetrosUnstartedClaimsAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "done"}
	putOutboxIssue(t, pool, records, issue)
	st := outboxTreeStore(t, pool, issue.Tree)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	retroToken := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	plainToken := mustClaimToken(t, issue.Key, claim.RoleTester)
	const siblingToken claim.Token = "legion-legion-legion-208-implementer-2"
	for _, role := range []struct {
		token claim.Token
		role  claim.Role
	}{
		{retroToken, claim.RoleImplementer},
		{siblingToken, claim.RoleImplementer},
		{plainToken, claim.RoleTester},
	} {
		c := supervise.Claim{Token: role.token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: role.role, State: supervise.StateQueued}
		machine, _, err := createPinnedForTest(t, sup, ctx, c)
		if err != nil {
			t.Fatalf("create the unstarted claim %s: %v", role.token, err)
		}
		if !machine.Claim().Unstarted() {
			t.Fatalf("claim %s = %+v, want unstarted", role.token, machine.Claim())
		}
		if _, err := st.PutClaim(ctx, machine.Claim()); err != nil {
			t.Fatalf("store claim %s: %v", role.token, err)
		}
	}
	started := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, issue.Key, 1, issue.Tree, started.Add(-24*time.Hour), true); err != nil {
			return err
		}
		if err := records.MarkRetroStarted(ctx, tx, issue.Key, 1, started); err != nil {
			return err
		}
		if err := records.OpenRetroAfterClose(ctx, tx, issue.Key, 1, issue.Tree, started, retroToken, 0); err != nil {
			return err
		}
		return records.OpenTaskRetro(ctx, tx, record.TaskRetroKey{Issue: issue.Key, Generation: 1, Task: "b"}, issue.Tree,
			started, started.Add(time.Minute), siblingToken, 1)
	}); err != nil {
		t.Fatalf("open the retros after the close: %v", err)
	}
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, notices: &outboxPublisher{},
		trees: st, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing,
		corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleReviewer, Phase: phase.Reviewing,
		Entry: 1, Task: "Review.", Generation: 1, Agent: earlierAgent}, time.Now())
	row.ID = 90
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("the reviewer start of the left issue = %v, want it finished without acting", err)
	}
	if spawns, resumes := rt.CallsOf("Spawn"), rt.CallsOf("Resume"); len(spawns) != 0 || len(resumes) != 0 {
		t.Fatalf("the stale start made %d spawns and %d resumes, want none", len(spawns), len(resumes))
	}
	for _, token := range []claim.Token{retroToken, siblingToken, plainToken} {
		c, found, err := st.ClaimOfProject(ctx, "legion", token)
		if err != nil || !found || c.State != supervise.StateQueued || !c.Over || !c.Unstarted() {
			t.Fatalf("claim %s = %+v (found %t, %v), want unstarted, queued and over", token, c, found, err)
		}
	}
	for _, tc := range []struct {
		token claim.Token
		task  string
		want  bool
	}{
		{retroToken, "", true},
		{siblingToken, "b", true},
		{retroToken, "b", false},
		{plainToken, "", false},
	} {
		held, err := runner.retroHolds(ctx, row, record.SuperviseRequest{RetroRun: 1, PlanTask: tc.task}, issue, tc.token)
		if err != nil || held != tc.want {
			t.Fatalf("retro start for %s on task %q is authorized = %t, %v, want %t", tc.token, tc.task, held, err, tc.want)
		}
	}
}

func TestAStaleStepEndIsUndoneByTheNextStepsStart(t *testing.T) {
	t.Parallel()
	r := newAgentStartRig(t, true)
	if c := r.machine.Claim(); c.State != supervise.StateQueued {
		t.Fatalf("the rig claim is %+v, want it queued", c)
	}
	seedEntryRun(t, r.runner.pool, r.issue.Key, claim.RoleImplementer, record.RunEntry{Entry: 4}, time.Time{})
	spawns, resumes := r.launches()
	start := mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree, Role: claim.RoleImplementer,
		Phase: phase.Implementing, Entry: 4, Task: "Build the manual.", Generation: 1, Agent: laterAgent}, time.Now())
	start.ID = 81
	if err := r.runner.execute(r.ctx, start); err != nil {
		t.Fatalf("the new step's start = %v, want it to bring the claim back", err)
	}
	if nowSpawns, nowResumes := r.launches(); nowSpawns == spawns && nowResumes == resumes {
		t.Fatalf("the new step's start brought the claim back with no spawn or resume; want it resumed or spawned")
	}
	if c := r.machine.Claim(); c.State == supervise.StateQueued {
		t.Fatalf("after the new step's start the claim is still queued: %+v", c)
	}
}
