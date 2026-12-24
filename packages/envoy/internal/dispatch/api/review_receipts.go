package api

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func reviewReportRound(ctx context.Context, tx pgx.Tx, issue engineIssue, in engineevent.EngineWorkReportRequest) (*string, bool, error) {
	var round string
	var decided bool
	err := tx.QueryRow(ctx, `select round_id::text,report_id is not null from work_review_rounds
		where issue_key=$1 and request_id=$2`, issue.Key, in.SessionRequestID).Scan(&round, &decided)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &round, decided && in.RoundID != nil && round == *in.RoundID, nil
}

func sameReviewPullRequests(a, b []engineevent.EnginePullRequestHead, exact bool) bool {
	if len(a) != len(b) {
		return false
	}
	for _, pr := range a {
		if !slices.ContainsFunc(b, func(other engineevent.EnginePullRequestHead) bool {
			return pr.Repo == other.Repo && pr.Number == other.Number && (!exact || pr.Head == other.Head)
		}) {
			return false
		}
	}
	return true
}

func (s *server) creditReviewReceipt(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, report engineevent.EngineWorkReport, revision int64, sourceIssue string) (bool, error) {
	var round, submitted, state *string
	var reviewed []engineevent.EnginePullRequestHead
	var decided *bool
	err := tx.QueryRow(ctx, `select v.round_id::text,r.submitted_review_round_id::text,v.state,v.pull_requests,v.report_id is not null
		from work_reports r left join work_review_rounds v
		on r.review_round_id=v.round_id and r.issue_key=v.issue_key and r.session_request_id=v.request_id
		where r.issue_key=$1 and r.report_id=$2`, issue.Key, report.ReportID).Scan(&round, &submitted, &state, &reviewed, &decided)
	if err != nil {
		return false, err
	}
	if round == nil {
		return submitted == nil, nil
	}
	if submitted == nil || *submitted != *round || *state == "superseded" || *decided ||
		(report.Outcome != "pass" && report.Outcome != "fail") || !sameReviewPullRequests(reviewed, report.Evidence.PullRequests, true) {
		return false, nil
	}
	heads, err := reviewHeads(ctx, tx, issue.Key, report.TaskID)
	if err != nil {
		return false, err
	}
	if !sameReviewPullRequests(heads, reviewed, false) {
		return false, nil
	}
	independent, err := independentOfImplementation(ctx, tx, issue.Key, report.TaskID, report.Author.AgentKey)
	if err != nil {
		return false, err
	}
	verdict, standing := "changes", "holds"
	if report.Outcome == "pass" {
		verdict = "approve"
	}
	if !sameReviewPullRequests(heads, reviewed, true) {
		standing = "unread"
	}
	if _, err := tx.Exec(ctx, `update work_review_rounds set report_id=$2,verdict=$3,independent=$4,receipt_revision=$5,standing=$6
		where round_id=$1 and report_id is null`, *round, report.ReportID, verdict, independent, revision, standing); err != nil {
		return false, err
	}
	for _, pr := range reviewed {
		architect, engine := evidenceStandingEnvelopes(issue, "review_verdict", report.ReportID, standing, report.TaskID, report.WorkRound, pr.Repo, pr.Head, revision, &independent)
		if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventEvidenceStandingChanged, architect, engine); err != nil {
			return false, err
		}
	}
	if verdict == "approve" && !slices.Contains(report.Attests, report.TaskID) {
		if err := s.captureReportStanding(ctx, tx, issue, actor, &report, revision, sourceIssue, []string{report.TaskID}, true); err != nil {
			return false, err
		}
	}
	if standing == "unread" {
		_, err := tx.Exec(ctx, `select check_states_owe($1)`, issue.Key)
		return err == nil, err
	}
	return true, nil
}
