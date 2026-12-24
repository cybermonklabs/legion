package cistore

import (
	"errors"
	"maps"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The two commits these rows hold records of. heldCommit is written as GitHub writes a SHA-1
// repository's commit (40 hexadecimal digits) and heldCommit2 as it writes a SHA-256 one's (64),
// which some of Legion's repositories use: the commit index reads neither length.
const (
	heldCommit  = "a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0"
	heldCommit2 = "0f1e2d3c4b5a69780f1e2d3c4b5a69780f1e2d3c4b5a69780f1e2d3c4b5a6978"
)

// heldRun is the check run a delivery that names no pull request carries onto the records of its
// commit: the rerun of a check that ended after its pull request merged.
func heldRun(owner, repo, sha string) contracts.CIObservation {
	return contracts.CIObservation{
		Owner: owner, Repo: repo, SHA: sha,
		CheckName: "lint", CheckRunID: 500, URL: "https://example-host/runs/500",
		Status: "completed", Conclusion: "success", ObservedAt: "2026-12-17T03:10:00Z",
	}
}

// bucketKeys is every key the CI bucket holds, read through its jetstream handle, and no key where
// it holds none.
func bucketKeys(t *testing.T, s *Store) []string {
	t.Helper()
	keys, err := s.watcher.KV().WatchHandle().Keys(testnats.Context(t))
	if errors.Is(err, jetstream.ErrNoKeysFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("list the bucket's keys: %v", err)
	}
	return keys
}

// indexedKeys is the commit index as the store holds it, each commit with its keys.
func indexedKeys(s *Store) map[string]map[string]struct{} {
	s.mu.RLock()
	defer s.mu.RUnlock()
	index := map[string]map[string]struct{}{}
	for commit, keys := range s.commits {
		index[commit] = maps.Clone(keys)
	}
	return index
}

// copyIndex is the index the copy's own rows say the store should hold: every row of a record of a
// pull request, keyed by its commit. A row with no number is no pull request's record and is left
// out, as storedLocked leaves it out.
func copyIndex(s *Store) map[string]map[string]struct{} {
	s.mu.RLock()
	defer s.mu.RUnlock()
	want := map[string]map[string]struct{}{}
	for key, row := range s.cache.All() {
		if row.Number == "" {
			continue
		}
		commit := commitKey(row.Owner, row.Repo, row.SHA)
		if want[commit] == nil {
			want[commit] = map[string]struct{}{}
		}
		want[commit][key] = struct{}{}
	}
	return want
}

// requireIndexFollowsCopy fails unless the commit index holds exactly the keys the copy holds,
// grouped by commit, and unless it holds keys of wantKeys records: an index that followed nothing
// and a copy that holds nothing read the same way, so each row says how many records the copy is
// expected to hold.
func requireIndexFollowsCopy(t *testing.T, s *Store, what string, wantKeys int) {
	t.Helper()
	index, want := indexedKeys(s), copyIndex(s)
	if !maps.EqualFunc(index, want, func(a, b map[string]struct{}) bool { return maps.Equal(a, b) }) {
		t.Fatalf("after %s the commit index holds %v, want the copy's own records %v", what, index, want)
	}
	keys := 0
	for _, commit := range index {
		keys += len(commit)
	}
	if keys != wantKeys {
		t.Fatalf("after %s the commit index holds %d keys (%v), want %d", what, keys, index, wantKeys)
	}
}

// settledRecord writes h's record to the bucket settled at its own snapshot (putRecord), its last
// event a minute before fake's now, so a held write that changes it must re-arm it.
func settledRecord(t *testing.T, s *Store, h head, fake *clocktest.Fake) State {
	t.Helper()
	putRecord(t, s, h, func(st *State) {
		st.SettledEmitted = true
		st.EmittedCount = 1
		st.SettledHash = st.Hash()
		st.LastEventAt = fake.Now().Add(-time.Minute).UnixMilli()
		st.Webhook = true
		st.WebhookAt = st.LastEventAt
	})
	return getState(t, s, h.owner, h.repo, h.number, h.sha)
}

// A check run of a commit that names no pull request goes onto every record the store holds of
// that commit, under either spelling of the repository, and onto no record of another commit or
// another repository. Each record it changed is re-armed, so the summary loop settles it again.
// RecordHeld answers each record of the commit with what its rules decided: new for a run of a
// name the record did not hold, a repeat that changed nothing for the run's redelivery, and a
// transition for a later run of the name.
func TestRecordHeldFoldsTheRunIntoEveryRecordOfItsCommit(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	var (
		seven = head{"acme", "widgets", "7", heldCommit}
		eight = head{"Acme", "Widgets", "8", heldCommit}
		nine  = head{"acme", "widgets", "9", heldCommit2}
		other = head{"other", "repo", "7", heldCommit}
	)
	before := map[string]State{}
	for _, h := range []head{seven, eight, nine, other} {
		before[h.key()] = settledRecord(t, s, h, fake)
	}
	fake.Advance(time.Second)
	answered := func(decision Decision, changed bool) []HeldRecord {
		return []HeldRecord{
			{CIHead: contracts.CIHead{Owner: seven.owner, Repo: seven.repo, Number: seven.number, SHA: seven.sha}, Decision: decision, Changed: changed},
			{CIHead: contracts.CIHead{Owner: eight.owner, Repo: eight.repo, Number: eight.number, SHA: eight.sha}, Decision: decision, Changed: changed},
		}
	}
	records, err := s.RecordHeld(t.Context(), heldRun("acme", "widgets", heldCommit))
	if err != nil {
		t.Fatalf("record the run onto the held records: %v", err)
	}
	if want := answered(DecisionNew, true); !slices.Equal(records, want) {
		t.Fatalf("RecordHeld answered %+v, want %+v, in that order", records, want)
	}
	for _, h := range []head{seven, eight} {
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		run, held := st.Checks["lint"]
		if !held || run.CheckRunID != 500 || run.Conclusion != "success" {
			t.Fatalf("the record of %s holds lint %+v, want the run 500 that named no pull request", h.key(), run)
		}
		if st.SettledEmitted || st.Generation <= before[h.key()].Generation {
			t.Fatalf("the record of %s is settled=%t at generation %d, want it re-armed past generation %d",
				h.key(), st.SettledEmitted, st.Generation, before[h.key()].Generation)
		}
	}
	for _, h := range []head{nine, other} {
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		if _, wrote := st.Checks["lint"]; wrote || st.Generation != before[h.key()].Generation {
			t.Fatalf("the record of %s changed to generation %d holding %v, want the record of another commit or repository untouched at generation %d",
				h.key(), st.Generation, st.Checks, before[h.key()].Generation)
		}
	}
	redelivered, err := s.RecordHeld(t.Context(), heldRun("acme", "widgets", heldCommit))
	if want := answered(DecisionRepeat, false); err != nil || !slices.Equal(redelivered, want) {
		t.Fatalf("RecordHeld of the run's redelivery answered %+v, %v, want %+v: each record held the run already", redelivered, err, want)
	}
	rerun := heldRun("acme", "widgets", heldCommit)
	rerun.CheckRunID, rerun.URL, rerun.ObservedAt = 501, "https://example-host/runs/501", "2026-12-17T03:20:00Z"
	rerunRecords, err := s.RecordHeld(t.Context(), rerun)
	if want := answered(DecisionTransition, true); err != nil || !slices.Equal(rerunRecords, want) {
		t.Fatalf("RecordHeld of a later run of the name answered %+v, %v, want %+v", rerunRecords, err, want)
	}
}

// A held write makes no record. A commit the store holds no record of takes the delivery nowhere,
// and a key the copy still holds that the bucket no longer does is never written again: the record
// a purge took away would otherwise be made afresh, keyed by a pull request whose head has moved
// on, and kept for the bucket's whole age.
func TestRecordHeldMakesNoRecord(t *testing.T) {
	t.Run("a commit with no record", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s := openStore(t, conn)
		keys := bucketKeys(t, s)
		heads, err := s.RecordHeld(t.Context(), heldRun("acme", "widgets", heldCommit))
		if err != nil || len(heads) != 0 {
			t.Fatalf("RecordHeld at a commit with no record answered %+v, %v, want no head and no error", heads, err)
		}
		if got := bucketKeys(t, s); len(got) != len(keys) {
			t.Fatalf("the bucket holds %v, want the %v it held before a held write at a commit with no record", got, keys)
		}
	})
	t.Run("a key the copy holds that the bucket does not", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s := openStore(t, conn)
		h := head{"acme", "widgets", "42", heldCommit}
		// The copy's row of a record purged from the bucket before the copy heard of it: the
		// store's own hooks index it, as they index a row the watcher delivers.
		purged := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Generation: 1, Schema: recordSchema}
		_, epoch := s.watcher.Handle()
		s.mu.Lock()
		s.cache.Put(s.watcher, epoch, h.key(), cachedOf(purged, 1), 1)
		s.mu.Unlock()
		if heads := s.heldHeads(h.owner, h.repo, h.sha); len(heads) != 1 {
			t.Fatalf("the commit index names %+v for the purged key, want the one row the copy holds", heads)
		}
		heads, err := s.RecordHeld(t.Context(), heldRun(h.owner, h.repo, h.sha))
		if err != nil || len(heads) != 0 {
			t.Fatalf("RecordHeld onto a key the bucket does not hold answered %+v, %v, want no head written and no error", heads, err)
		}
		if keys := bucketKeys(t, s); len(keys) != 0 {
			t.Fatalf("the bucket holds %v after a held write onto a key it does not hold, want no record made", keys)
		}
	})
}

