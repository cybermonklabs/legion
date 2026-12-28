package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type RetainedReviewRequest struct {
	GrantID string `json:"grantId"`
	record.RetainedReviewReceipt
}

const AnswerRetainedReview AnswerID = "retained-review"

const retainedReviewNotCurrent = "this comparison does not name the current saved review's pinned input, base and attempt. Nothing was recorded."

func (s *server) reportRetainedReview(w http.ResponseWriter, r *http.Request) {
	var req RetainedReviewRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"comparisonId", req.ComparisonID}, field{"inputHead", req.InputHead}, field{"baseRef", req.BaseRef}) {
		return
	}
	if !validRetainedReview(req.RetainedReviewReceipt) {
		s.writeFailure(w, r, http.StatusBadRequest, "RETAINED_REVIEW_INVALID", "give the pinned input commit and either an equal or changed result with the full base commit, or an unreadable result without a base commit")
		return
	}
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return
	}
	if grant.Controller || grant.Role != claim.RoleReviewer {
		s.writeFailure(w, r, http.StatusForbidden, "RETAINED_REVIEW_ROLE", "only the saved input's reviewer can report its comparison")
		return
	}
	if s.pool == nil || s.records == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACTS_UNAVAILABLE", "fact intake is unavailable")
		return
	}
	machine, running := s.supervisor.Machine(grant.Claim)
	if !running {
		s.writeFailure(w, r, http.StatusConflict, "RETAINED_REVIEW_NOT_CURRENT", retainedReviewNotCurrent)
		return
	}
	var refusal *intake.Refusal
	err := store.TransactScoped(r.Context(), s.pool, "keep a retained input review", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := s.records.Issue(ctx, tx, grant.Issue)
		if err != nil {
			return err
		}
		if issue == nil || issue.Lingers() || !record.InWorkflow(*issue) {
			refusal = retainedReviewRefusal()
			return nil
		}
		worker := machine.Claim()
		serving, entry := worker.ServingAt(issue.Generation, phase.Reviewing, grant.Role)
		if serving != issue.Generation || entry <= 0 {
			refusal = retainedReviewRefusal()
			return nil
		}
		run, found, err := s.records.RunOfEntry(ctx, tx, issue.Key, issue.Generation, grant.Claim, grant.Role, entry)
		if err != nil {
			return err
		}
		if !found || run.Claim != grant.Claim || run.Entry.Entry != entry {
			refusal = retainedReviewRefusal()
			return nil
		}
		refusal, err = s.keepRetainedReview(ctx, tx, *issue, run, req.RetainedReviewReceipt)
		return err
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: keep a retained input review", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not keep the retained input review")
		return
	}
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	s.writeAnswer(w, r, AnswerRetainedReview, http.StatusOK, EmptyResponse{})
}

func (s *server) keepRetainedReview(ctx context.Context, tx pgx.Tx, issue record.Issue, run record.Run, reported record.RetainedReviewReceipt) (*intake.Refusal, error) {
	stored, err := s.records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	current, found, err := s.records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, run.Claim)
	if err != nil {
		return nil, err
	}
	if !found || current.Ref != run.Ref || current.Entry.Entry != run.Entry.Entry || current.Mark != record.RunOpen {
		return retainedReviewRefusal(), nil
	}
	kept, err := s.records.RetainedReview(ctx, tx, current.Ref)
	if err != nil {
		return nil, err
	}
	same := kept != nil && *kept == reported
	replayChanged := same && reported.Result == record.RetainedReviewChanged
	target, ok := record.RetainedReviewOf(issue, stored, current)
	if replayChanged {
		target, ok = record.RetainedReviewAttemptOf(issue, stored, current)
	}
	if !ok || target != reported.RetainedReviewTarget {
		return retainedReviewRefusal(), nil
	}
	task, _ := stored.TaskOf(run.Ref.Task().String())
	input, found := stored.TaskOf(task.Needs[0])
	if !found || input.PassedHead != target.InputHead || !input.State.StepsPassed() {
		return retainedReviewRefusal(), nil
	}
	if replayChanged {
		return nil, nil
	}
	pull, err := s.records.PullRequestRowOfTask(ctx, tx, task.ID)
	if err != nil {
		return nil, err
	}
	if pull != nil {
		return retainedReviewRefusal(), nil
	}
	if same {
		return nil, nil
	}
	if result := target.ResultOf(kept); result == record.RetainedReviewEqual || result == record.RetainedReviewChanged {
		return retainedReviewRefusal(), nil
	}
	if err := s.records.KeepRetainedReview(ctx, tx, current, reported); err != nil || reported.Result != record.RetainedReviewChanged {
		return nil, err
	}
	row, err := record.NewOutboxRow(issue.Key, record.PullRequestBranchRead{
		Generation: issue.Generation,
		Repo:       issue.GitHubRepo,
		Branches:   []string{task.BranchOf(issue.Key)},
		Retained: &record.RetainedReviewPullRead{
			Task: task.Task, Claim: current.Claim, Entry: current.Entry.Entry, Receipt: reported,
		},
	}, s.now().UTC())
	if err != nil {
		return nil, err
	}
	return nil, s.records.Enqueue(ctx, tx, row)
}

func validRetainedReview(r record.RetainedReviewReceipt) bool {
	if !commitid.Valid(r.InputHead) {
		return false
	}
	switch r.Result {
	case record.RetainedReviewEqual:
		return commitid.Valid(r.BaseHead)
	case record.RetainedReviewChanged:
		return commitid.Valid(r.BaseHead) && r.BaseHead != r.InputHead
	case record.RetainedReviewUnreadable:
		return r.BaseHead == ""
	default:
		return false
	}
}

func retainedReviewRefusal() *intake.Refusal {
	return &intake.Refusal{Status: http.StatusConflict, Code: "RETAINED_REVIEW_NOT_CURRENT", Message: retainedReviewNotCurrent}
}
