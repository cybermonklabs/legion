package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

const pendingJobsKind = "pending-jobs"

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
	key := pendingJobsKey(job.Owner, job.Repo, job.SHA)
	id := checkRunID(job.JobID)
	unlock := s.pendingLock(key)
	defer unlock()
	var refused error
	for attempt := range pendingJobsAttempts {
		if attempt > 0 {
			if err := s.clock.Sleep(ctx, casBackoff(attempt-1)); err != nil {
				return err
			}
		}
		kv := s.kv()
		entry, err := kvCall(ctx, s.logger, s.nextRewatch(), func() (nats.KeyValueEntry, error) { return kv.GetFromLeader(ctx, key) })
		pending := pendingJobs{Kind: pendingJobsKind, Owner: job.Owner, Repo: job.Repo, SHA: job.SHA}
		var rev uint64
		switch {
		case err == nil:
			rev = entry.Revision()
			if err := json.Unmarshal(entry.Value(), &pending); err != nil {
				return fmt.Errorf("cistore: the pending jobs of %s do not decode: %w", key, err)
			}
		case errors.Is(err, nats.ErrKeyNotFound):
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
		_, err = kvCall(ctx, s.logger, s.nextRewatch(), func() (uint64, error) {
			if rev == 0 {
				return s.create(ctx, kv, key, buf, pendingJobsWriter)
			}
			return kv.UpdateWithin(ctx, key, buf, rev)
		})
		if err == nil || !bus.IsCASConflict(err) && !errors.Is(err, bus.ErrSubjectExists) && !errors.Is(err, bus.ErrWriteUnknown) {
			return err
		}
		refused = err
	}
	return fmt.Errorf("cistore: the pending jobs of %s were not noted in %d attempts: %w", key, pendingJobsAttempts, refused)
}

func (s *Store) takePendingJobs(ctx context.Context, owner, repo, number, sha string) {
	pending, err := s.readPending(ctx, owner, repo, sha)
	if err != nil {
		s.logger.Error("ci record made a record without its pending job attempts", slog.String("key", pendingJobsKey(owner, repo, sha)),
			slog.String("number", number), slog.String("error", err.Error()))
		return
	}
	if len(pending.Jobs) == 0 {
		return
	}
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
	if _, err := s.updateWith(ctx, owner, repo, number, sha,
		&pendingMutation{mutate: s.marked(byHeld, mutate), note: "pending job attempts", heldOnly: true, done: make(chan combineOutcome, 1)}); err != nil {
		s.logger.Error("ci record made a record without its pending job attempts", slog.String("key", pendingJobsKey(owner, repo, sha)),
			slog.String("number", number), slog.String("error", err.Error()))
	}
}

func (s *Store) readPending(ctx context.Context, owner, repo, sha string) (pendingJobs, error) {
	key := pendingJobsKey(owner, repo, sha)
	var err error
	for attempt := range pendingJobsAttempts {
		if attempt > 0 {
			if err := s.clock.Sleep(ctx, casBackoff(attempt-1)); err != nil {
				return pendingJobs{}, err
			}
		}
		kv := s.kv()
		var entry nats.KeyValueEntry
		entry, err = kvCall(ctx, s.logger, s.nextRewatch(), func() (nats.KeyValueEntry, error) { return kv.GetFromLeader(ctx, key) })
		if errors.Is(err, nats.ErrKeyNotFound) {
			var read bus.SubjectRead
			read, err = kvCall(ctx, s.logger, s.nextRewatch(), func() (bus.SubjectRead, error) {
				return bus.ReadSubject(ctx, s.subjectGuard(kv), "KV_"+kv.Bucket(), "$KV."+kv.Bucket()+"."+key, pendingJobsWriter)
			})
			switch {
			case errors.Is(err, bus.ErrUnreadableSubject):
				return pendingJobs{}, err
			case err != nil:
				continue
			case !read.Listed || read.Marker:
				return pendingJobs{}, nil
			}
			err = fmt.Errorf("cistore: the stream's leader holds the pending jobs of %s at sequence %d, which the read found absent", key, read.Seq)
			continue
		}
		if err != nil {
			continue
		}
		var pending pendingJobs
		if err := json.Unmarshal(entry.Value(), &pending); err != nil {
			return pendingJobs{}, fmt.Errorf("cistore: the pending jobs of %s do not decode: %w", key, err)
		}
		return pending, nil
	}
	return pendingJobs{}, err
}

func (s *Store) recordsOnLeader(ctx context.Context, owner, repo, sha string) ([]contracts.CIHead, error) {
	pattern := "*.*.*." + cievidence.Segment(sha)
	var keys []string
	for attempt := range pendingJobsAttempts {
		if attempt > 0 {
			if err := s.clock.Sleep(ctx, casBackoff(attempt-1)); err != nil {
				return nil, err
			}
		}
		kv := s.kv()
		listed, err := kvCall(ctx, s.logger, s.nextRewatch(), func() ([]string, error) {
			state, err := kv.ReadStreamState(ctx)
			eventline.APIError("Store.recordsOnLeader", "STREAM.INFO", err)
			if err != nil {
				return nil, err
			}
			return kv.StoredKeys(ctx, pattern, state.LastSeq)
		})
		if err == nil {
			keys = listed
			break
		}
		if !errors.Is(err, bus.ErrKeyListBehind) || attempt == pendingJobsAttempts-1 {
			return nil, err
		}
	}
	var heads []contracts.CIHead
	for _, key := range keys {
		tokens := strings.Split(key, ".")
		if len(tokens) != 4 || !strings.HasPrefix(tokens[2], "pr") ||
			!strings.EqualFold(tokens[0], cievidence.Segment(owner)) || !strings.EqualFold(tokens[1], cievidence.Segment(repo)) {
			continue
		}
		kv := s.kv()
		entry, err := kvCall(ctx, s.logger, s.nextRewatch(), func() (nats.KeyValueEntry, error) { return kvwatch.ReadListed(ctx, kv, key) })
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		st, kept, err := DecodeState(kvwatch.Entry{Key: key, Value: entry.Value()})
		if err != nil || !kept || !strings.EqualFold(st.Owner, owner) || !strings.EqualFold(st.Repo, repo) || st.SHA != sha {
			continue
		}
		heads = append(heads, contracts.CIHead{Owner: st.Owner, Repo: st.Repo, Number: st.Number, SHA: st.SHA})
	}
	return heads, nil
}
