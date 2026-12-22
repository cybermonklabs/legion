package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A release arms a backstop for the released worker of each running step of its issue
// (outbox.armBackstops over the steps that take work, getsBackstop): the issue, in implementing with
// task a at the implementer's step and task b at the reviewer's, on a plan of two tasks whose
// agents are implementer-a, reviewer-a, implementer-b and reviewer-b. Claims go by task, so the
// worker of a's step is implementer-a's claim, and b's is reviewer-b's (getsBackstop reads each
// claim's RunOfClaim and StepStands). Each is armed once; the implementer's and reviewer's own
// claims, released beside them, work no step and are armed none. The test writes the plan rows
// directly so the arming reads the two tasks already at their steps.
//
// The faults it catches are considering only one running step (control: armBackstops passes only
// the first released claim to armBackstop) and allowing a role's non-worker claim to borrow a
// task agent's run. For the latter control, getsBackstop selects the role's first open run from OpenRuns instead
// of RunOfClaim, then passes run.Claim to StepStands and uses it as the idle facts' Token.
// Each role has one open run here, so the role's own released claim borrows that run and gets
// an unwanted backstop too.
func TestAReleaseArmsABackstopForTheWorkerOfEachRunningStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U",
		LastDispatchSeq: 1}
	putOutboxIssue(t, pool, records, issue)
	v := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for i, task := range []string{"a", "b"} {
		tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}})
		steps = append(steps,
			record.PlanStep{Issue: issue.Key, Generation: 1, Task: task, Position: 1, Role: "implementer", Type: "implementation",
				Agent: claim.Agent("implementer-" + task)},
			record.PlanStep{Issue: issue.Key, Generation: 1, Task: task, Position: 2, Role: "reviewer", Type: "review",
				Agent: claim.Agent("reviewer-" + task)})
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{issue.Key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.DeletePlan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return err
		}
		if err := recordtest.PutPlan(ctx, tx, records, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		for _, task := range stored.Tasks {
			step, _ := record.StepOfPlace(stored.Steps[task.Task], task.Place)
			token, err := claim.AgentToken("legion", issue.Key, step.AgentName())
			if err != nil {
				return err
			}
			started := time.Now().UTC()
			if _, err := records.StartRun(ctx, tx, task.ID, task.Place, record.RunStart{Claim: token, StartedAt: started,
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: task.Task, Step: task.Place.Position, Kind: task.Place.Kind, Role: step.Role,
						Agent: string(token), Generation: task.Generation, StartedAt: &started}
				}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", issue.Key, err)
	}
	st := outboxTreeStore(t, pool, issue.Key)
	// Each released claim as the idle release leaves it: suspended with the source `released`,
	// serving the issue's generation.
	agents := map[claim.Role]claim.Agent{claim.RoleImplementer: "implementer-a", claim.RoleReviewer: "reviewer-b"}
	var want []string
	for role, agent := range agents {
		token, err := claim.AgentToken("legion", issue.Key, agent)
		if err != nil {
			t.Fatalf("the claim of %s on %s: %v", agent, issue.Key, err)
		}
		want = append(want, string(token))
		for _, released := range []claim.Token{token, mustClaimToken(t, issue.Key, role)} {
			if err := st.PutClaim(ctx, supervise.Claim{Token: released, Project: "legion",
				Tree: issue.Tree, Issue: issue.Key, Role: role, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
				State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased, Session: "ses-" + string(released),
				SessionFile: "/tmp/" + string(released) + ".jsonl", PluginContract: api.DaemonAPIVersion()}); err != nil {
				t.Fatalf("seed the released claim %s: %v", released, err)
			}
		}
	}
	slices.Sort(want)
	runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", trees: st,
		log: quietLogger(), backstop: time.Hour, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	released, err := runner.issue(ctx, issue.Key)
	if err != nil {
		t.Fatalf("read %s as the teardown does: %v", issue.Key, err)
	}
	if len(released.Running) != 2 {
		t.Fatalf("%s reads the running steps %+v, want task a's and task b's: the case's premise", issue.Key, released.Running)
	}
	if err := runner.armBackstops(ctx, released); err != nil {
		t.Fatalf("arm the release's backstops: %v", err)
	}
	if got := openBackstopTokens(t, pool, issue.Key); !slices.Equal(got, want) {
		t.Fatalf("after the release the open backstops of %s are %q, want %q: the claim of the agent of each running step, once, and no role's own claim",
			issue.Key, got, want)
	}
}

