package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The agents of two steps in the identities a start names them by (plan.AgentID): the agent of
// step 1 of task a, which has no key, whose session the claim holds, and the agent of the key b,
// which a later version gives the same name.
const (
	earlierAgent stepplan.AgentID = "step:1:a"
	laterAgent   stepplan.AgentID = "key:b"
)

// agentStartRig is one claim of LEGION-208's implementer whose session, ses-earlier, is the
// session of earlierAgent, and the outbox runner that executes the starts of the claim.
type agentStartRig struct {
	t       *testing.T
	ctx     context.Context
	issue   record.Issue
	token   claim.Token
	machine *supervise.Machine
	rt      *fake.Runtime
	runner  *outbox
}

// newAgentStartRig spawns the claim for earlierAgent, which records that agent as the agent of
// the session the claim begins, and brings it up to ready in ses-earlier; suspended, the claim is
// then suspended by the daemon, as the stop of its task suspends it.
func newAgentStartRig(t *testing.T, suspended bool) *agentStartRig {
	t.Helper()
	return newAgentStartRigOf(t, suspended, earlierAgent)
}

// newAgentStartRigOf is newAgentStartRig with the claim spawned for agent, "" for a claim that
// records no agent, as every claim a release before the record ran does.
func newAgentStartRigOf(t *testing.T, suspended bool, agent stepplan.AgentID) *agentStartRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	// The implementer stands on entry 2, raised on the run of its step (seedEntryRun): a phase
	// worker's entry is its run's.
	seedEntryRun(t, pool, issue.Key, claim.RoleImplementer, record.RunEntry{Entry: 2}, time.Time{})
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	// The delivery judges the phase, run and entry its task was queued for, as the daemon wires it
	// from the record (workflowRuntime.stepStands): a task of a run the issue has left, or of an
	// entry its role has left, is dropped rather than sent and records no agent (supervise's acked).
	// The rig wires the production answer, so the rule it exercises is the one the daemon runs.
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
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
	if suspended {
		if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, Reason: "its claim's next work is another agent's", StepSuspend: true}); err != nil {
			t.Fatalf("suspend the earlier agent: %v", err)
		}
	}
	if got := machine.Claim().SessionAgent; got != agent {
		t.Fatalf("the claim spawned for %q records the agent %q of its session, want %q", agent, got, agent)
	}
	return r
}

// comesUp is the process of the claim's launch registering in session and saying it is ready, as
// the plugin does.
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

// start is the start row id of step 1 of the plan in force, for agent, at generation, as the
// workflow's entry queues it.
func (r *agentStartRig) start(id int64, agent stepplan.AgentID, generation uint64) record.OutboxRow {
	r.t.Helper()
	row := mustOutboxRow(r.t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree, Role: claim.RoleImplementer, Phase: phase.Implementing,
		Entry: 3, Task: "Build the manual.", Generation: generation, Agent: agent}, time.Now())
	row.ID = id
	return row
}

// launches is how many spawns and resumes the runtime has made so far.
func (r *agentStartRig) launches() (spawns, resumes int) {
	return len(r.rt.CallsOf("Spawn")), len(r.rt.CallsOf("Resume"))
}

// putTwoStepPlan writes a production-valid plan of the rig's issue — task p, an implementer step at
// place 1 and a reviewer step at place 2, each with no key (plan.Supported) — so the steps give the
// implementer claim the agent step:1:p and the reviewer step:2:p, the implementer another agent than
// the session the rig records (step:1:a). It replaces the rig's default seed plan, ending its
// runs but keeping their history, then seeds p at the issue's standing and entry 2.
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

// The start of a step whose agent is another than the one whose session its claim records
// (supervise.Claim.SessionAgent) starts the claim in a new session: a suspended claim is resumed
// by rule with that session left behind, so the runtime spawns the new agent rather than resuming
// the other agent's session, and a claim that still runs the other agent's process is suspended
// first and then started the same way. The claim then records the new agent as the agent of its
// session. The control, a start of the agent whose session it holds, resumes that session. The
// fault: a new agent on a held name continues the session of the agent that held it before.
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

