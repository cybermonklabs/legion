package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

// pullOn is the pull request of CAPTURE-1 on branch as the record holds it, the row of that
// branch.
func pullOn(t *testing.T, pool *store.Pool, branch string) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = record.NewStore().PullRequestOnBranch(ctx, tx, "CAPTURE-1", branch)
		return err
	}); err != nil || pr == nil {
		t.Fatalf("read the pull request of CAPTURE-1 on %s: %+v, %v", branch, pr, err)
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

// A merge-state read is of the pull request whose fact asked for it, by its issue and its branch
// (the engine's Config.ReadMergeState and workflow.BaseRead, the daemon's mergeTarget), and reads
// that pull request's own row (issueRecordOnBranch), so two pull requests of one issue are each
// read, answered and read again on their own. CAPTURE-1's tasks a and b each have a pull request
// open on main at a head of its own, a's #86 at head-a on legion/CAPTURE-1 and b's #87 at head-b on
// legion/CAPTURE-1.b, and b's step is the one the implementer's latest row runs
// (seedTwoTasksOnMain). The reads are asked as the engine asks them, by a fact applied through the
// runtime's engine, whose merge-state reads are built as the daemon's are (readRuntime,
// buildMergeStateReads).
//
// A synchronize of a's #86 to head-a2 owes a read of #86 (workflow's askMergeState): the ladder
// reads #86 alone and records GitHub's `behind` on a's row at head-a2, and leaves b's row as it
// was: clean, and never read.
//
// A push onto main owes a read of both (workflow's basePush, queueBaseMergeStates): the batch
// holds them as two places and asks GitHub for both in one query. GitHub answers a's #86
// `unknown`, so a's climb reads it again, alone, and b's #87 `behind`, so b leaves the batch after
// its one read; a's second read answers `unstable`, and the batch ends.
//
// A first read that finds b's #87 conflicting queues its second read, which GitHub answers
// `unknown` at each of its attempts (runSecondReadOut on the read rig of #87, newReadRigOn): its
// last attempt hands #87 to the reads after it under #87's own target (conflictConfirm,
// mergeTargetOf), and they read #87 again and record GitHub's `clean` on b's row. #86 is never
// read, and a's row stays as it was.
//
// The faults it catches are a read keyed by its issue alone, and a read that selects its pull
// request from the issue rather than from the branch that asked. With the branch dropped from the
// key (queueMergeState, or queueBaseMergeStates, keying the read by mergeTarget{issue: ...} alone,
// or the daemon's wiring of the engine's read of one pull request dropping it on its way to
// queueMergeState, buildMergeStateReads), a's read, and the batch's two places, are one read of the
// row of no branch, which CAPTURE-1 has none of: GitHub is asked nothing and a's row holds no
// answer. Reading issueRecordSelectedTask instead of the branch's record also reads nothing, since
// neither of the two tasks is the one task that merges. With the engine naming the pull request by
// its issue alone (askMergeState or basePush asking with no branch), the reads are of no branch's
// row again. With the second read's follow keyed by the issue's own branch (conflictConfirm
// naming the target claim.IssueBranch in place of mergeTargetOf), the reads after it hold a's
// target at b's head, which a's row is not at: they end without a read, and #87 is never read
// again. With the queue of the bases owed a batch left unbuilt (buildMergeStateReads), neither the
// push's batch nor the follow reads anything.
func TestTwoPullRequestsOfOneIssueAreEachReadAnsweredAndReadAgainOnTheirOwn(t *testing.T) {
	t.Parallel()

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
				number, branch, head = 86, "legion/CAPTURE-1", "head-a2"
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

		applyFact(t, pool, "github", "synchronize-a", intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1",
			Before: "head-a", HeadSHA: "head-a2"}, w.handlers...)
		testwait.Eventually(t, "the ladder of a's pull request to end", func() bool { return mergeReadsSettled(w) })
		mu.Lock()
		readA, readB := read[86], read[87]
		mu.Unlock()
		if readA != 1 || readB != 0 {
			t.Fatalf("the read asked for a's pull request read a's #86 %d times and b's #87 %d times, want #86 once and #87 never", readA, readB)
		}
		if pr := pullOn(t, pool, "legion/CAPTURE-1"); pr.MergeState != record.MergeStateBehind || pr.HeadSHA != "head-a2" {
			t.Fatalf("a's #86 holds %s at %s, want GitHub's behind at head-a2", pr.MergeState, pr.HeadSHA)
		}
		if pr := pullOn(t, pool, "legion/CAPTURE-1.b"); pr.MergeState != record.MergeStateClean || !pr.StateReadAt.IsZero() {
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

		pushOntoMain(t, pool, rig.w, "main-2")
		testwait.Eventually(t, "the batch of main to end", func() bool { return mergeReadsSettled(rig.w) })
		if asked := rig.askedOf(); len(asked) != 2 || !slices.Equal(asked[0], []int{86, 87}) || !slices.Equal(asked[1], []int{86}) {
			t.Fatalf("the batch asked GitHub for %v, want [86 87] and then a's [86] alone: both read at once, and a read again after its unknown", asked)
		}
		if pr := pullOn(t, pool, "legion/CAPTURE-1"); pr.MergeState != record.MergeStateUnstable || pr.Mergeability != record.MergeabilityMergeable {
			t.Fatalf("a's #86 holds %s/%s, want its second read's MERGEABLE/unstable", pr.Mergeability, pr.MergeState)
		}
		if pr := pullOn(t, pool, "legion/CAPTURE-1.b"); pr.MergeState != record.MergeStateBehind || pr.Mergeability != record.MergeabilityMergeable {
			t.Fatalf("b's #87 holds %s/%s, want its one read's MERGEABLE/behind", pr.Mergeability, pr.MergeState)
		}
	})

	t.Run("a second read of b's pull request that reads no answer hands b's to the reads after it, which read b's again", func(t *testing.T) {
		t.Parallel()
		const pullB = `{"number":87,"state":"open","base":{"ref":"main","sha":"` + answeredBase + `"},"head":{"ref":"legion/CAPTURE-1.b","sha":"head-b"},`
		unknownB := pullAnswer{body: pullB + `"mergeable":null,"mergeable_state":"unknown"}`}
		cleanB := pullAnswer{body: pullB + `"mergeable":true,"mergeable_state":"clean"}`}
		rig := newReadRigOn(t, seedTwoTasksOnMain, openOn(87, "legion/CAPTURE-1.b", "head-b"), func(read int32) pullAnswer {
			if read <= mergeStateLadderReads {
				return unknownB
			}
			return cleanB
		})

		rig.runSecondReadOut(t)
		testwait.Eventually(t, "the reads after b's second read to end", func() bool { return mergeReadsSettled(rig.w) })
		follows, ends := rig.follows(t), loggedLines(t, rig.logs.String(), followEndLine)
		if reads, others := rig.reads.Load(), rig.others.Load(); reads != mergeStateLadderReads+1 || others != 0 || len(ends) != 0 ||
			len(follows) != 1 || follows[0]["branch"] != "legion/CAPTURE-1.b" || follows[0]["head"] != "head-b" {
			t.Fatalf("after b's second read GitHub was read %d times for #87 and %d times for another pull request, and the reads after it logged %v and ended %v; "+
				"want the second read's %d attempts and one read after them, of #87 on legion/CAPTURE-1.b at head-b, and no other pull request read",
				reads, others, follows, ends, mergeStateLadderReads)
		}
		if pr := pullOn(t, rig.pool, "legion/CAPTURE-1.b"); pr.MergeState != record.MergeStateClean || pr.ConflictRead != nil {
			t.Fatalf("b's #87 holds %s with first read %+v, want the read after the second read's clean and no first read", pr.MergeState, pr.ConflictRead)
		}
		if pr := pullOn(t, rig.pool, "legion/CAPTURE-1"); pr.MergeState != record.MergeStateClean || !pr.StateReadAt.IsZero() || pr.ConflictRead != nil {
			t.Fatalf("a's #86 holds %s read at %s with first read %+v, want it as it was: clean and never read", pr.MergeState, pr.StateReadAt, pr.ConflictRead)
		}
	})
}
