package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type checkResultSupersessionInput struct {
	Actor                *model.Actor                         `json:"actor"`
	Supersedes           string                               `json:"supersedes" required:"true"`
	Reason               string                               `json:"reason" required:"true"`
	EarlierContext       displaymodel.CheckMeasurementContext `json:"earlier_context" required:"true"`
	LaterContext         displaymodel.CheckMeasurementContext `json:"later_context" required:"true"`
	AttestLegacyBranches bool                                 `json:"attest_legacy_branches" description:"Attest to missing run branches of measurements recorded before Dispatch captured run branches. Only a signed-in person can attest."`
}

func (s *server) gateResultSupersession(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.admittedCaller(w, r)
		if !ok || !s.requireResultV2(w, r, r.PathValue("id")) {
			return
		}
		if !human && (!credentialProvesSession(caller) || !caller.Proven) {
			echoSupersessionRefusalKey(w, r)
			s.refuseCaller(w, r, route.Caller)
			return
		}
		if v2Body[checkResultSupersessionInput](r).AttestLegacyBranches && !human {
			echoSupersessionRefusalKey(w, r)
			writeError(w, r, apicode.ResultSupersessionForbidden, "only a signed-in person can attest to missing historical run branches")
			return
		}
		next(w, r)
	}
}

func echoSupersessionRefusalKey(w http.ResponseWriter, r *http.Request) {
	if key, present, err := requestKeyHeader(r); present && err == nil {
		w.Header().Set(contracts.IdempotencyKeyHeader, key)
	}
}

func (s *server) putResultSupersessionV2(w http.ResponseWriter, r *http.Request) {
	caller, human, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	input := v2Body[checkResultSupersessionInput](r)
	actor, err := recordedActor(r, caller, human, input.Actor)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	earlier, err := uuid.Parse(input.Supersedes)
	reason := strings.TrimSpace(pmdoc.LineFeeds(input.Reason))
	if err != nil {
		writeError(w, r, apicode.ResultSupersessionInput, "supersedes must name the earlier result by id")
		return
	}
	if !explainsSupersession(reason) {
		writeError(w, r, apicode.ResultSupersessionInput, "reason must explain the repeated measurement in at least three words and twelve letters or digits")
		return
	}
	earlierContext, laterContext := measurementContext(input.EarlierContext), measurementContext(input.LaterContext)
	if !validResultRunBranch(earlierContext.Branch) || laterContext.Branch != earlierContext.Branch ||
		earlierContext.Environment == "" || laterContext.Environment == "" {
		writeError(w, r, apicode.ResultSupersessionInput, "both measurements must name the same branch and describe their respective environments")
		return
	}
	annotation := displaymodel.CheckResultSupersession{
		Supersedes: earlier.String(), Reason: reason, Actor: actor,
		EarlierContext: earlierContext, LaterContext: laterContext,
		LegacyBranchesAttested: input.AttestLegacyBranches,
	}
	callerProject, _, err := s.callerProject(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	annotation, err = s.recordResultSupersession(r.Context(), id, annotation, callerProject)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, annotation)
}

func (s *server) recordResultSupersession(ctx context.Context, id string, annotation displaymodel.CheckResultSupersession, callerProject string) (displaymodel.CheckResultSupersession, error) {
	pool := s.deps.Store.Pool
	later, err := readSupersessionPair(ctx, pool, id, annotation, callerProject)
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

	tx, err := s.begin(ctx)
	if err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	defer tx.Rollback(ctx)

	// Retractions take the same owner lock. Recheck the pair and its repository after GitHub answers.
	if err := store.LockOwner(ctx, tx, store.IssueOwner(later.CheckIssueKey)); err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	current, err := readSupersessionPair(ctx, tx, id, annotation, callerProject)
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
		return displaymodel.CheckResultSupersession{}, errorf(apicode.ResultSupersessionConflict,
			"the measurement's subject changed while Dispatch checked the branch; retry the annotation")
	}
	if err := tx.QueryRow(ctx, `
		insert into check_result_supersessions (later_result_id, earlier_result_id, reason, earlier_context, later_context, recorded_by, legacy_branches_attested)
		values ($1, $2, $3, $4, $5, $6, $7) returning created_at`,
		id, annotation.Supersedes, annotation.Reason, annotation.EarlierContext, annotation.LaterContext,
		annotation.Actor, annotation.LegacyBranchesAttested).Scan(&annotation.CreatedAt); err != nil {
		return displaymodel.CheckResultSupersession{}, fmt.Errorf("record a check result supersession: %w", err)
	}
	event, err := s.appendEvent(ctx, tx, issueOwner(current.CheckIssueKey).event("result.superseded", annotation.Actor, map[string]string{
		"result_id": current.ID, "supersedes": annotation.Supersedes, "check_block_id": current.CheckBlockID, "commit_sha": current.CommitSHA,
	}))
	if err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	s.publish(ctx, event)
	return annotation, nil
}

