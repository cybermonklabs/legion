package cistore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

type earlierListing struct {
	Runs, Dropped, Suites []contracts.CIObservation
}

func unwatchedStore(t *testing.T, conn *natsgo.Conn, c clock.Clock) *Store {
	t.Helper()
	if c == nil {
		c = clocktest.TimeoutsAtGiveUp(t, clock.Real())
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := bus.OpenKeyValue(context.Background(), conn, js, bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	s := &Store{combiners: map[string]*keyCombiner{}, gaps: map[string]chan struct{}{}, rewatched: make(chan struct{}), logger: logging.New("unwatched"), clock: c}
	s.kv = func() bus.KeyValue { return kv }
	return s
}

func writeRead(ctx context.Context, s *Store, runs []contracts.CIObservation) (bool, error) {
	if len(runs) == 0 {
		return false, nil
	}
	head := runs[0]
	for _, run := range runs[1:] {
		if run.Owner != head.Owner || run.Repo != head.Repo || run.Number != head.Number || run.SHA != head.SHA {
			return false, fmt.Errorf("a read of two heads, %s/%s#%s@%s and %s/%s#%s@%s", head.Owner, head.Repo, head.Number, head.SHA, run.Owner, run.Repo, run.Number, run.SHA)
		}
	}
	return s.update(ctx, head.Owner, head.Repo, head.Number, head.SHA, "", s.marked(byHeld, func(st *State) bool {
		changed := false
		for _, run := range runs {
			applied, _ := s.applyCheckRun(st, run)
			changed = changed || applied
		}
		return changed
	}))
}

// EarlierDispatchRead writes runs into their head's record on c as a Dispatch of an earlier release
// wrote its read of GitHub's check runs: it makes the record where none is, and gives it neither the
// webhook mark nor the repository's ids.
func EarlierDispatchRead(t *testing.T, conn *natsgo.Conn, c clock.Clock, runs ...contracts.CIObservation) (bool, error) {
	t.Helper()
	return writeRead(t.Context(), unwatchedStore(t, conn, c), runs)
}

func writeSuiteRead(ctx context.Context, s *Store, observation contracts.CIObservation) (bool, error) {
	return s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, "", s.marked(byHeld, func(st *State) bool {
		applied, _ := s.applyListedSuite(st, observation)
		return applied
	}))
}

func foldListing(s *Store, listing earlierListing) func(*State) bool {
	return func(st *State) bool {
		changed := !st.RunsWhole
		for name := range st.rowNames() {
			changed = st.keepRows(name, rowRuns(*st, name)) || changed
		}
		for _, run := range listing.Runs {
			applied, _ := s.applyCheckRun(st, run)
			changed = changed || applied
		}
		for _, run := range listing.Dropped {
			changed = noteDropped(st, run) || changed
		}
		for _, suite := range listing.Suites {
			applied, _ := s.applyListedSuite(st, suite)
			changed = changed || applied
		}
		st.RunsWhole = true
		return changed
	}
}

func writeListing(ctx context.Context, s *Store, head contracts.CIHead, listing earlierListing) (bool, error) {
	return s.update(ctx, head.Owner, head.Repo, head.Number, head.SHA, "", s.marked(byHeld, foldListing(s, listing)))
}

func writeWorkflowRuns(ctx context.Context, s *Store, head contracts.CIHead, runs []contracts.SuiteEventObservation, suites []string) (bool, error) {
	given := map[string]bool{"": true}
	for _, run := range runs {
		given[run.SuiteID] = true
	}
	return s.update(ctx, head.Owner, head.Repo, head.Number, head.SHA, "", s.marked(byHeld, func(st *State) bool {
		changed := false
		for _, run := range runs {
			applied, _ := applySuiteEvent(st, run)
			changed = changed || applied
		}
		owed := slices.Clone(suites)
		for run := range st.eachRun() {
			if run.AppID == contracts.GithubActionsAppID {
				owed = append(owed, run.SuiteID)
			}
		}
		for _, suite := range owed {
			if given[suite] || st.HoldsSuite(suite) {
				continue
			}
			if st.SuiteFacts == nil {
				st.SuiteFacts = map[string]SuiteFacts{}
			}
			facts := st.SuiteFacts[suite]
			facts.Listed = true
			st.SuiteFacts[suite] = facts
			changed = true
		}
		return changed
	}))
}

func writeEvidence(ctx context.Context, s *Store, suites []contracts.CIObservation, statuses []contracts.StatusObservation) (bool, error) {
	changed := false
	for _, suite := range suites {
		applied, err := writeSuiteRead(ctx, s, suite)
		if err != nil {
			return changed, err
		}
		changed = changed || applied
	}
	for _, status := range statuses {
		applied, err := writeStatusRead(ctx, s, status)
		if err != nil {
			return changed, err
		}
		changed = changed || applied
	}
	return changed, nil
}

func writeStatusRead(ctx context.Context, s *Store, observation contracts.StatusObservation) (bool, error) {
	return s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, observation.Context, s.marked(byHeld, func(st *State) bool {
		return s.applyStatus(st, observation)
	}))
}

func deleteRequest(ctx context.Context, s *Store, key string, revision uint64) error {
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	kv := s.kv()
	_, err := kvCall(ctx, s.logger, s.nextRewatch(), func() (struct{}, error) {
		return struct{}{}, kv.DeleteWithin(ctx, key, jetstream.LastRevision(revision))
	})
	if err != nil && !bus.IsCASConflict(err) && !errors.Is(err, natsgo.ErrKeyNotFound) {
		return err
	}
	return nil
}

func deleteReadRequest(ctx context.Context, s *Store, head contracts.CIHead, revision uint64) error {
	return deleteRequest(ctx, s, readKey(head.Owner, head.Repo, head.Number, head.SHA), revision)
}
