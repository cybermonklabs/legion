package sim

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Runnable post-review work counts without an approval binding. Historical releases retain
// their phase-based release rules; the live rule keeps permission through every transition.

// approvedReview is a recorded review from one moment of the fixtures' day to another that
// ends in the reviewer's approval of the head, the move the daemon binds the slot at.
func approvedReview(t *testing.T, from, to string) window.WorkSegment {
	t.Helper()
	segment := work(t, phase.Reviewing, from, to)
	segment.Outcome = string(raw.TriggerReviewApproved)
	return segment
}

// mergedWork is a recorded stretch in merging that ends in the merge of the pull request, the
// move out of merging that ends the binding.
func mergedWork(t *testing.T, from, to string) window.WorkSegment {
	t.Helper()
	segment := work(t, phase.Merging, from, to)
	segment.Outcome = string(raw.TriggerPullRequestMerged)
	return segment
}

// waitingBehind is the issue of these windows that waits for the first one's slot: it reaches
// todo at 10:30 and plans for as long as the clocks given, which a slot given back starts.
func waitingBehind(t *testing.T, from, to string) *window.Issue {
	t.Helper()
	return fixtureIssue(t, "ACME-2", "10:30", work(t, phase.Planning, from, to))
}

// Live accepting and merging count equally with and without an approval. Release 22.14.1
// still returns its slot at review.
func TestUnderMainPostReviewWorkCountsWithoutAnApproval(t *testing.T) {
	t.Parallel()
	fixture := func(t *testing.T, review window.WorkSegment) window.Window {
		t.Helper()
		approved := fixtureIssue(t, "ACME-1", "10:00", review,
			work(t, phase.Accepting, "11:00", "12:00"), mergedWork(t, "12:00", "13:00"))
		return fixtureWindow(t, 1, approved, waitingBehind(t, "10:30", "11:30"))
	}
	for _, row := range []struct {
		name      string
		review    func(*testing.T) window.WorkSegment
		admission string
		want      map[string]IssueResult
	}{
		{
			// The runnable run keeps its row until all work ends.
			name: "an approved issue keeps its slot through accepting and merging", admission: "main+cap=1",
			review: func(t *testing.T) window.WorkSegment { return approvedReview(t, "10:00", "11:00") },
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-13:00"}, "13:00"),
				"ACME-2": ran(t, "13:00", []string{"13:00-14:00"}, "14:00"),
			},
		},
		{
			name: "an unapproved issue keeps its runnable row", admission: "main+cap=1",
			review: func(t *testing.T) window.WorkSegment { return work(t, phase.Reviewing, "10:00", "11:00") },
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-13:00"}, "13:00"),
				"ACME-2": ran(t, "13:00", []string{"13:00-14:00"}, "14:00"),
			},
		},
		{
			// Release 22.14.1 kept no slot past the review, whatever approved the head.
			name: "a recorded release keeps none past the review", admission: "legion-v22.14.1+cap=1",
			review: func(t *testing.T) window.WorkSegment { return approvedReview(t, "10:00", "11:00") },
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "13:00"),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, fixture(t, row.review(t)), Options{
				Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// A retro still running after the merge remains runnable work and retains its row.
func TestUnderMainRunnableRetroAfterMergeStillCounts(t *testing.T) {
	t.Parallel()
	approved := fixtureIssue(t, "ACME-1", "10:00", approvedReview(t, "10:00", "11:00"),
		mergedWork(t, "11:00", "12:00"), work(t, phase.Retro, "12:00", "13:00"))
	got := runFixture(t, fixtureWindow(t, 1, approved, waitingBehind(t, "10:30", "11:30")), Options{
		Admission: "main+cap=1", Merge: "recorded", Priority: "rank", Seed: 1,
	})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-13:00"}, "13:00"),
		"ACME-2": ran(t, "13:00", []string{"13:00-14:00"}, "14:00"),
	})
}

