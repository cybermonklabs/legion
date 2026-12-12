package sim

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file holds the tests of the binding of an issue's slot to the approving review of its
// head, which the daemon's own rule keeps a slot past the review by (record.MainRule's
// BindsPastReview), and of the retro the daemon runs beside the merge. Each window runs under a
// cap of one, so a slot the first issue keeps or gives back past its review decides when the
// issue behind it starts.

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

// Under the daemon's own rule an issue keeps its slot through accepting and merging only while
// the approving review of its head binds it, and the merge ends that binding; an issue that
// reaches accepting with no approval holds no slot there. A recorded release keeps no slot past
// the review at all, approval or none.
func TestUnderMainAnApprovalKeepsTheSlotPastTheReviewUntilTheMerge(t *testing.T) {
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
			// The approval at 11:00 binds the slot, which ACME-1 keeps through accepting and
			// merging until the merge at 13:00; ACME-2 starts there.
			name: "an approved issue keeps its slot through accepting and merging", admission: "main+cap=1",
			review: func(t *testing.T) window.WorkSegment { return approvedReview(t, "10:00", "11:00") },
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-13:00"}, "13:00"),
				"ACME-2": ran(t, "13:00", []string{"13:00-14:00"}, "14:00"),
			},
		},
		{
			// No approval binds the slot, so it comes back when ACME-1 reaches accepting at
			// 11:00, and ACME-2 takes it there.
			name: "an issue that reaches accepting with no approval gives its slot back", admission: "main+cap=1",
			review: func(t *testing.T) window.WorkSegment { return work(t, phase.Reviewing, "10:00", "11:00") },
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "13:00"),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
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

// The merge ends the binding, so the retro that runs after the merge holds no slot under the
// daemon's own rule, which runs the retro beside the merge rather than on its path: ACME-1
// keeps its slot until its merge at 12:00 and ACME-2 takes it there, while ACME-1's retro runs
// on to 13:00.
func TestUnderMainTheMergeEndsTheBindingAndTheRetroAfterItHoldsNoSlot(t *testing.T) {
	t.Parallel()
	approved := fixtureIssue(t, "ACME-1", "10:00", approvedReview(t, "10:00", "11:00"),
		mergedWork(t, "11:00", "12:00"), work(t, phase.Retro, "12:00", "13:00"))
	got := runFixture(t, fixtureWindow(t, 1, approved, waitingBehind(t, "10:30", "11:30")), Options{
		Admission: "main+cap=1", Merge: "recorded", Priority: "rank", Seed: 1,
	})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-12:00"}, "13:00"),
		"ACME-2": ran(t, "12:00", []string{"12:00-13:00"}, "13:00"),
	})
}

// The binding ends where the run merges the pull request, and not where the merging ends while
// its pull request still stands in the queue: the daemon keeps the slot in merging until the
// merge (closeMerged). ACME-1's record, under legion-v20.42.5, runs its retro from 11:00 to 12:00
// and merges from 12:00 to 12:30, with its pull request 10 in the queue from 12:10 to 12:25. The
// daemon's own rule runs the retro beside the merge, so a run under `main` merges from 11:00 to
// 11:30, the pull request entering the queue at 11:10 and merging at its recorded 12:25, and the
// retro runs from 11:30 to 12:30. ACME-1 keeps the slot of its approval from the merging's end
// to the merge at 12:25, and ACME-2 takes it there.
func TestUnderMainTheBindingEndsAtTheMergeOfThePullRequest(t *testing.T) {
	t.Parallel()
	approved := fixtureIssue(t, "ACME-1", "10:00", approvedReview(t, "10:00", "11:00"),
		work(t, phase.Retro, "11:00", "12:00"), mergedWork(t, "12:00", "12:30"))
	approved.Repo = conflictRepo
	w := withPulls(recordedBy(conflictWindow(t, 1, approved, waitingBehind(t, "10:30", "11:30")), recordedRule),
		pull(firstPull, "ACME-1", nil, queueStay(t, "12:10", "12:25", "merged")))
	got := runFixture(t, w, Options{Admission: "main+cap=1", Merge: "recorded", Priority: "rank", Seed: 1})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-12:25"}, "12:30"),
		"ACME-2": ran(t, "12:25", []string{"12:25-13:25"}, "13:25"),
	})
}

