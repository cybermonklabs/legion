package checks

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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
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

func (s *Server) retractCheckResult(w http.ResponseWriter, r *http.Request) {
	var input checkResultRetractionInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	reason := RetractionReason(input.Reason)
	if err := RetractionReasonRefusal(reason); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !core.RequireUUIDPath(w, r, "result", apicode.ResultIDInput) {
		return
	}
	retraction, ok := s.retractCheckResultAs(w, r, actor, r.PathValue("id"), reason, nil)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusCreated, retraction)
}

func (s *Server) retractCheckResultAs(
	w http.ResponseWriter, r *http.Request, actor model.Actor, resultID, reason string,
	unchanged func(model.CheckResultRetracted) bool,
) (model.CheckResultRetraction, bool) {
	person := s.CallerHoldsScope(r, model.ScopePerson)
	callerProject, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	if !s.RequireCallerReads(w, r, missingResultV1(resultID), core.ProjectPathResultForAPI) {
		return model.CheckResultRetraction{}, false
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	defer tx.Rollback(r.Context())

	result, err := ReadRetractedResult(r.Context(), tx, resultID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	if err := RefuseRetractionOfUncoveredCheck(r.Context(), tx, callerProject, result.CheckIssueKey); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	if err := store.LockOwner(r.Context(), tx, store.IssueOwner(result.CheckIssueKey)); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	if err := s.RefuseRetractionBy(r.Context(), tx, actor, person, result); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	repeats, err := RepeatsStandingRetraction(r.Context(), tx, resultID, unchanged)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	if repeats {
		return model.CheckResultRetraction{}, true
	}

	event, err := s.AppendEvent(r.Context(), tx, model.ResultRetracted.New(
		core.IssueOwner(result.CheckIssueKey).Event(actor), actor, model.CheckResultRetractedEventPayload{
			ResultID: resultID, Issue: result.IssueKey, CheckIssue: result.CheckIssueKey,
			CheckBlockID: result.CheckBlockID, CommitSHA: result.CommitSHA, Reason: reason,
		}))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	seq := int64(event.Seq)
	retraction := model.CheckResultRetraction{
		ResultID: resultID, Reason: reason, Session: core.SessionOf(actor), Actor: actor, EventSeq: &seq,
	}
	if err := insertCheckResultRetraction(r.Context(), tx, &retraction); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	// The event moves the revision of the issue that holds the check; the issue the result is for may
	// be another, whose refused close reads the result too.
	if err := store.RunWrite(r.Context(), tx, store.OweCloseInputs(r.Context(), store.CloseInputs{Input: model.CloseInputCheckResult,
		Issues: []string{result.IssueKey, result.CheckIssueKey}})); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	s.Publish(r.Context(), event)
	return retraction, true
}

func RetractionReasonRefusal(reason string) error {
	if reason == "" {
		return core.Errorf(apicode.RetractionInput,
			"reason says why the result is wrong, and the retraction keeps it for every later reader")
	}
	return nil
}

func RepeatsStandingRetraction(
	ctx context.Context, q core.Queryer, resultID string, unchanged func(model.CheckResultRetracted) bool,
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
	return false, core.Errorf(apicode.ResultRetracted,
		"result %s was retracted already. Read the retraction that stands, and record a new result for the check.", resultID)
}

func RetractionReason(raw string) string {
	return strings.TrimSpace(pmdoc.LineFeeds(raw))
}

func RetractionUnchangedBy(body RetractResultStateInput, actor model.Actor) func(model.CheckResultRetracted) bool {
	return func(standing model.CheckResultRetracted) bool {
		present := body
		present.Reason = pmdoc.LineFeeds(standing.Reason)
		return apiform.ChangesNothing(body, present, apiform.SetBy(apiform.IdentityOf(standing.Actor)), apiform.IdentityOf(actor))
	}
}

// refuseRetractionBy refuses every caller but the three a retraction belongs to:
func (s *Server) RefuseRetractionBy(
	ctx context.Context, q core.Queryer, actor model.Actor, person bool, result retractedResult,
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
	return core.Errorf(apicode.RetractionForbidden,
		"three callers retract this result: the session that recorded it, the session holding the Dispatch claim of %s, and a person. Take that claim, or send the request with a personal token.",
		result.IssueKey)
}

func claimingSession(ctx context.Context, q core.Queryer, key string) (string, error) {
	var holder string
	if err := q.QueryRow(ctx, `
		select coalesce(case when claimed_by ->> 'kind' = 'session' then claimed_by ->> 'id' end, '')
		from issues where key = $1
	`, key).Scan(&holder); err != nil {
		return "", fmt.Errorf("read the claim of %s: %w", key, err)
	}
	return holder, nil
}

// (refuseRetractionOfUncoveredCheck). This read takes no row lock, so it leaves the transaction
func ReadRetractedResult(ctx context.Context, q core.Queryer, id string) (retractedResult, error) {
	var result retractedResult
	err := q.QueryRow(ctx, `
		select issue_key, check_issue_key, check_block_id, commit_sha, session
		from check_results where id = $1
	`, id).Scan(&result.IssueKey, &result.CheckIssueKey, &result.CheckBlockID,
		&result.CommitSHA, &result.Session)
	if errors.Is(err, pgx.ErrNoRows) {
		return retractedResult{}, missingResultV1(id)
	}
	if err != nil {
		return retractedResult{}, fmt.Errorf("read result %s: %w", id, err)
	}
	return result, nil
}

func missingResultV1(string) error {
	return core.Errorf(apicode.ResultNotFound, "result not found")
}

// refuseRetractionOfUncoveredCheck asks again, in the transaction that appends a retraction to
// does not name already (withinProjectScope, projectOfRetractedCheck), so this one refuses it
func RefuseRetractionOfUncoveredCheck(ctx context.Context, q core.Queryer, caller core.ProjectTie, checkIssue string) error {
	if !caller.Tied() {
		return nil
	}
	project, private, err := core.CheckIssueProject(ctx, q, caller, checkIssue)
	if err != nil {
		return err
	}
	if !access.CredentialCovers(core.ListedCredential(ctx, caller), project, private) {
		return core.OutsideProjectScopeError(caller)
	}
	return nil
}

// (scanProjectKey). withinProjectScope asks it of the retraction route beside the result's own
func ProjectOfRetractedCheck(ctx context.Context, q core.Queryer, path core.PathValues) (string, bool, error) {
	id, ok := access.CanonicalID(path.PathValue("id"))
	if !ok {
		return "", false, nil
	}
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select i.project_key, p.visibility = 'private'
		from check_results c
		join issues i on i.key = c.check_issue_key
		join projects p on p.key = i.project_key
		where c.id = $1
	`, id))
}

func resultIsRetracted(ctx context.Context, q core.Queryer, id string) (bool, error) {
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

func standingRetraction(ctx context.Context, q core.Queryer, id string) (model.CheckResultRetracted, error) {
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

func insertCheckResultRetraction(ctx context.Context, tx pgx.Tx, retraction *model.CheckResultRetraction) error {
	actorJSON, err := core.EncodeJSON(retraction.Actor)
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
