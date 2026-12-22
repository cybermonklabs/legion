package admit

import (
	"cmp"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// An orphan admitted again carries its run to its new generation (record.Store.CarryPlan,
// carried), and a task of that run whose step waited for its agent still starts, once, telling its
// worker what its start kept: b's tester step waited for its agent at generation 1, keeping a's
// report (record.WaitedStart), and the hand-over that admits the orphan again leaves no step of the
// new generation on that agent. After the hand-over and the admission pass it owes, b's tester has
// started once at generation 2, and its task carries the report b's start kept.
func TestAReadmittedOrphansTaskThatWaitedForItsAgentStartsOnceWithItsKeptReport(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child, repo, artifact = "LEGION-208", "LEGION-209", "acme/widgets", "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26"
	const kept = "The widget builds at 5c0ffee5 and its unit tests pass; the tester should run the integration suite."
	// The hand-over row stands only once the root's linger has ended: the linger's expiry writes it
	// (workflow's lingerExpired).
	until := fixedNow.Add(-time.Minute)
	parent := root
	version := record.PlanVersion{Issue: child, Generation: 1, Version: 1, ArtifactID: "artifact-plan-209", Source: record.PlanSourceOwner,
		GivenBy: "legion-legion-legion-208-architect", GivenAt: fixedNow.Add(-time.Hour)}
	tasks := []record.PlanTask{
		{Issue: child, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting},
		{Issue: child, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Test the widget.", Needs: []string{"a"}, Merges: true, State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: child, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: child, Generation: 1, Task: "b", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
	}
	pulls := []record.PullRequest{
		{Issue: child, Repo: repo, Number: 42, Branch: "legion/LEGION-209", HeadSHA: "head-a", Generation: 30, Snapshot: "a-settled", State: record.PullRequestOpen},
		{Issue: child, Repo: repo, Number: 43, Branch: "legion/LEGION-209.b", HeadSHA: "head-b", Generation: 40, Snapshot: "b-settled", State: record.PullRequestOpen},
	}
	inTx(t, pool, func(tx pgx.Tx) {
		for _, err := range []error{
			seedPut(ctx, tx, records, record.Issue{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
				Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
			recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: child, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
				Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "B", LastDispatchSeq: 1}),
			records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: artifact, LatestVersion: 2, ApprovedVersion: new(2)}),
			records.PutPlan(ctx, tx, version, tasks, steps),
			records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
		first := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		for i, pr := range pulls {
			id := tasks[i].Task
			if branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, child, 1, id)); err != nil || branch != pr.Branch {
				t.Fatalf("give task %s branch %q: %v; want %q", id, branch, err, pr.Branch)
			}
			state := record.TaskRunning
			if i == 0 {
				state = record.TaskDone
			}
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, child, 1, id), first, state); err != nil {
				t.Fatal(err)
			}
			pr.Run = &record.HeadRun{Anchor: record.Judgement{HeadSHA: pr.HeadSHA}}
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				t.Fatal(err)
			}
		}
		since := fixedNow.Add(-10 * time.Minute)
		if err := records.SetStepWait(ctx, tx, child, 1, "b", record.StepWaitAgent, &since); err != nil {
			t.Fatal(err)
		}
		if err := records.KeepWaitedStart(ctx, tx, child, 1, "b", record.WaitedStart{StepWaitFrom: phase.Implementing, StartReport: kept}); err != nil {
			t.Fatal(err)
		}
		stored, err := records.Issue(ctx, tx, child)
		if err != nil || stored == nil {
			t.Fatalf("read the child's seeded record: %+v, %v", stored, err)
		}
		if err := seedIssueAt(ctx, tx, records, *stored, phase.Testing); err != nil {
			t.Fatal(err)
		}
	})
	apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.updated",
		Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
	if got := issue(t, pool, child); got.Tree != child || got.Generation != 2 {
		t.Fatalf("handed-over child = %s generation %d, want its own tree at generation 2", got.Tree, got.Generation)
	}
	var starts []record.SuperviseRequest
	for _, e := range effects(t, pool) {
		if start, ok := e.payload.(record.SuperviseRequest); ok && e.issue == child && start.Op == "start" && start.PlanTask == "b" {
			starts = append(starts, start)
		}
	}
	if len(starts) != 1 {
		t.Fatalf("task b of re-admitted orphan %s started %d times: %+v; want once", child, len(starts), starts)
	}
	if start := starts[0]; start.Generation != 2 || start.Phase != phase.Testing || !strings.Contains(start.Task, kept) {
		t.Fatalf("task b of re-admitted orphan %s started at generation %d in %q with task %q; want generation 2 in testing, telling the report its start kept, %q",
			child, start.Generation, start.Phase, start.Task, kept)
	}
}

