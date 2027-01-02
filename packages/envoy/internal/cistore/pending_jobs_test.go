//go:build testhooks

package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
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
	writer.testHooks.casHook = func(key string) {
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

func TestARecordWhoseCreateLostItsAnswerTakesInItsPendingAttempts(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	writer := openStore(t, conn)
	h := head{"example-org", "example-repo", "68", fmt.Sprintf("%040x", 0x68)}
	noteBeforeRecord(t, writer, h, 6802)
	var landed sync.Once
	writer.testHooks.casHook = func(key string) {
		if key != h.key() {
			return
		}
		landed.Do(func() {
			buf, err := encodeRecord(&State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, RunsWhole: true})
			if err == nil {
				_, err = writer.kv().Create(key, buf)
			}
			if err != nil {
				t.Errorf("land the create whose answer is lost: %v", err)
			}
		})
	}
	if _, err := writer.Record(t.Context(), pendingRun(h, "b", 6802)); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	if got := getState(t, writer, h.owner, h.repo, h.number, h.sha).JobAttempts[6802]; got != 2 {
		t.Fatalf("the record places job 6802 in attempt %d, want 2 from the pending entry", got)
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

type overtakenCreate struct {
	jetstream.KeyValue
	key      string
	overtake func()
	refused  error
}

func (kv *overtakenCreate) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if key != kv.key || revision != 0 {
		return kv.KeyValue.Update(ctx, key, value, revision)
	}
	kv.overtake()
	written, err := kv.KeyValue.Update(ctx, key, value, revision)
	kv.refused = err
	return written, err
}

func TestAPendingJobRefusedOverAnotherWritersCreateAndDeleteIsNotedAgain(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	s := openStore(t, conn)
	h := head{"example-org", "example-repo", "66", fmt.Sprintf("%040x", 0x66)}
	key := pendingJobsKey(h.owner, h.repo, h.sha)
	base := s.kv()
	raced := &overtakenCreate{KeyValue: base.WatchHandle(), key: key, overtake: func() {
		if _, err := base.WatchHandle().Put(testwait.Context(t), key, []byte(`{"kind":"pending-jobs","jobs":{"6601":2}}`)); err != nil {
			t.Errorf("another writer stores %s: %v", key, err)
		}
		if err := base.WatchHandle().Delete(testwait.Context(t), key); err != nil {
			t.Errorf("another writer deletes %s: %v", key, err)
		}
	}}
	s.kv = func() bus.KeyValue { return bus.NewKeyValue(base.Legacy(), raced, base.Streams()) }

	_, err := s.NoteJobAttempt(testwait.Context(t), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 6602, Attempt: 2})
	if !errors.Is(raced.refused, jetstream.ErrKeyExists) {
		t.Fatalf("the entry's first write answered %v, want the server's refusal over another writer's create and delete", raced.refused)
	}
	if err != nil {
		t.Fatalf("note job 6602 after the refused write: %v", err)
	}
	pending, err := s.readPending(testwait.Context(t), h.owner, h.repo, h.sha)
	if want := map[checkRunID]int{6602: 2}; err != nil || !maps.Equal(pending.Jobs, want) {
		t.Fatalf("the pending entry holds jobs %v (%v), want %v", pending.Jobs, err, want)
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
	bounded := head{first.owner, first.repo, "68", first.sha}
	putRecord(t, writer, bounded, func(st *State) { st.Overflowed = true })
	if heads := lagging.heldHeads(first.owner, first.repo, first.sha); len(heads) != 0 {
		t.Fatalf("the stopped copy holds %v, want no record", heads)
	}
	beforeFirst := leaderStoredRecord(t, writer, first.key())
	beforeSecond := leaderStoredRecord(t, writer, second.key())
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, first.key()), -1)
	job := contracts.JobAttempt{Owner: first.owner, Repo: first.repo, SHA: first.sha, JobID: 6602, Attempt: 2}
	decision, err := lagging.NoteJobAttempt(testwait.Context(t), job)
	if !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, contracts.ErrCIRecordBound) || decision != DecisionTransition {
		t.Errorf("the lagging note = %q (%v), want the healthy head's transition and only the unread error, past the bounded record", decision, err)
	}
	healthy := leaderStoredRecord(t, writer, second.key())
	if healthy.state.JobAttempts[6602] != 2 || healthy.revision <= beforeSecond.revision {
		t.Errorf("the healthy record has attempt %d at revision %d, want attempt 2 at a newer revision", healthy.state.JobAttempts[6602], healthy.revision)
	}
	if firstNow := leaderStoredRecord(t, writer, first.key()); firstNow.revision != beforeFirst.revision {
		t.Fatal("the unread record changed")
	}
	unread.Heal()
	if _, err := lagging.NoteJobAttempt(testwait.Context(t), job); !errors.Is(err, contracts.ErrCIRecordBound) || errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the healed note = %v, want the bounded record's refusal", err)
	}
	if firstNow := leaderStoredRecord(t, writer, first.key()); firstNow.state.JobAttempts[6602] != 2 || firstNow.revision <= beforeFirst.revision {
		t.Fatal("the healed first record did not take the note")
	}
	if secondNow := leaderStoredRecord(t, writer, second.key()); secondNow.revision != healthy.revision {
		t.Fatal("redelivery wrote the healthy record again")
	}
}

