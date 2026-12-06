package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedTwoTasksOnMain records CAPTURE-1 in implementing with a plan of tasks a and b, neither
// needing the other, so both merge, each standing at its implementer's step, the steps named as
// record.NameAgents names them: a's implementer and reviewer for their roles, b's with no name. a
// took the issue's branch legion/CAPTURE-1 at its start and b legion/CAPTURE-1.b. The
// implementer's phases row runs b's step, so b holds the implementer's latest row. a's pull request
// #86 is open at head-a and b's #87 at head-b, both on main, GitHub's last read finding each
// MERGEABLE and clean.
func seedTwoTasksOnMain(t *testing.T, pool *store.Pool) {
	t.Helper()
	records := record.NewStore()
	v := record.PlanVersion{Issue: "CAPTURE-1", Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, id := range []string{"a", "b"} {
		tasks = append(tasks, record.PlanTask{Issue: "CAPTURE-1", Generation: 1, Task: id, PlanVersion: 1, BlockText: "Task " + id + ".", State: record.TaskWaiting})
		steps = append(steps,
			record.PlanStep{Issue: "CAPTURE-1", Generation: 1, Task: id, Position: 1, Role: "implementer", Type: "implementation"},
			record.PlanStep{Issue: "CAPTURE-1", Generation: 1, Task: id, Position: 2, Role: "reviewer", Type: "review"})
	}
	steps = record.NameAgents(nil, steps, nil)
	onMain := func(number int, branch, head string) record.PullRequest {
		pr := openOn(number, branch, head)
		pr.Base, pr.Mergeability, pr.MergeState = "main", record.MergeabilityMergeable, record.MergeStateClean
		return pr
	}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, record.Issue{Key: "CAPTURE-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "CAPTURE-1",
			Project: "CAPTURE", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(ctx, tx, "CAPTURE-1", 1, id); err != nil {
				return err
			}
			if err := records.MoveTask(ctx, tx, "CAPTURE-1", 1, id, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
				return err
			}
		}
		for _, pr := range []record.PullRequest{onMain(86, "legion/CAPTURE-1", "head-a"), onMain(87, "legion/CAPTURE-1.b", "head-b")} {
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleImplementer, Claim: "implement-claim", StepTask: "b", StepPlace: 1})
	}); err != nil {
		t.Fatalf("seed CAPTURE-1 and its tasks a and b: %v", err)
	}
}

// taskPull is the pull request of task of CAPTURE-1 as the record holds it.
func taskPull(t *testing.T, pool *store.Pool, task string) record.PullRequest {
	t.Helper()
	id, _ := record.TaskOf(task)
	var pr *record.PullRequest
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = record.NewStore().PullRequestOfTask(ctx, tx, "CAPTURE-1", id)
		return err
	}); err != nil || pr == nil {
		t.Fatalf("read task %s's pull request of CAPTURE-1: %+v, %v", task, pr, err)
	}
	return *pr
}

// mergeReadsSettled is whether w holds no merge-state read: none queued for a ladder, none whose
// ladder runs, and no base's batch. A request is queued (mergeStateQueued) until the reader marks
// its ladder running in the same step, and a climb hands its follow to a batch before its ladder
// is unmarked, so the reads settle only once every read asked for is over.
func mergeReadsSettled(w *workflowRuntime) bool {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	return len(w.mergeStateQueued) == 0 && len(w.mergeStateRunning) == 0 && len(w.baseReads) == 0
}

