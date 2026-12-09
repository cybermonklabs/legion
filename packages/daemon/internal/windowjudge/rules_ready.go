package windowjudge

import (
	"slices"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
)

// The readiness of R2, written again from the spec's text for the rule judge, never from the
// evaluator's Ready: "A pull request is ready while an approval stands on its current head, its head
// does not conflict with the base branch, and every check that the repository requires has passed at
// that head, or while it is in the merge queue." It is the model's readiness (merge_window.qnt) over
// the facts the snapshot holds.

// readiness is a pull request's readiness by R2 as the moment's facts settle it: ready yes, no, or
// maybe; why, the basis of a ready one, the reason of one that is not, or the gap that leaves it
// open; and unread, whether the window cannot read a fact its readiness needs (R8), which makes a
// pull request at a shared head keep its own verdict (R6; the model's subjectUnread). unread is maybe
// where only Git answers this judge does not read would say: the carry of an approval (gapCarry).
type readiness struct {
	ready  tri
	why    string
	unread tri
}

// windowCheck is the merge window's own check run (mergewindow.CheckRunName, which the bridge does
// not export). A repository's rules may require it, but readiness never reads the window's own
// verdict (R2: the approval check reads "never the merge window's readiness or verdict"), so it is no
// required check of readiness.
const windowCheck = "merge-window"

// checkMode is whether the repository takes approval from the approval check (R2): the deployment
// configures one and the repository's required checks name it, its approval-check cutover. Else
// approval is a standing approving review.
func checkMode(snap bridge.SnapshotInput) bool {
	return snap.ApprovalCheck.Name != "" && slices.Contains(snap.RequiredChecks, snap.ApprovalCheck.Name)
}

// queuePlaceUnread is whether p's place in the merge queue was not read at its head: its queue fact
// is unread, or the head the last queue read found it queued at is not its head.
func queuePlaceUnread(p bridge.PullRequest) bool {
	return slices.Contains(p.Unread, bridge.UnreadQueue) || p.QueueHead != "" && p.QueueHead != p.Head
}

// queuedAndRead is whether p is in the merge queue by a read of its queue place at its head.
func queuedAndRead(p bridge.PullRequest) bool {
	return p.Queued && !queuePlaceUnread(p)
}

// stateUnread is whether p's state was not read at its head: its facts were read at another head,
// or its state fact (its head and draft flag) is unread.
func stateUnread(p bridge.PullRequest) bool {
	return p.FactsHead != p.Head || slices.Contains(p.Unread, bridge.UnreadState)
}

// stackRead is whether p's GitHub stack was read now: Stack nil then means no stack.
func stackRead(p bridge.PullRequest) bool {
	return p.StackKnown && !slices.Contains(p.Unread, bridge.UnreadStack)
}

// readinessOf is p's readiness by R2 in snap's repository. A pull request in the merge queue, its
// queue place read at its head, is ready. Otherwise its facts are read in R2's order, and the first
// that is not read leaves it open:
//
//   - its state at its head (a draft is not ready), then GitHub's answer that its head conflicts
//     with its base branch (Conflicting), which makes it not ready;
//   - its approval (approvalAt);
//   - every check the repository requires, passed at its head (checksAt).
//
// A pull request not ready otherwise whose queue place was not read at its head may be queued, so
// its readiness is open.
func readinessOf(snap bridge.SnapshotInput, p bridge.SnapshotPullRequest) readiness {
	placeUnread := queuePlaceUnread(p.PullRequest)
	if p.Queued && !placeUnread {
		return readiness{ready: yes, why: "queued", unread: no}
	}
	r := approvalReadiness(snap, p.PullRequest)
	if r.ready == no && placeUnread {
		return readiness{ready: maybe, why: gapQueuePlace, unread: yes}
	}
	return r
}

// approvalReadiness is p's readiness by its approval: its state, its conflict with its base branch,
// its approval and its required checks, in that order.
func approvalReadiness(snap bridge.SnapshotInput, p bridge.PullRequest) readiness {
	switch {
	case stateUnread(p):
		return readiness{ready: maybe, why: gapState, unread: yes}
	case p.Draft:
		return readiness{ready: no, why: "it is a draft", unread: no}
	case p.Conflicting:
		return readiness{ready: no, why: "GitHub answers that its head conflicts with its base branch", unread: no}
	}
	approved := approvalAt(snap, p)
	if approved.ready == no || approved.unread == yes {
		return approved
	}
	checks := checksAt(snap, p)
	switch {
	case checks.ready == no && approved.ready == yes:
		return checks
	case checks.ready == no:
		// A failed, running or missing required check leaves it not ready whatever its approval,
		// but whether the window reads the approval's carry as unread is open.
		return readiness{ready: no, why: checks.why, unread: maybe}
	case approved.ready == maybe:
		return approved
	case checks.ready == maybe:
		return checks
	}
	return readiness{ready: yes, why: approved.why, unread: no}
}

