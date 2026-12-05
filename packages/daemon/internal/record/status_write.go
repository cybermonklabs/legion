package record

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// A Dispatch status write is the one outbox payload whose retry is judged differently for each
// thing a write can be for, so what it is for is a value of its own (StatusRowKind), stored in
// the row and set by one constructor per kind. They live here rather than beside the other
// payloads because they are a vocabulary in their own right: four kinds, four constructors and
// the rule that every reader of the list is held to the same four.

// StatusRowKind is what a status row is for, and the one thing that decides the rule the outbox
// judges its retry by (the daemon's stillWanted). It is stored in the payload rather than worked
// out from the row's other fields: while the kind was derived from a set of marks, a kind nobody
// had given a mark read as the ordinary one and was judged by the ordinary rule in silence, so a
// row queued at a status out of the workflow — a re-assert of the daemon's own status over a
// session's close, a person's handover, the daemon's own close — was dropped for standing at the
// very status it exists to undo. Every kind is named once, in StatusRowKinds, which the daemon's
// rule switch and the tests of both packages read, so a kind added to that list and nowhere else
// fails its row and reddens the package rather than borrowing another kind's rule.
type StatusRowKind string

const (
	// OrdinaryStatusRow is the workflow moving an issue along inside the workflow: the phase
	// statuses. The done a merge or an architect's close writes is a CloseStatusRow.
	OrdinaryStatusRow StatusRowKind = "ordinary"
	// PersonHandoverStatusRow is a person's handover: a person's legion label on an unrecorded
	// root in triage, or a person's approval of a parked labelled root's primary document. It is
	// queued at the triage, backlog or icebox that act found, to bring the issue into the
	// workflow. The pending-row rule (Store.PersonHandoverPending) reads the kind to tell such a
	// row from the workflow's other status rows, which suppress nothing: while one is pending for
	// an issue, no second one is queued for it. The outbox's status executor also drops such a row
	// at delivery when the re-read issue no longer carries the label: a person who took it off
	// withdrew the handover.
	PersonHandoverStatusRow StatusRowKind = "person-handover"
	// ReassertStatusRow is the daemon setting its own status back over a status that it does not
	// take (ReassertStatusWrite names the cases): a session's write, which the workflow keeps out
	// of the record (workflow's sessionStatusWrite). The write it undoes stands in Dispatch and the
	// record kept the daemon's status, so this row is queued observing a status the issue is not
	// meant to be at, such as done, backlog or icebox, exactly as a person's handover is. Asking
	// the ordinary rule of it, whether the issue is still in the workflow, would drop the row for
	// being at the status it exists to undo.
	ReassertStatusRow StatusRowKind = "reassert"
	// CloseStatusRow is the daemon's own close of an issue: the done a merge or an architect's
	// close_root writes, queued in the transaction that takes the record out of the workflow. The
	// ordinary rule cannot judge it, for the reason the re-assert's cannot: one refusal — an
	// agent's comment, a handoff record, or the done reason this row itself just posted — sends
	// it to its retry, which would find the record already out of the workflow and drop the write
	// that puts Dispatch there, leaving the issue open in Dispatch for good while the record stands
	// closed and frees its slot. Its own rule asks the question that matters instead: the close
	// still stands in the record at the generation the row names.
	CloseStatusRow StatusRowKind = "close"
)

// StatusRowKinds is every kind of status row this release queues, listed once. The daemon's rule
// switch and the tests of both packages read this list, so a kind is added in one place and every
// reader of it is held to the same four. The release before also queued "hand-over" rows, whose
// executor is gone with the hand-over; the first boot's conversion finishes them.
var StatusRowKinds = []StatusRowKind{OrdinaryStatusRow, PersonHandoverStatusRow, ReassertStatusRow, CloseStatusRow}

