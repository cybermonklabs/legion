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

// Verdict is a validator's answer: an empty Drop runs the executor, and any other Drop finishes
// the row without it, Drop saying why the row is no longer owed.
type Verdict struct{ Drop string }

// Retry is how a failure of a kind's run is read.
type Retry struct {
	Permanent func(err error) bool
	RouteWait bool
}

// Descriptor runs its validator before its executor. The executor uses the read returned by the
// validator and runs only when the validator returns neither a drop nor an error.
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

// DescribeKind makes an entry for a kind whose codec returns more than one payload type.
func DescribeKind[P record.OutboxPayload, R any](kind record.OutboxKind, d Descriptor[P, R]) Entry {
	return Entry{
		kind:  kind,
		retry: d.Retry,
		run: func(ctx context.Context, row record.OutboxRow, payload record.OutboxPayload) (string, error) {
			p, ok := payload.(P)
			if !ok {
				return "", fmt.Errorf("outbox row %d: the descriptor of %s cannot run a %T", row.ID, row.Kind, payload)
			}
			var read R
			if d.Validate != nil {
				var verdict Verdict
				var err error
				if read, verdict, err = d.Validate(ctx, row, p); err != nil || verdict.Drop != "" {
					return verdict.Drop, err
				}
			}
			return "", d.Execute(ctx, row, p, read)
		},
	}
}