// staleKV is the CI bucket as a copy behind the stream's leader answers it: a direct read of key
// answers it missing, though the leader holds it. The leader's own read is the store's other handle
// (bus.KeyValue.GetFromLeader), which this wrapper does not reach.
type staleKV struct {
	natsgo.KeyValue
	key   string
	reads atomic.Int64
}

func (kv *staleKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if key == kv.key {
		kv.reads.Add(1)
		return nil, natsgo.ErrKeyNotFound
	}
	return kv.KeyValue.Get(key)
}

// A held write that a copy of the bucket behind its leader answers missing reads the record from
// the leader before it gives up on it: the record the index names is held, and the delivery is
// written onto it rather than dropped with a 200.
func TestRecordHeldConfirmsAMissingRecordWithTheLeader(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	h := head{"acme", "widgets", "7", heldCommit}
	settledRecord(t, s, h, fake)
	stale := &staleKV{KeyValue: s.watcher.KV().Legacy(), key: h.key()}
	useKV(t, s, stale)
	fake.Advance(time.Second)
	heads, err := s.RecordHeld(t.Context(), heldRun(h.owner, h.repo, h.sha))
	if err != nil || len(heads) != 1 || heads[0].Number != h.number {
		t.Fatalf("RecordHeld with a direct read that answers the record missing answered %+v, %v, want #%s written", heads, err, h.number)
	}
	if stale.reads.Load() == 0 {
		t.Fatal("the held write read nothing through the stale copy, so this row proves nothing of a stale miss")
	}
	if run, held := getState(t, s, h.owner, h.repo, h.number, h.sha).Checks["lint"]; !held || run.CheckRunID != 500 {
		t.Fatalf("the record of %s holds lint %+v, want the run 500 the stale copy's miss must not drop", h.key(), run)
	}
}

