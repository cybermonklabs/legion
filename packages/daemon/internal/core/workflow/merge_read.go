package workflow

import "github.com/sjawhar/legion/daemon/internal/core"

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
)

// ReadPullRequestMergeState also serves the base-push walk and startup recovery, which have their
// own read carriers. Neither of those callers applies a pull-request event.
func ReadPullRequestMergeState(s State, at core.Time, p PullRequestEvent) bool {
	pr, own, held := readPullRequest(s, p.PullRequest)
	if !held || pr.State != PullRequestOpen || s.OutOfWorkflow {
		return false
	}
	settled := false
	switch p.Cause {
	case CauseBasePushed:
		return true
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
	if roundStands(t) {
		row = rowAt(s.Rows, t.ID, rolePlace(t, Reviewer), Reviewer)
	}
	if settled && settlementRefreshesConflict(s, t, row, pr) {
		return true
	}
	if !own && (!worksLinks(t) || !mergesInRound(pr, false)) {
		return false
	}
	return technicalReadOwed(s, t, row, pr) || roundStands(t) && reviewedPullOwesRead(at, row, pr, own)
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

func reviewedPullOwesRead(at core.Time, row Row, pr PullRequest, own bool) bool {
	d := row.Decision
	if !own {
		d = pr.Decision
	}
	if d.State != DecisionApproved || !approvalStands(pr, own, d.Head) {
		return false
	}
	// A person's approval can wait on GitHub before the reviewer reports; once that reviewer
	// reports at another head, the answer they owe is about the code, not the merge state.
	if d.Person && (row.Commit != "" || row.Record != "") && own && row.Commit != d.Head {
		return false
	}
	return roundWaitsOnMergeState(d, pr, own) || pullRound(at, row, d, &pr, own).outcome == roundApproved
}

func settlementRefreshesConflict(s State, t Task, row Row, pr PullRequest) bool {
	if !conflictRound(pr) && !(pr.ConflictRead != "" && pr.ConflictRead == pr.Head) {
		return false
	}
	at := standing(t)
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
	return conflictReadsHeadChecks(t, at, row, pr)
}

func conflictReadsHeadChecks(t Task, at Phase, row Row, pr PullRequest) bool {
	if at != Testing && at != Reviewing && !mergeComesNext(t, at) {
		return true
	}
	pr.ConflictingHead = pr.Head
	return standing(t) == Reviewing && reviewedConflictingHead(row, pr)
}

func mergeComesNext(t Task, at Phase) bool {
	switch at {
	case Retro, Merging:
		return true
	case Accepting:
		for i := len(t.Line) - 1; i >= 0; i-- {
			p := t.Line[i].Phase
			if p != Retro && p != Merging {
				return p == Accepting
			}
		}
	}
	return false
}

func (st *stepping) readAfterReviewReport(task string) {
	t, ok := taskOf(st.s.Tasks, task)
	pr := st.s.PullRequest
	if !ok || !roundStands(t) || st.s.OutOfWorkflow || pr.State != PullRequestOpen {
		return
	}
	row := rowAt(st.s.Rows, t.ID, rolePlace(t, Reviewer), Reviewer)
	if reviewedPullOwesRead(st.at, row, pr, true) {
		st.emit(Effect{Kind: EffectReadMergeState, Read: PullRequestKey{Repo: pr.Repo, Number: pr.Number}})
	}
}
