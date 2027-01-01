//go:build testhooks

package cistore

import (
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestAWriteReadsAnotherCopyAgainWhereNoLeaderAnswers: the store's client is one of a server that knows no
// leader, so no question reaches the leader. A direct read is answered by a copy at random. The first ones come
// from copies that are behind, or are lost. The write lands within its budget, and keeps what the record holds.
func TestAWriteReadsAnotherCopyAgainWhereNoLeaderAnswers(t *testing.T) {
	t.Parallel()
	lost := errors.New("the direct read got no answer")
	for i, row := range []struct {
		name     string
		existing bool
		heldOnly bool
		writes   int32
		first    func(older natsgo.KeyValueEntry) []copyRead
	}{
		{name: "the first copy holds an older revision", existing: true, writes: 2, first: func(older natsgo.KeyValueEntry) []copyRead { return []copyRead{{entry: older}} }},
		{name: "the first copy holds no record", existing: true, writes: 2, first: func(natsgo.KeyValueEntry) []copyRead { return []copyRead{{err: natsgo.ErrKeyNotFound}} }},
		{name: "the first copy holds an older revision, the next one no record", existing: true, writes: 2, first: func(older natsgo.KeyValueEntry) []copyRead {
			return []copyRead{{entry: older}, {err: natsgo.ErrKeyNotFound}}
		}},
		{name: "a write onto held records alone, and the first copy holds none", existing: true, heldOnly: true, writes: 1, first: func(natsgo.KeyValueEntry) []copyRead { return []copyRead{{err: natsgo.ErrKeyNotFound}} }},
		{name: "a new record after a lost read", writes: 1, first: func(natsgo.KeyValueEntry) []copyRead { return []copyRead{{err: lost}} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := head{"example-org", "example-repo", "98", fmt.Sprintf("%040x", 0x980+i)}
			direct, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			kept := openStore(t, direct)
			var older natsgo.KeyValueEntry
			if row.existing {
				if err := record(kept, h.check("build", 981, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
					t.Fatalf("record %s: %v", h.key(), err)
				}
				var err error
				if older, err = kept.kv().GetFromLeader(testwait.Context(t), h.key()); err != nil {
					t.Fatalf("read the first revision: %v", err)
				}
				if err := record(kept, h.check("lint", 982, "completed", "success", "2026-12-01T09:01:00Z")); err != nil {
					t.Fatalf("record %s again: %v", h.key(), err)
				}
			}
			member := testnats.StartLeaderlessMember(t, testnats.URL(t), "KV_"+bus.CIStateBucket)
			member.Answers(testnats.AnswersNever, testnats.AnswersNever)
			store := openStore(t, testnats.Connect(t, member.URL()))
			base := store.kv()
			copies := &readsOfCopies{KeyValue: base.Legacy(), key: h.key(), first: row.first(older)}
			store.kv = func() bus.KeyValue { return bus.NewKeyValue(copies, base.WatchHandle(), base.Streams()) }
			member.Answers(testnats.AnswersAlone, testnats.AnswersAlone)
			var writes atomic.Int32
			store.testHooks.casHook = func(string) { writes.Add(1) }
			var err error
			if row.heldOnly {
				_, err = store.updateHeld(testwait.Context(t), h.owner, h.repo, h.number, h.sha, "", func(st *State) bool {
					st.JobAttempts = map[checkRunID]int{984: 2}
					return true
				})
			} else {
				err = record(store, h.check("test", 983, "completed", "failure", "2026-12-01T09:02:00Z"))
			}
			if err != nil {
				t.Fatalf("the write beside a server that knows no leader: %v", err)
			}
			if got := writes.Load(); got != row.writes {
				t.Errorf("the leader was sent %d writes, want %d: none that makes a record after it refused one", got, row.writes)
			}
			stored := leaderStoredRecord(t, kept, h.key()).state
			if row.heldOnly && stored.JobAttempts[984] != 2 || !row.heldOnly && stored.Checks["test"].CheckRunID != 983 {
				t.Errorf("the leader holds %+v, want the write in it", stored)
			}
			if row.existing && (stored.Checks["build"].CheckRunID != 981 || stored.Checks["lint"].CheckRunID != 982) {
				t.Errorf("the leader holds the checks %+v, want the two older ones kept", stored.Checks)
			}
		})
	}
}

func TestAHeldWebhookWritesTheHealthyRecordPastAnUnreadableOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		kind                string
		anotherCopy, behind bool
	}{
		{"check run", false, false}, {"check suite", false, false}, {"suite facts", false, false},
		{"status", false, false}, {"job attempt", false, false}, {"dropped run", false, false},
		{"check run", true, false}, {"check suite", true, false}, {"suite facts", true, false},
		{"status", true, false}, {"job attempt", true, false}, {"dropped run", true, false},
		{"check run", false, true}, {"check suite", false, true}, {"suite facts", false, true},
		{"status", false, true}, {"job attempt", false, true}, {"dropped run", false, true},
	} {
		kind, name := row.kind, row.kind
		if row.anotherCopy {
			name += " where another copy answers the first read"
		}
		if row.behind {
			name += " before the first read of the listener's copy"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			direct, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			kept := openStore(t, direct)
			first := head{"example-org", "example-repo", "101", heldCommit}
			second := head{first.owner, first.repo, "102", first.sha}
			for _, h := range []head{first, second} {
				putRecord(t, kept, h, func(*State) {})
			}
			if !row.anotherCopy {
				readOnlyThroughTheLeader(t, direct)
			}
			unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
			store := openStore(t, testnats.Connect(t, unread.URL()))
			ctx := testwait.Context(t)
			if err := store.watcher.WaitReady(ctx); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "both records in the commit index", func() bool {
				return len(store.heldHeads(first.owner, first.repo, first.sha)) == 2
			})
			if row.behind {
				beforeItsFirstRead(t, store)
			}
			write := func() error {
				var records []HeldRecord
				var err error
				var decision Decision
				switch kind {
				case "check run":
					records, err = store.RecordHeld(ctx, heldRun(first.owner, first.repo, first.sha))
				case "check suite":
					observation := first.suite("9021", "completed", "success", "2026-12-17T03:10:00Z")
					observation.Number = ""
					records, err = store.RecordHeld(ctx, observation)
				case "suite facts":
					records, err = store.RecordSuiteEventHeld(ctx, contracts.SuiteEventObservation{
						Owner: first.owner, Repo: first.repo, SHA: first.sha, SuiteID: "9021", Event: "pull_request", Attempt: 2,
					})
				case "status":
					records, err = store.RecordStatusHeld(ctx, heldStatus(first.owner, first.repo, first.sha, "success", "2026-12-17T03:10:00Z"))
				case "job attempt":
					decision, err = store.NoteJobAttempt(ctx, contracts.JobAttempt{Owner: first.owner, Repo: first.repo, SHA: first.sha, JobID: 913, Attempt: 2})
				case "dropped run":
					decision, err = store.NoteDroppedRun(ctx, droppedRun(first, "", 917))
				}
				if kind == "job attempt" || kind == "dropped run" {
					if decision != DecisionTransition && decision != DecisionRepeat {
						t.Errorf("the healthy record contributed decision %q, want its transition or repeat", decision)
					}
				} else if len(records) == 0 || records[len(records)-1].Number != second.number {
					t.Errorf("the completed records %+v omit the healthy second pull request", records)
				}
				return err
			}
			before := leaderStoredRecord(t, kept, first.key())
			store.testHooks.casHook = func(key string) {
				if key != first.key() {
					return
				}
				if !row.anotherCopy {
					t.Error("the unread record reached a create or update")
					return
				}
				entry, err := kept.kv().GetFromLeader(ctx, key)
				if err != nil {
					t.Errorf("read the record before the refused update: %v", err)
					return
				}
				if before.revision, err = kept.kv().PutWithin(ctx, key, entry.Value()); err != nil {
					t.Errorf("have the server refuse the update: %v", err)
				}
			}
			healthy := leaderStoredRecord(t, kept, second.key())
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, first.key()), -1)
			if err := write(); !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, bus.ErrTooLarge) {
				t.Fatalf("the webhook beside the unread first record = %v, want ErrUnreadableSubject for retry", err)
			}
			store.testHooks.casHook = nil
			if got := leaderStoredRecord(t, kept, first.key()); got.revision != before.revision {
				t.Fatalf("the unread record changed from revision %d to %d", before.revision, got.revision)
			}
			got := leaderStoredRecord(t, kept, second.key())
			if got.revision <= healthy.revision {
				t.Fatalf("the healthy second record stayed at revision %d", healthy.revision)
			}
			switch kind {
			case "check run":
				if got.state.Checks["lint"].CheckRunID != 500 {
					t.Fatal("the healthy record has no delivered check run")
				}
			case "check suite":
				if got.state.Suites["9021"].Conclusion != "success" {
					t.Fatal("the healthy record has no delivered suite")
				}
			case "suite facts":
				if facts := got.state.SuiteFacts["9021"]; facts.Event != "pull_request" || !slices.Equal(facts.Attempts, []Attempt{{Number: 2}}) {
					t.Fatal("the healthy record has no delivered suite facts")
				}
			case "status":
				if got.state.Statuses["ci/preview"].State != "success" {
					t.Fatal("the healthy record has no delivered status")
				}
			case "job attempt":
				if got.state.JobAttempts[913] != 2 {
					t.Fatal("the healthy record has no delivered job attempt")
				}
			case "dropped run":
				if !slices.Equal(got.state.DroppedRuns["9000"], []checkRunID{917}) {
					t.Fatal("the healthy record has no delivered dropped run")
				}
			}
			if !row.anotherCopy {
				if err := write(); !errors.Is(err, bus.ErrUnreadableSubject) {
					t.Fatalf("the redelivery beside the record that is still unread = %v, want ErrUnreadableSubject", err)
				}
				if again := leaderStoredRecord(t, kept, second.key()); again.revision != got.revision {
					t.Fatalf("the redelivery wrote the healthy record again, at revision %d after %d", again.revision, got.revision)
				}
			}
			unread.Heal()
			if err := write(); err != nil {
				t.Fatalf("the redelivery once the leader reads both records: %v", err)
			}
			if got := leaderStoredRecord(t, kept, first.key()); got.revision <= before.revision {
				t.Fatal("the healed first record did not take the redelivery")
			}
			if again := leaderStoredRecord(t, kept, second.key()); again.revision != got.revision {
				t.Fatalf("the healthy record's repeated delivery changed revision %d to %d", got.revision, again.revision)
			}
		})
	}
}

