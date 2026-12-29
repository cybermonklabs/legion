package cistore

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func pendingRun(h head, name string, id uint64) contracts.CIObservation {
	return actionsRun(h, name, id, "61001", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")
}

func noteBeforeRecord(t *testing.T, s *Store, h head, id uint64) {
	t.Helper()
	if err := s.WaitForCacheReady(t.Context()); err != nil {
		t.Fatalf("cache: %v", err)
	}
	if decision, err := s.NoteJobAttempt(t.Context(), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: id, Attempt: 2}); err != nil || decision != "" {
		t.Fatalf("note job %d before the record: decision %q, error %v, want pending-only staging with no contribution", id, decision, err)
	}
}

// A re-run job's attempt noted before any record of its commit exists is kept in the commit's
// pending entry, and the record that write makes takes it in, whichever store makes the record:
// the store that took the delivery, another listener's store on the same bucket, or a store opened
// after the first one closed. A job of attempt 1 keeps no pending entry, since the rule reads
// attempt 1 as placed nowhere.
func TestAJobAttemptNotedBeforeItsRecordIsTakenInByTheRecord(t *testing.T) {
	t.Parallel()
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
			if decision, err := first.NoteJobAttempt(t.Context(), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 6103, Attempt: 1}); err != nil || decision != "" {
				t.Fatalf("note a job of attempt 1: decision %q, error %v, want no contribution", decision, err)
			}
			writer := tc.writer(t, first)
			if _, err := writer.Record(t.Context(), pendingRun(head{"example-org", "example-repo", h.number, h.sha}, "b", 6102)); err != nil {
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
	t.Parallel()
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
	t.Parallel()
	value, err := json.Marshal(pendingJobs{Kind: pendingJobsKind, Owner: "o", Repo: "r", SHA: "s", Jobs: map[checkRunID]int{1: 2}})
	if err != nil {
		t.Fatal(err)
	}
	if _, kept, err := DecodeState(kvwatch.Entry{Key: pendingJobsKey("o", "r", "s"), Value: value}); kept || err != nil {
		t.Fatalf("DecodeState of a pending entry kept %t, %v; want nothing kept and no error", kept, err)
	}
}

// A re-run job's attempt that another listener notes while a write is making the record of its
// commit, after that write read the bucket and before its create, is placed on the record: the
// other listener finds no record anywhere and keeps the note in the pending entry, and the record,
// once made, reads the entry from the leader and takes it in.
func TestAJobAttemptNotedWhileItsRecordIsMadeIsPlaced(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	writer := openStore(t, conn)
	other := openStore(t, conn)
	h := head{"example-org", "example-repo", "63", fmt.Sprintf("%040x", 0x63)}
	for _, s := range []*Store{writer, other} {
		if err := s.WaitForCacheReady(t.Context()); err != nil {
			t.Fatalf("cache: %v", err)
		}
	}
	var once sync.Once
	writer.casHook = func(key string) {
		if key != h.key() {
			return
		}
		once.Do(func() {
			if _, err := other.NoteJobAttempt(t.Context(), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 6302, Attempt: 2}); err != nil {
				t.Errorf("note job 6302 while the record is made: %v", err)
			}
		})
	}
	if _, err := writer.Record(t.Context(), pendingRun(h, "b", 6302)); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	if got := getState(t, writer, h.owner, h.repo, h.number, h.sha).JobAttempts[6302]; got != 2 {
		t.Fatalf("the record places job 6302 in attempt %d, want 2", got)
	}
}

// A re-run job's attempt that a listener notes after another listener made the record of its
// commit, while its own copy has not seen that record yet, is placed on the record: it finds the
// record on the stream's leader once it kept the note in the pending entry. The noting store's copy
// is stopped before the record is made, so it never sees it.
func TestAJobAttemptNotedBeforeTheCopySeesItsRecordIsPlaced(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	writer := openStore(t, conn)
	lagging := openStore(t, conn)
	h := head{"example-org", "example-repo", "65", fmt.Sprintf("%040x", 0x65)}
	for _, s := range []*Store{writer, lagging} {
		if err := s.WaitForCacheReady(t.Context()); err != nil {
			t.Fatalf("cache: %v", err)
		}
	}
	lagging.StopWatch()
	if _, err := writer.Record(t.Context(), pendingRun(h, "b", 6502)); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	if heads := lagging.heldHeads(h.owner, h.repo, h.sha); len(heads) != 0 {
		t.Fatalf("the stopped copy holds %v, want no record: the test needs a copy that has not seen it", heads)
	}
	if decision, err := lagging.NoteJobAttempt(t.Context(), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 6502, Attempt: 2}); err != nil || decision != DecisionTransition {
		t.Fatalf("note job 6502 from the lagging store: decision %q, error %v, want a head change", decision, err)
	}
	if got := getState(t, writer, h.owner, h.repo, h.number, h.sha).JobAttempts[6502]; got != 2 {
		t.Fatalf("the record places job 6502 in attempt %d, want 2", got)
	}
}

