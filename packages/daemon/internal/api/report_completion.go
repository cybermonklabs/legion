package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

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
	work := reportWork(opts)
	return work.consumeReport
}

func reportEventID(receipt string) string { return "run-report:" + receipt }

func requestOfReport(receipt report.Receipt) HandoffCompleteRequest {
	return HandoffCompleteRequest{Summary: receipt.Summary, Verdict: receipt.Verdict, Commit: receipt.Commit,
		Report: receipt.Body, ReturnTo: receipt.ReturnTo, FailedTasks: receipt.FailedTasks}
}

type reportDisposition uint8

const (
	reportApplied reportDisposition = iota + 1
	reportReturned
	reportObsolete
)

type reportDecision struct {
	disposition reportDisposition
	refusal     *intake.Refusal
	Started     []claim.Role
	Handoff     dispatch.Handoff
}

func (p *completionWork) consumeReport(ctx context.Context, launch record.ReportLaunch, receipt report.Receipt) (string, string, error) {
	result, err := p.applyReport(ctx, launch, receipt)
	if err != nil {
		return "", "", err
	}
	switch result.disposition {
	case reportApplied:
		return report.Applied, "", nil
	case reportReturned:
		return report.Returned, result.refusal.Message, nil
	case reportObsolete:
		return "", "", nil
	default:
		return "", "", fmt.Errorf("no disposition for report %s", receipt.ID)
	}
}

func (p *completionWork) applyReport(ctx context.Context, launch record.ReportLaunch, receipt report.Receipt) (reportDecision, error) {
	if !receipt.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) || receipt.Status != report.Accepted {
		return reportDecision{}, fmt.Errorf("report %s is not accepted for launch %d of run %s", receipt.ID, launch.Launch, launch.Run)
	}
	if p.pool == nil {
		return reportDecision{}, errors.New("fact intake is unavailable")
	}
	handoff := dispatch.Handoff{ID: receipt.HandoffID, Version: receipt.HandoffVersion}
	key := reportEventID(receipt.ID)
	if refusal, found, err := p.previousReport(ctx, receipt.Issue, key); err != nil || found {
		return decisionFromStored(refusal, handoff), err
	}
	worker := claim.Token(launch.Claim)
	role := claim.Role(launch.Role)
	var c supervise.Claim
	position, err := p.handoffPosition(ctx, launch.Issue, role, worker, nil, &c, false)
	if err != nil {
		return reportDecision{}, err
	}
	if !reportPositionCurrent(position, c, launch) {
		return reportDecision{disposition: reportObsolete}, nil
	}
	req := requestOfReport(receipt)
	entry := position.run.Entry.Entry
	proof, unread, problem := p.completionEvidence(ctx, position, req, role, entry, key, true, nil)
	if problem != nil {
		if problem.tryAgain {
			return reportDecision{}, problem
		}
		return reportDecision{disposition: reportReturned, refusal: &problem.refusal}, nil
	}
	if unread {
		return reportDecision{}, retryingCompletion(http.StatusBadGateway, "REPORT_EVIDENCE_UNAVAILABLE", "could not read the implementation pull request")
	}
	var returnTo int
	if req.ReturnTo != nil {
		returnTo = *req.ReturnTo
	}
	grant := credential.Grant{Issue: launch.Issue, Claim: worker, Role: role}
	fact := phaseReportFact(position, grant, req, role, position.issue.Generation, entry, "", returnTo, proof, false, p.now().UTC())
	fact.HandoffRecord, fact.HandoffVersion, fact.Session = handoff.ID, handoff.Version, launch.Session
	outcome, err := p.applyCompletion(ctx, key, fact)
	if err != nil {
		return reportDecision{}, err
	}
	if outcome.Duplicate || outcome.Refusal != nil && outcome.Refusal.Code == workflowcore.AlreadyRecordedCode {
		refusal, found, err := p.previousReport(ctx, receipt.Issue, key)
		if err != nil {
			return reportDecision{}, err
		}
		if !found {
			return reportDecision{}, fmt.Errorf("the completion for report %s was not recorded", receipt.ID)
		}
		return decisionFromStored(refusal, handoff), nil
	}
	if outcome.Refusal != nil {
		current, err := p.handoffPosition(ctx, launch.Issue, role, worker, nil, &c, false)
		if err != nil {
			return reportDecision{}, err
		}
		if !reportPositionCurrent(current, c, launch) {
			return reportDecision{disposition: reportObsolete}, nil
		}
		return reportDecision{disposition: reportReturned, refusal: outcome.Refusal}, nil
	}
	if p.handoffCompleted != nil {
		p.handoffCompleted(receipt.Issue, position.task)
	}
	return reportDecision{disposition: reportApplied, Started: outcome.Started, Handoff: handoff}, nil
}

