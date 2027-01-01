package daemon

import (
	"cmp"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestAMessageHeldAtTheMoveToCodexGoesOverEnvoy(t *testing.T) {
	t.Parallel()
	const words = "Keep these exact words."
	message := supervise.RequestDeliver{ID: "held-at-the-move", Task: words, Reason: "the operator supplied this task"}
	assignment := supervise.RequestDeliver{ID: "task-of-the-phase", Task: words, PhaseAssignment: true, Phase: phase.Implementing, Generation: 1, Entry: 7}
	for _, tc := range []struct {
		name   string
		before runtime.Backend
		held   supervise.RequestDeliver
		says   int
		fails  bool
	}{
		{"a claim with no process", "", message, 1, false},
		{"a process of Oh My Pi that ended", runtime.BackendOmp, message, 1, false},
		{"a process of Claude Code that ended", runtime.BackendClaude, message, 1, false},
		{"the phase's own task, which Dispatch has", "", assignment, 0, false},
		{"a store that fails once", "", message, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newIssueRig(t)
			typed, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			command, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
			if err != nil {
				t.Fatal(err)
			}
			st := taskCustodyTestStore(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim = st.HasTaskClaim
			registry, runs, told := taskway.NewRegistry(), newTaskwayRuns(), &storedMessages{}
			runs.serve(taskway.NewAgents(), registry, r.sup.post, st, time.Now, quietLogger())
			runner := &outbox{pool: st.Pool(), records: record.NewStore(), supervisor: r.sup, project: r.project, dispatchProject: "LEGION",
				now: time.Now, log: quietLogger(), notices: &outboxPublisher{}, reportSender: told.send}
			var moved atomic.Bool
			acp := func(claim.Role) bool { return moved.Load() }
			backend := func(claim.Role) runtime.Backend {
				if moved.Load() {
					return runtime.BackendCodex
				}
				return cmp.Or(tc.before, runtime.BackendOmp)
			}
			r.sup.deps.Specs = specs{stateDir: t.TempDir(), project: r.project, prompts: typed, commandPrompts: command, appOwners: noAppOwners,
				agentRole: acp, backendFor: backend, agentRun: runs.ordered,
				repository: func(context.Context, string) (launchRepository, error) {
					return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
				}}
			r.sup.deps.TaskByCommand = func(c supervise.Claim) bool {
				return taskByCommand(c, heldGoesByEnvoy(backend(c.Role)), moved.Load(), runs.ordered(c.Token, c.Generation))
			}
			failing := tc.fails
			r.sup.deps.TellHeld = func(ctx context.Context, c supervise.Claim, d supervise.Delivery, words string) error {
				if failing {
					return errors.New("the store does not answer")
				}
				return runner.tellHeld(ctx, c, d, words)
			}
			life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			token := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
			machine, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: token, Project: r.project, Issue: custodyTestIssue,
				Tree: custodyTestIssue, TreeEpoch: life.Epoch, Role: claim.RoleImplementer, State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			conn := fake.NewConn()
			r.conns.Register(token, conn)
			handle := func(ev supervise.Event) {
				t.Helper()
				if err := machine.Handle(ctx, ev); err != nil {
					t.Fatalf("handle %T: %v", ev, err)
				}
			}
			before := 0
			if tc.before != "" {
				handle(supervise.RequestSpawn{Claim: token})
				r.sayReady(token, machine)
				handle(supervise.RequestEnd{Claim: token})
				before = 1
			}
			held := tc.held
			held.Claim = token
			handle(held)
			moved.Store(true)
			if machine.Claim().Pending == nil {
				t.Fatal("the claim holds no message at the move")
			}

			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			if _, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, token); err != nil {
				t.Fatal(err)
			}
			client := &commandTaskConfirmation{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: r.project, outbox: runner, agentRuns: runs,
				agentProgramRole: acp, heldGoesByEnvoy: func(role claim.Role) bool { return heldGoesByEnvoy(backend(role)) }}
			attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
				Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: "acme/widgets"}}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt}}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			if err := w.runSelectedTask(ctx, client, snapshot, slot, attempt); err != nil {
				t.Fatal(err)
			}
			starts := append(r.rt.CallsOf("Spawn"), r.rt.CallsOf("Resume")...)
			if len(starts) != before+1 || starts[before].Spec.AgentProgram != shimwire.AgentProgramCodex {
				t.Fatalf("the claim with the held message had %d starts, the last with the program %q; want one more, and Codex by the launcher",
					len(starts), starts[len(starts)-1].Spec.AgentProgram)
			}
			registry.Ordered(token, taskway.Run{Generation: machine.Claim().Generation, PodUID: "pod-1"})
			if queued := agentMessages(t, st.Pool()); len(queued) != 0 {
				t.Fatalf("the words are stored in %v before Codex is ready", queued)
			}
			r.sayReady(token, machine)
			testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
			if tc.fails {
				if c := machine.Claim(); c.Pending == nil || c.Pending.ID != tc.held.ID || c.State != supervise.StateReady {
					t.Fatalf("after a store that failed the claim is %s with the held message %+v; want it ready and the message held", c.State, c.Pending)
				}
				failing = false
				handle(supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *machine.Claim().Locator, Kind: runtime.Alive, At: time.Now()}})
				testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
			}
			if c := machine.Claim(); c.Pending != nil || c.GivenEntry != tc.held.Entry {
				t.Fatalf("the ready Codex has the held message %+v and the given entry %d; want none, and the entry %d", c.Pending, c.GivenEntry, tc.held.Entry)
			}
			queued := agentMessages(t, st.Pool())
			if len(queued) != tc.says {
				t.Fatalf("the messages to the agent are %v, want %d", queued, tc.says)
			}
			for _, id := range queued {
				runLeased(t, runner, id)
				oneMessage(t, told.sent, machine.Claim().Session, words)
				wantRowDone(t, st.Pool(), id)
			}
			if got := conn.Prompts(); len(got) != 0 {
				t.Fatalf("the held message was also typed: %+v", got)
			}
			if err := w.runSelectedTask(ctx, client, snapshot, slot, attempt); err != nil {
				t.Fatal(err)
			}
			launches, err := st.TaskProcessLaunches(ctx, token, machine.Claim().Generation)
			if err != nil || len(launches) != 1 || len(client.saved) != 1 {
				t.Fatalf("the task from Dispatch: launches=%+v saved=%d err=%v; want it bound to the process that runs", launches, len(client.saved), err)
			}
			if after := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")); after != before+1 {
				t.Fatalf("the task from Dispatch made start %d, want it in the process that runs", after)
			}
		})
	}
}