// The retro moved beside merging still runs after the queued pull merges, so its row counts
// until that remaining work ends.
func TestUnderMainPostMergeRetroCountsUntilItsWorkEnds(t *testing.T) {
	t.Parallel()
	approved := fixtureIssue(t, "ACME-1", "10:00", approvedReview(t, "10:00", "11:00"),
		work(t, phase.Retro, "11:00", "12:00"), mergedWork(t, "12:00", "12:30"))
	approved.Repo = conflictRepo
	w := withPulls(recordedBy(conflictWindow(t, 1, approved, waitingBehind(t, "10:30", "11:30")), recordedRule),
		pull(firstPull, "ACME-1", nil, queueStay(t, "12:10", "12:25", "merged")))
	got := runFixture(t, w, Options{Admission: "main+cap=1", Merge: "recorded", Priority: "rank", Seed: 1})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-12:30"}, "12:30"),
		"ACME-2": ran(t, "12:30", []string{"12:30-13:30"}, "13:30"),
	})
}

// An early external merge does not make acceptance or subsequent merging zero-work waits.
// The immutable release still returns its row at review.
func TestUnderMainAnEarlyMergeDoesNotReleaseRunnableWork(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		admission string
		want      map[string]IssueResult
	}{
		{
			admission: "main+cap=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-14:30"}, "14:30"),
				"ACME-2": ran(t, "14:30", []string{"14:30-15:30"}, "15:30"),
			},
		},
		{
			admission: "legion-v22.14.1+cap=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "14:30"),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			},
		},
	} {
		t.Run(row.admission, func(t *testing.T) {
			t.Parallel()
			approved := fixtureIssue(t, "ACME-1", "10:00", approvedReview(t, "10:00", "11:00"),
				work(t, phase.Accepting, "11:00", "14:00"), mergedWork(t, "14:00", "14:30"))
			approved.Repo = conflictRepo
			w := withPulls(conflictWindow(t, 1, approved, waitingBehind(t, "10:30", "11:30")),
				pull(firstPull, "ACME-1", nil, queueStay(t, "12:00", "13:00", "merged")))
			got := runFixture(t, w, Options{Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1})
			requireIssues(t, got, row.want)
		})
	}
}

// A merge before approval also leaves the remaining work counted.
func TestUnderMainAMergeBeforeApprovalDoesNotReleaseRunnableWork(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		admission string
		released  string
		done      string
	}{
		{"main+cap=1", "14:30", "15:30"},
		{"legion-v22.14.1+cap=1", "11:00", "12:00"},
	} {
		t.Run(row.admission, func(t *testing.T) {
			t.Parallel()
			approved := fixtureIssue(t, "ACME-1", "10:00", approvedReview(t, "10:00", "11:00"),
				work(t, phase.Accepting, "11:00", "14:00"), mergedWork(t, "14:00", "14:30"))
			approved.Repo = conflictRepo
			w := withPulls(conflictWindow(t, 1, approved, waitingBehind(t, "10:30", "11:30")),
				pull(firstPull, approved.Key, nil, queueStay(t, "10:10", "10:45", "merged")))
			got := runFixture(t, w, Options{Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1})
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-" + row.released}, "14:30"),
				"ACME-2": ran(t, row.released, []string{row.released + "-" + row.done}, row.done),
			})
		})
	}
}

// Under the daemon's own rule no wait on another issue gives a slot back in accepting, retro or
// merging (blockers.waitsOf): an approved issue in accepting that takes a blocked_by link on an
// unfinished issue at 12:00 keeps its slot and its work, and ACME-2 waits for the slot until the
// acceptance ends at 14:00.
func TestUnderMainALinkWaitPastTheReviewGivesNoSlotBack(t *testing.T) {
	t.Parallel()
	approved := fixtureIssue(t, "ACME-1", "10:00", approvedReview(t, "10:00", "11:00"),
		work(t, phase.Accepting, "11:00", "14:00"))
	approved.BlockedBy = []window.BlockLink{{Blocker: "ACME-9", From: at(t, "12:00")}}
	blocker := fixtureIssue(t, "ACME-9", "09:00")
	got := runFixture(t, fixtureWindow(t, 1, approved, blocker, waitingBehind(t, "10:30", "11:30")), Options{
		Admission: "main+cap=1", Merge: "recorded", Priority: "rank", Seed: 1,
	})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
		"ACME-2": ran(t, "14:00", []string{"14:00-15:00"}, "15:00"),
		"ACME-9": ran(t, "", nil, ""),
	})
}

