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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// results_retract.go retracts one recorded result, a role's or a CI job's. A retraction is a
// record of its own (check_result_retractions for a role's result, ci_check_result_retractions
// for a CI job's): it names the result, carries the reason and the actor, and updates and
// deletes nothing, so a reader sees the result and its retraction together. A retracted result
// is no evidence, and the record says who said so and why.
//
// It is taken on a closed issue, and for a check of any `when`, which is what the record route
// refuses (ISSUE_CLOSED in results.go). A closed issue's results are the production record,
// and a false one there is exactly the one that must be correctable.

// checkResultRetractionInput is the body POST /api/v1/results/{id}/retract takes.
type checkResultRetractionInput struct {
	Actor  *model.Actor `json:"actor"`
	Reason string       `json:"reason" required:"true"`
}

// retractedResult is what the write reads about the result it is asked to retract: the issue
// the result was recorded on, whose claim is one of the three credentials that may retract it,
// the check's issue, which the event is appended on and whose owner lock the route takes before
// it reads who may retract the result and whether a retraction stands, the session that recorded
// it, and the table a retraction of it is a row of.
type retractedResult struct {
	IssueKey      string
	CheckIssueKey string
	CheckBlockID  string
	CommitSHA     string
	Session       string
	Table         resultTable
}

// resultTable is one table of recorded results (results_rows.go) with the table that holds their
// retractions, whose key is a foreign key into it, and the statement that inserts one of those
// retractions.
type resultTable struct {
	results          string
	retractions      string
	insertRetraction string
}

// The insert of one retraction, of a role's result and of a CI job's, each naming its table in
// its own text, so a reader of this module's SQL reads which table it writes: the owner-lock
// census (item_writer_census_test.go) refuses a write whose table only a runtime value names.
const (
	retractionInsertValues = ` (result_id, reason, session, actor, event_seq)
		values ($1, $2, $3, $4, $5)
		returning created_at`
	insertRoleResultRetraction  = `insert into check_result_retractions` + retractionInsertValues
	insertCIJobResultRetraction = `insert into ci_check_result_retractions` + retractionInsertValues
)

// resultTables is each table a result's id may name a row of: a role's results, then a CI job's.
var resultTables = [...]resultTable{
	{results: "check_results", retractions: "check_result_retractions", insertRetraction: insertRoleResultRetraction},
	{results: "ci_check_results", retractions: "ci_check_result_retractions", insertRetraction: insertCIJobResultRetraction},
}

