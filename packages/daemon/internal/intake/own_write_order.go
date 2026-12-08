package intake

import (
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// OwnWritePending is the row of a status write a caller asked for whose event may lie below a fact
// of its issue, unapplied (PendingOwnWrite): Row; whether its writer in this daemon still waits on
// Dispatch's answer (InFlight); Applied, the sequence through which the daemon has applied the
// issue, the record's or the newest issue fact's (record.Store.DispatchIssueApplied), past which
// the write's event lies; and Through, the highest sequence a catch-up applies before the fact.
type OwnWritePending struct {
	Row      record.OwnWriteAsker
	InFlight bool
	Applied  int64
	Through  int64
}

// Wait is the RetryLater a fact answers while pending stands: Waiting, since no fact failed, and
// due again once the write's event can be applied first.
func (pending *OwnWritePending) Wait() *RetryLater {
	who := pending.Row.Person
	if who == "" {
		who = string(pending.Row.Requester)
	}
	why := "its event below sequence %d is not applied yet"
	if pending.InFlight {
		why = "its writer still waits on Dispatch's answer, before sequence %d"
	}
	return &RetryLater{After: ownWriteSettleWait, Waiting: true, Err: fmt.Errorf(
		"%s waits for the daemon's status write of it at sequence %d to %s, asked by %s: "+why,
		pending.Row.Issue, pending.Row.ReadingSeq, pending.Row.Status, who, pending.Through+1)}
}

// PendingOwnWrite is the first row of a status write a caller asked for (one with a Requester)
// that fact, an issue fact about to be applied, would pass over: a write whose event may lie below
// the fact's event and past what the daemon has applied of the issue, nil for none. A fact that is
// no event, a view (an Observed fact with no Delivered event), passes over nothing. writes is this
// daemon's registry; nil means no locally active writes.
//
// A caller's write records its row before it goes, and Dispatch's fence and owner lock put the
// write's events, where it landed, right after its reading, before any later reading of the issue.
// An event past them that applied first would take the row with no asker, and the write's own
// event and own fact would then come below the record's sequence and be dropped (Issue.Outdates):
// the request it made would be lost, or another asker's taken for it. So such a fact waits until
// the write's event is applied in order (the daemon's catch-up, then ApplyFact's own take). Rows
// of the daemon's own writes name no asker, so passing over their events loses nothing.
//
// A row is no such write when it is the event's own: the newest row below the event, whose status
// the daemon's own event writes, at or below the sequence its write landed at. Nor is one whose
// event the daemon passed already (a landed sequence, or a reading, below what it applied), nor an
// unknown write read right below the fact (its events would begin at the fact's event, which is not
// its own, or past a listing at its reading). Every other row with a landed sequence below the event
// is pending, and so is every row of an unknown outcome (no landed sequence): it may have landed
// before the event, until SettleOwnWrites reads the event log and drops it, or its event is applied.
func PendingOwnWrite(ctx context.Context, tx pgx.Tx, writes *store.InFlight, fact DispatchIssue) (*OwnWritePending, error) {
	event := takingEvent(fact)
	if event == nil {
		return nil, nil
	}
	pending, _, err := pendingOwnWrite(ctx, tx, writes, event.Key, event.Seq, event)
	return pending, err
}

// PendingOwnWriteThrough is PendingOwnWrite for a listing of key at through, which is no event: a
// write whose event lies at or below through and past what the daemon applied is pending, since
// the listing's actorless view of the issue would otherwise take the place of that event. A write
// read at through itself is not: where it lands, its events begin past the listing, so the listing
// passes over none of them, while every earlier write it would pass over still holds it.
func PendingOwnWriteThrough(ctx context.Context, tx pgx.Tx, writes *store.InFlight, key string, through int64) (*OwnWritePending, error) {
	if through <= 0 {
		return nil, nil
	}
	pending, _, err := pendingOwnWrite(ctx, tx, writes, key, through+1, nil)
	return pending, err
}

// takingEvent is the event fact is, as ApplyFact takes rows by it (takeOwnWriteAsker): the event an
// Observed fact was prepared in place of, or the fact itself, nil for a view or no sequence.
func takingEvent(fact DispatchIssue) *DispatchIssue {
	event := &fact
	if fact.Observed {
		event = fact.Delivered
	}
	if event == nil || event.Seq <= 0 {
		return nil
	}
	return event
}

// pendingOwnWrite is PendingOwnWrite's rule for a fact at seq of key: event, the fact's event, or
// nil for a listing. It answers too the sequence of the newest issue fact of key the daemon
// applied (record.Store.DispatchIssueApplied), which it reads only where a row names a caller who
// asked, and -1 where none does: the daemon's own writes hold no caller's event, so a fact passes
// over them with nothing read.
func pendingOwnWrite(ctx context.Context, tx pgx.Tx, writes *store.InFlight, key string, seq int64, event *DispatchIssue) (*OwnWritePending, int64, error) {
	records := record.NewStore()
	rows, err := records.OwnWriteAskersBelow(ctx, tx, key, seq)
	if err != nil {
		return nil, -1, err
	}
	if !slices.ContainsFunc(rows, func(row record.OwnWriteAsker) bool { return row.Requester != "" }) {
		return nil, -1, nil
	}
	issueFact, err := records.DispatchIssueApplied(ctx, tx, key)
	if err != nil {
		return nil, -1, err
	}
	recorded, err := records.Issue(ctx, tx, key)
	if err != nil {
		return nil, -1, err
	}
	applied := issueFact
	if recorded != nil {
		applied = max(applied, recorded.LastDispatchSeq)
	}
	newest := rows[len(rows)-1]
	for _, row := range rows {
		switch {
		case row.Requester == "":
			continue
		case event != nil && row == newest && ownEventOf(row, *event):
			continue
		case row.LandedSeq > 0:
			if row.LandedSeq >= seq || row.LandedSeq <= applied {
				continue
			}
		case row.ReadingSeq < applied || seq == row.ReadingSeq+1:
			continue
		}
		return &OwnWritePending{Row: row, InFlight: row.LandedSeq == 0 && writes.Active(row.Operation), Applied: applied, Through: seq - 1}, issueFact, nil
	}
	return nil, issueFact, nil
}

// ownEventOf says whether event may be the event of row's write: the daemon's own write of the
// row's status, written by no session, at or below the sequence the write landed at where it is
// known. A route's own fact (OwnStatusWrite) is the daemon's own too.
func ownEventOf(row record.OwnWriteAsker, event DispatchIssue) bool {
	return event.DaemonActor && event.ActorSession == "" && event.Status == row.Status && (row.LandedSeq == 0 || row.LandedSeq >= event.Seq)
}

// SettleOwnWrites deletes each row of key's status writes a caller asked for whose write the
// issue's Dispatch event log shows never landed, so no fact waits on it (PendingOwnWrite). log is
// the issue facts of the log after from, in ascending sequence, and last the highest sequence of
// any event the log holds after from; only a row read at or past from is judged.
//
// A write that landed made the first events past its reading, one issue fact among them, its
// status event, the daemon's own, of the row's status, and all of them at or before the reading of
// the next write recorded after it. So the first issue fact past the row's reading decides it:
// landed where it is that event, never landed otherwise, and never where the log holds an event
// past the reading and no issue fact, since Dispatch refuses a write fenced on that reading from
// then on. A row with no event past its reading is left: its write may still land. So is a row
// that already holds the sequence its write landed at, and one whose writer in this daemon's
// registry still waits on Dispatch's answer.
func SettleOwnWrites(ctx context.Context, pool *store.Pool, key string, from int64, log []DispatchIssue, last int64) error {
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		rows, err := records.OwnWriteAskersBelow(ctx, tx, key, math.MaxInt64)
		if err != nil {
			return err
		}
		for i, row := range rows {
			if row.Requester == "" || row.ReadingSeq < from || row.LandedSeq > 0 || pool.InFlight().Active(row.Operation) {
				continue
			}
			next := int64(math.MaxInt64)
			if i+1 < len(rows) {
				next = rows[i+1].ReadingSeq
			}
			first := firstIssueFactAfter(log, row.ReadingSeq)
			switch {
			case first != nil && first.Seq <= next && ownStatusEvent(*first, row.Status):
				continue
			case first == nil && last <= row.ReadingSeq:
				continue
			}
			if err := records.DropOwnWriteAsker(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	})
}

// firstIssueFactAfter is the first fact of log past seq, nil for none.
func firstIssueFactAfter(log []DispatchIssue, seq int64) *DispatchIssue {
	for i := range log {
		if log[i].Seq > seq {
			return &log[i]
		}
	}
	return nil
}

// ownStatusEvent says whether event, as the Dispatch consumer decodes it, is the daemon's own write
// of status: no person, no session and no asker of its own.
func ownStatusEvent(event DispatchIssue, status string) bool {
	return event.DaemonActor && event.PersonActor == "" && event.ActorSession == "" && event.Requester == "" && event.Status == status
}
