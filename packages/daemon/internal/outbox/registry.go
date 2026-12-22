package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The registry's refusals, each wrapped with the kind it names.
var (
	ErrNoDescriptor   = errors.New("outbox kind has no descriptor")
	ErrTwoDescriptors = errors.New("outbox kind has two descriptors")
	ErrUnknownKind    = errors.New("outbox descriptor is of a kind the outbox does not run")
)

// Registry is the descriptor of every kind the outbox runs, one for each.
type Registry struct {
	entries map[record.OutboxKind]Entry
}

// NewRegistry is the registry of entries for kinds, every kind the outbox runs. It refuses a kind
// of kinds that no entry describes, a kind two entries describe and an entry of a kind kinds does
// not hold, each error naming the kind.
func NewRegistry(kinds []record.OutboxKind, entries ...Entry) (*Registry, error) {
	r := &Registry{entries: make(map[record.OutboxKind]Entry, len(entries))}
	for _, entry := range entries {
		if _, held := r.entries[entry.kind]; held {
			return nil, fmt.Errorf("%w: %s", ErrTwoDescriptors, entry.kind)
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

// UnreadableRowError carries the decoder's verdict, not a stale row or a failed effect.
// A runner that receives it leaves the stored row to its lane without settling it.
type UnreadableRowError struct {
	Verdict *record.Unreadable
}

func (e *UnreadableRowError) Error() string { return e.Verdict.String() }

// Run decodes row's payload and runs its kind's validator and, while the row is still owed, its
// executor. dropped is why the validator finished the row without the executor, and empty when
// the executor ran or the validator failed.
func (r *Registry) Run(ctx context.Context, row record.OutboxRow) (dropped string, err error) {
	payload, unreadable := record.DecodeOutboxPayload(row)
	if unreadable != nil {
		return "", &UnreadableRowError{Verdict: unreadable}
	}
	entry, held := r.entries[row.Kind]
	if !held {
		return "", fmt.Errorf("outbox row %d: %w: %s", row.ID, ErrNoDescriptor, row.Kind)
	}
	return entry.run(ctx, row, payload)
}

// Permanent says whether err, the failure of a run of row, is one its kind's retry rules say no
// retry repairs (Retry.Permanent), so the row is finished refused. It reads the refusal through a
// wait that wraps it, so a wait that let such a refusal through would end the row rather than
// retry it: a wait that must retry wraps nothing of the refusal it waits on.
func (r *Registry) Permanent(row record.OutboxRow, err error) bool {
	permanent := r.entries[row.Kind].retry.Permanent
	return err != nil && permanent != nil && permanent(err)
}

// Budgets are the GitHub budgets a row of kind spends (Retry.Budgets). The slice is the
// descriptor's own, not a copy: the caller reads it and never writes to it.
func (r *Registry) Budgets(kind record.OutboxKind) []githubrest.Budget {
	return r.entries[kind].retry.Budgets
}

// RouteWait says whether a Dispatch router's 404 for a row of kind is a wait (Retry.RouteWait).
func (r *Registry) RouteWait(kind record.OutboxKind) bool { return r.entries[kind].retry.RouteWait }
