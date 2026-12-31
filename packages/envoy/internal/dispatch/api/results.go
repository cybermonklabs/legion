package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"net/http"

	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type checkBlockRef struct {
	IssueKey   string
	ArtifactID string
	BlockID    string
}

type indexedCheck struct {
	Version                 int
	SHA256                  string
	approvalCandidate       int
	approvedDocumentVersion int
}

type checkResolution struct {
	indexedCheck
	Attributes            docs.CheckAttributes
	pinnedDocumentVersion int
	commitRepo            *string
	ciAbsent              bool
}

type resolvedCheck struct {
	checkBlockRef
	checkResolution
	pin int
}

type checkResultRecorded struct {
	Line         string                   `json:"line"`
	Result       displaymodel.CheckResult `json:"result"`
	RoleNotice   string                   `json:"role_notice,omitempty"`
	RoleNotTaken string                   `json:"role_not_taken,omitempty"`
}

type checkResultDryRun struct {
	Line string `json:"line"`
}

type resultRequest struct {
	issueKey       string
	input          core.ResultWrite
	callerProject  core.ProjectTie
	actor          model.Actor
	check          resolvedCheck
	repo           *string
	words          core.LineWords
	waitedForIndex bool
}

func (s *server) recordCheckResult(w http.ResponseWriter, r *http.Request) {
	var input core.CheckResultInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.recordCheckResultFrom(w, r, core.ResultWrite{CheckResultInput: input})
}

func (s *server) recordCheckResultFrom(w http.ResponseWriter, r *http.Request, input core.ResultWrite) {
	request, ok := s.readResultRequest(w, r, input)
	if !ok {
		return
	}
	written, err := s.recordResultWithFreshWords(r.Context(), &request)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if request.input.CarriedFrom == nil {
		readThrough := request.repo
		if written.result.CommitRepo != nil {
			readThrough = written.result.CommitRepo
		}
		s.readThroughPullRequests(r.Context(), request.check.IssueKey, written.result.CommitSHA, readThrough)
	}
	s.Publish(r.Context(), written.event)
	s.StoreDisplayTrees(r.Context(), written.result.ID, written.result.Observed)
	notice, notTaken := s.answerRole(request.issueKey, request.input.Role, written.role, written.result.Session)
	core.WriteJSON(w, http.StatusCreated, checkResultRecorded{
		Line:         checkResultLine(written.check, written.result, request.words),
		Result:       written.result,
		RoleNotice:   notice,
		RoleNotTaken: notTaken,
	})
}

