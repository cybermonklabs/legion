package checks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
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
	if !human && (!core.CredentialProvesSession(caller) || !caller.Proven) {
		core.WriteError(w, r, apicode.ResultSupersessionForbidden, "a signed-in person or a credential that proves its session must record the explanation")
		return
	}
	input := core.V2Body[core.CheckResultSupersessionInput](r)
	if input.AttestLegacyBranches && !human {
		core.WriteError(w, r, apicode.ResultSupersessionForbidden, "only a signed-in person can attest to missing historical run branches")
		return
	}
	actor, err := s.RecordedActor(r, caller, human, input.Actor)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	earlier, err := uuid.Parse(input.Supersedes)
	reason := strings.TrimSpace(pmdoc.LineFeeds(input.Reason))
	if err != nil {
		core.WriteError(w, r, apicode.ResultSupersessionInput, "supersedes must name the earlier result by id")
		return
	}
	if !explainsSupersession(reason) {
		core.WriteError(w, r, apicode.ResultSupersessionInput, "reason must explain the repeated measurement in at least three words and twelve letters or digits")
		return
	}
	earlierContext, laterContext := measurementContext(input.EarlierContext), measurementContext(input.LaterContext)
	if !checkkit.ValidResultRunBranch(earlierContext.Branch) || laterContext.Branch != earlierContext.Branch ||
		earlierContext.Environment == "" || laterContext.Environment == "" {
		core.WriteError(w, r, apicode.ResultSupersessionInput, "both measurements must name the same branch and describe their respective environments")
		return
	}
	annotation := displaymodel.CheckResultSupersession{
		Supersedes: earlier.String(), Reason: reason, Actor: actor,
		EarlierContext: earlierContext, LaterContext: laterContext,
		LegacyBranchesAttested: input.AttestLegacyBranches,
	}
	callerProject, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	annotation, err = s.recordResultSupersession(r.Context(), id, annotation, callerProject)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, annotation)
}

func (s *Server) authorizeStoredSupersession(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	var kept displaymodel.CheckResultSupersession
	err := json.Unmarshal(stored, &kept)
	if err == nil {
		var seen bool
		if seen, err = core.SeesResult(r.Context(), s.Deps.Store.Pool, kept.Supersedes); err == nil && !seen {
			err = invalidSupersessionPair()
		}
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return stored, err == nil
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

// PlannedResult is what a row of the command bar that changes one check result shows of it: the
// issue it was recorded on, the check it measured, what it found, who recorded it and when, its
// retraction, the supersession it records and the result that replaced it.
type PlannedResult struct {
	IssueKey      string                                `json:"issue_key"`
	CheckIssueKey string                                `json:"check_issue_key"`
	CheckBlockID  string                                `json:"check_block_id"`
	Verdict       string                                `json:"verdict"`
	Observed      string                                `json:"observed"`
	Session       string                                `json:"session"`
	Actor         model.Actor                           `json:"actor"`
	CreatedAt     time.Time                             `json:"created_at"`
	Retracted     *model.CheckResultRetracted           `json:"retracted"`
	Supersession  *displaymodel.CheckResultSupersession `json:"supersession"`
	SupersededBy  *string                               `json:"superseded_by"`
}

// ResultAs reads the check result id as caller reads it, with caller's projects read in the same
// snapshot. A result whose recording issue's project or check issue's project caller does not read
// is MissingResultV2(id), as one that no result has. What it supersedes is left out where caller
// does not see that result's issue, and SupersededBy names the newest later result that replaced it,
// was not itself retracted and is recorded on an issue caller sees.
func ResultAs(ctx context.Context, pool *store.Pool, caller model.Actor, id string) (PlannedResult, error) {
	var planned PlannedResult
	err := pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		viewer, err := access.Resolve(ctx, tx, caller)
		if err != nil {
			return err
		}
		ctx := core.WithHeldViewer(ctx, viewer)
		found, sees, err := core.ReadCallerRow(ctx, tx, routing.ProjectPathResult, core.StepPath{"id": id}, viewer)
		if err != nil {
			return err
		}
		if !found || !sees {
			return core.MissingResultV2(id)
		}
		result, err := readCheckResult(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := core.WithholdUnseenSupersession(ctx, tx, &result); err != nil {
			return err
		}
		planned = PlannedResult{IssueKey: result.IssueKey, CheckIssueKey: result.CheckIssueKey, CheckBlockID: result.CheckBlockID,
			Verdict: result.Verdict, Observed: result.Observed, Session: result.Session, Actor: result.Actor, CreatedAt: result.CreatedAt,
			Supersession: result.Supersession}
		retracted, err := resultIsRetracted(ctx, tx, id)
		if err != nil {
			return err
		}
		if retracted {
			retraction, err := standingRetraction(ctx, tx, id)
			if err != nil {
				return err
			}
			planned.Retracted = &retraction
		}
		rows, err := tx.Query(ctx, `
			select later.id::text, later.issue_key from check_result_supersessions supersession
			join check_results later on later.id = supersession.later_result_id
			where supersession.earlier_result_id = $1
				and not exists (select from check_result_retractions retraction where retraction.result_id = later.id)
			order by coalesce(later.recorded_at, later.created_at) desc, later.id desc`, id)
		if err != nil {
			return fmt.Errorf("read what replaced result %s: %w", id, err)
		}
		seen := core.IssueKeySeen(ctx)
		var later, issue string
		_, err = pgx.ForEachRow(rows, []any{&later, &issue}, func() error {
			if planned.SupersededBy == nil && seen(issue) {
				planned.SupersededBy = &later
			}
			return nil
		})
		return err
	})
	return planned, err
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
