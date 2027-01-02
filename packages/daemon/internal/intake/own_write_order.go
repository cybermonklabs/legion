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

type snapshotPersonTodo struct {
	issue string
	seq   int64
}

// WithSnapshotPersonTodo identifies the person's Todo proved by the current root workflow.
func WithSnapshotPersonTodo(ctx context.Context, issue string, seq int64) context.Context {
	return context.WithValue(ctx, snapshotPersonTodo{issue, seq}, true)
}

type OwnWritePending struct {
	Row      record.OwnWriteAsker
	InFlight bool
	Applied  int64
	Through  int64
}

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

func PendingOwnWrite(ctx context.Context, tx pgx.Tx, writes *store.InFlight, fact DispatchIssue) (*OwnWritePending, error) {
	event := takingEvent(fact)
	if event == nil {
		return nil, nil
	}
	pending, _, err := pendingOwnWrite(ctx, tx, writes, event.Key, event.Seq, event)
	return pending, err
}

func PendingOwnWriteThrough(ctx context.Context, tx pgx.Tx, writes *store.InFlight, key string, through int64) (*OwnWritePending, error) {
	if through <= 0 {
		return nil, nil
	}
	pending, _, err := pendingOwnWrite(ctx, tx, writes, key, through+1, nil)
	return pending, err
}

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
	supersedesApproval := ctx.Value(snapshotPersonTodo{key, seq}) == true && event != nil &&
		event.Status == "todo" && event.StatusChanged && event.PersonActor != "" && !event.DaemonActor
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
			if supersedesApproval && row.Status == "todo" && row.Requester == record.RequesterPerson && row.Person != "" {
				continue
			}
		case row.ReadingSeq < applied || seq == row.ReadingSeq+1:
			continue
		}
		return &OwnWritePending{Row: row, InFlight: row.LandedSeq == 0 && writes.Active(row.Operation), Applied: applied, Through: seq - 1}, issueFact, nil
	}
	return nil, issueFact, nil
}

func ownEventOf(row record.OwnWriteAsker, event DispatchIssue) bool {
	return event.DaemonActor && event.ActorSession == "" && event.Status == row.Status && (row.LandedSeq == 0 || row.LandedSeq >= event.Seq)
}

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
			case first != nil && first.Seq <= next && OwnStatusEvent(*first, row.Status):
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

func firstIssueFactAfter(log []DispatchIssue, seq int64) *DispatchIssue {
	for i := range log {
		if log[i].Seq > seq {
			return &log[i]
		}
	}
	return nil
}

// OwnStatusEvent reports whether event is the daemon's own write of the issue to status: an event
// whose actor is the daemon's session alone, with no person, session or requester named.
func OwnStatusEvent(event DispatchIssue, status string) bool {
	return event.DaemonActor && event.PersonActor == "" && event.ActorSession == "" && event.Requester == "" && event.Status == status
}
