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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
	routing.WriteJSON(w, http.StatusCreated, retraction)
}

func (s *Server) retractCheckResultAs(
	w http.ResponseWriter, r *http.Request, actor model.Actor, resultID, reason string,
	unchanged func(model.CheckResultRetracted) bool,
) (model.CheckResultRetraction, bool) {
	callerProject, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	if !s.RequireCallerReads(w, r, missingResultV1(resultID), routing.ProjectPathResult) {
		return model.CheckResultRetraction{}, false
	}
	retraction, err := s.RetractResult(r.Context(), Retraction{
		ResultID: resultID, Reason: reason, Actor: actor, Person: s.CallerHoldsScope(r, model.ScopePerson),
		CallerProject: callerProject, Unchanged: unchanged,
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return retraction, err == nil
}

// Retraction is a request to retract one result. Person says that the caller's credential carries a person, and
// CallerProject is the project that it is held to. Unchanged, where it is given, says whether the request asks for the
// retraction that stands already, which is then answered and not recorded again.
type Retraction struct {
	ResultID      string
	Reason        string
	Actor         model.Actor
	Person        bool
	CallerProject core.ProjectTie
	Unchanged     func(standing model.CheckResultRetracted) bool
}

// RetractResult records asked, for a caller who reads the result.
func (s *Server) RetractResult(ctx context.Context, asked Retraction) (model.CheckResultRetraction, error) {
	var result retractedResult
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if result, err = ReadRetractedResult(ctx, tx, asked.ResultID); err != nil {
			return err
		}
		if err := RefuseRetractionOfUncoveredCheck(ctx, tx, asked.CallerProject, result.CheckIssueKey); err != nil {
			return err
		}
		return store.LockOwner(ctx, tx, store.IssueOwner(result.CheckIssueKey))
	})
	if err != nil {
		return model.CheckResultRetraction{}, err
	}
	defer tx.Rollback(ctx)
	if err := s.RefuseRetractionBy(ctx, tx, asked.Actor, asked.Person, result); err != nil {
		return model.CheckResultRetraction{}, err
	}
	if repeats, err := RepeatsStandingRetraction(ctx, tx, asked.ResultID, asked.Unchanged); err != nil || repeats {
		return model.CheckResultRetraction{}, err
	}

	event, err := s.AppendEvent(ctx, tx, model.ResultRetracted.New(
		core.IssueOwner(result.CheckIssueKey).Event(asked.Actor), asked.Actor, model.CheckResultRetractedEventPayload{
			ResultID: asked.ResultID, Issue: result.IssueKey, CheckIssue: result.CheckIssueKey,
			CheckBlockID: result.CheckBlockID, CommitSHA: result.CommitSHA, Reason: asked.Reason,
		}))
	if err != nil {
		return model.CheckResultRetraction{}, err
	}
	seq := int64(event.Seq)
	retraction := model.CheckResultRetraction{
		ResultID: asked.ResultID, Reason: asked.Reason, Session: core.SessionOf(asked.Actor), Actor: asked.Actor, EventSeq: &seq,
	}
	if err := insertCheckResultRetraction(ctx, tx, &retraction); err != nil {
		return model.CheckResultRetraction{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.CheckResultRetraction{}, err
	}
	s.Publish(ctx, event)
	return retraction, nil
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
