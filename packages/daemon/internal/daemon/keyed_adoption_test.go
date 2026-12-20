package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// keyedIssue is the issue keyedRig's plan is of, the one issueRig holds its claims on.
const keyedIssue = "LEGION-209"

// keyedTasks are the tasks of the plan seedKeyedPlan gives keyedIssue: the implementer role works
// each under a keyed agent of its own, and each task has a branch of its own (record's
// AssignTaskBranch), so a working copy of its own beside the issue's (workspace.TaskDir).
var keyedTasks = []struct{ task, agent string }{
	{task: "rocq", agent: "implementer"},
	{task: "guards", agent: "implementer-2"},
	{task: "lean", agent: "implementer-3"},
}

// keyedAgent is one keyed agent of keyedRig: its claim, its machine, its connection, and its task's
// branch, read back from its run.
type keyedAgent struct {
	task   string
	token  claim.Token
	m      *supervise.Machine
	conn   *fake.Conn
	branch string
}

// keyedRig is a supervisor of keyedIssue, whose plan has three tasks, each implemented by a keyed
// agent of the implementer role on the task's own branch, and a tester, which ran rocq's testing
// step earlier in the run. The record of the plan and its runs is a real store's, and the supervisor
// reads it as the daemon does (workflowRuntime.claimCopies, workflowRuntime.worksCurrentRun).
type keyedRig struct {
	*issueRig
	pool       *store.Pool
	records    record.Store
	claims     *outboxClaimStore
	clock      *heldClock
	reports    *launchReports
	agents     map[string]*keyedAgent
	tester     claim.Token
	testing    *supervise.Machine
	testerConn *fake.Conn
	next       int
}

func newKeyedRig(t *testing.T) *keyedRig {
	t.Helper()
	r := &keyedRig{issueRig: newIssueRig(t), pool: isolatedOutboxPool(t), records: record.NewStore(),
		claims: &outboxClaimStore{}, clock: &heldClock{at: backgroundStart}, reports: &launchReports{},
		agents: map[string]*keyedAgent{}, testerConn: fake.NewConn(), next: 1}
	reader := &workflowRuntime{pool: r.pool, records: r.records}
	// A machine takes its Deps when it is made, so they are set before any claim is.
	r.sup.deps.Store, r.sup.deps.Clock, r.sup.deps.ClaimActivity = r.claims, r.clock, r.reports.read
	r.sup.deps.IssueBackgroundWork = r.sup.claimBackgroundWork
	r.sup.worksCurrentRun, r.sup.claimCopies = reader.worksCurrentRun, reader.claimCopies
	tester, err := claim.NewToken(r.project, keyedIssue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	workers := map[string]claim.Token{}
	for _, k := range keyedTasks {
		token, err := claim.AgentToken(r.project, keyedIssue, claim.Agent(k.agent))
		if err != nil {
			t.Fatal(err)
		}
		workers[k.task] = token
	}
	branches := seedKeyedPlan(t, r.pool, r.records, workers, tester)
	for _, k := range keyedTasks {
		a := &keyedAgent{task: k.task, token: workers[k.task], conn: fake.NewConn(), branch: branches[workers[k.task]]}
		a.m = r.readyAs(a.token, claim.RoleImplementer, a.conn)
		r.agents[k.task] = a
	}
	r.tester = tester
	r.testing = r.readyAs(tester, claim.RoleTester, r.testerConn)
	return r
}

// seedKeyedPlan seeds keyedIssue standing at implementing of run 1, with the three tasks of
// keyedTasks each running at its implementation step on the claim workers names for it, and the
// tester's earlier run of rocq's testing step, ended: rocq came back to implementing from testing.
// It answers the branch of each worker's run, as the store gave its task one.
func seedKeyedPlan(t *testing.T, pool *store.Pool, records record.Store, workers map[string]claim.Token, tester claim.Token) map[claim.Token]string {
	t.Helper()
	putOutboxIssue(t, pool, records, record.Issue{
		Key: keyedIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION",
		Title: "three keyed agents of one role", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "00000",
	})
	branches := map[claim.Token]string{}
	at := backgroundStart.Add(-time.Hour)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: keyedIssue, Generation: 1, Version: 1, ArtifactID: "plan-keyed-agents",
			Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: at}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, k := range keyedTasks {
			tasks = append(tasks, record.PlanTask{Issue: keyedIssue, Generation: 1, Task: k.task, PlanVersion: 1,
				BlockText: "Prove " + k.task + ".", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
			steps = append(steps,
				record.PlanStep{Issue: keyedIssue, Generation: 1, Task: k.task, Position: 1, Role: "implementer", Type: "implementation", Agent: claim.Agent(k.agent)},
				record.PlanStep{Issue: keyedIssue, Generation: 1, Task: k.task, Position: 2, Role: "tester", Type: "testing", Agent: "tester"})
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps, nil, workers); err != nil {
			return err
		}
		tested, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, keyedIssue, 1, "rocq"),
			record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.RunStart{Claim: tester, StartedAt: at,
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "rocq", Step: 2, Kind: record.PlaceStep, Role: string(claim.RoleTester),
						Agent: string(tester), Generation: 1, StartedAt: &at}
				}})
		if err != nil {
			return err
		}
		if _, _, err := records.EndRun(ctx, tx, tested.Ref, ""); err != nil {
			return err
		}
		runs, err := records.Runs(ctx, tx, []string{keyedIssue})
		if err != nil {
			return err
		}
		for _, run := range runs {
			// The issue's seed opened a run of its default task too (putOutboxIssue), so a worker's
			// branch is read off the run of its own task alone.
			for task, worker := range workers {
				if run.Ref.Generation() == 1 && run.Claim == worker && run.Ref.Task().String() == task {
					branches[worker] = run.Branch
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of three keyed agents on %s: %v", keyedIssue, err)
	}
	seen := map[string]bool{}
	for _, token := range workers {
		branch := branches[token]
		if branch == "" || seen[branch] {
			t.Fatalf("the runs of the keyed agents name branches %v, want one of its own for each", branches)
		}
		seen[branch] = true
	}
	return branches
}

// readyAs is issueRig.ready for a claim whose token is token, as a keyed agent's is
// (claim.AgentToken), working role. Its session is named for its token rather than its role
// (sayReady), since two keyed agents of one role may not record one session.
func (r *issueRig) readyAs(token claim.Token, role claim.Role, conn runtime.Conn) *supervise.Machine {
	r.t.Helper()
	machine, _, err := r.sup.Create(r.ctx, supervise.Claim{Token: token, Project: r.project, Tree: "LEGION-208",
		Issue: keyedIssue, Role: role, State: supervise.StateQueued}, "")
	if err != nil {
		r.t.Fatalf("create %s: %v", token, err)
	}
	r.conns.Register(token, conn)
	if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		r.t.Fatalf("spawn %s: %v", token, err)
	}
	c := machine.Claim()
	session := "ses-" + string(token)
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: token, Generation: c.Generation, Session: session,
			SessionFile: "/sessions/" + string(token) + ".jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: token, Generation: c.Generation, Session: session},
	} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T for %s at launch %d: %v", ev, token, c.Generation, err)
		}
	}
	return machine
}

