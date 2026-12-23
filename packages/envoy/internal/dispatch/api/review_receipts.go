package api

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func validateReviewReport(ctx context.Context, tx pgx.Tx, issue engineIssue, in engineevent.EngineWorkReportRequest) (string, error) {
	var round, state string
	var reviewed []engineevent.EnginePullRequestHead
	var previous *string
	err := tx.QueryRow(ctx, `select round_id::text,state,pull_requests,report_id::text from work_review_rounds
		where issue_key=$1 and request_id=$2 and run_epoch=$3 and mode_epoch=$4`, issue.Key, in.SessionRequestID, issue.RunEpoch, issue.ModeEpoch).
		Scan(&round, &state, &reviewed, &previous)
	if errors.Is(err, pgx.ErrNoRows) {
		if in.RoundID != nil {
			return "writer_not_permitted", nil
		}
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if in.RoundID == nil || *in.RoundID != round {
		return "writer_not_permitted", nil
	}
	if previous != nil {
		return "round_already_decided", nil
	}
	if state == "superseded" {
		return "revision_moved", nil
	}
	if in.Outcome != "pass" && in.Outcome != "fail" {
		return "", errorf(apicode.StatusWriteInput, "a review needs a pass or fail verdict")
	}
	slices.SortFunc(in.Evidence.PullRequests, func(a, b engineevent.EnginePullRequestHead) int {
		if byRepo := cmp.Compare(a.Repo, b.Repo); byRepo != 0 {
			return byRepo
		}
		return cmp.Compare(a.Number, b.Number)
	})
	if !slices.Equal(reviewed, in.Evidence.PullRequests) {
		return "revision_moved", nil
	}
	return "", nil
}

func (s *server) creditReviewReceipt(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, report engineevent.EngineWorkReport, revision int64) error {
	var round, state string
	var reviewed []engineevent.EnginePullRequestHead
	err := tx.QueryRow(ctx, `select v.round_id::text,v.state,v.pull_requests from work_review_rounds v
		join work_reports r on r.review_round_id=v.round_id and r.issue_key=v.issue_key and r.session_request_id=v.request_id
		where r.issue_key=$1 and r.report_id=$2 and v.report_id is null`, issue.Key, report.ReportID).Scan(&round, &state, &reviewed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if state == "superseded" {
		return nil
	}
	heads, err := reviewHeads(ctx, tx, issue.Key, report.TaskID)
	if err != nil {
		return err
	}
	if !slices.Equal(heads, reviewed) {
		return nil
	}
	var independent bool
	if err := tx.QueryRow(ctx, `select not exists(select 1 from work_reports r join work_session_requests w on w.request_id=r.session_request_id
		where r.issue_key=$1 and r.task_id=$2 and r.state='credited' and w.role='implementer'
		and r.payload->'author'->>'agent_key'=$3)`, issue.Key, report.TaskID, report.Author.AgentKey).Scan(&independent); err != nil {
		return err
	}
	verdict := "changes"
	if report.Outcome == "pass" {
		verdict = "approve"
	}
	if _, err := tx.Exec(ctx, `update work_review_rounds set report_id=$2,verdict=$3,independent=$4,receipt_revision=$5,standing='holds'
		where round_id=$1 and report_id is null`, round, report.ReportID, verdict, independent, revision); err != nil {
		return err
	}
	for _, pr := range reviewed {
		payload := evidenceStandingPayload("review_verdict", report.ReportID, "holds", report.TaskID, report.WorkRound, pr.Repo, pr.Head, revision, &independent)
		if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventEvidenceStandingChanged, payload); err != nil {
			return err
		}
	}
	return nil
}
