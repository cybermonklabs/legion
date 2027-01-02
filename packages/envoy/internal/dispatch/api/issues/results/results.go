package results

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
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type CheckBlockRef struct {
	IssueKey   string
	ArtifactID string
	BlockID    string
}

type indexedCheck struct {
	Version                 int
	SHA256                  string
	approvalCandidate       int
	ApprovedDocumentVersion int `json:"-" dispatch:"private"`
}

type checkResolution struct {
	indexedCheck
	Attributes            docs.CheckAttributes
	pinnedDocumentVersion int
	commitRepo            *string
	commitRepositoryID    int64
	ciAbsent              bool
}

type ResolvedCheck struct {
	CheckBlockRef `dispatch:"private"`
	checkResolution
	Pin    int    `json:"-" dispatch:"private"`
	pinned string // the check at pin, as a refusal names it
}

type checkResultRecorded struct {
	Line       string                   `json:"line"`
	Result     displaymodel.CheckResult `json:"result"`
	RoleNotice string                   `json:"role_notice,omitempty"`
}

type checkResultDryRun struct {
	Line string `json:"line"`
}

type resultRequest struct {
	issueKey       string
	input          checkkit.ResultWrite
	callerProject  core.ProjectTie
	actor          model.Actor
	check          ResolvedCheck
	repo           *string
	waitedForIndex bool
}

// namesVersion is whether the caller named a version of the check. While the index of the check's document is owed,
// the server names the newest one itself.
func (r *resultRequest) namesVersion() bool {
	return r.check.Pin != 0 && r.check.pinned == r.input.Check
}

func (s *Server) recordCheckResult(w http.ResponseWriter, r *http.Request) {
	var input checkkit.CheckResultInput
	if !s.readIssueResultBody(w, r, &input) {
		return
	}
	s.recordCheckResultFrom(w, r, checkkit.ResultWrite{CheckResultInput: input})
}

// readIssueResultBody decodes an issue result body of /api/v1 into input, and answers a body that
// names a role with its refusal, as DecodeJSON answers a body it cannot read. It says whether the
// handler goes on.
func (s *Server) readIssueResultBody(w http.ResponseWriter, r *http.Request, input *checkkit.CheckResultInput) bool {
	body, err := core.ReadJSONBody(r, input, core.MaxJSONRequestBytes, core.ErrJSONTooLarge)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if s.RefuseResultRole(w, r, body, input.Actor, "issue") {
		return false
	}
	core.LogUndeclaredMembers(r, input, body)
	return true
}