func TestANamedRecordNeverCreatesOverAnUnreadKey(t *testing.T) {
	t.Parallel()
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	kept := openStore(t, direct)
	h := head{"example-org", "example-repo", "107", heldCommit}
	original := h.check("original", 920, "completed", "failure", "2026-12-17T02:00:00Z")
	if _, err := kept.Record(testwait.Context(t), original); err != nil {
		t.Fatal(err)
	}
	before := leaderStoredRecord(t, kept, h.key())
	readOnlyThroughTheLeader(t, direct)
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	store := openStore(t, testnats.Connect(t, unread.URL()))
	var mutations atomic.Int64
	store.testHooks.casHook = func(string) { mutations.Add(1) }
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, h.key()), -1)
	update := h.check("lint", 921, "completed", "success", "2026-12-17T03:00:00Z")
	if _, err := store.Record(testwait.Context(t), update); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Errorf("the unread named record = %v, want ErrUnreadableSubject", err)
	}
	if got := mutations.Load(); got != 0 {
		t.Errorf("the unread named record attempted %d mutations", got)
	}
	if got := leaderStoredRecord(t, kept, h.key()); got.revision != before.revision {
		t.Fatal("the unread named record changed")
	}
	unread.Heal()
	if _, err := store.Record(testwait.Context(t), update); err != nil {
		t.Fatal(err)
	}
	if got := leaderStoredRecord(t, kept, h.key()); got.state.Checks["lint"].CheckRunID != 921 || got.state.Checks["original"].Conclusion != "failure" {
		t.Fatal("the healed named record lost the update or original check")
	}
	absent := head{h.owner, h.repo, "108", h.sha}
	if _, err := store.Record(testwait.Context(t), absent.check("new", 922, "completed", "success", "2026-12-17T03:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if got := leaderStoredRecord(t, kept, absent.key()); got.state.Checks["new"].CheckRunID != 922 {
		t.Fatal("the truly absent named record was not created")
	}
}