// A merge of the issue's pull request before the issue reaches merging ends no binding: the
// daemon takes a merge only where the issue stands in merging (workflow's merged and
// awaitsMerge), tells the architect of an earlier one and keeps the binding, and its move into
// merging takes that merge (startMove, closeMerged). ACME-1's approval at 11:00 binds its slot,
// it accepts from 11:00 to 14:00 and merges from 14:00 to 14:30, and its pull request 10 stays in
// the queue from 12:00 to 13:00, where it merges while ACME-1 accepts. Under `main` ACME-1 keeps
// its slot past that merge until it reaches merging at 14:00, and ACME-2 takes the slot there.
// Release 22.14.1 keeps no slot past the review, so ACME-2 takes it at the approval.
func TestUnderMainAMergeBeforeMergingEndsTheBindingWhereTheIssueReachesMerging(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		admission string
		want      map[string]IssueResult
	}{
		{
			admission: "main+cap=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:30"),
				"ACME-2": ran(t, "14:00", []string{"14:00-15:00"}, "15:00"),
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

// A merge before the approval is remembered through that approval: the binding it writes
// ends when the issue reaches merging, not when its merging piece finishes. The recorded
// release still gives the slot back at the approval, as it does for a later merge.
func TestUnderMainAMergeBeforeApprovalEndsTheBindingAtTheMoveIntoMerging(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		admission string
		released  string
		done      string
	}{
		{"main+cap=1", "14:00", "15:00"},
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

// A pull request of another number for the issue ends the binding of its approval
// (workflow's putPullRequest), and a push to the bound pull request ends nothing, as the daemon
// keeps the binding across a push (record.Issue.LiveSlotBinding reads no head).
func TestUnderMainAPullRequestOfAnotherNumberEndsTheBindingAndAPushDoesNot(t *testing.T) {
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
			// The pull request opened at 12:00 ends the binding, so ACME-1 in accepting holds
			// no slot from then on and ACME-2 takes it.
			name: "a pull request of another number gives the slot back",
			pulls: func(t *testing.T) []window.PullRequest {
				return []window.PullRequest{
					opened(t, bound, "09:30", head(t, "h1", "09:30")),
					opened(t, replacement, "12:00", head(t, "h3", "12:00")),
				}
			},
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-12:00"}, "14:00"),
				"ACME-2": ran(t, "12:00", []string{"12:00-13:00"}, "13:00"),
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

// A parent held before its merge and its retro for an open child keeps no slot (record's
// SlotRule.KeepsSlotAt), does not start them while the child stands open, and its release owes
// it the slot of its approval again, which the pass gives it outside the cap (#6689: workflow's
// holdBeforeRetro and StartHeldRetro, admit's restoreOwedSlots). ACME-1's approval at 11:00
// binds its slot, and the last step of its task is a step of a deployment's role, from 11:00 to
// 11:30, under which ACME-3 is filed at 11:15: an open child holds no start of a step
// (record.OpenChildHolds), so the step ends and its pass holds ACME-1 before its merge, which
// gives its slot back, and ACME-2 takes it. Dispatch closes ACME-3, which releases ACME-1 at
// that close with a slot of its own beside ACME-2's, and its merge starts at the moment its
// record gives or at the release, whichever is later. A recorded release keeps no slot in a
// step or past the review and holds no merge for a child.
func TestUnderMainAParentHeldBeforeItsRetroKeepsNoSlotAndItsReleaseOwesItOne(t *testing.T) {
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

// An approval owes the issue its slot where it holds none (workflow's oweSlot), and the pass
// gives it one outside the cap (admit's restoreOwedSlots). ACME-1 gives its slot back for a link
// wait at 11:30 while it is reviewed, and ACME-2 takes it; the approval at 12:00 gives ACME-1 a
// slot beside ACME-2's for its acceptance, which the link no longer holds past the review.
func TestUnderMainAnApprovalGivesASlotBackToAnIssueThatGaveItsSlotForAWait(t *testing.T) {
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
