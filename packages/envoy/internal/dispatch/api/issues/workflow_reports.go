package issues

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

type runReportReturnInput struct {
	Reason string `json:"reason" required:"true"`
}

type runLaunchBindingQuery struct {
	ReportWriteRoute *string `query:"report_write_route" enum:"reports"`
}

type runLaunchRetirementQuery struct {
	Cancel          bool   `query:"cancel"`
	Downgrade       bool   `query:"downgrade"`
	ObsoleteReceipt string `query:"obsolete_receipt"`
	Result          string `query:"result" enum:"checkout_mismatch"`
}

func runReportLaunchNumber(r *http.Request) (int64, error) {
	number, err := strconv.ParseInt(r.PathValue("number"), 10, 64)
	if err != nil || number < 1 {
		return 0, core.Errorf(apicode.RunReportInput, "launch number must be a positive integer")
	}
	return number, nil
}

var (
	ErrReportHeld       = core.Errorf(apicode.RunReportConflict, "the run already holds a report that has not been returned")
	errReportWriteRoute = core.Errorf(apicode.RunReportConflict, "the launch was not bound for durable report submission")
)

type runReportWrite struct {
	core.RunReportTarget `dispatch:"private"`
	request              *http.Request
	tx                   pgx.Tx
	writer               core.IssueWriter
	project              string
	teamProject          string
	teamIssue            string
	open                 bool
	events               []model.Event
	defaultHead          taskLaunchHead
	readGitHub           bool
	review               reviewLaunchProof
	at                   time.Time
	directTask           bool
}

func (s *Server) mutateRunReport(w http.ResponseWriter, r *http.Request, daemonOnly bool, run func(*runReportWrite) (any, error)) {
	s.mutateRunReportPrepared(w, r, daemonOnly, nil, run)
}