func TestAJobAttemptGoesPastAnUnreadRecordBeforeTheCopySeesItsRecords(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	writer := openStore(t, conn)
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	lagging := openStore(t, testnats.Connect(t, unread.URL()))
	lagging.StopWatch()
	first := head{"example-org", "example-repo", "66", fmt.Sprintf("%040x", 0x66)}
	second := head{first.owner, first.repo, "67", first.sha}
	for _, h := range []head{first, second} {
		if _, err := writer.Record(t.Context(), pendingRun(h, "b", 6602)); err != nil {
			t.Fatal(err)
		}
	}
	if heads := lagging.heldHeads(first.owner, first.repo, first.sha); len(heads) != 0 {
		t.Fatalf("the stopped copy holds %v, want no record", heads)
	}
	beforeFirst := leaderStoredRecord(t, writer, first.key())
	beforeSecond := leaderStoredRecord(t, writer, second.key())
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, first.key()), -1)
	job := contracts.JobAttempt{Owner: first.owner, Repo: first.repo, SHA: first.sha, JobID: 6602, Attempt: 2}
	decision, err := lagging.NoteJobAttempt(testwait.Context(t), job)
	if !errors.Is(err, bus.ErrUnreadableSubject) || decision != DecisionTransition {
		t.Errorf("the lagging note = %q (%v), want the healthy head's transition and the unread error", decision, err)
	}
	healthy := leaderStoredRecord(t, writer, second.key())
	if healthy.state.JobAttempts[6602] != 2 || healthy.revision <= beforeSecond.revision {
		t.Errorf("the healthy record has attempt %d at revision %d, want attempt 2 at a newer revision", healthy.state.JobAttempts[6602], healthy.revision)
	}
	if firstNow := leaderStoredRecord(t, writer, first.key()); firstNow.revision != beforeFirst.revision {
		t.Fatal("the unread record changed")
	}
	unread.Heal()
	if _, err := lagging.NoteJobAttempt(testwait.Context(t), job); err != nil {
		t.Fatal(err)
	}
	if firstNow := leaderStoredRecord(t, writer, first.key()); firstNow.state.JobAttempts[6602] != 2 || firstNow.revision <= beforeFirst.revision {
		t.Fatal("the healed first record did not take the note")
	}
	if secondNow := leaderStoredRecord(t, writer, second.key()); secondNow.revision != healthy.revision {
		t.Fatal("redelivery wrote the healthy record again")
	}
}

func TestUnreadPendingJobsAreNotMissingOrReplaced(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	writer := openStore(t, conn)
	h := head{"example-org", "example-repo", "68", fmt.Sprintf("%040x", 0x68)}
	job := contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 6802, Attempt: 2}
	if err := writer.notePending(testwait.Context(t), job); err != nil {
		t.Fatal(err)
	}
	key := pendingJobsKey(h.owner, h.repo, h.sha)
	before, err := writer.kv().GetFromLeader(testwait.Context(t), key)
	if err != nil {
		t.Fatal(err)
	}
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	store, writes := wrapStore(t, testnats.Connect(t, unread.URL()), 0)
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, key), -1)
	if pending, err := store.readPending(testwait.Context(t), h.owner, h.repo, h.sha); !errors.Is(err, bus.ErrUnreadableSubject) || len(pending.Jobs) != 0 {
		t.Errorf("the unread pending entry = %+v (%v), want no usable jobs and ErrUnreadableSubject", pending, err)
	}
	job.JobID++
	if err := store.notePending(testwait.Context(t), job); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Errorf("the note onto the unread pending entry = %v, want ErrUnreadableSubject", err)
	}
	if got := writes.writeCalls(); got != 0 {
		t.Errorf("the unread pending entry attempted %d mutations", got)
	}
	after, err := writer.kv().GetFromLeader(testwait.Context(t), key)
	if err != nil || after.Revision() != before.Revision() {
		t.Fatalf("the unread pending entry changed: %v", err)
	}
	unread.Heal()
	if err := store.notePending(testwait.Context(t), job); err != nil {
		t.Fatal(err)
	}
	pending, err := store.readPending(testwait.Context(t), h.owner, h.repo, h.sha)
	if err != nil || pending.Jobs[6802] != 2 || pending.Jobs[6803] != 2 {
		t.Errorf("the healed pending entry = %+v (%v), want both attempts", pending, err)
	}
}

// Pending job attempts that would take a new record past its bound give way as a note does: the
// record is made without them, not marked overflowed, and one WARN line names them.
func TestPendingJobAttemptsPastTheBoundGiveWay(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	var logs logtest.Buffer
	s.logger = logging.NewWithWriter("test", &logs)
	h := head{"example-org", "example-repo", "64", fmt.Sprintf("%040x", 0x64)}
	huge := pendingJobs{Kind: pendingJobsKind, Owner: h.owner, Repo: h.repo, SHA: h.sha, Jobs: map[checkRunID]int{}}
	for id := range 40_000 {
		huge.Jobs[checkRunID(95_000_000_000+id)] = 2
	}
	buf, err := json.Marshal(huge)
	if err != nil {
		t.Fatal(err)
	}
	if len(buf) <= maxRecordBytes {
		t.Fatalf("the pending entry is %d bytes, within the record's %d-byte bound; the test needs it past", len(buf), maxRecordBytes)
	}
	if _, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), pendingJobsKey(h.owner, h.repo, h.sha), buf); err != nil {
		t.Fatalf("fill the pending entry: %v", err)
	}
	if _, err := s.Record(t.Context(), pendingRun(h, "b", 6402)); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if st.Overflowed || len(st.JobAttempts) != 0 || len(st.Checks) != 1 {
		t.Fatalf("the new record is overflowed %t with %d job attempts and %d checks, want it made whole without the attempts", st.Overflowed, len(st.JobAttempts), len(st.Checks))
	}
	assertWarning(t, &logs, "ci record refused a note past its bound", h, map[string]any{"note": "pending job attempts"})
}
