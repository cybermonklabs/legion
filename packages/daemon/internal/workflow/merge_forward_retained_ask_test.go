package workflow

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The new plan replaces a revoked implementation step with review. Its retained ask
// belongs to the previous implementer, not the sibling still implementing.
func TestARetainedMergeForwardAskIsWithdrawnFromItsTasksPreviousWorker(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, pair := range [][2]string{{"a", "b"}, {"b", "a"}} {
		task, sibling := pair[0], pair[1]
		t.Run(task+" replaced beside "+sibling, func(t *testing.T) {
			pool := migratedPool(t)
			engine := twoAgentTasks(t, pool, phase.Implementing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)
			owner := agentClaim(t, key, claim.Agent("impl-"+task))
			before := noticeIdentityPullRequest(t, pool, task)
			other := noticeIdentityPullRequest(t, pool, sibling)
			onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				return engine.mergeForward(ctx, tx, s, &before, record.ConflictCheckNotGreen, nil)
			})
			wantAsk := record.MergeForwardMessage{Role: claim.RoleImplementer, Claim: owner, Step: record.MergeForwardAsk,
				Repo: before.Repo, PullRequest: before.Number, Head: before.HeadSHA, Base: "main",
				Phase: phase.Implementing, Why: record.ConflictCheckNotGreen}
			repo := storedIssue(t, pool, key).GitHubRepo
			asks := mergeForwardMessages(t, pool)
			if !reflect.DeepEqual(effectiveRepos(asks, repo), []record.MergeForwardMessage{wantAsk}) {
				t.Fatalf("live task %s queued %+v, want only %+v", task, asks, wantAsk)
			}
			assertRetainedMergeDelivery(t, pool, engine, asks[0], true)
			before = ownTaskPullRequest(t, pool, task)
			if asked, open := record.OpenMergeForward(before); !open || asked.Withdrawn {
				t.Fatalf("task %s has no open ask to withdraw: %+v", task, before.MergeForward)
			}

			peer := seedRunAt(t, pool, key, 1, stepPlace(1).StepPlace(sibling),
				agentClaim(t, key, claim.Agent("impl-"+sibling)), record.RunEntry{Entry: 3}, stepClock.Add(time.Minute), true)
			reviseAfterNoticeAttemptEnds(t, pool, engine, task, sibling, false)
			assertTask(t, tasksOf(t, pool, engine, key), task, record.TaskRunning, stepPlace(1))
			assertImplementerStillRuns(t, pool, engine, peer)
			applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: key, Role: claim.RoleImplementer, Claim: peer.Claim, Launch: 2})

			wantWithdrawal := wantAsk
			wantWithdrawal.Step, wantWithdrawal.Phase = record.MergeForwardWithdrawn, phase.Reviewing
			messages := mergeForwardMessages(t, pool)
			if !reflect.DeepEqual(effectiveRepos(messages, repo), []record.MergeForwardMessage{wantAsk, wantWithdrawal}) {
				t.Fatalf("replacing task %s queued %+v, want its original ask and its withdrawal to %s, not to task %s",
					task, messages, owner, sibling)
			}
			assertRetainedMergeDelivery(t, pool, engine, messages[0], false)
			assertRetainedMergeDelivery(t, pool, engine, messages[1], true)
			want := *before.MergeForward
			want.Withdrawn = true
			if got := ownTaskPullRequest(t, pool, task).MergeForward; !reflect.DeepEqual(got, &want) {
				t.Fatalf("task %s's retained ask = %+v, want %+v", task, got, want)
			}
			if got := ownTaskPullRequest(t, pool, sibling); !reflect.DeepEqual(got, other) {
				t.Fatalf("task %s's pull request changed from %+v to %+v", sibling, other, got)
			}
		})
	}
}

