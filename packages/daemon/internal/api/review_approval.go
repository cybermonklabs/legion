package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const approvalSnapshotQuery = `query($pull:ID!,$after:String){viewer{id login} node(id:$pull){... on PullRequest{
	id number repository{id} headRefOid state reviews(first:100,after:$after){pageInfo{hasNextPage endCursor} nodes{
		fullDatabaseId author{... on Node{id}} body state commit{oid} submittedAt comments{totalCount}
	}}
}}}`

type approvalReview struct {
	DatabaseID  json.Number `json:"fullDatabaseId"`
	Author      struct{ ID string }
	Body        string
	State       string
	Commit      struct{ OID string }
	SubmittedAt time.Time
	Comments    struct{ TotalCount int }
}

type approvalSnapshot struct {
	Actor   string
	Head    string
	State   string
	Reviews []approvalReview
}

func (s *server) readApprovalSnapshot(ctx context.Context, submission record.SubmittedReview) (approvalSnapshot, error) {
	if s.tokens == nil {
		return approvalSnapshot{}, errors.New("the reviewer credential is unavailable")
	}
	github, login, err := s.reviewClient(ctx, submission)
	if err != nil {
		return approvalSnapshot{}, err
	}
	github.API = githubrest.GraphQLEndpoint(s.githubAPI)
	assignment := submission.Assignment
	seen := map[string]bool{}
	var after *string
	var snapshot approvalSnapshot
	for {
		var answer struct {
			Viewer struct{ ID, Login string }
			Node   struct {
				ID         string
				Number     int
				Repository struct{ ID string }
				HeadRefOID string
				State      string
				Reviews    struct {
					Nodes    []approvalReview
					PageInfo struct {
						HasNextPage bool
						EndCursor   string
					}
				}
			}
		}
		if err := github.GraphQL(ctx, approvalSnapshotQuery, map[string]any{"pull": assignment.PullRequestNode, "after": after}, &answer); err != nil {
			return approvalSnapshot{}, err
		}
		if answer.Node.ID != assignment.PullRequestNode || answer.Node.Number != submission.Number || answer.Node.Repository.ID != assignment.RepositoryNode {
			return approvalSnapshot{}, errors.New("GitHub did not prove the original repository and pull request")
		}
		if answer.Viewer.ID == "" || !strings.EqualFold(answer.Viewer.Login, login) ||
			snapshot.Actor != "" && snapshot.Actor != answer.Viewer.ID {
			return approvalSnapshot{}, errors.New("GitHub did not prove the assigned reviewer credential")
		}
		snapshot.Actor, snapshot.Head, snapshot.State = answer.Viewer.ID, answer.Node.HeadRefOID, answer.Node.State
		snapshot.Reviews = append(snapshot.Reviews, answer.Node.Reviews.Nodes...)
		page := answer.Node.Reviews.PageInfo
		if !page.HasNextPage {
			return snapshot, nil
		}
		if page.EndCursor == "" || seen[page.EndCursor] {
			return approvalSnapshot{}, errors.New("GitHub did not provide a complete review list")
		}
		seen[page.EndCursor] = true
		after = &page.EndCursor
	}
}

func (s *server) submitReviewApproval(ctx context.Context, w http.ResponseWriter, r *http.Request, submission record.SubmittedReview, req ReviewSubmitRequest, openEntry bool, refusal *intake.Refusal) {
	var stored *record.SubmittedReview
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = s.records.SubmittedReviewForRequest(ctx, tx, submission.Issue, submission.Request)
		return err
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: read a retained approval submission", "issue", submission.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the original approval submission")
		return
	}
	if stored == nil {
		if refusal != nil {
			s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
			return
		}
		message := "The daemon no longer submits approvals. The original reviewer and immutable pull request must be verified before approving directly. No approval was posted."
		if openEntry && approvalTargetKnown(submission.Assignment) && len(req.Comments) == 0 {
			if instructions, err := s.prepareDirectApproval(ctx, submission, req); err == nil {
				message = instructions
			} else {
				s.logRequestFailure(r, err, "api: prepare the original reviewer to approve directly", "issue", submission.Issue)
			}
		}
		s.writeFailure(w, r, http.StatusConflict, "REVIEW_APPROVAL_DIRECT_REQUIRED", message)
		return
	}
	if stored.ReviewID != 0 {
		s.writeAnswer(w, r, AnswerReviewSubmit, http.StatusOK, ReviewSubmitResponse{ReviewID: stored.ReviewID, Head: stored.Head})
		return
	}
	if !openEntry || submission.Session != stored.Session || stored.ApprovalActor == "" || stored.AttemptedAt == nil ||
		stored.Before == nil || !approvalTargetKnown(stored.Assignment) || len(req.Comments) != 0 {
		s.uncertainApproval(w, r, "The original reviewer, assignment or immutable target was not proved before the attempted approval.")
		return
	}
	snapshot, err := s.readApprovalSnapshot(ctx, *stored)
	if err != nil {
		s.logRequestFailure(r, err, "api: recover a direct approval", "issue", submission.Issue)
		s.uncertainApproval(w, r, "GitHub did not confirm the earlier approval of the original pull request.")
		return
	}
	if snapshot.Actor != stored.ApprovalActor || !recoverApproval(stored, req, snapshot.Reviews) {
		s.uncertainApproval(w, r, "GitHub did not show one matching approval by the original reviewer at the assigned commit.")
		return
	}
	if err := s.finishSubmittedReview(ctx, *stored, false); err != nil {
		s.logRequestFailure(r, err, "api: record a recovered approval", "issue", submission.Issue, "review", stored.ReviewID)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "GitHub holds the approval. Retry the same request to recover its receipt.")
		return
	}
	s.writeAnswer(w, r, AnswerReviewSubmit, http.StatusOK, ReviewSubmitResponse{ReviewID: stored.ReviewID, Head: stored.Head})
}

