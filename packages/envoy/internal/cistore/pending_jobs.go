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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// pendingJobsKind marks the entry of the CI bucket that holds, for one commit the store held no
// record of, the attempt of each re-run job a workflow_job delivery named (pendingJobs). No record
// decodes from it (DecodeState), so every copy of the bucket and every reader of its watch passes it
// by. It expires with the bucket's MaxAge, the lifetime of a record.
const pendingJobsKind = "pending-jobs"

// pendingJobsCap is how many jobs the pending entry of one commit holds at most; a job past it is
// not kept, with one WARN line naming it (notePending).
const pendingJobsCap = 1000

// pendingJobsAttempts is how many times one write of a commit's pending entry is tried against
// another replica's writes of it (notePending).
const pendingJobsAttempts = 20

// pendingLock takes this process's lock of the pending entry key, and answers the call that gives
// it up: every job of one head reaches one listener, so without it they race each other for the
// entry and lose (notePending). The map holds one mutex per key for the life of the process; a
// key is a commit of a head this listener took a re-run job of before any record of it.
func (s *Store) pendingLock(key string) func() {
	held, _ := s.pendingJobs.LoadOrStore(key, &sync.Mutex{})
	mu := held.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// pendingJobs is the pending entry of one commit (pendingJobsKind): the attempt each job ran in,
// under its id.
type pendingJobs struct {
	Kind  string             `json:"kind"`
	Owner string             `json:"owner"`
	Repo  string             `json:"repo"`
	SHA   string             `json:"sha"`
	Jobs  map[checkRunID]int `json:"jobs"`
}

// pendingJobsKey is the key of the pending entry of owner/repo's commit sha: the repository
// case-folded as GitHub reads it, as the commit index keys a commit (commitKey), and a third
// segment, jobs, that no record key holds, since a record's third segment begins pr (Key).
func pendingJobsKey(owner, repo, sha string) string {
	return cievidence.Segment(strings.ToLower(owner)) + "." + cievidence.Segment(strings.ToLower(repo)) + ".jobs." + cievidence.Segment(sha)
}

// notePending keeps job's attempt in the pending entry of its commit, for a record of that commit
// the bucket does not hold yet: the write that makes such a record takes the entry's attempts in
// (takePendingJobs), so a re-run job all of whose deliveries came before the record is still placed,
// whichever listener makes the record and across a restart. A job the entry already holds in that
// attempt is no write, and a job past pendingJobsCap is not kept, with one WARN line naming it.
//
// One commit's entry is written by one goroutine of this process at a time (pendingLock), since
// every job of a head arrives at the same listener and they would otherwise race each other for
// it: at ten times the busiest hour, 1,185 of 671,975 workflow_job deliveries were answered 503
// for lost races before this lock. Each try reads the entry from the stream's leader, as a held
// write reads a record it may not find (write): a read of a follower of a three-copy bucket can
// answer a revision the leader has moved past, whose compare-and-swap then loses to nobody, which
// left 2 of 139,817 deliveries answered 503 at the busiest hour's rate. A race another replica
// wins is tried again, up to pendingJobsAttempts times, each after a CAS backoff.
func (s *Store) notePending(ctx context.Context, job contracts.JobAttempt) error {
	key := pendingJobsKey(job.Owner, job.Repo, job.SHA)
	id := checkRunID(job.JobID)
	unlock := s.pendingLock(key)
	defer unlock()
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
				return kv.CreateWithin(ctx, key, buf)
			}
			return kv.UpdateWithin(ctx, key, buf, rev)
		})
		if err == nil || !bus.IsCASConflict(err) {
			return err
		}
	}
	return fmt.Errorf("cistore: the pending jobs of %s lost every race for the entry", key)
}

// takePendingJobs writes, onto the record of owner/repo#number at sha that this store's write has
// just made, the attempts the commit's pending entry holds of jobs the record places in no attempt
// (notePending), as a note: at the record's bound it gives way (atBounds). It reads the entry from
// the stream's leader after the record exists, so an entry a NoteJobAttempt wrote while the write
// ran is read too, and that NoteJobAttempt, finding the record on the leader, writes the note
// itself where the entry was written after this read (recordsOnLeader). A read that fails is tried
// again, pendingJobsAttempts times in all, and then logged at ERROR: the record stands without the
// attempts, and its suite is held short until a repair answer places its runs.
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

// readPending is the pending entry of owner/repo's commit sha as the stream's leader holds it, and
// an entry with no jobs where it holds none. A read that fails for another cause is tried again,
// pendingJobsAttempts times in all, each after a CAS backoff.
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
			return pendingJobs{}, nil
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

// recordsOnLeader is the head of every record of owner/repo's commit sha the stream's leader holds,
// the repository matched as GitHub matches it, case folded: NoteJobAttempt writes its note onto
// each once it has kept the note in the commit's pending entry, which closes the window where a
// record made while it ran neither took the entry in (takePendingJobs) nor was in the store's copy.
// A list from a copy behind the leader (bus.ErrKeyListBehind) is asked again, pendingJobsAttempts
// times in all.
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
		if tokens := strings.Split(key, "."); len(tokens) != 4 || !strings.HasPrefix(tokens[2], "pr") {
			continue
		}
		kv := s.kv()
		entry, err := kvCall(ctx, s.logger, s.nextRewatch(), func() (nats.KeyValueEntry, error) { return kv.GetFromLeader(ctx, key) })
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