func readSupersessionPair(ctx context.Context, q queryer, id string, annotation displaymodel.CheckResultSupersession, callerProject string) (displaymodel.CheckResult, error) {
	later, err := readCheckResult(ctx, q, id)
	if err != nil {
		return displaymodel.CheckResult{}, err
	}
	if err := refuseRetractionOfUncoveredCheck(ctx, q, callerProject, later.CheckIssueKey); err != nil {
		return displaymodel.CheckResult{}, err
	}
	if !later.RecordedAt.IsZero() && !later.Actor.Proven {
		return displaymodel.CheckResult{}, errorf(apicode.ResultSupersessionForbidden, "the later measurement must have been recorded by a verified author")
	}
	if !independentSupersessionActor(annotation.Actor, later) {
		return displaymodel.CheckResult{}, errorf(apicode.ResultSupersessionForbidden, "the explanation needs an independent reviewer of the later result")
	}
	earlier, err := scanCheckResult(q.QueryRow(ctx, checkResultSelect+`
		where id = $1 and check_artifact_id = $2 and check_block_id = $3`,
		annotation.Supersedes, later.CheckArtifactID, later.CheckBlockID))
	if errors.Is(err, pgx.ErrNoRows) {
		return displaymodel.CheckResult{}, invalidSupersessionPair()
	}
	if err != nil {
		return displaymodel.CheckResult{}, fmt.Errorf("read the earlier check result: %w", err)
	}
	if callerProject != "" {
		project, private, err := issueProject(ctx, q, earlier.IssueKey)
		if err != nil {
			return displaymodel.CheckResult{}, err
		}
		if project == "" || !access.CredentialCovers(listedCredential(ctx, callerProject), project, private) {
			return displaymodel.CheckResult{}, outsideProjectScopeError(callerProject)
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
			actorIdentity(present.Actor) == actorIdentity(annotation.Actor) {
			return later, nil
		}
		return displaymodel.CheckResult{}, errorf(apicode.ResultSupersessionConflict, "this result already has a supersession explanation")
	}
	var retracted bool
	err = q.QueryRow(ctx, `select exists (select 1 from check_result_retractions where result_id in ($1, $2))`, id, earlier.ID).Scan(&retracted)
	if err != nil {
		return displaymodel.CheckResult{}, fmt.Errorf("read the retractions for supersession: %w", err)
	}
	if retracted {
		return displaymodel.CheckResult{}, errorf(apicode.ResultRetracted, "a retracted measurement cannot take part in a new supersession")
	}
	return later, nil
}

func (s *server) supersessionRepository(ctx context.Context, q store.Queryer, result displaymodel.CheckResult) (string, error) {
	own, err := refs.IssueRepository(ctx, q, result.CheckIssueKey)
	if err != nil {
		return "", err
	}
	if result.CommitRepo == nil {
		if own == nil {
			return "", errorf(apicode.ResultSupersessionInput, "the measurement has no repository in which to verify the branch")
		}
		return *own, nil
	}
	repo := *result.CommitRepo
	if own == nil || strings.EqualFold(*own, repo) {
		return repo, nil
	}
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, q, result.CheckIssueKey, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return "", err
	}
	if parentReadThroughOwn(heads, *own, repo) {
		return *own, nil
	}
	return repo, nil
}