// authorizeStoredResult holds the repeat of a result to the project of its check, which can be another
// than that of the issue in the path.
func (s *server) authorizeStoredResult(w http.ResponseWriter, r *http.Request, stored []byte) bool {
	var answer struct {
		Result struct {
			CheckIssueKey string `json:"check_issue_key"`
			CheckBlockID  string `json:"check_block_id"`
		} `json:"result"`
	}
	err := json.Unmarshal(stored, &answer)
	if err == nil {
		r, _, _, err = s.RequestViewerOf(r)
	}
	var tie core.ProjectTie
	if err == nil {
		tie, err = s.CallerProject(r)
	}
	if err == nil {
		err = refuseHiddenResultCheck(r.Context(), s.Deps.Store.Pool, tie, answer.Result.CheckIssueKey, answer.Result.CheckBlockID)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *server) answerRole(issueKey, named string, stored core.IssueActorRole, session string) (notice, notTaken string) {
	const later = " A later release refuses a result that names a role."
	taken := named != "" && named == stored.Role
	if named != "" {
		s.noteResultRoleNamed(issueKey, session, taken)
	}
	if taken {
		return fmt.Sprintf("This call named the role %s. Dispatch records the role that the session holds, and that is %s.%s",
			named, stored.Role, later), ""
	}
	reason := ""
	switch {
	case stored.Role != "" || session == "":
	case stored.Unproven:
		reason = fmt.Sprintf("Project %s records proven sessions, and the credential of this call does not prove session %s, so Dispatch took no role of %s for this call. A credential that proves the session, such as its broker token, records the role that the session holds.",
			stored.Project, session, issueKey)
	case stored.UnprovenRole != "":
		reason = core.UnprovenRoleHolderNotice(issueKey, stored.UnprovenRole, session)
	default:
		reason = fmt.Sprintf("Session %s is not among the role holders of %s that the Legion daemon last published. If the daemon started this session for a claim that is still live, the publication may not have reached Dispatch yet: record the result again in one minute. A session whose claim ended, and a session the daemon did not start, record with no role.",
			session, issueKey)
	}
	if named == "" {
		return reason, ""
	}
	notice = fmt.Sprintf("Dispatch did not take the role %s that this call named.", named)
	if !stored.Unproven && stored.UnprovenRole == "" {
		held := stored.Role
		if held == "" {
			held = "no role"
		}
		notice += fmt.Sprintf(" It recorded the role that the session holds on %s: %s.", issueKey, held)
	}
	if reason != "" {
		notice += " " + reason
	}
	return notice + later, named
}

func (s *server) dryRunCheckResult(w http.ResponseWriter, r *http.Request) {
	var input core.CheckResultInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.dryRunCheckResultFrom(w, r, core.ResultWrite{CheckResultInput: input})
}

func (s *server) dryRunCheckResultFrom(w http.ResponseWriter, r *http.Request, input core.ResultWrite) {
	request, ok := s.readResultRequest(w, r, input)
	if !ok {
		return
	}
	if err := s.refreshResultPreview(r.Context(), &request); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if request.input.CarriedFrom != nil {
		if _, err := s.prepareResultCarry(r.Context(), pool, request.check, &request.input); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := refuseMissingNegativeControl(request.check.BlockID, request.input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	role, err := core.ReadIssueActorRole(r.Context(), pool, request.issueKey, request.actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, checkResultDryRun{Line: checkResultLine(request.check, displaymodel.CheckResult{
		Role: role.Role, Observed: request.input.Observed, CommitSHA: request.input.Commit, Verdict: request.input.Verdict,
	}, request.words)})
}

func (s *server) refreshResultPreview(ctx context.Context, request *resultRequest) error {
	if request.check.pin != 0 {
		resolution, err := s.refreshResultPin(ctx, request, true)
		request.check.checkResolution = resolution
		return err
	}
	return refuseHiddenResultCheck(ctx, s.Deps.Store.Pool, request.callerProject, request.check.IssueKey, request.input.Check)
}

func refuseMissingNegativeControl(blockID string, input core.ResultWrite) error {
	if input.Verdict == "pass" && strings.TrimSpace(input.NegativeControl) == "" {
		return core.InputErrorf("negative_control", apicode.NegativeControlRequired,
			"negative_control is required: a pass of %s states a negative_control that breaks the behaviour proved: remove its rule or property, or give an input that rule must refuse. Merely wrong, empty or missing input is insufficient", blockID)
	}
	return nil
}

func (s *server) readResultRequest(w http.ResponseWriter, r *http.Request, input core.ResultWrite) (resultRequest, bool) {
	refused := func(err error) (resultRequest, bool) {
		s.WriteHandlerError(w, r, err)
		return resultRequest{}, false
	}
	input.Observed = lineending.ToLF(input.Observed)
	input.Surface = lineending.ToLF(input.Surface)
	input.Run = lineending.ToLF(input.Run)
	input.NegativeControl = lineending.ToLF(input.NegativeControl)
	branch, err := resultRunBranch(input.Run, input.RunBranch)
	if err != nil {
		return refused(err)
	}
	input.RunBranch = branch
	apiform.WarnLoneCR(r.Context(), "screenshots", input.Screenshots...)
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return resultRequest{}, false
	}
	if err := input.Refusal(); err != nil {
		return refused(err)
	}
	issueKey := r.PathValue("key")
	pool, err := s.ReadyPool()
	if err != nil {
		return refused(err)
	}

	callerProject, err := s.CallerProject(r)
	if err != nil {
		return refused(err)
	}
	var waitedForIndex bool
	check, err := withResultIndexRetry(r.Context(), s, &waitedForIndex, func() (resolvedCheck, error) {
		return s.resolveCheck(r.Context(), pool, issueKey, callerProject, input.Check)
	})
	if err != nil {
		return refused(err)
	}
	if err := refuseUncoveredCheck(r.Context(), pool, callerProject, check.IssueKey, input.Check); err != nil {
		return refused(err)
	}

	var checkRepo *string
	if input.CarriedFrom == nil {
		checkRepo = s.resultCheckRepository(r.Context(), pool, check.IssueKey)
	}
	request := resultRequest{
		issueKey: issueKey, input: input, callerProject: callerProject, actor: actor, check: check,
		repo: checkRepo, waitedForIndex: waitedForIndex,
	}
	request.check.checkResolution, err = s.resolveResultRequestCommit(r.Context(), &request, check.checkResolution)
	if err != nil {
		return refused(err)
	}

	request.words, err = s.ReadLineWords(r.Context(), pool)
	if err != nil {
		return refused(err)
	}
	return request, true
}

func (s *server) resolveResultRequestCommit(ctx context.Context, request *resultRequest, resolution checkResolution) (checkResolution, error) {
	if request.input.CarriedFrom != nil {
		return resolution, nil
	}
	check := request.check
	check.checkResolution = resolution
	resolved, err := s.resolveResultCommit(ctx, check, request.repo, request.input.Commit)
	if err != nil {
		if accessErr := refuseHiddenResultCheck(ctx, s.Deps.Store.Pool, request.callerProject, check.IssueKey, request.input.Check); accessErr != nil {
			return checkResolution{}, accessErr
		}
	}
	return resolved, err
}

func (s *server) resultCheckRepository(ctx context.Context, q core.Queryer, checkIssue string) *string {
	if s.Deps.ResultsGitHubForAPI() == nil {
		return nil
	}
	return core.CheckIssueRepository(ctx, q, checkIssue).Repo
}

// refuseUncoveredCheck asks, for a result on a check of the issue checkIssue, whether the
func refuseUncoveredCheck(ctx context.Context, q core.Queryer, caller core.ProjectTie, checkIssue, check string) error {
	if !caller.Tied() {
		return nil
	}
	project, private, err := core.CheckIssueProject(ctx, q, caller, checkIssue)
	if err != nil {
		return err
	}
	if !access.CredentialCovers(core.ListedCredential(ctx, caller), project, private) {
		return unknownCheck(check)
	}
	return nil
}

func freshResultViewer(ctx context.Context, q core.Queryer) (context.Context, error) {
	if _, held := core.ViewerFrom(ctx); !held {
		return ctx, nil
	}
	readCtx, _, err := core.SnapshotViewerOf(ctx, q)
	return readCtx, err
}

func refuseHiddenResultProject(ctx context.Context, q core.Queryer, caller core.ProjectTie, project string, private bool, value string) error {
	readCtx, err := freshResultViewer(ctx, q)
	if err != nil {
		return err
	}
	if !core.SeesAnswerProject(readCtx, caller, project, private) {
		return unknownCheck(value)
	}
	return nil
}

func refuseHiddenResultCheck(ctx context.Context, q core.Queryer, caller core.ProjectTie, checkIssue, value string) error {
	project, private, err := core.IssueProject(ctx, q, checkIssue)
	if err != nil {
		return err
	}
	if project == "" {
		return unknownCheck(value)
	}
	return refuseHiddenResultProject(ctx, q, caller, project, private, value)
}

const checkContendedRetryAfter = 1

type recordedCheckResult struct {
	result displaymodel.CheckResult
	event  model.Event
	check  resolvedCheck
	role   core.IssueActorRole
}

func (s *server) recordResultWithFreshWords(ctx context.Context, request *resultRequest) (recordedCheckResult, error) {
	message := "check %s was reworded at each of %d attempts while this request waited to lock its issues, so nothing was recorded: read the check and retry"
	if request.check.pin != 0 {
		message = "the index or saved document version of check %s changed at each of %d attempts, so nothing was recorded: read the check and retry"
	}
	refusal := core.Errorf(apicode.CheckContended, message, request.check.BlockID, core.ResolutionAttempts)
	refusal.RetryAfter = checkContendedRetryAfter

	resolved := false
	written, err := core.ResolveThenLock(ctx,
		func(ctx context.Context) (checkResolution, error) {
			if !resolved {
				resolved = true
				return request.check.checkResolution, nil
			}
			if request.check.pin != 0 {
				resolution, err := s.refreshResultPin(ctx, request, false)
				if err != nil {
					return checkResolution{}, err
				}
				return s.resolveResultRequestCommit(ctx, request, resolution)
			}
			pool, check := s.Deps.Store.Pool, request.check.checkBlockRef
			if err := refuseHiddenResultCheck(ctx, pool, request.callerProject, check.IssueKey, request.input.Check); err != nil {
				return checkResolution{}, err
			}
			basis, err := indexedCheckBlock(ctx, pool, check)
			if err != nil {
				return checkResolution{}, err
			}
			if basis.approvalCandidate != 0 {
				approved, found, err := approvedCheckResolution(ctx, pool, check, basis.approvalCandidate)
				if err != nil {
					return checkResolution{}, err
				}
				if found {
					return s.resolveResultRequestCommit(ctx, request, approved)
				}
			}
			if basis.Version == 0 {
				return checkResolution{}, unknownCheck(request.input.Check)
			}
			attributes, err := s.checkBlockAttributes(ctx, check.ArtifactID, check.BlockID)
			if err != nil {
				return checkResolution{}, err
			}
			return s.resolveResultRequestCommit(ctx, request, checkResolution{indexedCheck: basis, Attributes: attributes})
		},
		func(ctx context.Context, resolution checkResolution) (recordedCheckResult, error) {
			return s.recordResultUnderOwnerLocks(
				ctx, request.issueKey, request.callerProject, request.check.checkBlockRef, resolution,
				request.input, request.actor)
		},
		refusal)
	if err == refusal && request.check.pin != 0 {
		if _, pinErr := s.refreshResultPin(ctx, request, false); pinErr != nil {
			return recordedCheckResult{}, pinErr
		}
	}
	return written, err
}

func (s *server) refreshResultPin(ctx context.Context, request *resultRequest, preview bool) (checkResolution, error) {
	pool := s.Deps.Store.Pool
	return withResultIndexRetry(ctx, s, &request.waitedForIndex, func() (checkResolution, error) {
		var indexed indexedCheck
		var latest int
		var project string
		var private bool
		err := pool.QueryRow(ctx, `
			select `+resultCheckIndexSQL+`, coalesce(approved.version, 0), `+resultLatestStoredSQL+`,
			       i.project_key, p.visibility = 'private'
			from artifacts a
			left join `+resultCheckIndexJoinSQL+`
			join issues i on i.key = a.issue_key
			join projects p on p.key = i.project_key
			left join lateral (`+approvedCheckCandidateSQL+`) approved on true
			where a.id = $1::uuid
		`, request.check.ArtifactID, request.check.BlockID).
			Scan(&indexed.Version, &indexed.SHA256, &indexed.approvalCandidate, &latest, &project, &private)
		if errors.Is(err, pgx.ErrNoRows) {
			return checkResolution{}, unknownCheck(request.input.Check)
		}
		if err != nil {
			return checkResolution{}, err
		}
		if err := refuseHiddenResultProject(ctx, pool, request.callerProject, project, private, request.input.Check); err != nil {
			return checkResolution{}, err
		}
		prior := request.check.checkResolution
		if preview && indexed.approvalCandidate == prior.approvalCandidate &&
			(prior.approvedDocumentVersion != 0 || latest == prior.pinnedDocumentVersion) {
			return prior, nil
		}
		resolution, err := s.resolveCheckPin(ctx, pool, request.check.checkBlockRef, indexed, latest, request.check.pin, request.input.Check)
		if err != nil || !preview {
			return resolution, err
		}
		return s.resolveResultRequestCommit(ctx, request, resolution)
	})
}

func (s *server) recordResultUnderOwnerLocks(
	ctx context.Context, issueKey string, callerProject core.ProjectTie, check checkBlockRef, resolved checkResolution,
	input core.ResultWrite, actor model.Actor,
) (recordedCheckResult, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return recordedCheckResult{}, err
	}
	defer tx.Rollback(ctx)

	if _, err := core.LockIssueOwners(ctx, tx, issueKey, check.IssueKey); err != nil {
		return recordedCheckResult{}, err
	}
	recordingOpen, checkOpen, err := issuesOpenForResult(ctx, tx, issueKey, check.IssueKey)
	if err != nil {
		return recordedCheckResult{}, err
	}
	indexed, err := lockedCheckBasis(ctx, tx, check, resolved.indexedCheck)
	if err != nil {
		return recordedCheckResult{}, err
	}
	stale := indexed != resolved.indexedCheck
	if !stale && resolved.pinnedDocumentVersion != 0 {
		latest, err := core.SettledVersionNumber(ctx, tx, check.ArtifactID)
		if err != nil {
			return recordedCheckResult{}, err
		}
		if latest != resolved.pinnedDocumentVersion {
			var latestIndexed bool
			if err := tx.QueryRow(ctx, `
				select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = $2)
			`, check.ArtifactID, latest).Scan(&latestIndexed); err != nil {
				return recordedCheckResult{}, err
			}
			stale = !latestIndexed
		}
	}
	if err := refuseHiddenResultCheck(ctx, tx, callerProject, check.IssueKey, input.Check); err != nil {
		return recordedCheckResult{}, err
	}
	if indexed.Version == 0 && resolved.pinnedDocumentVersion == 0 && indexed.approvalCandidate == resolved.approvalCandidate {
		return recordedCheckResult{}, unknownCheck(input.Check)
	}
	if stale {
		return recordedCheckResult{}, core.ErrStaleResolution
	}
	current := resolvedCheck{checkBlockRef: check, checkResolution: resolved}
	if input.CarriedFrom != nil {
		resolved.commitRepo, err = s.prepareResultCarry(ctx, tx, current, &input)
	} else {
		err = refuseCheckProvedByCI(ctx, tx, current, input.Commit)
	}
	if err != nil {
		return recordedCheckResult{}, err
	}
	if err := refuseResultOnClosedIssue(recordingOpen, checkOpen, check.BlockID, resolved.Attributes.When); err != nil {
		return recordedCheckResult{}, err
	}
	if err := refuseMissingNegativeControl(check.BlockID, input); err != nil {
		return recordedCheckResult{}, err
	}
	if err := s.refuseResultScreenshots(ctx, tx, issueKey, check.IssueKey, input.Screenshots); err != nil {
		return recordedCheckResult{}, err
	}
	role, err := core.ReadIssueActorRole(ctx, tx, issueKey, actor)
	if err != nil {
		return recordedCheckResult{}, err
	}
	result := displaymodel.CheckResult{
		ID: uuid.NewString(), IssueKey: issueKey, CheckIssueKey: check.IssueKey,
		CheckArtifactID: check.ArtifactID, CheckBlockID: check.BlockID,
		CheckVersion: resolved.Version, CheckSHA256: resolved.SHA256,
		CheckSubject: resolved.Attributes.Subject, CheckProgram: resolved.Attributes.Program,
		Role: role.Role, Surface: input.Surface, Run: input.Run, Observed: input.Observed,
		RunBranch: input.RunBranch,
		CommitSHA: input.Commit, CommitRepo: resolved.commitRepo, NegativeControl: input.NegativeControl,
		CarriedFrom: input.CarriedFrom, CIAbsent: resolved.ciAbsent,
		Failed: input.Failed, Skipped: input.Skipped, Excluded: input.Excluded,
		Verdict: input.Verdict, Screenshots: nonNilStrings(input.Screenshots),
		Session: core.SessionOf(actor), Actor: actor,
	}
	event, err := s.AppendEvent(ctx, tx, model.ResultRecorded.New(core.IssueOwner(check.IssueKey).Event("", actor, nil), actor, model.CheckResultEventPayload{
		ResultID: result.ID, Issue: issueKey, CheckIssue: check.IssueKey,
		CheckArtifactID: check.ArtifactID, CheckBlockID: check.BlockID, CheckVersion: resolved.Version,
		When: resolved.Attributes.When, Verdict: result.Verdict, Role: result.Role, CommitSHA: result.CommitSHA,
	}))
	if err != nil {
		return recordedCheckResult{}, err
	}
	seq := int64(event.Seq)
	result.EventSeq = &seq
	result.CreatedAt = event.CreatedAt
	if err := insertCheckResult(ctx, tx, &result); err != nil {
		return recordedCheckResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return recordedCheckResult{}, err
	}
	return recordedCheckResult{
		result: result,
		event:  event,
		check:  resolvedCheck{checkBlockRef: check, checkResolution: resolved},
		role:   role,
	}, nil
}

func (s *server) listCheckResults(w http.ResponseWriter, r *http.Request) {
	credential, ok := s.AdmittedCredential(w, r)
	if !ok {
		return
	}
	if refuseResultsCommitAtCut(w, r) {
		return
	}
	query := r.URL.Query()
	at := query.Get("at")
	standing, check := query["results"], query["check"]
	if len(standing) > 1 || (len(standing) == 1 && standing[0] != "standing") ||
		len(check) > 1 || (len(check) == 1 && check[0] == "") ||
		(len(standing) == 1 && len(check) == 1) {
		core.WriteError(w, r, apicode.InvalidQuery, "give either results=standing or one nonempty check")
		return
	}
	comparisons := query["comparisons"]
	if len(comparisons) > 0 && (len(standing) != 1 || len(comparisons) != 1 || comparisons[0] != "none") {
		core.WriteError(w, r, apicode.InvalidQuery, "comparisons=none requires results=standing")
		return
	}
	view := core.ResultsView{
		Standing:      len(standing) == 1,
		NoComparisons: len(comparisons) == 1,
		Check:         query.Get("check"),
		QueueWriters:  true,
	}
	if at != core.NoCommitNamed && !commitid.Valid(at) {
		core.WriteError(w, r, apicode.InvalidQuery,
			"at must be a commit of "+commitid.Words)
		return
	}
	issueKey := r.PathValue("key")
	if err := s.requireIssueExists(r.Context(), issueKey); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	body, _, err := s.ReadIssueChecksView(r.Context(), issueKey, at, credential.ReadOnly, nil, trees, view)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); !atCut {
		answerCompatibilityCurrency(body.Checks, at)
	}
	trees.Resolve()
	core.WriteJSON(w, http.StatusOK, body)
}

