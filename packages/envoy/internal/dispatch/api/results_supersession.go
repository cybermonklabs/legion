package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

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
	Actor      *model.Actor `json:"actor"`
	Supersedes string       `json:"supersedes" required:"true"`
	Reason     string       `json:"reason" required:"true"`
}

func (s *server) putResultSupersessionV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	id := r.PathValue("id")
	if !s.requireResultV2(w, r, id) {
		return
	}
	input := v2Body[checkResultSupersessionInput](r)
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	earlier, err := uuid.Parse(input.Supersedes)
	reason := strings.TrimSpace(pmdoc.LineFeeds(input.Reason))
	if err != nil || reason == "" {
		writeError(w, r, apicode.ResultSupersessionInput, "supersedes must name an earlier result by id and reason must explain the new measurement")
		return
	}
	annotation := displaymodel.CheckResultSupersession{Supersedes: earlier.String(), Reason: reason, Actor: actor}
	callerProject, _ := s.callerProject(r)
	annotation, err = s.recordResultSupersession(r.Context(), id, annotation, callerProject, s.callerHoldsScope(r, model.ScopePerson))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, annotation)
}

func (s *server) recordResultSupersession(ctx context.Context, id string, annotation displaymodel.CheckResultSupersession, callerProject string, person bool) (displaymodel.CheckResultSupersession, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	defer tx.Rollback(ctx)

	result, err := readRetractedResult(ctx, tx, id)
	if err != nil {
		return displaymodel.CheckResultSupersession{}, err
	}
	if !person && (result.Session == "" || sessionOf(annotation.Actor) != result.Session) {
		return displaymodel.CheckResultSupersession{}, errorf(apicode.ResultSupersessionForbidden, "only a person or the session that recorded the later result can explain the supersession")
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
	if present := later.Supersession; present != nil {
		if present.Supersedes == annotation.Supersedes && present.Reason == annotation.Reason && actorIdentity(present.Actor) == actorIdentity(annotation.Actor) {
			return *present, nil
		}
		return displaymodel.CheckResultSupersession{}, errorf(apicode.ResultSupersessionConflict, "this result already has a supersession explanation")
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
	if !sameMeasurementSubject(earlier, later) || !earlier.CreatedAt.Before(later.CreatedAt) {
		return displaymodel.CheckResultSupersession{}, invalidSupersessionPair()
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
		insert into check_result_supersessions (later_result_id, earlier_result_id, reason, recorded_by)
		values ($1, $2, $3, $4) returning created_at`, id, earlier.ID, annotation.Reason, annotation.Actor).Scan(&annotation.CreatedAt); err != nil {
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
