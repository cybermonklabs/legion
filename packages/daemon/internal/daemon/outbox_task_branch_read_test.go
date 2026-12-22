package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// taskBranchReadRows is the id of each task_branch_read row of task e the outbox holds for
// taskBranchIssue, oldest first.
func taskBranchReadRows(t *testing.T, rig *taskBranchRig) []int64 {
	t.Helper()
	var ids []int64
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id from outbox where issue = $1 and kind = $2 and payload->>'task' = 'e' order by id`,
			taskBranchIssue.Key, string(record.OutboxKindTaskBranchRead))
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		return err
	}); err != nil {
		t.Fatalf("read the task branch reads of %s: %v", taskBranchIssue.Key, err)
	}
	return ids
}

// readRowAfterReport takes the report of e's merger (atMergeWithNoPullRequest, reportMerge) and
// answers the one read of e's branch that report asked, failing the test unless the report left the
// issue in merging with exactly that one read queued.
func readRowAfterReport(t *testing.T, rig *taskBranchRig, merger record.Run) int64 {
	t.Helper()
	reportMerge(t, rig, merger)
	stillMerging(t, rig, "the merger's report of e, whose branch no read cleared")
	reads := taskBranchReadRows(t, rig)
	if len(reads) != 1 {
		t.Fatalf("after the merger's report the outbox holds the reads %v of e's branch; want the one the report asked", reads)
	}
	return reads[0]
}

// githubWrites points the executor at the fake GitHub and keeps each request sent to it that would
// write a Git ref, a merge or a pull request (any method but GET and HEAD on a path of /git/,
// /merges or /pulls), as "<method> <path>". It answers the writes kept so far, oldest first.
func githubWrites(t *testing.T, rig *taskBranchRig) func() []string {
	t.Helper()
	var mu sync.Mutex
	var writes []string
	rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet && r.Method != http.MethodHead &&
			(strings.Contains(r.URL.Path, "/git/") || strings.Contains(r.URL.Path, "/merges") || strings.Contains(r.URL.Path, "/pulls")) {
			mu.Lock()
			writes = append(writes, r.Method+" "+r.URL.Path)
			mu.Unlock()
		}
		return false
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(writes)
	}
}

// branchAheadHeadOf is the head at which the last read of task's branch found it holding commits
// its base lacks (plan_tasks.branch_ahead_head), "" for none.
func branchAheadHeadOf(t *testing.T, rig *taskBranchRig, task string) string {
	t.Helper()
	var head string
	if err := rig.pool.QueryRow(context.Background(), `select branch_ahead_head from plan_tasks where issue = $1 and generation = $2 and task = $3`,
		taskBranchIssue.Key, int64(taskBranchIssue.Generation), task).Scan(&head); err != nil {
		t.Fatalf("read the head at which task %s's branch was read ahead: %v", task, err)
	}
	return head
}

// branchAheadTold is how many role messages to claim and how many pull-request-missing notices to
// the owner the outbox holds for taskBranchIssue whose words are words.
func branchAheadTold(t *testing.T, rig *taskBranchRig, to record.Run, words string) (toMerger, toOwner int) {
	t.Helper()
	for _, body := range roleMessageBodiesTo(t, rig, to.Claim) {
		if body == words {
			toMerger++
		}
	}
	for _, notice := range noticesOfKind(t, rig.pool, taskBranchIssue.Key, record.NoticeKind("pull-request-missing")) {
		if notice.Reason == words {
			toOwner++
		}
	}
	return toMerger, toOwner
}

// The read of the branch of e, the task that merges with no pull request of its own
// (atMergeWithNoPullRequest), which its merger's report asks (record.TaskBranchRead), reads the head
// GitHub holds for e's branch and compares main with it, once, and writes nothing to GitHub: the
// daemon writes no Git ref, merge or pull request (R12 of dispatch://INFRA-3570).
//   - "a commit ahead of main": a commit main lacks lands on e's branch at h, and no push of it is
//     heard. The read applies its answer as ahead at h: e's branch is heard and read ahead at h and
//     read clear nowhere, the issue stands in merging with e running at its merge, and no read of
//     the branch is asked again. The workflow core tells e's merger in one role message, and the
//     owner in one pull-request-missing notice, the same words: e's branch holds commits main
//     lacks, and its pull request is to be opened onto main and merged. A second read at h tells
//     nobody and asks no read. Then e's merger opens that pull request on GitHub, as an agent opens
//     one, and GitHub's opened of it is applied: it is e's own, open at h, e's merger is told to
//     merge it (the workflow core's atMergePull), and the merge waits for it in merging.
//   - "control: nothing ahead of main": e's branch holds nothing main lacks. The read applies its
//     answer with nothing ahead, which clears e's branch at the head it read, and the merge
//     finishes: the issue stands in verifying, e done at its merge; nobody is told of an ahead
//     branch.
//
// In both, the fake GitHub sees no write from the daemon. The faults it catches: a read that opens
// or adopts a pull request itself (a daemon write, refused by R12); one that asks the read again at
// once (a loop of reads of GitHub) or tells nobody, so the merge waits with no next move; one that
// tells at every read; and a read that finds nothing ahead where a commit is ahead, which loses that
// commit, or one ahead where none is, which leaves the merge waiting.
func TestATaskBranchReadAnswersWhetherTheBranchHoldsWorkMainLacks(t *testing.T) {
	t.Parallel()
	t.Run("a commit ahead of main", func(t *testing.T) {
		t.Parallel()
		rig, merger := atMergeWithNoPullRequest(t)
		writes := githubWrites(t, rig)
		branch := rig.branch(t, "e")
		head := rig.github.Commit(t, branch, map[string]string{"late.txt": "late work\n"}, "e: work landed after its join")
		words := "The branch " + branch + " holds commits main lacks, and task e has no pull request of its own. " +
			"Open the pull request of that branch onto main and merge it; the merge of e finishes when that pull request merges."
		read := readRowAfterReport(t, rig, merger)
		if err := rig.execute(read); err != nil {
			t.Fatalf("the read of e's branch answered %v; want it finished", err)
		}
		if got := writes(); len(got) != 0 {
			t.Errorf("the daemon sent GitHub the writes %v during the read of e's branch; want none", got)
		}
		if pulls := rig.github.PullRequests(); len(pulls) != 0 {
			t.Errorf("after the read GitHub holds the pull requests %+v; want none: the daemon opens no pull request", pulls)
		}
		stillMerging(t, rig, "the read of e's branch, which holds a commit main lacks")
		if reads := taskBranchReadRows(t, rig); len(reads) != 0 {
			t.Errorf("after the read ahead of main the outbox holds the reads %v of e's branch; want none", reads)
		}
		if m, o := branchAheadTold(t, rig, merger, words); m != 1 || o != 1 {
			t.Errorf("after the read ahead of main e's merger %s was told %d times and the owner %d times %q; want each once", merger.Claim, m, o, words)
		}
		if e := rig.task(t, "e"); e.BranchHead != head || e.BranchReadHead != "" {
			t.Errorf("after the read ahead of main e's branch is heard at %q and read clear at %q; want heard at %s, clear nowhere", e.BranchHead, e.BranchReadHead, head)
		}
		if ahead := branchAheadHeadOf(t, rig, "e"); ahead != head {
			t.Errorf("after the read ahead of main e's branch is read ahead at %q; want %s", ahead, head)
		}

		applyFrom(t, rig, "outbox", "task-branch-read:again", intake.TaskBranchRead{Issue: taskBranchIssue.Key, Generation: taskBranchIssue.Generation,
			Task: "e", Head: head, Heard: head, Ahead: true})
		if m, o := branchAheadTold(t, rig, merger, words); m != 1 || o != 1 {
			t.Errorf("after a second read ahead at %s e's merger was told %d times and the owner %d times; want each once, the first read's", head, m, o)
		}
		if reads := taskBranchReadRows(t, rig); len(reads) != 0 {
			t.Errorf("after a second read ahead the outbox holds the reads %v of e's branch; want none", reads)
		}
		stillMerging(t, rig, "a second read of e's branch ahead at the same head")
		if got := writes(); len(got) != 0 {
			t.Errorf("the daemon sent GitHub the writes %v; want none", got)
		}

		client := githubrest.Client{Token: "test", API: githubrest.RepositoryAPI(rig.runner.githubAPI, ghrepo.MustParse("acme/widgets"))}
		if err := client.Post(context.Background(), "/pulls", map[string]string{"title": "LEGION-208: e", "head": branch, "base": "main",
			"body": "Opened by e's merger.\n\nDispatch: LEGION-208"}, nil); err != nil {
			t.Fatalf("e's merger opens the pull request of %s on GitHub: %v", branch, err)
		}
		pulls := rig.github.PullRequests()
		if len(pulls) != 1 || pulls[0].Head != branch || pulls[0].Base != "main" {
			t.Fatalf("after e's merger opened it GitHub holds the pull requests %+v; want one of %s onto main", pulls, branch)
		}
		applyAsGitHub(t, rig, "opened-e", intake.PullRequestOpened{Repo: taskBranchIssue.Repo, Number: pulls[0].Number, Branch: branch,
			Base: "main", HeadSHA: head, UpdatedAt: time.Now()})
		own := ownPullOfTask(t, rig, "e")
		if own == nil || own.Number != pulls[0].Number || own.State != record.PullRequestOpen || own.HeadSHA != head {
			t.Fatalf("task e's own pull request after GitHub's opened = %+v; want #%d open at %s", own, pulls[0].Number, head)
		}
		name := fmt.Sprintf("%s#%d", taskBranchIssue.Repo, pulls[0].Number)
		if told := roleMessageBodiesTo(t, rig, merger.Claim); !slices.ContainsFunc(told, func(body string) bool { return strings.Contains(body, name) }) {
			t.Errorf("e's merger %s was told %q after its pull request opened; want it told to merge %s", merger.Claim, told, name)
		}
		stillMerging(t, rig, "the open of e's pull request by its merger")
		if got := writes(); len(got) != 1 || !strings.HasPrefix(got[0], "POST ") || !strings.HasSuffix(got[0], "/repos/acme/widgets/pulls") {
			t.Errorf("the writes GitHub saw are %v; want the merger's open of e's pull request alone", got)
		}
	})
	t.Run("control: nothing ahead of main", func(t *testing.T) {
		t.Parallel()
		rig, merger := atMergeWithNoPullRequest(t)
		writes := githubWrites(t, rig)
		read := readRowAfterReport(t, rig, merger)
		head := rig.github.Head(t, rig.branch(t, "e"))
		if err := rig.execute(read); err != nil {
			t.Fatalf("the read of e's branch answered %v; want it finished", err)
		}
		mergeFinished(t, rig, "the read of e's branch, which holds nothing main lacks")
		if e := rig.task(t, "e"); e.BranchReadHead != head || e.BranchHead != head {
			t.Fatalf("after the read e's branch is heard at %q and read clear at %q; want both %s, the head the read found", e.BranchHead, e.BranchReadHead, head)
		}
		if ahead := branchAheadHeadOf(t, rig, "e"); ahead != "" {
			t.Errorf("after the read e's branch is read ahead at %q; want nowhere", ahead)
		}
		if pulls := rig.github.PullRequests(); len(pulls) != 0 {
			t.Fatalf("the read opened the pull requests %+v; want none: e's branch holds nothing main lacks", pulls)
		}
		if got := writes(); len(got) != 0 {
			t.Errorf("the daemon sent GitHub the writes %v; want none", got)
		}
		if reads := taskBranchReadRows(t, rig); len(reads) != 0 {
			t.Fatalf("after the read the outbox still holds the reads %v of e's branch; want none", reads)
		}
		if notices := noticesOfKind(t, rig.pool, taskBranchIssue.Key, record.NoticeKind("pull-request-missing")); len(notices) != 0 {
			t.Errorf("after the read the owner is told %+v; want nothing of an ahead branch", notices)
		}
	})
}

// The record heard a head of e's branch (a push of it applied) that the head GitHub holds for the
// branch does not hold: a commit on main, which is no commit of e's branch. The read finds GitHub's
// head does not hold the head heard, so it reads nothing more and waits to read again
// (wait.ErrWaiting), clearing nothing and opening nothing; the row stays queued. Once the push of
// GitHub's head is heard, the read runs again and clears the branch, and the merge finishes. The
// fault it catches is a read that answers for a head older than the one heard, which the workflow
// would refuse, so the merge would wait for a read nobody asks again.
func TestATaskBranchReadOfAHeadThatDoesNotHoldTheHeadHeardReadsAgain(t *testing.T) {
	t.Parallel()
	rig, merger := atMergeWithNoPullRequest(t)
	branch := rig.branch(t, "e")
	head := rig.github.Head(t, branch)
	elsewhere := rig.github.Commit(t, "main", map[string]string{"main.txt": "main moved\n"}, "main moved")
	applyAsGitHub(t, rig, "push-elsewhere", intake.Push{Repo: taskBranchIssue.Repo, Branch: branch, Before: head, After: elsewhere,
		Pusher: "legion-implement[bot]", Sender: "legion-implement[bot]"})
	if e := rig.task(t, "e"); e.BranchHead != elsewhere {
		t.Fatalf("premise: after the push e's branch is heard at %q; want %s", e.BranchHead, elsewhere)
	}
	read := readRowAfterReport(t, rig, merger)
	if err := rig.execute(read); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the read of e's branch, whose head on GitHub does not hold the head heard, answered %v; want it to wait and read again", err)
	}
	stillMerging(t, rig, "a read of e's branch that waits to read again")
	if pulls := rig.github.PullRequests(); len(pulls) != 0 {
		t.Fatalf("the waiting read opened the pull requests %+v; want none", pulls)
	}
	if e := rig.task(t, "e"); e.BranchReadHead != "" {
		t.Fatalf("after the waiting read e's branch is read clear at %q; want nowhere", e.BranchReadHead)
	}
	if reads := taskBranchReadRows(t, rig); len(reads) != 1 || reads[0] != read {
		t.Fatalf("after the waiting read the outbox holds the reads %v of e's branch; want row %d alone, queued to read again", reads, read)
	}
	applyAsGitHub(t, rig, "push-back", intake.Push{Repo: taskBranchIssue.Repo, Branch: branch, Before: elsewhere, After: head,
		Pusher: "legion-implement[bot]", Sender: "legion-implement[bot]"})
	if err := rig.execute(read); err != nil {
		t.Fatalf("the read of e's branch once its head is heard answered %v; want it finished", err)
	}
	mergeFinished(t, rig, "the read of e's branch once GitHub's head was heard")
}

// applyAsGitHub applies fact under id through the rig's handlers, the real workflow engine, as the
// intake applies a GitHub event, and fails the test on an error or a refusal.
func applyAsGitHub(t *testing.T, rig *taskBranchRig, id string, fact intake.Fact) {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), rig.pool, "github", id, fact, rig.runner.handlers...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s: refusal %+v, error %v", id, result.Refusal, err)
	}
}

// ownPullOfTask is task's own pull request as the record ranks it (record.Store.PullRequestRowOfTask),
// nil for none.
func ownPullOfTask(t *testing.T, rig *taskBranchRig, task string) *record.PullRequest {
	t.Helper()
	var own *record.PullRequest
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		own, err = rig.records.PullRequestRowOfTask(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, taskBranchIssue.Generation, task))
		return err
	}); err != nil {
		t.Fatalf("read task %s's own pull request: %v", task, err)
	}
	return own
}
