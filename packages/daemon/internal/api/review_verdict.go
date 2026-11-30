package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// reviewerVerdictOf is the verdict a reviewer's word sent is, for a claim whose plugin declared
// contract, and the sentence of its refusal REVIEWER_VERDICT_REQUIRED where the word is none of
// the verdict's. The verdict is approve (the head may merge) or changes (the head needs changes).
// A plugin before the step verdicts' entry (stepVerdictsContract) offers its reviewer the tester's
// words alone, and the daemon still serves its claim while its turn runs and while its pod is in
// an update round (staleClaim), so its pass is approve and its fail is changes, and its refusal
// names those two words as the verdict they are taken as: the old reviewer learns the words from
// this answer, since nothing else it reads names a verdict for it. Its pending, a check report's
// word, is refused. No word is refused only where a verdict is asked for (reviewVerdict): a
// reviewer's completion with no verdict is its technical handoff, which the completion route takes
// without asking this (handoffComplete).
func reviewerVerdictOf(sent string, contract int) (verdict, refusal string) {
	approve, changes := string(store.VerdictApprove), string(store.VerdictChanges)
	old := contract < entryNumber(stepVerdictsContract)
	switch {
	case sent == approve || sent == changes:
		return sent, ""
	case old && sent == "pass":
		return approve, ""
	case old && sent == "fail":
		return changes, ""
	}
	named := fmt.Sprintf("not %q", sent)
	if sent == "" {
		named = "and this one names none"
	}
	if !old {
		return "", fmt.Sprintf("a reviewer's verdict on the head it reviewed is approve (the head may merge) or changes (the head needs changes), %s; nothing was recorded", named)
	}
	return "", fmt.Sprintf("a reviewer's completion names its verdict on the head it reviewed, %s: this reviewer's plugin speaks daemon API contract %d, from before the reviewer's verdict, so complete again with verdict pass, which this daemon takes as approve (the head may merge), or fail, which it takes as changes (the head needs changes); nothing was recorded",
		named, contract)
}

// ReviewVerdictRequest is `POST /legion/v1/review-verdict`'s body: the verdict of the agent of a
// review step, approve or changes, on Commit, the head its issue's pull request moved to past
// review, and Summary, its two sentences, which the workflow logs with the verdict it records
// (workflow's reviewVerdict). Issue is the issue the verdict is for, which the architect that ran a
// child's owner acceptance names, since its grant is of its own issue; the reviewer leaves it out,
// and the grant's issue is the one. The `legion` tool's review_verdict sends it
// (packages/pi-shared/src/legion-phase-ops.ts), and contracts' LegionReviewVerdictRequest mirrors
// it.
type ReviewVerdictRequest struct {
	GrantID string `json:"grantId"`
	Verdict string `json:"verdict"`
	Commit  string `json:"commit"`
	Issue   string `json:"issue,omitempty"`
	Summary string `json:"summary"`
}

