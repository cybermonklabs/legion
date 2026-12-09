package windowjudge

import (
	"testing"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
)

// reviewed is readyPull in a repository in review mode: no approval check, and a standing approving
// review at its head, where its first approval was too, with its review history read.
func reviewed(n int) bridge.SnapshotPullRequest {
	p := readyPull(n, "ACME-1")
	p.ApprovalCheck = nil
	approval := bridge.Approval{Reviewer: "reviewer", Commit: p.Head, ReviewID: int64(n)}
	p.Approvals, p.ApprovalReads, p.FirstApproved = []bridge.Approval{approval}, []bridge.Approval{approval}, p.Head
	return p
}

// changed is a copy of p, its approval check run copied too, that f changed.
func changed(p bridge.SnapshotPullRequest, f func(*bridge.SnapshotPullRequest)) bridge.SnapshotPullRequest {
	if p.ApprovalCheck != nil {
		run := *p.ApprovalCheck
		p.ApprovalCheck = &run
	}
	f(&p)
	return p
}

func TestReadinessFollowsR2(t *testing.T) {
	t.Parallel()
	inCheckMode := ruleRepo()
	inReviewMode := ruleRepo()
	inReviewMode.RequiredChecks, inReviewMode.ApprovalCheck = []string{"ci", windowCheck}, bridge.ApprovalCheck{}
	withOwnCheck := ruleRepo()
	withOwnCheck.RequiredChecks = append(withOwnCheck.RequiredChecks, windowCheck)
	approved := readyPull(1, "ACME-1")
	for _, row := range []struct {
		name   string
		snap   bridge.SnapshotInput
		p      bridge.SnapshotPullRequest
		want   tri
		why    string
		unread tri
	}{
		{"approval check passed and ci passed at the head", inCheckMode, approved, yes, "", no},
		{"the window's own required check is no input", withOwnCheck, approved, yes, "", no},
		{"queued, its queue place read", inCheckMode, changed(queuedPull(1, "ACME-1"), func(p *bridge.SnapshotPullRequest) { p.ApprovalCheck, p.PassedChecks = nil, nil }), yes, "", no},
		{"queued, its queue place not read, no approval", inCheckMode, changed(queuedPull(1, "ACME-1"), func(p *bridge.SnapshotPullRequest) { p.QueueHead, p.ApprovalCheck = "head0", nil }), maybe, gapQueuePlace, yes},
		{"queued, its queue place not read, approved", inCheckMode, changed(queuedPull(1, "ACME-1"), func(p *bridge.SnapshotPullRequest) { p.Unread = []string{bridge.UnreadQueue} }), yes, "", no},
		{"a draft", inCheckMode, changed(approved, func(p *bridge.SnapshotPullRequest) { p.Draft = true }), no, "", no},
		{"facts read at another head", inCheckMode, changed(approved, func(p *bridge.SnapshotPullRequest) { p.FactsHead = "head0" }), maybe, gapState, yes},
		{"state not read", inCheckMode, changed(approved, func(p *bridge.SnapshotPullRequest) { p.Unread = []string{bridge.UnreadState} }), maybe, gapState, yes},
		{"conflicts with its base branch", inCheckMode, changed(approved, func(p *bridge.SnapshotPullRequest) { p.Conflicting = true }), no, "", no},
		{"approval check not read", inCheckMode, changed(approved, func(p *bridge.SnapshotPullRequest) { p.Unread = []string{bridge.UnreadApprovalCheck} }), maybe, gapApprovalCheck, yes},
		{"approval check at an older head", inCheckMode, changed(approved, func(p *bridge.SnapshotPullRequest) { p.ApprovalCheck.Head = "head0" }), no, "", no},
		{"approval check by another App", inCheckMode, changed(approved, func(p *bridge.SnapshotPullRequest) { p.ApprovalCheck.AppID = 8 }), no, "", no},
		{"approval check still running", inCheckMode, changed(approved, func(p *bridge.SnapshotPullRequest) { p.ApprovalCheck.Conclusion = "" }), no, "", no},
		{"checks not read", inCheckMode, changed(approved, func(p *bridge.SnapshotPullRequest) { p.Unread = []string{bridge.UnreadChecks} }), maybe, gapChecks, yes},
		{"checks read at another head", inCheckMode, changed(approved, func(p *bridge.SnapshotPullRequest) { p.ChecksHead = "head0" }), maybe, gapChecks, yes},
		{"a required check failed", inCheckMode, changed(approved, func(p *bridge.SnapshotPullRequest) { p.PassedChecks, p.FailedChecks = nil, []string{"ci"} }), no, "", no},
		{"a required check still runs", inCheckMode, changed(approved, func(p *bridge.SnapshotPullRequest) { p.PassedChecks, p.RunningChecks = nil, []string{"ci"} }), no, "", no},
		{"a required check has not run", inCheckMode, changed(approved, func(p *bridge.SnapshotPullRequest) { p.PassedChecks = nil }), no, "", no},
		{"review mode: approved at its head since its first approval", inReviewMode, reviewed(1), yes, "", no},
		{"review mode: reviews not read", inReviewMode, changed(reviewed(1), func(p *bridge.SnapshotPullRequest) { p.Unread = []string{bridge.UnreadReviews} }), maybe, gapReviews, yes},
		{"review mode: no approval", inReviewMode, changed(reviewed(1), func(p *bridge.SnapshotPullRequest) { p.Approvals = nil }), no, "", no},
		{"review mode: review history not read", inReviewMode, changed(reviewed(1), func(p *bridge.SnapshotPullRequest) { p.ApprovalReads = nil }), maybe, gapReviewHistory, yes},
		{"review mode: an approval of an earlier head", inReviewMode, changed(reviewed(1), func(p *bridge.SnapshotPullRequest) {
			p.Approvals, p.FirstApproved = []bridge.Approval{{Reviewer: "reviewer", Commit: "head0", ReviewID: 2}}, "head0"
		}), maybe, gapCarry, maybe},
		{"review mode: an approval at the head after an earlier one", inReviewMode, changed(reviewed(1), func(p *bridge.SnapshotPullRequest) { p.FirstApproved = "head0" }), maybe, gapCarry, maybe},
		{"review mode: an earlier head's approval and a failed check", inReviewMode, changed(reviewed(1), func(p *bridge.SnapshotPullRequest) {
			p.FirstApproved, p.PassedChecks, p.FailedChecks = "head0", nil, []string{"ci"}
		}), no, "", maybe},
	} {
		got := readinessOf(row.snap, row.p)
		if got.ready != row.want || got.unread != row.unread || row.why != "" && got.why != row.why {
			t.Errorf("%s: readiness %+v, want ready %v, unread %v, gap %q", row.name, got, row.want, row.unread, row.why)
		}
	}
}

func TestReadinessOfAHolderDecidesHoldersReady(t *testing.T) {
	t.Parallel()
	in, e, answers := rivals(t)
	notReady := readyPull(1, "ACME-1")
	notReady.PassedChecks, notReady.FailedChecks = nil, []string{"ci"}
	in.PullRequests[0] = notReady
	r := CheckRules(ruleInput(in, e, answers))
	// #1 is not ready, so it holds nothing, and #2 is then the top ready pull request.
	wantBreaks(t, r, "R3 holdersReady #2 #1", "R6 highestNeverHeld #2 #1")

	unread := readyPull(1, "ACME-1")
	unread.Unread = []string{bridge.UnreadChecks}
	in.PullRequests[0] = unread
	r = CheckRules(ruleInput(in, e, answers))
	wantBreaks(t, r)
	wantGap(t, r, "R3", "holdersReady", gapChecks)
	wantGap(t, r, "R6", "highestNeverHeld", gapChecks)
}