// A keyed claim can work a step of another role. Its backstop reads that role's served entry,
// while keeping the claim's serving generation fence. The behind-entry and earlier-run cases
// are controls: neither owes work that a backstop should wake.
func TestABackstopUsesTheServingRoleEntryOfAKeyedClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		entry           int64
		generation      uint64
		issueGeneration uint64
		armed           bool
	}{
		{name: "the step's role is level", entry: 2, generation: 1, issueGeneration: 1, armed: true},
		{name: "the step's role is behind", entry: 1, generation: 1, issueGeneration: 1},
		{name: "the claim serves an earlier run", entry: 2, generation: 1, issueGeneration: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseRig(t)
			issue := podIssueRecord()
			issue.Phase, issue.Generation = phase.Reviewing, tc.issueGeneration
			token := mustClaimToken(t, pauseIssue, claim.RoleImplementer)
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				version := record.PlanVersion{Issue: pauseIssue, Generation: issue.Generation, Version: 1,
					ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
					GivenBy: mustClaimToken(t, pauseIssue, claim.RoleArchitect), GivenAt: time.Now().UTC()}
				// b waits on a, so the plan has one task that no task needs, as intake requires
				// (record.HoldPlanSinks).
				tasks := []record.PlanTask{
					{Issue: pauseIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Review task a.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
					{Issue: pauseIssue, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Implement task b.", State: record.TaskWaiting,
						Needs: []string{"a"}},
				}
				steps := []record.PlanStep{
					{Issue: pauseIssue, Generation: issue.Generation, Task: "a", Position: 1, Role: "reviewer", Type: "review", Agent: "implementer"},
					{Issue: pauseIssue, Generation: issue.Generation, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
				}
				// The keyed claim works the reviewer's step: its stored run names it, the claim every
				// reader after the start reads, whatever claim a start of that step would choose.
				if err := seedRunningPlan(ctx, tx, r.pauses.records, version, tasks, steps,
					map[string]record.RunEntry{"a": {Entry: 2}}, map[string]claim.Token{"a": token}); err != nil {
					return err
				}
				return r.pauses.records.PutPhase(ctx, tx, record.PhaseRow{Issue: pauseIssue, Role: claim.RoleReviewer,
					Claim: token, StepTask: "a", StepPlace: 1, Entry: 2})
			}); err != nil {
				t.Fatal(err)
			}
			putOutboxIssue(t, r.pool, r.pauses.records, issue)
			c := r.claim(claim.RoleImplementer, supervise.StateSuspended)
			c.ServingGeneration, c.GivenEntry, c.ServedEntry = tc.generation, 99, 99
			c.RoleEntries = supervise.RoleEntries{claim.RoleReviewer: {Given: tc.entry, Served: tc.entry}}
			r.putClaim(c)
			runner := &outbox{pool: r.pool, records: r.pauses.records, trees: r.st, project: "legion",
				backstop: time.Hour, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			current, err := runner.issue(r.ctx, pauseIssue)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				facts, verdict, err := getsBackstop(ctx, r.pauses.records, tx, current, c)
				if err != nil {
					return err
				}
				if facts.Role != claim.RoleReviewer || facts.ServingEntry != tc.entry || facts.RowEntry != 2 ||
					facts.ServingGeneration != tc.generation || (verdict == backstopArmed) != tc.armed {
					t.Fatalf("backstop facts = %+v, verdict %v; want reviewer entry %d of run %d, row entry 2, armed %t",
						facts, verdict, tc.entry, tc.generation, tc.armed)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := runner.armBackstops(r.ctx, current); err != nil {
				t.Fatal(err)
			}
			var want []string
			if tc.armed {
				want = []string{string(token)}
			}
			if got := openBackstopTokens(t, r.pool, pauseIssue); !slices.Equal(got, want) {
				t.Fatalf("armed claims = %v, want %v", got, want)
			}
		})
	}
}