// A re-admitted orphan whose task b waits at its merge with stale steps (Reruns [2 3]) starts the
// first of them, the tester at place 2, once, told why it runs again: the reason its approval last
// reset, which the task's row keeps with its reruns (record.PlanTask.RerunWhy). The reviewer at
// place 3 waits for it. The carried wait on the merge row is the
// rerun's, so it starts no merger with the rerun's start (StartCarriedAgentWaits skips it). The
// promotion still brings back the merger of the merge b stands at (admit's startMidPhaseMembers,
// StartPromotedWorker) on its own resume task, as the core's entry into a merge with stale steps
// owes its merger and then the first rerun (core/workflow's enter, afterEntry): that merger holds,
// told hold at the new head, and it is the one told to merge once the stale steps pass
// (rerunPassed, tellMerger). The control is a merge wait with no rerun, whose one start is the
// merger told what its wait kept. A held rerun whose own pull request closed unmerged before the
// hand-over is not carried (record.Store.CarryPlan keeps reruns only for an open own pull request,
// whose row the re-admission's clear keeps), so the hand-over starts no stale step of b at all.
//
// Where #43 closed unmerged at its new head and #44 opened on the same branch before the hand-over
// (quality review of #11469, finding 1), #44 inherits neither #43's reruns nor #43's reason: its open
// is a reset of its own (core/workflow's resetForReplacement), which owes #44's review round joined
// with the stale tester, told that #44 replaced #43, and binds b's merge to #44. The carry keeps them
// for #44, the task's own open pull request, so the new generation starts the tester told why #44
// owes it, never the empty reason of #44's fresh row (the fault the deep review's probe caught at
// a85b3039: "Task b waits at its merge: ."), and #44's merger is told to hold.
func TestAReadmittedOrphanStartsOnlyTheFirstHeldRerunAtItsMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		reruns    []int64
		wantPhase phase.Phase
		wantRole  string
		wantTask  string
		// resumesMerger says the merger's resume of its own merge work may start beside the start
		// told wantTask; wantTold is what the merger of the merge's pull request (pull, #43 where 0)
		// was last told of the head.
		resumesMerger bool
		wantTold      string
		pull          int
		// closed closes #43 unmerged after the new head; replaced also opens #44 on the same branch;
		// carried is task b's reruns after the carry.
		closed, replaced bool
		carried          []int64
	}{
		{name: "a held tester rerun", reruns: []int64{2, 3}, wantPhase: phase.Testing, wantRole: "tester",
			wantTask: "Task b waits at its merge: the head changed without a forward merge of main.", resumesMerger: true, wantTold: "hold@head-after",
			carried: []int64{2, 3}},
		{name: "an ordinary merge wait", wantPhase: phase.Merging, wantRole: "merger", wantTask: "Merge the widget at the recorded head.",
			wantTold: "merge@head-before"},
		{name: "a held rerun of a pull request closed unmerged", reruns: []int64{2, 3}, closed: true},
		{name: "a held rerun whose closed pull request was replaced on its branch", reruns: []int64{2, 3}, replaced: true,
			wantPhase: phase.Testing, wantRole: "tester", resumesMerger: true, wantTold: "hold@head-after", pull: 44, carried: []int64{2, 3},
			wantTask: "Task b waits at its merge: pull request acme/widgets#44 replaced pull request acme/widgets#43 and holds no approval of its own."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			const root, child, repo = "LEGION-208", "LEGION-209", "acme/widgets"
			const branch = "legion/LEGION-209.b"
			oldRoot := record.Issue{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
				Tree: root, Project: testProject, Title: root, Phase: phase.Admitted, Generation: 1, Status: "in_progress"}
			member := record.Issue{Key: child, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: root, Parent: new(root),
				Project: testProject, Title: child, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "B", LastDispatchSeq: 1}
			version := record.PlanVersion{Issue: child, Generation: 1, Version: 1, ArtifactID: "artifact-plan-209", Source: record.PlanSourceOwner,
				GivenBy: "legion-legion-legion-208-architect", GivenAt: fixedNow.Add(-time.Hour)}
			first, merge := record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPlace{Kind: record.PlaceMerge}
			inTx(t, pool, func(tx pgx.Tx) {
				for _, err := range []error{
					seedPut(ctx, tx, records, oldRoot),
					recordtest.WriteIssue(ctx, tx, records, member),
					records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: "artifact-root", LatestVersion: 2, ApprovedVersion: new(2)}),
					records.PutPlan(ctx, tx, version, []record.PlanTask{
						{Issue: child, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Test the dependency.", State: record.TaskWaiting},
						{Issue: child, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Build the widget.", Needs: []string{"a"}, Merges: true, State: record.TaskWaiting},
					}, []record.PlanStep{
						{Issue: child, Generation: 1, Task: "a", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
						{Issue: child, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
						{Issue: child, Generation: 1, Task: "b", Position: 2, Role: "tester", Type: "testing", Agent: "tester"},
						{Issue: child, Generation: 1, Task: "b", Position: 3, Role: "reviewer", Type: "review", Agent: "reviewer"},
					}),
				} {
					if err != nil {
						t.Fatal(err)
					}
				}
				for _, id := range []string{"a", "b"} {
					if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, child, 1, id)); err != nil {
						t.Fatal(err)
					}
				}
				for _, err := range []error{
					records.MoveTask(ctx, tx, storedTaskID(t, tx, records, child, 1, "a"), first, record.TaskRunning),
					records.MoveTask(ctx, tx, storedTaskID(t, tx, records, child, 1, "b"), merge, record.TaskRunning),
					records.PutPullRequest(ctx, tx, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: branch, Base: "main", HeadSHA: "head-before",
						State: record.PullRequestOpen, Approval: &record.Approval{Yes: true, Head: "head-before", MergerTold: "merge@head-before"}}),
					seedIssueAt(ctx, tx, records, member, phase.Testing),
				} {
					if err != nil {
						t.Fatal(err)
					}
				}
			})
			if len(tc.reruns) != 0 {
				// a holds the tester agent when the new head makes both of b's passes stale: the new
				// head asks Dispatch whether only merges of main lead to it from the approved head, and
				// Dispatch answers that they do not.
				result, err := applyRankedFact(t, ctx, pool, "github", "new-head", intake.PullRequestSynchronized{
					Repo: repo, Number: 43, Before: "head-before", HeadSHA: "head-after", UpdatedAt: fixedNow,
				}, engine)
				if err != nil || result.Refusal != nil || result.Unspent {
					t.Fatalf("apply the new head: %+v, %v", result, err)
				}
				var read record.ForwardMergeRead
				inTx(t, pool, func(tx pgx.Tx) {
					pr, err := records.PullRequestRowByNumber(ctx, tx, repo, 43)
					if err != nil || pr == nil || pr.ForwardRead == nil || pr.ForwardRead.Answer != nil || pr.ForwardRead.From != "head-before" ||
						pr.ForwardRead.Head != "head-after" {
						t.Fatalf("after the new head #43 is %+v (%v), want Dispatch asked of the move from head-before to head-after", pr, err)
					}
					read = pr.ForwardRead.ForwardMergeRead
				})
				carries := false
				result, err = applyRankedFact(t, ctx, pool, "outbox", "carry-answer", intake.ForwardMergeComputed{Issue: child, Read: read,
					Answer: dispatch.ForwardMergeAnswer{Read: true, Base: "base-main", From: read.From, To: read.Head, BaseMergesOnly: &carries,
						ConflictMerges: []string{}}}, engine)
				if err != nil || result.Refusal != nil || result.Unspent {
					t.Fatalf("apply Dispatch's answer: %+v, %v", result, err)
				}
				var wait int
				if err := pool.QueryRow(ctx, `select count(*) from plan_tasks t join core_live_obligations o
					on o.issue = t.issue and o.generation = t.generation and o.episode = t.agent_wait_effect
					where t.issue = $1 and t.generation = 1 and t.task = 'b' and t.step_wait = 'agent'
					and o.core = 'workflow' and o.kind = 'start' and o.subject = $2`,
					child, child+"/b/2/tester/agent-wait").Scan(&wait); err != nil || wait != 1 {
					t.Fatalf("before the hand-over, b has %d live tester rerun waits (%v), want one", wait, err)
				}
			}
			if tc.replaced {
				// GitHub closed #43 unmerged at its new head, and #44 opened on the same branch at that
				// head, before the hand-over.
				inTx(t, pool, func(tx pgx.Tx) {
					if _, err := tx.Exec(ctx, `update pull_requests set state = 'closed' where lower(repo) = lower($1) and number = 43`, repo); err != nil {
						t.Fatal(err)
					}
				})
				result, err := applyRankedFact(t, ctx, pool, "github", "replacement-opened", intake.PullRequestOpened{
					Repo: repo, Number: 44, Branch: branch, Base: "main", HeadSHA: "head-after", UpdatedAt: fixedNow.Add(time.Second),
				}, engine)
				if err != nil || result.Refusal != nil || result.Unspent {
					t.Fatalf("apply the replacement's opened: %+v, %v", result, err)
				}
				inTx(t, pool, func(tx pgx.Tx) {
					stored, err := records.Plan(ctx, tx, child, 1)
					if err != nil {
						t.Fatal(err)
					}
					b, _ := stored.TaskOf("b")
					if !slices.Equal(b.Reruns, []int64{2, 3}) || b.MergePull != 44 || !strings.Contains(tc.wantTask, b.RerunWhy) || b.RerunWhy == "" {
						t.Fatalf("after #44 opened task b holds the reruns %v owed for %q on #%d, want [2 3] owed because #44 replaced #43, on #44",
							b.Reruns, b.RerunWhy, b.MergePull)
					}
				})
			}
			inTx(t, pool, func(tx pgx.Tx) {
				if len(tc.reruns) == 0 {
					if err := records.SetStepWait(ctx, tx, child, 1, "b", record.StepWaitAgent, &fixedNow); err != nil {
						t.Fatal(err)
					}
					if err := records.KeepWaitedStart(ctx, tx, child, 1, "b", record.WaitedStart{StepWaitFrom: phase.Reviewing, StartTask: tc.wantTask}); err != nil {
						t.Fatal(err)
					}
				}
				if tc.closed {
					// GitHub closed #43 unmerged at its new head while b still waited at its merge.
					if _, err := tx.Exec(ctx, `update pull_requests set state = 'closed' where lower(repo) = lower($1) and number = 43`, repo); err != nil {
						t.Fatal(err)
					}
				}
				// Remove the old occupant without applying an intervening fact that could release the wait.
				if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, child, 1, "a"), first, record.TaskDone); err != nil {
					t.Fatal(err)
				}
				current, err := records.Issue(ctx, tx, child)
				if err != nil || current == nil {
					t.Fatalf("read the task's issue before the hand-over: %+v, %v", current, err)
				}
				if err := seedIssueAt(ctx, tx, records, *current, phase.Merging); err != nil {
					t.Fatal(err)
				}
				until := fixedNow.Add(-time.Minute)
				oldRoot.Phase, oldRoot.Status, oldRoot.LingerUntil = phase.Done, "done", &until
				if err := seedPut(ctx, tx, records, oldRoot); err != nil {
					t.Fatal(err)
				}
				if err := records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}); err != nil {
					t.Fatal(err)
				}
			})

			apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.updated",
				Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
			if got := issue(t, pool, child); got.Tree != child || got.Generation != 2 {
				t.Fatalf("handed-over child = %s generation %d, want its own tree at generation 2", got.Tree, got.Generation)
			}
			var starts []record.SuperviseRequest
			for _, e := range effects(t, pool) {
				if start, ok := e.payload.(record.SuperviseRequest); ok && e.issue == child && start.Op == "start" && start.PlanTask == "b" && start.Generation == 2 {
					starts = append(starts, start)
				}
			}
			if tc.closed {
				for _, start := range starts {
					if start.Role == "tester" || start.Role == "reviewer" || strings.Contains(start.Task, "waits at its merge") {
						t.Fatalf("task b's generation 2 starts = %+v, want no stale step of b started for its closed pull request", starts)
					}
				}
			} else {
				var told, others []record.SuperviseRequest
				for _, start := range starts {
					if start.Phase == tc.wantPhase && string(start.Role) == tc.wantRole {
						told = append(told, start)
					} else {
						others = append(others, start)
					}
				}
				if len(told) != 1 || !strings.Contains(told[0].Task, tc.wantTask) {
					t.Fatalf("task b's generation 2 starts = %+v, want one %s in %s told %q", starts, tc.wantRole, tc.wantPhase, tc.wantTask)
				}
				// The rerun's words (core/workflow's rerunWords) belong to the rerun's start alone.
				for _, other := range others {
					if !tc.resumesMerger || len(others) > 1 || string(other.Role) != "merger" || other.Phase != phase.Merging ||
						strings.Contains(other.Task, "waits at its merge") {
						t.Fatalf("task b's generation 2 starts = %+v, want beside the %s told %q at most the merger's resume of its own merge work",
							starts, tc.wantRole, tc.wantTask)
					}
				}
			}
			inTx(t, pool, func(tx pgx.Tx) {
				stored, err := records.Plan(ctx, tx, child, 2)
				if err != nil {
					t.Fatal(err)
				}
				b, ok := stored.TaskOf("b")
				if !ok || b.Place != merge || b.StepWait != record.StepWaitNone || !slices.Equal(b.Reruns, tc.carried) {
					t.Fatalf("carried task b = %+v, want it still at the merge with no wait and reruns %v", b, tc.carried)
				}
				if len(tc.carried) > 0 && (b.MergePull != cmp.Or(tc.pull, 43) || b.RerunWhy == "" || !strings.Contains(tc.wantTask, b.RerunWhy)) {
					t.Fatalf("carried task b owes its reruns for %q on #%d, want the reason its start names on #%d", b.RerunWhy, b.MergePull, cmp.Or(tc.pull, 43))
				}
				if tc.closed {
					return
				}
				pr, err := records.PullRequestRowByNumber(ctx, tx, repo, cmp.Or(tc.pull, 43))
				if err != nil {
					t.Fatal(err)
				}
				if pr == nil || pr.Approval == nil || pr.Approval.MergerTold != tc.wantTold {
					t.Fatalf("the merger of carried task b was last told %+v, want %s", pr, tc.wantTold)
				}
			})
		})
	}
}
