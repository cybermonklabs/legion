package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var (
	ErrNoDescriptor   = errors.New("outbox kind has no descriptor")
	ErrTwoDescriptors = errors.New("outbox kind has two descriptors")
	ErrNoExecutor     = errors.New("outbox descriptor has no executor")
)

// Registry is the complete set of effects the daemon can run.
type Registry struct {
	entries   map[record.OutboxKind]Entry
	transient func(error) bool
}

// NewRegistry checks that each named kind has exactly one executor.
func NewRegistry(kinds []record.OutboxKind, transient func(error) bool, entries ...Entry) (*Registry, error) {
	r := &Registry{entries: make(map[record.OutboxKind]Entry, len(entries)), transient: transient}
	for _, entry := range entries {
		if _, exists := r.entries[entry.kind]; exists {
			return nil, fmt.Errorf("%w: %s", ErrTwoDescriptors, entry.kind)
		}
		if !entry.hasExecutor {
			return nil, fmt.Errorf("%w: %s", ErrNoExecutor, entry.kind)
		}
		r.entries[entry.kind] = entry
	}
	for _, kind := range kinds {
		if _, exists := r.entries[kind]; !exists {
			return nil, fmt.Errorf("%w: %s", ErrNoDescriptor, kind)
		}
	}
	for kind := range r.entries {
		if !slices.Contains(kinds, kind) {
			return nil, fmt.Errorf("outbox descriptor has unknown kind: %s", kind)
		}
	}
	return r, nil
}

// Run decodes the row and runs its validator and, if still owed, its executor.
func (r *Registry) Run(ctx context.Context, row record.OutboxRow) (string, error) {
	entry, ok := r.entries[row.Kind]
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrNoDescriptor, row.Kind)
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return "", fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	return entry.run(ctx, row, payload)
}

// Budgets names the GitHub budgets this kind spends.
func (r *Registry) Budgets(kind record.OutboxKind) []githubrest.Budget {
	return slices.Clone(r.entries[kind].retry.Budgets)
}

// RouteWait reports whether a missing Dispatch route leaves this kind waiting.
func (r *Registry) RouteWait(kind record.OutboxKind) bool { return r.entries[kind].retry.RouteWait }