func (s *Server) recordCheckResultFrom(w http.ResponseWriter, r *http.Request, input checkkit.ResultWrite) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.recordCheckResultFrom(w, r, input)
	}) {
		return
	}
	request, ok := s.readResultRequest(w, r, input)
	if !ok {
		return
	}
	var answer checkResultRecorded
	written, err := s.recordResultWithFreshWords(r.Context(), &request, func(tx pgx.Tx, written recordedCheckResult) error {
		answer = checkResultRecorded{
			Line:       checkResultLine(written.check, written.result),
			Result:     written.result,
			RoleNotice: noResultRoleReason(request.issueKey, written.role, written.result.Session),
		}
		handed := core.WriteAnswer{Status: http.StatusCreated, Body: answer, Events: []model.Event{written.event}}
		if failedAfterMerge(written) {
			handed.Later = []string{core.LaterEvents}
			handed.StepReads = checkResultRecorded{Result: displaymodel.CheckResult{ID: written.result.ID, CheckIssueKey: written.result.CheckIssueKey}}
		}
		return core.HandOver(w, r, tx, handed)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	// The read is of the check issue's pull requests, which can be an ancestor's: ask that issue
	// whether its pull requests come only from events.
	if request.input.CarriedFrom == nil && !s.RunsTaskWorkflow(r.Context(), request.check.IssueKey) {
		readThrough := request.repo
		if written.result.CommitRepo != nil {
			readThrough = written.result.CommitRepo
		}
		s.readThroughPullRequests(r.Context(), request.check.IssueKey, written.result.CommitSHA, readThrough)
	}
	s.PublishAt(r.Context(), written.committedAt, written.event)
	if failedAfterMerge(written) {
		s.Hooks.RunBeforeDefectNotice()
		notices, err := s.tellOfDefect(r.Context(), written.result)
		if err != nil {
			conversationkit.PartialWriteRecipients(r.Context())
			s.Log().Warn("dispatch: read the notice of a check that failed after the merge", "result", written.result.ID, "error", err)
		}
		for _, notice := range notices {
			events.ObserveCommittedID(r.Context(), notice.ID)
		}
	}
	graphkit.Of(s.Server).StoreDisplayTrees(r.Context(), written.result.ID, written.result.Observed)
	routing.WriteJSON(w, http.StatusCreated, answer)
}

func (s *Server) tellOfDefect(ctx context.Context, result displaymodel.CheckResult) ([]model.Event, error) {
	issuekit.Of(s.Server).SettleCheckDefectsOf(ctx, result.CheckIssueKey)
	var notice model.Event
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select event_id from delivery_intents where dedupe_id = $1 and event_id is not null order by created_at, id limit 1
	`, core.CheckDefectNoticeKeyPrefix+result.ID).Scan(&notice.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return []model.Event{notice}, err
}

func defectToldNow(s *core.Server, r *http.Request, stored []byte) (*core.WriteAnswer, error) {
	var recorded checkResultRecorded
	if err := json.Unmarshal(stored, &recorded); err != nil {
		return nil, fmt.Errorf("read the kept answer of a result: %w", err)
	}
	members, err := core.BodyMembers(stored)
	if err != nil {
		return nil, err
	}
	notices, err := (&Server{Server: s}).tellOfDefect(r.Context(), recorded.Result)
	if err != nil {
		return nil, fmt.Errorf("read the notice of a check that failed after the merge: %w", err)
	}
	return &core.WriteAnswer{
		Status: http.StatusCreated, Body: json.RawMessage(core.WithoutMembers(stored, members, []string{"write_recipients"})), Events: notices,
	}, nil
}

// RunsTaskWorkflow says whether issue's work runs as tasks, whose pull requests Dispatch learns
// only from GitHub's pull_request events: a result for a check of that issue reads no pull request
// from GitHub. Where the answer cannot be read, it reads none either.
func (s *Server) RunsTaskWorkflow(ctx context.Context, issue string) bool {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return false
	}
	runs, err := legionkit.RunsTaskWorkflow(ctx, s.Deps.Store.Pool, issue)
	if err != nil {
		slog.Warn("dispatch: read whether a result's issue runs as tasks", "issue", issue, "error", err)
		return true
	}
	return runs
}

// noResultRoleReason says why a session's result is stored with no role: the credential proves no
// session in a project that records proven sessions, the daemon published the holder without its
// proof, or the daemon has not listed the session. It is empty for a result stored with a role and
// for a person's.
func noResultRoleReason(issueKey string, stored legionkit.IssueActorRole, session string) string {
	switch {
	case stored.Role != "" || session == "":
		return ""
	case stored.Unproven:
		return fmt.Sprintf("Project %s records proven sessions, and the credential of this call does not prove session %s, so Dispatch took no role of %s for this call. A credential that proves the session, such as its broker token, records the role that the session holds.",
			stored.Project, session, issueKey)
	case stored.UnprovenRole != "":
		return legionkit.UnprovenRoleHolderNotice(issueKey, stored.UnprovenRole, session)
	default:
		return fmt.Sprintf("Session %s is not among the role holders of %s that the Legion daemon last published. If the daemon started this session for a claim that is still live, the publication may not have reached Dispatch yet: record the result again in one minute. A session whose claim ended, and a session the daemon did not start, record with no role.",
			session, issueKey)
	}
}

func (s *Server) dryRunCheckResult(w http.ResponseWriter, r *http.Request) {
	var input checkkit.CheckResultInput
	if !s.readIssueResultBody(w, r, &input) {
		return
	}
	s.dryRunCheckResultFrom(w, r, checkkit.ResultWrite{CheckResultInput: input})
}

func (s *Server) dryRunCheckResultFrom(w http.ResponseWriter, r *http.Request, input checkkit.ResultWrite) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.dryRunCheckResultFrom(w, r, input)
	}) {
		return
	}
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
		if _, err := s.PrepareResultCarry(r.Context(), pool, request.issueKey, request.actor, request.check, &request.input); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := RefuseMissingNegativeControl(request.check.BlockID, request.input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	role, err := legionkit.ReadIssueActorRole(r.Context(), pool, request.issueKey, request.actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, checkResultDryRun{Line: checkResultLine(request.check, displaymodel.CheckResult{
		Role: role.Role, Observed: request.input.Observed, CommitSHA: request.input.Commit, Verdict: request.input.Verdict,
	})})
}

func (s *Server) refreshResultPreview(ctx context.Context, request *resultRequest) error {
	if request.namesVersion() {
		resolution, err := s.refreshResultPin(ctx, request, true)
		request.check.checkResolution = resolution
		return err
	}
	return RefuseHiddenResultCheck(ctx, s.Deps.Store.Pool, request.callerProject, request.check.IssueKey, request.input.Check)
}

func RefuseMissingNegativeControl(blockID string, input checkkit.ResultWrite) error {
	if input.Verdict == "pass" && strings.TrimSpace(input.NegativeControl) == "" {
		return core.InputErrorf("negative_control", apicode.NegativeControlRequired,
			"negative_control is required: a pass of %s states a negative_control that breaks the behaviour proved: remove its rule or property, or give an input that rule must refuse. Merely wrong, empty or missing input is insufficient", blockID)
	}
	return nil
}

func (s *Server) readResultRequest(w http.ResponseWriter, r *http.Request, input checkkit.ResultWrite) (resultRequest, bool) {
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
	check, err := withResultIndexRetry(r.Context(), s.Server, &waitedForIndex, func() (ResolvedCheck, error) {
		return s.resolveCheck(r.Context(), pool, issueKey, callerProject, input.Check)
	})
	if err != nil {
		return refused(err)
	}
	if err := RefuseUncoveredCheck(r.Context(), pool, callerProject, check.IssueKey, input.Check); err != nil {
		return refused(err)
	}

	var checkRepo *string
	if input.CarriedFrom == nil {
		checkRepo = s.ResultCheckRepository(r.Context(), pool, check.IssueKey)
	}
	request := resultRequest{
		issueKey: issueKey, input: input, callerProject: callerProject, actor: actor, check: check,
		repo: checkRepo, waitedForIndex: waitedForIndex,
	}
	request.check.checkResolution, err = s.resolveResultRequestCommit(r.Context(), &request, check.checkResolution)
	if err != nil {
		return refused(err)
	}
	return request, true
}

func (s *Server) resolveResultRequestCommit(ctx context.Context, request *resultRequest, resolution checkResolution) (checkResolution, error) {
	if request.input.CarriedFrom != nil {
		return resolution, nil
	}
	check := request.check
	check.checkResolution = resolution
	var resolved checkResolution
	err := refuseStagingTargetResult(check)
	if err == nil {
		resolved, err = s.resolveResultCommit(ctx, check, request.repo, request.input.Commit)
	}
	if err != nil {
		if accessErr := RefuseHiddenResultCheck(ctx, s.Deps.Store.Pool, request.callerProject, check.IssueKey, request.input.Check); accessErr != nil {
			return checkResolution{}, accessErr
		}
	}
	return resolved, err
}

func (s *Server) ResultCheckRepository(ctx context.Context, q core.Queryer, checkIssue string) *string {
	if s.Deps.ResultsGitHubForAPI() == nil {
		return nil
	}
	return core.CheckIssueRepository(ctx, q, checkIssue).Repo
}

// refuseUncoveredCheck asks, for a result on a check of the issue checkIssue, whether the
func RefuseUncoveredCheck(ctx context.Context, q core.Queryer, caller core.ProjectTie, checkIssue, check string) error {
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
	if !issuekit.SeesAnswerProject(readCtx, caller, project, private) {
		return unknownCheck(value)
	}
	return nil
}

func RefuseHiddenResultCheck(ctx context.Context, q core.Queryer, caller core.ProjectTie, checkIssue, value string) error {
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
	result      displaymodel.CheckResult
	event       model.Event
	committedAt time.Time
	check       ResolvedCheck
	role        legionkit.IssueActorRole
}

func failedAfterMerge(written recordedCheckResult) bool {
	return written.result.Verdict == "fail" && written.check.Attributes.When == checkkit.CheckWhenAfterMerge
}

func (s *Server) recordResultWithFreshWords(
	ctx context.Context, request *resultRequest, last func(tx pgx.Tx, written recordedCheckResult) error,
) (recordedCheckResult, error) {
	message := "check %s was reworded at each of %d attempts while this request waited to lock its issues, so nothing was recorded: read the check and retry"
	if request.check.Pin != 0 {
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
			if request.check.Pin != 0 {
				resolution, err := s.refreshResultPin(ctx, request, false)
				if err != nil {
					return checkResolution{}, err
				}
				return s.resolveResultRequestCommit(ctx, request, resolution)
			}
			pool, check := s.Deps.Store.Pool, request.check.CheckBlockRef
			if err := RefuseHiddenResultCheck(ctx, pool, request.callerProject, check.IssueKey, request.input.Check); err != nil {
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
				ctx, request.issueKey, request.callerProject, request.check.CheckBlockRef, resolution,
				request.input, request.actor, last)
		},
		refusal)
	if err == refusal && request.check.Pin != 0 {
		if _, pinErr := s.refreshResultPin(ctx, request, false); pinErr != nil {
			return recordedCheckResult{}, pinErr
		}
	}
	return written, err
}

func (s *Server) refreshResultPin(ctx context.Context, request *resultRequest, preview bool) (checkResolution, error) {
	pool := s.Deps.Store.Pool
	return withResultIndexRetry(ctx, s.Server, &request.waitedForIndex, func() (checkResolution, error) {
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
			(prior.ApprovedDocumentVersion != 0 || latest == prior.pinnedDocumentVersion) {
			return prior, nil
		}
		resolution, err := s.resolveNamedCheckPin(ctx, pool, request.check.CheckBlockRef, indexed, latest, request.check.Pin, request.check.pinned)
		var refusal *apicode.Refused
		if !request.namesVersion() && errors.As(err, &refusal) && refusal.Code == apicode.UnknownCheck {
			contended := core.Errorf(apicode.CheckContended,
				"check %s changed while this request waited to lock its issues, so nothing was recorded: read the check and retry", request.check.BlockID)
			contended.RetryAfter = checkContendedRetryAfter
			return checkResolution{}, contended
		}
		if err != nil || !preview {
			return resolution, err
		}
		return s.resolveResultRequestCommit(ctx, request, resolution)
	})
}

func (s *Server) recordResultUnderOwnerLocks(
	ctx context.Context, issueKey string, callerProject core.ProjectTie, check CheckBlockRef, resolved checkResolution,
	input checkkit.ResultWrite, actor model.Actor, last func(tx pgx.Tx, written recordedCheckResult) error,
) (recordedCheckResult, error) {
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := issuekit.LockIssueOwners(ctx, tx, issueKey, check.IssueKey)
		return err
	})
	if err != nil {
		return recordedCheckResult{}, err
	}
	defer tx.Rollback(ctx)
	recordingOpen, checkOpen, err := IssuesOpenForResult(ctx, tx, issueKey, check.IssueKey)
	if err != nil {
		return recordedCheckResult{}, err
	}
	indexed, err := lockedCheckBasis(ctx, tx, check, resolved.indexedCheck)
	if err != nil {
		return recordedCheckResult{}, err
	}
	stale := indexed != resolved.indexedCheck
	if !stale && resolved.pinnedDocumentVersion != 0 {
		latest, err := documentkit.SettledVersionNumber(ctx, tx, check.ArtifactID)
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
	if err := RefuseHiddenResultCheck(ctx, tx, callerProject, check.IssueKey, input.Check); err != nil {
		return recordedCheckResult{}, err
	}
	if indexed.Version == 0 && resolved.pinnedDocumentVersion == 0 && indexed.approvalCandidate == resolved.approvalCandidate {
		return recordedCheckResult{}, unknownCheck(input.Check)
	}
	if stale {
		return recordedCheckResult{}, core.ErrStaleResolution
	}
	current := ResolvedCheck{CheckBlockRef: check, checkResolution: resolved}
	if input.CarriedFrom != nil {
		resolved.commitRepo, err = s.PrepareResultCarry(ctx, tx, issueKey, actor, current, &input)
		resolved.commitRepositoryID = 0
	} else {
		err = refuseCheckProvedByCI(ctx, tx, current, input.Commit)
	}
	if err != nil {
		return recordedCheckResult{}, err
	}
	if err := RefuseResultOnClosedIssue(recordingOpen, checkOpen, check.BlockID, resolved.Attributes.When); err != nil {
		return recordedCheckResult{}, err
	}
	if err := RefuseMissingNegativeControl(check.BlockID, input); err != nil {
		return recordedCheckResult{}, err
	}
	if err := s.RefuseResultScreenshots(ctx, tx, issueKey, check.IssueKey, input.Screenshots); err != nil {
		return recordedCheckResult{}, err
	}
	role, err := legionkit.ReadIssueActorRole(ctx, tx, issueKey, actor)
	if err != nil {
		return recordedCheckResult{}, err
	}
	attemptID, err := checkResultAttempt(ctx, tx, check, input.RequestID)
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
		CommitRepoID: resolved.commitRepositoryID, CarriedFrom: input.CarriedFrom, CIAbsent: resolved.ciAbsent,
		Failed: input.Failed, Skipped: input.Skipped, Excluded: input.Excluded,
		Verdict: input.Verdict, Screenshots: checkkit.NonNilStrings(input.Screenshots),
		Session: core.SessionOf(actor), Actor: actor,
		RequestID: input.RequestID, AttemptID: attemptID, Ran: input.Ran,
	}
	event, err := s.AppendEvent(ctx, tx, model.ResultRecorded.New(core.IssueOwner(check.IssueKey).Event(actor), actor, model.CheckResultEventPayload{
		ResultID: result.ID, Issue: issueKey, CheckIssue: check.IssueKey,
		CheckArtifactID: check.ArtifactID, CheckBlockID: check.BlockID, CheckVersion: resolved.Version,
		When: resolved.Attributes.When, Verdict: result.Verdict, Role: result.Role, CommitSHA: result.CommitSHA,
		RequestID: result.RequestID, AttemptID: result.AttemptID, Ran: result.Ran,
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
	written := recordedCheckResult{
		result: result,
		event:  event,
		check:  ResolvedCheck{CheckBlockRef: check, checkResolution: resolved},
		role:   role,
	}
	if err := last(tx, written); err != nil {
		return recordedCheckResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return recordedCheckResult{}, err
	}
	written.committedAt = s.Deps.Events.CommitReturned()
	return written, nil
}

func checkResultAttempt(ctx context.Context, tx pgx.Tx, check CheckBlockRef, request string) (string, error) {
	if request == "" {
		return "", nil
	}
	var before int
	if err := store.AsOwnerIn(ctx, tx, store.OwnerJudgesChecks, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select count(*) from check_results
			where check_artifact_id = $1::uuid and check_block_id = $2 and request_id = $3
		`, check.ArtifactID, check.BlockID, request).Scan(&before)
	}); err != nil {
		return "", fmt.Errorf("count the attempts of request %s at check %s: %w", request, check.BlockID, err)
	}
	return fmt.Sprintf("%s/%s/%s/%d", request, check.IssueKey, check.BlockID, before+1), nil
}

