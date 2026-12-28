package record

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

type StatusRowKind string

const (
	OrdinaryStatusRow       StatusRowKind = "ordinary"
	PersonHandoverStatusRow StatusRowKind = "person-handover"
	HandOverStatusRow       StatusRowKind = "hand-over"
	CloseStatusRow          StatusRowKind = "close"
)

var StatusRowKinds = []StatusRowKind{OrdinaryStatusRow, PersonHandoverStatusRow, HandOverStatusRow, CloseStatusRow}

type StatusWrite struct {
	Kind            StatusRowKind `json:"kind"`
	Status          string        `json:"status"`
	ObservedStatus  string        `json:"observedStatus"`
	Reason          string        `json:"reason,omitempty"`
	HandOverTree    string        `json:"handOverTree,omitempty"`
	HandOverLinger  uint64        `json:"handOverLinger,omitempty"`
	CloseGeneration uint64        `json:"closeGeneration,omitempty"`
	ApprovalSeq     int64         `json:"approvalSeq,omitempty"`
}

func (StatusWrite) OutboxKind() OutboxKind { return OutboxKindDispatchStatus }

func OrdinaryStatusWrite(status, observed, reason string) StatusWrite {
	return StatusWrite{Kind: OrdinaryStatusRow, Status: status, ObservedStatus: observed, Reason: reason}
}

// PersonHandoverStatusWrite is the todo of a person's handover of an issue by the legion label they
// added while it was in triage.
func PersonHandoverStatusWrite(status, observed string) StatusWrite {
	return StatusWrite{Kind: PersonHandoverStatusRow, Status: status, ObservedStatus: observed}
}

// PersonApprovalHandoverStatusWrite is the todo of a person's handover of a parked labelled issue by
// their approval of its document at Dispatch sequence approvalSeq.
func PersonApprovalHandoverStatusWrite(status, observed string, approvalSeq int64) StatusWrite {
	return StatusWrite{Kind: PersonHandoverStatusRow, Status: status, ObservedStatus: observed, ApprovalSeq: approvalSeq}
}

// QueuePersonHandover queues write, a person's handover of key, unless one is pending already. Every
// door that hands an issue over for a person (its label's event, a listing, a boot's listing, an
// approval) queues through it; the outbox decides the write again from Dispatch's facts as it reads them.
func QueuePersonHandover(ctx context.Context, tx pgx.Tx, store Store, log *slog.Logger, key string, write StatusWrite, source string, at time.Time) error {
	pending, err := store.PersonHandoverPending(ctx, tx, key)
	if err != nil || pending {
		return err
	}
	row, err := NewOutboxRow(key, write, at)
	if err != nil {
		return fmt.Errorf("build the outbox row of a person's handover of %s: %w", key, err)
	}
	if err := store.Enqueue(ctx, tx, row); err != nil {
		return fmt.Errorf("enqueue the outbox row of a person's handover of %s: %w", key, err)
	}
	pg.OnCommit(ctx, func() { log.Info("admission: queued a person's handover", "issue", key, "source", source) })
	return nil
}
func HandOverStatusWrite(status, observed, tree string, linger uint64) StatusWrite {
	return StatusWrite{Kind: HandOverStatusRow, Status: status, ObservedStatus: observed,
		HandOverTree: tree, HandOverLinger: linger}
}

// CloseRequest asks Dispatch's verified close for the issue: Dispatch decides from its own basis
// and commits done, and the daemon takes the close from the issue's event. The reason is posted
// on the issue once Dispatch accepts.
func CloseRequest(observed, reason string, generation uint64) StatusWrite {
	return StatusWrite{Kind: CloseStatusRow, Status: DoneStatus, ObservedStatus: observed, Reason: reason,
		CloseGeneration: generation}
}
