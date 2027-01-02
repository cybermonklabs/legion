package cistore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

const pendingJobsKind = "pending-jobs"

const pendingJobsNote = "pending job attempts"

const pendingJobsCap = 1000

const pendingJobsAttempts = 20

func (s *Store) pendingLock(key string) func() {
	held, _ := s.pendingJobs.LoadOrStore(key, &sync.Mutex{})
	mu := held.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

type pendingJobs struct {
	Kind  string             `json:"kind"`
	Owner string             `json:"owner"`
	Repo  string             `json:"repo"`
	SHA   string             `json:"sha"`
	Jobs  map[checkRunID]int `json:"jobs"`
}

func pendingJobsKey(owner, repo, sha string) string {
	return cievidence.Segment(strings.ToLower(owner)) + "." + cievidence.Segment(strings.ToLower(repo)) + ".jobs." + cievidence.Segment(sha)
}

func (s *Store) notePending(ctx context.Context, job contracts.JobAttempt) error {
	deadline := s.clock.Now().Add(recordBudget)
	for attempt := 0; ; attempt++ {
		err := s.tryNotePending(ctx, job)
		if !IsConnectionDown(err) && !errors.Is(err, errKVRewatched) || s.clock.Now().After(deadline) {
			return err
		}
		if !s.reconnected(ctx, deadline, err) && s.clock.Sleep(ctx, casBackoff(attempt)) != nil || s.clock.Now().After(deadline) {
			return err
		}
	}
}

func (s *Store) tryNotePending(ctx context.Context, job contracts.JobAttempt) error {
	ctx = bus.ShareLeaderAsks(ctx)
	key := pendingJobsKey(job.Owner, job.Repo, job.SHA)
	id := checkRunID(job.JobID)
	unlock := s.pendingLock(key)
	defer unlock()
	for attempt := 0; attempt < pendingJobsAttempts; {
		if attempt > 0 {
			if err := s.clock.Sleep(ctx, casBackoff(attempt-1)); err != nil {
				return err
			}
		}
		rewatched, kv := s.currentHandle()
		entry, err := lockedCall(ctx, s, rewatched, kv, func() (nats.KeyValueEntry, error) { return kv.GetListedFromLeader(ctx, key) })
		pending := pendingJobs{Kind: pendingJobsKind, Owner: job.Owner, Repo: job.Repo, SHA: job.SHA}
		var rev uint64
		switch {
		case err == nil:
			rev = entry.Revision()
			if err := json.Unmarshal(entry.Value(), &pending); err != nil {
				return fmt.Errorf("cistore: the pending jobs of %s do not decode: %w", key, err)
			}
		case errors.Is(err, nats.ErrKeyNotFound):
		case errors.Is(err, errKVRewatched):
			continue
		default:
			return err
		}
		if pending.Jobs[id] == job.Attempt {
			return nil
		}
		if _, held := pending.Jobs[id]; !held && len(pending.Jobs) >= pendingJobsCap {
			s.logger.Warn("ci record dropped a pending job attempt past its cap", slog.String("owner", job.Owner), slog.String("repo", job.Repo),
				slog.String("sha", job.SHA), slog.Uint64("job", job.JobID), slog.Int("attempt", job.Attempt), slog.Int("cap", pendingJobsCap))
			return nil
		}
		if pending.Jobs == nil {
			pending.Jobs = map[checkRunID]int{}
		}
		pending.Jobs[id] = job.Attempt
		buf, err := json.Marshal(pending)
		if err != nil {
			return err
		}
		s.testHooks.beforeSwap(key)
		_, err = lockedCall(ctx, s, rewatched, kv, func() (uint64, error) {
			if rev == 0 {
				return kv.CreateWithin(ctx, key, buf)
			}
			return kv.UpdateWithin(ctx, key, buf, rev)
		})
		if errors.Is(err, errKVRewatched) {
			continue
		}
		if err == nil || !bus.IsCASConflict(err) {
			return err
		}
		attempt++
	}
	return fmt.Errorf("cistore: the pending jobs of %s lost every race for the entry", key)
}

func (s *Store) takePendingJobs(ctx context.Context, owner, repo, number, sha string) (lost error) {
	ctx, cancel := s.clock.WithTimeout(context.WithoutCancel(ctx), RecordWait)
	defer cancel()
	pending, err := s.readPending(ctx, owner, repo, sha)
	if err == nil && len(pending.Jobs) > 0 {
		mutate := func(st *State) bool {
			changed := false
			for _, id := range slices.Sorted(maps.Keys(pending.Jobs)) {
				if _, placed := st.JobAttempts[id]; placed {
					continue
				}
				if st.JobAttempts == nil {
					st.JobAttempts = map[checkRunID]int{}
				}
				st.JobAttempts[id] = pending.Jobs[id]
				changed = true
			}
			return changed
		}
		_, err = s.updateWith(ctx, owner, repo, number, sha,
			&pendingMutation{mutate: s.marked(byHeld, mutate), note: pendingJobsNote, heldOnly: true, done: make(chan combineOutcome, 1)})
	}
	if err == nil {
		return nil
	}
	s.logger.Error("ci record did not take in the pending job attempts of its commit", slog.String("key", pendingJobsKey(owner, repo, sha)),
		slog.String("number", number), slog.String("error", err.Error()))
	if IsConnectionDown(err) {
		return err
	}
	return nil
}

func (s *Store) readPending(ctx context.Context, owner, repo, sha string) (pendingJobs, error) {
	ctx = bus.ShareLeaderAsks(ctx)
	key := pendingJobsKey(owner, repo, sha)
	for tries := 0; ; {
		rewatched, kv := s.currentHandle()
		entry, err := kvCall(ctx, s.logger, rewatched, func() (nats.KeyValueEntry, error) {
			return underLock(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.GetListedFromLeader(ctx, key) })
		})
		if err == nil {
			var pending pendingJobs
			if err := json.Unmarshal(entry.Value(), &pending); err != nil {
				return pendingJobs{}, fmt.Errorf("cistore: the pending jobs of %s do not decode: %w", key, err)
			}
			return pending, nil
		}
		if errors.Is(err, nats.ErrKeyNotFound) {
			return pendingJobs{}, nil
		}
		if errors.Is(err, bus.ErrUnreadableSubject) || IsConnectionDown(err) && bus.LockHeld(ctx) {
			return pendingJobs{}, err
		}
		pause := recordBackoffCap
		if !errors.Is(err, bus.ErrReconnecting) {
			if tries++; tries == pendingJobsAttempts {
				return pendingJobs{}, err
			}
			pause = casBackoff(tries - 1)
		}
		if ended := s.clock.Sleep(ctx, pause); ended != nil {
			return pendingJobs{}, fmt.Errorf("%w: %w", err, ended)
		}
	}
}