func (s *Server) listCheckResults(w http.ResponseWriter, r *http.Request) {
	httpanswer.DeclareReadBound(w, issuekit.CheckResultsReadBound)
	credential, ok := s.AdmittedCredential(w, r)
	if !ok {
		return
	}
	if checkkit.RefuseCommitAtCut(w, r) {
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
	exclude := query["exclude"]
	if len(exclude) > 0 && (len(exclude) != 1 || exclude[0] != "results" || len(standing) != 0 || len(check) != 0) {
		core.WriteError(w, r, apicode.InvalidQuery, "give exclude=results once without results or check")
		return
	}
	view := checkkit.ResultsView{
		Standing:       len(standing) == 1,
		NoComparisons:  len(comparisons) == 1,
		Check:          query.Get("check"),
		ExcludeResults: len(exclude) == 1,
		QueueWriters:   true,
	}
	if at != checkkit.NoCommitNamed && !commitid.Valid(at) {
		core.WriteError(w, r, apicode.InvalidQuery,
			"at must be a commit of "+commitid.Words)
		return
	}
	issueKey := r.PathValue("key")
	if err := checkkit.Of(s.Server).RequireIssueExists(r.Context(), issueKey); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	body, _, err := checkkit.Of(s.Server).ReadIssueChecksView(r.Context(), issueKey, at, credential.ReadOnly, nil, trees, view)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); !atCut {
		answerCompatibilityCurrency(body.Checks, at)
	}
	trees.Resolve()
	routing.WriteJSON(w, http.StatusOK, body)
}

