package api

import (
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/status-writes", Auth: authAny,
		Description: "Write an issue's status as PATCH /api/v2/issues/{key} writes it, marked with a UUID of the " +
			"caller's own that the write stores on its own issue event, so the caller can tell that event from " +
			"any other write's. The body is {status, expected_sequence, write_id, actor}, a bearer naming its " +
			"session in actor. status, expected_sequence and write_id are required: a body without one of them, " +
			"or whose write_id is no UUID (36 characters, version 1 to 8, the RFC 9562 variant), is " +
			"400 STATUS_WRITE_INPUT and writes nothing. The write is fenced: 409 ISSUE_CHANGED when the issue's " +
			"last event is no longer expected_sequence. The issue.updated (issue.closed for a close) that the write " +
			"appends carries write_id as it was sent; no other event carries it, not the asks' events of a close or " +
			"a reopen, which come before the status event, nor the parent's, so the marked event is not always the one " +
			"right after expected_sequence. Dispatch stores a given write_id on at " +
			"most one event: a write whose write_id an event already carries, on this issue or another, is " +
			"409 WRITE_ID_TAKEN and writes no event, and a repeat under the first request's Idempotency-Key is " +
			"answered that request's stored answer. Dispatch judges the fence first, so a write that " +
			"event_write_ids' primary key refuses stood at its issue's last event, and the event that carries its " +
			"write_id stands at or below expected_sequence, or on another issue. Answers 200 the issue with advice, " +
			"as the PATCH does. The project check of a credential that names one project is the PATCH's too. Every " +
			"other answer is the PATCH's own for a status write: a status that is none of the " +
			"statuses is 400 INVALID_STATUS and a blank one 400 INVALID_ISSUE; done on a closed issue is " +
<<<<<<< HEAD
			"409 ISSUE_CLOSED; a done of an issue of a project DISPATCH_PARENT_STATUS_RULE_PROJECTS lists while an issue " +
			"below it is open is 409 PARENT_STATUS_CONFLICT, and a reopen moves each closed issue of such a project above " +
			"it to in_progress in the same write; a parent that moved at every lock attempt is 409 PARENT_CONTENDED. " +
			childReopenRuleText +
||||||| 51a11bc9573c
			"409 ISSUE_CLOSED; with the parent-status rule on, a status out of line with the parent or the children " +
			"is 409 PARENT_STATUS_CONFLICT; a parent that moved at every lock attempt is 409 PARENT_CONTENDED. " +
=======
			"409 ISSUE_CLOSED; a done of an issue of a project DISPATCH_PARENT_STATUS_RULE_PROJECTS lists while an issue " +
			"below it is open is 409 PARENT_STATUS_CONFLICT, and a reopen moves each closed issue of such a project above " +
			"it to in_progress in the same write; a parent that moved at every lock attempt is 409 PARENT_CONTENDED. " +
			childReopenRuleText +
			childStatusRightsText +
>>>>>>> 3cb3e25b5c220036f22fe68ba282f8caece6c965
			"Closing the issue (status done) withdraws its open asks and " +
			"releases its claim; reopening it opens those asks again. 404 ISSUE_NOT_FOUND. One row serves the " +
			"route at /api/v1 and /api/v2. The Legion daemon calls the /api/v2 path, where a build without the " +
			"route answers its router's 404 NO_ROUTE.",
		Handler:  s.createIssueStatusWrite,
		Resource: "status-writes", Kind: kindCollection,
		Body: requestBody{Kind: bodyJSON, Type: issueStatusWriteInput{}},
		Shape: routeShape{
			Status: http.StatusOK, Response: model.Issue{}, Advice: writeAdvice{},
			Refusals: []routeAnswer{{Status: http.StatusConflict, Body: parentStatusConflictBody{}}},
		},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		// writeIssue's refusals that a status, a sequence and an actor can meet, as the PATCH v2
		// row declares them, and the route's own refusals: of a body without the three, and of a
		// write_id an event already carries (writeIDTaken). A close or a reopen writes the state of
		// its asks into their blocks (docs.WriteIssueAskStates).
		Refusals: documentRefusals(
			undeclaredKeyRefusal, issueMissingRefusal, issueClosedRefusal, issueStatusInvalidRefusal,
			parentStatusConflictRefusal,
			apicode.Refusal{Condition: apicode.StatusWriterNotPermitted, Code: apicode.StatusWriteNotPermitted},
			apicode.Refusal{Condition: apicode.StatusWriteInputInvalid, Code: apicode.StatusWriteInput},
			apicode.Refusal{Condition: apicode.WriteIDCarried, Code: apicode.WriteIDTaken},
			apicode.Refusal{Condition: apicode.IssueInputInvalid, Code: apicode.InvalidIssue},
			apicode.Refusal{Condition: apicode.IssueSequenceMoved, Code: apicode.IssueChanged},
			apicode.Refusal{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
		),
	}
})

