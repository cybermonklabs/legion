package outbox

import (
	"errors"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// Class is the outcome of an unsuccessful effect.
type Class uint8

const (
	Retryable Class = iota + 1
	Waiting
	Permanent
)

// Classify preserves waits and kind-specific permanent refusals before counting failures.
func (r *Registry) Classify(row record.OutboxRow, err error) Class {
	if errors.Is(err, wait.ErrWaiting) {
		return Waiting
	}
	if permanent := r.entries[row.Kind].retry.Permanent; permanent != nil && permanent(err) {
		return Permanent
	}
	if r.transient != nil && r.transient(err) {
		return Waiting
	}
	return Retryable
}