func TestAJobAttemptIsKeptWhereTheOnlyRecordIsUnread(t *testing.T) {
	t.Parallel()
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	kept := openStore(t, direct)
	h := head{"example-org", "example-repo", "121", heldCommit}
	putRecord(t, kept, h, func(*State) {})
	readOnlyThroughTheLeader(t, direct)
	relay := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	store, ctx := openStore(t, testnats.Connect(t, relay.URL())), testwait.Context(t)
	beforeItsFirstRead(t, store)
	relay.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, h.key()), -1)
	job := contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 931, Attempt: 2}
	if decision, err := store.NoteJobAttempt(ctx, job); !errors.Is(err, bus.ErrUnreadableSubject) || decision != "" {
		t.Errorf("the note of a commit whose one record is unread = %q (%v), want the unread error alone", decision, err)
	}
	if pending, err := kept.readPending(ctx, h.owner, h.repo, h.sha); err != nil || pending.Jobs[931] != 2 {
		t.Errorf("the commit's pending entry holds %v (%v), want attempt 2 of the job", pending.Jobs, err)
	}
	relay.Heal()
	if decision, err := store.NoteJobAttempt(ctx, job); err != nil || decision != DecisionTransition {
		t.Errorf("the redelivery once the leader reads the record = %q (%v), want its transition", decision, err)
	}
	if got := leaderStoredRecord(t, kept, h.key()); got.state.JobAttempts[931] != 2 {
		t.Errorf("the healed record holds the attempts %v, want attempt 2 of the job", got.state.JobAttempts)
	}
}

func TestAJobAttemptGoesPastAnUnreadPendingEntry(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	writer := openStore(t, conn)
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	lagging := openStore(t, testnats.Connect(t, unread.URL()))
	lagging.StopWatch()
	h := head{"example-org", "example-repo", "69", fmt.Sprintf("%040x", 0x69)}
	earlier := contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 6901, Attempt: 2}
	if err := writer.notePending(testwait.Context(t), earlier); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Record(testwait.Context(t), pendingRun(h, "b", 6902)); err != nil {
		t.Fatal(err)
	}
	bounded := head{h.owner, h.repo, "70", h.sha}
	putRecord(t, writer, bounded, func(st *State) { st.Overflowed = true })
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, pendingJobsKey(h.owner, h.repo, h.sha)), -1)
	job := earlier
	job.JobID = 6902
	if decision, err := lagging.NoteJobAttempt(testwait.Context(t), job); !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, contracts.ErrCIRecordBound) || decision != DecisionTransition {
		t.Errorf("the note beside an unread pending entry = %q (%v), want the record's transition and only the unread error, past the bounded record", decision, err)
	}
	if got := leaderStoredRecord(t, writer, h.key()).state.JobAttempts[6902]; got != 2 {
		t.Errorf("the healthy record has the job in attempt %d, want 2", got)
	}
	unread.Heal()
	if _, err := lagging.NoteJobAttempt(testwait.Context(t), job); !errors.Is(err, contracts.ErrCIRecordBound) || errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the healed pending note = %v, want the bounded record's refusal", err)
	}
	pending, err := writer.readPending(testwait.Context(t), h.owner, h.repo, h.sha)
	if err != nil || pending.Jobs[6901] != 2 || pending.Jobs[6902] != 2 {
		t.Errorf("the healed pending entry = %+v (%v), want both attempts", pending, err)
	}
}

