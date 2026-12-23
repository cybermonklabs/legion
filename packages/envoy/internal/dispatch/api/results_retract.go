package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type checkResultRetractionInput struct {
	Actor  *model.Actor `json:"actor"`
	Reason string       `json:"reason" required:"true"`
}

type retractedResult struct {
	IssueKey      string
	CheckIssueKey string
	CheckBlockID  string
	CommitSHA     string
	Session       string
}

func (s *server) retractCheckResult(w http.ResponseWriter, r *http.Request) {
	var input checkResultRetractionInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	reason := strings.TrimSpace(pmdoc.LineFeeds(input.Reason))
	if err := retractionReasonRefusal(reason); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !requireUUIDPath(w, r, "result", apicode.ResultIDInput) {
		return
	}
	retraction, ok := s.retractCheckResultAs(w, r, actor, r.PathValue("id"), reason, nil)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusCreated, retraction)
}

func (s *server) retractCheckResultAs(
	w http.ResponseWriter, r *http.Request, actor model.Actor, resultID, reason string,
	unchanged func(model.CheckResultRetracted) bool,
) (model.CheckResultRetraction, bool) {
	person := s.callerHoldsScope(r, model.ScopePerson)
	// (withinProjectScope, projectOfRetractedCheck), so a check of a private project that the
	// takes the owner lock of the check's issue (refuseRetractionOfUncoveredCheck).
	callerProject, _ := s.callerProject(r)
	// A result the caller may not read is a missing one to it, answered as readRetractedResult
	// answers that (requireReadResultV2 says why the check's project decides).
	if !s.requireCallerReads(w, r, retractedResultMissing(), projectPathResult) {
		return model.CheckResultRetraction{}, false
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	defer tx.Rollback(r.Context())

	result, err := readRetractedResult(r.Context(), tx, resultID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	if err := refuseRetractionOfUncoveredCheck(r.Context(), tx, callerProject, result.CheckIssueKey); err != nil {
		s.writeHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	if err := store.LockOwner(r.Context(), tx, store.IssueOwner(result.CheckIssueKey)); err != nil {
		s.writeHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	if err := s.refuseRetractionBy(r.Context(), tx, actor, person, result); err != nil {
		s.writeHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	unchangedHolds, err := resultRetractionRefusal(r.Context(), tx, resultID, unchanged)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	if unchangedHolds {
		return model.CheckResultRetraction{}, true
	}

	event, err := s.appendEvent(r.Context(), tx, issueOwner(result.CheckIssueKey).event(
		"result.retracted", actor, model.CheckResultRetractedEventPayload{
			ResultID: resultID, Issue: result.IssueKey, CheckIssue: result.CheckIssueKey,
			CheckBlockID: result.CheckBlockID, CommitSHA: result.CommitSHA, Reason: reason,
		}))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	seq := int64(event.Seq)
	retraction := model.CheckResultRetraction{
		ResultID: resultID, Reason: reason, Session: sessionOf(actor), Actor: actor, EventSeq: &seq,
	}
	if err := insertCheckResultRetraction(r.Context(), tx, &retraction); err != nil {
		s.writeHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	s.publish(r.Context(), event)
	return retraction, true
}

// retractionReasonRefusal refuses a retraction's reason, read with line feeds alone and trimmed,
// that says nothing: 400 RETRACTION_INPUT.
func retractionReasonRefusal(reason string) error {
	if reason == "" {
		return errorf(apicode.RetractionInput,
			"reason says why the result is wrong, and the retraction keeps it for every later reader")
	}
	return nil
}

// resultRetractionRefusal is the rule of a second retraction of resultID, read on q: false and nil
// where no retraction of it stands; where one stands, true where unchanged, when it is not nil,
// answers true for it, the no-op that writes nothing, and 409 RESULT_RETRACTED otherwise.
func resultRetractionRefusal(
	ctx context.Context, q queryer, resultID string, unchanged func(model.CheckResultRetracted) bool,
) (bool, error) {
	retracted, err := resultIsRetracted(ctx, q, resultID)
	if err != nil || !retracted {
		return false, err
	}
	if unchanged != nil {
		standing, err := standingRetraction(ctx, q, resultID)
		if err != nil {
			return false, err
		}
		if unchanged(standing) {
			return true, nil
		}
	}
	return false, errorf(apicode.ResultRetracted,
		"result %s was retracted already. Read the retraction that stands, and record a new result for the check.", resultID)
}

// retractionChangesNothing is PUT /api/v2/results/{id}/state's no-op (putChangesNothing): body,
// its reason already read with line feeds alone and trimmed, is the retraction that stands, sent
// again by actor, the caller that wrote it.
func retractionChangesNothing(body retractResultStateInput, actor model.Actor, standing model.CheckResultRetracted) bool {
	// The standing reason is compared with line feeds alone too, as every reader of it reads it,
	// so a reason an earlier write stored with its carriage returns is still the reason sent again.
	present := body
	present.Reason = pmdoc.LineFeeds(standing.Reason)
	return putChangesNothing(body, present, setBy(actorIdentity(standing.Actor)), actorIdentity(actor))
}

// refuseRetractionBy refuses every caller but the three a retraction belongs to:
func (s *server) refuseRetractionBy(
	ctx context.Context, q queryer, actor model.Actor, person bool, result retractedResult,
) error {
	session := ""
	if actor.Kind == "session" {
		session = actor.ID
	}
	if session != "" && session == result.Session {
		return nil
	}
	if person {
		return nil
	}
	holder, err := claimingSession(ctx, q, result.IssueKey)
	if err != nil {
		return err
	}
	if session != "" && session == holder {
		return nil
	}
	return errorf(apicode.RetractionForbidden,
		"three callers retract this result: the session that recorded it, the session holding the Dispatch claim of %s, and a person. Take that claim, or send the request with a personal token.",
		result.IssueKey)
}

func claimingSession(ctx context.Context, q queryer, key string) (string, error) {
	var holder string
	if err := q.QueryRow(ctx, `
		select coalesce(case when claimed_by ->> 'kind' = 'session' then claimed_by ->> 'id' end, '')
		from issues where key = $1
	`, key).Scan(&holder); err != nil {
		return "", fmt.Errorf("read the claim of %s: %w", key, err)
	}
	return holder, nil
}

func readRetractedResult(ctx context.Context, q queryer, id string) (retractedResult, error) {
	var result retractedResult
	err := q.QueryRow(ctx, `
		select issue_key, check_issue_key, check_block_id, commit_sha, session
		from check_results where id = $1
	`, id).Scan(&result.IssueKey, &result.CheckIssueKey, &result.CheckBlockID,
		&result.CommitSHA, &result.Session)
	if errors.Is(err, pgx.ErrNoRows) {
		return retractedResult{}, retractedResultMissing()
	}
	if err != nil {
		return retractedResult{}, fmt.Errorf("read result %s: %w", id, err)
	}
	return result, nil
}

// retractedResultMissing is a retraction's refusal of a result no row holds (readRetractedResult).
func retractedResultMissing() error {
	return errorf(apicode.ResultNotFound, "result not found")
}

// refuseRetractionOfUncoveredCheck asks again, in the transaction that appends a retraction to
// does not name already (withinProjectScope, projectOfRetractedCheck), so this one refuses it
func refuseRetractionOfUncoveredCheck(ctx context.Context, q queryer, caller, checkIssue string) error {
	if caller == "" {
		return nil
	}
	project, private, err := checkIssueProject(ctx, q, caller, checkIssue)
	if err != nil {
		return err
	}
	if !access.CredentialCovers(listedCredential(ctx, caller), project, private) {
		return outsideProjectScopeError(caller)
	}
	return nil
}

func projectOfRetractedCheck(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	id, ok := postgresUUID(path.PathValue("id"))
	if !ok {
		return "", false, nil
	}
	return scanProjectKey(q.QueryRow(ctx, `
		select i.project_key, p.visibility = 'private'
		from check_results c
		join issues i on i.key = c.check_issue_key
		join projects p on p.key = i.project_key
		where c.id = $1
	`, id))
}

func resultIsRetracted(ctx context.Context, q queryer, id string) (bool, error) {
	var retracted bool
	err := q.QueryRow(ctx, `select true from check_result_retractions where result_id = $1`, id).Scan(&retracted)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the retraction of result %s: %w", id, err)
	}
	return true, nil
}

func standingRetraction(ctx context.Context, q queryer, id string) (model.CheckResultRetracted, error) {
	var retraction model.CheckResultRetracted
	var actorJSON []byte
	if err := q.QueryRow(ctx, `
		select reason, actor, created_at from check_result_retractions where result_id = $1
	`, id).Scan(&retraction.Reason, &actorJSON, &retraction.CreatedAt); err != nil {
		return model.CheckResultRetracted{}, fmt.Errorf("read the retraction of result %s: %w", id, err)
	}
	if err := json.Unmarshal(actorJSON, &retraction.Actor); err != nil {
		return model.CheckResultRetracted{}, fmt.Errorf("decode the actor of the retraction of result %s: %w", id, err)
	}
	return retraction, nil
}

func loadCheckResultRetractions(
	ctx context.Context, q queryer, artifactID string,
) (map[string]model.CheckResultRetracted, error) {
	rows, err := q.Query(ctx, `
		select retraction.result_id, retraction.reason, retraction.actor, retraction.created_at
		from check_result_retractions retraction
		join check_results result on result.id = retraction.result_id
		where result.check_artifact_id = $1::uuid
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the retractions of document %s: %w", artifactID, err)
	}
	defer rows.Close()
	retractions := map[string]model.CheckResultRetracted{}
	for rows.Next() {
		var id string
		var retraction model.CheckResultRetracted
		var actorJSON []byte
		if err := rows.Scan(&id, &retraction.Reason, &actorJSON, &retraction.CreatedAt); err != nil {
			return nil, fmt.Errorf("read the retractions of document %s: %w", artifactID, err)
		}
		if err := json.Unmarshal(actorJSON, &retraction.Actor); err != nil {
			return nil, fmt.Errorf("decode a retraction's actor: %w", err)
		}
		retractions[id] = retraction
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the retractions of document %s: %w", artifactID, err)
	}
	return retractions, nil
}

func insertCheckResultRetraction(ctx context.Context, tx pgx.Tx, retraction *model.CheckResultRetraction) error {
	actorJSON, err := encodeJSON(retraction.Actor)
	if err != nil {
		return err
	}
	return tx.QueryRow(ctx, `
		insert into check_result_retractions (result_id, reason, session, actor, event_seq)
		values ($1, $2, $3, $4, $5)
		returning created_at
	`, retraction.ResultID, retraction.Reason, retraction.Session, actorJSON, retraction.EventSeq,
	).Scan(&retraction.CreatedAt)
}
