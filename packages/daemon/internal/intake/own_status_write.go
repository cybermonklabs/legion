package intake

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// OwnWriteFact is the fact Dispatch's answer to the daemon's own status write applies: Dispatch's
// view of written (ObservedIssue), carrying the event the write made (OwnStatusWrite) as the one it
// stands for. ApplyFact applies the view to an issue the workflow does not record, as the consumer
// prepares an unrecorded issue's event, and the event itself, with the daemon's own actor, to one
// it records. write is the queued status row that made the write, whose status call names who
// asked for it (StatusRowAsker), the asker the event carries.
func OwnWriteFact(written dispatch.Issue, write record.StatusWrite) DispatchIssue {
	requester, person := StatusRowAsker(write)
	event := OwnStatusWrite(written, requester, person)
	fact := ObservedIssue(written)
	fact.Delivered = &event
	return fact
}

// OperatorCaller is the caller a status call made through the operator's grant names
// (record.StatusWrite.Caller): `legion issue status`, or the controller's door with a controller
// grant the operator's bearer minted, which names no controller session. The record keeps it too as
// who closed a give-up through either door.
const OperatorCaller = "operator"

// StatusRowAsker is who asked for the write a queued status row makes (DispatchIssue.Requester)
// and the person who asked, "" for any other asker (DispatchIssue.PersonActor), read from the
// status call that queued it: a person, named OperatorCaller, for set_status through the
// operator's grant; the controller for a controller session's set_status; an architect for
// release_children and rerun_child; and no one for a write the daemon queued on its own.
func StatusRowAsker(write record.StatusWrite) (claim.Role, string) {
	switch StatusCallOp(write.Call) {
	case SetStatusCall:
		if write.Caller == OperatorCaller {
			return record.RequesterPerson, OperatorCaller
		}
		return claim.RoleController, ""
	case RerunChildCall, ReleaseChildrenCall:
		return claim.RoleArchitect, ""
	}
	return "", ""
}

// ApplyOwnStatusWrite applies the daemon's own status write to the record once Dispatch has
// answered it, as the write's event applies it when the Dispatch consumer delivers it. Every status
// write of the daemon's is queued as a status row (decision 5 of dispatch://INFRA-4730), and the
// outbox's status executor applies Dispatch's answer to a write of an issue the daemon does not
// record through this one function: an issue the controller's set_status took to todo, carrying
// the legion label, is recorded and stands in the waiting line before its event arrives (R19's
// handover), and an issue a status call wrote todo under a parent at work is recorded under it.
// The status a write of a recorded issue gives was counted on its record when the write was queued
// (R16 of dispatch://INFRA-3320), and its echo moves only the record's view of Dispatch, the
// workflow keeping the counted status over an earlier write's echo while a later one is queued.
//
// written is the issue as Dispatch answered the write, the state the write's event carries, at that
// event's sequence (OwnStatusWrite). It applies through the fact path every event takes, under the
// fact lock and with handlers, as Dispatch's view of the issue that settles under the lock
// (OwnWriteFact, DispatchIssue.Observed), first readied by prepare as the consumer readies an
// issue's event (nil readies nothing): an issue the workflow still does not record takes the view,
// admission among the handlers; one it records takes the event itself, with the daemon's own actor.
// Either way the record stands at the write's sequence, so the event, when the consumer delivers
// it, is at or below the record's sequence and changes nothing, in the workflow, in admission and
// in the Dispatch mirror alike. A Dispatch that answered no sequence gives the event no fence to
// find, so nothing applies here and the event applies the write. Nor does an issue of another
// Dispatch project than project (claim.KeyOfOwnProject), which the controller's set_status can
// name: the consumer drops every event of another project (decodeDispatchFact), so the record never
// takes one, and neither does this.
//
// It answers the refusal a handler gave, or the error that kept the record from taking the write:
// prepare's, a RetryLater among them, or the application's. Both are nil where the record took it
// or where there was nothing to apply. The write has landed either way, so a record that did not
// take it is left to the write's event. The reply carries the status row's fence. If the fence
// advanced before the reply was applied, only the stream event applies the write.
func ApplyOwnStatusWrite(ctx context.Context, pool store.TxPool, eventID, project string, written dispatch.Issue,
	write record.StatusWrite, prepare func(context.Context, DispatchIssue) (DispatchIssue, error), handlers ...Handler) (*Refusal, error) {
	if written.LastSeq <= 0 || !claim.KeyOfOwnProject(project, written.Key) {
		return nil, nil
	}
	fact := OwnWriteFact(written, write)
	if prepare != nil {
		prepared, err := prepare(ctx, fact)
		if err != nil {
			return nil, fmt.Errorf("ready Dispatch's answer to the daemon's write of %s %s: %w", written.Key, written.Status, err)
		}
		fact = prepared
	}
	result, err := ApplyOutboxFact(ctx, pool, eventID, fact, written.Key, write, handlers...)
	if err != nil {
		return nil, fmt.Errorf("apply Dispatch's answer to the daemon's write of %s %s: %w", written.Key, written.Status, err)
	}
	return result.Refusal, nil
}

// StatusSendAllowed checks the lease and count after waits and Dispatch reads, under the
// same lock that applies facts. It records an attempt only if the row can send. A drop
// prevents a new send but cannot withdraw a request that Dispatch already received.
func StatusSendAllowed(ctx context.Context, pool store.TxPool, records record.Store, row record.OutboxRow,
	payload record.StatusWrite, readStatus string, attempt *record.OutboxAttempt) (bool, error) {
	if row.ID == 0 && !payload.CallFenced() {
		return true, nil
	}
	var allowed bool
	err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := SerializeFacts(ctx, tx); err != nil {
			return err
		}
		if row.ID != 0 {
			var err error
			allowed, err = records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
			if err != nil || !allowed {
				return err
			}
		}
		if payload.TracksCount || row.ID == 0 {
			status, owner, found, err := records.StatusForSend(ctx, tx, row.Issue)
			if err != nil {
				return err
			}
			switch {
			case !payload.CallFenced():
				// A tracked phase write cannot send after losing its count, including
				// when the daemon no longer records the issue.
				allowed = found && owner == row.ID
			case !found:
				allowed = true
			case row.ID == 0:
				// An unqueued status request may not replace an already-counted newer stop.
				allowed = status == payload.Status || status != readStatus || !record.OutOfWorkflow(status)
			case owner > row.ID:
				// A phase move does not replace the caller's decision. A later caller does.
				hasCall, err := records.OutboxRowHasCall(ctx, tx, owner)
				if err != nil {
					return err
				}
				allowed = !hasCall
			}
		}
		if allowed && row.ID != 0 && attempt != nil {
			return records.PutOutboxAttempt(ctx, tx, row.ID, row.LeaseToken, *attempt)
		}
		return nil
	})
	return allowed, err
}