// Neither a push nor a replacement pull request ends the current run's permission or row.
func TestUnderMainPullChangesDoNotEndRunPermission(t *testing.T) {
	t.Parallel()
	const bound, replacement = 10, 11
	fixture := func(t *testing.T, pulls ...window.PullRequest) window.Window {
		t.Helper()
		approved := fixtureIssue(t, "ACME-1", "10:00", approvedReview(t, "10:00", "11:00"),
			work(t, phase.Accepting, "11:00", "14:00"))
		approved.Repo = conflictRepo
		w := fixtureWindow(t, 1, approved, waitingBehind(t, "10:30", "11:30"))
		w.Repositories = map[string]*window.Repository{conflictRepo: {BaseBranch: "main", PullRequests: pulls}}
		return w
	}
	opened := func(t *testing.T, number int, clock string, heads ...window.PRHead) window.PullRequest {
		t.Helper()
		return window.PullRequest{Number: number, Issue: "ACME-1", State: "open", Base: "main", Created: at(t, clock), Heads: heads}
	}
	head := func(t *testing.T, sha, clock string) window.PRHead {
		t.Helper()
		return window.PRHead{SHA: sha, At: at(t, clock), PathSet: -1}
	}
	for _, row := range []struct {
		name  string
		pulls func(*testing.T) []window.PullRequest
		want  map[string]IssueResult
	}{
		{
			// The push at 12:00 moves the head of the pull request the approval bound, and
			// ACME-1 keeps its slot until its acceptance ends at 14:00.
			name: "a push after the approval keeps the slot",
			pulls: func(t *testing.T) []window.PullRequest {
				return []window.PullRequest{opened(t, bound, "09:30", head(t, "h1", "09:30"), head(t, "h2", "12:00"))}
			},
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
				"ACME-2": ran(t, "14:00", []string{"14:00-15:00"}, "15:00"),
			},
		},
		{
			name: "a replacement pull request keeps runnable acceptance counted",
			pulls: func(t *testing.T) []window.PullRequest {
				return []window.PullRequest{
					opened(t, bound, "09:30", head(t, "h1", "09:30")),
					opened(t, replacement, "12:00", head(t, "h3", "12:00")),
				}
			},
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
				"ACME-2": ran(t, "14:00", []string{"14:00-15:00"}, "15:00"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, fixture(t, row.pulls(t)...), Options{
				Admission: "main+cap=1", Merge: "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// A parent held before retro counts zero, but its permission restores the row at the child's
// close, before new capacity is considered, even when another issue filled the ceiling.
func TestUnderMainAParentHeldBeforeRetroContinuesAboveTheCeiling(t *testing.T) {
	t.Parallel()
	fixture := func(t *testing.T, closes, mergeFrom, mergeTo string) window.Window {
		t.Helper()
		parent := fixtureIssue(t, "ACME-1", "10:00", approvedReview(t, "10:00", "11:00"),
			work(t, phase.Step, "11:00", "11:30"), mergedWork(t, mergeFrom, mergeTo))
		child := &window.Issue{
			Key: "ACME-3", Project: "ACME",
			Status:  []window.StatusAt{{At: at(t, "11:15"), Status: "backlog"}, {At: at(t, closes), Status: "done"}},
			Parents: []window.ParentLink{{Parent: "ACME-1", From: at(t, "11:15")}},
		}
		return fixtureWindow(t, 1, parent, child, waitingBehind(t, "10:30", "12:30"))
	}
	for _, row := range []struct {
		name                       string
		admission                  string
		closes, mergeFrom, mergeTo string
		want                       map[string]IssueResult
	}{
		{
			// ACME-3 closes at 12:15, a fact of Dispatch alone, which gives ACME-1 its slot
			// there; its merge starts at 12:30, as its record gives it.
			name: "the release at a child's close in Dispatch", admission: "main+cap=1",
			closes: "12:15", mergeFrom: "12:30", mergeTo: "13:30",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:30", "12:15-13:30"}, "13:30"),
				"ACME-2": ran(t, "11:30", []string{"11:30-13:30"}, "13:30"),
				"ACME-3": ran(t, "", nil, ""),
			},
		},
		{
			// The merge ACME-1's record starts at 12:00 waits for ACME-3's close at 13:00, and
			// runs its hour from there on the slot the release gives.
			name: "the merge waits for the last open child", admission: "main+cap=1",
			closes: "13:00", mergeFrom: "12:00", mergeTo: "13:00",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:30", "13:00-14:00"}, "14:00"),
				"ACME-2": ran(t, "11:30", []string{"11:30-13:30"}, "13:30"),
				"ACME-3": ran(t, "", nil, ""),
			},
		},
		{
			name: "a recorded release", admission: "legion-v22.14.1+cap=1",
			closes: "13:00", mergeFrom: "12:00", mergeTo: "13:00",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "13:00"),
				"ACME-2": ran(t, "11:00", []string{"11:00-13:00"}, "13:00"),
				"ACME-3": ran(t, "", nil, ""),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, fixture(t, row.closes, row.mergeFrom, row.mergeTo), Options{
				Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// Once review advances into runnable acceptance, the old stored link no longer holds it.
// Continuation restores the row even while the ceiling is full.
func TestUnderMainPostReviewContinuationIgnoresStoredLinks(t *testing.T) {
	t.Parallel()
	approved := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00"),
		approvedReview(t, "11:00", "12:00"), work(t, phase.Accepting, "12:00", "13:00"))
	approved.BlockedBy = []window.BlockLink{{Blocker: "ACME-9", From: at(t, "11:30")}}
	blocker := fixtureIssue(t, "ACME-9", "09:00")
	got := runFixture(t, fixtureWindow(t, 1, approved, blocker, waitingBehind(t, "10:30", "13:30")), Options{
		Admission: "main+cap=1", Merge: "recorded", Priority: "rank", Seed: 1,
	})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-11:30", "12:00-13:00"}, "13:00"),
		"ACME-2": ran(t, "11:30", []string{"11:30-14:30"}, "14:30"),
		"ACME-9": ran(t, "", nil, ""),
	})
}

// The daemon's own rule runs the retro beside the merge (#6689): the pass of the task's last step
// starts the merger, and the merge waits for no retro. So a window whose record ran the retro
// before the merge, under a rule that opened a retro after a close and no retro beside the merge,
// has its merge start at the end of its last step under `main`, with the recorded retro off its
// path, and the pull request waits in its queue from 11:10 rather than 12:10. A recorded release
// keeps the retro on the path to the merge.
func TestUnderMainTheMergeStartsAtTheLastStepsEndWithTheRetroBesideIt(t *testing.T) {
	t.Parallel()
	fixture := func(t *testing.T) window.Window {
		t.Helper()
		iss := fixtureIssue(t, "ACME-1", "10:00",
			work(t, phase.Implementing, "10:00", "11:00"),
			work(t, phase.Retro, "11:00", "12:00"),
			work(t, phase.Merging, "12:00", "12:30"))
		iss.Repo = conflictRepo
		w := conflictWindow(t, 2, iss)
		stay := queueStay(t, "12:10", "12:25", "merged")
		return recordedBy(withPulls(w, pull(firstPull, "ACME-1", nil, stay)), "test-retro-after-close")
	}
	for _, each := range []struct {
		name  string
		rule  string
		waits float64
	}{
		{name: "the daemon's own rule", rule: "main", waits: 75},
		{name: "a recorded release", rule: recordedRule, waits: 15},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, fixture(t), Options{
				Admission: each.rule, Merge: "recorded", Priority: "priority-first", Seed: 1,
			})
			if waits := got.Scorecard.Queues[conflictRepo].ToMerge.MedianMinutes; waits != each.waits {
				t.Errorf("the pull request waited %v minutes to merge, want %v", waits, each.waits)
			}
		})
	}
}