// Leave the first notice queued across the plan change. Its exact pull request, head,
// and recorded addressee still exist, but its task no longer implements. The issue
// still displays implementing because the sibling's original run is open.
func TestARevokedTasksConflictNoticeDoesNotReachItsSibling(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, pair := range [][2]string{{"a", "b"}, {"b", "a"}} {
		task, sibling := pair[0], pair[1]
		t.Run(task+" revoked beside "+sibling, func(t *testing.T) {
			pool := migratedPool(t)
			engine := twoAgentTasks(t, pool, phase.Implementing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)
			var want []record.RoleMessage
			for _, id := range pair {
				pr := noticeIdentityPullRequest(t, pool, id)
				want = append(want, record.RoleMessage{
					Role: string(agentClaim(t, key, claim.Agent("impl-"+id))),
					Body: fmt.Sprintf("Pull request https://github.com/%s/pull/%d at %s conflicts with main. No merge forward request is open.",
						pr.Repo, pr.Number, pr.HeadSHA),
					Conflict: &record.ConflictDelivery{Generation: 1, Phase: phase.Implementing, Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA},
				})
				onTask(t, pool, engine, key, id, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					return engine.tellConfirmedConflict(ctx, tx, s, &pr)
				})
			}
			readQueued := func() []record.RoleMessage {
				t.Helper()
				var messages []record.RoleMessage
				for _, row := range queuedRows(t, pool) {
					if msg, ok := row.payload.(record.RoleMessage); ok && msg.Conflict != nil {
						if row.issue != key {
							t.Fatalf("conflict notice %+v queued on %s, want %s", msg, row.issue, key)
						}
						messages = append(messages, msg)
					}
				}
				if !reflect.DeepEqual(messages, want) {
					t.Fatalf("queued conflict notices = %+v, want the two task-local notices %+v", messages, want)
				}
				return messages
			}
			rows := readQueued()
			assertConflictRecipient(t, pool, engine, rows[0], claim.Token(rows[0].Role), true)
			assertConflictRecipient(t, pool, engine, rows[0], claim.Token(rows[1].Role), false)
			assertConflictRecipient(t, pool, engine, rows[1], claim.Token(rows[1].Role), true)

			peer := openRunOfScope(t, pool, engine, key, sibling, stepPlace(1))
			reviseAfterNoticeAttemptEnds(t, pool, engine, task, sibling, true)
			assertTask(t, tasksOf(t, pool, engine, key), task, record.TaskWaiting, record.TaskPlace{})
			if got := openRunOfScope(t, pool, engine, key, sibling, stepPlace(1)); got != peer {
				t.Fatalf("task %s's open run changed from %+v to %+v", sibling, peer, got)
			}
			if got := storedIssue(t, pool, key).Phase; got != phase.Implementing {
				t.Fatalf("issue phase = %s, want implementing while task %s runs", got, sibling)
			}
			if pr := ownTaskPullRequest(t, pool, task); pr.Number != rows[0].Conflict.Number ||
				pr.HeadSHA != rows[0].Conflict.Head || pr.ConflictNotice == nil || pr.ConflictNotice.Owner != claim.Token(rows[0].Role) {
				t.Fatalf("task %s no longer records the original notice on its own pull request: %+v", task, pr)
			}
			rows = readQueued()
			assertConflictRecipient(t, pool, engine, rows[0], claim.Token(rows[0].Role), false)
			assertConflictRecipient(t, pool, engine, rows[0], claim.Token(rows[1].Role), false)
			assertConflictRecipient(t, pool, engine, rows[1], claim.Token(rows[1].Role), true)
		})
	}
}

// Seed the records that the plan revision reads after cancellation. The old plan
// cannot replace a running task. End only the exact run and leave its pull request,
// branch and queued messages intact. Then register the new plan through intake.
func reviseAfterNoticeAttemptEnds(t *testing.T, pool *pgxpool.Pool, engine *Engine, task, sibling string, wait bool) {
	t.Helper()
	const key = "LEGION-208"
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		ended, ok, err := engine.store.EndRun(ctx, tx, s.run, "")
		if err != nil {
			return err
		}
		if !ok || ended.Ref.Task() != s.taskID || ended.Role != claim.RoleImplementer {
			t.Fatalf("ended run %+v (found %t), want only task %s's implementer", ended, ok, task)
		}
		return engine.store.MoveTask(ctx, tx, s.taskID, record.TaskPlace{}, record.TaskWaiting)
	})
	needs, mergeNeeds := []string(nil), []string{"a", "b"}
	if wait {
		needs, mergeNeeds = []string{sibling}, []string{task}
	}
	applyRefusingNothing(t, pool, engine, laterVersion(t, key, 1, 2,
		keyed(t, task, "", []string{"reviewer"}, needs...),
		keyed(t, sibling, "", []string{"implementer", "tester", "reviewer"}),
		keyed(t, "c", "", []string{"implementer"}, mergeNeeds...)))
	stored := planStandingOf(t, pool, engine, key, 1).plan
	if stored.Version.Version != 2 || len(stored.Steps[task]) != 1 || stored.Steps[task][0].Role != "reviewer" {
		t.Fatalf("task %s's plan is version %d with steps %+v, want version 2 with only its reviewer", task, stored.Version.Version, stored.Steps[task])
	}
}

