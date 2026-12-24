package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type ReportCompleter func(context.Context, record.ReportLaunch, report.Receipt) (status, reason string, err error)

func NewReportCompleter(opts Options) ReportCompleter {
	s := newServer(opts)
	return s.consumeReport
}

func reportEventID(receipt string) string { return "run-report:" + receipt }

func requestOfReport(receipt report.Receipt) HandoffCompleteRequest {
	return HandoffCompleteRequest{Summary: receipt.Summary, Verdict: receipt.Verdict, Commit: receipt.Commit,
		Report: receipt.Body, ReturnTo: receipt.ReturnTo, FailedTasks: receipt.FailedTasks}
}

func (s *server) consumeReport(ctx context.Context, launch record.ReportLaunch, receipt report.Receipt) (string, string, error) {
	if !receipt.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) {
		return "", "", fmt.Errorf("report %s does not name the bound launch of run %s", receipt.ID, launch.Run)
	}
	worker := claim.Token(launch.Claim)
	grant := credential.Grant{Issue: receipt.Issue, Claim: worker, Role: claim.Role(launch.Role)}
	request := (&http.Request{Method: http.MethodPut, URL: &url.URL{Path: "/legion/v1/handoff/complete"}, Header: make(http.Header)}).WithContext(ctx)
	answer := &heldAnswer{header: make(http.Header)}
	s.answerClaimCompletion(answer, request, grant, requestOfReport(receipt), &receipt)
	if answer.status < 400 {
		if answer.status == http.StatusNoContent {
			return "", "", nil
		}
		return report.Applied, "", nil
	}
	var failure Failure
	if err := json.Unmarshal(answer.body.Bytes(), &failure); err != nil {
		return "", "", fmt.Errorf("read the decision for report %s: %w", receipt.ID, err)
	}
	if answer.status >= 500 || failure.Code == "ATTESTATION_INPUT_RUNNING" || failure.Code == "ATTESTATION_WAITING" {
		return "", "", fmt.Errorf("%s: %s", failure.Code, failure.Error)
	}
	switch failure.Code {
	case "ISSUE_NOT_FOUND", "HANDOFF_NOT_CURRENT_PHASE", "HANDOFF_NOT_CURRENT_STEP", "HANDOFF_RUN_SUPERSEDED", "HANDOFF_STALE_ENTRY", "HANDOFF_STALE_GENERATION", "TREE_LINGERING":
		return "", "", nil
	}
	return report.Returned, strings.TrimSpace(failure.Error), nil
}

func (s *server) answerAppliedReport(w http.ResponseWriter, r *http.Request, issue, receipt string) bool {
	key := reportEventID(receipt)
	applied, err := intake.Applied(r.Context(), s.pool, "api", []string{key})
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read whether this report was applied")
		return true
	}
	if !applied[key] {
		return false
	}
	var refusal *intake.Refusal
	err = store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		refusal, err = workflowcore.CompletionRefusal(ctx, tx, issue, key)
		return err
	})
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the report's decision")
		return true
	}
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
	} else {
		s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
	}
	return true
}

func (s *server) forwardBoundCompletion(w http.ResponseWriter, r *http.Request, c supervise.Claim, position completionPosition, req HandoffCompleteRequest) (*report.Receipt, bool) {
	client, capable := s.dispatch.(dispatch.RunReports)
	if !capable {
		return nil, false
	}
	var launch record.ReportLaunch
	var found bool
	err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		launch, found, err = record.GivenReportLaunch(ctx, tx, position.run.Kept.ID)
		return err
	})
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the report's launch")
		return nil, true
	}
	if !found || launch.Session != c.Session || launch.Launch != c.Generation {
		return nil, false
	}
	receipt, err := client.SubmitRunReport(r.Context(), launch.Issue, launch.Run, report.Submission{
		Launch: launch.Launch, BindingID: launch.BindingID, Session: launch.Session, Facts: req.reportFacts(),
	})
	if err != nil {
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Status >= 400 && refusal.Status < 500 {
			s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		} else {
			s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_WRITE_FAILED", "Dispatch did not answer this report; send it again unchanged")
		}
		return nil, true
	}
	if !receipt.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) {
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_WRITE_FAILED", "Dispatch returned a receipt for another launch; send this report again unchanged")
		return nil, true
	}
	switch receipt.Status {
	case report.Applied:
		s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
		return nil, true
	case report.Returned:
		s.writeFailure(w, r, http.StatusConflict, "REPORT_RETURNED", receipt.Reason)
		return nil, true
	case report.Accepted:
		return &receipt, true
	default:
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_WRITE_FAILED", "Dispatch returned no report decision")
		return nil, true
	}
}

func (s *server) cancelTaskReports(ctx context.Context, issue, task string) error {
	client, ok := s.dispatch.(dispatch.RunReports)
	if !ok {
		return nil
	}
	var launches []record.ReportLaunch
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		launches, err = record.TaskReportLaunches(ctx, tx, issue, task)
		return err
	})
	if err != nil {
		return err
	}
	for _, launch := range launches {
		if err := client.CancelReportLaunch(ctx, issue, launch.Run, launch.Launch); err != nil {
			return err
		}
		if err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.SetReportLaunchRetired(ctx, tx, launch)
		}); err != nil {
			return err
		}
	}
	return nil
}