// A merge-state read is of the pull request that asked for it, by its issue and its task
// (mergeTarget), and reads that pull request's own record (targetRecord), so two pull requests of
// one issue are each read, answered and read again on their own. CAPTURE-1's tasks a and b each
// have a pull request open on main at a head of its own, a's #86 at head-a and b's #87 at head-b,
// and b's step is the one the implementer's latest row runs (seedTwoTasksOnMain).
//
// A read asked for a's pull request (queueMergeState with task a) reads #86 alone and records
// GitHub's `behind` on a's row, and leaves b's row as it was: clean, and never read.
//
// A push onto main owes a read of both (queueBaseMergeStates, a workflow.BaseRead of each with its
// own task): the batch holds them as two places and asks GitHub for both in one query. GitHub
// answers a's #86 `unknown`, so a's climb reads it again, alone, and b's #87 `behind`, so b leaves
// the batch after its one read; a's second read answers `unstable`, and the batch ends.
//
// The faults it catches are a read keyed by its issue alone, and a read that picks the task the
// implementer's latest row runs. With the task dropped from the key (queueMergeState, or
// queueBaseMergeStates, keying the read by mergeTarget{issue: ...} alone), a's read, and the
// batch's two places, are one read of the pull request that names no task, which CAPTURE-1 has
// none of: GitHub is asked nothing and a's row holds no answer. With the record read through
// issueRecordSelectedTask (targetRecord), a's read reads b's #87 and records b's answer on b's row,
// and the batch asks GitHub for #87 twice and never for #86.
func TestTwoPullRequestsOfOneIssueAreEachReadAnsweredAndReadAgainOnTheirOwn(t *testing.T) {
	t.Parallel()
	a, _ := record.TaskOf("a")
	b, _ := record.TaskOf("b")

	t.Run("a read asked for a's pull request reads a's and records its answer on a's row", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		seedTwoTasksOnMain(t, pool)
		var mu sync.Mutex
		read := map[int]int{}
		api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
			var number int
			var branch, head string
			switch r.URL.Path {
			case "/repos/acme/widgets/pulls/86":
				number, branch, head = 86, "legion/CAPTURE-1", "head-a"
			case "/repos/acme/widgets/pulls/87":
				number, branch, head = 87, "legion/CAPTURE-1.b", "head-b"
			default:
				http.NotFound(w, r)
				return
			}
			mu.Lock()
			read[number]++
			mu.Unlock()
			_, _ = fmt.Fprintf(w, `{"number":%d,"state":"open","base":{"ref":"main"},"head":{"ref":%q,"sha":%q},"mergeable":true,"mergeable_state":"behind","requested_reviewers":[],"requested_teams":[]}`,
				number, branch, head)
		}})
		w := readRuntime(pool, api, quietLogger())
		w.mergeStateRetry = readRigWait
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go w.readMergeStates(ctx)

		w.queueMergeState("CAPTURE-1", a)
		testwait.Eventually(t, "the ladder of a's pull request to end", func() bool { return mergeReadsSettled(w) })
		mu.Lock()
		readA, readB := read[86], read[87]
		mu.Unlock()
		if readA != 1 || readB != 0 {
			t.Fatalf("the read asked for a's pull request read a's #86 %d times and b's #87 %d times, want #86 once and #87 never", readA, readB)
		}
		if pr := taskPull(t, pool, "a"); pr.MergeState != record.MergeStateBehind || pr.HeadSHA != "head-a" {
			t.Fatalf("a's #86 holds %s at %s, want GitHub's behind at head-a", pr.MergeState, pr.HeadSHA)
		}
		if pr := taskPull(t, pool, "b"); pr.MergeState != record.MergeStateClean || !pr.StateReadAt.IsZero() {
			t.Fatalf("b's #87 holds %s read at %s, want it as it was: clean and never read", pr.MergeState, pr.StateReadAt)
		}
	})

	t.Run("a push onto main reads both and answers or reads again each on its own", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		seedTwoTasksOnMain(t, pool)
		var mu sync.Mutex
		readsOfA := 0
		rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
			var nodes []map[string]any
			for _, number := range asked {
				switch number {
				case 86:
					mu.Lock()
					readsOfA++
					first := readsOfA == 1
					mu.Unlock()
					if first {
						nodes = append(nodes, batchNode(86, "head-a", "UNKNOWN", "UNKNOWN"))
					} else {
						nodes = append(nodes, batchNode(86, "head-a", "MERGEABLE", "UNSTABLE"))
					}
				case 87:
					node := batchNode(87, "head-b", "MERGEABLE", "BEHIND")
					node["headRefName"] = "legion/CAPTURE-1.b"
					nodes = append(nodes, node)
				}
			}
			return http.StatusOK, batchAnswer(t, asked, nodes...)
		})

		rig.w.queueBaseMergeStates("acme/widgets", "main", []workflow.BaseRead{{Issue: "CAPTURE-1", Task: a}, {Issue: "CAPTURE-1", Task: b}})
		testwait.Eventually(t, "the batch of main to end", func() bool { return mergeReadsSettled(rig.w) })
		if asked := rig.askedOf(); len(asked) != 2 || !slices.Equal(asked[0], []int{86, 87}) || !slices.Equal(asked[1], []int{86}) {
			t.Fatalf("the batch asked GitHub for %v, want [86 87] and then a's [86] alone: both read at once, and a read again after its unknown", asked)
		}
		if pr := taskPull(t, pool, "a"); pr.MergeState != record.MergeStateUnstable || pr.Mergeability != record.MergeabilityMergeable {
			t.Fatalf("a's #86 holds %s/%s, want its second read's MERGEABLE/unstable", pr.Mergeability, pr.MergeState)
		}
		if pr := taskPull(t, pool, "b"); pr.MergeState != record.MergeStateBehind || pr.Mergeability != record.MergeabilityMergeable {
			t.Fatalf("b's #87 holds %s/%s, want its one read's MERGEABLE/behind", pr.Mergeability, pr.MergeState)
		}
	})
}