// StatusWrite is a Dispatch status the daemon writes. ObservedStatus is the status Dispatch shows
// until the write runs: the runner writes Status only while Dispatch still shows ObservedStatus, or
// the Dispatch status an ordinary row's record held when it was queued (DispatchStatus), so a move
// someone else made since the write was queued stands. Kind is what the write is for, set by
// the constructor its queueing site goes through — OrdinaryStatusWrite, PersonHandoverStatusWrite,
// ReassertStatusWrite or CloseStatusWrite — which are the only places one is built, so no row
// reaches the outbox without a kind (validateOutboxPayload refuses one that does).
type StatusWrite struct {
	Kind           StatusRowKind `json:"kind"`
	Status         string        `json:"status"`
	ObservedStatus string        `json:"observedStatus"`
	// TracksCount marks a row that owns the status counts it makes before sending.
	// Legacy rows and rows that count nothing omit it, including closes, person
	// handovers, and reassertions of a status the record already holds.
	TracksCount bool `json:"tracksCount,omitempty"`
	// Reason is posted as a message on the issue before the runner writes the status, so it is on
	// the issue before the status lands: a done write's reason, and the reason of a workflow move
	// nothing else on Dispatch explains (workflow's moveReason: a worker's backward move). Empty
	// for a write with no reason to record.
	Reason string `json:"reason,omitempty"`
	// CloseGeneration fences the daemon's own close (CloseStatusRow) on the run it closed: every
	// attempt of the row writes done only while the record still holds that generation, so a
	// person's reopen, which re-admits the issue in a generation of its own, drops a close that
	// has not landed rather than closing the issue the person just took back. Zero in a row no generation is
	// known for — one migration 20261102003600 gave its kind, queued by a release that fenced
	// such a write on nothing — which writes as that release wrote it.
	CloseGeneration uint64 `json:"closeGeneration,omitempty"`
	// Generation and Entry are the issue's run and phase entry the write was queued at (Fence),
	// which the outbox checks on the record before it writes: a write of an earlier one is not
	// written (R20 of dispatch://INFRA-3320). CloseGeneration above is the release before's fence
	// of a close, which it requires and this release keeps writing.
	Generation uint64 `json:"generation,omitempty"`
	Entry      int64  `json:"entry,omitempty"`
	// Returns is the count of returns the row was queued at (Fence.Returns): its column's, which
	// DecodeOutboxPayload reads, and no key of the payload, so a write queued before a return is
	// not written either.
	Returns int64 `json:"-"`
	// IncludeChildren, UnlinkChildren and IncludeParent are the options of Dispatch's
	// status-change route the write carries (dispatch.StatusChange, R24 of dispatch://INFRA-3320):
	// the same status on each open issue under the issue, each open child unlinked, each ancestor
	// not in work moved to in_progress. A row with any of them is written on that route under a
	// request key of its own attempt (decision 6 of dispatch://INFRA-4730, the daemon's
	// changeStatus), and a row with none on the issue PATCH, which takes none of them.
	IncludeChildren bool `json:"includeChildren,omitempty"`
	UnlinkChildren  bool `json:"unlinkChildren,omitempty"`
	IncludeParent   bool `json:"includeParent,omitempty"`
	// After is the outbox row this write waits to finish. In a release wave
	// a child waits for its parent's write; the parent's result does not
	// settle the child's own count. An ordinary phase write without a caller
	// can also wait for the todo that resumed that phase on the same issue.
	// Refusing that todo takes back the count its waiting phase row still
	// owns. Zero waits for none.
	After int64 `json:"after,omitempty"`
	// Controller says the controller asked for the write (its set_status), so a refusal the
	// record undoes is told to the project's controller rather than to the issue's architect
	// (decision 12 of dispatch://INFRA-4730).
	Controller bool `json:"controller,omitempty"`
	// ObservedSeq is the Dispatch sequence of the write that a set-back undoes (ReassertStatusRow),
	// a session's write (ReassertStatusWrite names the cases). Before each write the runner reads
	// the issue's events after it and finishes the row without writing when a later event changed
	// the status and the daemon did not write that event, so a set-back never writes over a move
	// that came after the write it undoes: the owning architect's, or a person's
	// (dispatch://INFRA-3178 R3). A row with zero, which an earlier release queued, writes as that
	// release wrote it. That release decodes a payload strictly, so a rollback removes the key
	// first (the way back of migration 20261120012547).
	//
	// On the ordinary row of a status call (Call), it is the sequence of the reading its caller
	// decided the status on (daemon API contract entry 20261129202346): set_status's
	// expectedSequence, and the route's own reading of the issue for release_children and
	// rerun_child. The row's write is fenced on it, so Dispatch refuses it ISSUE_CHANGED when
	// anyone but the daemon moved the issue's status after that reading (the daemon's callFence),
	// and the refusal is told to the caller as Dispatch's refusal of the write (decision 12 of
	// dispatch://INFRA-4730). Any other event after that reading refuses nothing: the row writes
	// after the route answered, when a write made inside the route had already landed.
	ObservedSeq int64 `json:"observedSeq,omitempty"`
	// Call and Caller name the status call that queued the write, empty for every other row: the
	// route's operation (set_status, release_children or rerun_child) and who it was made for, as
	// the route names a caller (`operator`, `controller session <session>` or `architect claim
	// <token>`), which the row's log lines of its write name (intake.StatusWriteLanded). The
	// release before decodes a payload strictly, so a rollback removes both keys first (the way
	// back of migration 20261122154645).
	Call   string `json:"call,omitempty"`
	Caller string `json:"caller,omitempty"`
	// DispatchStatus is the status the record of an ordinary row's issue (OrdinaryStatusRow) last
	// saw Dispatch show (Issue.DispatchStatus) when the row was queued: the last Dispatch move the
	// daemon applied before it. NewFencedRow stamps it, as it stamps the fence, on every ordinary row
	// of an issue the daemon records, whatever path queued it, and it is empty on every other kind.
	// The runner takes Dispatch at it as it takes Dispatch at ObservedStatus, as no move someone
	// else made since the row was queued (the daemon's statusMoved). ObservedStatus is the status
	// the record counts, which an earlier write of the issue still queued puts on Dispatch only if it
	// runs; a write of an earlier phase entry finishes unwritten at a later one (LateAt), and a row
	// queued after it then finds Dispatch where the record last saw it (R20 of
	// dispatch://INFRA-3320). The release before decodes a payload strictly, so a rollback removes
	// the key first (the way back of migration 20261122154645).
	DispatchStatus string `json:"dispatchStatus,omitempty"`
	// Moved is each issue the daemon records that the write's include_children or include_parent
	// moves beside the row's own, as the copy of Dispatch's issues named them when the row was
	// queued, with the status the option writes on it, in the order Dispatch writes them: the
	// issues whose written status the record counted with the row's own before Dispatch echoes it
	// (R16 of dispatch://INFRA-3320; workflow's countCallWrite). A moved issue's count stands only
	// where Dispatch moved it: once the row's run ends it, whatever ended it, the outbox reads each
	// from Dispatch and takes back the count of each that Dispatch shows on the other side of the
	// edge of the workflow (the daemon's settleMoved, workflow's movedSettled; on a refusal under
	// Dispatch's parent rule, before the refusal's own fact, which takes them back with the row's
	// issue: parentRuleRefused, statusRefused). At any other permanent refusal, the settle
	// takes back a counting write's own issue's count too, with or without moved issues
	// (CountsStatus). It restores the status Dispatch shows before taking back the moved
	// issues' counts (workflow's undoRefusedRow). A late, unsent row instead gives
	// back only the counts it still owns, without restoring an old run or entry.
	// A move out of work drops queued status writes (Store.DropStatusWrites) and
	// undoes their counts. prepareCallDrops keeps a count when the new option
	// moves the same issue again, and applyCallWrite assigns it the new owner.
	// Nil for a write that moves no recorded issue but its own. It is a pointer
	// so that a StatusWrite stays a comparable value, as the readers that look one up among the
	// queued rows take it (slices.Contains). Only a write with an option names any, and the way
	// back of migration 20261122154645 deletes such a row before a rollback.
	Moved *[]MovedStatus `json:"moved,omitempty"`
}