// A start row runs again after it acted — a settle or a ready that failed, a crash before the row
// finished — and a run of the row that started a new agent in a new session finds the claim's
// session the new agent's (supervise.Claim.SessionAgent), so it asks nothing of the claim: it does
// not suspend the new agent's process and does not forget its session. The fault, the control: a
// run that read only the row's own ask for a fresh session suspended the new agent and forgot its
// session, so a third session started.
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

// A start for a new agent that finished without acting — here one of a run the issue has left,
// which the generation fence finishes — leaves the claim as it stood: its session is still the
// other agent's, and says so (supervise.Claim.SessionAgent), so the next start of the new agent's
// step starts it in a new session. The fault: the record of whose session the claim holds moved
// at a start that started nothing, so the next start resumed the other agent's session.
func TestAFreshStartThatFinishedWithoutActingLeavesTheNextStartFresh(t *testing.T) {
	t.Parallel()
	r := newAgentStartRig(t, true)
	spawns, resumes := r.launches()

	if err := r.runner.execute(r.ctx, r.start(81, laterAgent, 2)); err != nil {
		t.Fatalf("the start of a run the issue has left = %v, want it finished without acting", err)
	}
	if got := r.machine.Claim(); got.Session != "ses-earlier" || got.SessionAgent != earlierAgent || got.State != supervise.StateSuspended {
		t.Fatalf("after the start that finished without acting the claim is %s in session %q of agent %q, want it suspended in ses-earlier, %s's",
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

// A claim that records no agent — one a release before the record ran, still running its process
// at the upgrade — takes the agent of the first start that reaches it as the agent of its session,
// and the start's task goes to its running process, as the release before had it. A later start
// of another agent then finds the session that first agent's, and starts its own agent in a new
// session, as for any claim whose session is another agent's. The fault: the record was written
// only where a start brought the claim back, so while the claim kept running every agent whose
// start reached it shared its session. The control: the second start of the first agent keeps the
// session.
func TestAClaimThatRecordsNoAgentTakesTheFirstStartsAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		agent stepplan.AgentID
		task  string
		fresh bool
	}{
		{name: "a second start of another agent", agent: laterAgent, task: "Build the index.", fresh: true},
		// The first agent's process still holds the first task, so its second start here carries
		// none, as a re-admission's start of a stored claim does: it reaches the same claim.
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

// A running claim that records no agent takes a start's agent only where the start's work still
// holds the phase, run and entry it was queued for, judged at the send of the task it hands the
// session (supervise's sendPending, stepStands): a later entry of the role that commits between the
// start's fences and that send — written here by a hook at the start's own record of the claim
// (supervise.Machine.StartedBy), which runs after the fences and before the send — leaves the task
// dropped at the send and the claim recording no agent, so a later start does not find another
// agent's session. The fault: the stale start's agent recorded on the claim. The control, with no
// later entry: its task's acknowledgement records its agent, so a start whose work still holds records it. A live
// connection is registered so the Ready claim's task sends.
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

// An Entry-0 resume start of a step's worker — the phase's resume task a ready worker is given, the
// boot's resume of a suspended owner and the silence repair all send at entry 0 — suspends a
// running claim whose session is another agent's and starts the new agent in a session of its own,
// as a phase start that carries an entry does: the suspension is keyed on a start that names a phase
// (Phase != ""), not on one that carries an entry. The fault the behaviour fixes: the entry-0 resume
// suspended nothing, so its resume task was delivered into the earlier agent's running session, not
// the new agent's — for example after a restart where A's session comes back ready while the issue
// stands at B's step.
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

// A start for another agent of a claim in a turn waits: the daemon suspends the running claim,
// which holds the suspension until the turn ends (supervise's suspend rows), and the start waits on
// its row's backoff (wait.ErrWaiting), launching nothing and keeping the earlier agent's session.
// Once the turn ends the claim runs nothing, and the start's next try brings it back for its own
// agent in a new session. The fault, the control: with the wait branch replaced by a plain return,
// the start would finish without waiting, and the claim would keep running the earlier agent's
// process with no new session ever started.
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
	if got := r.machine.Claim(); got.SessionAgent != earlierAgent || got.Session != "ses-earlier" {
		t.Fatalf("while the turn runs the claim is in session %q of agent %q, want ses-earlier, %s's kept", got.Session, got.SessionAgent, earlierAgent)
	}
	if nowSpawns, nowResumes := r.launches(); nowSpawns != spawns || nowResumes != resumes {
		t.Fatalf("the waiting start made %d spawns and %d resumes, want none", nowSpawns-spawns, nowResumes-resumes)
	}

	if err := r.machine.Handle(r.ctx, supervise.StreamTurnEnd{Claim: r.token}); err != nil {
		t.Fatalf("end the turn: %v", err)
	}
	// The held suspension lands as the step preparation's: the claim is suspended for the step's own
	// agent and marked (Claim.StepSuspended), so a no-agent resume would leave it.
	if c := r.machine.Claim(); c.State != supervise.StateSuspended || !c.StepSuspended {
		t.Fatalf("after the turn ended the claim is %+v, want it suspended with StepSuspended set", c)
	}
	if err := r.runner.execute(r.ctx, start); err != nil {
		t.Fatalf("the start's next try = %v, want it to start the new agent in a new session", err)
	}
	got := r.machine.Claim()
	if nowSpawns, nowResumes := r.launches(); nowSpawns-spawns != 1 || nowResumes != resumes {
		t.Fatalf("the start after the turn made %d spawns and %d resumes, want one spawn of a new session", nowSpawns-spawns, nowResumes-resumes)
	}
	if got.SessionAgent != laterAgent || got.Session == "ses-earlier" || got.StepSuspended {
		t.Fatalf("after the turn the claim records session %q of agent %q (step-suspended=%v), want the earlier session left, %s recorded and the mark cleared",
			got.Session, got.SessionAgent, got.StepSuspended, laterAgent)
	}
}

// A start of an issue that left the workflow, reaching a claim stored for the issue before the start
// ran, retires that claim, which no
// start has run against (supervise.Claim.Unstarted), as a tree close retires it
// (retireUnstartedOfLeftIssue), and finishes without acting. It exercises
// store.StandsForUnstartedClaim's read of the issue and its tree root with both rows locked for share.
func TestAStartOfALeftIssueRetiresItsUnstartedClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "done"}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, issue.Key, claim.RoleReviewer)
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleReviewer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the claim: %v", err)
	}
	if !machine.Claim().Unstarted() {
		t.Fatalf("the fresh claim is not unstarted: %+v", machine.Claim())
	}
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, notices: &outboxPublisher{},
		trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Phase: phase.Implementing,
		Entry: 3, Task: "Build the manual.", Generation: 1, Agent: earlierAgent}, time.Now())
	row.ID = 90
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("the start of the issue that left the workflow = %v, want it finished without acting", err)
	}
	if got := machine.Claim(); got.State != supervise.StateRetired {
		t.Fatalf("the unstarted claim of the issue that left the workflow is %s, want retired", got.State)
	}
}