// deliver hands token's machine m a phase task of phase at on branch, and waits for the send it
// may start.
func (r *keyedRig) deliver(token claim.Token, m *supervise.Machine, task string, at phase.Phase, branch string) {
	r.t.Helper()
	id := fmt.Sprintf("outbox:%d", r.next)
	r.next++
	if err := m.Handle(r.ctx, supervise.RequestDeliver{Claim: token, Task: task, ID: id, Phase: at, Generation: 1, Branch: branch}); err != nil {
		r.t.Fatalf("deliver %q to %s: %v", task, token, err)
	}
	m.Wait()
}

// workOwnTask has a's agent take the phase task of its own task, on its task's branch, and run its
// turn to the prompt's result, which retires the task. Its agent then works in its task's copy
// (ClaimView.AgentCopy).
func (r *keyedRig) workOwnTask(a *keyedAgent) {
	r.t.Helper()
	task := "implement " + a.task
	r.deliver(a.token, a.m, task, phase.Implementing, a.branch)
	prompts := a.conn.Prompts()
	if len(prompts) == 0 || prompts[len(prompts)-1].Message != task {
		r.t.Fatalf("%s was prompted %+v, want its last prompt %q", a.token, prompts, task)
	}
	sent := prompts[len(prompts)-1].DeliveryID
	if err := a.m.Handle(r.ctx, supervise.StreamTurnStart{Claim: a.token}); err != nil {
		r.t.Fatalf("the start of %s's turn of %q: %v", a.token, task, err)
	}
	r.clock.advance(time.Minute)
	for _, ev := range []supervise.Event{
		supervise.StreamTurnEnd{Claim: a.token},
		supervise.StreamPromptResult{Claim: a.token, DeliveryID: sent, AgentInvoked: true},
	} {
		if err := a.m.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T for %s's turn of %q: %v", ev, a.token, task, err)
		}
	}
	a.m.Wait()
	if in := a.m.View().AgentCopy; in != a.branch {
		r.t.Fatalf("%s's agent works in %q after its task retired, want its task's copy, %s", a.token, in, a.branch)
	}
}