func (s *server) readIssueChecks(ctx context.Context, issueKey, at string, readOnly bool, gate *core.CiGate, trees *texttrees.Reader) (core.IssueCheckResults, *core.ComparisonReader, error) {
	return s.ReadIssueChecksView(ctx, issueKey, at, readOnly, gate, trees, core.ResultsView{})
}

func resultRunBranch(run, reported string) (string, error) {
	recorded := core.SwitchedRunBranch(run)
	if reported == "" {
		return recorded, nil
	}
	if !core.ValidResultRunBranch(reported) {
		return "", core.Errorf(apicode.ResultInput, "run_branch must name the branch the measurement ran on")
	}
	if recorded != "" && reported != recorded {
		return "", core.Errorf(apicode.ResultInput, "run_branch disagrees with the branch switch in the recorded command")
	}
	return reported, nil
}

func refuseResultOnClosedIssue(recordingOpen, checkOpen bool, blockID, when string) error {
	if (!recordingOpen || !checkOpen) && when != core.CheckWhenAfterMerge && when != core.CheckWhenDefaultBranch {
		return core.Errorf(apicode.IssueClosed,
			"issue is closed: only a result for a check whose when is after_merge or default_branch is recorded there, and %s is %s", blockID, when)
	}
	return nil
}

func issuesOpenForResult(ctx context.Context, q core.Queryer, issueKey, checkIssueKey string) (bool, bool, error) {
	open := map[string]bool{}
	rows, err := q.Query(ctx, `select key, closed_at is null from issues where key = any($1)`,
		[]string{issueKey, checkIssueKey})
	if err != nil {
		return false, false, fmt.Errorf("read whether %s and %s are open: %w", issueKey, checkIssueKey, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var isOpen bool
		if err := rows.Scan(&key, &isOpen); err != nil {
			return false, false, fmt.Errorf("read whether %s and %s are open: %w", issueKey, checkIssueKey, err)
		}
		open[key] = isOpen
	}
	if err := rows.Err(); err != nil {
		return false, false, fmt.Errorf("read whether %s and %s are open: %w", issueKey, checkIssueKey, err)
	}
	recording, held := open[issueKey]
	if !held {
		return false, false, core.Errorf(apicode.NotFound, "issue not found")
	}
	check, held := open[checkIssueKey]
	if !held {
		return false, false, core.Errorf(apicode.NotFound, "issue not found")
	}
	return recording, check, nil
}

func (s *server) requireIssueExists(ctx context.Context, key string) error {
	err := s.RefuseMissingIssueOnPool(ctx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Errorf(apicode.NotFound, "issue not found")
	}
	return err
}

func unknownCheck(value string) error {
	return core.Errorf(apicode.UnknownCheck,
		"%s is no check of this issue's Verification document or of one above it", value)
}

func indexedCheckBlock(ctx context.Context, q core.Queryer, check checkBlockRef) (indexedCheck, error) {
	var live indexedCheck
	err := q.QueryRow(ctx, `
		select coalesce(approved.version, 0), `+resultCheckIndexSQL+`
		from artifacts a
		join issues i on i.key = a.issue_key
		join projects p on p.key = i.project_key
		left join lateral (`+approvedCheckCandidateSQL+`) approved on true
		left join `+resultCheckIndexJoinSQL+`
		where a.id = $1
	`, check.ArtifactID, check.BlockID).Scan(&live.approvalCandidate, &live.Version, &live.SHA256)
	if errors.Is(err, pgx.ErrNoRows) {
		return indexedCheck{}, nil
	}
	if err != nil {
		return indexedCheck{}, fmt.Errorf("read the check %s of document %s: %w", check.BlockID, check.ArtifactID, err)
	}
	return live, nil
}

func lockedCheckBasis(ctx context.Context, q core.Queryer, check checkBlockRef, prior indexedCheck) (indexedCheck, error) {
	live, err := indexedCheckBlock(ctx, q, check)
	if err != nil {
		return indexedCheck{}, err
	}
	if live.approvalCandidate != prior.approvalCandidate {
		return live, nil
	}
	if prior.approvedDocumentVersion != 0 {
		indexed := prior
		var blockID string
		err := q.QueryRow(ctx, approvedCheckIndexSQL, check.ArtifactID, prior.approvedDocumentVersion, []string{check.BlockID}).
			Scan(&blockID, &indexed.Version, &indexed.SHA256)
		if errors.Is(err, pgx.ErrNoRows) {
			return prior, nil
		}
		if err != nil {
			return indexedCheck{}, fmt.Errorf("read the check %s of document %s: %w", check.BlockID, check.ArtifactID, err)
		}
		return indexed, nil
	}
	return live, nil
}

func (s *server) checkBlockAttributes(ctx context.Context, artifactID, blockID string) (docs.CheckAttributes, error) {
	attributes := docs.CheckAttributes{When: docs.CheckWhenBeforeMerge}
	err := s.TypedBlocksIn(ctx, artifactID, "check", false, func(node *pmdoc.Node, id string, _ core.TypedBlockTree) {
		if id == blockID {
			attributes = docs.CheckAttributesOf(node)
		}
	})
	if err != nil {
		return docs.CheckAttributes{}, err
	}
	return attributes, nil
}

func isCIResultCheck(ctx context.Context, q core.Queryer, check resolvedCheck) (bool, error) {
	if !docs.CarriesCICheck(check.Attributes) {
		return false, nil
	}
	rule, err := docs.CICheckRuleIn(ctx, q, check.ArtifactID, check.BlockID, check.Attributes)
	return rule == "" && err == nil, err
}

func refuseCheckProvedByCI(ctx context.Context, q core.Queryer, check resolvedCheck, sha string) error {
	if check.ciAbsent {
		return refuseSupersededCIResult(ctx, q, check, *check.commitRepo, sha)
	}
	if ci, err := isCIResultCheck(ctx, q, check); err != nil || !ci {
		return err
	}
	return ciResultRefusal(check.BlockID, check.Attributes.CICheck, "the check's CI eligibility changed during the write")
}

func ciResultRefusal(block, job, detail string) error {
	return core.Errorf(apicode.CheckProvedByCI, "check %s uses CI job %q: %s. No agent result was recorded", block, job, detail)
}

func checkResultLine(check resolvedCheck, result displaymodel.CheckResult, words core.LineWords) string {
	recorder := "by " + result.Role
	if result.Role == "" {
		recorder = "with no role of the issue"
	}
	line := fmt.Sprintf("- Check %s (%s): %s at %s, recorded %s.",
		check.BlockID, check.Attributes.When, result.Verdict, result.CommitSHA, recorder)
	if strings.TrimSpace(result.Observed) == "" {
		return line + " The role recorded no reading."
	}
	tail := words.Cut(words.KeepThrough(result.Observed, core.CheckResultReadingRunes))
	if tail == "" {
		return line + " The reading holds only words this line leaves out."
	}
	return line + " " + tail
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// refuseResultScreenshots holds a result's screenshots to image documents of the recording
func (s *server) refuseResultScreenshots(ctx context.Context, q core.Queryer, issueKey, checkIssueKey string, screenshots []string) error {
	for _, screenshot := range screenshots {
		ref, ok := text.ParseRef(screenshot, text.Origins{})
		if !ok || ref.Kind != "artifact" || ref.IssueKey == "" ||
			(ref.IssueKey != issueKey && ref.IssueKey != checkIssueKey) {
			return core.Errorf(apicode.ResultInput,
				"screenshot %q names no image document of %s or %s", screenshot, issueKey, checkIssueKey)
		}
		var found bool
		err := q.QueryRow(ctx, `
			select true from artifacts where issue_key = $1 and slug = $2 and kind = 'image'
		`, ref.IssueKey, ref.ID).Scan(&found)
		if errors.Is(err, pgx.ErrNoRows) {
			return core.Errorf(apicode.ResultInput,
				"screenshot %q names no image document of %s or %s", screenshot, issueKey, checkIssueKey)
		}
		if err != nil {
			return fmt.Errorf("read screenshot %q: %w", screenshot, err)
		}
	}
	return nil
}

// commit is taken to be of: the linked repository refuseUnknownCommit answered before the write
func (s *server) readThroughPullRequests(ctx context.Context, checkIssueKey, sha string, repo *string) {
	if repo == nil || s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return
	}
	known, err := s.Deps.Attributor.HeadAttributedTo(ctx, s.Deps.Store.Pool, checkIssueKey, sha)
	if err != nil {
		slog.Warn("dispatch: read the pull request heads of a recorded result", "issue", checkIssueKey, "error", err)
		return
	}
	if known {
		return
	}
	if _, _, err := s.Deps.Attributor.ReadThroughCommitPulls(
		ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), s.Deps.Events, *repo, sha, time.Now()); err != nil {
		slog.Info("dispatch: GitHub named no pull request for a recorded result's commit",
			"repo", *repo, "commit", sha, "error", err)
	}
}
