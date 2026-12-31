package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// RecordHeadEvidence folds a head's suites and terminal commit statuses into its record in one
// compare-and-swap, suites before statuses and each in its listing's order. If the group is too
// large, it writes the fitting evidence and any overflow marker together. If the work budget
// ends first, it writes what fits so far and reports a deadline error unless a suite overflowed.
// Invalid observations are refused individually, beside any change made by valid observations.
func (w *Writer) RecordHeadEvidence(ctx context.Context, head contracts.CIHead, suites []contracts.CIObservation, statuses []contracts.StatusObservation) (bool, error) {
	s := w.store
	pending := make([]*pendingMutation, 0, len(suites)+len(statuses))
	var invalid error
	for _, suite := range suites {
		if !evidenceOfHead(head, suite.Owner, suite.Repo, suite.Number, suite.SHA) {
			invalid = errors.Join(invalid, fmt.Errorf("cistore: suite %s of %s/%s#%s@%s is not of head %s/%s#%s@%s",
				suite.SuiteID, suite.Owner, suite.Repo, suite.Number, suite.SHA, head.Owner, head.Repo, head.Number, head.SHA))
			continue
		}
		pending = append(pending, &pendingMutation{
			suite: suite.SuiteID,
			mutate: identified(suite.Repository, s.marked(byRead, func(st *State) bool {
				applied, _ := s.applyListedSuite(st, suite)
				return applied
			})),
		})
	}
	for _, status := range statuses {
		if !evidenceOfHead(head, status.Owner, status.Repo, status.Number, status.SHA) || status.Context == "" || !contracts.TerminalStatusState(status.State) {
			invalid = errors.Join(invalid, fmt.Errorf("cistore: commit status %q in state %q of %s/%s#%s@%s not recorded for head %s/%s#%s@%s: the record keeps a status of its head in success, failure or error alone",
				status.Context, status.State, status.Owner, status.Repo, status.Number, status.SHA, head.Owner, head.Repo, head.Number, head.SHA))
			continue
		}
		pending = append(pending, &pendingMutation{
			status: status.Context,
			mutate: s.marked(byRead, func(st *State) bool { return s.applyStatus(st, status) }),
		})
	}
	if len(pending) == 0 {
		return false, invalid
	}
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	if err := s.awaitGap(ctx, Key(head.Owner, head.Repo, head.Number, head.SHA)); err != nil {
		return false, errors.Join(invalid, err)
	}
	b := batch{pending: pending, changed: make([]bool, len(pending)), fitHeadEvidence: true}
	err := s.write(ctx, State{Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA, RunsWhole: true}, &b)
	if b.created {
		s.takePendingJobs(ctx, head.Owner, head.Repo, head.Number, head.SHA)
	}
	return (err == nil || b.written) && slices.Contains(b.changed, true), errors.Join(invalid, err)
}

func evidenceOfHead(head contracts.CIHead, owner, repo, number, sha string) bool {
	return owner == head.Owner && repo == head.Repo && number == head.Number && sha == head.SHA
}

func (s *Store) atHeadEvidenceBounds(ctx context.Context, cutoff time.Time, key string, stored func() (State, error), existing bool, b *batch) (boundWrite, error) {
	var result boundWrite
	overflowed := false
	accepted := func() (State, error) {
		if result.buf == nil {
			return stored()
		}
		var st State
		err := json.Unmarshal(result.buf, &st)
		return st, err
	}
	st, err := stored()
	if err != nil {
		return boundWrite{}, err
	}
	before, generation := s.evidenceOf(st), st.Generation
	for i, item := range b.pending {
		if err := ctx.Err(); err != nil {
			return boundWrite{}, err
		}
		if (result.buf != nil || overflowed) && !s.clock.Now().Before(cutoff) {
			clear(b.changed[i:])
			if !overflowed {
				result.refused = fmt.Errorf("cistore: head %s has more evidence to record: %w", key, context.DeadlineExceeded)
			}
			break
		}
		one := batch{pending: b.pending[i : i+1], changed: b.changed[i : i+1]}
		if !one.apply(&st, true, existing) {
			continue
		}
		moved := s.rearmChangedReport(&st, before)
		buf, _, err := sealRecord(key, &st, existing && moved, generation)
		if err == nil {
			result.buf = buf
			existing = true
			before, generation = s.evidenceOf(st), st.Generation
			continue
		}
		if !errors.Is(err, bus.ErrTooLarge) {
			return boundWrite{}, err
		}
		bounded, err := s.atBounds(key, accepted, existing, &one, err, false)
		if err != nil {
			return boundWrite{}, err
		}
		if bounded.refused != nil {
			b.changed[i] = false
			overflowed = true
			result.evidenceRefusals = append(result.evidenceRefusals, evidenceRefusal{
				message: "ci record refused a check suite past its bound",
				item:    slog.String("suite", item.suite), err: bounded.refused,
			})
		}
		if bounded.buf != nil {
			result.buf = bounded.buf
			existing = true
		}
		for _, status := range bounded.refusedStatuses {
			result.evidenceRefusals = append(result.evidenceRefusals, evidenceRefusal{
				message: "ci record refused a commit status past its bound",
				item:    slog.String("context", status), err: bounded.refusedFor,
			})
		}
		result.dropped += bounded.dropped
		if bounded.droppedFor != nil {
			result.droppedFor = bounded.droppedFor
		}
		st, err = accepted()
		if err != nil {
			return boundWrite{}, err
		}
		before, generation = s.evidenceOf(st), st.Generation
	}
	if overflowed {
		result.buf, err = encodeOverflowed(&st)
		if err != nil {
			return boundWrite{}, err
		}
	}
	return result, nil
}