// restart stops the supervisor and starts a new one over the claims the store holds, as a daemon
// start restores them (supervisor.restore), with the same answers to which claim is in a turn, its
// background work, whether it works its issue's run and which copies it may work in.
func (r *keyedRig) restart() {
	r.t.Helper()
	r.sup.stop()
	sup := newSupervisor(r.ctx, nil, "legion", "LEGION", r.t.TempDir(), quietLogger())
	sup.deps = r.sup.deps
	sup.deps.IssueInTurn, sup.deps.IssueBackgroundWork = sup.claimInTurn, sup.claimBackgroundWork
	sup.worksCurrentRun, sup.claimCopies = r.sup.worksCurrentRun, r.sup.claimCopies
	r.t.Cleanup(sup.stop)
	r.claims.mu.Lock()
	stored := make([]supervise.Claim, 0, len(r.claims.claims))
	for _, c := range r.claims.claims {
		stored = append(stored, supervise.StoredClaim(c))
	}
	r.claims.mu.Unlock()
	if _, err := sup.restore(r.ctx, stored); err != nil {
		r.t.Fatalf("restore: %v", err)
	}
	r.sup = sup
	var ok bool
	for _, a := range r.agents {
		if a.m, ok = sup.Machine(a.token); !ok {
			r.t.Fatalf("the restart supervises no machine of %s", a.token)
		}
	}
	if r.testing, ok = sup.Machine(r.tester); !ok {
		r.t.Fatalf("the restart supervises no machine of %s", r.tester)
	}
}

// adoptionsOf is how many adoptions of the working copy whose branch is branch the runtime made.
func (r *keyedRig) adoptionsOf(branch string) int {
	made := 0
	for _, call := range r.rt.CallsOf("AdoptWorkingCopy") {
		if call.Branch == branch {
			made++
		}
	}
	return made
}

func promptedWith(conn *fake.Conn, task string) bool {
	return slices.ContainsFunc(conn.Prompts(), func(p fake.Prompt) bool { return p.Message == task })
}

// Three keyed agents of the implementer role work one issue, each its own task on its own branch,
// so in a working copy of its own; and the tester ran rocq's testing step earlier in the run. Each
// agent has taken its own task, so its machine knows the copy it works in. A daemon start forgets
// that (supervise's build reads the copy off a delivered task only), and so does a busy answer.
//
// Then lean's agent holds what it may hold: a turn of its own, as an Envoy message starts one, or a
// job it reports running. Rocq's next phase task is delivered to rocq's claim. The record says lean's
// agent was sent to lean's copy alone at this run (its runs, workflowRuntime.claimCopies), so rocq's
// task adopts rocq's copy and is sent while lean still holds. The control: the tester's task on
// lean's branch, which shares lean's copy, waits until lean's turn ends or its job stops.
//
// The fault (seen in production on legion-v30.25.4): a claim whose copy its machine did not know
// held every copy of its issue (ClaimView.MayWorkIn), so each keyed agent's own turn held both
// other agents' phase tasks, and with one of the three always in a turn no task reached its claim
// for hours.
func TestAKeyedAgentHoldsNoTaskOfAnotherKeyedAgentsCopyOnceTheDaemonForgetsItsCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		job  bool
	}{
		{name: "lean's agent is in a turn of its own"},
		{name: "lean's agent reports a job running", job: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newKeyedRig(t)
			for _, k := range keyedTasks {
				r.workOwnTask(r.agents[k.task])
			}
			r.restart()
			for _, k := range keyedTasks {
				if in := r.agents[k.task].m.View().AgentCopy; in != "" {
					t.Fatalf("%s's machine knows its agent works in %q after the daemon start, want it not to know", k.task, in)
				}
			}

			lean, rocq := r.agents["lean"], r.agents["rocq"]
			r.clock.advance(time.Minute)
			if tc.job {
				r.reports.put(lean.token, lean.m.Claim().Generation, supervise.ActivityReport{At: r.clock.Now(), Background: true, Kinds: []string{"async-job"}})
			} else if err := lean.m.Handle(r.ctx, supervise.StreamTurnStart{Claim: lean.token}); err != nil {
				t.Fatalf("the start of lean's turn: %v", err)
			}
			r.clock.advance(time.Minute)

			// The control: the tester's task on lean's branch shares lean's copy, and waits.
			r.deliver(r.tester, r.testing, "test lean", phase.Testing, lean.branch)
			if promptedWith(r.testerConn, "test lean") || r.adoptionsOf(lean.branch) != 1 {
				t.Fatalf("the tester was prompted %+v and lean's copy adopted %d times while lean held it; want the tester's task held behind lean",
					r.testerConn.Prompts(), r.adoptionsOf(lean.branch))
			}

			r.deliver(rocq.token, rocq.m, "implement rocq again", phase.Implementing, rocq.branch)
			if !promptedWith(rocq.conn, "implement rocq again") || r.adoptionsOf(rocq.branch) != 2 {
				t.Fatalf("rocq's claim was prompted %+v and rocq's copy adopted %d times while lean held only its own copy; want rocq's task sent",
					rocq.conn.Prompts(), r.adoptionsOf(rocq.branch))
			}
			if promptedWith(r.testerConn, "test lean") {
				t.Fatal("the tester was prompted while lean still held its copy")
			}

			r.clock.advance(time.Minute)
			if tc.job {
				r.reports.put(lean.token, lean.m.Claim().Generation, supervise.ActivityReport{At: r.clock.Now()})
			} else if err := lean.m.Handle(r.ctx, supervise.StreamTurnEnd{Claim: lean.token}); err != nil {
				t.Fatalf("the end of lean's turn: %v", err)
			}
			lean.m.Wait()
			r.clock.advance(time.Minute)
			if err := r.testing.Handle(r.ctx, supervise.IssueTurnEnded{Claim: r.tester}); err != nil {
				t.Fatalf("wake the tester: %v", err)
			}
			r.testing.Wait()
			if !promptedWith(r.testerConn, "test lean") || r.adoptionsOf(lean.branch) != 2 {
				t.Fatalf("the tester was prompted %+v and lean's copy adopted %d times once lean let it go; want the tester's task sent",
					r.testerConn.Prompts(), r.adoptionsOf(lean.branch))
			}
		})
	}
}

