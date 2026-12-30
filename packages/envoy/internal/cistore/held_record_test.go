package cistore

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	heldCommit  = "a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0"
	heldCommit2 = "0f1e2d3c4b5a69780f1e2d3c4b5a69780f1e2d3c4b5a69780f1e2d3c4b5a6978"
)

func heldRun(owner, repo, sha string) contracts.CIObservation {
	return contracts.CIObservation{
		Owner: owner, Repo: repo, SHA: sha,
		CheckName: "lint", CheckRunID: 500, URL: "https://example-host/runs/500",
		Status: "completed", Conclusion: "success", ObservedAt: "2026-12-17T03:10:00Z",
	}
}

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

func indexedKeys(s *Store) map[string]map[string]struct{} {
	s.mu.RLock()
	defer s.mu.RUnlock()
	index := map[string]map[string]struct{}{}
	for commit, keys := range s.commits {
		index[commit] = maps.Clone(keys)
	}
	return index
}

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

func TestRecordHeldFoldsTheRunIntoEveryRecordOfItsCommit(t *testing.T) {
	t.Parallel()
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

func TestRecordHeldMakesNoRecord(t *testing.T) {
	t.Parallel()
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
		purged := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Generation: 1, Schema: recordSchema}
		_, epoch := s.watcher.Handle()
		s.mu.Lock()
		s.cache.Put(s.watcher, epoch, h.key(), cachedOf(purged, 1, ""), 1)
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

func TestRecordHeldOmitsARecordDeletedBeforeItsRetry(t *testing.T) {
	for _, kind := range []string{"check run", "suite facts", "status", "job attempt", "dropped run"} {
		for _, recreate := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/recreate=%t", kind, recreate), func(t *testing.T) {
				conn, cleanup := connectNATS(t)
				defer cleanup()
				s := openStore(t, conn)
				h := head{"acme", "widgets", "7", heldCommit}
				run := heldRun(h.owner, h.repo, h.sha)
				run.SuiteID = "9021"
				status := heldStatus(h.owner, h.repo, h.sha, "success", "2026-12-17T03:10:00Z")
				facts := contracts.SuiteEventObservation{Owner: h.owner, Repo: h.repo, SHA: h.sha, SuiteID: "9021", Event: "pull_request", Attempt: 2}
				putRecord(t, s, h, func(st *State) {
					if kind == "check run" {
						st.Checks[run.CheckName] = Check{
							Name: run.CheckName, CheckRunID: checkRunID(run.CheckRunID), URL: run.URL,
							Status: run.Status, Conclusion: run.Conclusion, ObservedAt: run.ObservedAt,
						}
					}
					if !recreate {
						return
					}
					switch kind {
					case "suite facts":
						st.SuiteFacts = map[string]SuiteFacts{"9021": {Event: "pull_request", Attempts: []Attempt{{Number: 2}}}}
					case "status":
						st.Statuses = map[string]Status{status.Context: {
							ID: status.ID, Context: status.Context, State: status.State, CreatedAt: status.CreatedAt,
							URL: status.URL, Description: status.Description,
						}}
					case "job attempt":
						st.JobAttempts = map[checkRunID]int{500: 2}
					case "dropped run":
						st.DroppedRuns = map[string][]checkRunID{"9000": {500}}
					}
				})
				record := func() ([]HeldRecord, error) {
					switch kind {
					case "check run":
						return s.RecordHeld(t.Context(), run)
					case "suite facts":
						return s.RecordSuiteEventHeld(t.Context(), facts)
					case "status":
						return s.RecordStatusHeld(t.Context(), status)
					}
					var decision Decision
					var err error
					if kind == "job attempt" {
						decision, err = s.NoteJobAttempt(t.Context(), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 500, Attempt: 2})
					} else {
						decision, err = s.NoteDroppedRun(t.Context(), droppedRun(h, "", 500))
					}
					if decision == "" {
						return nil, err
					}
					return []HeldRecord{{Decision: decision}}, err
				}
				ctx := testnats.Context(t)
				entered, release := make(chan struct{}), make(chan struct{})
				var releaseOnce sync.Once
				releaseLead := func() { releaseOnce.Do(func() { close(release) }) }
				t.Cleanup(releaseLead)
				calls, deleteAt := 0, 1
				if recreate {
					deleteAt = 2
				}
				var deleteErr error
				s.casHook = func(key string) {
					if key != h.key() {
						return
					}
					calls++
					if recreate && calls == 1 {
						close(entered)
						<-release
					}
					if calls == deleteAt {
						deleteErr = s.watcher.KV().WatchHandle().Delete(ctx, key)
					}
				}
				lead, other := make(chan error, 1), make(chan error, 1)
				if recreate {
					go func() {
						_, err := s.Record(t.Context(), h.check("deploy", 9101, "completed", "success", "2026-12-17T03:00:00Z"))
						lead <- err
					}()
					testwait.Receive(t, "the leading write to reach its compare-and-swap", entered)
				}
				type answer struct {
					records []HeldRecord
					err     error
				}
				held := make(chan answer, 1)
				go func() {
					records, err := record()
					held <- answer{records, err}
				}()
				if recreate {
					testwait.Eventually(t, "the held write to queue behind the leading write", func() bool { return queued(s, h.key()) == 1 })
					go func() {
						_, err := s.Record(t.Context(), h.check("e2e", 9102, "completed", "success", "2026-12-17T03:00:00Z"))
						other <- err
					}()
					testwait.Eventually(t, "the other mutation to join the held write's batch", func() bool { return queued(s, h.key()) == 2 })
					releaseLead()
					if err := testwait.Receive(t, "the leading write to return", lead); err != nil {
						t.Fatalf("the leading write failed: %v", err)
					}
					if err := testwait.Receive(t, "the recreating mutation to return", other); err != nil {
						t.Fatalf("the recreating mutation failed: %v", err)
					}
				}
				got := testwait.Receive(t, "the held write to return", held)
				if calls < deleteAt || deleteErr != nil {
					t.Fatalf("deleting the record before compare-and-swap %d: %d attempts, %v", deleteAt, calls, deleteErr)
				}
				if got.err != nil || len(got.records) != 0 {
					t.Fatalf("held operation after deletion answered %+v, %v, want no contribution", got.records, got.err)
				}
				if !recreate {
					if entry, err := s.watcher.KV().WatchHandle().Get(ctx, h.key()); !errors.Is(err, jetstream.ErrKeyNotFound) {
						t.Fatalf("the deleted record is %+v, %v, want it still missing", entry, err)
					}
					return
				}
				st := getRecord(t, s, h.key()).state
				if check := st.Checks["e2e"]; len(st.Checks) != 1 || check.CheckRunID != 9102 {
					t.Fatalf("the recreated record holds %+v, want only unrelated e2e run 9102", st.Checks)
				}
				if len(st.Runs) != 0 || len(st.SuiteFacts) != 0 || len(st.Statuses) != 0 || len(st.JobAttempts) != 0 || len(st.DroppedRuns) != 0 {
					t.Fatalf("the recreated record holds skipped facts: %+v", st)
				}
			})
		}
	}
}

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