// A completed check suite that names no pull request goes onto the records of its commit as a
// listed one would: the suite is recorded, the record re-armed, and its webhook mark kept.
func TestRecordHeldFoldsACompletedSuiteIntoTheRecordsOfItsCommit(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	h := head{"acme", "widgets", "7", heldCommit}
	before := settledRecord(t, s, h, fake)
	fake.Advance(time.Second)
	suite := contracts.CIObservation{
		Owner: "Acme", Repo: "Widgets", SHA: heldCommit,
		SuiteID: "901", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "failure",
		ObservedAt: "2026-12-17T03:10:00Z", SuiteListsNoPullRequest: true,
	}
	heads, err := s.RecordHeld(t.Context(), suite)
	if err != nil || len(heads) != 1 || heads[0].Number != h.number {
		t.Fatalf("RecordHeld of a completed suite answered %+v, %v, want #%s written", heads, err, h.number)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if got, held := st.Suites["901"]; !held || got.Status != "completed" || got.Conclusion != "failure" || !got.NoPullRequest {
		t.Fatalf("the record of %s holds suite 901 %+v, want the completed suite that named no pull request", h.key(), got)
	}
	if st.SettledEmitted || st.Generation <= before.Generation {
		t.Fatalf("the record of %s is settled=%t at generation %d, want it re-armed past generation %d", h.key(), st.SettledEmitted, st.Generation, before.Generation)
	}
	if !st.Webhook || st.WebhookAt != before.WebhookAt {
		t.Fatalf("the held suite moved the record's mark to %t at %d, want it kept at %d", st.Webhook, st.WebhookAt, before.WebhookAt)
	}
}

// The commit index holds what the copy holds, through every way the copy takes a row and gives one
// up: a record stored and stored again, a delete marker and a purge, the sweep of a completed read
// of the whole bucket, the expiry sweep's own drop, and a bucket deleted and created again.
func TestTheCommitIndexFollowsTheCopy(t *testing.T) {
	t.Run("a put and an update", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		fake := standingFake()
		s := openStore(t, conn, WithClock(stampsOn(t, fake)))
		h := head{"acme", "widgets", "7", heldCommit}
		settledRecord(t, s, h, fake)
		requireIndexFollowsCopy(t, s, "the record's first write", 1)
		putRecord(t, s, h, func(st *State) { st.LastEventAt = fake.Now().UnixMilli() })
		requireIndexFollowsCopy(t, s, "the record's second write", 1)
	})
	t.Run("a delete marker and a purge", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		fake := standingFake()
		s := openStore(t, conn, WithClock(stampsOn(t, fake)))
		deleted := head{"acme", "widgets", "7", heldCommit}
		purged := head{"acme", "widgets", "8", heldCommit}
		settledRecord(t, s, deleted, fake)
		settledRecord(t, s, purged, fake)
		requireIndexFollowsCopy(t, s, "two records of one commit", 2)
		if err := s.watcher.KV().WatchHandle().Delete(testnats.Context(t), deleted.key()); err != nil {
			t.Fatalf("delete the record: %v", err)
		}
		waitDropped(t, s, deleted.key())
		requireIndexFollowsCopy(t, s, "a delete marker", 1)
		if err := s.watcher.KV().WatchHandle().Purge(testnats.Context(t), purged.key()); err != nil {
			t.Fatalf("purge the record: %v", err)
		}
		waitDropped(t, s, purged.key())
		requireIndexFollowsCopy(t, s, "a purge", 0)
	})
	t.Run("a completed read's sweep", func(t *testing.T) {
		h := head{"example-org", "example-repo", "80", heldCommit}
		s, conn := expiredHead(t, h, "completed", "success")
		requireIndexFollowsCopy(t, s, "a record the bucket's MaxAge expired, which the copy still holds", 1)
		if err := s.Rewatch(t.Context(), conn); err != nil {
			t.Fatalf("rewatch: %v", err)
		}
		waitDropped(t, s, h.key())
		requireIndexFollowsCopy(t, s, "the sweep of a completed read of the whole bucket", 0)
	})
	t.Run("an expiry drop", func(t *testing.T) {
		h := head{"example-org", "example-repo", "81", heldCommit}
		s, _ := expiredHead(t, h, "completed", "success")
		requireIndexFollowsCopy(t, s, "a record the bucket's MaxAge expired", 1)
		if err := s.learnMaxAge(); err != nil {
			t.Fatalf("read the bucket's MaxAge: %v", err)
		}
		s.sweepExpired()
		requireIndexFollowsCopy(t, s, "the expiry sweep", 0)
	})
	t.Run("a recreated bucket's read", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		fake := standingFake()
		s := openStore(t, conn, WithClock(stampsOn(t, fake)))
		gone := head{"acme", "widgets", "7", heldCommit}
		settledRecord(t, s, gone, fake)
		if err := s.watcher.KV().Streams().DeleteKeyValue(testnats.Context(t), bus.CIStateBucket); err != nil {
			t.Fatalf("delete the bucket: %v", err)
		}
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("jetstream: %v", err)
		}
		testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour})
		if err := s.Rewatch(t.Context(), conn); err != nil {
			t.Fatalf("rewatch: %v", err)
		}
		waitDropped(t, s, gone.key())
		requireIndexFollowsCopy(t, s, "the read of a recreated bucket", 0)
		fresh := head{"acme", "widgets", "9", heldCommit}
		settledRecord(t, s, fresh, fake)
		requireIndexFollowsCopy(t, s, "the first record of the recreated bucket", 1)
	})
}

