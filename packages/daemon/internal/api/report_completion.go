package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runreport"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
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
	key := reportEventID(receipt.ID)
	if refusal, found, err := p.previousReport(ctx, receipt.Issue, key); err != nil || found {
		return decisionFromStored(refusal), err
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
	var returnTo int
	if req.ReturnTo != nil {
		returnTo = *req.ReturnTo
	}
	grant := credential.Grant{Issue: launch.Issue, Claim: worker, Role: role}
	fact := phaseReportFact(position, grant, req, role, position.issue.Generation, entry, "", returnTo, p.now().UTC())
	fact.HandoffRecord, fact.HandoffVersion, fact.Session = receipt.HandoffID, receipt.HandoffVersion, launch.Session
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
		return decisionFromStored(refusal), nil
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
	return reportDecision{disposition: reportApplied}, nil
}

func reportPositionCurrent(position completionPosition, c supervise.Claim, launch record.ReportLaunch) bool {
	return position.issue != nil && !position.noStep && !position.lingers && position.run.Mark == record.RunOpen &&
		position.run.Kept.ID == launch.Run && c.Generation == launch.Launch && c.Session == launch.Session &&
		intake.StepWorkerFence(launch.Issue, claim.Role(launch.Role), claim.Token(launch.Claim), position.stepClaim) == nil
}

func decisionFromStored(refusal *intake.Refusal) reportDecision {
	if refusal != nil {
		return reportDecision{disposition: reportReturned, refusal: refusal}
	}
	return reportDecision{disposition: reportApplied}
}

// KeepForwardReportRefusal records a definite Dispatch refusal and queues one architect notice per forwarded report key.
func KeepForwardReportRefusal(ctx context.Context, pool store.TxPool, records record.Store, issue, run string, write report.Submission, submitErr error, at time.Time) error {
	var refusal *dispatch.Error
	if dispatch.VerdictOf(submitErr) != dispatch.Refused || !errors.As(submitErr, &refusal) ||
		dispatch.NoRoute(submitErr) || dispatch.NoRouteAtV2(submitErr) {
		return nil
	}
	key, err := dispatch.ForwardReportKey(issue, run, write)
	if err != nil {
		return err
	}
	return KeepReportNotice(ctx, pool, records, issue, key,
		"Dispatch refused a forwarded task report. "+storetext.FarSideError(refusal.Message), at)
}

const savedReportNoticeSource = "dispatch-saved-report-notice"

// SavedReportNoticeProcessed reports whether the daemon already queued this saved report notice.
func SavedReportNoticeProcessed(ctx context.Context, pool store.TxPool, records record.Store, key string) (bool, error) {
	return store.ReadOnly(ctx, pool, "read the saved report notice marker", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return records.Processed(ctx, tx, savedReportNoticeSource, key)
	})
}

// KeepSavedReportNotice queues an architect notice once for a saved report and its notice reason.
func KeepSavedReportNotice(ctx context.Context, pool store.TxPool, records record.Store, issue, key, reason string, at time.Time) error {
	return keepReportNotice(ctx, pool, records, savedReportNoticeSource, issue, key, reason, at)
}

// KeepReportNotice queues a notice about a report, or about a launch that Dispatch refuses, for the architect
// of the issue, one for each key.
func KeepReportNotice(ctx context.Context, pool store.TxPool, records record.Store, issue, key, reason string, at time.Time) error {
	return keepReportNotice(ctx, pool, records, "dispatch-report-refused", issue, key, reason, at)
}

func keepReportNotice(ctx context.Context, pool store.TxPool, records record.Store, source, issue, key, reason string, at time.Time) error {
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := records.MarkProcessed(ctx, tx, source, key)
		if err != nil || !fresh {
			return err
		}
		row, err := record.NewOutboxRow(issue, record.Notice{Kind: "message-refused", Role: claim.RoleArchitect, Reason: reason}, at.UTC())
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, row)
	})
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
		if err := runreport.Cancel(ctx, s.pool, client, launch); err != nil {
			return err
		}
	}
	return nil
}
