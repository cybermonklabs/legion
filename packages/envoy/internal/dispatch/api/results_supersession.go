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

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type checkResultSupersessionInput struct {
	Actor          *model.Actor                         `json:"actor"`
	Supersedes     string                               `json:"supersedes" required:"true"`
	Reason         string                               `json:"reason" required:"true"`
	EarlierContext displaymodel.CheckMeasurementContext `json:"earlier_context" required:"true"`
	LaterContext   displaymodel.CheckMeasurementContext `json:"later_context" required:"true"`
}

func (s *server) putResultSupersessionV2(w http.ResponseWriter, r *http.Request) {
	caller, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	id := r.PathValue("id")
	if !s.requireResultV2(w, r, id) {
		return
	}
	if !human && (!credentialProvesSession(caller) || !caller.Proven) {
		writeError(w, r, apicode.ResultSupersessionForbidden, "a signed-in person or a credential that proves its session must record the explanation")
		return
	}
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
	if earlierContext.Branch == "" || laterContext.Branch != earlierContext.Branch ||
		earlierContext.Environment == "" || laterContext.Environment == "" {
		writeError(w, r, apicode.ResultSupersessionInput, "both measurements must name the same branch and describe their respective environments")
		return
	}
	annotation := displaymodel.CheckResultSupersession{
		Supersedes: earlier.String(), Reason: reason, Actor: actor,
		EarlierContext: earlierContext, LaterContext: laterContext,
	}
	callerProject, _ := s.callerProject(r)
	annotation, err = s.recordResultSupersession(r.Context(), id, annotation, callerProject)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, annotation)
}

func (s *server) recordResultSupersession(ctx context.Context, id string, annotation displaymodel.CheckResultSupersession, callerProject string) (displaymodel.CheckResultSupersession, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	defer tx.Rollback(ctx)

	result, err := readRetractedResult(ctx, tx, id)
	if err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	if err := refuseRetractionOfUncoveredCheck(ctx, tx, callerProject, result.CheckIssueKey); err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	// Retractions take this same owner lock. Both measurements must be live when the explanation is recorded.
	if err := store.LockOwner(ctx, tx, store.IssueOwner(result.CheckIssueKey)); err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	later, err := readCheckResult(ctx, tx, id)
	if err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	if !later.RecordedAt.IsZero() && !later.Actor.Proven {
		return displaymodel.CheckResultSupersession{}, errorf(apicode.ResultSupersessionForbidden, "the later measurement must have been recorded by a verified author")
	}
	if !independentSupersessionActor(annotation.Actor, later) {
		return displaymodel.CheckResultSupersession{}, errorf(apicode.ResultSupersessionForbidden, "the explanation needs an independent reviewer of the later result")
	}
	earlier, err := scanCheckResult(tx.QueryRow(ctx, checkResultSelect+`
		where id = $1 and check_artifact_id = $2 and check_block_id = $3`,
		annotation.Supersedes, later.CheckArtifactID, later.CheckBlockID))
	if errors.Is(err, pgx.ErrNoRows) {
		return displaymodel.CheckResultSupersession{}, invalidSupersessionPair()
	}
	if err != nil {
		return displaymodel.CheckResultSupersession{}, fmt.Errorf("read the earlier check result: %w", err)
	}
	if callerProject != "" {
		project, private, err := issueProject(ctx, tx, earlier.IssueKey)
		if err != nil {
			return displaymodel.CheckResultSupersession{}, err
		}
		if project == "" || !access.CredentialCovers(listedCredential(ctx, callerProject), project, private) {
			return displaymodel.CheckResultSupersession{}, outsideProjectScopeError(callerProject)
		}
	}
	if !sameMeasurementSubject(earlier, later) || !earlier.OrderTime().Before(later.OrderTime()) {
		return displaymodel.CheckResultSupersession{}, invalidSupersessionPair()
	}
	if earlier.RunBranch != annotation.EarlierContext.Branch || later.RunBranch != annotation.LaterContext.Branch {
		return displaymodel.CheckResultSupersession{}, errorf(apicode.ResultSupersessionInput, "both measurements must carry the same recorded run branch as the annotation")
	}
	if present := later.Supersession; present != nil {
		if present.Supersedes == annotation.Supersedes && present.Reason == annotation.Reason &&
			present.EarlierContext == annotation.EarlierContext && present.LaterContext == annotation.LaterContext &&
			actorIdentity(present.Actor) == actorIdentity(annotation.Actor) {
			return *present, nil
		}
		return displaymodel.CheckResultSupersession{}, errorf(apicode.ResultSupersessionConflict, "this result already has a supersession explanation")
	}
	var retracted bool
	err = tx.QueryRow(ctx, `select exists (select 1 from check_result_retractions where result_id in ($1, $2))`, id, earlier.ID).Scan(&retracted)
	if err != nil {
		return displaymodel.CheckResultSupersession{}, fmt.Errorf("read the retractions for supersession: %w", err)
	}
	if retracted {
		return displaymodel.CheckResultSupersession{}, errorf(apicode.ResultRetracted, "a retracted measurement cannot take part in a new supersession")
	}
	if err := tx.QueryRow(ctx, `
		insert into check_result_supersessions (later_result_id, earlier_result_id, reason, earlier_context, later_context, recorded_by)
		values ($1, $2, $3, $4, $5, $6) returning created_at`,
		id, earlier.ID, annotation.Reason, annotation.EarlierContext, annotation.LaterContext, annotation.Actor).Scan(&annotation.CreatedAt); err != nil {
		return displaymodel.CheckResultSupersession{}, fmt.Errorf("record a check result supersession: %w", err)
	}
	event, err := s.appendEvent(ctx, tx, issueOwner(later.CheckIssueKey).event("result.superseded", annotation.Actor, map[string]string{
		"result_id": later.ID, "supersedes": earlier.ID, "check_block_id": later.CheckBlockID, "commit_sha": later.CommitSHA,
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
