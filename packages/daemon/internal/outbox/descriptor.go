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

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Verdict is a validator's answer: an empty Drop runs the executor, and any other Drop finishes
// the row without it, Drop saying why the row is no longer owed.
type Verdict struct{ Drop string }

// Retry is how a failure of a kind's run is read.
type Retry struct {
	// Permanent says which failures no retry repairs, so the row is finished refused rather than
	// retried. Nil refuses nothing.
	Permanent func(err error) bool
	// Budgets are the GitHub budgets a row of the kind spends, so a rate limit another row met on
	// one of them defers this row until the limit ends. None defers nothing.
	Budgets []githubrest.Budget
	// RouteWait makes a Dispatch router's 404 for the kind's write a wait rather than a failure,
	// for a route a Dispatch older than the kind does not serve yet.
	RouteWait bool
}

// Descriptor is one kind's validator, executor and retry rules, for its payload type P. Validate
// runs first and decides whether the row is still owed; the read it returns, R, is what Execute
// acts on, so a check and the act that depends on it share one read. Execute runs exactly once
// after every Validate that returns no drop and no error, and never after one that does, so R may
// carry something Execute must finish, such as the release of a lock Validate took
// (TestADroppedRowRunsNoExecutor: its `owed` case runs Execute once with Validate's read, its
// `dropped` and `failed` cases never). A nil Validate runs Execute with R's zero value. Execute is
// required.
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
	return Entry{
		kind:  zero.OutboxKind(),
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