func assertImplementerStillRuns(t *testing.T, pool *pgxpool.Pool, engine *Engine, want record.Run) {
	t.Helper()
	onTask(t, pool, engine, want.Ref.Issue(), want.Ref.Place().Task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		run, found, err := engine.store.Run(ctx, tx, want.Ref)
		if err != nil {
			return err
		}
		if !found || s.run != want.Ref || run.Mark != record.RunOpen || run.Claim != want.Claim ||
			run.Role != claim.RoleImplementer || s.standsAt() != phase.Implementing {
			t.Fatalf("sibling's implementer is no longer running at its original entry: %+v", run)
		}
		return nil
	})
}

func assertRetainedMergeDelivery(t *testing.T, pool *pgxpool.Pool, engine *Engine, msg record.MergeForwardMessage, deliver bool) {
	t.Helper()
	const key = "LEGION-208"
	seedRecord(t, pool, func(tx pgx.Tx) error {
		issue, pr, left, err := MergeForwardAt(t.Context(), engine.store, tx, engine.Deployment(), key, msg)
		if err != nil {
			return err
		}
		if issue == nil || pr == nil || pr.Number != msg.PullRequest || pr.HeadSHA != msg.Head || pr.Repo != msg.RepoOf(issue.GitHubRepo) ||
			(left == "") != deliver {
			t.Fatalf("merge-forward fence for %+v returned pull request %+v and reason %q, want delivery=%t on the named pull request", msg, pr, left, deliver)
		}
		return nil
	})
}

func assertConflictRecipient(t *testing.T, pool *pgxpool.Pool, engine *Engine, msg record.RoleMessage, to claim.Token, deliver bool) {
	t.Helper()
	const key = "LEGION-208"
	seedRecord(t, pool, func(tx pgx.Tx) error {
		issue, pr, err := ConflictNoticeAt(t.Context(), engine.store, tx, key, *msg.Conflict, to)
		if err != nil {
			return err
		}
		if !deliver {
			if issue != nil || pr != nil {
				t.Fatalf("conflict notice %+v became deliverable to %s, want no delivery", *msg.Conflict, to)
			}
			return nil
		}
		if issue == nil || issue.Key != key || pr == nil || pr.Repo != msg.Conflict.Repo ||
			pr.Number != msg.Conflict.Number || pr.HeadSHA != msg.Conflict.Head || record.ConflictNotice(pr) != msg.Body {
			t.Fatalf("live claim %s received the wrong conflict notice: issue %+v, pull request %+v, want %q", to, issue, pr, msg.Body)
		}
		return nil
	})
}

func noticeIdentityPullRequest(t *testing.T, pool *pgxpool.Pool, task string) record.PullRequest {
	t.Helper()
	pr := ownTaskPullRequest(t, pool, task)
	wantNumber, wantHead := 42, ownTaskHeadA
	if task == "b" {
		wantNumber, wantHead = 45, ownTaskHeadB
	}
	if pr.Task != task || pr.Repo != "sjawhar/legion" || pr.Number != wantNumber || pr.HeadSHA != wantHead {
		t.Fatalf("task %s's pull request = %+v, want sjawhar/legion#%d at %s", task, pr, wantNumber, wantHead)
	}
	return pr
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
					if _, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, task)); err != nil {
						return err
					}
					if err := records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, task), stepPlace(1), record.TaskRunning); err != nil {
						return err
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
				return records.PutPlan(t.Context(), tx, version, stored.Tasks, steps)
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
