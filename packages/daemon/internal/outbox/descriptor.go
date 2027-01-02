// Package outbox is the vocabulary the daemon's outbox runs its rows by: one descriptor for each
// effect kind (record.OutboxKind), which says whether a row of the kind is still owed when it runs
// (its validator), what the row does (its executor) and how a failure of its run is read (its
// retry rules), and the registry that holds exactly one descriptor for every kind. It runs no SQL
// and starts nothing: the daemon's outbox claims a row, asks the registry to run it, and settles
// what the run came to by the class the registry gives its error.
package outbox

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// Verdict says whether to run the executor. A nonempty Drop explains why it did not run.
// An accompanying error still determines how the row settles.
type Verdict struct{ Drop string }

// Retry is how a failure of a kind's run is read.
type Retry struct {
	Permanent func(err error) bool
	RouteWait bool
}

// Descriptor runs its validator before its executor. When the validator returns no drop and no
// error, the registry calls the executor immediately with the returned read, even if the
// context was canceled. This lets the validator hand a held lock to the executor.
type Descriptor[P record.OutboxPayload, R any] struct {
	Validate func(ctx context.Context, row record.OutboxRow, payload P) (R, Verdict, error)
	Execute  func(ctx context.Context, row record.OutboxRow, payload P, read R) error
	Retry    Retry
}

// Entry is a Descriptor with its payload type erased, as the registry holds it.
type Entry struct {
	kind  record.OutboxKind
	run   func(ctx context.Context, row record.OutboxRow, payload record.OutboxPayload) (string, error)
	retry Retry
}

// Kind is the kind of the payload the entry runs.
func (e Entry) Kind() record.OutboxKind { return e.kind }

// Describe makes the entry of d, of the kind its payload type P names. P is a payload's value
// type, as record declares each one.
func Describe[P record.OutboxPayload, R any](d Descriptor[P, R]) Entry {
	var zero P
	return DescribeKind(zero.OutboxKind(), d)
}

// DescribeOwned delegates validation and disposition together to the owner that
// holds the lock or transaction for the effect.
func DescribeOwned[P record.OutboxPayload](apply func(context.Context, record.OutboxRow, P) error, retry Retry) Entry {
	return DescribeAtomic(func(ctx context.Context, row record.OutboxRow, payload P) (Verdict, error) {
		return Verdict{}, apply(ctx, row, payload)
	}, retry)
}

// DescribeAtomic records the verdict made under the authority that applies the effect.
func DescribeAtomic[P record.OutboxPayload](decide func(context.Context, record.OutboxRow, P) (Verdict, error), retry Retry) Entry {
	var zero P
	return describeEntry(zero.OutboxKind(), retry, func(ctx context.Context, row record.OutboxRow, payload P) (string, error) {
		verdict, err := decide(ctx, row, payload)
		return verdict.Drop, err
	})
}

// DescribeKind makes an entry for a kind whose codec returns more than one payload type.
func DescribeKind[P record.OutboxPayload, R any](kind record.OutboxKind, d Descriptor[P, R]) Entry {
	return describeEntry(kind, d.Retry, func(ctx context.Context, row record.OutboxRow, payload P) (string, error) {
		var read R
		if d.Validate != nil {
			var verdict Verdict
			var err error
			if read, verdict, err = d.Validate(ctx, row, payload); err != nil || verdict.Drop != "" {
				return verdict.Drop, err
			}
		}
		return "", d.Execute(ctx, row, payload, read)
	})
}

func describeEntry[P record.OutboxPayload](kind record.OutboxKind, retry Retry, apply func(context.Context, record.OutboxRow, P) (string, error)) Entry {
	return Entry{
		kind:  kind,
		retry: retry,
		run: func(ctx context.Context, row record.OutboxRow, payload record.OutboxPayload) (string, error) {
			p, ok := payload.(P)
			if !ok {
				return "", fmt.Errorf("outbox row %d: the descriptor of %s cannot run a %T", row.ID, row.Kind, payload)
			}
			return apply(ctx, row, p)
		},
	}
}