func TestRecordHeldConfirmsAMissingRecordWithTheLeader(t *testing.T) {
	t.Parallel()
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

func TestRecordHeldFoldsACompletedSuiteIntoTheRecordsOfItsCommit(t *testing.T) {
	t.Parallel()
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

func TestTheCommitIndexFollowsTheCopy(t *testing.T) {
	t.Parallel()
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

func waitDropped(t *testing.T, s *Store, key string) {
	t.Helper()
	testwait.Until(t, "the copy to drop its row of "+key, func() (bool, bool) {
		row, _ := copyHolds(s, key)
		return row, !row
	})
}

func TestRecordHeldKeepsTheWebhookMarkAsFound(t *testing.T) {
	t.Parallel()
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

func TestHeldWritersStampOnlyChangedRecords(t *testing.T) {
	for _, tc := range []struct {
		name    string
		held    func(*Store, head, contracts.RepositoryIDs) (int, error)
		webhook func(*Store, head, contracts.RepositoryIDs) error
		repeats int
	}{
		{"a check run", func(s *Store, h head, repository contracts.RepositoryIDs) (int, error) {
			observation := heldRun(h.owner, h.repo, h.sha)
			observation.Repository = repository
			records, err := s.RecordHeld(t.Context(), observation)
			return len(records), err
		}, func(s *Store, h head, repository contracts.RepositoryIDs) error {
			observation := heldRun(h.owner, h.repo, h.sha)
			observation.Number, observation.Repository = h.number, repository
			_, err := s.Record(t.Context(), observation)
			return err
		}, 2},
		{"a check suite", func(s *Store, h head, repository contracts.RepositoryIDs) (int, error) {
			observation := h.suite("901", "completed", "success", "2026-12-17T03:10:00Z")
			observation.Number, observation.Repository = "", repository
			records, err := s.RecordHeld(t.Context(), observation)
			return len(records), err
		}, func(s *Store, h head, repository contracts.RepositoryIDs) error {
			observation := h.suite("901", "completed", "success", "2026-12-17T03:10:00Z")
			observation.Repository = repository
			_, err := s.RecordSuite(t.Context(), observation)
			return err
		}, 2},
		{"a commit status", func(s *Store, h head, repository contracts.RepositoryIDs) (int, error) {
			observation := heldStatus(h.owner, h.repo, h.sha, "success", "2026-12-17T03:10:00Z")
			observation.Repository = repository
			records, err := s.RecordStatusHeld(t.Context(), observation)
			return len(records), err
		}, nil, 2},
		{"a workflow run", func(s *Store, h head, repository contracts.RepositoryIDs) (int, error) {
			records, err := s.RecordSuiteEventHeld(t.Context(), contracts.SuiteEventObservation{
				Owner: h.owner, Repo: h.repo, SHA: h.sha, Repository: repository,
				SuiteID: "901", Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "902", Attempt: 1,
			})
			return len(records), err
		}, func(s *Store, h head, repository contracts.RepositoryIDs) error {
			_, err := s.RecordSuiteEvent(t.Context(), contracts.SuiteEventObservation{
				Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Repository: repository,
				SuiteID: "901", Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "902", Attempt: 1,
			})
			return err
		}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			heads := []head{{"acme", "widgets", "7", heldCommit}, {"acme", "widgets", "8", heldCommit}}
			for i, h := range heads {
				putRecord(t, s, h, func(st *State) {
					st.RepositoryID, st.RepositoryNodeID = "100", "R_initial"
					if i == 1 {
						st.Webhook, st.WebhookAt = true, 1234
					}
				})
			}
			delivered := contracts.RepositoryIDs{ID: "200", NodeID: "R_delivered"}
			if records, err := tc.held(s, heads[0], delivered); err != nil || records != 2 {
				t.Fatalf("the first held write answered %d records, %v, want both records changed", records, err)
			}
			written := make([]storedRecord, len(heads))
			for i, h := range heads {
				written[i] = getRecord(t, s, h.key())
				st := written[i].state
				if st.RepositoryID != "200" || st.RepositoryNodeID != "R_delivered" {
					t.Fatalf("%s holds repository IDs %q %q after the held write, want 200 R_delivered", h.key(), st.RepositoryID, st.RepositoryNodeID)
				}
				if st.Webhook != (i == 1) || (i == 0 && st.WebhookAt != 0) || (i == 1 && st.WebhookAt != 1234) {
					t.Fatalf("%s has webhook mark %t at %d after the held write, want its original mark", h.key(), st.Webhook, st.WebhookAt)
				}
			}
			repeated := contracts.RepositoryIDs{ID: "300", NodeID: "R_repeated"}
			if records, err := tc.held(s, heads[0], repeated); err != nil || records != tc.repeats {
				t.Fatalf("the repeated held write answered %d records, %v, want %d", records, err, tc.repeats)
			}
			for i, h := range heads {
				got := getRecord(t, s, h.key())
				if got.revision != written[i].revision || got.state.RepositoryID != "200" || got.state.RepositoryNodeID != "R_delivered" {
					t.Fatalf("%s changed on a repeated held write: revision %d -> %d, IDs %q %q", h.key(), written[i].revision, got.revision, got.state.RepositoryID, got.state.RepositoryNodeID)
				}
				if tc.webhook == nil {
					continue
				}
				if err := tc.webhook(s, h, repeated); err != nil {
					t.Fatalf("the attributed webhook: %v", err)
				}
				got = getRecord(t, s, h.key())
				if i == 0 {
					if got.revision == written[i].revision || !got.state.Webhook || got.state.WebhookAt == 0 ||
						got.state.RepositoryID != "300" || got.state.RepositoryNodeID != "R_repeated" {
						t.Fatalf("the marking-only webhook left revision %d with mark %t at %d and IDs %q %q, want a marked write with 300 R_repeated",
							got.revision, got.state.Webhook, got.state.WebhookAt, got.state.RepositoryID, got.state.RepositoryNodeID)
					}
				} else if got.revision != written[i].revision {
					t.Fatalf("the already-marked record changed on a repeated attributed webhook: revision %d -> %d", written[i].revision, got.revision)
				}
			}
		})
	}
}

func TestHeldSuiteAndStatusKeepOnlyCompletedRecordsBeforeAnError(t *testing.T) {
	for _, kind := range []string{"suite facts", "status"} {
		t.Run(kind, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s, kv := wrapStore(t, conn, 0)
			first := head{"acme", "widgets", "7", heldCommit}
			second := head{"acme", "widgets", "8", heldCommit}
			for _, h := range []head{first, second} {
				putRecord(t, s, h, func(*State) {})
			}
			before := getRecord(t, s, second.key())
			kv.onWrite(func(call int) error {
				if call == 2 {
					return natsgo.ErrAuthorization
				}
				return nil
			})
			var records []HeldRecord
			var err error
			if kind == "status" {
				records, err = s.RecordStatusHeld(t.Context(), heldStatus(first.owner, first.repo, first.sha, "success", "2026-12-17T03:10:00Z"))
			} else {
				records, err = s.RecordSuiteEventHeld(t.Context(), contracts.SuiteEventObservation{Owner: first.owner, Repo: first.repo, SHA: first.sha, SuiteID: "9021", Event: "pull_request", Attempt: 2})
			}
			want := []HeldRecord{{CIHead: contracts.CIHead{Owner: first.owner, Repo: first.repo, Number: first.number, SHA: first.sha}, Decision: DecisionNew, Changed: true}}
			if !errors.Is(err, natsgo.ErrAuthorization) || !slices.Equal(records, want) {
				t.Fatalf("%s answered %+v, %v, want completed first record %+v beside injected error", kind, records, err, want)
			}
			if after := getRecord(t, s, second.key()); after.revision != before.revision {
				t.Fatalf("%s changed its failed head: revision %d -> %d", kind, before.revision, after.revision)
			}
		})
	}
}

func TestRecordHeldSupplementalFactsRemainARepeat(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	h := head{"acme", "widgets", "7", heldCommit}
	run := heldRun(h.owner, h.repo, h.sha)
	putRecord(t, s, h, func(st *State) {
		st.Checks[run.CheckName] = Check{
			Name: run.CheckName, CheckRunID: checkRunID(run.CheckRunID), URL: run.URL,
			Status: run.Status, Conclusion: run.Conclusion, ObservedAt: run.ObservedAt,
		}
	})
	run.SuiteID = "9021"
	records, err := s.RecordHeld(t.Context(), run)
	want := []HeldRecord{{CIHead: contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, Decision: DecisionRepeat, Changed: true}}
	if err != nil || !slices.Equal(records, want) {
		t.Fatalf("supplemental suite answered %+v, %v, want %+v", records, err, want)
	}
	if got := getRecord(t, s, h.key()).state.Checks["lint"]; got.CheckRunID != 500 || got.SuiteID != "9021" {
		t.Fatalf("the supplemental write holds lint %+v, want run500 with suite9021", got)
	}
}
