package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/text/unicode/norm"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var checkResultRole = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

var checkResultRequest = regexp.MustCompile(`^(step|delivery)/[A-Za-z0-9._:-]{1,128}$`)
var switchedRunBranchPrefix = regexp.MustCompile(`^git[ \t]+switch[ \t]+([[:alnum:]][[:alnum:]_./-]*)[ \t]*(?:&&|$)`)

const (
	checkWhenAfterMerge    = "after_merge"
	checkWhenDefaultBranch = "default_branch"
)

const checkResultReadingRunes = 80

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

type checkResultInput struct {
	Actor           *model.Actor `json:"actor"`
	Check           string       `json:"check" required:"true"`
	Role            string       `json:"role"`
	Surface         string       `json:"surface"`
	Run             string       `json:"run"`
	RunBranch       string       `json:"run_branch" description:"The branch of the recorded run. Supersession uses the run branch captured with the measurement."`
	Observed        string       `json:"observed"`
	Commit          string       `json:"commit" required:"true"`
	NegativeControl string       `json:"negative_control"`
	Verdict         string       `json:"verdict" required:"true"`
	Failed          int          `json:"failed"`
	Skipped         int          `json:"skipped"`
	Excluded        int          `json:"excluded"`
	Screenshots     []string     `json:"screenshots"`
	RequestID       string       `json:"request_id"`
	Ran             *bool        `json:"ran"`
}

type resultWrite struct {
	checkResultInput
	CarriedFrom *string
	Reason      string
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
	input          resultWrite
	callerProject  string
	actor          model.Actor
	check          resolvedCheck
	repo           *string
	words          lineWords
	waitedForIndex bool
}

func (s *server) recordCheckResult(w http.ResponseWriter, r *http.Request) {
	var input checkResultInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.recordCheckResultFrom(w, r, resultWrite{checkResultInput: input})
}

func (s *server) recordCheckResultFrom(w http.ResponseWriter, r *http.Request, input resultWrite) {
	request, ok := s.readResultRequest(w, r, input)
	if !ok {
		return
	}
	written, err := s.recordResultWithFreshWords(r.Context(), &request)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if request.input.CarriedFrom == nil {
		readThrough := request.repo
		if written.result.CommitRepo != nil {
			readThrough = written.result.CommitRepo
		}
		s.readThroughPullRequests(r.Context(), request.check.IssueKey, written.result.CommitSHA, readThrough)
	}
	s.publish(r.Context(), written.event)
	s.storeDisplayTrees(r.Context(), written.result.ID, written.result.Observed)
	notice, notTaken := s.answerRole(request.issueKey, request.input.Role, written.role, written.result.Session)
	WriteJSON(w, http.StatusCreated, checkResultRecorded{
		Line:         checkResultLine(written.check, written.result, request.words),
		Result:       written.result,
		RoleNotice:   notice,
		RoleNotTaken: notTaken,
	})
}