func (s *server) verifySupersessionBranch(ctx context.Context, repository, branch, commit string) error {
	ctx, cancel := s.clock().WithTimeout(ctx, githubapp.RequestTimeout)
	defer cancel()
	contains, err := s.exactResultCommitOnBranch(ctx, repository, branch, commit)
	switch {
	case errors.Is(err, githubapp.ErrNoBranch):
		return errorf(apicode.ResultSupersessionInput, "the annotation must name an existing branch of the measurement's repository")
	case err != nil:
		return errorf(apicode.GitHubUnreadable, "Dispatch could not verify the branch of the measurement's repository")
	case !contains:
		return errorf(apicode.ResultSupersessionInput, "the measurement's commit is not on the annotation branch")
	default:
		return nil
	}
}

func (s *server) exactResultCommitOnBranch(ctx context.Context, repository, branch, commit string) (bool, error) {
	owner, repo, err := refs.SplitGitHubRepo(repository)
	if err != nil {
		return false, err
	}
	client := s.deps.resultsGitHub()
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return false, err
	}
	head, err := client.Branch(ctx, token, owner, repo, branch)
	if err != nil {
		return false, err
	}
	if head == commit {
		return true, nil
	}
	return client.CommitOnBranch(ctx, token, owner, repo, head, commit)
}

func validateSupersessionBranches(earlier, later displaymodel.CheckResult, annotation displaymodel.CheckResultSupersession) error {
	attested := verifiedLegacyBranchAttestation(annotation)
	if annotation.LegacyBranchesAttested && earlier.RunBranch != "" && later.RunBranch != "" {
		return errorf(apicode.ResultSupersessionInput, "attest_legacy_branches requires a missing historical run branch")
	}
	for _, result := range []displaymodel.CheckResult{earlier, later} {
		if matchesSupersessionBranch(result, annotation.LaterContext.Branch, attested) {
			continue
		}
		if result.RunBranch != "" {
			return errorf(apicode.ResultSupersessionInput, "the annotation branch disagrees with a recorded run branch")
		}
		if !result.RecordedAt.IsZero() {
			return errorf(apicode.ResultSupersessionInput, "a newly recorded measurement must carry its own run branch")
		}
		return errorf(apicode.ResultSupersessionInput, "a signed-in person must use attest_legacy_branches to attest to a missing historical run branch")
	}
	return nil
}

func verifiedLegacyBranchAttestation(annotation displaymodel.CheckResultSupersession) bool {
	return annotation.LegacyBranchesAttested && annotation.Actor.Kind == "user" && annotation.Actor.Proven
}

func matchesSupersessionBranch(result displaymodel.CheckResult, branch string, attested bool) bool {
	if result.RunBranch != "" {
		return result.RunBranch == branch
	}
	return attested && result.RecordedAt.IsZero()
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

func independentSupersessionActor(reviewer model.Actor, later displaymodel.CheckResult) bool {
	recorder := later.Actor
	// Only a signed-in person can review an unverified result from before the insertion
	// clock was added. New measurements have that clock even when an older writer records them.
	if !recorder.Proven && (!later.RecordedAt.IsZero() || reviewer.Kind != "user") {
		return false
	}
	if actorIdentity(reviewer) == actorIdentity(recorder) ||
		sameSupersessionSession(reviewer, recorder) || sameSupersessionSession(recorder, reviewer) {
		return false
	}
	person := supersessionPerson(recorder)
	if person != "" && person == supersessionPerson(reviewer) {
		return false
	}
	if recorder.Service != nil && reviewer.Service != nil && *recorder.Service == *reviewer.Service {
		return false
	}
	return true
}

func sameSupersessionSession(subject, delegate model.Actor) bool {
	return subject.Kind == "session" && delegate.Act != nil && delegate.Act.SessionProven &&
		subject.ID == delegate.Act.Session
}

func supersessionPerson(actor model.Actor) string {
	if actor.Kind == "user" {
		return model.CanonicalLogin(actor.ID)
	}
	if actor.Owner != nil {
		return model.CanonicalLogin(*actor.Owner)
	}
	return ""
}

func invalidSupersessionPair() error {
	return errorf(apicode.ResultSupersessionInput, "supersedes must name a strictly earlier measurement of the same check words, subject, program, and commit in the same repository")
}

func readCheckResult(ctx context.Context, q queryer, id string) (displaymodel.CheckResult, error) {
	result, err := scanCheckResult(q.QueryRow(ctx, checkResultSelect+` where id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return displaymodel.CheckResult{}, errorf(apicode.ResultNotFound, "result not found")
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