func TestADroppedRunWaitsForItsUnreadPendingAttemptBeforeCreatingARecord(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), missedHead(60)
	job := contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 7002, Attempt: 2}
	noteBeforeRecord(t, r.store, h, job.JobID)
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	store := openStore(t, testnats.Connect(t, unread.URL()))
	pendingSubject := testnats.KVSubject(bus.CIStateBucket, pendingJobsKey(h.owner, h.repo, h.sha))
	unread.Fail(bustest.LastRead, pendingSubject, -1)
	writes := 0
	store.testHooks.casHook = func(string) { writes++ }
	dropped := actionsRun(h, "tester", job.JobID, "7001", "2026-11-19T16:01:00Z", "2026-11-19T16:03:00Z")
	if decision, err := store.NoteDroppedRun(testwait.Context(t), dropped); decision != "" || !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Errorf("the dropped run beside its unread pending attempt = %q (%v), want no contribution and the unread error", decision, err)
	}
	if writes != 0 {
		t.Errorf("the unread pending attempt allowed %d record-mutation attempts", writes)
	}
	if _, err := r.store.kv().GetFromLeader(testwait.Context(t), h.key()); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("the unread pending attempt allowed a record: %v", err)
	}
	unread.Heal()
	if _, err := store.NoteDroppedRun(testwait.Context(t), dropped); err != nil {
		t.Fatal(err)
	}
	st := leaderStoredRecord(t, r.store, h.key()).state
	if !slices.Equal(st.DroppedRuns[dropped.SuiteID], []checkRunID{checkRunID(job.JobID)}) || st.JobAttempts[checkRunID(job.JobID)] != 2 {
		t.Fatalf("the healed record lost its dropped run or attempt: drops %v, attempts %v", st.DroppedRuns, st.JobAttempts)
	}
	r.attempt(h, dropped.SuiteID, 2, "2026-11-19T16:00:00Z")
	run := actionsRun(h, "build", 7001, dropped.SuiteID, "2026-11-19T16:01:00Z", "2026-11-19T16:04:00Z")
	run.RunAttempt = 2
	r.record(run, completedSuite(h, dropped.SuiteID, 2, "2026-11-19T16:05:00Z"))
	r.attemptEnds(h, dropped.SuiteID, 2, "2026-11-19T16:05:00Z")
	if got := r.settle(h); got != 1 {
		t.Fatalf("the healed attempt-2 suite published %d settlements, want 1", got)
	}
	if sum := r.settled(); sum.Number != h.number || sum.SHA != h.sha || len(sum.CheckRuns) != 1 || sum.CheckRuns[0].ID != run.CheckRunID {
		t.Fatalf("the settlement = %+v, want this head and its build run alone", sum)
	}
	if got := r.settle(h); got != 1 {
		t.Fatalf("the unchanged suite published %d settlements, want 1", got)
	}
}

func TestQueuedCreatesWaitForUnreadPendingAttempts(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	leader := openStore(t, conn)
	h := missedHead(61)
	noteBeforeRecord(t, leader, h, 7101)
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	store, kv := wrapStore(t, testnats.Connect(t, unread.URL()), 0)
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, pendingJobsKey(h.owner, h.repo, h.sha)), -1)
	entered, release := kv.holdNextGet()
	calls := newCalls(t, store, kv, h.key(), 3, checkCall(store, h, 7101))
	calls.behind(entered, 3)
	release()
	for i, err := range calls.wait("queued creates beside unread pending attempts") {
		if !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Errorf("queued create %d = %v, want the unread error", i, err)
		}
	}
	if got := kv.writeCalls(); got != 0 {
		t.Errorf("the queued creates attempted %d record mutations", got)
	}
	if _, err := leader.kv().GetFromLeader(testwait.Context(t), h.key()); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("the refused batch created a record: %v", err)
	}
	unread.Heal()
	for i := range 3 {
		if err := checkCall(store, h, 7101)(i); err != nil {
			t.Fatal(err)
		}
	}
	st := leaderStoredRecord(t, leader, h.key()).state
	if len(st.Checks) != 3 || st.JobAttempts[7101] != 2 {
		t.Fatalf("the healed batch lost checks or attempts: checks %v, attempts %v", st.Checks, st.JobAttempts)
	}
}

func TestHeadEvidenceWaitsForUnreadPendingAttemptsOnlyOnCreation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		oversized bool
	}{
		{"fitting evidence", false},
		{"evidence group past record bound", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			leader := openStore(t, conn)
			h := missedHead(62)
			healthy := h
			healthy.number = "123"
			if _, err := leader.Record(testwait.Context(t), pendingRun(healthy, "build", 7201)); err != nil {
				t.Fatal(err)
			}
			if err := leader.notePending(testwait.Context(t), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 7202, Attempt: 2}); err != nil {
				t.Fatal(err)
			}
			unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
			writer := dispatchWriter(t, testnats.Connect(t, unread.URL()))
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, pendingJobsKey(h.owner, h.repo, h.sha)), -1)
			status := h.status("ci/review", "success", "2026-12-01T00:05:00Z")
			statuses := []contracts.StatusObservation{status}
			if tc.oversized {
				tooBig := h.status("ci/large", "failure", status.CreatedAt)
				tooBig.Description = strings.Repeat("x", maxRecordBytes)
				statuses = append(statuses, tooBig)
			}
			writes := 0
			writer.store.testHooks.casHook = func(key string) {
				if key == h.key() {
					writes++
				}
			}
			changed, err := writer.RecordHeadEvidence(testwait.Context(t), evidenceHead(h), nil, statuses)
			writer.store.testHooks.casHook = nil
			if changed || !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, contracts.ErrCIRecordBound) || errors.Is(err, bus.ErrTooLarge) {
				t.Errorf("new evidence beside unread attempts = changed %v (%v), want no change and only the unread error", changed, err)
			}
			if writes != 0 {
				t.Errorf("the unread pending attempt allowed %d record-mutation attempts", writes)
			}
			if _, err := leader.kv().GetFromLeader(testwait.Context(t), h.key()); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("the refused evidence created a record: %v", err)
			}
			healthyStatus := healthy.status(status.Context, status.State, status.CreatedAt)
			if changed, err := writer.RecordHeadEvidence(testwait.Context(t), evidenceHead(healthy), nil, []contracts.StatusObservation{healthyStatus}); !changed || err != nil {
				t.Fatalf("existing sibling evidence = changed %v (%v), want the healthy write", changed, err)
			}
			if st := leaderStoredRecord(t, leader, healthy.key()).state; st.Statuses[status.Context].State != "success" || len(st.Checks) != 1 {
				t.Fatalf("the healthy sibling lost evidence: %+v", st)
			}
			unread.Heal()
			if changed, err := writer.RecordHeadEvidence(testwait.Context(t), evidenceHead(h), nil, statuses); !changed || err != nil {
				t.Fatal(changed, err)
			}
			st := leaderStoredRecord(t, leader, h.key()).state
			if st.JobAttempts[7202] != 2 || st.Statuses[status.Context].State != "success" || st.Overflowed {
				t.Fatalf("the healed evidence has attempts %v, fitting status %+v and overflowed %t; want attempt 2 and the successful status without overflow", st.JobAttempts, st.Statuses[status.Context], st.Overflowed)
			}
			if _, held := st.Statuses["ci/large"]; held {
				t.Fatal("the healed evidence kept the oversized status")
			}
		})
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

