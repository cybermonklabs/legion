package issues

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strconv"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type runLaunchBindingQuery struct {
	ReportWriteRoute *string `query:"report_write_route" enum:"reports,reports-worker-key"`
}

type runLaunchRetirementQuery struct {
	Cancel          bool   `query:"cancel"`
	Downgrade       bool   `query:"downgrade"`
	ObsoleteReceipt string `query:"obsolete_receipt"`
	Result          string `query:"result" enum:"checkout_mismatch"`
}

// submittedLaunch is what a write that binds a launch reads of its request. named is the launch's number as the path
// gives it, and writeRoute what the query report_write_route names, or "".
type submittedLaunch struct {
	report.Binding
	named      string
	writeRoute string
}

func runReportLaunchNumber(named string) (int64, error) {
	number, err := strconv.ParseInt(named, 10, 64)
	if err != nil || number < 1 {
		return 0, core.Errorf(apicode.RunReportInput, "launch number must be a positive integer")
	}
	return number, nil
}

func (s *Server) putRunLaunch(w http.ResponseWriter, r *http.Request) {
	input := submittedLaunch{Binding: core.V2Body[report.Binding](r), named: r.PathValue("number")}
	if route := core.V2Query[runLaunchBindingQuery](r).ReportWriteRoute; route != nil {
		input.writeRoute = *route
	}
	prepare, bind := s.runLaunchSteps(input)
	s.mutateRunReportPrepared(w, r, true, prepare, bind)
}

// runLaunchSteps are the steps of writeRunReport that bind input: the reads before its transaction, and the binding in it.
func (s *Server) runLaunchSteps(input submittedLaunch) (prepare func(*runReportWrite) error, bind func(*runReportWrite) (any, error)) {
	return func(write *runReportWrite) error { return s.prepareRunLaunch(write, input) },
		func(write *runReportWrite) (any, error) { return s.bindReportLaunch(write, input) }
}

func (s *Server) bindReportLaunch(write *runReportWrite, input submittedLaunch) (any, error) {
	id, err := core.RunReportUUID("binding_id", input.BindingID)
	if err != nil {
		return nil, err
	}
	number, err := runReportLaunchNumber(input.named)
	if err != nil {
		return nil, err
	}
	if input.TeamRun != "" {
		return s.bindTaskLaunch(write, input, number, id)
	}
	if input.writeRoute == report.WorkerKeyWriteRoute {
		return nil, core.Errorf(apicode.RunReportInput, "only task launches can require a worker key")
	}
	if !write.writer.ProvesProjectDaemon(write.project) {
		return nil, legionkit.ErrReportDaemon
	}
	if input.Start < 1 || !text.IsSessionID(input.Session) {
		return nil, core.Errorf(apicode.RunReportInput, "a launch requires a session ID and positive start ordinal")
	}
	ctx := write.ctx
	launch := workflowstore.RunLaunch{Run: write.Run, Session: input.Session, BindingID: id, Number: number, Start: input.Start,
		DurableReports: input.writeRoute != ""}
	bound, err := workflowstore.ReadRunLaunch(ctx, write.tx, write.Issue, write.Run, number)
	if err == nil {
		if bound.Placement != nil {
			return nil, legionkit.ErrReportMissing
		}
		if bound.Session == launch.Session && bound.BindingID == launch.BindingID && bound.Start == launch.Start &&
			bound.DurableReports == launch.DurableReports {
			return struct{}{}, nil
		}
		return nil, core.ErrReportStale
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	sealed, err := workflowstore.RunLaunchSealed(ctx, write.tx, write.Issue, write.Run, number)
	if err != nil {
		return nil, err
	}
	if sealed {
		return nil, core.ErrReportStale
	}
	run, err := write.currentRun(input.Start)
	if err != nil {
		return nil, err
	}
	latest, err := run.LatestLaunch(ctx, write.tx)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, err
	case latest.Run == launch.Run:
		if latest.Start != launch.Start || latest.Number >= launch.Number {
			return nil, core.ErrReportStale
		}
	case latest.Start >= launch.Start:
		return nil, core.ErrReportStale
	}
	if latest.Run != "" && latest.Run != write.Run && !latest.Retired {
		state, err := workflowstore.StandingRunReportState(ctx, write.tx, write.Issue, latest.Run)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if state == report.Accepted {
			previous, err := workflowstore.ReadReportRun(ctx, write.tx, write.Issue, latest.Run)
			if err != nil {
				return nil, err
			}
			if previous.Result != "stopped" {
				return nil, ErrReportHeld
			}
		}
	}
	if _, err := workflowstore.StandingRunReportState(ctx, write.tx, write.Issue, write.Run); err == nil {
		return nil, ErrReportHeld
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err := run.BindLaunch(ctx, write.tx, launch); err != nil {
		if store.ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
			return nil, core.Errorf(apicode.RunReportConflict, "the launch binding is already registered")
		}
		return nil, err
	}
	return struct{}{}, nil
}

func (s *Server) deleteRunLaunch(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[runLaunchRetirementQuery](r)
	s.mutateRunReport(w, r, true, func(write *runReportWrite) (any, error) {
		return s.retireReportLaunch(write, r.PathValue("number"), query, r.Header.Get("X-Dispatch-Task-Binding"))
	})
}

