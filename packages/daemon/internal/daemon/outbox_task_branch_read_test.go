package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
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

// The read of the branch of e, the task that merges with no pull request of its own
// (atMergeWithNoPullRequest), which its merger's report asks (record.TaskBranchRead), reads the head
// GitHub holds for e's branch and compares main with it:
//   - "nothing ahead of main": e's branch holds nothing main lacks. The read applies its answer
//     with nothing ahead (intake.TaskBranchRead), which clears e's branch at the head it read, and
//     the merge finishes: the issue stands in verifying, e done at its merge, and GitHub holds no
//     pull request.
//   - "a commit ahead of main": a commit main lacks lands on e's branch, and no push of it is heard.
//     The read opens e's pull request on GitHub, records it as e's own and applies its answer as
//     ahead, which clears nothing: the issue stands in merging, e running at its merge, its branch
//     read clear nowhere, and no read of it is asked again, since the pull request it recorded is
//     what ends the merge's wait (TestATaskBranchReadAheadRecordsTheTasksPullRequestAsItsOwn).
//
// The fault each case catches is the read answering the other way: a read that finds nothing ahead
// where a commit is ahead loses that commit, and one that finds a commit ahead where none is leaves
// the merge waiting for a pull request nobody opens.
func TestATaskBranchReadAnswersWhetherTheBranchHoldsWorkMainLacks(t *testing.T) {
	t.Parallel()
	t.Run("nothing ahead of main", func(t *testing.T) {
		t.Parallel()
		rig, merger := atMergeWithNoPullRequest(t)
		read := readRowAfterReport(t, rig, merger)
		head := rig.github.Head(t, rig.branch(t, "e"))
		if err := rig.execute(read); err != nil {
			t.Fatalf("the read of e's branch answered %v; want it finished", err)
		}
		mergeFinished(t, rig, "the read of e's branch, which holds nothing main lacks")
		if e := rig.task(t, "e"); e.BranchReadHead != head || e.BranchHead != head {
			t.Fatalf("after the read e's branch is heard at %q and read clear at %q; want both %s, the head the read found", e.BranchHead, e.BranchReadHead, head)
		}
		if pulls := rig.github.PullRequests(); len(pulls) != 0 {
			t.Fatalf("the read opened the pull requests %+v; want none: e's branch holds nothing main lacks", pulls)
		}
		if reads := taskBranchReadRows(t, rig); len(reads) != 0 {
			t.Fatalf("after the read the outbox still holds the reads %v of e's branch; want none", reads)
		}
	})
	t.Run("a commit ahead of main", func(t *testing.T) {
		t.Parallel()
		rig, merger := atMergeWithNoPullRequest(t)
		branch := rig.branch(t, "e")
		rig.github.Commit(t, branch, map[string]string{"late.txt": "late work\n"}, "e: work landed after its join")
		read := readRowAfterReport(t, rig, merger)
		if err := rig.execute(read); err != nil {
			t.Fatalf("the read of e's branch answered %v; want it finished", err)
		}
		stillMerging(t, rig, "the read of e's branch, which holds a commit main lacks")
		pulls := rig.github.PullRequests()
		if len(pulls) != 1 {
			t.Fatalf("the pull requests GitHub holds after the read = %+v; want the one the read opens for task e", pulls)
		}
		if wrong := legionPullRequest(pulls[0], "e", branch, "main"); wrong != "" {
			t.Fatalf("the pull request the read opened for task e = %+v: %s", pulls[0], wrong)
		}
		if e := rig.task(t, "e"); e.BranchReadHead != "" {
			t.Fatalf("after the read ahead of main e's branch is read clear at %q; want nowhere", e.BranchReadHead)
		}
		if reads := taskBranchReadRows(t, rig); len(reads) != 0 {
			t.Fatalf("after the read ahead of main the outbox holds the reads %v of e's branch; want none: the opened pull request ends the wait", reads)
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

// e, the task that merges, stands at its merge with no pull request of its own
// (atMergeWithNoPullRequest), and a commit main lacks lands on its branch at h, no push of it heard.
// Its merger reports, and the read of e's branch that the report asks runs. The fake GitHub answers
// the read's compare of main with h, a commit ahead, and holds that answer back until the test has
// acted:
//   - "main moves to the read's head after its compare": main moves to h before the read's next call
//     reaches GitHub, so e's branch holds nothing main lacks from then on. The read must not leave
//     the merge waiting for a pull request nobody opens: the row is run until it finishes, as a lane
//     runs a failed row again on its backoff, and the merge finishes: the issue stands in verifying,
//     e done at its merge, e's branch read clear at h, GitHub holds no pull request and no read of
//     e's branch is left.
//   - "control: main stays where it was": main stays where it was. The read opens e's pull request
//     and the merge waits for it: the issue stands in merging, e running at its merge, GitHub holds
//     the one pull request Legion opened for e, and no read of e's branch is left.
//
// The fault the first case catches is a read that answers ahead from one compare and opens nothing
// because a later compare found nothing ahead: the row is spent as ahead, no pull request exists,
// and the merge waits in merging with no event to come.
func TestATaskBranchReadWhoseHeadMainCoversAfterItsCompareFinishesTheMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		advance bool
	}{
		{name: "main moves to the read's head after its compare", advance: true},
		{name: "control: main stays where it was"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, merger := atMergeWithNoPullRequest(t)
			branch := rig.branch(t, "e")
			head := rig.github.Commit(t, branch, map[string]string{"late.txt": "late work\n"}, "e: work landed after its join")
			compared, release := make(chan struct{}), make(chan struct{})
			var first sync.Once
			rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet || !strings.Contains(r.URL.Path, "/compare/main...") {
					return false
				}
				held := false
				first.Do(func() { held = true })
				if !held {
					return false
				}
				// The answer is made on the repository as it stands now and sent only once the
				// test has acted, so the read's next call reaches GitHub after main moved.
				answer := httptest.NewRecorder()
				if !rig.github.Handler(answer, r) {
					t.Errorf("the fake did not answer the compare %s", r.URL.Path)
				}
				close(compared)
				<-release
				for name, values := range answer.Header() {
					w.Header()[name] = values
				}
				w.WriteHeader(answer.Code)
				_, _ = w.Write(answer.Body.Bytes())
				return true
			})
			read := readRowAfterReport(t, rig, merger)
			answered := make(chan error, 1)
			go func() { answered <- rig.execute(read) }()
			select {
			case <-compared:
			case err := <-answered:
				t.Fatalf("the read of e's branch answered %v before GitHub answered its compare of main with %s", err, head)
			}
			if tc.advance {
				fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "update-ref", "refs/heads/main", head)
			}
			close(release)
			err := <-answered
			for try := 1; err != nil && try < 3; try++ {
				t.Logf("try %d of the read of e's branch answered %v; the row runs again, as a lane runs a failed row on its backoff", try, err)
				err = rig.execute(read)
			}
			if err != nil {
				t.Fatalf("the read of e's branch answered %v at its third try; want it finished", err)
			}
			reads := taskBranchReadRows(t, rig)
			pulls := rig.github.PullRequests()
			if !tc.advance {
				stillMerging(t, rig, "the read of e's branch, which holds a commit main lacks")
				if len(pulls) != 1 {
					t.Fatalf("the pull requests GitHub holds after the read = %+v; want the one the read opens for task e", pulls)
				}
				if wrong := legionPullRequest(pulls[0], "e", branch, "main"); wrong != "" {
					t.Fatalf("the pull request the read opened for task e = %+v: %s", pulls[0], wrong)
				}
				if len(reads) != 0 {
					t.Fatalf("after the read ahead of main the outbox holds the reads %v of e's branch; want none", reads)
				}
				return
			}
			mergeFinished(t, rig, "the read of e's branch, whose head main came to hold after the read's compare")
			if len(pulls) != 0 {
				t.Fatalf("the read opened the pull requests %+v; want none: main holds every commit of e's branch", pulls)
			}
			if e := rig.task(t, "e"); e.BranchReadHead != head {
				t.Fatalf("after the read e's branch is read clear at %q; want %s, the head the read compared", e.BranchReadHead, head)
			}
			if len(reads) != 0 {
				t.Fatalf("after the read the outbox still holds the reads %v of e's branch; want none", reads)
			}
		})
	}
}

