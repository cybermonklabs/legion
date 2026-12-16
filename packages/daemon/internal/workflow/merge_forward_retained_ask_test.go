package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// A stopped task keeps its pull request and ask when a later version removes its implementation
// step. Restarting a at its new reviewer step must withdraw a's ask from its previous implementer,
// even though b has the implementer's newer row. A child-held restart tells that same worker the
// ask was dropped. The new line still cannot make a fresh ask.
// The child-held case starts from the state the owner migration leaves, because no register_plan
// reaches it: a owns the review wait, b implements freely, and c still needs a and b. It writes that
// version, which takes a's implementation steps away, through the store's own writes, so a and b
// keep their branches and pull requests: the version (record.Store.PutPlan), where b goes on
// running, then a's start again at its reviewer's step (record.Store.StartTask).
func TestARetainedMergeForwardAskIsWithdrawnFromItsTasksPreviousWorker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		child bool
	}{
		{name: "the reviewer starts"},
		{name: "an open child holds the reviewer start", child: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			const key = "LEGION-208"
			engine := twoAgentTasks(t, pool, phase.Implementing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)

			onTask(t, pool, engine, key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				pr, err := engine.store.PullRequestOfTask(ctx, tx, s.taskID)
				if err != nil {
					return err
				}
				return engine.mergeForward(ctx, tx, s, pr, record.ConflictCheckNotGreen, nil)
			})
			wantAsk := record.MergeForwardMessage{Role: claim.RoleImplementer, Claim: agentClaim(t, key, "impl-a"),
				Step: record.MergeForwardAsk, Head: ownTaskHeadA, Base: "main", Phase: phase.Implementing,
				PullRequest: 42, Why: record.ConflictCheckNotGreen}
			if got, repo := mergeForwardMessagesOf(t, pool, record.MergeForwardAsk), storedIssue(t, pool, key).GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos([]record.MergeForwardMessage{wantAsk}, repo)) {
				t.Fatalf("a's merge-forward asks = %+v, want %+v", got, wantAsk)
			}
			seedRunAt(t, pool, key, 1, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1},
				agentClaim(t, key, "impl-b"), record.RunEntry{Entry: 3}, stepClock.Add(time.Minute), true)
			b := ownTaskPullRequest(t, pool, "b")
			applyRefusingNothing(t, pool, engine, ownersStop(t, storedIssue(t, pool, key), "a"))
			before := ownTaskPullRequest(t, pool, "a")
			if asked, open := record.OpenMergeForward(before); !open || asked.Withdrawn {
				t.Fatalf("a's stopped pull request holds %+v, want its open, unwithdrawn ask", before.MergeForward)
			}
			if tc.child {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					ctx, records := t.Context(), engine.store
					version := record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
						GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
					roles := plan.BuiltinRoles()
					var tasks []record.PlanTask
					var steps []record.PlanStep
					for _, task := range []struct {
						id     string
						roles  []string
						agents []claim.Agent
						needs  []string
					}{
						{"a", []string{"reviewer"}, []claim.Agent{"rev-a"}, nil},
						{"b", []string{"implementer", "tester", "reviewer"}, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil},
						{"c", []string{"implementer"}, []claim.Agent{"impl-c"}, []string{"a", "b"}},
					} {
						tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 2, BlockText: "Do " + task.id + ".",
							Needs: task.needs, State: record.TaskWaiting})
						for i, role := range task.roles {
							steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: i + 1, Role: role,
								Type: roles[role].Type, Agent: task.agents[i]})
						}
					}
					if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
						return err
					}
					_, err := records.StartTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), stepPlace(1), stepClock)
					return err
				})
				standAsRows(t, pool, key)
				seedTaskBranch(t, pool, key, "a", claim.IssueBranch(key))
				seedTaskBranch(t, pool, key, "b", claim.TaskBranch(key, "b"))
				mirrorChild(t, pool, cwChild, key, "todo", 1)
				wait := cwOwnedWait(t, pool, key, "a", phase.Reviewing, phase.Implementing, "in_progress")
				// Apply the held-start entry's effects to the migrated owned wait. The old
				// implementer's ended run still identifies the recipient of the dropped ask.
				onTask(t, pool, engine, key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					return engine.awaitChildren(ctx, tx, s, phase.Held, childrenHold{Start: phase.Reviewing,
						Task: wait.Task, Cause: "the owner restarted the task", Open: []record.OpenChild{{Key: cwChild, Status: "todo"}}})
				})
				migrated := issueOf(t, pool, engine, key)
				if migrated.Phase != phase.Implementing || !sameOwnedWait(migrated.ChildrenWait, &wait) {
					t.Fatalf("the held entry left %s in %s under %+v, want b's implementing phase beside a's unchanged wait %+v",
						key, migrated.Phase, migrated.ChildrenWait, wait)
				}
				assertRuns(t, tasksOf(t, pool, engine, key), "b", stepPlace(1))
				assertTask(t, tasksOf(t, pool, engine, key), "c", record.TaskWaiting, record.TaskPlace{})
			} else {
				applyRefusingNothing(t, pool, engine, laterVersion(t, key, 1, 2,
					keyed(t, "a", "", []string{"reviewer"}),
					keyed(t, "b", "", []string{"implementer", "tester", "reviewer"}),
					keyed(t, "c", "", []string{"implementer"}, "a", "b")))
			}

			tasks := tasksOf(t, pool, engine, key)
			assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
			assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
			if got := ownTaskPullRequest(t, pool, "b"); !reflect.DeepEqual(got, b) {
				t.Fatalf("b's pull request changed from %+v to %+v while a restarted", b, got)
			}
			if tc.child {
				dropped := record.DroppedMergeForward{Head: ownTaskHeadA, Base: "main", Role: claim.RoleImplementer}
				want := []record.RoleMessage{{Role: string(agentClaim(t, key, "impl-a")), Body: dropped.RoleMessageBody(key)}}
				if got := childrenRoleMessageRecords(t, pool); !reflect.DeepEqual(got, want) {
					t.Fatalf("the child-held restart told %+v, want %+v: a's previous worker alone", got, want)
				}
				onTask(t, pool, engine, key, "a", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
					if !record.StartHeldByChildren(s.issue, s.plan, "a", phase.Reviewing) {
						t.Fatalf("a's reviewer start is not held by its issue's child wait: %+v", s.issue.ChildrenWait)
					}
					return nil
				})
				if got := ownTaskPullRequest(t, pool, "a").MergeForward; got != nil {
					t.Fatalf("a's child-held restart kept %+v, want its old ask dropped", got)
				}
				if got := cwPhaseEnded(t, pool, key); len(got) != 0 {
					t.Fatalf("the child-held restart ended phases %+v, want none: the stop already ended a's step", got)
				}
				if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, key).GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos([]record.MergeForwardMessage{wantAsk}, repo)) {
					t.Fatalf("the child-held restart sent merge-forward messages %+v, want only a's original ask", got)
				}
				return
			}
			wantWithdrawn := wantAsk
			wantWithdrawn.Step, wantWithdrawn.Phase = record.MergeForwardWithdrawn, phase.Reviewing
			if got, repo := mergeForwardMessagesOf(t, pool, record.MergeForwardWithdrawn), storedIssue(t, pool, key).GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos([]record.MergeForwardMessage{wantWithdrawn}, repo)) {
				t.Fatalf("a's restart sent the withdrawals %+v, want %+v: b's newer implementer must not receive a's withdrawal", got, wantWithdrawn)
			}
			want := *before.MergeForward
			want.Withdrawn = true
			if got := ownTaskPullRequest(t, pool, "a").MergeForward; !reflect.DeepEqual(got, &want) {
				t.Fatalf("a's restarted pull request holds %+v, want its retained ask marked withdrawn: %+v", got, want)
			}

			onTask(t, pool, engine, key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				if err := engine.mergeForwardOnEntry(ctx, tx, s); err != nil {
					return err
				}
				pr, err := engine.store.PullRequestOfTask(ctx, tx, s.taskID)
				if err != nil {
					return err
				}
				return engine.mergeForward(ctx, tx, s, pr, record.ConflictCheckNotGreen, nil)
			})
			if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, key).GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos([]record.MergeForwardMessage{wantAsk, wantWithdrawn}, repo)) {
				t.Fatalf("after another entry and a fresh-ask attempt the messages are %+v, want only a's original ask and its one withdrawal", got)
			}
		})
	}
}

