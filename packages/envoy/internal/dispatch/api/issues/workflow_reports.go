package issues

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

type runReportReturnInput struct {
	Reason string `json:"reason" required:"true"`
}

//carry:part workflow_report_launches.go

var (
	ErrReportHeld       = core.Errorf(apicode.RunReportConflict, "the run already holds a report that has not been returned")
	errReportWriteRoute = core.Errorf(apicode.RunReportConflict, "the launch was not bound for durable report submission")
)

type runReportWrite struct {
	core.RunReportTarget `dispatch:"private"`
	request              *http.Request
	tx                   pgx.Tx
	writer               core.IssueWriter
	recovery             core.RecoveryHandle[core.RunReportRecovery]
	project              string
	teamProject          string
	teamIssue            string
	open                 bool
	events               []model.Event
	defaultHead          taskLaunchHead
	outsideWindowHead    taskLaunchHead
	readGitHub           bool
	review               reviewLaunchProof
	at                   time.Time
	directTask           bool
	submission           *report.Submission
	completionPull       workflowstore.ReportPullIdentity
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
	if len(events) != 0 {
		s.Publish(ctx, events...)
	}
	if refused, ok := answer.(runReportRefusal); ok {
		core.WriteError(w, r, refused.code, refused.message)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) commitRunReport(write runReportWrite, daemonOnly bool, run func(*runReportWrite) (any, error)) (any, []model.Event, error) {
	r, writer, target := write.request, write.writer, write.RunReportTarget
	ctx := r.Context()
	if write.readGitHub {
		if err := s.RecheckBrokerWriter(r, writer.Caller); err != nil {
			return nil, nil, core.RefuseWrite(ctx, core.WriteCredentialOf(ctx), err)
		}
	}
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
	if err := write.lockReportCompletionPull(ctx); err != nil {
		return nil, nil, err
	}
	err = store.LockOwnersAndRead(ctx, tx, legionkit.TaskTakeOwners(target.Issue, teamIssue), store.IssueProjectAndOpenSQL, []any{target.Issue}, &write.project, &write.open)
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

func (write *runReportWrite) lockReportCompletionPull(ctx context.Context) error {
	input := write.submission
	if input == nil || input.Commit != "" || input.Launch == 0 || input.Launch > math.MaxInt64 {
		return nil
	}
	launch, err := workflowstore.ReadRunLaunch(ctx, write.tx, write.Issue, write.Run, int64(input.Launch))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	identity := completionPullIdentity(launch.Placement)
	if !identity.Known() {
		return nil
	}
	args := advisorystore.PullRequestHeadIdentityArgs([]int64{identity.RepositoryID}, []int64{identity.PullID})
	if err := store.LockAdvisoriesShared(ctx, write.tx, advisorystore.PullRequestHeadIdentityAdvisoryKey, args); err != nil {
		return err
	}
	write.completionPull = identity
	return nil
}

func completionPullIdentity(placement *report.Placement) workflowstore.ReportPullIdentity {
	if placement == nil || placement.PullRequest <= 0 {
		return workflowstore.ReportPullIdentity{}
	}
	return workflowstore.ReportPullIdentity{RepositoryID: placement.RepositoryID, PullID: placement.PullID}
}

func (write *runReportWrite) reportPullIdentity(pull *report.ResultPullRequest, launch workflowstore.RunLaunch, requireIdentity, renamedResult bool) (workflowstore.ReportPullIdentity, error) {
	placement := launch.Placement
	if pull == nil && placement != nil && placement.Repository != "" && placement.PullRequest > 0 {
		pull = &report.ResultPullRequest{Repository: placement.Repository, Number: placement.PullRequest}
	}
	if pull == nil {
		return workflowstore.ReportPullIdentity{}, nil
	}
	ctx := write.request.Context()
	var unknown workflowstore.ReportPullIdentity
	placed := placement != nil && (renamedResult || strings.EqualFold(placement.Repository, pull.Repository))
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

//carry:part workflow_report_launches.go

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
	if err := core.AuthorizeTaskWorker(writer, project, session, launch.WorkerKey); err != nil {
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
	launch, err := readReportSubmissionLaunch(ctx, pool, writer, project, target, int64(input.Launch))
	stop()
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

func reportPredecessor(input report.Submission) (string, error) {
	if input.AfterReceipt == "" {
		return "", nil
	}
	return core.RunReportUUID("after_receipt", input.AfterReceipt)
}

func missingReport(ctx context.Context, writer core.IssueWriter, project string, missing error) error {
	if core.ProjectSeen(ctx)(project) || writer.ProvesProjectDaemon(project) {
		return missing
	}
	return core.ErrReportSession
}

func readRunReportAccess(ctx context.Context, q core.Queryer, writer core.IssueWriter, target core.RunReportTarget) (string, error) {
	defer core.AuthTimeOf(ctx).Span()()
	project, err := issues.ProjectOf(ctx, q, target.Issue)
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

func readReportSubmissionLaunch(ctx context.Context, q store.Queryer, writer core.IssueWriter, project string, target core.RunReportTarget, number int64) (workflowstore.RunLaunch, error) {
	launch, err := workflowstore.ReadRunLaunch(ctx, q, target.Issue, target.Run, number)
	if errors.Is(err, pgx.ErrNoRows) {
		err = missingReport(ctx, writer, project, core.Errorf(apicode.RunReportMissing, "no launch %d for run %s on this issue", number, target.Run))
	}
	return launch, err
}

//carry:part workflow_report_answers.go

func (s *Server) putRunReport(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.RunReportRecovery]) {
	s.mutateRunReportPrepared(w, r, false, func(write *runReportWrite) error {
		input := core.V2Body[report.Submission](r)
		write.submission, write.recovery = &input, recovery
		return nil
	}, func(write *runReportWrite) (any, error) {
		answer, err := s.acceptRunReport(write)
		if receipt, ok := answer.(report.Receipt); ok && err == nil {
			err = write.keepAcceptance(receipt)
		}
		return answer, err
	})
}

func (s *Server) acceptRunReport(write *runReportWrite) (any, error) {
	r := write.request
	input := *write.submission
	if input.Launch == 0 || input.Launch > math.MaxInt64 {
		return nil, core.Errorf(apicode.RunReportInput, "launch must be a positive integer")
	}
	binding, err := core.RunReportUUID("binding_id", input.BindingID)
	if err != nil {
		return nil, err
	}
	if write.teamIssue != "" && !write.writer.CallerProject.Is(write.teamProject) {
		return nil, core.ErrReportSession
	}
	ctx, project := r.Context(), write.executingProject()
	launch, err := readReportSubmissionLaunch(ctx, write.tx, write.writer, project, write.RunReportTarget, int64(input.Launch))
	if err != nil {
		return nil, err
	}
	author, err := reportSubmitter(r, write.writer, project, input, launch)
	if err != nil {
		return nil, err
	}
	if !launch.DurableReports {
		return nil, errReportWriteRoute
	}
	if binding != launch.BindingID {
		if launch.WorkerKey != nil && !write.writer.ProvesProjectDaemon(project) {
			return nil, core.ErrReportSession
		}
		return write.keepRefusal(launch.Number, core.ErrReportStale)
	}
	write.directTask = launch.Placement != nil && !write.writer.ProvesProjectDaemon(project)
	afterReceipt, err := reportPredecessor(input)
	if err != nil {
		if write.directTask {
			return write.keepRefusal(launch.Number, err)
		}
		return nil, err
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	input.Summary = pmdoc.LineFeeds(input.Summary)
	renamedResult := false
	if output := input.PullRequest; output != nil {
		owner, repository, err := refs.ParseGitHubRepo(strings.TrimSpace(output.Repository))
		if err != nil || output.Number <= 0 || !commitid.Valid(input.Commit) || launch.Placement == nil {
			return write.keepRefusal(launch.Number, core.Errorf(apicode.RunReportInput, "a task result pull request requires an exact repository, number and reported commit"))
		}
		output.Repository = strings.ToLower(owner + "/" + repository)
		placement := launch.Placement
		if placement.Repository != "" && !strings.EqualFold(output.Repository, placement.Repository) {
			if output.Number != placement.PullRequest || placement.RepositoryID <= 0 || placement.PullID <= 0 {
				return write.keepRefusal(launch.Number, core.Errorf(apicode.RunReportInput, "the result pull request belongs to a different repository from the task"))
			}
			renamedResult = true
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
		return answer, write.recovery.Bind(ctx, write.tx, core.RunReportRecovery{Receipt: receipt.ID, Answer: &answer})
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if identity := completionPullIdentity(launch.Placement); input.Commit == "" && identity.Known() && identity != write.completionPull {
		return nil, core.ErrReportStale
	}
	if renamedResult {
		output, placement := input.PullRequest, launch.Placement
		observed, err := readLockedTaskPullHead(ctx, write.tx, output.Repository, output.Number)
		if err != nil {
			return write.keepRefusal(launch.Number, err)
		}
		if observed.Ambiguous || observed.Issue != write.Issue || !observed.AttributionComplete ||
			observed.InRepository == nil || !*observed.InRepository ||
			observed.RepositoryID != placement.RepositoryID || observed.PullRequestID != placement.PullID {
			return write.keepRefusal(launch.Number, core.Errorf(apicode.RunReportInput, "the result pull request belongs to a different repository from the task"))
		}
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
	var identity workflowstore.ReportPullIdentity
	if taskReport != nil && taskReport.task.Testing() && input.Commit == "" && launch.Placement.PullRequest > 0 &&
		(!write.completionPull.Known() || taskReport.testedPull.Known()) {
		identity = taskReport.testedPull
	} else {
		needsPullIdentity := taskReport != nil && taskReport.task.ProducesWork()
		identity, err = write.reportPullIdentity(input.PullRequest, launch, needsPullIdentity, renamedResult)
		if err != nil {
			return write.keepRefusal(launch.Number, err)
		}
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
		// The report can end the merger's hold (HeldWork), so the hold is read before the decision.
		held := taskReport.workflow.HeldWork(taskReport.attempt) != nil
		if err := taskReport.workflow.RecordTaskDecision(ctx, write.tx, taskReport.attempt, receipt, taskReport.Decision, taskReport.Serial, taskReport.Failed, taskReport.Tested); err != nil {
			return nil, legionkit.TaskWriteError(err)
		}
		if err := taskReport.workflow.SettleProducerCI(ctx, write.tx, taskReport.attempt); err != nil {
			return nil, legionkit.TaskWriteError(err)
		}
		if held || workflowstore.IsGeneratedRetro(taskReport.attempt) {
			tasks, err := taskReport.workflow.SettleHeldCI(ctx, write.tx)
			if err != nil {
				return nil, legionkit.TaskWriteError(err)
			}
			for _, task := range tasks {
				events = append(events, model.WorkflowTaskChanged.New(core.IssueOwner(write.Issue).Event(author), author, report.TaskChanged{Task: task}))
			}
		}
		joinOwed := taskReport.Decision == report.TaskPass && legionkit.HasJoinedMerge(taskReport.workflow)
		reviewOwed := taskReport.Decision == report.TaskWaiting && receipt.Verdict == "pass" &&
			taskReport.workflow.TaskForAttempt(taskReport.attempt).ReviewsWork()
		if joinOwed || reviewOwed {
			if _, err := write.tx.Exec(ctx, `select check_states_owe($1)`, write.Issue); err != nil {
				return nil, err
			}
		}
	}
	if err := write.recovery.Bind(ctx, write.tx, core.RunReportRecovery{Receipt: receipt.ID, Answer: &receipt}); err != nil {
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
		notices, err := legionkit.AppendTaskDependentNotices(ctx, write.tx, s.Deps.Events, write.Issue, legionkit.TaskWorkflowActor.After(author), noticeBasis, finding)
		if err != nil {
			return nil, err
		}
		events = append(events, notices...)
		headless, err := s.noticeTestWithoutRevision(ctx, write.tx, write.Issue, author, taskReport, receipt, launch.Placement)
		if err != nil {
			return nil, err
		}
		events = append(events, headless...)
	}
	write.events = events
	return receipt, nil
}

func (s *Server) noticeTestWithoutRevision(ctx context.Context, tx pgx.Tx, issue string, author model.Actor, task *taskReportWrite, receipt report.Receipt, placement *report.Placement) ([]model.Event, error) {
	if task.Decision != report.TaskWaiting || !task.task.Testing() || task.Tested.Head != "" {
		return nil, nil
	}
	architect, err := core.CurrentTaskArchitect(ctx, tx, issue)
	if err != nil || architect == "" {
		return nil, err
	}
	body := fmt.Sprintf("Tester report `%s` for task `%s` names no tested revision. %s",
		receipt.ID, task.attempt.Task, legionkit.TesterMissingRevision(placement))
	return legionkit.AppendTaskNotices(ctx, tx, s.Deps.Events, issue, legionkit.TaskWorkflowActor.After(author), []legionkit.TaskNoticeMessage{{Session: architect, Body: body, DedupeID: legionkit.TesterWaitNoticeKeyPrefix + receipt.ID}})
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
	return true, receipt, write.recovery.Bind(ctx, write.tx, core.RunReportRecovery{Receipt: receipt.ID, Answer: &receipt})
}

//carry:part workflow_report_answers.go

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

//carry:part workflow_report_answers.go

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