func (s *Store) recordsOnLeader(ctx context.Context, reads *bucketReads, owner, repo, sha string) (heads []contracts.CIHead, unread, err error) {
	ctx = bus.ShareLeaderAsks(ctx)
	pattern := "*.*.*." + cievidence.Segment(sha)
	type keysOfBucket struct {
		keys []string
		made time.Time
	}
	var listed keysOfBucket
	for attempt := range pendingJobsAttempts {
		if attempt > 0 {
			if err := s.clock.Sleep(ctx, casBackoff(attempt-1)); err != nil {
				return nil, nil, err
			}
		}
		listed, err = readAcrossRewatches(ctx, reads, func(kv bus.KeyValue) (keysOfBucket, error) {
			state, err := kv.ReadStreamState(ctx)
			eventline.APIError("Store.recordsOnLeader", "STREAM.INFO", err)
			if err != nil {
				return keysOfBucket{}, err
			}
			keys, err := kv.StoredKeys(ctx, pattern, state.LastSeq)
			return keysOfBucket{keys: keys, made: state.Created}, err
		})
		if err == nil {
			break
		}
		if !errors.Is(err, bus.ErrKeyListBehind) || attempt == pendingJobsAttempts-1 {
			return nil, nil, err
		}
	}
	// The bucket can be made anew with no rewatch, and the pending entry that the caller wrote is then gone.
	if !reads.made.IsZero() && !listed.made.Equal(reads.made) {
		return nil, nil, errKVRewatched
	}
	reads.made = listed.made
	for _, key := range listed.keys {
		tokens := strings.Split(key, ".")
		if len(tokens) != 4 || !strings.HasPrefix(tokens[2], "pr") ||
			!strings.EqualFold(tokens[0], cievidence.Segment(owner)) || !strings.EqualFold(tokens[1], cievidence.Segment(repo)) {
			continue
		}
		entry, err := readAcrossRewatches(ctx, reads, func(kv bus.KeyValue) (nats.KeyValueEntry, error) { return kv.GetListedFromLeader(ctx, key) })
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if errors.Is(err, bus.ErrUnreadableSubject) {
			unread = cmp.Or(unread, err)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		st, kept, err := DecodeState(kvwatch.Entry{Key: key, Value: entry.Value()})
		if err != nil {
			s.logger.Warn("ci record of the event's commit does not decode, so this event is not written onto it", slog.String("key", key), slog.String("error", err.Error()))
			continue
		}
		if !kept || !strings.EqualFold(st.Owner, owner) || !strings.EqualFold(st.Repo, repo) || st.SHA != sha {
			continue
		}
		heads = append(heads, contracts.CIHead{Owner: st.Owner, Repo: st.Repo, Number: st.Number, SHA: st.SHA})
	}
	return heads, unread, nil
}
