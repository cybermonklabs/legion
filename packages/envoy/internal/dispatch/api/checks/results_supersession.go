package checks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) putResultSupersessionV2(w http.ResponseWriter, r *http.Request) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !s.RequireResultV2(w, r, id) {
		return
	}
	input := core.V2Body[core.CheckResultSupersessionInput](r)
	if err := SupersessionRefusal(caller, human, input.AttestLegacyBranches); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, err := s.RecordedActor(r, caller, human, input.Actor)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	callerProject, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	annotation, err := s.SupersedeResult(r.Context(), id, displaymodel.CheckResultSupersession{
		Supersedes: input.Supersedes, Reason: input.Reason, Actor: actor,
		EarlierContext: input.EarlierContext, LaterContext: input.LaterContext, LegacyBranchesAttested: input.AttestLegacyBranches,
	}, callerProject)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, annotation)
}

// SupersessionRefusal is why this caller may not explain that one result replaces another, and nil where it may. attests
// says that the caller vouches for run branches that no result holds.
func SupersessionRefusal(caller model.Actor, human, attests bool) error {
	switch {
	case human:
		return nil
	case !core.CredentialProvesSession(caller) || !caller.Proven:
		return core.Errorf(apicode.ResultSupersessionForbidden, "a signed-in person or a credential that proves its session must record the explanation")
	case attests:
		return core.Errorf(apicode.ResultSupersessionForbidden, "only a signed-in person can attest to missing historical run branches")
	}
	return nil
}

// SupersedeResult records on the result id the explanation stated, as its writer sent it, for a caller who reads the
// result.
func (s *Server) SupersedeResult(ctx context.Context, id string, stated displaymodel.CheckResultSupersession, callerProject core.ProjectTie) (displaymodel.CheckResultSupersession, error) {
	refuse := func(words string) (displaymodel.CheckResultSupersession, error) {
		return displaymodel.CheckResultSupersession{}, core.Errorf(apicode.ResultSupersessionInput, "%s", words)
	}
	earlier, err := uuid.Parse(stated.Supersedes)
	if err != nil {
		return refuse("supersedes must name the earlier result by id")
	}
	stated.Supersedes, stated.Reason = earlier.String(), strings.TrimSpace(pmdoc.LineFeeds(stated.Reason))
	if !explainsSupersession(stated.Reason) {
		return refuse("reason must explain the repeated measurement in at least three words and twelve letters or digits")
	}
	stated.EarlierContext, stated.LaterContext = measurementContext(stated.EarlierContext), measurementContext(stated.LaterContext)
	if !checkkit.ValidResultRunBranch(stated.EarlierContext.Branch) || stated.LaterContext.Branch != stated.EarlierContext.Branch ||
		stated.EarlierContext.Environment == "" || stated.LaterContext.Environment == "" {
		return refuse("both measurements must name the same branch and describe their respective environments")
	}
	return s.recordResultSupersession(ctx, id, stated, callerProject)
}

func (s *Server) authorizeStoredSupersession(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	var kept displaymodel.CheckResultSupersession
	err := json.Unmarshal(stored, &kept)
	if err == nil {
		err = s.RefuseKeptSupersession(r.Context(), kept)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return stored, err == nil
}

// RefuseKeptSupersession refuses a repeat of the request that recorded kept as a new request for it would be refused.
func (s *Server) RefuseKeptSupersession(ctx context.Context, kept displaymodel.CheckResultSupersession) error {
	seen, err := core.SeesResult(ctx, s.Deps.Store.Pool, kept.Supersedes)
	if err == nil && !seen {
		err = invalidSupersessionPair()
	}
	return err
}

func (s *Server) recordResultSupersession(ctx context.Context, id string, annotation displaymodel.CheckResultSupersession, callerProject core.ProjectTie) (displaymodel.CheckResultSupersession, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	pool := s.Deps.Store.Pool
	later, err := readSupersessionPair(ctx, pool, viewer, id, annotation, callerProject)
	if err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	if later.Supersession != nil {
		return *later.Supersession, nil
	}
	repository, err := s.supersessionRepository(ctx, pool, later)
	if err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	if err := s.verifySupersessionBranch(ctx, repository, annotation.LaterContext.Branch, later.CommitSHA); err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}

	tx, err := s.Begin(ctx)
	if err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	defer tx.Rollback(ctx)

	// Retractions take the same owner lock. Recheck the pair and its repository after GitHub answers.
	if err := store.LockOwner(ctx, tx, store.IssueOwner(later.CheckIssueKey)); err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	if ctx, viewer, err = core.SnapshotViewerOf(ctx, tx); err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	current, err := readSupersessionPair(ctx, tx, viewer, id, annotation, callerProject)
	if err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	if current.Supersession != nil {
		return *current.Supersession, nil
	}
	currentRepository, err := s.supersessionRepository(ctx, tx, current)
	if err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	if !sameMeasurementSubject(later, current) || later.CheckIssueKey != current.CheckIssueKey ||
		!strings.EqualFold(repository, currentRepository) {
		return displaymodel.CheckResultSupersession{}, core.Errorf(apicode.ResultSupersessionConflict,
			"the measurement's subject changed while Dispatch checked the branch; retry the annotation")
	}
	err = tx.QueryRow(ctx, `
		insert into check_result_supersessions (later_result_id, earlier_result_id, reason, earlier_context, later_context, recorded_by, legacy_branches_attested)
		values ($1, $2, $3, $4, $5, $6, $7) on conflict (later_result_id) do nothing returning created_at`,
		id, annotation.Supersedes, annotation.Reason, annotation.EarlierContext, annotation.LaterContext,
		annotation.Actor, annotation.LegacyBranchesAttested).Scan(&annotation.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return displaymodel.CheckResultSupersession{}, explainedAlready()
	}
	if err != nil {
		return displaymodel.CheckResultSupersession{}, fmt.Errorf("record a check result supersession: %w", err)
	}
	event, err := s.AppendEvent(ctx, tx, model.ResultSuperseded.New(core.IssueOwner(current.CheckIssueKey).Event(annotation.Actor), annotation.Actor, model.CheckResultSupersededEventPayload{
		ResultID: current.ID, Supersedes: annotation.Supersedes, CheckBlockID: current.CheckBlockID,
	}))
	if err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	s.Publish(ctx, event)
	return annotation, nil
}