// The hold and completion fence must compare the held worker with the same retained ask's
// previous task-local worker. Matching the sibling's newer row must not make the merge its own;
// matching a's latest previous row must not tell that agent to wait for its own merge.
func TestARetainedMergeForwardAskKeepsTheHoldAndCompletionFenceInAgreement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		worker claim.Agent
		own    bool
	}{
		{name: "the previous asked worker", worker: "impl-a", own: true},
		{name: "the sibling's worker", worker: "impl-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Reviewing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer", "implementer", "reviewer"}, agents: []claim.Agent{"impl-old", "impl-a", tc.worker}, state: record.TaskWaiting},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting},
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
				agentClaim(t, root.Key, "impl-old"), record.RunEntry{Entry: 1}, stepClock, false)
			seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
				agentClaim(t, root.Key, "impl-a"), record.RunEntry{Entry: 2}, stepClock.Add(time.Second), false)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				stored, err := records.Plan(t.Context(), tx, root.Key, 1)
				if err != nil {
					return err
				}
				version := stored.Version
				version.Version = 2
				var steps []record.PlanStep
				for i := range stored.Tasks {
					task := &stored.Tasks[i]
					task.PlanVersion = 2
					if task.Task == "a" {
						steps = append(steps, record.PlanStep{Issue: root.Key, Generation: 1, Task: "a", Position: 1,
							Role: "reviewer", Type: "review", Agent: tc.worker})
					} else {
						steps = append(steps, stored.Steps[task.Task]...)
					}
				}
				if err := records.PutPlan(t.Context(), tx, version, stored.Tasks, steps); err != nil {
					return err
				}
				for _, task := range []string{"a", "b"} {
					joins, err := records.StartTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, task), stepPlace(1), stepClock)
					if err != nil {
						return err
					}
					if joins > 0 {
						if err := records.EndJoin(t.Context(), tx, root.Key, root.Generation, task, record.JoinEnd{}); err != nil {
							return err
						}
					}
				}
				return nil
			})
			standAsRows(t, pool, root.Key)
			seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1},
				agentClaim(t, root.Key, "impl-b"), record.RunEntry{Entry: 3}, stepClock.Add(2*time.Second), true)
			seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
				agentClaim(t, root.Key, tc.worker), record.RunEntry{Entry: 1}, stepClock.Add(3*time.Second), true)
			ask := ownTaskAsk(phase.Testing)
			ask.Head = ownTaskHeadA
			ask.Earlier = []record.LandedMergeForward{{Head: "head-before", Landed: ownTaskHeadA}}
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
				Branch: claim.IssueBranch(root.Key), HeadSHA: ownTaskHeadA, Base: "main", Failing: []string{}, MergeForward: &ask})

			onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				pr, err := engine.store.PullRequestOfTask(ctx, tx, s.taskID)
				if err != nil {
					return err
				}
				runs, err := engine.store.Runs(ctx, tx, []string{s.issue.Key})
				if err != nil {
					return err
				}
				hold, err := engine.holdOf(ctx, tx, s, *pr, runs)
				if err != nil {
					return err
				}
				fence, fenced, err := engine.mergedForwardRefusalOf(ctx, tx, s, claim.RoleReviewer, phase.Reviewing, "head-before", pr)
				if err != nil {
					return err
				}
				wantOwn := claim.Role("")
				if tc.own {
					wantOwn = claim.RoleImplementer
				}
				if hold.own != tc.own || hold.holds() == tc.own || !fenced || fence.Wait != hold.holds() || fence.Own != wantOwn {
					t.Fatalf("hold %+v and completion fence %+v (fenced %t), want own %t, wait %t, asked role %q", hold, fence, fenced, tc.own, !tc.own, wantOwn)
				}
				return engine.holdStartedWorker(ctx, tx, s, pr, runs)
			})
			var want []record.MergeForwardMessage
			if !tc.own {
				want = []record.MergeForwardMessage{{Role: claim.RoleReviewer, Claim: agentClaim(t, root.Key, tc.worker),
					Step: record.MergeForwardHold, Head: ownTaskHeadA, Base: "main", Phase: phase.Reviewing,
					PullRequest: 42, Why: record.ConflictCheckNotGreen}}
			}
			if got, repo := mergeForwardMessagesOf(t, pool, record.MergeForwardHold), storedIssue(t, pool, root.Key).GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
				t.Fatalf("the retained ask sent holds %+v, want %+v", got, want)
			}
		})
	}
}