// waitDropped waits until the copy holds no row of key.
func waitDropped(t *testing.T, s *Store, key string) {
	t.Helper()
	testwait.Until(t, "the copy to drop its row of "+key, func() (bool, bool) {
		row, _ := copyHolds(s, key)
		return row, !row
	})
}

// A held write leaves the record's webhook mark as it finds it: a record Dispatch's read made
// stays unmarked, so Dispatch's pass keeps reading its head on its own wait, and a record a
// webhook wrote keeps the time of that mark.
func TestRecordHeldKeepsTheWebhookMarkAsFound(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	read := head{"acme", "widgets", "7", heldCommit}
	webhook := head{"acme", "widgets", "8", heldCommit}
	if _, err := s.recordRuns(t.Context(), []contracts.CIObservation{read.check("build", 801, "completed", "success", "2026-12-17T03:00:00Z")}); err != nil {
		t.Fatalf("record the head Dispatch read: %v", err)
	}
	if err := recordCheck(s, webhook.owner, webhook.repo, webhook.number, webhook.sha, "build", "802", "https://example-host/runs/802", "completed", "success", "2026-12-17T03:00:00Z"); err != nil {
		t.Fatalf("record the webhook's run: %v", err)
	}
	for _, h := range []head{read, webhook} {
		waitCached(t, s, h.key(), func(cached State) bool { return len(cached.Checks) == 1 })
	}
	marked := getState(t, s, webhook.owner, webhook.repo, webhook.number, webhook.sha)
	if !marked.Webhook || marked.WebhookAt == 0 {
		t.Fatalf("the webhook's record is marked %t at %d, want the mark and its time", marked.Webhook, marked.WebhookAt)
	}
	fake.Advance(time.Minute)
	if _, err := s.RecordHeld(t.Context(), heldRun("acme", "widgets", heldCommit)); err != nil {
		t.Fatalf("record the run onto the held records: %v", err)
	}
	if st := getState(t, s, read.owner, read.repo, read.number, read.sha); st.Webhook || st.WebhookAt != 0 {
		t.Fatalf("a held write marked the record Dispatch's read made: webhook=%t at %d, want it unmarked", st.Webhook, st.WebhookAt)
	}
	if st := getState(t, s, webhook.owner, webhook.repo, webhook.number, webhook.sha); !st.Webhook || st.WebhookAt != marked.WebhookAt {
		t.Fatalf("a held write moved the webhook record's mark to %t at %d, want it kept at %d", st.Webhook, st.WebhookAt, marked.WebhookAt)
	}
}