func readSupersessionPair(ctx context.Context, q core.Queryer, viewer model.Viewer, id string, annotation displaymodel.CheckResultSupersession,
	callerProject core.ProjectTie,
) (displaymodel.CheckResult, error) {
	later, err := readCheckResult(ctx, q, id)
	if err != nil {
		return displaymodel.CheckResult{}, err
	}
	if err := RefuseRetractionOfUncoveredCheck(ctx, q, callerProject, later.CheckIssueKey); err != nil {
		return displaymodel.CheckResult{}, err
	}
	if !later.RecordedAt.IsZero() && !later.Actor.Proven {
		return displaymodel.CheckResult{}, core.Errorf(apicode.ResultSupersessionForbidden, "the later measurement must have been recorded by a verified author")
	}
	if !checkkit.IndependentSupersessionActor(annotation.Actor, later) {
		return displaymodel.CheckResult{}, core.Errorf(apicode.ResultSupersessionForbidden, "the explanation needs an independent reviewer of the later result")
	}
	earlier, err := checkkit.ScanCheckResult(q.QueryRow(ctx, checkkit.CheckResultSelect+`
		where id = $1 and check_artifact_id = $2 and check_block_id = $3 and `+access.ResultClause("check_results", "$4"),
		annotation.Supersedes, later.CheckArtifactID, later.CheckBlockID, access.VisibilityArgument(viewer)))
	if errors.Is(err, pgx.ErrNoRows) {
		return displaymodel.CheckResult{}, invalidSupersessionPair()
	}
	if err != nil {
		return displaymodel.CheckResult{}, fmt.Errorf("read the earlier check result: %w", err)
	}
	if !core.IssueKeySeen(ctx)(earlier.IssueKey) {
		return displaymodel.CheckResult{}, invalidSupersessionPair()
	}
	if callerProject.Tied() {
		project, private, err := core.IssueProject(ctx, q, earlier.IssueKey)
		if err != nil {
			return displaymodel.CheckResult{}, err
		}
		if project == "" || !access.CredentialCovers(core.ListedCredential(ctx, callerProject), project, private) {
			return displaymodel.CheckResult{}, core.OutsideProjectScopeError(callerProject)
		}
	}
	if !sameMeasurementSubject(earlier, later) || !earlier.OrderTime().Before(later.OrderTime()) {
		return displaymodel.CheckResult{}, invalidSupersessionPair()
	}
	if err := validateSupersessionBranches(earlier, later, annotation); err != nil {
		return displaymodel.CheckResult{}, err
	}
	if present := later.Supersession; present != nil {
		if present.Supersedes == annotation.Supersedes && present.Reason == annotation.Reason &&
			present.EarlierContext == annotation.EarlierContext && present.LaterContext == annotation.LaterContext &&
			present.LegacyBranchesAttested == annotation.LegacyBranchesAttested &&
			apiform.IdentityOf(present.Actor) == apiform.IdentityOf(annotation.Actor) {
			return later, nil
		}
		return displaymodel.CheckResult{}, explainedAlready()
	}
	var retracted bool
	err = q.QueryRow(ctx, `select exists (select 1 from check_result_retractions where result_id in ($1, $2))`, id, earlier.ID).Scan(&retracted)
	if err != nil {
		return displaymodel.CheckResult{}, fmt.Errorf("read the retractions for supersession: %w", err)
	}
	if retracted {
		return displaymodel.CheckResult{}, core.Errorf(apicode.ResultRetracted, "a retracted measurement cannot take part in a new supersession")
	}
	return later, nil
}

