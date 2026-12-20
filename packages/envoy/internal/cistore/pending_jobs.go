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

// takePendingJobs places, in st, a record the write is about to make, each job the pending entry of
// its commit holds that st places in no attempt (notePending). An entry that is missing, cannot be
// read or does not decode places nothing: the record is made as it would be without it, and a read
// that failed is logged at WARN.
func (s *Store) takePendingJobs(ctx context.Context, kv bus.KeyValue, st *State) {
	key := pendingJobsKey(st.Owner, st.Repo, st.SHA)
	entry, err := kvCall(ctx, s.logger, s.nextRewatch(), func() (nats.KeyValueEntry, error) { return kv.Get(key) })
	if errors.Is(err, nats.ErrKeyNotFound) {
		return
	}
	var pending pendingJobs
	if err == nil {
		err = json.Unmarshal(entry.Value(), &pending)
	}
	if err != nil {
		s.logger.Warn("ci record made a record without its pending job attempts", slog.String("key", key), slog.String("error", err.Error()))
		return
	}
	for _, id := range slices.Sorted(maps.Keys(pending.Jobs)) {
		if _, placed := st.JobAttempts[id]; placed {
			continue
		}
		if st.JobAttempts == nil {
			st.JobAttempts = map[checkRunID]int{}
		}
		st.JobAttempts[id] = pending.Jobs[id]
	}
}