func resultRunBranch(run, reported string) (string, error) {
	recorded := checkkit.SwitchedRunBranch(run)
	if reported == "" {
		return recorded, nil
	}
	if !checkkit.ValidResultRunBranch(reported) {
		return "", core.Errorf(apicode.ResultInput, "run_branch must name the branch the measurement ran on")
	}
	if recorded != "" && reported != recorded {
		return "", core.Errorf(apicode.ResultInput, "run_branch disagrees with the branch switch in the recorded command")
	}
	return reported, nil
}

func RefuseResultOnClosedIssue(recordingOpen, checkOpen bool, blockID, when string) error {
	if (!recordingOpen || !checkOpen) && when != checkkit.CheckWhenAfterMerge && when != checkkit.CheckWhenDefaultBranch {
		return core.Errorf(apicode.IssueClosed,
			"issue is closed: only a result for a check whose when is after_merge or default_branch is recorded there, and %s is %s", blockID, when)
	}
	return nil
}

func IssuesOpenForResult(ctx context.Context, q core.Queryer, issueKey, checkIssueKey string) (bool, bool, error) {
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

func unknownCheck(value string) error {
	return core.Errorf(apicode.UnknownCheck,
		"%s is no check of this issue's Verification document or of one above it", value)
}

func indexedCheckBlock(ctx context.Context, q core.Queryer, check CheckBlockRef) (indexedCheck, error) {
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

func lockedCheckBasis(ctx context.Context, q core.Queryer, check CheckBlockRef, prior indexedCheck) (indexedCheck, error) {
	live, err := indexedCheckBlock(ctx, q, check)
	if err != nil {
		return indexedCheck{}, err
	}
	if live.approvalCandidate != prior.approvalCandidate {
		return live, nil
	}
	if prior.ApprovedDocumentVersion != 0 {
		indexed := prior
		var blockID string
		err := q.QueryRow(ctx, approvedCheckIndexSQL, check.ArtifactID, prior.ApprovedDocumentVersion, []string{check.BlockID}).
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

func (s *Server) checkBlockAttributes(ctx context.Context, artifactID, blockID string) (docs.CheckAttributes, error) {
	attributes := docs.CheckAttributes{When: docs.CheckWhenBeforeMerge}
	err := documentkit.Of(s.Server).TypedBlocksIn(ctx, artifactID, "check", false, func(node *pmdoc.Node, id string, _ documentkit.TypedBlockTree) {
		if id == blockID {
			attributes = docs.CheckAttributesOf(node)
		}
	})
	if err != nil {
		return docs.CheckAttributes{}, err
	}
	return attributes, nil
}

func IsCIResultCheck(ctx context.Context, q core.Queryer, check ResolvedCheck) (bool, error) {
	if !docs.CarriesCICheck(check.Attributes) {
		return false, nil
	}
	var rule string
	err := store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) (err error) {
		rule, err = docs.CICheckRuleIn(ctx, q, check.ArtifactID, check.BlockID, check.Attributes, func() string { return check.SHA256 })
		return err
	})
	return rule == "" && err == nil, err
}

func refuseStagingTargetResult(check ResolvedCheck) error {
	if _, _, staging := docs.StagingTargetSelector(check.Attributes.CICheck); staging && docs.CICheckRule(check.Attributes) == "" {
		return core.Errorf(apicode.CheckProvedByCI, "check %s requires a build-service staging report for %q. No agent result was recorded",
			check.BlockID, check.Attributes.CICheck)
	}
	return nil
}

func refuseCheckProvedByCI(ctx context.Context, q core.Queryer, check ResolvedCheck, sha string) error {
	if err := refuseStagingTargetResult(check); err != nil {
		return err
	}
	if check.ciAbsent {
		return RefuseSupersededCIResult(ctx, q, check, *check.commitRepo, sha)
	}
	if ci, err := IsCIResultCheck(ctx, q, check); err != nil || !ci {
		return err
	}
	return ciResultRefusal(check.BlockID, check.Attributes.CICheck, "the check's CI eligibility changed during the write")
}

func ciResultRefusal(block, job, detail string) error {
	return core.Errorf(apicode.CheckProvedByCI, "check %s uses CI job %q: %s. No agent result was recorded", block, job, detail)
}

func checkResultLine(check ResolvedCheck, result displaymodel.CheckResult) string {
	recorder := "by " + result.Role
	if result.Role == "" {
		recorder = "with no role of the issue"
	}
	line := fmt.Sprintf("- Check %s (%s): %s at %s, recorded %s.",
		check.BlockID, check.Attributes.When, result.Verdict, result.CommitSHA, recorder)
	if strings.TrimSpace(result.Observed) == "" {
		return line + " The role recorded no reading."
	}
	tail := checkkit.LineText(result.Observed)
	if tail == "" {
		return line + " The reading holds only words this line leaves out."
	}
	return line + " " + tail
}

// refuseResultScreenshots holds a result's screenshots to image documents of the recording
func (s *Server) RefuseResultScreenshots(ctx context.Context, q core.Queryer, issueKey, checkIssueKey string, screenshots []string) error {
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
func (s *Server) readThroughPullRequests(ctx context.Context, checkIssueKey, sha string, repo *string) {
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
			append([]any{"repo", *repo, "commit", sha}, apirefusal.LogFields(err)...)...)
	}
}