// A start that names no agent does not run a claim the step preparation suspended as the daemon for
// another agent (prepareClaimForStep, Claim.StepSuspended): the claim holds that agent's session and
// waits, suspended, for the start of its step's own agent. A resume or a wake naming none finishes
// without acting and leaves the suspension — a cancelled idle release's resume, which carries its own
// mark (ReleaseResume, the daemon's releaseResume), and the boot's rule resume (RuleResume). The
// control is a claim a linger suspended, which the mark leaves false: a no-agent resume resumes it.
// The fault: without the mark the no-agent resume of the step-suspended claim resumes it, continuing
// the earlier agent's session for work another agent owns.
func TestANoAgentResumeLeavesAStepSuspendedClaimSuspended(t *testing.T) {
	t.Parallel()
	releaseResume := func(t *testing.T, r *agentStartRig) record.OutboxRow {
		resume, err := r.runner.releaseResume(r.issue.Key, r.issue.Tree)(mustClaimToken(t, r.issue.Key, claim.RoleImplementer), claim.RoleImplementer,
			store.IssueRun{Tree: r.issue.Tree, Generation: 1, TreeGeneration: 1}, store.DroppedWake{})
		if err != nil {
			t.Fatalf("build the cancelled release's resume: %v", err)
		}
		return record.OutboxRow{Kind: record.OutboxKind(resume.Kind), Issue: r.issue.Key, Payload: resume.Payload}
	}
	ruleResume := func(t *testing.T, r *agentStartRig) record.OutboxRow {
		return mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree, Role: claim.RoleImplementer,
			Phase: phase.Implementing, ResumeTask: true, RuleResume: true, Task: "Continue. Reason: the boot resumed it.", Generation: 1, Agent: ""}, time.Now())
	}
	for _, tc := range []struct {
		name          string
		stepSuspended bool
		row           func(*testing.T, *agentStartRig) record.OutboxRow
		wantResumed   bool
	}{
		{name: "a cancelled release's resume leaves a step-suspended claim suspended", stepSuspended: true, row: releaseResume},
		{name: "the boot's rule resume leaves a step-suspended claim suspended", stepSuspended: true, row: ruleResume},
		{name: "control: a cancelled release's resume resumes a lingered claim", stepSuspended: false, row: releaseResume, wantResumed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAgentStartRig(t, false)
			reason := "its claim's next work is another agent's"
			if !tc.stepSuspended {
				reason = "the tree lingers"
			}
			if err := r.machine.Handle(r.ctx, supervise.RequestSuspend{Claim: r.token, By: supervise.SuspendedByDaemon,
				Reason: reason, StepSuspend: tc.stepSuspended}); err != nil {
				t.Fatalf("suspend the claim: %v", err)
			}
			if c := r.machine.Claim(); c.State != supervise.StateSuspended || c.StepSuspended != tc.stepSuspended {
				t.Fatalf("the claim is %+v, want it suspended with StepSuspended=%v", c, tc.stepSuspended)
			}
			spawns, resumes := r.launches()
			start := tc.row(t, r)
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
			if c := r.machine.Claim(); !tc.wantResumed && c.State != supervise.StateSuspended {
				t.Fatalf("after the no-agent resume the claim is %s, want it still suspended", c.State)
			}
		})
	}
}