func reportPositionCurrent(position completionPosition, c supervise.Claim, launch record.ReportLaunch) bool {
	return position.issue != nil && !position.noStep && !position.lingers && position.run.Mark == record.RunOpen &&
		position.run.Kept.ID == launch.Run && c.Generation == launch.Launch && c.Session == launch.Session &&
		intake.StepWorkerFence(launch.Issue, claim.Role(launch.Role), claim.Token(launch.Claim), position.stepClaim) == nil
}

func decisionFromStored(refusal *intake.Refusal, handoff dispatch.Handoff) reportDecision {
	if refusal != nil {
		return reportDecision{disposition: reportReturned, refusal: refusal}
	}
	return reportDecision{disposition: reportApplied, Handoff: handoff}
}

// forwardBoundCompletionLocked forwards a completion under the issue's lock, which the outbox
// also takes to read the same run's report. It holds the lock for the forward alone: the lock is
// not re-entrant, and a completion that forwards nothing goes on to write a handoff record, whose
// write can re-enter this route for the same issue.
func (s *server) forwardBoundCompletionLocked(w http.ResponseWriter, r *http.Request, c supervise.Claim, position completionPosition, issue string,
	req HandoffCompleteRequest) (reportDecision, bool) {
	defer s.issueLocks.Lock(issue)()
	return s.forwardBoundCompletion(w, r, c, position, req)
}

func (s *server) forwardBoundCompletion(w http.ResponseWriter, r *http.Request, c supervise.Claim, position completionPosition, req HandoffCompleteRequest) (reportDecision, bool) {
	client, capable := s.dispatch.(dispatch.RunReports)
	if !capable {
		return reportDecision{}, false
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
		return reportDecision{}, true
	}
	if !found || launch.Session != c.Session || launch.Launch != c.Generation {
		return reportDecision{}, false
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
		return reportDecision{}, true
	}
	if !receipt.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) {
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_WRITE_FAILED", "Dispatch returned a receipt for another launch; send this report again unchanged")
		return reportDecision{}, true
	}
	switch receipt.Status {
	case report.Applied:
		s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
		return reportDecision{disposition: reportApplied, Handoff: dispatch.Handoff{ID: receipt.HandoffID, Version: receipt.HandoffVersion}}, true
	case report.Returned:
		s.writeFailure(w, r, http.StatusConflict, "REPORT_RETURNED", receipt.Reason)
		return reportDecision{}, true
	case report.Accepted:
		work := s.completionWork()
		result, err := work.applyReport(r.Context(), launch, receipt)
		switch {
		case err != nil:
			s.logRequestFailure(r, err, "api: apply a Dispatch report", "issue", launch.Issue, "receipt", receipt.ID)
			var problem *completionProblem
			if errors.As(err, &problem) {
				s.writeFailure(w, r, problem.refusal.Status, problem.refusal.Code, problem.refusal.Message)
			} else {
				s.writeFailure(w, r, http.StatusBadGateway, "REPORT_EVIDENCE_UNAVAILABLE", "could not apply this accepted report")
			}
		case result.disposition == reportApplied:
			s.writeAnswer(w, r, AnswerHandoffComplete, http.StatusOK, HandoffCompleteResponse{})
		case result.disposition == reportReturned:
			s.writeFailure(w, r, result.refusal.Status, result.refusal.Code, result.refusal.Message)
		case result.disposition == reportObsolete:
			s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NOT_CURRENT_STEP", "the reported launch no longer runs this step")
		default:
			s.writeFailure(w, r, http.StatusBadGateway, "REPORT_EVIDENCE_UNAVAILABLE", "could not determine whether the report was applied")
		}
		return result, true
	default:
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_WRITE_FAILED", "Dispatch returned no report decision")
		return reportDecision{}, true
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
