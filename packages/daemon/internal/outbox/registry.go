package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The registry's refusals, each wrapped with the kind it names.
var (
	ErrNoDescriptor   = errors.New("outbox kind has no descriptor")
	ErrTwoDescriptors = errors.New("outbox kind has two descriptors")
	ErrNoExecutor     = errors.New("outbox descriptor has no executor")
	ErrUnknownKind    = errors.New("outbox descriptor is of a kind the outbox does not run")
)

// Registry is the descriptor of every kind the outbox runs, one for each.
type Registry struct {
	entries map[record.OutboxKind]Entry
}

// NewRegistry is the registry of entries for kinds, every kind the outbox runs. It refuses a kind
// of kinds that no entry describes, a kind two entries describe, an entry with no executor and an
// entry of a kind kinds does not hold, each error naming the kind.
func NewRegistry(kinds []record.OutboxKind, entries ...Entry) (*Registry, error) {
	r := &Registry{entries: make(map[record.OutboxKind]Entry, len(entries))}
	for _, entry := range entries {
		if _, held := r.entries[entry.kind]; held {
			return nil, fmt.Errorf("%w: %s", ErrTwoDescriptors, entry.kind)
		}
		if !entry.executes {
			return nil, fmt.Errorf("%w: %s", ErrNoExecutor, entry.kind)
		}
		if !slices.Contains(kinds, entry.kind) {
			return nil, fmt.Errorf("%w: %s", ErrUnknownKind, entry.kind)
		}
		r.entries[entry.kind] = entry
	}
	for _, kind := range kinds {
		if _, held := r.entries[kind]; !held {
			return nil, fmt.Errorf("%w: %s", ErrNoDescriptor, kind)
		}
	}
	return r, nil
}

// Run decodes row's payload and runs its kind's validator and, while the row is still owed, its
// executor. dropped is why the validator finished the row without the executor, and empty when
// the executor ran or the validator failed.
func (r *Registry) Run(ctx context.Context, row record.OutboxRow) (dropped string, err error) {
	entry, held := r.entries[row.Kind]
	if !held {
		return "", fmt.Errorf("outbox row %d: %w: %s", row.ID, ErrNoDescriptor, row.Kind)
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return "", fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	return entry.run(ctx, row, payload)
}

// Class is what a failed run of a row comes to. Zero is no failure.
type Class uint8

const (
	// Retryable is a failure that neither waits nor is refused for good: the row runs again on
	// its backoff.
	Retryable Class = iota + 1
	// Waiting is a wait (wait.ErrWaiting), which is no failure: the row runs again on its backoff,
	// or at the moment the wait names.
	Waiting
	// Permanent is a failure the kind's retry rules say no retry repairs: the row is finished
	// refused.
	Permanent
)

// Classify is the class of err, the failure of a run of row. A refusal the row's kind names wins
// over a wait it wraps, so a wait that let such a refusal through would end the row rather than
// retry it: a wait that must retry wraps nothing of the refusal it waits on.
func (r *Registry) Classify(row record.OutboxRow, err error) Class {
	switch {
	case err == nil:
		return 0
	case r.permanent(row.Kind, err):
		return Permanent
	case errors.Is(err, wait.ErrWaiting):
		return Waiting
	default:
		return Retryable
	}
}

func (r *Registry) permanent(kind record.OutboxKind, err error) bool {
	permanent := r.entries[kind].retry.Permanent
	return permanent != nil && permanent(err)
}

// Budgets are the GitHub budgets a row of kind spends (Retry.Budgets). The slice is the
// descriptor's own, not a copy: the caller reads it and never writes to it.
func (r *Registry) Budgets(kind record.OutboxKind) []githubrest.Budget {
	return r.entries[kind].retry.Budgets
}

// RouteWait says whether a Dispatch router's 404 for a row of kind is a wait (Retry.RouteWait).
func (r *Registry) RouteWait(kind record.OutboxKind) bool { return r.entries[kind].retry.RouteWait }