// An old ask whose own task row cannot identify a worker must not be delivered to the sibling,
// the role's unscoped row, or a made-up role token.
func TestARetainedMergeForwardAskRequiresARecordedTaskWorker(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	// A phase row without a claim supplies no run: every stored run's claim is nonempty.
	// Keep those rows as decoys, and read the candidate workers only from the stored runs.
	for _, tc := range []struct {
		name string
		rows []record.PhaseRow
	}{
		{name: "no task row"},
		{name: "an unnamed worker", rows: []record.PhaseRow{{Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1}}},
		{name: "an invalid claim", rows: []record.PhaseRow{{Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, Claim: "not-a-claim"}}},
		{name: "the latest task row names no worker", rows: []record.PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, Entry: 1, Claim: agentClaim(t, key, "impl-old")},
			{Role: claim.RoleImplementer, StepTask: "a", StepPlace: 2, Entry: 2},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Reviewing)
			seedTasks(t, pool, key, 1,
				planTask{id: "a", steps: []string{"implementer", "implementer"}, agents: []claim.Agent{"impl-old", "impl-a"},
					state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "other", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)})
			for _, row := range tc.rows {
				row.Issue = key
				seedPhase(t, pool, row)
				if row.Claim == "not-a-claim" {
					seedRunAt(t, pool, key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: row.StepPlace},
						row.Claim, record.RunEntry{Entry: max(row.Entry, 1)}, stepClock.Add(time.Duration(row.StepPlace)*time.Second), false)
				}
			}
			seedRunAt(t, pool, key, 1, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1},
				agentClaim(t, key, "impl-b"), record.RunEntry{Entry: 3}, stepClock.Add(3*time.Second), true)
			seedRunAt(t, pool, key, 1, record.StepPlace{Task: "other", Kind: record.PlaceStep, Place: 1},
				agentClaim(t, key, "implementer"), record.RunEntry{Entry: 4}, stepClock.Add(4*time.Second), true)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				stored, err := records.Plan(t.Context(), tx, key, 1)
				if err != nil {
					return err
				}
				version := stored.Version
				version.Version = 2
				var steps []record.PlanStep
				for i := range stored.Tasks {
					task := &stored.Tasks[i]
					task.PlanVersion = 2
					if task.Task == "a" {
						steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "a", Position: 1,
							Role: "reviewer", Type: "review", Agent: "rev-a"})
					} else {
						steps = append(steps, stored.Steps[task.Task]...)
					}
				}
				return recordtest.PutPlan(t.Context(), tx, records, version, stored.Tasks, steps)
			})
			seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: agentClaim(t, key, "implementer"), Entry: 4})
			onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				runs, err := engine.store.Runs(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				if token, err := mergeForwardAskedWorker(s, claim.RoleImplementer, runs); err == nil || token != "" {
					t.Fatalf("an ask without a recorded task worker resolved to %s with error %v, want no recipient and an error", token, err)
				}
				return nil
			})
		})
	}
}
