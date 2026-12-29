package cistore

import (
	"cmp"
	"context"
	"encoding/json"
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

var errStreamChanged = errors.New("the CI bucket was created again since the verify request or stop was read")

type listedVerifyRequest struct {
	Head     contracts.CIHead
	Revision uint64
	Episode  uint64
	ClaimID  string
	Stream   int64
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
	s := &Store{combiners: map[string]*keyCombiner{}, rewatched: make(chan struct{}), logger: logging.New("unwatched"), clock: c}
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
			if applied, _ := s.applyCheckRun(st, run); applied {
				changed = true
			}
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
		applied, _ := s.applySuite(st, observation)
		return applied
	}))
}

func writeStatusRead(ctx context.Context, s *Store, observation contracts.StatusObservation) (bool, error) {
	return s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, observation.Context, s.marked(byHeld, func(st *State) bool {
		return s.applyStatus(st, observation)
	}))
}

func sameRecordStream(ctx context.Context, s *Store, kv bus.KeyValue, stream int64) error {
	read, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	state, err := kv.ReadStreamState(read)
	if err != nil {
		return err
	}
	if state.Created.UnixNano() != stream {
		return errStreamChanged
	}
	return nil
}

func casHead(ctx context.Context, s *Store, kv bus.KeyValue, head contracts.CIHead, apply func(st *State) (bool, error)) (State, uint64, bool, error) {
	update := func(key string, value []byte, last uint64) (uint64, error) {
		write, cancel := s.clock.WithTimeout(ctx, RecordWait)
		defer cancel()
		return kv.UpdateWithin(write, key, value, last)
	}
	return s.casRecord(ctx, kv, Key(head.Owner, head.Repo, head.Number, head.SHA), update, apply)
}

func writeAnswer(ctx context.Context, s *Store, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	if err := sameRecordStream(ctx, s, s.kv(), stream); err != nil {
		return false, err
	}
	return s.update(ctx, head.Owner, head.Repo, head.Number, head.SHA, "", func(st *State) bool {
		if len(st.Checks) == 0 && len(st.Suites) == 0 && len(st.Statuses) == 0 {
			return false
		}
		if st.VerifiedStream == stream && revision <= st.VerifiedRev {
			return false
		}
		st.VerifiedRev, st.VerifiedStream = revision, stream
		return true
	})
}

func writeHold(ctx context.Context, s *Store, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	kv := s.kv()
	if err := sameRecordStream(ctx, s, kv, stream); err != nil {
		return false, err
	}
	at := s.clock.Now().UnixMilli()
	_, _, marked, err := casHead(ctx, s, kv, head, func(st *State) (bool, error) {
		if st.VerifyHeldStream == stream && (revision < st.VerifyHeldRev || (revision == st.VerifyHeldRev && at == st.VerifyHeldAt)) {
			return false, nil
		}
		st.VerifyHeldRev, st.VerifyHeldStream, st.VerifyHeldAt = revision, stream, at
		return true, nil
	})
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return false, nil
	}
	return marked, err
}

func writeStop(ctx context.Context, s *Store, request listedVerifyRequest) (bool, uint64, error) {
	kv := s.kv()
	if err := sameRecordStream(ctx, s, kv, request.Stream); err != nil {
		return false, 0, err
	}
	if request.ClaimID == "" {
		return false, 0, nil
	}
	_, revision, stopped, err := casHead(ctx, s, kv, request.Head, func(state *State) (bool, error) {
		claim := state.Claim
		switch {
		case state.SettledEmitted, state.VerifiedStream == request.Stream && state.VerifiedRev >= request.Revision,
			state.Generation > request.Episode, claim == nil, !claim.Verify, claim.Generation != request.Episode,
			state.Generation != request.Episode, claim.ID != request.ClaimID:
			return false, nil
		}
		stopEpisode(state)
		return true, nil
	})
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return false, 0, nil
	}
	if err != nil || !stopped {
		return false, 0, err
	}
	return true, revision, nil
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

func deleteVerifyRequest(ctx context.Context, s *Store, head contracts.CIHead, revision uint64) error {
	return deleteRequest(ctx, s, verifyKey(head.Owner, head.Repo, head.Number, head.SHA), revision)
}

func deleteReadRequest(ctx context.Context, s *Store, head contracts.CIHead, revision uint64) error {
	return deleteRequest(ctx, s, readKey(head.Owner, head.Repo, head.Number, head.SHA), revision)
}

func listVerifyRequests(ctx context.Context, s *Store) ([]listedVerifyRequest, error) {
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	kv := s.kv()
	stream, err := streamIdentity(ctx, kv)
	if err != nil {
		return nil, err
	}
	watcher, err := kv.WatchKeys(ctx, verifyKeyPrefix+".*.*.*.*", jetstream.IgnoreDeletes())
	if err != nil {
		return nil, err
	}
	var requests []listedVerifyRequest
	for entry := range watcher.Updates() {
		if entry == nil {
			_ = watcher.Stop()
			go bus.DrainWatcher(watcher)
			slices.SortFunc(requests, func(a, b listedVerifyRequest) int { return cmp.Compare(a.Revision, b.Revision) })
			return requests, nil
		}
		var request verifyRequest
		if json.Unmarshal(entry.Value(), &request) != nil || entry.Key() != verifyKey(request.Owner, request.Repo, request.Number, request.SHA) {
			continue
		}
		requests = append(requests, listedVerifyRequest{
			Head:     contracts.CIHead{Owner: request.Owner, Repo: request.Repo, Number: request.Number, SHA: request.SHA},
			Revision: entry.Revision(),
			Episode:  request.Generation,
			ClaimID:  request.ClaimID,
			Stream:   stream,
		})
	}
	return nil, fmt.Errorf("the watch of the verify requests ended before it delivered them all: %w", ctx.Err())
}