type rewatchRig struct {
	t      *testing.T
	proxy  *testnats.Proxy
	conn   *nats.Conn
	store  *Store
	writer *Store
	job    contracts.JobAttempt
}

func newRewatchRig(t *testing.T) *rewatchRig {
	t.Helper()
	return newRewatchRigOver(t, testnats.URL(t))
}

func newRewatchRigOver(t *testing.T, url string) *rewatchRig {
	t.Helper()
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	proxy := testnats.StartProxy(t, url)
	conn := bustest.Connect(t, proxy.URL())
	t.Cleanup(conn.Close)
	r := &rewatchRig{
		t: t, proxy: proxy, conn: conn, store: openStore(t, conn), writer: openStore(t, direct),
		job: contracts.JobAttempt{Owner: "example-org", Repo: "example-repo", SHA: heldCommit, JobID: 7301, Attempt: 2},
	}
	r.store.StopWatch()
	return r
}

func (r *rewatchRig) putRecords() []head {
	r.t.Helper()
	heads := []head{{r.job.Owner, r.job.Repo, "131", r.job.SHA}, {r.job.Owner, r.job.Repo, "132", r.job.SHA}}
	for _, h := range heads {
		putRecord(r.t, r.writer, h, func(*State) {})
	}
	return heads
}

func (r *rewatchRig) withholdList() *testnats.Withheld {
	return r.proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket, "*.*.*."+r.job.SHA)
}

func (r *rewatchRig) withholdRead(key string) *testnats.Withheld {
	return r.proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.CIStateBucket, testnats.KVSubject(bus.CIStateBucket, key))
}

func (r *rewatchRig) noteUntilHeld(open *testnats.Withheld) <-chan error {
	r.t.Helper()
	return r.untilHeld(open, func(ctx context.Context) error {
		_, err := r.store.NoteJobAttempt(ctx, r.job)
		return err
	})
}

func (r *rewatchRig) recordUntilHeld(open *testnats.Withheld, h head) <-chan error {
	r.t.Helper()
	return r.untilHeld(open, func(ctx context.Context) error {
		_, err := r.store.Record(ctx, pendingRun(h, "b", r.job.JobID))
		return err
	})
}

func (r *rewatchRig) untilHeld(open *testnats.Withheld, call func(ctx context.Context) error) <-chan error {
	r.t.Helper()
	ctx, answered := testwait.Context(r.t), make(chan error, 1)
	go func() { answered <- call(ctx) }()
	testwait.Receive(r.t, "the call to the CI store to be held", open.Held())
	return answered
}

func (r *rewatchRig) moveStore(open *testnats.Withheld, conn *nats.Conn) {
	r.t.Helper()
	open.Drop()
	if err := r.store.Rewatch(testwait.Context(r.t), conn); err != nil {
		r.t.Fatalf("rewatch the store: %v", err)
	}
}

func (r *rewatchRig) rewatch(open *testnats.Withheld, noted <-chan error) {
	r.t.Helper()
	next := bustest.Connect(r.t, r.proxy.URL())
	r.t.Cleanup(next.Close)
	r.moveStore(open, next)
	if err := testwait.Receive(r.t, "the note to return", noted); err != nil {
		r.t.Fatalf("the note whose call to the CI store a rewatch ended = %v, want no error", err)
	}
}

func (r *rewatchRig) goOnElsewhere(open, left *testnats.Withheld, answered <-chan error) {
	r.t.Helper()
	next, cleanup := connectNATS(r.t)
	r.t.Cleanup(cleanup)
	r.moveStore(open, next)
	r.requireLeft(left, answered)
}