func (s *Server) mutateRunReportPrepared(w http.ResponseWriter, r *http.Request, daemonOnly bool, prepare func(*runReportWrite) error, run func(*runReportWrite) (any, error)) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.mutateRunReportPrepared(w, r, daemonOnly, prepare, run)
	}) {
		return
	}
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	target, err := core.RunReportTargetOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	if access.HidesIssue(ctx, target.Issue) {
		core.WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	prepared := runReportWrite{RunReportTarget: target, request: r, writer: writer}
	if prepare != nil {
		if err := prepare(&prepared); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	answer, events, err := s.commitRunReport(prepared, daemonOnly, run)
	if err != nil {
		var refusal *apicode.Refused
		if errors.As(err, &refusal) && refusal.Code == apicode.RunReportPullIdentityUnavailable {
			s.rememberPendingRunReport(prepared, refusal)
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	if refused, ok := answer.(runReportRefusal); ok {
		core.WriteError(w, r, refused.code, refused.message)
		return
	}
	if len(events) != 0 {
		s.Publish(ctx, events...)
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) commitRunReport(write runReportWrite, daemonOnly bool, run func(*runReportWrite) (any, error)) (any, []model.Event, error) {
	r, writer, target := write.request, write.writer, write.RunReportTarget
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)
	if err := core.RefuseMissingIssue(ctx, tx, target.Issue); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = core.Errorf(apicode.IssueNotFound, "issue not found")
		}
		return nil, nil, err
	}
	write.tx = tx
	teamProject, teamIssue, err := core.TaskRunAuthority(ctx, tx, target.Issue, target.Run)
	if err != nil {
		return nil, nil, err
	}
	if daemonOnly && teamProject != "" && !writer.ProvesProjectDaemon(teamProject) {
		return nil, nil, legionkit.ErrReportDaemon
	}
	err = store.LockOwnersAndRead(ctx, tx, legionkit.TaskTakeOwners(target.Issue, teamIssue),
		`select project_key, closed_at is null from issues where key = $1`, []any{target.Issue}, &write.project, &write.open)
	if errors.Is(err, pgx.ErrNoRows) {
		err = core.Errorf(apicode.IssueNotFound, "issue not found")
	}
	if err != nil {
		return nil, nil, err
	}
	write.teamProject, write.teamIssue, err = core.TaskRunAuthority(ctx, tx, target.Issue, target.Run)
	if err == nil {
		err = core.TaskSourceScope(ctx, tx, writer, target.Issue)
	}
	if err != nil {
		return nil, nil, err
	}
	if teamIssue != write.teamIssue {
		return nil, nil, core.ErrReportStale
	}
	if daemonOnly && !writer.ProvesProjectDaemon(write.executingProject()) {
		return nil, nil, legionkit.ErrReportDaemon
	}
	if write.readGitHub {
		if err := s.RecheckBrokerWriter(r, tx, writer.Caller); err != nil {
			return nil, nil, core.RefuseWrite(ctx, core.WriteCredentialOf(ctx), err)
		}
	}
	write.at = s.Clock().Now().UTC()
	answer, err := run(&write)
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return answer, write.events, nil
}

func (write *runReportWrite) reportPullIdentity(pull *report.ResultPullRequest, launch workflowstore.RunLaunch, requireIdentity bool) (workflowstore.ReportPullIdentity, error) {
	placement := launch.Placement
	if pull == nil && placement != nil && placement.Repository != "" && placement.PullRequest > 0 {
		pull = &report.ResultPullRequest{Repository: placement.Repository, Number: placement.PullRequest}
	}
	if pull == nil {
		return workflowstore.ReportPullIdentity{}, nil
	}
	ctx := write.request.Context()
	var unknown workflowstore.ReportPullIdentity
	placed := placement != nil && strings.EqualFold(placement.Repository, pull.Repository)
	ownPull := placed && placement.PullRequest == pull.Number
	unanchored := placed && placement.RepositoryID == 0
	expectedPullID := pull.PullID
	var fixedRepositoryID int64
	switch {
	case unanchored && placement.PullID > 0:
		if requireIdentity {
			return unknown, conflictingReportPull(pull, "its launch recorded a pull ID without its repository ID")
		}
		if ownPull && expectedPullID > 0 && expectedPullID != placement.PullID {
			return unknown, conflictingReportPull(pull, "the pull_id this report sends differs from the ID its launch recorded")
		}
		return unknown, nil
	case placed && placement.RepositoryID > 0:
		fixedRepositoryID = placement.RepositoryID
		if pull.RepositoryID > 0 && pull.RepositoryID != fixedRepositoryID ||
			ownPull && placement.PullID > 0 && expectedPullID > 0 && expectedPullID != placement.PullID {
			return unknown, conflictingReportPull(pull, "the repository_id and pull_id this report sends differ from the IDs its launch recorded")
		}
		if ownPull && expectedPullID == 0 {
			expectedPullID = placement.PullID
		}
	case unanchored:
		id, err := write.reportRepositoryID(pull, requireIdentity)
		if err != nil {
			return unknown, err
		}
		fixedRepositoryID = id
		if id > 0 && pull.RepositoryID > 0 && pull.RepositoryID != id {
			return unknown, conflictingReportPull(pull, fmt.Sprintf("the report's repository ID differs from the one Dispatch holds for %s", placement.Repository))
		}
	}

	// A report's IDs can only bridge names if the launch did not name a repository,
	// or if Dispatch already knows the ID of the repository the launch named.
	allowOtherNames := fixedRepositoryID > 0 || !placed
	repositoryID := fixedRepositoryID
	if repositoryID == 0 {
		repositoryID = pull.RepositoryID
	}
	if requireIdentity && repositoryID == 0 && !placed {
		return unknown, core.Errorf(apicode.RunReportInput,
			"the launch recorded no matching repository, so the result pull request %s#%d must carry its repository_id and pull_id", pull.Repository, pull.Number)
	}
	var observed workflowstore.ReportPullIdentity
	var otherRepositoryAtName bool
	var err error
	if requireIdentity && unanchored && fixedRepositoryID == 0 {
		observed, err = workflowstore.ReadNamedPullIdentity(ctx, write.tx, write.Issue, pull.Repository, pull.Number)
		if observed.Known() && repositoryID > 0 && observed.RepositoryID != repositoryID {
			observed, otherRepositoryAtName = unknown, true
		}
	} else {
		observed, otherRepositoryAtName, err = workflowstore.ReadReportPullIdentityInRepository(ctx, write.tx, write.Issue,
			pull.Repository, pull.Number, repositoryID, allowOtherNames)
	}
	if errors.Is(err, workflowstore.ErrReportPullObservationsDisagree) {
		return unknown, conflictingReportPull(pull, "Dispatch holds observations of the pull request with different IDs")
	}
	if err != nil {
		return unknown, err
	}
	if !observed.Known() {
		if !requireIdentity {
			return unknown, nil
		}
		reason := "Dispatch has no recorded observation of this pull request with both IDs"
		if otherRepositoryAtName {
			reason = "the recorded observation under this name is from a different repository. Dispatch is waiting for the observation in the repository this report must match"
		}
		if unanchored && fixedRepositoryID == 0 {
			reason += ". " + unanchoredReportReason(pull.Repository)
		}
		return unknown, pendingReportPull(pull, reason)
	}
	if expectedPullID > 0 && expectedPullID != observed.PullID {
		return unknown, conflictingReportPull(pull, "Dispatch's observation has IDs that differ from the IDs this report must match")
	}
	if requireIdentity && unanchored {
		if err := write.recordLaunchIdentity(launch, observed, ownPull); err != nil {
			return unknown, err
		}
	}
	return observed, nil
}

func (write *runReportWrite) reportRepositoryID(pull *report.ResultPullRequest, requireIdentity bool) (int64, error) {
	ctx := write.request.Context()
	projectID, err := workflowstore.ReadProjectRepositoryID(ctx, write.tx, write.project, pull.Repository)
	if err != nil || !requireIdentity {
		return projectID, err
	}
	held, err := workflowstore.HeldRepositoryIDs(ctx, write.tx, write.Issue, write.Run, pull.Repository)
	if err != nil {
		return 0, err
	}
	switch len(held) {
	case 0:
		return projectID, nil
	case 1:
		if projectID > 0 && held[0] != projectID {
			return 0, conflictingReportPull(pull, "the repository ID Dispatch holds for the launch differs from the project's recorded repository ID")
		}
		return held[0], nil
	default:
		return 0, conflictingReportPull(pull, fmt.Sprintf("Dispatch holds different repository IDs for %s in this attempt and %s", pull.Repository, write.Issue))
	}
}

func unanchoredReportReason(repository string) string {
	return fmt.Sprintf("Dispatch needs a complete observation under %s. A newer complete observation under that name from another repository keeps the report pending. After a rename, confirm a new launch that names the current repository if Dispatch cannot establish the old name's repository ID", repository)
}

// recordLaunchIdentity fills a placement that still has no repository ID. A different pull
// establishes the repository without supplying the launch's pull ID.
func (write *runReportWrite) recordLaunchIdentity(launch workflowstore.RunLaunch, id workflowstore.ReportPullIdentity, ownPull bool) error {
	pullID := int64(0)
	if ownPull {
		pullID = id.PullID
	}
	recorded, err := workflowstore.RecordTaskLaunchIdentity(write.request.Context(), write.tx, write.Issue, write.Run, launch.Number, id.RepositoryID, pullID)
	if err != nil {
		return err
	}
	if !recorded {
		return core.ErrReportStale
	}
	return nil
}

func pendingReportPull(pull *report.ResultPullRequest, reason string) error {
	return core.Errorf(apicode.RunReportPullIdentityUnavailable,
		"Dispatch cannot confirm the original identity of %s#%d yet. %s. Dispatch records pull request IDs from a GitHub pull_request webhook (/webhook/github). Keep this report pending and retry the same submission once Dispatch has the required evidence.", pull.Repository, pull.Number, reason)
}

func conflictingReportPull(pull *report.ResultPullRequest, reason string) error {
	return core.Errorf(apicode.RunReportConflict, "Dispatch refuses the identity of %s#%d: %s.", pull.Repository, pull.Number, reason)
}

func (write *runReportWrite) executingProject() string {
	if write.teamProject != "" {
		return write.teamProject
	}
	return write.project
}

func (write *runReportWrite) projectedRun() (workflowstore.ReportRun, error) {
	run, err := workflowstore.ReadReportRun(write.request.Context(), write.tx, write.Issue, write.Run)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && run.Writer != core.LegionDaemonSessionPrefix+write.project) {
		return workflowstore.ReportRun{}, legionkit.ErrReportMissing
	}
	return run, err
}

