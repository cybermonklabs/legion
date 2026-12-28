package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *server) assignedReviewOfClaim(ctx context.Context, grant credential.Grant, issue record.Issue, c supervise.Claim) (*record.ReviewAssignment, error) {
	if grant.Role != claim.RoleReviewer || c.Session == "" || !s.grants.StillMatches(grant, c) {
		return nil, nil
	}
	var assignment *record.ReviewAssignment
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var unserved *record.ReviewAssignment
		if issue.Phase == phase.Verifying || issue.Phase == phase.Done {
			active, err := s.records.ReviewAssignmentOf(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			if active != nil && active.Delivered != nil && active.Delivered.Worker == grant.Claim {
				if active.ServedBy(c, c.Session) {
					assignment = active
					return nil
				}
				unserved = active
			}
		}
		var err error
		assignment, err = record.ReportedAssignedReview(ctx, tx, issue, c)
		if err == nil && assignment == nil {
			assignment = unserved
		}
		return err
	})
	return assignment, err
}

func (s *server) completeAssignedReview(w http.ResponseWriter, r *http.Request, req HandoffCompleteRequest,
	grant credential.Grant, issue record.Issue, c supervise.Claim, a record.ReviewAssignment, at time.Time) dispatch.Handoff {
	const word = "review"
	if req.Verdict != "" || req.PlanRating != nil || req.PlanReason != nil || req.ReturnTo != nil || req.WakeAt != nil ||
		req.LookID != "" || req.MergedPullRequest != nil {
		s.writeFailure(w, r, http.StatusBadRequest, "ASSIGNED_REVIEW_HANDOFF_FIELDS", "Complete the assigned review with its commit and report. The submitted pull request review gives its verdict.")
		return dispatch.Handoff{}
	}
	if req.Report == "" {
		s.writeFailure(w, r, http.StatusBadRequest, "HANDOFF_REPORT_REQUIRED", "Complete the assigned review with its report.")
		return dispatch.Handoff{}
	}
	if refusal := reportInvalid(req.Report); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return dispatch.Handoff{}
	}
	if s.completions == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACTS_UNAVAILABLE", "workflow completion is unavailable")
		return dispatch.Handoff{}
	}
	if !a.ServedBy(c, c.Session) || c.Tree != issue.Tree || req.Commit != a.Head {
		s.writeFailure(w, r, http.StatusConflict, "REVIEW_ASSIGNMENT_STALE",
			"The claim does not serve the current assigned review at the delivered head and joined inputs.")
		return dispatch.Handoff{}
	}
	entry := a.Delivered.Entry
	recordKey := fmt.Sprintf("handoff:assigned-review:%s:%d:%d:%d:%s", issue.Key, a.TreeGeneration, a.Generation, entry, c.Session)
	body, err := json.Marshal(struct {
		Commit, Summary, Report string
		FailedTasks             []string
	}{req.Commit, req.Summary, req.Report, req.FailedTasks})
	if err != nil {
		panic(fmt.Sprintf("api: encode the assigned handoff's key: %v", err))
	}
	digest := sha256.Sum256(body)
	key := recordKey + ":" + hex.EncodeToString(digest[:])
	if a.Delivered.Reported {
		applied, err := intake.Applied(r.Context(), s.pool, "api", []string{key})
		switch {
		case err != nil:
			s.logRequestFailure(r, err, "api: read the completed assigned review", "issue", issue.Key)
			s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the completed assigned review")
		case applied[key]:
			s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
		default:
			s.writeFailure(w, r, http.StatusConflict, retryChangedCode,
				"The assigned review was already reported. Retry the original completion to recover its answer.")
		}
		return dispatch.Handoff{}
	}
	fact := intake.HandoffComplete{Issue: issue.Key, Claim: grant.Claim, Role: claim.RoleReviewer, Task: a.Delivered.PullTask,
		Generation: issue.Generation, Entry: entry, Session: c.Session, Commit: req.Commit, Summary: req.Summary, Report: req.Report,
		Received: at, AssignedReview: true, FailedTasks: req.FailedTasks}
	applying := appliedCompletion{issue: issue.Key, role: claim.RoleReviewer, task: fact.Task, of: phase.Reviewing, word: word, received: "with its assigned review report"}
	ctx := s.readOnce(r.Context(), fact)
	judgment, err := s.applyThrough(ctx, "api", key, fact, workflowcore.Judge(s.completions, key))
	if err == nil && judgment.Duplicate {
		s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
		return dispatch.Handoff{}
	}
	if !errors.Is(err, workflowcore.ErrTakes) {
		s.answerApplied(w, r, applying, judgment, err, dispatch.Handoff{})
		return dispatch.Handoff{}
	}
	wrote, refusal := s.writeHandoffRecord(r, issue.Key, word, c.Session, req.Report, recordKey)
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return dispatch.Handoff{}
	}
	fact.HandoffRecord, fact.HandoffVersion = wrote.ID, wrote.Version
	result, err := s.applyThrough(ctx, "api", key, fact, workflowcore.Completion(s.completions, key))
	if err == nil && result.Duplicate {
		s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
		return dispatch.Handoff{}
	}
	s.answerApplied(w, r, applying, result, err, wrote)
	return wrote
}

var errAssignedReviewReplaced = errors.New("the delivered review assignment was replaced")
var errAssignedReviewReported = errors.New("the delivered review assignment was already reported")

func assignedReviewRequestKey(submitted record.SubmittedReview) string {
	sum := sha256.Sum256([]byte(submitted.Request + ":" + submitted.Session))
	return hex.EncodeToString(sum[:])
}

func (s *server) assignedReviewTarget(ctx context.Context, issue record.Issue, c supervise.Claim, a record.ReviewAssignment,
	req ReviewSubmitRequest) (reviewSubmissionTarget, *intake.Refusal, error) {
	if !a.ServedBy(c, c.Session) {
		return reviewSubmissionTarget{}, &intake.Refusal{Status: http.StatusConflict, Code: "REVIEW_ASSIGNMENT_NOT_SERVED",
			Message: "This claim does not serve the current assigned review."}, nil
	}
	if req.PullRequest != nil && (req.PullRequest.Number != a.Number || !strings.EqualFold(req.PullRequest.Repo, a.Repo)) {
		return reviewSubmissionTarget{}, &intake.Refusal{Status: http.StatusConflict, Code: "REVIEW_PULL_REQUEST_NOT_ASSIGNED",
			Message: "This pull request differs from the delivered pull request assigned to the claim."}, nil
	}
	if req.Head != a.Head {
		return reviewSubmissionTarget{}, &intake.Refusal{Status: http.StatusConflict, Code: "REVIEW_HEAD_MOVED",
			Message: "Submit the assigned review naming the delivered head you read."}, nil
	}
	if a.Delivered.Reported {
		return reviewSubmissionTarget{PullRequest: a.PullRequest()}, nil, nil
	}
	var current *record.StoredPlan
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		current, err = record.CurrentDeliveredReview(ctx, s.records, tx, issue, a)
		return err
	})
	if err != nil {
		return reviewSubmissionTarget{}, nil, err
	}
	if current == nil {
		return reviewSubmissionTarget{}, &intake.Refusal{Status: http.StatusConflict, Code: "REVIEW_ASSIGNMENT_STALE",
			Message: "The delivered pull request or its joined inputs changed. Ask the architect to assign the current review."}, nil
	}
	return reviewSubmissionTarget{PullRequest: a.PullRequest()}, nil, nil
}