func TestAHeldMessageThatGoesOverEnvoyTellsItsNewsOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	runner := &outbox{pool: st.Pool(), records: record.NewStore(), now: time.Now, log: quietLogger()}
	news := []byte(`{"task": "Keep these exact words.", "items": [{"issue": "` + custodyTestIssue + `", "audience": "holder", "step": "spec", "from": null, "to": 5, "generation": 1, "tree_generation": 1}]}`)
	c := supervise.Claim{Token: mustClaimToken(t, custodyTestIssue, claim.RoleImplementer), Issue: custodyTestIssue, Role: claim.RoleImplementer}
	if err := runner.tellHeld(ctx, c, supervise.Delivery{ID: "held-with-news", News: []byte("{")}, "Keep these exact words."); err == nil {
		t.Fatal("a held message whose news nobody can read was stored")
	}
	if err := runner.tellHeld(ctx, c, supervise.Delivery{ID: "held-with-news", News: news}, "Keep these exact words."); err != nil {
		t.Fatal(err)
	}
	if queued := agentMessages(t, st.Pool()); len(queued) != 1 {
		t.Fatalf("the messages to the agent are %v, want one", queued)
	}
	var version int
	if err := st.Pool().QueryRow(ctx, `select (versions ->> 'spec')::int from design_news_told where issue = $1 and audience = 'holder'`,
		custodyTestIssue).Scan(&version); err != nil || version != 5 {
		t.Fatalf("the holder counts as told of version %d of the spec (%v), want 5", version, err)
	}
}

// The claim retires a held message in a transaction after the one that stores it for Envoy. A daemon that ends
// between the two stores it again at its next pass, and the agent must still get it once.
func TestAHeldMessageThatGoesOverEnvoyIsStoredOnceWhenItsRetirementWasLost(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	runner := &outbox{pool: st.Pool(), records: record.NewStore(), now: time.Now, log: quietLogger()}
	implementer := supervise.Claim{Token: mustClaimToken(t, custodyTestIssue, claim.RoleImplementer), Issue: custodyTestIssue, Role: claim.RoleImplementer}
	tester := supervise.Claim{Token: mustClaimToken(t, custodyTestIssue, claim.RoleTester), Issue: custodyTestIssue, Role: claim.RoleTester}
	for i, tc := range []struct {
		claim    supervise.Claim
		delivery string
		want     int
	}{
		{implementer, "held-once", 1},
		{implementer, "held-once", 1},
		{implementer, "held-later", 2},
		{tester, "held-once", 3},
	} {
		if err := runner.tellHeld(ctx, tc.claim, supervise.Delivery{ID: tc.delivery}, "Keep these exact words."); err != nil {
			t.Fatal(err)
		}
		if queued := agentMessages(t, st.Pool()); len(queued) != tc.want {
			t.Fatalf("after pass %d (%s, %s) the messages to the agents are %v, want %d", i+1, tc.claim.Role, tc.delivery, queued, tc.want)
		}
	}
}

func TestAHeldTaskThatDispatchDoesNotHaveGoesOverEnvoy(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	runner := &outbox{pool: st.Pool(), records: record.NewStore(), now: time.Now, log: quietLogger()}
	c := supervise.Claim{Token: mustClaimToken(t, custodyTestIssue, claim.RoleImplementer), Issue: custodyTestIssue, Role: claim.RoleImplementer}
	held := supervise.Delivery{ID: "task-of-the-phase", PhaseAssignment: true, Phase: phase.Implementing}
	if err := runner.tellHeld(t.Context(), c, held, "Keep these exact words."); err != nil {
		t.Fatal(err)
	}
	if queued := agentMessages(t, st.Pool()); len(queued) != 1 {
		t.Fatalf("the messages to the agent are %v, want one: no task of Dispatch says these words", queued)
	}
}

func agentMessages(t *testing.T, pool *store.Pool) []int64 {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select id from outbox where kind = $1 order by id", record.OutboxKindAgentMessage)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}