// The tester ran rocq's testing step at this run, so its agent may work in rocq's copy: with its
// copy unknown after a daemon start, its turn holds rocq's next phase task until it ends, though
// the turns of the two other keyed agents, whose runs are on their own tasks, do not. Two claims the
// record puts in one copy stay serialized.
func TestAClaimWhoseRunsNameTheCopyStillHoldsItOnceTheDaemonForgetsItsCopy(t *testing.T) {
	t.Parallel()
	r := newKeyedRig(t)
	for _, k := range keyedTasks {
		r.workOwnTask(r.agents[k.task])
	}
	r.restart()
	rocq := r.agents["rocq"]
	r.clock.advance(time.Minute)
	for _, held := range []claim.Token{r.tester, r.agents["guards"].token, r.agents["lean"].token} {
		m, _ := r.sup.Machine(held)
		if err := m.Handle(r.ctx, supervise.StreamTurnStart{Claim: held}); err != nil {
			t.Fatalf("the start of %s's turn: %v", held, err)
		}
	}
	r.clock.advance(time.Minute)

	r.deliver(rocq.token, rocq.m, "implement rocq again", phase.Implementing, rocq.branch)
	if promptedWith(rocq.conn, "implement rocq again") || r.adoptionsOf(rocq.branch) != 1 {
		t.Fatalf("rocq's claim was prompted %+v and rocq's copy adopted %d times while the tester, which ran rocq's testing step, was in a turn; want rocq's task held",
			rocq.conn.Prompts(), r.adoptionsOf(rocq.branch))
	}

	if err := r.testing.Handle(r.ctx, supervise.StreamTurnEnd{Claim: r.tester}); err != nil {
		t.Fatalf("the end of the tester's turn: %v", err)
	}
	r.testing.Wait()
	if err := rocq.m.Handle(r.ctx, supervise.IssueTurnEnded{Claim: rocq.token}); err != nil {
		t.Fatalf("wake rocq's claim: %v", err)
	}
	rocq.m.Wait()
	if !promptedWith(rocq.conn, "implement rocq again") || r.adoptionsOf(rocq.branch) != 2 {
		t.Fatalf("rocq's claim was prompted %+v and rocq's copy adopted %d times once the tester's turn ended, beside guards' and lean's turns; want rocq's task sent",
			rocq.conn.Prompts(), r.adoptionsOf(rocq.branch))
	}
}