// A start that names no agent does not drop a step suspension held for the claim's turn: while the
// claim is in the other agent's turn the suspension is only held, so the claim reads StepSuspended
// false, and the outbox fence reads the held mark from one snapshot (supervise.Claim.StepSuspends) and
// finishes the start without acting. The held suspension stands, and when the turn ends it lands,
// suspending the claim for its step's own agent rather than handing the resume to the running
// session. The fault: the no-agent start reached StartedBy, which dropped the held suspension, and
// its task was queued onto the other agent's running session.
func TestANoAgentStartDoesNotDropAHeldStepSuspension(t *testing.T) {
	t.Parallel()
	r := newAgentStartRig(t, false)
	if err := r.machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: r.token}); err != nil {
		t.Fatalf("start a turn: %v", err)
	}
	if err := r.machine.Handle(r.ctx, supervise.RequestSuspend{Claim: r.token, By: supervise.SuspendedByDaemon,
		Reason: "its claim's next work is another agent's", StepSuspend: true}); !errors.Is(err, supervise.ErrSuspendHeld) {
		t.Fatalf("the step suspension mid-turn = %v, want it held", err)
	}
	if !r.machine.Claim().StepSuspends() {
		t.Fatalf("the step suspension is not held after it was asked mid-turn")
	}
	spawns, resumes := r.launches()
	// A pause's wake names no agent and carries the wake kind workflow's PauseWakeRow writes
	// (resumeOrWake), so it finishes on the held step suspension too.
	start := mustOutboxRow(t, r.issue.Key, workflow.PauseWakeRow(r.issue, claim.RoleImplementer, 7), time.Now())
	start.ID = 81
	if err := r.runner.execute(r.ctx, start); err != nil {
		t.Fatalf("the no-agent resume = %v, want it finished without acting", err)
	}
	if !r.machine.Claim().StepSuspends() {
		t.Fatalf("the no-agent resume dropped the held step suspension")
	}
	if nowSpawns, nowResumes := r.launches(); nowSpawns != spawns || nowResumes != resumes {
		t.Fatalf("the no-agent resume made %d spawns and %d resumes, want none", nowSpawns-spawns, nowResumes-resumes)
	}
	if err := r.machine.Handle(r.ctx, supervise.StreamTurnEnd{Claim: r.token}); err != nil {
		t.Fatalf("end the turn: %v", err)
	}
	if c := r.machine.Claim(); c.State != supervise.StateSuspended || !c.StepSuspended {
		t.Fatalf("after the turn the claim is %+v, want it suspended for its step's own agent with the mark", c)
	}
}

