package cistore

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// pendingRun is a GitHub Actions run of attempt 2 of suite 61001 at h, which a job of id ran as.
func pendingRun(h head, name string, id uint64) contracts.CIObservation {
	return actionsRun(h, name, id, "61001", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")
}

// noteBeforeRecord notes, on s, that job id ran in attempt 2 at h, a commit s holds no record of.
func noteBeforeRecord(t *testing.T, s *Store, h head, id uint64) {
	t.Helper()
	if err := s.WaitForCacheReady(t.Context()); err != nil {
		t.Fatalf("cache: %v", err)
	}
	if err := s.NoteJobAttempt(t.Context(), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: id, Attempt: 2}); err != nil {
		t.Fatalf("note job %d before the record: %v", id, err)
	}
}

// A re-run job's attempt noted before any record of its commit exists is kept in the commit's
// pending entry, and the record that write makes takes it in, whichever store makes the record:
// the store that took the delivery, another listener's store on the same bucket, or a store opened
// after the first one closed. A job of attempt 1 keeps no pending entry, since the rule reads
// attempt 1 as placed nowhere.
func TestAJobAttemptNotedBeforeItsRecordIsTakenInByTheRecord(t *testing.T) {
	for _, tc := range []struct {
		name   string
		writer func(t *testing.T, first *Store) *Store
	}{
		{"the same store", func(_ *testing.T, first *Store) *Store { return first }},
		{"another listener's store", func(t *testing.T, _ *Store) *Store {
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			return openStore(t, conn)
		}},
		{"a store opened after the first closed", func(t *testing.T, first *Store) *Store {
			first.StopWatch()
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			return openStore(t, conn)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			first := openStore(t, conn)
			h := head{"Example-Org", "Example-Repo", "61", fmt.Sprintf("%040x", 0x61)}
			noteBeforeRecord(t, first, h, 6102)
			if err := first.NoteJobAttempt(t.Context(), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 6103, Attempt: 1}); err != nil {
				t.Fatalf("note a job of attempt 1: %v", err)
			}
			writer := tc.writer(t, first)
			if err := writer.Record(t.Context(), pendingRun(head{"example-org", "example-repo", h.number, h.sha}, "b", 6102)); err != nil {
				t.Fatalf("record the run: %v", err)
			}
			st := getState(t, writer, "example-org", "example-repo", h.number, h.sha)
			if got := st.JobAttempts; len(got) != 1 || got[6102] != 2 {
				t.Fatalf("the record places jobs %v, want job 6102 alone, in attempt 2", got)
			}
		})
	}
}

// The pending entry of a commit holds at most pendingJobsCap jobs: a job past it is not kept, and
// one WARN line names it.
func TestAPendingEntryKeepsNoJobPastItsCap(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	var logs logtest.Buffer
	s.logger = logging.NewWithWriter("test", &logs)
	h := head{"example-org", "example-repo", "62", fmt.Sprintf("%040x", 0x62)}
	full := pendingJobs{Kind: pendingJobsKind, Owner: h.owner, Repo: h.repo, SHA: h.sha, Jobs: map[checkRunID]int{}}
	for id := range pendingJobsCap {
		full.Jobs[checkRunID(id+1)] = 2
	}
	buf, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	key := pendingJobsKey(h.owner, h.repo, h.sha)
	if _, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), key, buf); err != nil {
		t.Fatalf("fill the pending entry: %v", err)
	}
	noteBeforeRecord(t, s, h, 99_999)
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), key)
	if err != nil {
		t.Fatalf("read the pending entry: %v", err)
	}
	var kept pendingJobs
	if err := json.Unmarshal(entry.Value(), &kept); err != nil {
		t.Fatal(err)
	}
	if _, held := kept.Jobs[99_999]; held || len(kept.Jobs) != pendingJobsCap {
		t.Fatalf("the pending entry holds %d jobs, job 99999 among them %t; want %d and not it", len(kept.Jobs), held, pendingJobsCap)
	}
	if !slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
		return strings.Contains(line, "ci record dropped a pending job attempt past its cap") && strings.Contains(line, "99999")
	}) {
		t.Fatalf("no WARN line names the dropped job:\n%s", logs.String())
	}
}

// No copy keeps a row of a pending entry: DecodeState passes it by, so no reader of the bucket takes
// it for a record.
func TestAPendingEntryIsNoRecord(t *testing.T) {
	value, err := json.Marshal(pendingJobs{Kind: pendingJobsKind, Owner: "o", Repo: "r", SHA: "s", Jobs: map[checkRunID]int{1: 2}})
	if err != nil {
		t.Fatal(err)
	}
	if _, kept, err := DecodeState(kvwatch.Entry{Key: pendingJobsKey("o", "r", "s"), Value: value}); kept || err != nil {
		t.Fatalf("DecodeState of a pending entry kept %t, %v; want nothing kept and no error", kept, err)
	}
}