// approvalAt is whether an approval stands on p's current head (R2). In check mode it is the passing
// approval check posted by the configured App at p's head: "The window never reuses an older head's
// check as a current-head pass." In review mode it is a standing approving review at p's head where
// p's first approval was at that head too, so no commit came after an approval and no merge needs an
// independent read; any other standing approval counts only through R2's carry across clean merges
// of the base and its rule that a conflict-resolving merge needs a reader who did not make it, which
// need Git answers this judge does not read (gapCarry).
func approvalAt(snap bridge.SnapshotInput, p bridge.PullRequest) readiness {
	if checkMode(snap) {
		run := p.ApprovalCheck
		switch {
		case slices.Contains(p.Unread, bridge.UnreadApprovalCheck):
			return readiness{ready: maybe, why: gapApprovalCheck, unread: yes}
		case run == nil || run.Head != p.Head || run.AppID != snap.ApprovalCheck.AppID:
			return readiness{ready: no, why: "no run of the approval check " + snap.ApprovalCheck.Name + " by its App at its head", unread: no}
		case run.Conclusion != "success":
			return readiness{ready: no, why: "the approval check " + snap.ApprovalCheck.Name + " has not passed at its head", unread: no}
		}
		return readiness{ready: yes, why: "the approval check " + snap.ApprovalCheck.Name + " passed at its head", unread: no}
	}
	switch {
	case slices.Contains(p.Unread, bridge.UnreadReviews):
		return readiness{ready: maybe, why: gapReviews, unread: yes}
	case len(p.Approvals) == 0:
		return readiness{ready: no, why: "no approval stands", unread: no}
	case p.ApprovalReads == nil || p.FirstApproved == "":
		return readiness{ready: maybe, why: gapReviewHistory, unread: yes}
	case p.FirstApproved == p.Head && slices.ContainsFunc(p.Approvals, func(a bridge.Approval) bool { return a.Commit == p.Head }):
		return readiness{ready: yes, why: "approved at its head", unread: no}
	}
	return readiness{ready: maybe, why: gapCarry, unread: maybe}
}

// checksAt is whether every check the repository requires passed at p's head (R2): checks read at
// another head say nothing of this one, and "A required check that is still running, or has not
// run, leaves the pull request not ready". The window's own check and, in check mode, the approval
// check, which approvalAt reads by its App, are no required checks of readiness.
func checksAt(snap bridge.SnapshotInput, p bridge.PullRequest) readiness {
	if p.ChecksHead == "" || p.ChecksHead != p.Head || slices.Contains(p.Unread, bridge.UnreadChecks) {
		return readiness{ready: maybe, why: gapChecks, unread: yes}
	}
	approval := ""
	if checkMode(snap) {
		approval = snap.ApprovalCheck.Name
	}
	for _, name := range snap.RequiredChecks {
		switch {
		case name == windowCheck || name == approval:
		case slices.Contains(p.FailedChecks, name):
			return readiness{ready: no, why: "the required check " + name + " failed at its head", unread: no}
		case !slices.Contains(p.PassedChecks, name):
			return readiness{ready: no, why: "the required check " + name + " has not passed at its head", unread: no}
		}
	}
	return readiness{ready: yes, unread: no}
}

// readyOf is pull request n's readiness, found once per scene.
func (s *scene) readyOf(n int) readiness {
	if r, held := s.ready[n]; held {
		return r
	}
	p, held := s.pulls[n]
	r := readiness{ready: maybe, why: gapNotInSnapshot, unread: maybe}
	if held {
		r = readinessOf(s.in.Snapshot, p)
	}
	s.ready[n] = r
	return r
}

// unreadFacts is R8's facts of p the window could not read, each as its gap: its issue link or its
// issue, which say its rank, and its state at its head; none where it read them all.
func (s *scene) unreadFacts(p bridge.SnapshotPullRequest) []string {
	var facts []string
	if _, gap := s.ownRankOf(p); gap != "" {
		facts = append(facts, gap)
	}
	if stateUnread(p.PullRequest) {
		facts = append(facts, gapState)
	}
	return facts
}

// keepsOwn is whether pull request n keeps its own verdict at a head it shares with a ready pull
// request (R6, R8; the model's judgedFor, subjectUnread and wholeRepoKind): where the repository has
// no complete read, so it cannot be judged as a whole; where n is in the merge queue by a read of its
// queue place; or where the window cannot read its rank, its issue link, its state or another fact its
// readiness needs. A layer of a stack is judged by its stack's run (R7), which this judge does not
// derive, so whether it keeps its own verdict is open.
func (s *scene) keepsOwn(n int) (tri, string) {
	p, held := s.pulls[n]
	switch {
	case !held:
		return maybe, gapNotInSnapshot
	case s.in.Snapshot.ReadAt == nil, queuedAndRead(p.PullRequest), len(s.unreadFacts(p)) > 0:
		return yes, ""
	}
	switch r := s.readyOf(n); r.unread {
	case yes:
		return yes, ""
	case maybe:
		return maybe, r.why
	}
	if alone, gap := s.aloneOf(n); alone != yes {
		return maybe, gap
	}
	return no, ""
}

// noneReady is whether no pull request of members is ready: yes where each is not, no where one is,
// and maybe with the gap of the first whose readiness is open.
func (s *scene) noneReady(members []int) (tri, string) {
	none, gap := yes, ""
	for _, n := range members {
		r := s.readyOf(n)
		switch r.ready {
		case yes:
			return no, ""
		case maybe:
			if none == yes {
				none, gap = maybe, r.why
			}
		}
	}
	return none, gap
}

// tops is, of members, the ready pull requests no ready pull request of members outranks by
// effective rank under r (R6, the model's topsIn): the rank a shared head is judged at. It answers
// the gap instead where a readiness or a comparison it needs is open.
func (s *scene) tops(r ranker, members []int) ([]int, string) {
	var ready []int
	for _, n := range members {
		switch got := s.readyOf(n); got.ready {
		case maybe:
			return nil, got.why
		case yes:
			ready = append(ready, n)
		}
	}
	var tops []int
	for _, m := range ready {
		outranked, gap := no, ""
		for _, o := range ready {
			if o == m {
				continue
			}
			above, aboveGap := s.rankedAbove(r, o, m)
			if above == maybe && gap == "" {
				gap = aboveGap
			}
			outranked = outranked.or(above)
		}
		switch outranked {
		case maybe:
			return nil, gap
		case no:
			tops = append(tops, m)
		}
	}
	return tops, ""
}