func (write *runReportWrite) currentRun(startOrdinal int64) (workflowstore.ReportRun, error) {
	if !write.open {
		return workflowstore.ReportRun{}, core.ErrIssueClosed
	}
	run, err := write.projectedRun()
	if err != nil {
		return workflowstore.ReportRun{}, err
	}
	if run.StartedAt == nil || run.Ended || run.Result != "" ||
		(run.StartOrdinal != nil && *run.StartOrdinal != startOrdinal) {
		return workflowstore.ReportRun{}, core.ErrReportStale
	}
	blocked, err := run.SupersededOrUnresolved(write.request.Context(), write.tx, startOrdinal)
	if blocked {
		return workflowstore.ReportRun{}, core.ErrReportStale
	}
	return run, err
}

func (s *Server) putRunLaunch(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReportPrepared(w, r, true, s.prepareRunLaunch, bindReportLaunch)
}

func bindReportLaunch(write *runReportWrite) (any, error) {
	r := write.request
	input := core.V2Body[report.Binding](r)
	id, err := core.RunReportUUID("binding_id", input.BindingID)
	if err != nil {
		return nil, err
	}
	number, err := runReportLaunchNumber(r)
	if err != nil {
		return nil, err
	}
	if input.TeamRun != "" {
		return bindTaskLaunch(write, input, number, id)
	}
	if !write.writer.ProvesProjectDaemon(write.project) {
		return nil, legionkit.ErrReportDaemon
	}
	if input.Start < 1 || !text.IsSessionID(input.Session) {
		return nil, core.Errorf(apicode.RunReportInput, "a launch requires a session ID and positive start ordinal")
	}
	ctx := r.Context()
	launch := workflowstore.RunLaunch{Run: write.Run, Session: input.Session, BindingID: id, Number: number, Start: input.Start,
		DurableReports: core.V2Query[runLaunchBindingQuery](r).ReportWriteRoute != nil}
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
	s.mutateRunReport(w, r, true, s.retireReportLaunch)
}

func (s *Server) retireReportLaunch(write *runReportWrite) (any, error) {
	number, err := runReportLaunchNumber(write.request)
	if err != nil {
		return nil, err
	}
	query := core.V2Query[runLaunchRetirementQuery](write.request)
	if query.Result != "" && (query.Cancel || query.Downgrade) {
		return nil, core.Errorf(apicode.RunReportInput, "a checkout mismatch requires ordinary retirement")
	}
	if query.Downgrade && query.Cancel {
		return nil, core.Errorf(apicode.RunReportInput, "downgrade retirement cannot force cancellation")
	}
	if query.ObsoleteReceipt != "" && !query.Downgrade {
		return nil, core.Errorf(apicode.RunReportInput, "obsolete_receipt requires downgrade retirement")
	}
	ctx := write.request.Context()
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
		binding := write.request.Header.Get("X-Dispatch-Task-Binding")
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
			if err := s.releaseMergerCI(write); err != nil {
				return nil, err
			}
		}
	}
	return report.Retirement{Result: query.Result, Retired: query.Downgrade}, nil
}