func (s *server) answerRole(issueKey, named string, stored issueActorRole, session string) (notice, notTaken string) {
	const later = " A later release refuses a result that names a role."
	taken := named != "" && named == stored.role
	if named != "" {
		s.noteResultRoleNamed(issueKey, session, taken)
	}
	if taken {
		return fmt.Sprintf("This call named the role %s. Dispatch records the role that the session holds, and that is %s.%s",
			named, stored.role, later), ""
	}
	reason := ""
	switch {
	case stored.role != "" || session == "":
	case stored.unproven:
		reason = fmt.Sprintf("Project %s records proven sessions, and the credential of this call does not prove session %s, so Dispatch took no role of %s for this call. A credential that proves the session, such as its broker token, records the role that the session holds.",
			stored.project, session, issueKey)
	case stored.unprovenRole != "":
		reason = unprovenRoleHolderNotice(issueKey, stored.unprovenRole, session)
	default:
		reason = fmt.Sprintf("Session %s is not among the role holders of %s that the Legion daemon last published. If the daemon started this session for a claim that is still live, the publication may not have reached Dispatch yet: record the result again in one minute. A session whose claim ended, and a session the daemon did not start, record with no role.",
			session, issueKey)
	}
	if named == "" {
		return reason, ""
	}
	notice = fmt.Sprintf("Dispatch did not take the role %s that this call named.", named)
	if !stored.unproven && stored.unprovenRole == "" {
		held := stored.role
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
	var input checkResultInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.dryRunCheckResultFrom(w, r, resultWrite{checkResultInput: input})
}

func (s *server) dryRunCheckResultFrom(w http.ResponseWriter, r *http.Request, input resultWrite) {
	request, ok := s.readResultRequest(w, r, input)
	if !ok {
		return
	}
	if err := s.refreshResultPreview(r.Context(), &request); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if request.input.CarriedFrom != nil {
		if _, err := s.prepareResultCarry(r.Context(), pool, request.check, &request.input); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if err := refuseMissingNegativeControl(request.check.BlockID, request.input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	role, err := readIssueActorRole(r.Context(), pool, request.issueKey, request.actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, checkResultDryRun{Line: checkResultLine(request.check, displaymodel.CheckResult{
		Role: role.role, Observed: request.input.Observed, CommitSHA: request.input.Commit, Verdict: request.input.Verdict,
	}, request.words)})
}

func (s *server) refreshResultPreview(ctx context.Context, request *resultRequest) error {
	if request.check.pin != 0 {
		resolution, err := s.refreshResultPin(ctx, request, true)
		request.check.checkResolution = resolution
		return err
	}
	return refuseHiddenResultCheck(ctx, s.deps.Store.Pool, request.callerProject, request.check.IssueKey, request.input.Check)
}

func refuseMissingNegativeControl(blockID string, input resultWrite) error {
	if input.Verdict == "pass" && strings.TrimSpace(input.NegativeControl) == "" {
		return errorf(apicode.NegativeControlRequired,
			"negative_control is required: a pass of %s states a negative_control that breaks the behaviour proved: remove its rule or property, or give an input that rule must refuse. Merely wrong, empty or missing input is insufficient", blockID)
	}
	return nil
}

func (s *server) readResultRequest(w http.ResponseWriter, r *http.Request, input resultWrite) (resultRequest, bool) {
	refused := func(err error) (resultRequest, bool) {
		s.writeHandlerError(w, r, err)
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
	warnOfALoneCR(r, "screenshots", input.Screenshots...)
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return resultRequest{}, false
	}
	if err := input.refusal(); err != nil {
		return refused(err)
	}
	issueKey := r.PathValue("key")
	pool, err := s.readyPool()
	if err != nil {
		return refused(err)
	}

	callerProject, _, err := s.callerProject(r)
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
	if input.CarriedFrom == nil && s.deps.resultsGitHub() != nil {
		checkRepo = checkIssueRepository(r.Context(), pool, check.IssueKey).repo
	}
	request := resultRequest{
		issueKey: issueKey, input: input, callerProject: callerProject, actor: actor, check: check,
		repo: checkRepo, waitedForIndex: waitedForIndex,
	}
	request.check.checkResolution, err = s.resolveResultRequestCommit(r.Context(), &request, check.checkResolution)
	if err != nil {
		return refused(err)
	}

	request.words, err = s.readLineWords(r.Context(), pool)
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
		if accessErr := refuseHiddenResultCheck(ctx, s.deps.Store.Pool, request.callerProject, check.IssueKey, request.input.Check); accessErr != nil {
			return checkResolution{}, accessErr
		}
	}
	return resolved, err
}

// refuseUncoveredCheck asks, for a result on a check of the issue checkIssue, whether the
func refuseUncoveredCheck(ctx context.Context, q queryer, caller, checkIssue, check string) error {
	if caller == "" {
		return nil
	}
	project, private, err := checkIssueProject(ctx, q, caller, checkIssue)
	if err != nil {
		return err
	}
	if !access.CredentialCovers(listedCredential(ctx, caller), project, private) {
		return unknownCheck(check)
	}
	return nil
}

func freshResultViewer(ctx context.Context, q queryer) (context.Context, error) {
	if _, held := viewerFrom(ctx); !held {
		return ctx, nil
	}
	readCtx, _, err := snapshotViewerOf(ctx, q)
	return readCtx, err
}

func refuseHiddenResultProject(ctx context.Context, q queryer, caller, project string, private bool, value string) error {
	readCtx, err := freshResultViewer(ctx, q)
	if err != nil {
		return err
	}
	if !seesAnswerProject(readCtx, caller, project, private) {
		return unknownCheck(value)
	}
	return nil
}

func refuseHiddenResultCheck(ctx context.Context, q queryer, caller, checkIssue, value string) error {
	project, private, err := issueProject(ctx, q, checkIssue)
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
	role   issueActorRole
}

func (s *server) recordResultWithFreshWords(ctx context.Context, request *resultRequest) (recordedCheckResult, error) {
	message := "check %s was reworded at each of %d attempts while this request waited to lock its issues, so nothing was recorded: read the check and retry"
	if request.check.pin != 0 {
		message = "the index or saved document version of check %s changed at each of %d attempts, so nothing was recorded: read the check and retry"
	}
	refusal := errorf(apicode.CheckContended, message, request.check.BlockID, resolutionAttempts)
	refusal.retryAfter = checkContendedRetryAfter

	resolved := false
	written, err := resolveThenLock(ctx,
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
			pool, check := s.deps.Store.Pool, request.check.checkBlockRef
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
	pool := s.deps.Store.Pool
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
	ctx context.Context, issueKey, callerProject string, check checkBlockRef, resolved checkResolution,
	input resultWrite, actor model.Actor,
) (recordedCheckResult, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return recordedCheckResult{}, err
	}
	defer tx.Rollback(ctx)

	if _, err := lockIssueOwners(ctx, tx, issueKey, check.IssueKey); err != nil {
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
		latest, err := settledVersionNumber(ctx, tx, check.ArtifactID)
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
		return recordedCheckResult{}, errStaleResolution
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
	if (!recordingOpen || !checkOpen) && resolved.Attributes.When != checkWhenAfterMerge && resolved.Attributes.When != checkWhenDefaultBranch {
		return recordedCheckResult{}, errorf(apicode.IssueClosed,
			"issue is closed: only a result for a check whose when is after_merge or default_branch is recorded there, and %s is %s", check.BlockID, resolved.Attributes.When)
	}
	if err := refuseMissingNegativeControl(check.BlockID, input); err != nil {
		return recordedCheckResult{}, err
	}
	if err := s.refuseResultScreenshots(ctx, tx, issueKey, check.IssueKey, input.Screenshots); err != nil {
		return recordedCheckResult{}, err
	}
	role, err := readIssueActorRole(ctx, tx, issueKey, actor)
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
		Role: role.role, Surface: input.Surface, Run: input.Run, Observed: input.Observed,
		RunBranch: input.RunBranch,
		CommitSHA: input.Commit, CommitRepo: resolved.commitRepo, NegativeControl: input.NegativeControl,
		CarriedFrom: input.CarriedFrom, CIAbsent: resolved.ciAbsent,
		Failed: input.Failed, Skipped: input.Skipped, Excluded: input.Excluded,
		Verdict: input.Verdict, Screenshots: nonNilStrings(input.Screenshots),
		Session: sessionOf(actor), Actor: actor,
		RequestID: input.RequestID, AttemptID: attemptID, Ran: input.Ran,
	}
	event, err := s.appendEvent(ctx, tx, issueOwner(check.IssueKey).event("result.recorded", actor, model.CheckResultEventPayload{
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

func checkResultAttempt(ctx context.Context, tx pgx.Tx, check checkBlockRef, request string) (string, error) {
	if request == "" {
		return "", nil
	}
	var before int
	if err := tx.QueryRow(ctx, `
		select count(*) from check_results
		where check_artifact_id = $1::uuid and check_block_id = $2 and request_id = $3
	`, check.ArtifactID, check.BlockID, request).Scan(&before); err != nil {
		return "", fmt.Errorf("count the attempts of request %s at check %s: %w", request, check.BlockID, err)
	}
	return fmt.Sprintf("%s/%s/%s/%d", request, check.IssueKey, check.BlockID, before+1), nil
}

type issueCheckResults struct {
	Checks                 []displaymodel.CheckBlock `json:"checks"`
	Issue                  string                    `json:"issue"`
	VerificationArtifactID string                    `json:"verification_artifact_id"`
}

func (s *server) listCheckResults(w http.ResponseWriter, r *http.Request) {
	credential, ok := s.admittedCredential(w, r)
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
		writeError(w, r, apicode.InvalidQuery, "give either results=standing or one nonempty check")
		return
	}
	comparisons := query["comparisons"]
	if len(comparisons) > 0 && (len(standing) != 1 || len(comparisons) != 1 || comparisons[0] != "none") {
		writeError(w, r, apicode.InvalidQuery, "comparisons=none requires results=standing")
		return
	}
	view := resultsView{
		standing:      len(standing) == 1,
		noComparisons: len(comparisons) == 1,
		check:         query.Get("check"),
	}
	if at != noCommitNamed && !commitid.Valid(at) {
		writeError(w, r, apicode.InvalidQuery,
			"at must be a commit of "+commitid.Words)
		return
	}
	issueKey := r.PathValue("key")
	if err := s.requireIssueExists(r.Context(), issueKey); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	body, _, err := s.readIssueChecksView(r.Context(), issueKey, at, credential.ReadOnly, nil, trees, view)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); !atCut {
		answerCompatibilityCurrency(body.Checks, at)
	}
	trees.resolve()
	WriteJSON(w, http.StatusOK, body)
}

func (s *server) readIssueChecks(ctx context.Context, issueKey, at string, readOnly bool, gate *ciGate, trees *displayTreeReader) (issueCheckResults, *comparisonReader, error) {
	return s.readIssueChecksView(ctx, issueKey, at, readOnly, gate, trees, resultsView{})
}

type resultsView struct {
	standing      bool
	check         string
	noComparisons bool
}

func (s *server) readIssueChecksView(ctx context.Context, issueKey, at string, readOnly bool, gate *ciGate, trees *displayTreeReader, view resultsView) (issueCheckResults, *comparisonReader, error) {
	body, reader, err := s.discoverIssueChecksView(ctx, issueKey, at, readOnly, gate, trees, view)
	if reader != nil {
		if flushErr := delivery.RequestCIWholeReads(ctx, s.deps.Store.Pool, reader.wholeReads); flushErr != nil {
			return issueCheckResults{}, nil, flushErr
		}
	}
	if err != nil {
		return issueCheckResults{}, nil, err
	}
	return body, reader, nil
}

func (s *server) discoverIssueChecksView(ctx context.Context, issueKey, at string, readOnly bool, gate *ciGate, trees *displayTreeReader, view resultsView) (issueCheckResults, *comparisonReader, error) {
	if gate == nil && githubrate.CallerOf(ctx) == GitHubCaller {
		ctx = githubrate.WithCaller(ctx, ResultsCaller)
	}
	_, atCut := asof.CutFrom(ctx)
	var artifact model.Artifact
	var held bool
	var repo repositoryAnswer
	var err error
	if atCut {
		artifact, held, err = s.verificationDocument(ctx, s.deps.Store.Pool, issueKey, "")
	} else {
		artifact, held, repo, err = s.verificationDocumentOfRead(ctx, issueKey)
	}
	if err != nil {
		return issueCheckResults{}, nil, err
	}
	body := issueCheckResults{Checks: []displaymodel.CheckBlock{}, Issue: issueKey, VerificationArtifactID: artifact.ID}
	if !held {
		return body, nil, nil
	}
	var checks []displaymodel.CheckBlock
	if atCut {
		checks, err = s.checkBlocksAtTheCut(ctx, artifact, trees)
	} else {
		checks, err = checkBlocksOf(ctx, s.deps.Store.Pool, s.deps.Docs, artifact, trees)
	}
	if err != nil {
		return issueCheckResults{}, nil, err
	}
	recorded, err := loadCheckResults(ctx, s.deps.Store.Pool, artifact.ID)
	if err != nil {
		return issueCheckResults{}, nil, err
	}
	retracted, err := loadCheckResultRetractions(ctx, s.deps.Store.Pool, artifact.ID)
	if err != nil {
		return issueCheckResults{}, nil, err
	}
	for index := range checks {
		results := recorded[checks[index].BlockID]
		if results == nil {
			results = []displaymodel.CheckResult{}
		}
		for result := range results {
			if retraction, held := retracted[results[result].ID]; held {
				results[result].Retracted = &retraction
			}
		}
		checks[index].Results = results
	}
	var reader *comparisonReader
	if !atCut {
		if s.deps.resultsGitHub() != nil {
			if err := s.takeResultsRead(ctx); err != nil {
				return issueCheckResults{}, nil, err
			}
			defer func() { <-s.resultsReads }()
		}
		reader = newComparisonReader(s, at, readOnly, map[string]repositoryAnswer{issueKey: repo})
		if gate != nil {
			reader.gateHeads = gate.heads
		}
		reader.learn(ctx, checks)
		headCI, err := s.deriveCIResults(ctx, reader, issueKey, checks, gate)
		if err != nil {
			return issueCheckResults{}, nil, err
		}
		reader.headCI = headCI
	}
	if !atCut {
		for index := range checks {
			if err := reader.answer(ctx, &checks[index]); err != nil {
				return issueCheckResults{}, reader, err
			}
		}
	}
	if view.check != "" {
		index := slices.IndexFunc(checks, func(check displaymodel.CheckBlock) bool { return check.BlockID == view.check })
		if index == -1 {
			checks = checks[:0]
		} else {
			checks = checks[index : index+1]
		}
	}
	for index := range checks {
		check := &checks[index]
		ciAtCut := atCut && validCICheck(*check, hasOrdinaryResult(check.Results))
		if view.standing && atCut {
			keepResultsThatMayStand(check)
		} else if view.standing {
			keepStandingResults(check)
		}
		if atCut {
			checkAtTheCut(ctx, check, index, ciAtCut)
		}
		if view.noComparisons {
			check.ComparedWith = check.ComparedWith[:0]
			check.PassStands.Subjects = nil
		}
		for i := range check.Results {
			trees.text(&check.Results[i].ObservedTree, check.Results[i].Observed)
		}
	}
	body.Checks = checks
	return body, reader, nil
}

// switchedRunBranch reads the explicit leading branch switch of a recorded command.
// Free-form run prose and commit-only checkouts do not establish a branch.
func switchedRunBranch(run string) string {
	fields := switchedRunBranchPrefix.FindStringSubmatch(strings.TrimSpace(run))
	if fields == nil || !validResultRunBranch(fields[1]) {
		return ""
	}
	return fields[1]
}

func resultRunBranch(run, reported string) (string, error) {
	recorded := switchedRunBranch(run)
	if reported == "" {
		return recorded, nil
	}
	if !validResultRunBranch(reported) {
		return "", errorf(apicode.ResultInput, "run_branch must name the branch the measurement ran on")
	}
	if recorded != "" && reported != recorded {
		return "", errorf(apicode.ResultInput, "run_branch disagrees with the branch switch in the recorded command")
	}
	return reported, nil
}

func validResultRunBranch(branch string) bool {
	return branch != "" && branch != "HEAD" && !commitid.Valid(branch) && !strings.ContainsFunc(branch, unicode.IsSpace)
}

func keepStandingResults(check *displaymodel.CheckBlock) {
	count := len(check.Results)
	check.ResultCount = &count
	if count < 2 {
		return
	}
	keep := make(map[string]struct{})
	for _, id := range check.PassStands.Results {
		keep[id] = struct{}{}
	}
	for _, subject := range check.PassStands.Subjects {
		for _, id := range subject.Results {
			keep[id] = struct{}{}
		}
		if subject.CI != nil && subject.CI.Result != "" {
			keep[subject.CI.Result] = struct{}{}
		}
	}
	if check.CI != nil {
		if check.CI.Result != "" {
			keep[check.CI.Result] = struct{}{}
		} else if check.CI.Commit == "" {
			if i := slices.IndexFunc(check.Results, func(result displaymodel.CheckResult) bool {
				return strings.HasPrefix(result.ID, ciResultIDPrefix)
			}); i >= 0 {
				keep[check.Results[i].ID] = struct{}{}
			}
		}
	}
	var counted, standing, named *displaymodel.CheckResult
	atBasis := map[string]*displaymodel.CheckResult{}
	pick := func(slot **displaymodel.CheckResult, result *displaymodel.CheckResult) {
		if *slot == nil || result.CreatedAt.After((*slot).CreatedAt) {
			*slot = result
		}
	}
	for i := range check.Results {
		result := &check.Results[i]
		if result.NotCounted != "" {
			continue
		}
		pick(&counted, result)
		if result.Retracted != nil {
			continue
		}
		pick(&standing, result)
		if result.CheckWordsMoved != nil && *result.CheckWordsMoved {
			continue
		}
		if result.CommitStands != nil && result.CommitStands.Answer == model.CommitAtBasis {
			newest := atBasis[result.CommitSHA]
			pick(&newest, result)
			atBasis[result.CommitSHA] = newest
		}
		if result.CommitSHA != "" {
			pick(&named, result)
		}
	}
	keep[check.Results[0].ID] = struct{}{}
	for _, result := range [...]*displaymodel.CheckResult{counted, standing, named} {
		if result != nil {
			keep[result.ID] = struct{}{}
		}
	}
	for _, result := range atBasis {
		keep[result.ID] = struct{}{}
	}
	for _, result := range check.Results {
		if _, held := keep[result.ID]; held && result.Supersession != nil {
			keep[result.Supersession.Supersedes] = struct{}{}
		}
	}
	check.Results = slices.DeleteFunc(check.Results, func(result displaymodel.CheckResult) bool {
		_, held := keep[result.ID]
		return !held
	})
}

func (input checkResultInput) refusal() error {
	if strings.TrimSpace(input.Check) == "" {
		return errorf(apicode.ResultInput, "check names the check block the result proves")
	}
	if input.Role != "" && !checkResultRole.MatchString(input.Role) {
		return errorf(apicode.ResultInput,
			"role is optional, and Dispatch records the role that the session holds, not this one. A role this call names is at most 32 characters of a-z, 0-9 and -")
	}
	if input.Verdict != "pass" && input.Verdict != "fail" {
		return errorf(apicode.ResultInput, "verdict is pass or fail")
	}
	if input.RequestID != "" && !checkResultRequest.MatchString(input.RequestID) {
		return errorf(apicode.ResultInput,
			"request_id is optional, and names the request the attempt answered: step/<Legion step record id> or delivery/<delivery id>, the id 1 to 128 characters of A-Z, a-z, 0-9, ., _, : and -")
	}
	if input.Ran != nil && !*input.Ran && input.Verdict != "fail" {
		return errorf(apicode.ResultContradicts,
			"a check that did not run (ran false) proves nothing, so its verdict is fail; this one is %s", input.Verdict)
	}
	if !commitid.Valid(input.Commit) {
		return errorf(apicode.ResultInput, "commit is the commit the check ran at: "+commitid.Words)
	}
	for _, count := range []struct {
		name  string
		cases int
	}{{"failed", input.Failed}, {"skipped", input.Skipped}, {"excluded", input.Excluded}} {
		if count.cases < 0 || !fitsIntegerColumn(count.cases) {
			return errorf(apicode.ResultInput, "%s counts cases, from 0 to %d", count.name, maxIntegerColumn)
		}
	}
	if input.Verdict == "pass" && (input.Failed > 0 || input.Skipped > 0 || input.Excluded > 0) {
		return errorf(apicode.ResultContradicts,
			"a pass counts no failed, skipped or excluded case; this one counts %d failed, %d skipped and %d excluded",
			input.Failed, input.Skipped, input.Excluded)
	}
	return nil
}

func issuesOpenForResult(ctx context.Context, tx pgx.Tx, issueKey, checkIssueKey string) (bool, bool, error) {
	open := map[string]bool{}
	rows, err := tx.Query(ctx, `select key, closed_at is null from issues where key = any($1)`,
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
		return false, false, errorf(apicode.NotFound, "issue not found")
	}
	check, held := open[checkIssueKey]
	if !held {
		return false, false, errorf(apicode.NotFound, "issue not found")
	}
	return recording, check, nil
}

func (s *server) requireIssueExists(ctx context.Context, key string) error {
	err := s.refuseMissingIssueOnPool(ctx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return errorf(apicode.NotFound, "issue not found")
	}
	return err
}

var verificationDocumentQuery = `select ` + docs.ArtifactColumns +
	roleDocumentFrom("artifacts", docs.ArtifactDeletionJoin, "$1", model.ArtifactRoleVerification) + `
		and ($2 = '' or slug = $2)` + roleHolderFirst

var verificationDocumentQueryAtCut = `
		select ` + docs.ArtifactColumns + ` from artifacts` + docs.ArtifactDeletionJoin + `
		where issue_key = $1 and ` + inboxsql.DocumentRolePredicate("", model.ArtifactRoleVerification) + ` and ($2 = '' or slug = $2)
		limit 1
	`

func (s *server) verificationDocument(ctx context.Context, q queryer, issueKey, slug string) (model.Artifact, bool, error) {
	var row pgx.Row
	if _, atCut := asof.CutFrom(ctx); atCut {
		row = q.QueryRow(ctx, verificationDocumentQueryAtCut, issueKey, slug)
	} else {
		row = q.QueryRow(ctx, verificationDocumentQuery, issueKey, slug)
	}
	artifact, err := docs.ScanArtifact(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Artifact{}, false, nil
	}
	if err != nil {
		return model.Artifact{}, false, fmt.Errorf("read the Verification document of %s: %w", issueKey, err)
	}
	return artifact, true, nil
}

var verificationDocumentOfReadQuery = `
	with recursive subjects as (select $1::text as key), ` + refs.IssueRepoTerms + `
	select ` + docs.ArtifactColumns + `, issue_repo.own, issue_repo.resolved, coalesce(issue_repo.too_deep, false)` +
	roleDocumentFrom("artifacts", docs.ArtifactDeletionJoin+`
	left join (
		select `+refs.IssueRepoColumns+` from issues i `+refs.IssueRepoJoin+` where i.key = $1
	) issue_repo (own, resolved, too_deep) on true`, "$1", model.ArtifactRoleVerification) + roleHolderFirst

func (s *server) verificationDocumentOfRead(ctx context.Context, issueKey string) (model.Artifact, bool, repositoryAnswer, error) {
	var repo repoScan
	artifact, err := docs.ScanArtifact(s.deps.Store.Pool.QueryRow(ctx, verificationDocumentOfReadQuery, issueKey), repo.targets()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Artifact{}, false, repositoryAnswer{}, nil
	}
	if err != nil {
		return model.Artifact{}, false, repositoryAnswer{}, fmt.Errorf("read the Verification document of %s: %w", issueKey, err)
	}
	return artifact, true, repo.answer(issueKey), nil
}

func unknownCheck(value string) error {
	return errorf(apicode.UnknownCheck,
		"%s is no check of this issue's Verification document or of one above it", value)
}

func indexedCheckBlock(ctx context.Context, q queryer, check checkBlockRef) (indexedCheck, error) {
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

func lockedCheckBasis(ctx context.Context, q queryer, check checkBlockRef, prior indexedCheck) (indexedCheck, error) {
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
	err := s.typedBlocksIn(ctx, artifactID, "check", false, func(node *pmdoc.Node, id string, _ typedBlockTree) {
		if id == blockID {
			attributes = docs.CheckAttributesOf(node)
		}
	})
	if err != nil {
		return docs.CheckAttributes{}, err
	}
	return attributes, nil
}

func validCICheck(check displaymodel.CheckBlock, hasOrdinaryResult bool) bool {
	attributes := docs.CheckAttributesOfBlock(check)
	return docs.CarriesCICheck(attributes) && docs.CICheckRule(attributes) == "" && !hasOrdinaryResult
}

func isCIResultCheck(ctx context.Context, q queryer, check resolvedCheck) (bool, error) {
	if !docs.CarriesCICheck(check.Attributes) {
		return false, nil
	}
	rule, err := docs.CICheckRuleIn(ctx, q, check.ArtifactID, check.BlockID, check.Attributes)
	return rule == "" && err == nil, err
}

func refuseCheckProvedByCI(ctx context.Context, q queryer, check resolvedCheck, sha string) error {
	if check.ciAbsent {
		return refuseSupersededCIResult(ctx, q, check, *check.commitRepo, sha)
	}
	if ci, err := isCIResultCheck(ctx, q, check); err != nil || !ci {
		return err
	}
	return ciResultRefusal(check.BlockID, check.Attributes.CICheck, "the check's CI eligibility changed during the write")
}

func ciResultRefusal(block, job, detail string) error {
	return errorf(apicode.CheckProvedByCI, "check %s uses CI job %q: %s. No agent result was recorded", block, job, detail)
}

func addressChecks(checks []displaymodel.CheckBlock, artifact model.Artifact) {
	issueKey := ""
	if artifact.IssueKey != nil {
		issueKey = *artifact.IssueKey
	}
	for index := range checks {
		checks[index].IssueKey = issueKey
		checks[index].Ref, _ = text.FormatBlockRef(text.Ref{
			Kind: "block", IssueKey: issueKey, ID: artifact.Slug, Block: checks[index].BlockID,
		})
	}
}

func blockWords(node *pmdoc.Node) string {
	var words []string
	pmdoc.Walk(node, func(child *pmdoc.Node) bool {
		if child.Type != "text" || child.Text == "" {
			return true
		}
		for _, word := range strings.Fields(child.Text) {
			if holdsURL(word) {
				continue
			}
			words = append(words, word)
		}
		return true
	})
	return strings.Join(words, " ")
}

func holdsURL(word string) bool {
	if !holdsLink(word) {
		return false
	}
	const scheme = "dispatch://"
	if strings.Trim(word, "\"'()[]{}<>`,.;!?") == scheme {
		return false
	}
	at := 0
	for _, span := range text.DispatchSpans(word) {
		if holdsLink(word[at:span[0]]) || holdsLink(word[span[0]+len(scheme):span[1]]) {
			return true
		}
		at = span[1]
	}
	return holdsLink(word[at:])
}

func holdsLink(word string) bool {
	return strings.Contains(word, "://")
}

type lineWords struct {
	issueKey    *regexp.Regexp
	hosts       []string
	punctuation string
}

const plainPunctuation = `.,;:!?'"-+()/`

func plainWord(word, punctuation string) bool {
	for _, r := range word {
		letter := unicode.IsLetter(r) &&
			!unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector, unicode.Cf)
		if !letter && !unicode.IsDigit(r) && !strings.ContainsRune(punctuation, r) {
			return false
		}
	}
	return true
}

func (s *server) readLineWords(ctx context.Context, q queryer) (lineWords, error) {
	rows, err := q.Query(ctx, `select key from projects`)
	if err != nil {
		return lineWords{}, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return lineWords{}, err
	}
	return lineWordsFor(keys, s.deps.Origins), nil
}

func lineWordsFor(keys []string, origins text.Origins) lineWords {
	words := lineWords{punctuation: plainPunctuation, hosts: origins.Hosts()}
	if len(keys) == 0 {
		return words
	}
	quoted := make([]string, len(keys))
	for index, key := range keys {
		quoted[index] = regexp.QuoteMeta(key)
	}
	words.issueKey = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:` + strings.Join(quoted, "|") +
		`)-` + text.IssueNumberShape + `(?:$|[^\p{L}\p{N}.]|\.(?:$|[^0-9]))`)
	return words
}

func (w lineWords) drops(word string) bool {
	return !plainWord(word, w.punctuation) || w.holds(word) || w.holds(norm.NFKC.String(word))
}

func (w lineWords) holds(word string) bool {
	return holdsLink(word) || w.holdsHost(word) || (w.issueKey != nil && w.issueKey.MatchString(word))
}

func (w lineWords) holdsHost(word string) bool {
	if len(w.hosts) == 0 {
		return false
	}
	lower := strings.ToLower(word)
	return slices.ContainsFunc(w.hosts, func(host string) bool { return host != "" && strings.Contains(lower, host) })
}

const lineMark = "…"

func (w lineWords) keep(text string) string {
	return w.keepThrough(text, math.MaxInt)
}

func (w lineWords) keepThrough(text string, budget int) string {
	var kept strings.Builder
	runes := 0
	lastDropped := false
	for word := range strings.FieldsSeq(text) {
		if runes > budget {
			break
		}
		dropped := w.drops(word)
		if dropped {
			if lastDropped {
				continue
			}
			word = lineMark
		}
		lastDropped = dropped
		if kept.Len() > 0 {
			kept.WriteByte(' ')
			runes++
		}
		kept.WriteString(word)
		runes += utf8.RuneCountInString(word)
	}
	return kept.String()
}

func blockContent(node *pmdoc.Node) string {
	if len(node.Children) == 0 {
		return ""
	}
	markdown, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: node.Children})
	if err != nil {
		slog.Warn("dispatch: render a typed block's content for its tree", "type", node.Type, "block", node.ID(), "error", docs.LoggedError(err))
		return ""
	}
	return markdown
}

func checkResultLine(check resolvedCheck, result displaymodel.CheckResult, words lineWords) string {
	recorder := "by " + result.Role
	if result.Role == "" {
		recorder = "with no role of the issue"
	}
	line := fmt.Sprintf("- Check %s (%s): %s at %s, recorded %s.",
		check.BlockID, check.Attributes.When, result.Verdict, result.CommitSHA, recorder)
	if strings.TrimSpace(result.Observed) == "" {
		return line + " The role recorded no reading."
	}
	tail := words.cut(words.keepThrough(result.Observed, checkResultReadingRunes))
	if tail == "" {
		return line + " The reading holds only words this line leaves out."
	}
	return line + " " + tail
}

func (w lineWords) cut(kept string) string {
	head, cut := text.HeadWords(kept, checkResultReadingRunes)
	if !cut {
		if head == "" || head == lineMark {
			return ""
		}
		return head
	}
	if head == lineMark {
		head = text.HeadRunes(kept, checkResultReadingRunes)
	}
	head = w.keep(head)
	if head == "" || head == lineMark {
		return ""
	}
	if !strings.HasSuffix(head, lineMark) {
		return head + lineMark
	}
	return head
}

func sessionOf(actor model.Actor) string {
	if actor.Kind == "session" {
		return actor.ID
	}
	return ""
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// refuseResultScreenshots holds a result's screenshots to image documents of the recording
func (s *server) refuseResultScreenshots(ctx context.Context, q queryer, issueKey, checkIssueKey string, screenshots []string) error {
	for _, screenshot := range screenshots {
		ref, ok := text.ParseRef(screenshot, text.Origins{})
		if !ok || ref.Kind != "artifact" || ref.IssueKey == "" ||
			(ref.IssueKey != issueKey && ref.IssueKey != checkIssueKey) {
			return errorf(apicode.ResultInput,
				"screenshot %q names no image document of %s or %s", screenshot, issueKey, checkIssueKey)
		}
		var found bool
		err := q.QueryRow(ctx, `
			select true from artifacts where issue_key = $1 and slug = $2 and kind = 'image'
		`, ref.IssueKey, ref.ID).Scan(&found)
		if errors.Is(err, pgx.ErrNoRows) {
			return errorf(apicode.ResultInput,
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
	if repo == nil || s.deps.Store == nil || s.deps.Store.Pool == nil {
		return
	}
	known, err := s.deps.Attributor.HeadAttributedTo(ctx, s.deps.Store.Pool, checkIssueKey, sha)
	if err != nil {
		slog.Warn("dispatch: read the pull request heads of a recorded result", "issue", checkIssueKey, "error", err)
		return
	}
	if known {
		return
	}
	if _, _, err := s.deps.Attributor.ReadThroughCommitPulls(
		ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), s.deps.Events, *repo, sha, time.Now()); err != nil {
		slog.Info("dispatch: GitHub named no pull request for a recorded result's commit",
			"repo", *repo, "commit", sha, "error", err)
	}
}