// MovedStatus is one issue a status write's option moves (StatusWrite.Moved): its key, and the
// status the option writes on it, the write's own status for include_children and in_progress for
// include_parent.
type MovedStatus struct {
	Issue  string `json:"issue"`
	Status string `json:"status"`
}

// StatusObservation is the exact Dispatch status and sequence used to settle a count.
type StatusObservation struct {
	MovedStatus
	Seq int64
}

// StatusReplay keeps the newest caller's decision while an earlier request may still
// move the issue. It owns no status count. Row is zero once the decision's row ends.
type StatusReplay struct {
	Row     int64
	Write   StatusWrite
	Pending map[int64]StatusObservation
	// Previous holds the decisions a refusal can uncover, newest first.
	Previous []StatusDecision `json:",omitempty"`
	// Echo records an unexplained earlier write seen while the decision's own row was live.
	Echo int64
}

// StatusDecision is a saved decision and the row still responsible for it, if any.
type StatusDecision struct {
	Row   int64
	Write StatusWrite
}

// ExpireBefore removes attempts fenced before a confirmed Dispatch write.
func (r *StatusReplay) ExpireBefore(seq int64) bool {
	before := len(r.Pending)
	for row, sent := range r.Pending {
		if sent.Seq < seq {
			delete(r.Pending, row)
		}
	}
	return len(r.Pending) != before
}

// DroppedStatusWrite is a status write Store.DropStatusWrites deleted. It names the issues its
// option moved (StatusWrite.Moved) and whether the row tracked ownership of those counts.
type DroppedStatusWrite struct {
	// Row is the ID of the removed outbox row.
	Row int64
	// Status is the status the row intended to send.
	Status string
	// TracksCount reports whether the row recorded ownership of its counts.
	TracksCount bool
	// Unlink reports whether the row requested that Dispatch unlink the children.
	Unlink bool
	// Call names the caller's operation, or is empty for a workflow write.
	Call string
	// Controller directs a caller notice to the controller rather than the architect.
	Controller bool
	// Moved lists the other issues the row's option counted in write order.
	Moved []MovedStatus
	// SentAfter is the Dispatch sequence the open request was sent at, or nil
	// if no request was sent or Dispatch's answer has been recorded.
	SentAfter *int64
}