// Two steps of the same role retain separate rows even when their plan has only one task.
// Reading the role's latest row (entry 8) instead of its running step's row (entry 3) arms none.
func TestABackstopOfAOneTaskPlanReadsItsOwnStepsRow(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	issue := podIssueRecord()
	issue.Phase = phase.Reviewing
	token := secondAgentToken(t, pauseIssue, claim.RoleReviewer)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		open, err := r.pauses.records.OpenRuns(ctx, tx, []string{pauseIssue})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := r.pauses.records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := r.pauses.records.DeletePlan(ctx, tx, pauseIssue, 1); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: pauseIssue, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, pauseIssue, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		tasks := []record.PlanTask{{Issue: pauseIssue, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Review task a.", State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}}
		steps := []record.PlanStep{
			{Issue: pauseIssue, Generation: 1, Task: "a", Position: 1, Role: "reviewer", Type: "review", Agent: "reviewer-2"},
			{Issue: pauseIssue, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer-2"},
		}
		if err := recordtest.PutPlan(ctx, tx, r.pauses.records, version, tasks, steps); err != nil {
			return err
		}
		if err := r.pauses.records.PutPhase(ctx, tx, record.PhaseRow{Issue: pauseIssue, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 1}); err != nil {
			return err
		}
		if err := r.pauses.records.PutPhase(ctx, tx, record.PhaseRow{Issue: pauseIssue, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2}); err != nil {
			return err
		}
		stored, err := r.pauses.records.Plan(ctx, tx, pauseIssue, 1)
		if err != nil {
			return err
		}
		task, _ := stored.TaskOf("a")
		now := time.Now().UTC()
		later, err := r.pauses.records.StartRun(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 2},
			record.RunStart{Claim: token, StartedAt: now, Entry: record.RunEntry{Entry: 8},
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "a", Step: 2, Kind: record.PlaceStep, Role: string(claim.RoleReviewer),
						Agent: string(token), Generation: 1, StartedAt: &now}
				}})
		if err != nil {
			return err
		}
		if _, _, err := r.pauses.records.EndRun(ctx, tx, later.Ref, ""); err != nil {
			return err
		}
		started := now.Add(time.Second)
		if _, err := r.pauses.records.StartRun(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1},
			record.RunStart{Claim: token, StartedAt: started, Entry: record.RunEntry{Entry: 3},
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "a", Step: 1, Kind: record.PlaceStep, Role: string(claim.RoleReviewer),
						Agent: string(token), Generation: 1, StartedAt: &started}
				}}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	putOutboxIssue(t, r.pool, r.pauses.records, issue)
	c := r.claim(claim.RoleReviewer, supervise.StateSuspended)
	c.Token, c.GivenEntry, c.ServedEntry = token, 3, 3
	r.putClaim(c)
	runner := &outbox{pool: r.pool, records: r.pauses.records, trees: r.st, project: "legion",
		backstop: time.Hour, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	current, err := runner.issue(r.ctx, pauseIssue)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.armBackstops(r.ctx, current); err != nil {
		t.Fatal(err)
	}
	if got, want := openBackstopTokens(t, r.pool, pauseIssue), []string{string(token)}; !slices.Equal(got, want) {
		t.Fatalf("armed claims = %v, want the one-task step's worker %v", got, want)
	}
}