// e, the task that merges, stands at its merge with no pull request of its own
// (atMergeWithNoPullRequest), a commit main lacks lands on its branch at h, and no push of it is
// heard. Its merger reports, and the read of e's branch that the report asks runs and finds a commit
// ahead of main:
//   - "one open on GitHub that the record lacks": GitHub holds a pull request of e's branch onto
//     main already, which no opened of GitHub's reached the daemon. The read takes it as e's own and
//     opens none: GitHub holds that one pull request alone.
//   - "none open on GitHub": the read opens e's pull request, as Legion opens one.
//
// In both, the pull request is e's own once the read has run, with no opened of GitHub's: the record
// holds it open at h as e's own, e's merger is told to merge it (the workflow core's atMergePull), the
// issue stands in merging with e running at its merge, and no read of e's branch is left.
//   - "control: none open on GitHub, the open alone": the read opens e's pull request, and GitHub
//     holds that one, the issue in merging; nothing of the record is asked.
//
// The fault the first two cases catch is a read that answers ahead and leaves the record of the pull
// request to an opened of GitHub's that never comes (one opened long before, or lost on the way): the
// task stays at its merge with no pull request of its own and the merge waits with no event to come.
func TestATaskBranchReadAheadRecordsTheTasksPullRequestAsItsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		open    bool
		control bool
	}{
		{name: "one open on GitHub that the record lacks", open: true},
		{name: "none open on GitHub"},
		{name: "control: none open on GitHub, the open alone", control: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, merger := atMergeWithNoPullRequest(t)
			branch := rig.branch(t, "e")
			head := rig.github.Commit(t, branch, map[string]string{"late.txt": "late work\n"}, "e: work landed after its join")
			if tc.open {
				client := githubrest.Client{Token: "test", API: githubrest.RepositoryAPI(rig.runner.githubAPI, ghrepo.MustParse("acme/widgets"))}
				if err := client.Post(context.Background(), "/pulls", map[string]string{"title": "LEGION-208: e", "head": branch, "base": "main",
					"body": "Opened by hand.\n\nDispatch: LEGION-208"}, nil); err != nil {
					t.Fatalf("open the pull request of %s on GitHub: %v", branch, err)
				}
				if own := ownPullOfTask(t, rig, "e"); own != nil {
					t.Fatalf("premise: the record holds %+v as e's own after the open on GitHub; want none", own)
				}
			}
			read := readRowAfterReport(t, rig, merger)
			if err := rig.execute(read); err != nil {
				t.Fatalf("the read of e's branch answered %v; want it finished", err)
			}
			pulls := rig.github.PullRequests()
			if len(pulls) != 1 {
				t.Fatalf("the pull requests GitHub holds after the read = %+v; want one of e's branch onto main", pulls)
			}
			if tc.open {
				if pulls[0].Number != 1 || pulls[0].Head != branch || pulls[0].Base != "main" || pulls[0].OpenedWith != "test" {
					t.Fatalf("the pull request GitHub holds after the read = %+v; want #1 of %s onto main, the one opened before it", pulls[0], branch)
				}
			} else if wrong := legionPullRequest(pulls[0], "e", branch, "main"); wrong != "" {
				t.Fatalf("the pull request the read opened for task e = %+v: %s", pulls[0], wrong)
			}
			stillMerging(t, rig, "the read of e's branch, which holds a commit main lacks")
			if reads := taskBranchReadRows(t, rig); len(reads) != 0 {
				t.Fatalf("after the read ahead of main the outbox holds the reads %v of e's branch; want none", reads)
			}
			if tc.control {
				return
			}
			own := ownPullOfTask(t, rig, "e")
			if own == nil || own.Number != pulls[0].Number || own.State != record.PullRequestOpen || own.HeadSHA != head {
				t.Fatalf("task e's own pull request after the read = %+v; want #%d open at %s, the pull request of e's branch onto main", own, pulls[0].Number, head)
			}
			name := fmt.Sprintf("%s#%d", taskBranchIssue.Repo, pulls[0].Number)
			told := roleMessageBodiesTo(t, rig, merger.Claim)
			if !slices.ContainsFunc(told, func(body string) bool { return strings.Contains(body, name) }) {
				t.Fatalf("e's merger %s was told %q after the read; want it told to merge %s", merger.Claim, told, name)
			}
		})
	}
}
