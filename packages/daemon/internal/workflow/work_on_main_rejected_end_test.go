package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A and B and implements nothing, its pull request open at headOne. Its reviewer
// completed with its verdict fail, naming headTwo, its report failing A and B. Then a maintainer
// requests changes on C's pull request, having read headOne.
//
//   - C's own pull request merged and the base holds A's passed head: C's work is on main, so the
//     report alone decides C's step (githubDecides), and the request decides nothing. The fail names
//     B, off main, so it returns B (TriggerReviewRejected, a mixed fail), and the review step's run
//     ends failed at the head the report decides at, headTwo, as a report-decided pass ends its run
//     (nameMoveEnd), never at the head of GitHub's request beside it.
//   - The control keeps C's work and A's off main: GitHub decides, its request returns A and B, and
//     the run ends at the head the request read, headOne, as before.
//
// The fault it catches is a report-decided return that ends the review's run at the head of a
// GitHub decision (reviewedCommitOf).
func TestAReportDecidedReturnEndsItsRunAtTheReportsHead(t *testing.T) {
	t.Parallel()
	for _, onMain := range []bool{true, false} {
		name := "c's own work on main, a on main, b off main"
		if !onMain {
			name = "control: c, a and b off main"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := attesterReport{verdict: "fail", failed: []string{"a", "b"}, commit: headTwo}
			if onMain {
				r.onMain, r.ownMerged = []string{"a"}, true
			}
			f, pr := attesterReported(t, r, "a", "b")
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)
			mustTake(t, "a maintainer's request for changes", applyFactsRaw(t, f.pool, f.engine)("request", intake.PullRequestReview{Repo: pr.Repo,
				Number: pr.Number, ID: 10, State: "changes_requested", CommitID: headOne, HeadSHA: headOne, Author: "maintainer", AuthorCanWrite: true,
				Body: "a and b break"}))
			if b := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]; b.State != record.TaskRunning || b.Counts.Pass != before["b"].Counts.Pass+1 {
				t.Fatalf("setup: B after the request = state %s, pass %d (was %d); want it returned to its implementer", b.State, b.Counts.Pass, before["b"].Counts.Pass)
			}
			end := attesterRunEnd(t, f)
			ended, result := commitOf(end.EndCommit), commitOf(end.Result)
			want := headOne
			if onMain {
				want = headTwo
			}
			if ended != want || result != string(ResultFailed) {
				t.Fatalf("C's review step ends %s at %q; want failed at %s", result, ended, want)
			}
		})
	}
}

// attesterRunEnd is the end record of the first run of C's review step, its only step, on f's
// issue; the test fails where none was written.
func attesterRunEnd(t *testing.T, f *attestationFixture) record.StepRecord {
	t.Helper()
	id := StepID(f.issue.Key, f.issue.Generation, record.StepPlace{Task: "c", Kind: record.PlaceStep, Place: 1}, 1)
	for _, write := range stepWrites(t, f.pool, f.issue.Key) {
		if write.ID == id && isEnd(write) {
			return write
		}
	}
	t.Fatalf("%s's records hold no end of C's review step's run %s", f.issue.Key, id)
	return record.StepRecord{}
}
