package workflow

// PullRequestSnapshot is what the locked record held for the observed pull request before the
// fact's writes. The post-write row still supplies ownership and the implementing gate's input.
type PullRequestSnapshot struct {
	Head  string
	State string
}

const (
	CauseOpened                    = "opened"
	CauseSynchronized              = "synchronize"
	CauseSynchronizedDraft         = "synchronize_draft"
	CauseSynchronizedDraftObserved = "synchronize_draft_observed"
	CauseChecks                    = "checks"
	CauseReviewRequests            = "review_requests"
	CauseDraftObserved             = "draft_observed"
	CauseBasePushed                = "base_pushed"
	CauseLinkedDraft               = "linked_draft"
	CauseLinkHead                  = "link_head"
	// CauseSinksHoldEnded is the end of the hold of an issue for its plan's unrecorded needs, one
	// event for each open pull request of the issue's own or linked (workflow's readAfterSinksHold).
	// The core stepped nothing of the held issue, so a head that moved during the hold asked no read.
	CauseSinksHoldEnded = "sinks_hold_ended"
)

// ReadPullRequestMergeState also serves the base-push walk and startup recovery, which have their
// own read carriers. Neither of those callers applies a pull-request event.
func ReadPullRequestMergeState(s State, p PullRequestEvent) bool {
	pr, own, held := readPullRequest(s, p.PullRequest)
	if !held || pr.State != PullRequestOpen || s.OutOfWorkflow {
		return false
	}
	settled := false
	switch p.Cause {
	case CauseBasePushed:
		return true
	case CauseSinksHoldEnded:
		// The record holds no answer for the pull request's current head: a head that moved during
		// the hold, which cleared the answer, or a pull request opened during it. A head with an
		// answer moved nothing the hold kept from the core.
		return pr.MergeState == ""
	case CauseOpened:
		return s.PullRequestBefore.State != PullRequestOpen || changedReadHead(s, p)
	case CauseSynchronized:
		return changedReadHead(s, p)
	case CauseSynchronizedDraft, CauseSynchronizedDraftObserved:
		if changedReadHead(s, p) {
			return true
		}
	case CauseChecks:
		settled = p.PullRequest.Head != ""
		if settled && changedReadHead(s, p) {
			return true
		}
		if !settled {
			pr.Head = s.PullRequestBefore.Head
		}
	case CausePush, CauseReview, CauseDraft, CauseDraftObserved, CauseReviewRequests:
	default:
		return false
	}
	t, ok := taskOf(s.Tasks, p.Task)
	if !ok {
		return false
	}
	var row Row
	inRound := t.State == TaskRunning && roundStands(t)
	if inRound {
		row = rowAt(s.Rows, t.ID, rolePlace(t, Reviewer), Reviewer)
	}
	if settled && settlementRefreshesConflict(s, t, row, pr) {
		return true
	}
	if !own && (!worksLinks(t) || !linkedInRound(&pr)) {
		return false
	}
	// The round reads an approval of its own members alone, the task's own pull request and its
	// links: another pull request on the task's branch (the read target) is read for its head moves
	// and its conflicts, never for a round that does not review it.
	member := !own || s.OwnsPullRequest(p.PullRequest)
	return technicalReadOwed(s, t, row, pr) || inRound && member && approvalReads(s, t, row, pr, own)
}

func changedReadHead(s State, p PullRequestEvent) bool {
	return p.PullRequest.Head != "" && p.PullRequest.Head != s.PullRequestBefore.Head
}

func readPullRequest(s State, observed PullRequest) (pr PullRequest, own, held bool) {
	if s.OwnsPullRequest(observed) {
		return s.PullRequest, true, true
	}
	if i, ok := linkedIndex(s.Linked, observed.Repo, observed.Number); ok {
		return s.Linked[i], false, true
	}
	// GitHub can open more than one pull request from a task's branch; the implementing gate
	// still uses its selected pull request. A read of another row must name that row, not the gate's.
	if s.PullRequestReadTarget.Number != 0 && s.PullRequestReadTarget == (PullRequestKey{Repo: observed.Repo, Number: observed.Number}) {
		return observed, true, true
	}
	return PullRequest{}, false, false
}

func settlementRefreshesConflict(s State, t Task, row Row, pr PullRequest) bool {
	if !conflictRound(pr) && !(pr.ConflictRead != "" && pr.ConflictRead == pr.Head) {
		return false
	}
	current := standing(t)
	at := current
	if t.State == TaskHeldForChildren {
		at = Retro
	} else if at == Held {
		if step, ok := stepAt(t, t.At); ok {
			at = step.Phase
		}
	}
	if owedMergeForward(s, pr, at) {
		return false
	}
	var lastStep Phase
	if at == Accepting {
		for i := len(t.Line) - 1; i >= 0; i-- {
			if p := t.Line[i].Phase; p != Retro && p != Merging {
				lastStep = p
				break
			}
		}
	}
	if ConflictDecidedByBaseRules(at, lastStep) {
		return true
	}
	pr.ConflictingHead = pr.Head
	return current == Reviewing && reviewedConflictingHead(row, pr)
}

// ConflictDecidedByBaseRules keeps the settlement refresh and the rollup read in agreement.
// at is the effective phase, including where a held task stands. lastStep excludes retro and
// merging and is needed only in accepting. Each caller handles technical reviews separately.
func ConflictDecidedByBaseRules(at, lastStep Phase) bool {
	return !ConflictDefersForRound(at) && !MergeComesNext(at, lastStep)
}

// ConflictDefersForRound reports whether a conflict leaves the round to continue at its head.
func ConflictDefersForRound(at Phase) bool {
	return at == Testing || at == Reviewing
}

// MergeComesNext reports whether the conflict can wait for the merger.
func MergeComesNext(at, lastStep Phase) bool {
	return at == Retro || at == Merging || at == Accepting && lastStep == Accepting
}

func (st *stepping) readAfterReviewReport(task string) {
	t, ok := taskOf(st.s.Tasks, task)
	pr := st.s.PullRequest
	// A passed non-merging task can retain its last review place until its dependent attests it.
	if !ok || t.State != TaskRunning || !roundStands(t) || st.s.OutOfWorkflow {
		return
	}
	row := rowAt(st.s.Rows, t.ID, rolePlace(t, Reviewer), Reviewer)
	if approvalReads(st.s, t, row, pr, true) {
		st.emit(Effect{Kind: EffectReadMergeState, Read: PullRequestKey{Repo: pr.Repo, Number: pr.Number}})
	}
	for _, link := range st.s.Linked {
		if approvalReads(st.s, t, row, link, false) {
			st.emit(Effect{Kind: EffectReadMergeState, Read: PullRequestKey{Repo: link.Repo, Number: link.Number}})
		}
	}
}

func approvalReads(s State, t Task, row Row, pr PullRequest, own bool) bool {
	if pr.State != PullRequestOpen || own && pr.Task != t.ID || !reviewRerunDecisionCurrent(s, t, row) || conflictRound(pr) {
		return false
	}
	d := roundReadDecision(s, t, row, &pr, own)
	return d.State == DecisionApproved && approvalStands(pr, own, d.Head)
}