// A start that names no agent and must act on a claim the step preparation suspended decides on the
// step the issue stands at now (workflow.StandingStepAgent, startOnStepSuspension). The fault: the
// wait read the agent the claim's steps name, which an issue's move does not change, so a start that
// must act held for ever on a mark the issue had moved past.
func TestANoAgentStartThatMustActWaitsOnItsRolesStepAndActsWhenTheIssueHasMovedPast(t *testing.T) {
	t.Parallel()

	t.Run("an owner step waits while the issue stands at its role's step whose agent differs", func(t *testing.T) {
		r := newAgentStartRig(t, true)
		putTwoStepPlan(t, r)
		if c := r.machine.Claim(); c.State != supervise.StateSuspended || !c.StepSuspended {
			t.Fatalf("the claim is %+v, want it step-suspended", c)
		}
		spawns, resumes := r.launches()
		// An owner step names no agent and carries no resume mark; the issue stands at the implementer's
		// step, whose agent (step:1:p) is not the session's (step:1:a). The row — a phase and no agent —
		// is a shape started never writes (it sets Agent from the step), built for this test.
		start := mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree, Role: claim.RoleImplementer,
			Phase: phase.Implementing, Entry: 3, Task: "Build the manual.", Generation: 1, Agent: ""}, time.Now())
		start.ID = 81
		if err := r.runner.execute(r.ctx, start); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the owner step = %v, want it waiting while the issue stands at the implementer's step", err)
		}
		if nowSpawns, nowResumes := r.launches(); nowSpawns != spawns || nowResumes != resumes {
			t.Fatalf("the waiting start made %d spawns and %d resumes, want none", nowSpawns-spawns, nowResumes-resumes)
		}
		if c := r.machine.Claim(); c.State != supervise.StateSuspended || !c.StepSuspended {
			t.Fatalf("after the waiting start the claim is %+v, want it still step-suspended", c)
		}
	})

	// Each case moves the issue off the suspended implementer step — one past it, one to another
	// role's step — so a start that names no agent acts rather than waits, and shares the checks that
	// the start launches the claim and clears the step mark.
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, r *agentStartRig) record.OutboxRow
	}{
		{
			name: "a check look acts once the issue has moved past the step the suspension serves",
			setup: func(t *testing.T, r *agentStartRig) record.OutboxRow {
				putProductionCheck(t, r.runner.pool, r.runner.records, openCheck(r.issue, "a1b2c3d4"))
				// The issue moves past the implementer's step — closed, its tree lingering — with its
				// step_starts and plan_steps left as they are: only where the issue stands has changed, so
				// the agent the steps name is still the suspended step's (step:1:p).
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
				// The issue stands at the reviewer's step (step:2:p of putTwoStepPlan), another role's than
				// the suspended implementer claim's: the step the claim was suspended for is no longer the
				// one the issue stands at, so the implementer's start acts rather than waits. The control is
				// the stepRole == payload.Role test removed, which would wait because the reviewer's step
				// agent step:2:p is not the session's (step:1:a).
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
			if c := r.machine.Claim(); c.State == supervise.StateSuspended || c.StepSuspended {
				t.Fatalf("after acting the claim is %+v, want it brought back with the step mark cleared", c)
			}
		})
	}
}