func (s *Server) releaseMergerCI(write *runReportWrite) error {
	ctx := write.request.Context()
	var key string
	err := write.tx.QueryRow(ctx, `select task_key from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
		write.Issue, write.Run).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !workflowstore.GeneratedMerger(key) {
		return nil
	}
	if err != nil {
		return err
	}
	workflow, err := workflowstore.ReadTaskWorkflow(legionkit.TaskDependencyContext(ctx, write.writer.CallerProject), write.tx, write.Issue)
	if err != nil {
		return err
	}
	task, err := workflow.ReleaseMergerCI(ctx, write.tx, write.Run)
	if err != nil || task == "" {
		return err
	}
	event, err := s.AppendEvent(ctx, write.tx, model.WorkflowTaskChanged.New(
		core.IssueOwner(write.Issue).Event(write.writer.Actor), write.writer.Actor, report.TaskChanged{Task: task}))
	if err != nil {
		return err
	}
	write.events = append(write.events, event)
	return nil
}

func (write *runReportWrite) returnObsoleteReport(launch workflowstore.RunLaunch, id string) error {
	id, err := core.RunReportUUID("obsolete_receipt", id)
	if err != nil {
		return err
	}
	ctx := write.request.Context()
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

func reportSubmitter(r *http.Request, writer core.IssueWriter, project string, input report.Submission, launch workflowstore.RunLaunch) (model.Actor, error) {
	session := launch.Session
	if session == "" {
		return model.Actor{}, core.ErrReportSession
	}
	if writer.ProvesProjectDaemon(project) {
		if input.Session != session {
			return model.Actor{}, core.ErrReportSession
		}
		return model.Actor{Kind: "session", ID: session, Act: &model.ActorAct{Session: writer.Actor.ID, SessionProven: true}}, nil
	}
	if writer.Caller.ID != session {
		return model.Actor{}, core.ErrReportSession
	}
	if err := core.AuthorizeTaskWorkerKey(writer, launch.WorkerKey); err != nil {
		return model.Actor{}, err
	}
	if decoded, ok := core.DecodedV2(r); ok {
		for name := range decoded.Members {
			if strings.EqualFold(name, "session") {
				return model.Actor{}, core.ErrReportSession
			}
		}
	}
	return writer.Actor, nil
}

func (s *Server) authorizeRunReportKey(w http.ResponseWriter, r *http.Request) bool {
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return false
	}
	if err := s.checkRunReportKeyCaller(r, writer); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *Server) checkRunReportKeyCaller(r *http.Request, writer core.IssueWriter) error {
	target, err := core.RunReportTargetOf(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	if access.HidesIssue(ctx, target.Issue) {
		return core.Errorf(apicode.IssueNotFound, "issue not found")
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	project, err := readRunReportAccess(ctx, pool, writer, target)
	if err != nil {
		return err
	}
	input := core.V2Body[report.Submission](r)
	if input.Launch == 0 || input.Launch > math.MaxInt64 {
		return core.Errorf(apicode.RunReportInput, "launch must be a positive integer")
	}
	stop := core.AuthTimeOf(ctx).Span()
	launch, err := readReportSubmissionLaunch(ctx, pool, target, int64(input.Launch))
	stop()
	if errors.Is(err, legionkit.ErrReportMissing) {
		err = missingReport(ctx, writer, project)
	}
	if err != nil {
		return err
	}
	if _, err := reportSubmitter(r, writer, project, input, launch); err != nil {
		return err
	}
	if !launch.DurableReports {
		return errReportWriteRoute
	}
	if launch.WorkerKey != nil && !writer.ProvesProjectDaemon(project) {
		binding, err := core.RunReportUUID("binding_id", input.BindingID)
		if err != nil {
			return err
		}
		if binding != launch.BindingID {
			return core.ErrReportSession
		}
	}
	return nil
}

func missingReport(ctx context.Context, writer core.IssueWriter, project string) error {
	if core.ProjectSeen(ctx)(project) || writer.ProvesProjectDaemon(project) {
		return legionkit.ErrReportMissing
	}
	return core.ErrReportSession
}

func readRunReportAccess(ctx context.Context, q core.Queryer, writer core.IssueWriter, target core.RunReportTarget) (string, error) {
	defer core.AuthTimeOf(ctx).Span()()
	var project string
	err := q.QueryRow(ctx, `select project_key from issues where key = $1`, target.Issue).Scan(&project)
	if errors.Is(err, pgx.ErrNoRows) {
		err = core.Errorf(apicode.IssueNotFound, "issue not found")
	}
	if err != nil {
		return "", err
	}
	teamProject, teamIssue, err := core.TaskRunAuthority(ctx, q, target.Issue, target.Run)
	if err == nil {
		err = core.TaskSourceScope(ctx, q, writer, target.Issue)
	}
	if err != nil {
		return "", err
	}
	if teamIssue != "" && !writer.CallerProject.Is(teamProject) {
		return "", core.ErrReportSession
	}
	if teamProject != "" {
		project = teamProject
	}
	return project, nil
}

func readReportSubmissionLaunch(ctx context.Context, q store.Queryer, target core.RunReportTarget, number int64) (workflowstore.RunLaunch, error) {
	launch, err := workflowstore.ReadRunLaunch(ctx, q, target.Issue, target.Run, number)
	if errors.Is(err, pgx.ErrNoRows) {
		err = legionkit.ErrReportMissing
	}
	return launch, err
}

type runReportRefusal struct {
	code    apicode.Code
	message string
}

func IsReportRefusalKey(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == "workflow_run_report_refusal_key"
}

func IsReportAcceptanceKey(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == "workflow_run_report_acceptance_key"
}

func (write *runReportWrite) keepRefusal(launch int64, decision error) (any, error) {
	ctx := write.request.Context()
	claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
	var refusal *apicode.Refused
	if !keyed || !errors.As(decision, &refusal) {
		return nil, decision
	}
	code, status, _, _ := apirefusal.RenderCode(core.RequestRefusalForm(write.request), refusal.Code, 0)
	if status != http.StatusConflict && refusal.Code != apicode.RunReportInput && refusal.Code != apicode.RunReportMissing &&
		refusal.Code != apicode.DecisionBlockInBody && refusal.Code != apicode.CapExceeded {
		return nil, decision
	}
	digest, err := reportSubmissionDigest(write.request)
	if err != nil {
		return nil, err
	}
	held, err := store.ExecLockWaitTag(ctx, write.tx, `
		select request_digest from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
		for update
	`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("lock the refused report's request key: %w", err)
	}
	if held.RowsAffected() != 1 {
		return nil, core.ErrRequestKeyTakenOver
	}
	tag, err := write.tx.Exec(ctx, `
		insert into workflow_run_report_refusals
			(key_owner, request_key, request_digest, issue_key, run_id, launch, submitter_session, status, code, reason, submission_digest)
		select login, idempotency_key, request_digest, $4, $5, $6, $7, $8, $9, $10, $12
		from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $11 and status is null
	`, claim.Login, claim.Key, claim.Attempt, write.Issue, write.Run, launch, write.writer.Caller.ID, status, code, refusal.Message, claim.CreatedAt, digest)
	if err != nil {
		return nil, fmt.Errorf("keep the refused report answer: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return nil, core.ErrRequestKeyTakenOver
	}
	if write.directTask {
		if err := write.keepReportNotice(claim, launch, digest, false, code, refusal.Message, &write.at); err != nil {
			return nil, err
		}
	}
	if _, err := write.tx.Exec(ctx, `update workflow_run_report_notices set settled_at = $3
		where key_owner = $1 and request_key = $2 and pending and settled_at is null`, claim.Login, claim.Key, write.at); err != nil {
		return nil, err
	}
	return runReportRefusal{code: refusal.Code, message: refusal.Message}, nil
}

func (write *runReportWrite) keepAcceptance(receipt report.Receipt) error {
	ctx := write.request.Context()
	claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
	if !keyed {
		return core.ErrRequestKeyTakenOver
	}
	answer, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("encode the accepted report answer: %w", err)
	}
	digest, err := reportSubmissionDigest(write.request)
	if err != nil {
		return err
	}
	tag, err := write.tx.Exec(ctx, `
		insert into workflow_run_report_acceptances
			(key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply, submission_digest)
		select login, idempotency_key, request_digest, $4, $5, $6, $8
		from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $7 and status is null
	`, claim.Login, claim.Key, claim.Attempt, write.writer.Caller.ID, receipt.ID, answer, claim.CreatedAt, digest)
	if err != nil {
		return fmt.Errorf("keep the accepted report answer: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return core.ErrRequestKeyTakenOver
	}
	input := core.V2Body[report.Submission](write.request)
	_, err = write.tx.Exec(ctx, `update workflow_run_report_notices set settled_at = $5
		where issue_key = $1 and run_id = $2::uuid and launch = $3 and after_receipt is not distinct from nullif($4, '')::uuid
			and pending and settled_at is null`, write.Issue, write.Run, receipt.Launch, input.AfterReceipt, write.at)
	return err
}

func (s *Server) replayRunReportDecision(w http.ResponseWriter, r *http.Request, owner, key, digest string) bool {
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	var target core.RunReportTarget
	var launch uint64
	var submitter, keptDigest, receipt string
	var originalReply, keptSubmissionDigest []byte
	var refusalStatus int
	var refusalBody core.ErrorBody
	err = pool.QueryRow(r.Context(), `select issue_key, run_id, launch, submitter_session, request_digest, status, code, reason, receipt, reply, submission_digest
		from (
			select issue_key, run_id::text, launch, submitter_session, request_digest, status, code, reason,
				'' as receipt, null::bytea as reply, submission_digest, false as pending
			from workflow_run_report_refusals where key_owner = $1 and request_key = $2
			union all
			select receipt.issue_key, receipt.run_id::text, receipt.launch, accepted.submitter_session,
				accepted.request_digest, 0, '', '', receipt.id::text, accepted.original_reply, accepted.submission_digest, false
			from workflow_run_report_acceptances accepted
			join workflow_run_reports receipt on receipt.id = accepted.receipt_id
			where accepted.key_owner = $1 and accepted.request_key = $2
			union all
			select issue_key, run_id::text, launch, submitter_session, '', 0, '', '', '', null::bytea, submission_digest, true
			from workflow_run_report_notices where key_owner = $1 and request_key = $2 and pending
		) original order by pending limit 1`, owner, key).Scan(&target.Issue, &target.Run, &launch, &submitter, &keptDigest,
		&refusalStatus, &refusalBody.Code, &refusalBody.Error, &receipt, &originalReply, &keptSubmissionDigest)
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	requested, err := core.RunReportTargetOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return true
	}
	if writer.Caller.ID != submitter {
		s.WriteHandlerError(w, r, core.ErrReportSession)
		return true
	}
	sameSubmission := digest == keptDigest
	if !sameSubmission && len(keptSubmissionDigest) != 0 {
		submissionDigest, err := reportSubmissionDigest(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return true
		}
		sameSubmission = subtle.ConstantTimeCompare(submissionDigest, keptSubmissionDigest) == 1
	}
	if requested != target || core.V2Body[report.Submission](r).Launch != launch || !sameSubmission {
		if sent, _, err := core.RequestKeyHeader(r); err == nil {
			sent.Echo(w)
		}
		s.WriteHandlerError(w, r, core.Errorf(apicode.KeyReused, "this report key holds a different request: send the changed request under a new key"))
		return true
	}
	if receipt == "" && refusalStatus == 0 {
		return false
	}
	if sent, _, err := core.RequestKeyHeader(r); err == nil {
		sent.Echo(w)
	}
	w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	if receipt != "" {
		s.replayRunReport(w, r, core.RunReportRecovery{Receipt: receipt}, originalReply)
		return true
	}
	code, _ := apicode.ByName(refusalBody.Code)
	core.WriteError(w, r, code, refusalBody.Error)
	return true
}

func (s *Server) putRunReport(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReport(w, r, false, func(write *runReportWrite) (any, error) {
		answer, err := s.acceptRunReport(write)
		if receipt, ok := answer.(report.Receipt); ok && err == nil {
			err = write.keepAcceptance(receipt)
		}
		return answer, err
	})
}

func (s *Server) acceptRunReport(write *runReportWrite) (any, error) {
	r := write.request
	input := core.V2Body[report.Submission](r)
	if input.Launch == 0 || input.Launch > math.MaxInt64 {
		return nil, core.Errorf(apicode.RunReportInput, "launch must be a positive integer")
	}
	binding, err := core.RunReportUUID("binding_id", input.BindingID)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	launch, err := readReportSubmissionLaunch(ctx, write.tx, write.RunReportTarget, int64(input.Launch))
	if err != nil {
		return nil, err
	}
	if write.teamIssue != "" && !write.writer.CallerProject.Is(write.teamProject) {
		return nil, core.ErrReportSession
	}
	author, err := reportSubmitter(r, write.writer, write.executingProject(), input, launch)
	if err != nil {
		return nil, err
	}
	if !launch.DurableReports {
		return nil, errReportWriteRoute
	}
	if binding != launch.BindingID {
		if launch.WorkerKey != nil && !write.writer.ProvesProjectDaemon(write.executingProject()) {
			return nil, core.ErrReportSession
		}
		return write.keepRefusal(launch.Number, core.ErrReportStale)
	}
	write.directTask = launch.Placement != nil && !write.writer.ProvesProjectDaemon(write.executingProject())
	afterReceipt := input.AfterReceipt
	if afterReceipt != "" {
		afterReceipt, err = core.RunReportUUID("after_receipt", afterReceipt)
		if err != nil {
			if write.directTask {
				return write.keepRefusal(launch.Number, err)
			}
			return nil, err
		}
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	input.Summary = pmdoc.LineFeeds(input.Summary)
	if output := input.PullRequest; output != nil {
		owner, repository, err := refs.ParseGitHubRepo(strings.TrimSpace(output.Repository))
		if err != nil || output.Number <= 0 || !commitid.Valid(input.Commit) || launch.Placement == nil {
			return write.keepRefusal(launch.Number, core.Errorf(apicode.RunReportInput, "a task result pull request requires an exact repository, number and reported commit"))
		}
		output.Repository = strings.ToLower(owner + "/" + repository)
		if launch.Placement.Repository != "" && !strings.EqualFold(output.Repository, launch.Placement.Repository) {
			return write.keepRefusal(launch.Number, core.Errorf(apicode.RunReportInput, "the result pull request belongs to a different repository from the task"))
		}
		if (output.RepositoryID == 0) != (output.PullID == 0) || output.RepositoryID < 0 || output.PullID < 0 {
			refusal := core.Errorf(apicode.RunReportInput, "the result pull request's repository_id and pull_id must be positive and supplied together")
			if write.directTask {
				return write.keepRefusal(launch.Number, refusal)
			}
			return nil, refusal
		}
	}
	receipt, err := workflowstore.ReportBySubmission(ctx, write.tx, write.Issue, write.Run, launch.Number, afterReceipt)
	if err == nil {
		if !input.Facts.SameAs(receipt.Facts) {
			return write.keepRefusal(launch.Number, core.Errorf(apicode.RunReportConflict, "this submission already holds different report facts"))
		}
		answer, err := originalRunReportAnswer(ctx, write.tx, receipt)
		if err != nil {
			return nil, err
		}
		return answer, core.BindRequestKeyRecovery(ctx, write.tx, core.RunReportRecovery{Receipt: receipt.ID, Answer: &answer})
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if refused := core.BlockBoundError(itemblocks.Check("summary", input.Summary)); refused != nil {
		return write.keepRefusal(launch.Number, refused)
	}
	if handled, receipt, err := s.retainAssignedSideReview(write, launch, input, afterReceipt, author); handled || err != nil {
		return receipt, err
	}
	var taskReport *taskReportWrite
	var role string
	var legacyRetro bool
	if launch.Placement == nil {
		run, err := write.currentRun(launch.Start)
		if err != nil {
			return write.keepRefusal(launch.Number, err)
		}
		latest, err := run.LatestLaunch(ctx, write.tx)
		if err != nil {
			return nil, err
		}
		if latest != launch || launch.Retired {
			return write.keepRefusal(launch.Number, core.ErrReportStale)
		}
		role = run.Role
		legacyRetro = run.Kind == contracts.StepKindRetro
		if legacyRetro {
			role = contracts.StepKindRetro
		}
	}
	if afterReceipt != "" {
		prior, err := workflowstore.LatestRunReport(ctx, write.tx, write.Issue, write.Run)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if prior.ID != afterReceipt || prior.Launch != input.Launch || prior.Status != report.Returned {
			return write.keepRefusal(launch.Number, core.Errorf(apicode.RunReportConflict, "a correction must identify the latest returned receipt for this launch"))
		}
	}
	if launch.Placement == nil {
		if refused := report.ValidateRating(legacyRetro, input.Facts); refused != nil {
			return write.keepRefusal(launch.Number, core.Errorf(apicode.RunReportInput, "%s", refused.Message))
		}
		if refused := report.Validate(role, !legacyRetro && !slices.Contains(legionclaim.Roles, role), input.Facts); refused != nil {
			return write.keepRefusal(launch.Number, core.Errorf(apicode.RunReportInput, "%s", refused.Message))
		}
	} else {
		taskReport, err = taskReportFor(write, launch, input.Facts)
		if err != nil {
			return write.keepRefusal(launch.Number, err)
		}
		role = taskReport.attempt.Definition.Role
	}
	historical := taskReport != nil && taskReport.historical
	if !historical {
		if _, err := workflowstore.StandingRunReportState(ctx, write.tx, write.Issue, write.Run); err == nil {
			return write.keepRefusal(launch.Number, ErrReportHeld)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	if err := checkReportHandoffText(input.Body); err != nil {
		return write.keepRefusal(launch.Number, err)
	}
	if historical {
		receipt, err := s.historicalTaskReport(write, launch, input, taskReport, afterReceipt, author)
		if errors.Is(err, ErrReportHeld) {
			return write.keepRefusal(launch.Number, err)
		}
		return receipt, err
	}
	receipt = report.Receipt{Issue: write.Issue, Run: write.Run, Launch: input.Launch, Session: launch.Session, Status: report.Accepted, Facts: input.Facts}
	if taskReport != nil {
		receipt.Notice = taskReport.Notice
	}
	var eventBuffer [2]model.Event
	events := eventBuffer[:0]
	needsPullIdentity := taskReport != nil && workflowstore.PlanTask(taskReport.attempt.Definition).ProducesWork()
	identity, err := write.reportPullIdentity(input.PullRequest, launch, needsPullIdentity)
	if err != nil {
		return write.keepRefusal(launch.Number, err)
	}
	if input.Body != "" {
		handoff, err := insertHandoff(ctx, write.tx, write.Issue, report.HandoffPhase(role), input.Body, author, &launch.Session)
		if err != nil {
			return nil, err
		}
		receipt.HandoffID, receipt.HandoffVersion = handoff.ID, handoff.Version
		events = append(events, handoffRecordedEvent(handoff, author, input.Body))
	}
	receipt.ID, err = workflowstore.InsertRunReport(ctx, write.tx, receipt, afterReceipt, identity)
	if err != nil {
		return nil, err
	}
	var noticeBasis workflowstore.TaskNoticeBasis
	if taskReport != nil {
		noticeBasis = taskReport.workflow.TaskNoticeBasis()
		if err := taskReport.workflow.RecordTaskDecision(ctx, write.tx, taskReport.attempt, receipt, taskReport.Decision, taskReport.Serial, taskReport.Failed, taskReport.Tested); err != nil {
			return nil, legionkit.TaskWriteError(err)
		}
		if err := taskReport.workflow.SettleProducerCI(ctx, write.tx, taskReport.attempt); err != nil {
			return nil, legionkit.TaskWriteError(err)
		}
		joinOwed := taskReport.Decision == report.TaskPass && legionkit.HasJoinedMerge(taskReport.workflow)
		reviewOwed := taskReport.Decision == report.TaskWaiting && receipt.Verdict == "pass" &&
			workflowstore.PlanTask(taskReport.attempt.Definition).ReviewsWork()
		if joinOwed || reviewOwed {
			if _, err := write.tx.Exec(ctx, `select check_states_owe($1)`, write.Issue); err != nil {
				return nil, err
			}
		}
	}
	if err := core.BindRequestKeyRecovery(ctx, write.tx, core.RunReportRecovery{Receipt: receipt.ID, Answer: &receipt}); err != nil {
		return nil, err
	}
	events = append(events, model.WorkflowReportAccepted.New(core.IssueOwner(write.Issue).Event(author), author, report.Wake{Run: write.Run, Receipt: receipt.ID}))
	if err := store.RunWrite(ctx, write.tx, func(batch *store.WriteBatch) error {
		for index, event := range events {
			if err := s.Deps.Events.QueueAppend(batch, event, func(written model.Event) { events[index] = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if taskReport != nil {
		finding := legionkit.TaskFixNoticeSource{Receipt: receipt, Event: events[len(events)-1]}
		notices, err := legionkit.AppendTaskDependentNotices(ctx, write.tx, s.Deps.Events, write.Issue, noticeBasis, finding)
		if err != nil {
			return nil, err
		}
		events = append(events, notices...)
		headless, err := s.noticeTestWithoutRevision(ctx, write.tx, write.Issue, taskReport, receipt, launch.Placement)
		if err != nil {
			return nil, err
		}
		events = append(events, headless...)
	}
	write.events = events
	return receipt, nil
}

func (s *Server) noticeTestWithoutRevision(ctx context.Context, tx pgx.Tx, issue string, task *taskReportWrite, receipt report.Receipt, placement *report.Placement) ([]model.Event, error) {
	if task.Decision != report.TaskWaiting || !workflowstore.PlanTask(task.attempt.Definition).Testing() ||
		workflowstore.TestedHead(placement, receipt.Commit) != "" {
		return nil, nil
	}
	architect, err := core.CurrentTaskArchitect(ctx, tx, issue)
	if err != nil || architect == "" {
		return nil, err
	}
	body := fmt.Sprintf("Tester report `%s` for task `%s` names no tested revision, and neither does its launch, so no check can decide it. "+
		"Dispatch keeps the task in testing.", receipt.ID, task.attempt.Task)
	return legionkit.AppendTaskNotices(ctx, tx, s.Deps.Events, issue, []legionkit.TaskNoticeMessage{{Session: architect, Body: body, DedupeID: "task-tester-wait:" + receipt.ID}})
}

func (s *Server) retainAssignedSideReview(write *runReportWrite, launch workflowstore.RunLaunch, input report.Submission, afterReceipt string, author model.Actor) (bool, any, error) {
	pull, place := input.PullRequest, launch.Placement
	if pull == nil || place == nil || place.PullRequest <= 0 || pull.Number == place.PullRequest ||
		!strings.EqualFold(pull.Repository, place.Repository) || !write.writer.ProvesProjectDaemon(write.executingProject()) {
		return false, nil, nil
	}
	ctx := write.request.Context()
	var imported bool
	err := write.tx.QueryRow(ctx, `select exists (
		select 1 from workflow_task_imports i cross join lateral jsonb_array_elements(nullif(i.contents->'attempts', 'null'::jsonb)) a
		join lateral jsonb_array_elements(a->'launches') l on true
		where i.issue_key = $1 and a->>'id' = $2 and a->>'legacy_task' <> ''
		  and a->>'legacy_place' <> '0' and coalesce(a->>'role', '') in ('', 'reviewer')
		  and l->>'binding_id' = $3 and l->>'session' = $4 and l->'placement' = $5::jsonb
		  and exists (select 1 from jsonb_array_elements(i.contents->'plan'->'tasks') t
		    where t->>'id' = a->>'task' and t->>'role' = 'reviewer')
	)`, write.Issue, write.Run, launch.BindingID, launch.Session, place).Scan(&imported)
	if err != nil || !imported {
		return false, nil, err
	}
	if afterReceipt != "" || launch.Retired || input.ReturnTo != nil || len(input.FailedTasks) != 0 || pull.MergeCommit != "" ||
		(input.Verdict != "" && input.Verdict != "pass" && input.Verdict != "fail") {
		return true, nil, core.Errorf(apicode.RunReportInput, "an imported side review records its verdict without correcting the report or deciding the task's inputs")
	}
	facts := input.Facts
	facts.Verdict = ""
	if refusal := report.Validate("reviewer", false, facts); refusal != nil {
		return true, nil, core.Errorf(apicode.RunReportInput, "%s", refusal.Message)
	}
	if refusal := report.ValidateRating(false, facts); refusal != nil {
		return true, nil, core.Errorf(apicode.RunReportInput, "%s", refusal.Message)
	}
	receipt := report.Receipt{Issue: write.Issue, Run: write.Run, Launch: input.Launch, Session: launch.Session, Status: report.Historical, Facts: input.Facts}
	receipt.ID, err = workflowstore.InsertHistoricalRunReport(ctx, write.tx, receipt, "")
	if err != nil {
		return true, nil, err
	}
	if err := workflowstore.RetireRunLaunch(ctx, write.tx, write.Issue, write.Run, launch.Number, ""); err != nil {
		return true, nil, err
	}
	event, err := s.AppendEvent(ctx, write.tx, model.WorkflowReportAccepted.New(core.IssueOwner(write.Issue).Event(author), author, report.Wake{Run: write.Run, Receipt: receipt.ID}))
	if err != nil {
		return true, nil, err
	}
	write.events = []model.Event{event}
	return true, receipt, core.BindRequestKeyRecovery(ctx, write.tx, core.RunReportRecovery{Receipt: receipt.ID, Answer: &receipt})
}

func originalRunReportAnswer(ctx context.Context, tx pgx.Tx, receipt report.Receipt) (report.Receipt, error) {
	var stored []byte
	err := tx.QueryRow(ctx, `
		select original_reply from workflow_run_report_acceptances
		where receipt_id = $1
		order by (convert_from(original_reply, 'UTF8')::jsonb->>'status' = 'accepted') desc nulls last
		limit 1
	`, receipt.ID).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		if receipt.Status != report.Historical {
			receipt.Status, receipt.Reason = report.Accepted, ""
		}
		return receipt, nil
	}
	if err != nil {
		return report.Receipt{}, fmt.Errorf("read the original report answer: %w", err)
	}
	if len(stored) == 0 {
		return report.Receipt{}, errors.New("the receipt has no original report answer")
	}
	var answer report.Receipt
	if err := json.Unmarshal(stored, &answer); err != nil {
		return report.Receipt{}, fmt.Errorf("decode the original report answer: %w", err)
	}
	return answer, nil
}

func checkReportHandoffText(body string) error {
	if body != "" {
		for field, prose := range documentkit.HandoffTexts(body) {
			if refused := core.BlockBoundError(itemblocks.Check("body"+field, prose)); refused != nil {
				return refused
			}
		}
	}
	return nil
}

func (s *Server) getRunReport(w http.ResponseWriter, r *http.Request) {
	s.readRunReport(w, r, core.RunReportRecovery{})
}

func (s *Server) replayRunReport(w http.ResponseWriter, r *http.Request, point core.RunReportRecovery, stored []byte) {
	if point.Answer == nil && len(stored) != 0 {
		var answer report.Receipt
		if err := json.Unmarshal(stored, &answer); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("read the original report answer: %w", err))
			return
		}
		point.Answer = &answer
	}
	s.readRunReport(w, r, point)
}

func (s *Server) readRunReport(w http.ResponseWriter, r *http.Request, point core.RunReportRecovery) {
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	target, err := core.RunReportTargetOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	if access.HidesIssue(ctx, target.Issue) {
		core.WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	project, err := readRunReportAccess(ctx, pool, writer, target)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	replay := point.Receipt != ""
	if replay {
		target.Receipt = point.Receipt
	}
	var receipt report.Receipt
	if target.Receipt == "" {
		receipt, err = workflowstore.LatestRunReport(ctx, pool, target.Issue, target.Run)
	} else {
		receipt, err = workflowstore.ReadRunReport(ctx, pool, target.Issue, target.Run, target.Receipt)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		err = missingReport(ctx, writer, project)
	}
	if err == nil {
		if replay {
			err = checkReportReplayBinding(r, pool, writer, project, receipt)
		} else if !writer.ProvesProjectDaemon(project) && writer.Caller.ID != receipt.Session {
			err = core.ErrReportSession
		}
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if replay {
		if point.Answer == nil {
			s.WriteHandlerError(w, r, errors.New("the request key has no original report answer"))
			return
		}
		core.WriteJSON(w, http.StatusOK, *point.Answer)
		return
	}
	read := core.RunReportRead{Receipt: receipt}
	reader := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	documentkit.ShapeHandoffBody(reader, read.Body, &read.FieldTrees)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, read)
}

func checkReportReplayBinding(r *http.Request, pool *store.Pool, writer core.IssueWriter, project string, receipt report.Receipt) error {
	ctx := r.Context()
	input := core.V2Body[report.Submission](r)
	binding, err := core.RunReportUUID("binding_id", input.BindingID)
	if err != nil {
		return err
	}
	launch, err := workflowstore.ReadRunLaunch(ctx, pool, receipt.Issue, receipt.Run, int64(receipt.Launch))
	if errors.Is(err, pgx.ErrNoRows) {
		return legionkit.ErrReportMissing
	}
	if err != nil {
		return err
	}
	if !launch.DurableReports {
		return errReportWriteRoute
	}
	if input.Launch != receipt.Launch || binding != launch.BindingID {
		return core.ErrReportStale
	}
	_, err = reportSubmitter(r, writer, project, input, launch)
	return err
}

func (s *Server) putRunReportReturn(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReport(w, r, true, func(write *runReportWrite) (any, error) {
		reason := pmdoc.LineFeeds(core.V2Body[runReportReturnInput](r).Reason)
		if strings.TrimSpace(reason) == "" {
			return nil, core.Errorf(apicode.RunReportInput, "reason is required")
		}
		return write.disposition(report.Returned, reason)
	})
}

func (s *Server) putRunReportApplication(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReport(w, r, true, func(write *runReportWrite) (any, error) {
		return write.disposition(report.Applied, "")
	})
}

func (write *runReportWrite) disposition(state, reason string) (report.Receipt, error) {
	ctx := write.request.Context()
	receipt, err := workflowstore.ReadRunReport(ctx, write.tx, write.Issue, write.Run, write.Receipt)
	if errors.Is(err, pgx.ErrNoRows) {
		return report.Receipt{}, legionkit.ErrReportMissing
	}
	if err != nil || (receipt.Status == state && receipt.Reason == reason) {
		return receipt, err
	}
	if receipt.Status != report.Accepted {
		return report.Receipt{}, core.Errorf(apicode.RunReportConflict, "only an accepted receipt can change disposition")
	}
	launch, err := workflowstore.ReadRunLaunch(ctx, write.tx, write.Issue, write.Run, int64(receipt.Launch))
	if err != nil {
		return report.Receipt{}, err
	}
	if launch.Placement == nil {
		run, err := write.projectedRun()
		if err != nil {
			return report.Receipt{}, err
		}
		if launch.Retired || run.Result == "stopped" {
			return report.Receipt{}, core.ErrReportStale
		}
	}
	if err := workflowstore.SetRunReportDisposition(ctx, write.tx, receipt, launch, state, reason); err != nil {
		return report.Receipt{}, legionkit.TaskWriteError(err)
	}
	receipt.Status, receipt.Reason = state, reason
	return receipt, nil
}

var (
	runReportNoSessionRefusal = apicode.Refusal{Condition: apicode.RunReportCallerProvesNoSession, Code: apicode.ActorKind}
)