// issueStatusWriteInput is the body of the marked status write: a status write of PATCH
// /api/v2/issues/{key}, fenced at expected_sequence, with the caller's UUID for the write.
type issueStatusWriteInput struct {
	Status      *string      `json:"status" required:"true"`
	ExpectedSeq *int64       `json:"expected_sequence" required:"true"`
	WriteID     string       `json:"write_id" required:"true"`
	Actor       *model.Actor `json:"actor"`
}

// refusal is the 400 STATUS_WRITE_INPUT of a body without status or expected_sequence, or whose
// write_id is no UUID, and nil for a body that holds the three. The decoder reads required as the
// document's alone, so the route holds the body to it here.
func (input issueStatusWriteInput) refusal() error {
	switch {
	case input.Status == nil:
		return errorf(apicode.StatusWriteInput, "status is required")
	case input.ExpectedSeq == nil:
		return errorf(apicode.StatusWriteInput, "expected_sequence is required: the write is fenced at the sequence its caller read")
	case !isWriteID(input.WriteID):
		return errorf(apicode.StatusWriteInput, "write_id must be a UUID: 36 characters, of version 1 to 8 and the RFC 9562 variant")
	}
	return nil
}

// isWriteID reports whether value is a UUID as the contract's z.uuid() reads one: 36 characters,
// hex digits and hyphens, of version 1 to 8 and the RFC 9562 variant. The event stores it as
// sent, so every reader of the event reads a UUID, and the caller finds the value it sent.
func isWriteID(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && len(value) == 36 && parsed.Version() >= 1 && parsed.Version() <= 8 &&
		parsed.Variant() == uuid.RFC4122
}

// writeIDsKey is the primary key of event_write_ids (migration 20261207134734_event_write_ids),
// which holds one row for each UUID a marked status write stored on its event.
const writeIDsKey = "event_write_ids_pkey"

// queueWriteID queues, in a marked status write's write phase right after its issue event's
// insert, the row that records the write's UUID beside that event, whose id it takes as the events
// id sequence left it (store.LatestEventID): nothing is appended between the two. The table's
// primary key refuses a UUID a row already holds, whatever issue its event is on, so the statement
// fails, the write phase stops and its transaction rolls back with no event (writeIDTaken). Of two
// writes of one UUID at once, the second's insert waits on the first's row and fails once the
// first commits.
func queueWriteID(ledger *docs.Ledger, writeID, key string) error {
	return queueExec(ledger, `
		insert into event_write_ids (write_id, event_id, issue_key) values ($1, `+store.LatestEventID+`, $2)
	`, writeID, key)
}

// writeIDTaken is the 409 WRITE_ID_TAKEN that answers err where err is event_write_ids' refusal of
// a UUID a row already holds (queueWriteID): the unique violation of the table's primary key, told
// by the key's name. It is err itself for any other error.
func writeIDTaken(err error, writeID string) error {
	state := store.ReadSQLState(err)
	if state.Is(pgerrcode.UniqueViolation) && state.PgError().ConstraintName == writeIDsKey {
		return errorf(apicode.WriteIDTaken, "write_id %s is carried by an event already, on this issue or another: "+
			"Dispatch stores a UUID on at most one event, so this write wrote nothing", writeID)
	}
	return err
}

// createIssueStatusWrite answers POST /api/v2/issues/{key}/status-writes, and the same route at
// /api/v1: the plain PATCH's write of the body's status, fenced at its expected_sequence, whose own
// issue event carries the body's write_id (issueWriteCall.writeID).
func (s *server) createIssueStatusWrite(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[issueStatusWriteInput](r)
	if err := body.refusal(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.answerIssueWrite(w, r, issueWriteCall{
		fields:  updateIssueInput{Status: body.Status, ExpectedSeq: body.ExpectedSeq, Actor: body.Actor},
		writeID: body.WriteID,
	})
}