func explainedAlready() error {
	return core.Errorf(apicode.ResultSupersessionConflict, "this result already has a supersession explanation")
}

func (s *Server) supersessionRepository(ctx context.Context, q store.Queryer, result displaymodel.CheckResult) (string, error) {
	own, err := refs.IssueRepository(ctx, q, result.CheckIssueKey)
	if err != nil {
		return "", err
	}
	if result.CommitRepo == nil {
		if own == nil {
			return "", core.Errorf(apicode.ResultSupersessionInput, "the measurement has no repository in which to verify the branch")
		}
		return *own, nil
	}
	repo := *result.CommitRepo
	if own == nil || strings.EqualFold(*own, repo) {
		return repo, nil
	}
	heads, err := s.Deps.Attributor.HeadsAttributedTo(ctx, q, result.CheckIssueKey, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return "", err
	}
	if checkkit.ParentReadThroughOwn(heads, *own, repo) {
		return *own, nil
	}
	return repo, nil
}

func (s *Server) verifySupersessionBranch(ctx context.Context, repository, branch, commit string) error {
	ctx, cancel := s.Clock().WithTimeout(ctx, githubapp.RequestTimeout)
	defer cancel()
	contains, err := checkkit.Of(s.Server).ExactResultCommitOnBranch(ctx, repository, branch, commit)
	switch {
	case errors.Is(err, githubapp.ErrNoBranch):
		return core.Errorf(apicode.ResultSupersessionInput, "the annotation must name an existing branch of the measurement's repository")
	case err != nil:
		return core.Errorf(apicode.GitHubUnreadable, "Dispatch could not verify the branch of the measurement's repository")
	case !contains:
		return core.Errorf(apicode.ResultSupersessionInput, "the measurement's commit is not on the annotation branch")
	default:
		return nil
	}
}

func validateSupersessionBranches(earlier, later displaymodel.CheckResult, annotation displaymodel.CheckResultSupersession) error {
	attested := checkkit.VerifiedLegacyBranchAttestation(annotation)
	if annotation.LegacyBranchesAttested && earlier.RunBranch != "" && later.RunBranch != "" {
		return core.Errorf(apicode.ResultSupersessionInput, "attest_legacy_branches requires a missing historical run branch")
	}
	for _, result := range []displaymodel.CheckResult{earlier, later} {
		if checkkit.MatchesSupersessionBranch(result, annotation.LaterContext.Branch, attested) {
			continue
		}
		if result.RunBranch != "" {
			return core.Errorf(apicode.ResultSupersessionInput, "the annotation branch disagrees with a recorded run branch")
		}
		if !result.RecordedAt.IsZero() {
			return core.Errorf(apicode.ResultSupersessionInput, "a newly recorded measurement must carry its own run branch")
		}
		return core.Errorf(apicode.ResultSupersessionInput, "a signed-in person must use attest_legacy_branches to attest to a missing historical run branch")
	}
	return nil
}

func measurementContext(context displaymodel.CheckMeasurementContext) displaymodel.CheckMeasurementContext {
	context.Branch = strings.TrimSpace(context.Branch)
	context.Environment = strings.TrimSpace(pmdoc.LineFeeds(context.Environment))
	return context
}

func explainsSupersession(reason string) bool {
	words, letters := 0, 0
	for _, field := range strings.Fields(reason) {
		before := letters
		for _, character := range field {
			if unicode.IsLetter(character) || unicode.IsDigit(character) {
				letters++
			}
		}
		if letters > before {
			words++
		}
	}
	return words >= 3 && letters >= 12
}

func invalidSupersessionPair() error {
	return core.Errorf(apicode.ResultSupersessionInput, "supersedes must name a strictly earlier measurement of the same check words, subject, program, and commit in the same repository")
}

func readCheckResult(ctx context.Context, q core.Queryer, id string) (displaymodel.CheckResult, error) {
	result, err := checkkit.ScanCheckResult(q.QueryRow(ctx, checkkit.CheckResultSelect+` where id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return displaymodel.CheckResult{}, core.Errorf(apicode.ResultNotFound, "result not found")
	}
	if err != nil {
		return displaymodel.CheckResult{}, fmt.Errorf("read result %s: %w", id, err)
	}
	return result, nil
}

func sameMeasurementSubject(a, b displaymodel.CheckResult) bool {
	return a.CheckArtifactID == b.CheckArtifactID && a.CheckBlockID == b.CheckBlockID &&
		a.CheckVersion == b.CheckVersion && a.CheckSHA256 == b.CheckSHA256 && a.CommitSHA == b.CommitSHA &&
		cmp.Or(a.CheckSubject, string(pmdoc.CheckSubjectCode)) == cmp.Or(b.CheckSubject, string(pmdoc.CheckSubjectCode)) &&
		a.CheckProgram == b.CheckProgram && resultRepository(a.CommitRepo) == resultRepository(b.CommitRepo)
}

func resultRepository(repo *string) string {
	if repo == nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(*repo), ".git")
}