// The copies a claim whose machine does not know its copy may work in are read from the record
// (workflowRuntime.claimCopies): the branch of each step of the issue's current run the claim runs
// or ran, ended runs included, and the issue's own branch where it ran none, since every role's
// process starts in the issue's own copy. An issue the daemon does not record answers that the
// record cannot say.
//
// The seed of the issue at implementing opened its default task's implementing run, on the issue's
// own branch, under the implementer role's own claim (putOutboxIssue), which rocq's keyed agent,
// named for the role, also works under. The plan's seed ended that run, so that claim ran a step in
// the issue's own copy at this run too, and its copies hold both.
func TestClaimCopiesAnswersFromTheClaimsRunsAtTheIssuesRun(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	project, err := claim.ProjectToken("legion")
	if err != nil {
		t.Fatal(err)
	}
	tester, err := claim.NewToken(project, keyedIssue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := claim.NewToken(project, keyedIssue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	workers := map[string]claim.Token{}
	for _, k := range keyedTasks {
		if workers[k.task], err = claim.AgentToken(project, keyedIssue, claim.Agent(k.agent)); err != nil {
			t.Fatal(err)
		}
	}
	branches := seedKeyedPlan(t, pool, records, workers, tester)
	copies := (&workflowRuntime{pool: pool, records: records}).claimCopies
	ask := func(issue string, token claim.Token, want []string, wantKnown bool, when string) {
		t.Helper()
		got, known, err := copies(context.Background(), issue, token)
		if err != nil {
			t.Fatalf("claimCopies(%s) %s: %v", token, when, err)
		}
		slices.Sort(got)
		slices.Sort(want)
		want = slices.Compact(want)
		if known != wantKnown || !slices.Equal(got, want) {
			t.Fatalf("claimCopies(%s) %s = %v, known %v; want %v, known %v", token, when, got, known, want, wantKnown)
		}
	}
	implementer, err := claim.NewToken(project, keyedIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keyedTasks {
		want := []string{branches[workers[k.task]]}
		if workers[k.task] == implementer {
			want = append(want, claim.IssueBranch(keyedIssue))
		}
		ask(keyedIssue, workers[k.task], want, true, "at its own task's step")
	}
	ask(keyedIssue, tester, []string{branches[workers["rocq"]]}, true, "after it ran rocq's testing step")
	ask(keyedIssue, reviewer, []string{claim.IssueBranch(keyedIssue)}, true, "having run no step of the run")
	ask("LEGION-999", reviewer, nil, false, "on an issue the daemon does not record")

	putOutboxIssue(t, pool, records, record.Issue{
		Key: keyedIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION",
		Title: "three keyed agents of one role", Phase: phase.Planning, Generation: 2, Status: "in_progress", Rank: "00000",
	})
	ask(keyedIssue, workers["rocq"], []string{claim.IssueBranch(keyedIssue)}, true, "once the issue moved to its next run")
}

// The daemon's boot hands its supervisor the workflow's answer to which copies a claim may work in
// (plan.claimCopies, set from workflowRuntime.claimCopies in run, and supervisor.claimCopies, set
// from the plan in openSupervision). Without it the supervisor reads a claim whose copy its machine
// does not know as working in every copy of its issue, and a keyed agent's turn holds every other
// keyed agent's task again. Only a booted daemon shows the wiring: its supervisor answers the
// issue's own branch for the implementer of an issue that stands admitted, which ran no step.
func TestTheBootHandsTheSupervisorTheWorkflowsAnswerToWhichCopiesAClaimMayWorkIn(t *testing.T) {
	t.Parallel()
	_, cfg, o, _ := startedAgainDaemon(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	key := cfg.Project + "-1"
	seedWorkflowTree(t, cfg.PostgresDSN, project, startedAgainIssue(cfg, key, key, phase.Admitted))
	supervisors := make(chan *supervisor, 1)
	o.supervising = func(s *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		supervisors <- s
	}
	startDaemon(t, cfg, o)
	sup := testwait.Receive(t, "the booted daemon's supervisor", supervisors)
	if sup.claimCopies == nil {
		t.Fatal("the booted daemon's supervisor holds no answer to which copies a claim may work in")
	}
	token, err := claim.NewToken(project, key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	got, known, err := sup.claimCopies(context.Background(), key, token)
	if err != nil {
		t.Fatalf("the booted supervisor's claimCopies: %v", err)
	}
	if want := []string{claim.IssueBranch(key)}; !known || !slices.Equal(got, want) {
		t.Fatalf("the booted supervisor's claimCopies of %s standing admitted = %v, known %v; want %v, known", key, got, known, want)
	}
}
