// Package outbox binds each durable effect to its validation and execution rules.
package outbox

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Verdict drops a row when Drop is nonempty; otherwise its executor runs.
type Verdict struct{ Drop string }

// Retry describes the kind-specific refusal and routing rules.
type Retry struct {
	Permanent func(error) bool
	Budgets   []githubrest.Budget
	RouteWait bool
}

// Descriptor binds a payload's validation and executor, including a shared read.
type Descriptor[P record.OutboxPayload, R any] struct {
	Validate func(context.Context, record.OutboxRow, P) (R, Verdict, error)
	Execute  func(context.Context, record.OutboxRow, P, R) error
	Retry    Retry
}

// Entry is one type-erased descriptor.
type Entry struct {
	kind        record.OutboxKind
	run         func(context.Context, record.OutboxRow, record.OutboxPayload) (string, error)
	retry       Retry
	hasExecutor bool
}

// Kind identifies the payload a descriptor handles.
func (e Entry) Kind() record.OutboxKind { return e.kind }

// Describe erases a descriptor's payload type without erasing its validation.
func Describe[P record.OutboxPayload, R any](d Descriptor[P, R]) Entry {
	var zero P
	return Entry{
		kind: zero.OutboxKind(), retry: d.Retry, hasExecutor: d.Execute != nil,
		run: func(ctx context.Context, row record.OutboxRow, payload record.OutboxPayload) (string, error) {
			p, ok := payload.(P)
			if !ok {
				return "", fmt.Errorf("outbox row %d: descriptor for %s cannot run %T", row.ID, row.Kind, payload)
			}
			var read R
			if d.Validate != nil {
				var verdict Verdict
				var err error
				read, verdict, err = d.Validate(ctx, row, p)
				if err != nil || verdict.Drop != "" {
					return verdict.Drop, err
				}
			}
			return "", d.Execute(ctx, row, p, read)
		},
	}
}