func (r *rewatchRig) requireLeft(left *testnats.Withheld, answered <-chan error) {
	r.t.Helper()
	r.t.Cleanup(left.Release)
	select {
	case err := <-answered:
		if err != nil {
			r.t.Fatalf("the call to the CI store that a rewatch ended = %v, want no error", err)
		}
	case <-left.Held():
		r.t.Fatal("the call went out on the connection that the store had left")
	case <-testwait.Context(r.t).Done():
		r.t.Fatal("the call neither returned nor went out on the connection that the store had left")
	}
}

func (r *rewatchRig) requireNoted(heads []head) {
	r.t.Helper()
	for _, h := range heads {
		if got := getRecord(r.t, r.writer, h.key()).state.JobAttempts[checkRunID(r.job.JobID)]; got != r.job.Attempt {
			r.t.Errorf("the record of pull request %s has the job in attempt %d, want %d", h.number, got, r.job.Attempt)
		}
	}
}

func (r *rewatchRig) requirePending() {
	r.t.Helper()
	pending, err := r.writer.readPending(testwait.Context(r.t), r.job.Owner, r.job.Repo, r.job.SHA)
	if got := pending.Jobs[checkRunID(r.job.JobID)]; err != nil || got != r.job.Attempt {
		r.t.Errorf("the pending entry has the job in attempt %d (%v), want %d", got, err, r.job.Attempt)
	}
}

func (r *rewatchRig) lastSequence() uint64 {
	r.t.Helper()
	state, err := r.writer.kv().ReadStreamState(testwait.Context(r.t))
	if err != nil {
		r.t.Fatalf("read the state of the CI store's stream: %v", err)
	}
	return state.LastSeq
}

func TestAJobAttemptListsItsRecordsAgainAfterARewatch(t *testing.T) {
	t.Parallel()
	r := newRewatchRig(t)
	heads := r.putRecords()
	list := r.withholdList()
	noted := r.noteUntilHeld(list)
	r.goOnElsewhere(list, r.withholdList(), noted)
	r.requireNoted(heads)
}

func TestAJobAttemptReadsOnlyTheOpenRecordAgainAfterARewatch(t *testing.T) {
	t.Parallel()
	r := newRewatchRig(t)
	heads := r.putRecords()
	read := r.withholdRead(heads[1].key())
	noted := r.noteUntilHeld(read)
	list := r.withholdList()
	t.Cleanup(list.Release)
	r.rewatch(read, noted)
	r.requireNoted(heads)
	if list.Requests() != 0 {
		t.Error("the note listed the commit's records again, want only the read of the open record sent again")
	}
}

// TestAJobAttemptIsRefusedWhereItsBucketWasReplaced: the note's pending entry went with the old bucket, and the new one
// has no record yet, so a note that answers success loses the attempt for the record that is made later.
func TestAJobAttemptIsRefusedWhereItsBucketWasReplaced(t *testing.T) {
	t.Parallel()
	list := func(r *rewatchRig, _ []head) *testnats.Withheld { return r.withholdList() }
	read := func(r *rewatchRig, heads []head) *testnats.Withheld { return r.withholdRead(heads[1].key()) }
	for _, row := range []struct {
		name string
		open func(r *rewatchRig, heads []head) *testnats.Withheld
		made bool
	}{
		{"before the list is answered", list, true},
		{"at the read of a listed record", read, true},
		{"at the read of a listed record, with no new bucket to read", read, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRewatchRig(t)
			open := row.open(r, r.putRecords())
			noted := r.noteUntilHeld(open)
			next, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			js := deleteBucket(t, next)
			if row.made {
				makeBucket(t, js)
			}
			open.Drop()
			if err := r.store.Rewatch(testwait.Context(t), next); (err == nil) != row.made {
				t.Fatalf("rewatch the store = %v, with a bucket to watch %t", err, row.made)
			}
			if err := testwait.Receive(t, "the note to return", noted); !errors.Is(err, errKVRewatched) {
				t.Errorf("the note whose bucket was replaced = %v, want %v", err, errKVRewatched)
			}
			if !row.made {
				return
			}
			r.writer = openStore(t, next)
			later := head{r.job.Owner, r.job.Repo, "137", r.job.SHA}
			putRecord(t, r.writer, later, func(*State) {})
			if _, err := r.store.NoteJobAttempt(testwait.Context(t), r.job); err != nil {
				t.Fatalf("the redelivered note = %v, want no error", err)
			}
			r.requireNoted([]head{later})
		})
	}
}

