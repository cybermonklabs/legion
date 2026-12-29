package cistore

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
)

// RecordHeadStatuses folds a head's terminal commit statuses into its record in one
// compare-and-swap, in their listing's order. A size refusal writes nothing and returns
// bus.ErrTooLarge, so the caller can retry the statuses individually.
// Invalid statuses are refused individually, beside any change made by valid ones.
func (w *Writer) RecordHeadStatuses(ctx context.Context, head contracts.CIHead, statuses []contracts.StatusObservation) (bool, error) {
	valid := make([]contracts.StatusObservation, 0, len(statuses))
	var invalid error
	for _, status := range statuses {
		of := contracts.CIHead{Owner: status.Owner, Repo: status.Repo, Number: status.Number, SHA: status.SHA}
		if of != head || status.Context == "" || !contracts.TerminalStatusState(status.State) {
			invalid = errors.Join(invalid, fmt.Errorf("cistore: commit status %q in state %q of %s/%s#%s@%s not recorded for head %s/%s#%s@%s: the record keeps a status of its head in success, failure or error alone",
				status.Context, status.State, status.Owner, status.Repo, status.Number, status.SHA, head.Owner, head.Repo, head.Number, head.SHA))
			continue
		}
		valid = append(valid, status)
	}
	if len(valid) == 0 {
		return false, invalid
	}
	s := w.store
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	mutation := pendingMutation{mutate: func(st *State) bool {
		changed := false
		for _, status := range valid {
			if s.marked(byRead, func(st *State) bool { return s.applyStatus(st, status) })(st) {
				changed = true
			}
		}
		return changed
	}}
	b := batch{pending: []*pendingMutation{&mutation}, changed: make([]bool, 1), strictBounds: true}
	err := s.write(ctx, State{Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA, RunsWhole: true}, &b)
	if b.created {
		s.takePendingJobs(ctx, head.Owner, head.Repo, head.Number, head.SHA)
	}
	if invalid == nil {
		return err == nil && b.changed[0], err
	}
	return err == nil && b.changed[0], errors.Join(invalid, err)
}