func (s *Server) retireReportLaunch(write *runReportWrite, named string, query runLaunchRetirementQuery, binding string) (any, error) {
	number, err := runReportLaunchNumber(named)
	if err != nil {
		return nil, err
	}
	if query.Result != "" && (query.Cancel || query.Downgrade) {
		return nil, core.Errorf(apicode.RunReportInput, "a checkout mismatch requires ordinary retirement")
	}
	if query.Downgrade && query.Cancel {
		return nil, core.Errorf(apicode.RunReportInput, "downgrade retirement cannot force cancellation")
	}
	if query.ObsoleteReceipt != "" && !query.Downgrade {
		return nil, core.Errorf(apicode.RunReportInput, "obsolete_receipt requires downgrade retirement")
	}
	ctx := write.ctx
	launch, err := workflowstore.ReadRunLaunch(ctx, write.tx, write.Issue, write.Run, number)
	if errors.Is(err, pgx.ErrNoRows) {
		if !query.Downgrade || query.ObsoleteReceipt != "" {
			return nil, legionkit.ErrReportMissing
		}
		if err := workflowstore.SealRunLaunch(ctx, write.tx, write.Issue, write.Run, number); err != nil {
			return nil, err
		}
		return report.Retirement{Retired: true}, nil
	}
	if err != nil {
		return nil, err
	}
	if query.Result != "" {
		if launch.Placement == nil || subtle.ConstantTimeCompare([]byte(binding), []byte(launch.BindingID)) != 1 {
			return nil, core.ErrReportStale
		}
		if launch.Retired && query.Result != launch.EndResult {
			return nil, core.ErrReportStale
		}
	}
	if launch.Retired && !query.Downgrade {
		return report.Retirement{Result: launch.EndResult}, nil
	}
	if query.ObsoleteReceipt != "" {
		if err := write.returnObsoleteReport(launch, query.ObsoleteReceipt); err != nil {
			return nil, err
		}
	}
	if !query.Cancel {
		receipt, err := workflowstore.StandingRunReport(ctx, write.tx, write.Issue, write.Run)
		if err == nil && receipt.Launch == uint64(number) && (!query.Downgrade || receipt.Status == report.Accepted) {
			if !launch.Retired {
				return report.Retirement{Receipt: &receipt}, nil
			}
			const reason = "The report's launch was already retired when downgrade preparation read it."
			if err := workflowstore.SetRunReportDisposition(ctx, write.tx, receipt, launch, report.Returned, reason); err != nil {
				return nil, legionkit.TaskWriteError(err)
			}
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	if query.Result != "" {
		if launch.Session != "" {
			return nil, core.ErrReportStale
		}
		placement := launch.Placement
		if !commitid.Valid(placement.Revision) {
			if placement.Revision != "" || placement.PullRequest < 0 || launch.ReadinessRevision <= 0 {
				return nil, core.ErrReportStale
			}
			imported, err := importedTaskWorktreePlacement(ctx, write.tx, write.Issue, write.Run, placement)
			if err != nil {
				return nil, err
			}
			if !imported {
				return nil, core.ErrReportStale
			}
		}
	}
	if !launch.Retired {
		if err := workflowstore.RetireRunLaunch(ctx, write.tx, write.Issue, write.Run, number, query.Result); err != nil {
			return nil, err
		}
		if launch.Placement != nil {
			end := report.LaunchEnd{Attempt: write.Run, Number: number}
			events, err := s.settleEndedMergerCI(ctx, write.tx, write.Issue, end, write.writer.CallerProject, write.writer.Actor)
			if err != nil {
				return nil, err
			}
			write.events = append(write.events, events...)
		}
	}
	return report.Retirement{Result: query.Result, Retired: query.Downgrade}, nil
}

// settleEndedMergerCI settles the held CI of the issue when the launch of run ends: the retirement
// or the recorded end of a merger's launch, or of a generated retrospective's, can release the
// work that it held from a separate CI fix.
func (s *Server) settleEndedMergerCI(ctx context.Context, tx pgx.Tx, issue string, end report.LaunchEnd, callerProject core.ProjectTie, actor model.Actor) ([]model.Event, error) {
	var key, role string
	err := tx.QueryRow(ctx, `select task_key, coalesce(task->>'role', '') from workflow_task_attempts
		where issue_key = $1 and id = $2::uuid`, issue, end.Attempt).Scan(&key, &role)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !workflowstore.GeneratedMerger(key) && !workflowstore.GeneratedRetro(key) && role != "merger" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return legionkit.Of(s.Server).SettleHeldCI(ctx, tx, issue, callerProject, actor, "", end)
}

func (write *runReportWrite) returnObsoleteReport(launch workflowstore.RunLaunch, id string) error {
	id, err := core.RunReportUUID("obsolete_receipt", id)
	if err != nil {
		return err
	}
	ctx := write.ctx
	receipt, err := workflowstore.ReadRunReport(ctx, write.tx, write.Issue, write.Run, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.ErrReportStale
	}
	if err != nil {
		return err
	}
	if !receipt.ForLaunch(write.Issue, write.Run, uint64(launch.Number), launch.Session) {
		return core.ErrReportStale
	}
	switch receipt.Status {
	case report.Accepted:
		const reason = "The report's original launch no longer runs this step."
		return legionkit.TaskWriteError(workflowstore.SetRunReportDisposition(ctx, write.tx, receipt, launch, report.Returned, reason))
	case report.Returned:
		return nil
	default:
		return core.ErrReportStale
	}
}