// Each read of an issue's records holds the pull request its caller asks for, on an issue of two
// tasks beside a pull request of no task. CAPTURE-1's tasks a and b hold a's #86 and b's #87, and
// b's step is the one the implementer's latest row runs (seedTwoTasksOnMain); #88 stands open on
// legion/CAPTURE-1.spike, a branch no task of the plan holds, so it names no task.
//
//   - The per-issue read of task a holds a's #86 (issuePullRequest, issueRecord).
//   - The per-issue read that names no task holds the implementer's b's #87
//     (issuePullRequestSelectedTask, issueRecordSelectedTask).
//   - A merge-state read holds its target's own pull request (targetRecord): a's #86 for task a,
//     and #88 for the zero task (issueRecordNamingNoTask).
//   - A failed start read of task a hands a's #86 to the reads of its base under a's own target,
//     and nothing under b's (startReadFailed).
//   - With a's #86 open on GitHub and none recorded, as a lost opened leaves it, the read of task a
//     applies its opened and reads it back as a's (issuePullRequestFromRecord).
//
// The fault it catches is a read that holds the pull request of a task its caller did not ask for.
// Its controls: issuePullRequest, the read back after the opened, or startReadFailed for a named
// task reading issueRecordSelectedTask, under which the first holds b's #87, the second holds
// nothing, since it reads back b's #87 and not the #86 the opened recorded, and the third hands b's
// #87 under b's target; issuePullRequestSelectedTask reading issueRecordNamingNoTask, under which
// it holds #88; issueRecordSelectedTask selecting by the reviewer's row, under which it holds
// nothing; issueRecord judging the zero task in place of the named one, under which the reads of
// task a hold nothing; and the read of the zero target, in targetRecord or in
// issueRecordNamingNoTask, selecting the task the record selects, under which it holds b's #87.
func TestEachReadOfAnIssuesRecordHoldsThePullRequestItIsAskedFor(t *testing.T) {
	t.Parallel()
	a, _ := record.TaskOf("a")
	b, _ := record.TaskOf("b")
	number := func(pr *record.PullRequest) int {
		if pr == nil {
			return 0
		}
		return pr.Number
	}

	t.Run("each read holds its own pull request among two tasks' and one of no task", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		seedTwoTasksOnMain(t, pool)
		spike := openOn(88, "legion/CAPTURE-1.spike", "head-x")
		spike.Base = "main"
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutPullRequest(ctx, tx, spike)
		}); err != nil {
			t.Fatalf("seed #88 on a branch no task holds: %v", err)
		}
		w := readRuntime(pool, "", quietLogger())
		ctx := context.Background()

		if pr, err := w.issuePullRequest(ctx, "CAPTURE-1", a); err != nil || number(pr) != 86 {
			t.Fatalf("the per-issue read of task a holds #%d, %v; want a's #86", number(pr), err)
		}
		if pr, err := w.issuePullRequestSelectedTask(ctx, "CAPTURE-1"); err != nil || number(pr) != 87 {
			t.Fatalf("the per-issue read that names no task holds #%d, %v; want b's #87, whose step the implementer's latest row runs", number(pr), err)
		}
		for _, want := range []struct {
			name   string
			target mergeTarget
			number int
		}{
			{"task a", mergeTarget{issue: "CAPTURE-1", task: a}, 86},
			{"the zero task", mergeTarget{issue: "CAPTURE-1"}, 88},
		} {
			recorded, err := w.targetRecord(ctx, want.target)
			if got := number(recorded.pullRequest()); err != nil || got != want.number {
				t.Fatalf("the merge-state read of %s holds #%d, %v; want #%d", want.name, got, err, want.number)
			}
		}

		w.startReadFailed(ctx, taskRead{issue: "CAPTURE-1", task: a})
		w.mergeStateMu.Lock()
		_, handedA := w.baseReadOf[mergeTarget{issue: "CAPTURE-1", task: a}]
		_, handedB := w.baseReadOf[mergeTarget{issue: "CAPTURE-1", task: b}]
		w.mergeStateMu.Unlock()
		if !handedA || handedB {
			t.Fatalf("the failed start read of task a handed a's target to its base's reads %t and b's %t, want a's alone", handedA, handedB)
		}
	})

	t.Run("the read of a task whose pull request GitHub shows open reads it back as that task's", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		seedTwoTasksOnMain(t, pool)
		if _, err := pool.Exec(context.Background(), "delete from pull_requests where issue = 'CAPTURE-1' and number = 86"); err != nil {
			t.Fatalf("leave a's #86 unrecorded, as a lost opened leaves it: %v", err)
		}
		var mu sync.Mutex
		var listed []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.EqualFold(r.URL.Path, "/repos/acme/widgets/pulls") || r.URL.Query().Get("state") != "open" {
				http.Error(w, "unexpected "+r.URL.Path, http.StatusNotFound)
				return
			}
			head := r.URL.Query().Get("head")
			mu.Lock()
			listed = append(listed, head)
			mu.Unlock()
			if head != "acme:legion/CAPTURE-1" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`[{"number":86,"state":"open","html_url":"https://github.com/acme/widgets/pull/86","body":"Dispatch: CAPTURE-1",` +
				`"base":{"ref":"main","repo":{"full_name":"acme/widgets"}},"head":{"ref":"legion/CAPTURE-1","sha":"head-a","repo":{"full_name":"acme/widgets"}},` +
				`"updated_at":"2026-11-23T01:00:00Z"}]`))
		}))
		t.Cleanup(server.Close)
		w := readRuntime(pool, server.URL, quietLogger())

		pr, err := w.issuePullRequest(context.Background(), "CAPTURE-1", a)
		mu.Lock()
		heads := append([]string(nil), listed...)
		mu.Unlock()
		if err != nil || number(pr) != 86 || pr.Task != "a" {
			t.Fatalf("the read of task a, with a's #86 open on GitHub and none recorded, holds %+v, %v after listing %v; want a's #86 as its opened recorded it", pr, err, heads)
		}
	})
}