// TestAJobAttemptIsRefusedWhereItsBucketWasReplacedWithNoRewatch: the bucket is made anew after the note's pending
// entry was stored and before the note lists the commit's records.
func TestAJobAttemptIsRefusedWhereItsBucketWasReplacedWithNoRewatch(t *testing.T) {
	t.Parallel()
	r := newRewatchRig(t)
	stored := r.proxy.WithholdPublishAck("KV_"+bus.CIStateBucket, r.lastSequence()+1)
	noted := r.noteUntilHeld(stored)
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	makeBucket(t, deleteBucket(t, direct))
	stored.Release()
	if err := testwait.Receive(t, "the note to return", noted); !errors.Is(err, errKVRewatched) {
		t.Fatalf("the note whose bucket was replaced = %v, want %v", err, errKVRewatched)
	}
	r.writer = openStore(t, direct)
	later := head{r.job.Owner, r.job.Repo, "137", r.job.SHA}
	putRecord(t, r.writer, later, func(*State) {})
	if _, err := r.store.NoteJobAttempt(testwait.Context(t), r.job); err != nil {
		t.Fatalf("the redelivered note = %v, want no error", err)
	}
	r.requireNoted([]head{later})
}

func TestAJobAttemptReadsItsPendingEntryAgainAfterARewatch(t *testing.T) {
	t.Parallel()
	r := newRewatchRig(t)
	read := r.withholdRead(pendingJobsKey(r.job.Owner, r.job.Repo, r.job.SHA))
	r.rewatch(read, r.noteUntilHeld(read))
	r.requirePending()
}

// TestAJobAttemptWhoseWriteLandedBeforeARewatchIsWrittenOnce: a rewatch ends the wait for a write that the
// stream may already hold, so the note reads the entry before it writes again.
func TestAJobAttemptWhoseWriteLandedBeforeARewatchIsWrittenOnce(t *testing.T) {
	t.Parallel()
	r := newRewatchRig(t)
	landed := r.lastSequence() + 1
	write := r.proxy.WithholdPublishAck("KV_"+bus.CIStateBucket, landed)
	r.rewatch(write, r.noteUntilHeld(write))
	r.requirePending()
	if last := r.lastSequence(); last != landed {
		t.Errorf("the CI store's stream ends at sequence %d, want %d, the note's one write", last, landed)
	}
}

// TestTheNotedAttemptsAreNotReadOnTheHandleThatARewatchReplaced: the rewatch comes just after the read took its handle.
func TestTheNotedAttemptsAreNotReadOnTheHandleThatARewatchReplaced(t *testing.T) {
	t.Parallel()
	r := newRewatchRig(t)
	ctx := testwait.Context(t)
	if err := r.writer.notePending(ctx, r.job); err != nil {
		t.Fatalf("note the job's attempt: %v", err)
	}
	left := r.withholdRead(pendingJobsKey(r.job.Owner, r.job.Repo, r.job.SHA))
	next, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	var once sync.Once
	current := r.store.kv
	r.store.kv = func() bus.KeyValue {
		kv := current()
		once.Do(func() {
			if err := r.store.Rewatch(ctx, next); err != nil {
				t.Errorf("rewatch the store: %v", err)
			}
		})
		return kv
	}
	read := make(chan error, 1)
	go func() {
		pending, err := r.store.readPending(ctx, r.job.Owner, r.job.Repo, r.job.SHA)
		if got := pending.Jobs[checkRunID(r.job.JobID)]; err == nil && got != r.job.Attempt {
			err = fmt.Errorf("the job is in attempt %d, want %d", got, r.job.Attempt)
		}
		read <- err
	}()
	r.requireLeft(left, read)
}

func TestAnUnreadPendingEntryRefusesACreateAcrossARewatch(t *testing.T) {
	t.Parallel()
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	r := newRewatchRigOver(t, unread.URL())
	if err := r.writer.notePending(testwait.Context(t), r.job); err != nil {
		t.Fatalf("note the job's attempt: %v", err)
	}
	pending := pendingJobsKey(r.job.Owner, r.job.Repo, r.job.SHA)
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, pending), -1)
	h := head{r.job.Owner, r.job.Repo, "133", r.job.SHA}
	check := r.withholdRead(pending)
	wrote := r.recordUntilHeld(check, h)
	r.moveStore(check, r.conn)
	if err := testwait.Receive(t, "the write to return", wrote); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Errorf("the write whose check of an unread pending entry a rewatch ended = %v, want the unread error", err)
	}
	if _, err := r.writer.kv().GetFromLeader(testwait.Context(t), h.key()); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Errorf("the read of the refused write's record = %v, want no record", err)
	}
}

// TestACreateGoesOutOnTheHandleThatARewatchInstalled: the connection that the store leaves can be closed for good,
// and a write on a closed connection is not tried again.
func TestACreateGoesOutOnTheHandleThatARewatchInstalled(t *testing.T) {
	t.Parallel()
	r := newRewatchRig(t)
	h := head{r.job.Owner, r.job.Repo, "134", r.job.SHA}
	left := r.proxy.Withhold(testnats.KVSubject(bus.CIStateBucket, h.key()), "")
	check := r.withholdRead(pendingJobsKey(r.job.Owner, r.job.Repo, r.job.SHA))
	r.goOnElsewhere(check, left, r.recordUntilHeld(check, h))
	if got := getRecord(t, r.writer, h.key()).state; len(got.Checks) != 1 {
		t.Errorf("the record holds the checks %v, want the one written", got.Checks)
	}
}