func approvalTargetKnown(assignment *record.ReviewAssignment) bool {
	return assignment != nil && assignment.Generation > 0 && !assignment.AssignedAt.IsZero() &&
		assignment.RepositoryNode != "" && assignment.PullRequestNode != ""
}

func (s *server) prepareDirectApproval(ctx context.Context, submission record.SubmittedReview, req ReviewSubmitRequest) (string, error) {
	snapshot, err := s.readApprovalSnapshot(ctx, submission)
	if err != nil {
		return "", err
	}
	if snapshot.Head != submission.Head || snapshot.State != "OPEN" {
		return "", errors.New("the original pull request is no longer open at the assigned commit")
	}
	body := reviewPostBody(submission, req.Body)
	if err := s.checkReviewText(ctx, submission, req, body); err != nil {
		return "", err
	}
	submission.Before = make([]int64, 0, len(snapshot.Reviews))
	for _, review := range snapshot.Reviews {
		id, err := review.DatabaseID.Int64()
		if err != nil || id <= 0 {
			return "", errors.New("GitHub listed a review without a database id")
		}
		submission.Before = append(submission.Before, id)
	}
	submission.ApprovalActor = snapshot.Actor
	submission.AttemptedAt = new(s.now().UTC())
	if err := store.TransactScoped(ctx, s.pool, "record authority for a direct approval", treelock.ForIssues(submission.Issue), func(ctx context.Context, tx pgx.Tx) error {
		current, err := record.ActiveReviewAssignment(ctx, s.records, tx, submission.Issue)
		if err != nil {
			return err
		}
		if current == nil || !current.SameAssignment(*submission.Assignment) ||
			current.RepositoryNode != submission.Assignment.RepositoryNode || current.PullRequestNode != submission.Assignment.PullRequestNode {
			return record.ErrReviewAssignmentStale
		}
		session, _, err := s.records.ClaimSession(ctx, tx, submission.Claim)
		if err != nil {
			return err
		}
		if session != submission.Session {
			return errors.New("the original reviewer session is no longer current")
		}
		stored, err := s.records.StartSubmittedReview(ctx, tx, submission)
		if err != nil {
			return err
		}
		if stored.ReviewID != 0 || stored.AttemptedAt == nil || !stored.AttemptedAt.Equal(submission.AttemptedAt.Truncate(time.Microsecond)) ||
			stored.ApprovalActor != submission.ApprovalActor {
			return errors.New("this approval request already has a retained submission")
		}
		return nil
	}); err != nil {
		return "", err
	}
	quote := shellprefix.Literal
	repository := s.serving(ghrepo.MustParse(submission.Repo))
	return fmt.Sprintf("The daemon no longer submits approvals. From the original reviewer session, approve repository node %s directly using this command once. "+
		"It checks the GitHub reviewer and posts to the original pull request ID at the assigned commit. "+
		"After the direct call, retry this legacy request to recover its receipt, including if the reply was lost.\n"+
		"gh approve-direct %s %s %s %s %s %s",
		submission.Assignment.RepositoryNode, quote(repository.String()), quote(submission.ApprovalActor),
		quote(submission.Assignment.RepositoryNode), quote(submission.Assignment.PullRequestNode), quote(submission.Head), quote(body)), nil
}

func recoverApproval(submission *record.SubmittedReview, req ReviewSubmitRequest, listed []approvalReview) bool {
	body := reviewPostBody(*submission, req.Body)
	var recoveredID int64
	var submittedAt time.Time
	for _, review := range listed {
		id, err := review.DatabaseID.Int64()
		if err != nil || id <= 0 || slices.Contains(submission.Before, id) || review.State != "APPROVED" ||
			review.Author.ID != submission.ApprovalActor || review.Commit.OID != submission.Head || review.Body != body ||
			review.SubmittedAt.Before(submission.AttemptedAt.Truncate(time.Second)) || review.Comments.TotalCount != 0 {
			continue
		}
		if recoveredID != 0 {
			return false
		}
		recoveredID, submittedAt = id, review.SubmittedAt
	}
	submission.ReviewID, submission.SubmittedAt = recoveredID, submittedAt
	return recoveredID != 0
}

func (s *server) uncertainApproval(w http.ResponseWriter, r *http.Request, reason string) {
	s.writeFailure(w, r, http.StatusConflict, "REVIEW_APPROVAL_UNCERTAIN", reason+" The assignment remains open. Inspect the original pull request before taking further action.")
}