// POST /api/v1/results/{id}/retract  (the recording session, the claimant, or a person)
//
// Records that one stored result is wrong, with the reason: a role's result, or a CI job's, by
// the same three callers. Nothing about the result changes: the retraction is a row of its own,
// and both records stay readable. The answer is the retraction.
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
	reason := strings.TrimSpace(input.Reason)
	if reason == "" {
		writeError(w, r, apicode.RetractionInput,
			"reason says why the result is wrong, and the retraction keeps it for every later reader")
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

// retractCheckResultAs is the retraction both versions write of result resultID for actor, with
// reason, a reason it holds to be no blank text already, and answers it; it writes a refusal itself
// and answers false. unchanged, where it is not nil, is the no-op rule of PUT
// /api/v2/results/{id}/state (dispatch://INFRA-4071/spec R8): a result retracted already, by a
// retraction it answers true for, is answered as it stands with nothing written - the zero
// retraction and true - where every other second retraction is 409 RESULT_RETRACTED. The rule is
// applied once the caller is held to the three who may retract the result, so it answers nobody
// else a retraction.
func (s *server) retractCheckResultAs(
	w http.ResponseWriter, r *http.Request, actor model.Actor, resultID, reason string,
	unchanged func(model.CheckResultRetracted) bool,
) (model.CheckResultRetraction, bool) {
	// Asked before the transaction opens, because a cookie caller's credential is read through
	// the pool (identity), and a caller that already holds a connection of the pool is refused
	// a second one (store/pool.go): inside the transaction every person would read as holding
	// no scope, which is the refusal this route must not make.
	person := s.callerHoldsScope(r, model.ScopePerson)
	// The one project the credential names, empty for a credential that names none, read before
	// the transaction opens, as the person scope above is. The check's issue, which the retraction
	// is appended to, can be of another project than the result's own, reached through a parent of
	// another project. The pre-handler check asked about both before any other layer ran
	// (withinProjectScope, projectOfRetractedCheck), so a check of a private project that the
	// credential does not name got the answer of a result that does not exist, whatever the
	// request holds. The transaction asks again below, once it has read the result and before it
	// takes the owner lock of the check's issue (refuseRetractionOfUncoveredCheck).
	callerProject, _ := s.callerProject(r)
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	defer tx.Rollback(r.Context())

	// The read phase holds no transaction id (INFRA-636). The result's row is read plainly, for
	// the owner it names: nothing ever updates a row of either table of results, and their one
	// writer, the record route, inserts a row of each under that same owner's lock (results.go,
	// lockIssueOwners), so the row read here holds still. The owner's lock comes after the check
	// of the owner's project below, and it is the lock the event's append would otherwise be the
	// first to take (store.LockOwner, events' lockEventOwner): advisory, so this route waits for
	// it holding no transaction id, where a `select ... for update` of the result taken first
	// would have held one across the wait and across every read below it.
	//
	// Who may retract the result, and whether a retraction of it stands already, are read in the
	// statements after that lock, each taking a fresh snapshot: a second retraction of this
	// result, whose only writer is this route under this lock, reads the first one as soon as
	// that one commits.
	result, err := readRetractedResult(r.Context(), tx, resultID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	// The check of the check's issue's project again, in the transaction that appends the
	// retraction to that issue, before it takes that issue's owner lock.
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
	retracted, err := resultIsRetracted(r.Context(), tx, result.Table.retractions, resultID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.CheckResultRetraction{}, false
	}
	if retracted {
		if unchanged != nil {
			standing, err := standingRetraction(r.Context(), tx, resultID)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return model.CheckResultRetraction{}, false
			}
			if unchanged(standing) {
				return model.CheckResultRetraction{}, true
			}
		}
		writeError(w, r, apicode.ResultRetracted, fmt.Sprintf(
			"result %s was retracted already. Read the retraction that stands, and record a new result for the check.",
			resultID))
		return model.CheckResultRetraction{}, false
	}

	// The write phase: the event and the retraction's row, back to back, and the COMMIT behind
	// them. The event is appended inside the transaction and published after the commit, as the
	// record route appends result.recorded (results.go): the Verification tab refetches on it,
	// and a reader woken before the row committed would read the result as evidence still.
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
	if err := insertCheckResultRetraction(r.Context(), tx, result.Table, &retraction); err != nil {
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

// refuseRetractionBy refuses every caller but the three a retraction belongs to, for a role's
// result and a CI job's alike:
//
//   - the session that recorded the result, which the row's session names (a CI job's is its
//     run's own, whose results token reaches no route but recording: RESULTS_ONLY_TOKEN);
//   - a session holding the Dispatch claim of the issue the result was recorded on, which is
//     issue_key and not check_issue_key: the recording issue is the one whose session wrote the
//     result, and its claimant answers for what that session recorded;
//   - a caller whose credential carries a person, which is a personal token or a signed-in
//     person's own session. That is the model.ScopePerson credential `dispatch whoami` prints
//     an owner for, and the deployment's shared token holds no scope at all.
//
// person is whether the request's own credential holds model.ScopePerson, which the handler
// read before it opened its transaction. It is read off the credential (callerHoldsScope) and
// not off actor: actorFrom drops the credential from the actor a handler records, and
// s.actingPerson writes a refusal of its own, which would answer a session this route admits.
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

// claimingSession is the session that holds one issue's Dispatch claim, and "" where no session
// holds it: an unclaimed issue, and one a person holds, which is no session to compare a caller
// with.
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

// readRetractedResult reads the result a retraction names, a role's or a CI job's
// (resultTables), before the route takes the owner's lock: the result names that owner
// (check_issue_key). The route's one other read before that lock is the check of the owner's
// project for a credential that names one (refuseRetractionOfUncoveredCheck). This read takes no
// row lock, so it leaves the transaction without a transaction id for the wait on that lock. A
// row lock here would serialise nothing the owner's lock does not: a row of either table is
// written once, by the record route under the check issue's owner lock, and two retractions of
// one result are taken one after the other because both hold that lock while they read and write
// (retractCheckResult). An id that neither table holds is 404 RESULT_NOT_FOUND.
func readRetractedResult(ctx context.Context, tx pgx.Tx, id string) (retractedResult, error) {
	for _, table := range resultTables {
		result := retractedResult{Table: table}
		err := tx.QueryRow(ctx, `
			select issue_key, check_issue_key, check_block_id, commit_sha, session
			from `+table.results+` where id = $1
		`, id).Scan(&result.IssueKey, &result.CheckIssueKey, &result.CheckBlockID,
			&result.CommitSHA, &result.Session)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return retractedResult{}, fmt.Errorf("read result %s: %w", id, err)
		}
		return result, nil
	}
	return retractedResult{}, errorf(apicode.ResultNotFound, "result not found")
}

// refuseRetractionOfUncoveredCheck asks again, in the transaction that appends a retraction to
// the result's check's issue, checkIssue, whether the request's credential covers that issue's
// project, with the visibility of that project read in the same statement (checkIssueProject).
// caller is the one project the credential names, empty for a credential that names none, which
// is refused nothing here. retractCheckResult asks it before it takes the owner lock of
// checkIssue. The pre-handler check refused a check of a private project that the credential
// does not name already (withinProjectScope, projectOfRetractedCheck), so this one refuses it
// only where its project became private between the two reads, with the same answer: the answer
// of a result that does not exist (outsideProjectScopeError).
func refuseRetractionOfUncoveredCheck(ctx context.Context, q queryer, caller, checkIssue string) error {
	if caller == "" {
		return nil
	}
	project, private, err := checkIssueProject(ctx, q, caller, checkIssue)
	if err != nil {
		return err
	}
	if !access.CredentialCovers(access.Credential{Listed: []string{caller}}, project, private) {
		return outsideProjectScopeError(caller)
	}
	return nil
}

// projectOfRetractedCheck reads, in one statement, the project of the check's issue of the result
// the path names, a role's or a CI job's, and whether that project is private: the project of the
// issue that a retraction of the result is appended to. An empty project with no error means no
// result of either table has that id (scanProjectKey). withinProjectScope asks it of the
// retraction route beside the result's own issue (secondProjectResolverFor).
func projectOfRetractedCheck(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select i.project_key, p.visibility = 'private'
		from (select id, check_issue_key from check_results union all select id, check_issue_key from ci_check_results) c
		join issues i on i.key = c.check_issue_key
		join projects p on p.key = i.project_key
		where c.id = $1
	`, r.PathValue("id")))
}

// resultIsRetracted answers whether a retraction of this result stands already in retractions,
// the table of its retractions (resultTables).
func resultIsRetracted(ctx context.Context, q queryer, retractions, id string) (bool, error) {
	var retracted bool
	err := q.QueryRow(ctx, `select true from `+retractions+` where result_id = $1`, id).Scan(&retracted)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the retraction of result %s: %w", id, err)
	}
	return true, nil
}

// standingRetraction is the retraction that stands against one result, as the results read
// carries it on the result (loadCheckResultRetractions): its reason, its actor and when it was
// written. A result no retraction stands against is pgx.ErrNoRows.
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

// loadCheckResultRetractions is the retraction standing against each result of one
// Verification document's checks, a role's or a CI job's, by result id. One query serves the
// whole document, as loadCheckResults does for the results themselves: a document holding
// twenty checks is one round trip, and a retraction is read once per read of the results rather
// than once per result.
//
// A reader of the results sees a retracted result with the reason it is wrong and the actor
// who said so, and counts it as no evidence: no pass of a retracted result stands
// (results_comparison.go, passStandsOf).
func loadCheckResultRetractions(
	ctx context.Context, q queryer, artifactID string,
) (map[string]model.CheckResultRetracted, error) {
	rows, err := q.Query(ctx, `
		select retraction.result_id, retraction.reason, retraction.actor, retraction.created_at
		from check_result_retractions retraction
		join check_results result on result.id = retraction.result_id
		where result.check_artifact_id = $1::uuid
		union all
		select retraction.result_id, retraction.reason, retraction.actor, retraction.created_at
		from ci_check_result_retractions retraction
		join ci_check_results result on result.id = retraction.result_id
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

// insertCheckResultRetraction writes the retraction's row into the retractions of table, the
// result's table (resultTables), and fills in the created_at the row takes, which the route
// answers with: the pointer is the caller's own value, not a copy of it.
func insertCheckResultRetraction(ctx context.Context, tx pgx.Tx, table resultTable, retraction *model.CheckResultRetraction) error {
	actorJSON, err := encodeJSON(retraction.Actor)
	if err != nil {
		return err
	}
	return tx.QueryRow(ctx, table.insertRetraction,
		retraction.ResultID, retraction.Reason, retraction.Session, actorJSON, retraction.EventSeq,
	).Scan(&retraction.CreatedAt)
}