// TestACreateWhoseAnswerARewatchEndedTakesInTheNotedAttempts: the stream holds the record, so the write's next try
// finds it there and makes none.
func TestACreateWhoseAnswerARewatchEndedTakesInTheNotedAttempts(t *testing.T) {
	t.Parallel()
	r := newRewatchRig(t)
	if err := r.writer.notePending(testwait.Context(t), r.job); err != nil {
		t.Fatalf("note the job's attempt: %v", err)
	}
	h := head{r.job.Owner, r.job.Repo, "135", r.job.SHA}
	create := r.proxy.WithholdPublishAck("KV_"+bus.CIStateBucket, r.lastSequence()+1)
	wrote := r.recordUntilHeld(create, h)
	r.moveStore(create, r.conn)
	if err := testwait.Receive(t, "the write to return", wrote); err != nil {
		t.Fatalf("the write whose create a rewatch left unanswered = %v, want no error", err)
	}
	r.requireNoted([]head{h})
}

// TestAWriteReadsAgainWhereItsBucketWasReplaced: after a write's read, the bucket is made anew, another writer's entry
// stands there at the revision that the write read, and the store moves to a new connection.
func TestAWriteReadsAgainWhereItsBucketWasReplaced(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "136", heldCommit}
	for _, entry := range []struct {
		name  string
		key   string
		write func(ctx context.Context, s *Store, id uint64) error
		held  func(ctx context.Context, t *testing.T, s *Store) []string
	}{
		{"record", h.key(), func(ctx context.Context, s *Store, id uint64) error {
			_, err := s.Record(ctx, pendingRun(h, fmt.Sprint(id), id))
			return err
		}, func(_ context.Context, t *testing.T, s *Store) []string {
			return slices.Sorted(maps.Keys(getRecord(t, s, h.key()).state.Checks))
		}},
		{"note", pendingJobsKey(h.owner, h.repo, h.sha), func(ctx context.Context, s *Store, id uint64) error {
			return s.notePending(ctx, contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: id, Attempt: 2})
		}, func(ctx context.Context, t *testing.T, s *Store) []string {
			pending, err := s.readPending(ctx, h.owner, h.repo, h.sha)
			if err != nil {
				t.Fatalf("read the pending entry: %v", err)
			}
			var ids []string
			for _, id := range slices.Sorted(maps.Keys(pending.Jobs)) {
				ids = append(ids, fmt.Sprint(id))
			}
			return ids
		}},
	} {
		for _, closed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/closed=%t", entry.name, closed), func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				left, cleanup := connectNATS(t)
				t.Cleanup(cleanup)
				s := openStore(t, left)
				if err := entry.write(ctx, s, 1); err != nil {
					t.Fatalf("write %s: %v", entry.key, err)
				}
				var other *Store
				s.testHooks.casHook = func(string) {
					s.testHooks.casHook = nil
					other = replaceBucket(ctx, t, s, entry.key, func(other *Store) error { return entry.write(ctx, other, 2) })
					if closed {
						left.Close()
					}
				}
				if err := entry.write(ctx, s, 3); err != nil {
					t.Errorf("the write of %s after its bucket was replaced = %v, want no error", entry.key, err)
				}
				if got := entry.held(ctx, t, other); !slices.Equal(got, []string{"2", "3"}) {
					t.Errorf("%s in the new bucket holds %v, want the other writer's 2 beside 3", entry.key, got)
				}
			})
		}
	}
}

func replaceBucket(ctx context.Context, t *testing.T, s *Store, key string, write func(other *Store) error) *Store {
	t.Helper()
	read := revisionOf(ctx, t, s, key)
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	makeBucket(t, deleteBucket(t, direct))
	other := openStore(t, direct)
	if err := write(other); err != nil {
		t.Fatalf("write %s into the new bucket: %v", key, err)
	}
	if there := revisionOf(ctx, t, other, key); there != read {
		t.Fatalf("%s is at revision %d of the new bucket and %d of the old one: the test needs one revision", key, there, read)
	}
	next, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	if err := s.Rewatch(ctx, next); err != nil {
		t.Fatalf("rewatch the store: %v", err)
	}
	return other
}

func deleteBucket(t *testing.T, conn *nats.Conn) nats.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	return js
}

func makeBucket(t *testing.T, js nats.JetStreamContext) {
	t.Helper()
	testnats.RecreateKeyValue(t, js, &nats.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: nats.FileStorage, TTL: time.Hour})
}

func revisionOf(ctx context.Context, t *testing.T, s *Store, key string) uint64 {
	t.Helper()
	entry, err := s.kv().GetFromLeader(ctx, key)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return entry.Revision()
}