// reviewVerdict is the verdict past review: once the head of an issue's pull request moves after a
// review step of the issue's task has passed (workflow's reviewVerdict, by the step walk), and so
// with no review round open, the agent of each review step of that task that has passed may send
// its verdict on the new head here: the reviewer, and the architect that ran the owner's
// acceptance, which names the issue it is for (ReviewVerdictRequest.Issue). The daemon asks no
// agent for it at such a push. The call is no completion and writes no handoff: it queues one
// intake.ReviewVerdict fact of the issue it names, or of the grant's issue where it names none,
// which the workflow records as that step's verdict at that head, and it moves no phase. The route
// refuses what it can judge from the call alone, each before the fact, so a refused call records
// nothing:
//
//   - VERDICT_CALLER_FORBIDDEN (403): the grant is the controller's, which runs no step.
//   - REVIEWER_VERDICT_REQUIRED (400): the verdict is neither approve nor changes
//     (reviewerVerdictOf).
//   - VERDICT_COMMIT_REQUIRED (400): the call names no commit.
//   - ISSUE_NOT_FOUND (404): the daemon records no such issue, or the grant may not name it: an
//     issue other than the grant's own that it does not architect (verdictIssue). The two are
//     answered in the same words, so a grant cannot tell another tree's issue from a missing one.
//
// The workflow judges the rest on the record under the fact's lock (workflow's reviewVerdict),
// each refusal recording nothing: a claim the record names the agent of no review step of the
// issue's task (VERDICT_CALLER_FORBIDDEN, 403), a caller whose own step has not passed, as the
// step that runs now has not, whose verdict is the reviewer's completion or the owner's sign_off
// or move back (VERDICT_NOT_PAST_REVIEW, 409), a lingering tree (TREE_LINGERING), and a commit
// that is not the head the daemon's record holds for the issue's pull request
// (VERDICT_HEAD_NOT_CURRENT, 409): the record's own head and never GitHub's, as the entry fence
// reads it (behindEntryClause).
//
// The fact is the request's own (requestFactID): two calls are two verdicts, the later one
// standing, so an agent that changes its verdict at one head is heard however often it does.
func (s *server) reviewVerdict(w http.ResponseWriter, r *http.Request) {
	var req ReviewVerdictRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r, field{"grantId", req.GrantID}, field{"summary", req.Summary}) {
		return
	}
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return
	}
	if grant.Controller {
		s.writeFailure(w, r, http.StatusForbidden, "VERDICT_CALLER_FORBIDDEN",
			"review_verdict is the verdict of the agent of a review step of the issue's task, and this call is the controller's, which runs no step; nothing was recorded")
		return
	}
	if s.pool == nil || s.records == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACTS_UNAVAILABLE", "fact intake is unavailable")
		return
	}
	// No plugin before the step verdicts offers this call, so its verdict is read in the verdict's
	// own two words alone.
	verdict, refusal := reviewerVerdictOf(req.Verdict, entryNumber(stepVerdictsContract))
	if refusal != "" {
		s.writeFailure(w, r, http.StatusBadRequest, "REVIEWER_VERDICT_REQUIRED", refusal)
		return
	}
	if req.Commit == "" {
		s.writeFailure(w, r, http.StatusBadRequest, "VERDICT_COMMIT_REQUIRED",
			"a verdict past review is a verdict on the pull request's current head, and this call names no commit: send it again with commit set to that head; nothing was recorded")
		return
	}
	key := cmp.Or(req.Issue, grant.Issue)
	issue, mayName, err := s.verdictIssue(r.Context(), grant, key)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the issue record")
		return
	}
	if !mayName {
		s.writeFailure(w, r, http.StatusNotFound, "ISSUE_NOT_FOUND", fmt.Sprintf(
			"%s is no issue the daemon records that this claim may send a verdict for: a claim sends one for its own issue, and an architect also for an issue of a tree it is an architect of; nothing was recorded", key))
		return
	}
	result, err := s.apply(r.Context(), "api", requestFactID("review-verdict"), intake.ReviewVerdict{Issue: issue.Key, Claim: grant.Claim,
		Verdict: verdict, Commit: req.Commit, Summary: req.Summary})
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not apply the review verdict's fact")
		return
	}
	if result.Refusal != nil {
		s.writeFailure(w, r, result.Refusal.Status, result.Refusal.Code, result.Refusal.Message)
		return
	}
	s.log.Info("api: recorded a review verdict", "issue", issue.Key, "claim", grant.Claim, "phase", issue.Phase,
		"verdict", verdict, "commit", req.Commit)
	s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, EmptyResponse{})
}

// verdictIssue is the record of key, the issue a verdict past review is for, and whether grant may
// name it: its own issue, or, for an architect, an issue of a tree it is an architect of now
// (ownedIssue, record.ArchitectOfTree), where the architect that ran a child's acceptance stands.
// An issue the daemon does not record may be named by no one, so the route answers it and an issue
// grant holds no claim on alike, and a grant learns of another issue only that it may not name it.
func (s *server) verdictIssue(ctx context.Context, grant credential.Grant, key string) (*record.Issue, bool, error) {
	if key != grant.Issue {
		if grant.Role != claim.RoleArchitect {
			return nil, false, nil
		}
		return s.ownedIssue(ctx, key, grant.Claim)
	}
	issue, err := s.recordedIssue(ctx, key)
	return issue, issue != nil, err
}