// A stale workflow start retires unstarted claims of a left issue, except the exact claims
// named by its open retros. The plain tester's retirement shows the exemption is not general.
func TestAStartOfALeftIssueLeavesARetrosUnstartedClaimAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "done"}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	retroToken := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	secondToken := mustClaimToken(t, issue.Key, claim.RolePlanner)
	otherToken := mustClaimToken(t, issue.Key, claim.RoleTester)
	retro, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: retroToken, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the retro claim: %v", err)
	}
	second, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: secondToken, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RolePlanner, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the second retro claim: %v", err)
	}
	other, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: otherToken, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleTester, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the other claim: %v", err)
	}
	for _, machine := range []*supervise.Machine{retro, second, other} {
		if c := machine.Claim(); !c.Unstarted() {
			t.Fatalf("claim %s is %s, want unstarted", c.Token, c.State)
		}
	}
	// Two tasks have open retros on the same run, with different claims.
	started := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, issue.Key, 1, issue.Tree, started.Add(-24*time.Hour), true); err != nil {
			return err
		}
		for _, retro := range []struct {
			task  string
			agent claim.Token
		}{{"a", retroToken}, {"b", secondToken}} {
			key := record.TaskRetroKey{Issue: issue.Key, Generation: 1, Task: retro.task}
			if err := records.MarkTaskRetroStarted(ctx, tx, key, started); err != nil {
				return err
			}
			if err := records.OpenTaskRetro(ctx, tx, key, issue.Tree, started, started.Add(time.Hour), retro.agent, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("open the retro after the close: %v", err)
	}
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, notices: &outboxPublisher{},
		trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	// A workflow start of another role of the left issue runs retireUnstartedOfLeftIssue.
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleReviewer, Phase: phase.Reviewing,
		Entry: 1, Task: "Review.", Generation: 1, Agent: earlierAgent}, time.Now())
	row.ID = 90
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("the reviewer start of the left issue = %v, want it finished without acting", err)
	}
	for _, machine := range []*supervise.Machine{retro, second} {
		if c := machine.Claim(); !c.Unstarted() {
			t.Fatalf("the retro's claim %s is %s, want it left unstarted", c.Token, c.State)
		}
	}
	if c := other.Claim(); c.State != supervise.StateRetired {
		t.Fatalf("the plain unstarted claim is %s, want it retired", c.State)
	}
}

// A move that commits between the outbox's fences and prepareClaimForStep's suspension can leave the
// claim suspended for a step the issue has since left: the suspension is judged on the fences' read
// alone. It is undone without a cut — the start of the issue's new step brings the claim back for
// its own agent, as any start of the agent whose work the claim next does. The fault, the control:
// the guard reads no agent (payload.Agent == "") before it leaves a step-suspended claim suspended, so
// the new step's start, which names its agent, resumes it; without that condition the new step's
// start is refused and the claim is left stuck.
func TestAStaleStepSuspensionIsUndoneByTheNextStepsStart(t *testing.T) {
	t.Parallel()
	r := newAgentStartRig(t, true)
	if c := r.machine.Claim(); c.State != supervise.StateSuspended || !c.StepSuspended {
		t.Fatalf("the rig claim is %+v, want it step-suspended", c)
	}
	// The issue moves to a later entry: the step the suspension was for is left behind.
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
	if c := r.machine.Claim(); c.State == supervise.StateSuspended || c.StepSuspended {
		t.Fatalf("after the new step's start the claim is still suspended or marked: %+v", c)
	}
}