func TestACallOnAHandleThatARewatchReplacedIsNotSent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rewatched, sent := make(chan struct{}), false
		close(rewatched)
		_, err := kvCall(t.Context(), logging.New("test"), rewatched, func() (uint64, error) {
			sent = true
			return 1, nil
		})
		synctest.Wait()
		if sent || !errors.Is(err, errKVRewatched) {
			t.Errorf("the call was sent %t and answered %v, want none sent and %v", sent, err, errKVRewatched)
		}
	})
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

// A create that lands and whose answer never comes leaves a record that the redelivered message only
// finds, so the write that sent the create takes in the pending attempts, past the end of its wait.
func TestARecordWhoseCreateIsNeverAnsweredTakesInItsPendingAttempts(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "69", fmt.Sprintf("%040x", 0x69)}
	for _, row := range []struct {
		name  string
		write func(ctx context.Context, s *Store) error
	}{
		{"a webhook's check run", func(ctx context.Context, s *Store) error {
			_, err := s.Record(ctx, pendingRun(h, "b", 6902))
			return err
		}},
		{"a read's suites and statuses", func(ctx context.Context, s *Store) error {
			_, err := (&Writer{store: s}).RecordHeadEvidence(ctx, contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha},
				[]contracts.CIObservation{{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, SuiteID: "61001", AppID: contracts.GithubActionsAppID,
					Status: "completed", Conclusion: "success", ObservedAt: "2026-11-19T16:05:00Z", SuiteLatestRuns: 1}}, nil)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			conn := bustest.Connect(t, hold.URL())
			t.Cleanup(conn.Close)
			fake := clocktest.New(time.Now())
			writer := openStore(t, conn, WithClock(fake))
			noteBeforeRecord(t, writer, h, 6902)
			held := hold.Hold("$KV." + bus.CIStateBucket + "." + h.key())
			wrote := make(chan error, 1)
			go func() { wrote <- row.write(t.Context(), writer) }()
			testwait.Receive(t, "the answer to the create to be withheld", held.Withheld())
			hold.Release()
			fake.Advance(RecordWait)
			if err := testwait.Receive(t, "the write whose create is never answered to end", wrote); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the write whose create is never answered ended with %v, want its wait's end", err)
			}
			if err := row.write(t.Context(), writer); err != nil {
				t.Fatalf("the redelivered write: %v", err)
			}
			if got := getState(t, writer, h.owner, h.repo, h.number, h.sha).JobAttempts[6902]; got != 2 {
				t.Fatalf("the record places job 6902 in attempt %d, want 2 from the pending entry", got)
			}
		})
	}
}

func TestTakingInPendingAttemptsOutlastsAReconnect(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		cut     time.Duration
		attempt int
		refused int
	}{
		{"a cut that ends within the wait", 3 * time.Second, 2, 0},
		{"a cut that outlasts the wait", RecordWait, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCILossRig(t)
			fake := clocktest.New(time.Now())
			var logs logtest.Buffer
			writer := openStoreLogging(t, r.conn, logging.NewWithWriter("test", &logs), WithClock(fake))
			h := head{"example-org", "example-repo", "70", fmt.Sprintf("%040x", 0x70)}
			noteBeforeRecord(t, writer, h, 7002)
			putRecord(t, writer, h, func(*State) {})

			r.hold.Cut()
			testwait.Until(t, "the client to notice the cut", func() (string, bool) { return r.conn.Status().String(), r.conn.IsReconnecting() })
			began, ended := fake.Now(), make(chan struct{})
			go func() {
				defer close(ended)
				writer.takePendingJobs(t.Context(), h.owner, h.repo, h.number, h.sha)
			}()
			waits := func(what string, enough func(time.Duration) bool) {
				t.Helper()
				testwait.Until(t, what, func() (time.Duration, bool) {
					waited := fake.Now().Sub(began)
					select {
					case <-ended:
						return waited, true
					default:
					}
					if enough(waited) {
						return waited, true
					}
					fake.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
						if len(armed) == 0 || armed[0].After(now.Add(recordBackoffCap)) {
							return now, false
						}
						return armed[0], true
					})
					return waited, false
				})
			}
			waits("the cut to last", func(waited time.Duration) bool { return waited >= row.cut })
			r.hold.Restore()
			testwait.Until(t, "the client to reconnect", func() (string, bool) { return r.conn.Status().String(), r.conn.IsConnected() })
			waits("the taking in to end", func(time.Duration) bool { return false })

			if got := getState(t, r.store, h.owner, h.repo, h.number, h.sha).JobAttempts[7002]; got != row.attempt {
				t.Errorf("after a cut of %s the record places job 7002 in attempt %d, want %d", row.cut, got, row.attempt)
			}
			if got := strings.Count(logs.String(), "ci record did not take in the pending job attempts of its commit"); got != row.refused {
				t.Errorf("after a cut of %s the log names %d losses, want %d:\n%s", row.cut, got, row.refused, logs.String())
			}
		})
	}
}