// EnqueueCountedStatus queues a fenced status write that will own a count.
// The caller assigns ownership after writing the counted status.
func EnqueueCountedStatus(ctx context.Context, tx pgx.Tx, store Store, key string, write StatusWrite, at time.Time) (int64, error) {
	write.TracksCount = true
	row, err := NewFencedRow(ctx, tx, store, key, write, at)
	if err != nil {
		return 0, err
	}
	return store.EnqueueID(ctx, tx, row)
}

// CountsStatus says whether the row counts a status when queued on a recorded issue (R16).
// A re-assert restores the status the record already kept. A close and a person's handover
// wait for Dispatch to confirm the status. None of those rows has a count to undo.
func (w StatusWrite) CountsStatus() bool {
	return w.Kind == OrdinaryStatusRow
}

// HasOption says whether the write carries an option of the status-change route, the one route
// that takes them (StatusWrite.IncludeChildren).
func (w StatusWrite) HasOption() bool {
	return w.IncludeChildren || w.UnlinkChildren || w.IncludeParent
}

// CallFenced says whether the write is a status call's ordinary row fenced on its caller's reading
// (StatusWrite.Call, StatusWrite.ObservedSeq).
func (w StatusWrite) CallFenced() bool {
	return w.Kind == OrdinaryStatusRow && w.Call != "" && w.ObservedSeq > 0
}

func (StatusWrite) OutboxKind() OutboxKind { return OutboxKindDispatchStatus }

// OrdinaryStatusWrite is the workflow's own move of an issue inside the workflow, to status from
// the observed status Dispatch shows until the write runs, beside the status the issue's record
// last saw Dispatch show, which NewFencedRow stamps where it queues the row (DispatchStatus).
// reason is posted as a message before the status lands (StatusWrite.Reason): a done write's, or a
// move's that no worker's act on Dispatch explains; every other write has none.
func OrdinaryStatusWrite(status, observed, reason string) StatusWrite {
	return StatusWrite{Kind: OrdinaryStatusRow, Status: status, ObservedStatus: observed, Reason: reason}
}

// shownTo is payload with the status recorded last saw Dispatch show (StatusWrite.DispatchStatus)
// where it is an ordinary status row that names none: what NewFencedRow stamps beside the fence.
// recorded is nil for an issue the daemon records nothing of, whose row names none.
func shownTo(payload OutboxPayload, recorded *Issue) OutboxPayload {
	write, ok := payload.(StatusWrite)
	if !ok || write.Kind != OrdinaryStatusRow || write.DispatchStatus != "" || recorded == nil {
		return payload
	}
	write.DispatchStatus = recorded.DispatchStatus
	return write
}

// PersonHandoverStatusWrite is the write a person's handover queues, observed at the status that
// person's act found (PersonHandoverStatusRow).
func PersonHandoverStatusWrite(status, observed string) StatusWrite {
	return StatusWrite{Kind: PersonHandoverStatusRow, Status: status, ObservedStatus: observed}
}

// ReassertStatusWrite is the daemon's own status set back over a status that the daemon does not
// take, which the row observes (ReassertStatusRow), at observedSeq, the Dispatch sequence of the
// write that put that status on the issue. The workflow queues one in three cases (workflow's
// sessionStatusWrite, sessionTodoOnChild). A session with a claim on an issue of the written
// issue's Dispatch chain or of its gate root's tree writes a status, other than the owning
// architect's move of a child out of the workflow. Such a session writes todo on an unrecorded
// child under a parent in Legion's work, set back to the status Dispatch showed before it. A
// session with no claim there writes a status on a gate root that runs or that waits on a person.
// An API acceptance also queues a reassert before it sends its write. That row carries the
// sequence the request is fenced on. The acceptance retires it when its fact commits.
func ReassertStatusWrite(status, observed string, observedSeq int64) StatusWrite {
	return StatusWrite{Kind: ReassertStatusRow, Status: status, ObservedStatus: observed, ObservedSeq: observedSeq}
}

// CloseStatusWrite is the daemon's own close of an issue, to status (done) from the observed
// status Dispatch shows, with reason posted as a message before the status lands, fenced on the
// generation of the run the close ended (CloseStatusRow). An architect's close_root writes done in
// Dispatch itself before it queues this row, so there the post follows the status, which Dispatch
// takes on a closed issue, and the row finds done already written.
func CloseStatusWrite(status, observed, reason string, generation uint64) StatusWrite {
	return StatusWrite{Kind: CloseStatusRow, Status: status, ObservedStatus: observed, Reason: reason,
		CloseGeneration: generation}
}
