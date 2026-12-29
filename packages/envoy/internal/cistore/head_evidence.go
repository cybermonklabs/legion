package cistore

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
)

// RecordHeadEvidence folds a head's suites and terminal commit statuses into its record in one
// compare-and-swap, suites before statuses and each in its listing's order. A size refusal writes
// nothing and returns bus.ErrTooLarge, so the caller can retry the observations individually.
// Invalid observations are refused individually, beside any change made by valid observations.
func (w *Writer) RecordHeadEvidence(ctx context.Context, head contracts.CIHead, suites []contracts.CIObservation, statuses []contracts.StatusObservation) (bool, error) {
	valid := 0
	var invalid error
	for _, suite := range suites {
		if !evidenceOfHead(head, suite.Owner, suite.Repo, suite.Number, suite.SHA) {
			invalid = errors.Join(invalid, fmt.Errorf("cistore: suite %s of %s/%s#%s@%s is not of head %s/%s#%s@%s",
				suite.SuiteID, suite.Owner, suite.Repo, suite.Number, suite.SHA, head.Owner, head.Repo, head.Number, head.SHA))
			continue
		}
		valid++
	}
	for _, status := range statuses {
		if !evidenceOfHead(head, status.Owner, status.Repo, status.Number, status.SHA) || status.Context == "" || !contracts.TerminalStatusState(status.State) {
			invalid = errors.Join(invalid, fmt.Errorf("cistore: commit status %q in state %q of %s/%s#%s@%s not recorded for head %s/%s#%s@%s: the record keeps a status of its head in success, failure or error alone",
				status.Context, status.State, status.Owner, status.Repo, status.Number, status.SHA, head.Owner, head.Repo, head.Number, head.SHA))
			continue
		}
		valid++
	}
	if valid == 0 {
		return false, invalid
	}
	s := w.store
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	mutation := pendingMutation{mutate: func(st *State) bool {
		changed := false
		for _, suite := range suites {
			if !evidenceOfHead(head, suite.Owner, suite.Repo, suite.Number, suite.SHA) {
				continue
			}
			if identified(suite.Repository, s.marked(byRead, func(st *State) bool {
				applied, _ := s.applyListedSuite(st, suite)
				return applied
			}))(st) {
				changed = true
			}
		}
		for _, status := range statuses {
			if !evidenceOfHead(head, status.Owner, status.Repo, status.Number, status.SHA) || status.Context == "" || !contracts.TerminalStatusState(status.State) {
				continue
			}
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

func evidenceOfHead(head contracts.CIHead, owner, repo, number, sha string) bool {
	return owner == head.Owner && repo == head.Repo && number == head.Number && sha == head.SHA
}
