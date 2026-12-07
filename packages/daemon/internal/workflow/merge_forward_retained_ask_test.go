package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A stopped task keeps its pull request and ask when a later version removes its implementation
// step. Restarting a at its new reviewer step must withdraw a's ask from its previous implementer,
// even though b has the implementer's newer row. A child-held restart tells that same worker the
// ask was dropped. The new line still cannot make a fresh ask.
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
			engine := twoAgentTasks(t, pool, phase.Implementing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)
			const key = "LEGION-208"

			onTask(t, pool, engine, key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				pr, err := engine.store.PullRequestOfTask(ctx, tx, key, "a")
				if err != nil {
					return err
				}
				return engine.mergeForward(ctx, tx, s, pr, record.ConflictCheckNotGreen, nil)
			})
			wantAsk := record.MergeForwardMessage{Role: claim.RoleImplementer, Claim: agentClaim(t, key, "impl-a"),
				Step: record.MergeForwardAsk, Head: ownTaskHeadA, Base: "main", Phase: phase.Implementing,
				PullRequest: 42, Why: record.ConflictCheckNotGreen}
			if got := mergeForwardMessagesOf(t, pool, record.MergeForwardAsk); !reflect.DeepEqual(got, []record.MergeForwardMessage{wantAsk}) {
				t.Fatalf("a's merge-forward asks = %+v, want %+v", got, wantAsk)
			}
			seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: agentClaim(t, key, "impl-b"),
				StepTask: "b", StepPlace: 1, Entry: 3})
			b := ownTaskPullRequest(t, pool, "b")
			applyRefusingNothing(t, pool, engine, ownersStop(t, storedIssue(t, pool, key), "a"))
			before := ownTaskPullRequest(t, pool, "a")
			if asked, open := record.OpenMergeForward(before); !open || asked.Withdrawn {
				t.Fatalf("a's stopped pull request holds %+v, want its open, unwithdrawn ask", before.MergeForward)
			}
			if tc.child {
				mirrorChild(t, pool, cwChild, key, "todo", 1)
			}

			applyRefusingNothing(t, pool, engine, laterVersion(t, key, 1, 2,
				keyed(t, "a", "", []string{"reviewer"}),
				keyed(t, "b", "", []string{"implementer", "tester", "reviewer"}),
				keyed(t, "c", "", []string{"implementer"}, "a", "b")))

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
				if tasks["a"].HeldStart.Start != phase.Reviewing {
					t.Fatalf("a holds the start %+v, want its new reviewer step held for the child", tasks["a"].HeldStart)
				}
				if got := ownTaskPullRequest(t, pool, "a").MergeForward; got != nil {
					t.Fatalf("a's child-held restart kept %+v, want its old ask dropped", got)
				}
				if got := cwPhaseEnded(t, pool, key); len(got) != 0 {
					t.Fatalf("the child-held restart ended phases %+v, want none: the stop already ended a's step", got)
				}
				if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, []record.MergeForwardMessage{wantAsk}) {
					t.Fatalf("the child-held restart sent merge-forward messages %+v, want only a's original ask", got)
				}
				return
			}
			wantWithdrawn := wantAsk
			wantWithdrawn.Step, wantWithdrawn.Phase = record.MergeForwardWithdrawn, phase.Reviewing
			if got := mergeForwardMessagesOf(t, pool, record.MergeForwardWithdrawn); !reflect.DeepEqual(got, []record.MergeForwardMessage{wantWithdrawn}) {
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
				pr, err := engine.store.PullRequestOfTask(ctx, tx, key, "a")
				if err != nil {
					return err
				}
				return engine.mergeForward(ctx, tx, s, pr, record.ConflictCheckNotGreen, nil)
			})
			if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, []record.MergeForwardMessage{wantAsk, wantWithdrawn}) {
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
				planTask{id: "a", steps: []string{"reviewer"}, agents: []claim.Agent{tc.worker}, state: record.TaskWaiting},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting},
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				for _, task := range []string{"a", "b"} {
					if _, err := records.AssignTaskBranch(t.Context(), tx, root.Key, root.Generation, task); err != nil {
						return err
					}
					if err := records.MoveTask(t.Context(), tx, root.Key, root.Generation, task, stepPlace(1), record.TaskRunning); err != nil {
						return err
					}
				}
				return nil
			})
			for _, row := range []record.PhaseRow{
				{Issue: root.Key, Role: claim.RoleImplementer, Claim: agentClaim(t, root.Key, "impl-old"), StepTask: "a", StepPlace: 1, Entry: 1},
				{Issue: root.Key, Role: claim.RoleImplementer, Claim: agentClaim(t, root.Key, "impl-a"), StepTask: "a", StepPlace: 2, Entry: 2},
				{Issue: root.Key, Role: claim.RoleImplementer, Claim: agentClaim(t, root.Key, "impl-b"), StepTask: "b", StepPlace: 1, Entry: 3},
				{Issue: root.Key, Role: claim.RoleReviewer, Claim: agentClaim(t, root.Key, tc.worker), StepTask: "a", StepPlace: 1, Entry: 1},
			} {
				seedPhase(t, pool, row)
			}
			ask := ownTaskAsk(phase.Testing)
			ask.Head = ownTaskHeadA
			ask.Earlier = []record.LandedMergeForward{{Head: "head-before", Landed: ownTaskHeadA}}
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
				Branch: claim.IssueBranch(root.Key), HeadSHA: ownTaskHeadA, Base: "main", Failing: []string{}, MergeForward: &ask})

			onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				pr, err := engine.store.PullRequestOfTask(ctx, tx, root.Key, "a")
				if err != nil {
					return err
				}
				workers, err := engine.workersOf(ctx, tx, s.issue)
				if err != nil {
					return err
				}
				hold, err := engine.holdOf(ctx, tx, s, *pr, &workers)
				if err != nil {
					return err
				}
				fence, fenced, err := engine.mergedForwardRefusalOf(ctx, tx, s.issue, claim.RoleReviewer, phase.Reviewing, "head-before", pr)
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
				return engine.holdStartedWorker(ctx, tx, s, pr, &workers)
			})
			var want []record.MergeForwardMessage
			if !tc.own {
				want = []record.MergeForwardMessage{{Role: claim.RoleReviewer, Claim: agentClaim(t, root.Key, tc.worker),
					Step: record.MergeForwardHold, Head: ownTaskHeadA, Base: "main", Phase: phase.Reviewing,
					PullRequest: 42, Why: record.ConflictCheckNotGreen}}
			}
			if got := mergeForwardMessagesOf(t, pool, record.MergeForwardHold); !reflect.DeepEqual(got, want) {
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
	s := TaskScope{issue: record.Issue{Key: key, Project: "LEGION", Phase: phase.Reviewing},
		walk: Walk{Stored: true, Task: "a", Place: stepPlace(1), Steps: []record.PlanStep{{Task: "a", Position: 1, Role: "reviewer"}}}}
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
			rows := append(tc.rows,
				record.PhaseRow{Role: claim.RoleImplementer, StepTask: "b", StepPlace: 1, Entry: 3, Claim: agentClaim(t, key, "impl-b")},
				record.PhaseRow{Role: claim.RoleImplementer, Entry: 4, Claim: agentClaim(t, key, "implementer")})
			if token, err := mergeForwardAskedWorker(s, claim.RoleImplementer, rows); err == nil || token != "" {
				t.Fatalf("an ask without a recorded task worker resolved to %s with error %v, want no recipient and an error", token, err)
			}
		})
	}
}
