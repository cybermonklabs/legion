package cistore

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// connectNATS connects to the package's shared NATS server, in the JetStream account
// testnats.URL hands t, where no earlier test made a CI bucket. The connection is a fixture's
// (bustest.Connect), so Open creates the bucket it finds missing.
func connectNATS(t testing.TB) (*natsgo.Conn, func()) {
	t.Helper()
	conn := bustest.Connect(t, testnats.URL(t))
	return conn, conn.Close
}

// openStore opens with the test's IO timeout clock, then the caller's options, and waits for its
// cache. An explicit WithClock replaces that default for tests that measure the store's bounds.
func openStore(t testing.TB, conn *natsgo.Conn, options ...Option) *Store {
	t.Helper()
	return openStoreWithTTL(t, conn, time.Hour, options...)
}

// openStoreWithTTL is openStore with the bucket's expiry ttl.
func openStoreWithTTL(t testing.TB, conn *natsgo.Conn, ttl time.Duration, options ...Option) *Store {
	t.Helper()
	defaults := []Option{WithReplicas(1), WithTTL(ttl), WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real()))}
	st, err := Open(t.Context(), conn, logging.New("test"), append(defaults, options...)...)
	if err != nil {
		t.Fatalf("open cistore: %v", err)
	}
	t.Cleanup(func() { forgetTestSummarizer(st) })
	if err := st.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("cache not ready: %v", err)
	}
	return st
}

// standingFake is a fake clock for a row's stores (WithClock) that stands until the row moves it:
// the stores stamp every record and claim at its moment, runSummaryTick runs each pass there, and
// the row takes each moment it writes or judges from it, so no verdict reads the wall clock. A
// store's own waits run on it too (a write's budget and backoff, a caller's RecordWait), and none
// of them ends while it stands: a row whose store loses a compare-and-swap takes stampsOn instead.
func standingFake() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 9, 7, 4, 0, 0, 0, time.UTC))
}

// stampsOn keeps fake timestamps and real compare-and-swap backoffs, while IO timeouts use the
// test's wall-clock give-up. Moving the stamp clock must not end a pending IO call.
func stampsOn(t testing.TB, fake *clocktest.Fake) clock.Clock {
	return clocktest.TimeoutsAtGiveUp(t, clocktest.WithNow(clock.Real(), fake.Now))
}

// recordFor returns f's error, or an error once the shared wait gives up on f's return: a record
// that a broken hand-over leaves waiting on its record's writer fails its test, naming what, the
// record it waited for, instead of hanging the package until go test's alarm. Its callers,
// recordCheck, recordSuite and record, take no t (the package's other test files call them so), so
// the wait is testwait.ReceiveInHelper's, whose bound is every shared wait's, the test binary's
// deadline less the margin, and whose give-up names this helper and what.
func recordFor(what string, f func() error) error {
	done := make(chan error, 1)
	go func() { done <- f() }()
	err, waitErr := testwait.ReceiveInHelper("cistore's recordFor", what, done)
	if waitErr != nil {
		return waitErr
	}
	return err
}

func recordCheck(s *Store, owner, repo, number, sha, checkName, checkRunID, url, status, conclusion, observedAt string) error {
	id, err := strconv.ParseUint(checkRunID, 10, 64)
	if err != nil {
		return err
	}
	return recordFor(fmt.Sprintf("Record of check %s (run %s, %s) on %s to return", checkName, checkRunID, status, Key(owner, repo, number, sha)), func() error {
		return errorOf(s.Record(context.Background(), contracts.CIObservation{
			Owner:      owner,
			Repo:       repo,
			Number:     number,
			SHA:        sha,
			CheckName:  checkName,
			CheckRunID: id,
			URL:        url,
			Status:     status,
			Conclusion: conclusion,
			ObservedAt: observedAt,
		}))
	})
}

// errorOf is the error of a Record or RecordSuite call, for a caller that judges the write alone
// and not what the record decided.
func errorOf(_ Decision, err error) error {
	return err
}

// assertCheckRuns fails unless the settlement's attempt set is exactly want.
func assertCheckRuns(t *testing.T, runs []CheckRunRef, want map[string]uint64) {
	t.Helper()
	got := map[string]uint64{}
	for _, run := range runs {
		if _, dup := got[run.Name]; dup {
			t.Fatalf("check_runs repeats %q: %+v", run.Name, runs)
		}
		got[run.Name] = run.ID
	}
	if len(got) != len(want) {
		t.Fatalf("check_runs = %+v, want %v", runs, want)
	}
	for name, id := range want {
		if got[name] != id {
			t.Fatalf("check_runs[%s] = %d, want %d (set %+v)", name, got[name], id, runs)
		}
	}
}

// maxCheckRunID is the highest id in a settlement's attempt set, for tests
// whose subject is a genuinely higher global maximum.
func maxCheckRunID(runs []CheckRunRef) uint64 {
	var max uint64
	for _, run := range runs {
		if run.ID > max {
			max = run.ID
		}
	}
	return max
}

func recordSuite(s *Store, owner, repo, number, sha, suiteID, status, conclusion, appID, observedAt string) error {
	return recordFor(fmt.Sprintf("RecordSuite of suite %s (%s) on %s to return", suiteID, status, Key(owner, repo, number, sha)), func() error {
		return errorOf(s.RecordSuite(context.Background(), contracts.CIObservation{
			Owner:      owner,
			Repo:       repo,
			Number:     number,
			SHA:        sha,
			SuiteID:    suiteID,
			AppID:      appID,
			Status:     status,
			Conclusion: conclusion,
			ObservedAt: observedAt,
		}))
	})
}

// getState reads the durable state directly (bypassing the eventually-consistent
// cache) so assertions are deterministic right after a write. It reads through the bucket's
// jetstream handle, whose Get takes the test's deadline as its context (testnats.Context).
func getState(t *testing.T, s *Store, owner, repo, number, sha string) State {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), Key(owner, repo, number, sha))
	if err != nil {
		t.Fatalf("kv get: %v", err)
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	return st
}

// useKV rebuilds the store's watcher over kv, a wrapper of its bucket handle that watches through
// the handle's own jetstream one, so the store writes through kv from here on. A write the store
// sends under its caller's context goes through the jetstream handle, so kv's jetstream twin is
// installed there when kv has one (watchHandleFor). The replaced watcher is stopped first.
func useKV(t testing.TB, s *Store, kv natsgo.KeyValue) {
	t.Helper()
	base := s.watcher.KV()
	s.watcher.Stop()
	s.watcher = kvwatch.New("cistore", bus.NewKeyValue(kv, watchHandleFor(kv, base.WatchHandle()), base.Streams()), ciCache{s})
	s.watcher.Start()
	if err := s.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the rebuilt watcher: %v", err)
	}
}

type interleavingKV struct {
	natsgo.KeyValue
	beforeGet   func(string)
	afterGet    func(string)
	afterUpdate func(string, []byte, uint64)
}

func (kv *interleavingKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if kv.beforeGet != nil {
		kv.beforeGet(key)
	}
	entry, err := kv.KeyValue.Get(key)
	if err == nil && kv.afterGet != nil {
		kv.afterGet(key)
	}
	return entry, err
}

func (kv *interleavingKV) Update(key string, value []byte, revision uint64) (uint64, error) {
	updated, err := kv.KeyValue.Update(key, value, revision)
	if err == nil && kv.afterUpdate != nil {
		kv.afterUpdate(key, value, updated)
	}
	return updated, err
}
func TestStateUnmarshalJSONAcceptsLegacyAndNumericCheckRunIDs(t *testing.T) {
	for name, checkRunID := range map[string]string{
		"legacy string": `"987654321"`,
		"number":        "987654321",
	} {
		t.Run(name, func(t *testing.T) {
			var state State
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{"checks":{"build":{"check_run_id":%s}}}`, checkRunID)), &state); err != nil {
				t.Fatalf("unmarshal state: %v", err)
			}
			if got := state.Checks["build"].CheckRunID; got != 987654321 {
				t.Fatalf("check_run_id = %d, want 987654321", got)
			}
		})
	}
}

func TestStateUnmarshalJSONKeepsChecksWithoutRunIDs(t *testing.T) {
	legacy := `{"owner":"example-org","repo":"example-repo","number":"42","sha":"abcdef1234567890abcdef1234567890abcdef12",` +
		`"checks":{"build":{"status":"completed","conclusion":"failure","updated_at":"2026-09-01T00:00:00Z"},` +
		`"lint":{"status":"completed","conclusion":"success"}},"generation":3,"settled_emitted":true}`
	var state State
	if err := json.Unmarshal([]byte(legacy), &state); err != nil {
		t.Fatalf("unmarshal legacy state: %v", err)
	}
	if len(state.Checks) != 2 {
		t.Fatalf("legacy checks = %+v, want both checks", state.Checks)
	}
	if state.Checks["build"].CheckRunID != 0 ||
		state.Checks["build"].Conclusion != "failure" ||
		state.Checks["build"].ObservedAt != "2026-09-01T00:00:00Z" {
		t.Fatalf("legacy build = %+v, want retained failed check without an id and its legacy timestamp", state.Checks["build"])
	}
	if state.Generation != 3 || state.EmittedCount != 1 || !state.SettledEmitted || state.SHA == "" {
		t.Fatalf("other fields lost on decode: %+v", state)
	}
	if settlementReady(state) {
		t.Fatalf("all-legacy terminal state is ready: %+v", state)
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal legacy state: %v", err)
	}
	if strings.Contains(string(encoded), `"check_run_id":0`) {
		t.Fatalf("reencoded legacy state wrote a zero check run id: %s", encoded)
	}
	if !strings.Contains(string(encoded), `"observed_at":"2026-09-01T00:00:00Z"`) ||
		strings.Contains(string(encoded), `"updated_at"`) {
		t.Fatalf("legacy timestamp did not reencode as observed_at: %s", encoded)
	}
}

func TestStateUnmarshalJSONMapsLegacyCheckUpdatedAtToObservedAt(t *testing.T) {
	legacy := `{"owner":"example-org","repo":"example-repo","number":"42","sha":"abcdef1234567890abcdef1234567890abcdef12",` +
		`"checks":{"build":{"check_run_id":"900","status":"completed","conclusion":"success","updated_at":"2026-09-07T03:00:00Z"},` +
		`"lint":{"check_run_id":"901","status":"completed","conclusion":"failure","updated_at":"2026-09-07T03:01:00Z"}}}`
	var state State
	if err := json.Unmarshal([]byte(legacy), &state); err != nil {
		t.Fatalf("unmarshal legacy state: %v", err)
	}
	if state.Checks["build"].ObservedAt != "2026-09-07T03:00:00Z" ||
		state.Checks["lint"].ObservedAt != "2026-09-07T03:01:00Z" {
		t.Fatalf("legacy timestamps were not mapped to observed_at: %+v", state.Checks)
	}
	if !settlementReady(state) {
		t.Fatalf("legacy terminal state is not ready: %+v", state)
	}
}

func TestRecordAccumulatesChecks(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)

	if err := recordCheck(s, "sjawhar", "legion", "42", "abc123", "build", "1", "", "completed", "success", ""); err != nil {
		t.Fatalf("record build: %v", err)
	}
	before := getState(t, s, "sjawhar", "legion", "42", "abc123")
	if err := recordCheck(s, "sjawhar", "legion", "42", "abc123", "test", "1", "", "in_progress", "", ""); err != nil {
		t.Fatalf("record test: %v", err)
	}
	st := getState(t, s, "sjawhar", "legion", "42", "abc123")

	if len(st.Checks) != 2 {
		t.Fatalf("expected 2 checks, got %d: %+v", len(st.Checks), st.Checks)
	}
	if st.Checks["build"].Conclusion != "success" {
		t.Errorf("build conclusion = %q, want success", st.Checks["build"].Conclusion)
	}
	if st.Checks["test"].Status != "in_progress" {
		t.Errorf("test status = %q, want in_progress", st.Checks["test"].Status)
	}
	if st.LastEventAt < before.LastEventAt {
		t.Errorf("LastEventAt regressed: %d < %d", st.LastEventAt, before.LastEventAt)
	}
	if st.Owner != "sjawhar" || st.Repo != "legion" || st.Number != "42" || st.SHA != "abc123" {
		t.Errorf("identity mismatch: %+v", st)
	}
}

func TestRecordStartsGenerationAtZero(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)

	if err := recordCheck(s, "example-org", "example-repo", "42", "abcdef1234567", "build", "1", "https://example.test/1", "completed", "success", ""); err != nil {
		t.Fatalf("record check: %v", err)
	}
	if generation := getState(t, s, "example-org", "example-repo", "42", "abcdef1234567").Generation; generation != 0 {
		t.Fatalf("new state generation = %d, want 0", generation)
	}
}

func TestRecordConcurrentNoLostUpdate(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)

	const n = 12
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		name := "check-" + string(rune('a'+i))
		go func() {
			defer wg.Done()
			errs <- recordCheck(s, "o", "r", "1", "sha", name, "1", "", "completed", "success", "")
		}()
	}
	waitAll(t, &wg, "the concurrent records")
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent record failed: %v", err)
		}
	}

	st := getState(t, s, "o", "r", "1", "sha")
	if len(st.Checks) != n {
		t.Fatalf("expected %d checks after concurrent records (CAS retry), got %d", n, len(st.Checks))
	}
}

func TestHashStableAndOrderIndependent(t *testing.T) {
	a := State{Checks: map[string]Check{
		"x": {Status: "completed", Conclusion: "success"},
		"y": {Status: "in_progress"},
	}}
	b := State{Checks: map[string]Check{
		"y": {Status: "in_progress"},
		"x": {Status: "completed", Conclusion: "success"},
	}}
	if a.Hash() != b.Hash() {
		t.Fatalf("hash should be order-independent: %s != %s", a.Hash(), b.Hash())
	}
	c := State{Checks: map[string]Check{
		"x": {Status: "completed", Conclusion: "failure"},
		"y": {Status: "in_progress"},
	}}
	if a.Hash() == c.Hash() {
		t.Fatalf("hash should change when a conclusion changes")
	}
}

func TestListReflectsRecords(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)

	if err := recordCheck(s, "o", "r", "7", "sha7", "build", "1", "", "completed", "success", ""); err != nil {
		t.Fatalf("record: %v", err)
	}
	testwait.Until(t, "List to reflect the record of 7", func() ([]State, bool) {
		list := s.List()
		return list, len(list) == 1 && list[0].Number == "7"
	})
}

func TestRecordIgnoresStaleCheckRunID(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)

	if err := recordCheck(s,
		"example-org", "example-repo", "42", "abcdef1234567",
		"unit-tests", "200", "https://example-host/checks/200", "completed", "failure", "",
	); err != nil {
		t.Fatalf("record latest attempt: %v", err)
	}
	if err := recordCheck(s,
		"example-org", "example-repo", "42", "abcdef1234567",
		"unit-tests", "199", "https://example-host/checks/199", "in_progress", "", "",
	); err != nil {
		t.Fatalf("record stale attempt: %v", err)
	}

	check := getState(t, s, "example-org", "example-repo", "42", "abcdef1234567").Checks["unit-tests"]
	if check.CheckRunID != 200 || check.URL != "https://example-host/checks/200" ||
		check.Status != "completed" || check.Conclusion != "failure" {
		t.Fatalf("stale attempt overwrote latest check: %+v", check)
	}
}

func TestRecordIgnoresOlderObservationForSameRunAndSuite(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	// The store stamps the records on a fake that stands, and the claim below runs at its moment:
	// the claim is due on the stamp alone, however long the records before it took.
	fake := standingFake()
	s := openStore(t, conn, WithClock(fake))

	const (
		owner      = "example-org"
		repo       = "example-repo"
		number     = "42"
		sha        = "abcdef1234567"
		completed  = "2026-09-07T03:00:00Z"
		inProgress = "2026-09-07T02:00:00Z"
	)
	if err := recordCheck(s,
		owner, repo, number, sha, "unit-tests", "200", "https://example-host/checks/200",
		"completed", "failure", completed,
	); err != nil {
		t.Fatalf("record completed check: %v", err)
	}
	if err := recordCheck(s,
		owner, repo, number, sha, "unit-tests", "200", "https://example-host/checks/200",
		"in_progress", "", inProgress,
	); err != nil {
		t.Fatalf("record delayed check: %v", err)
	}
	check := getState(t, s, owner, repo, number, sha).Checks["unit-tests"]
	if check.Status != "completed" || check.Conclusion != "failure" {
		t.Fatalf("delayed check re-armed state: %+v", check)
	}

	if err := recordSuite(s, owner, repo, number, sha, "900", "completed", "success", "77", completed); err != nil {
		t.Fatalf("record completed suite: %v", err)
	}
	if err := recordSuite(s, owner, repo, number, sha, "900", "in_progress", "", "77", inProgress); err != nil {
		t.Fatalf("record delayed suite: %v", err)
	}
	suite := getState(t, s, owner, repo, number, sha).Suites["900"]
	if suite.Status != "completed" || suite.Conclusion != "success" {
		t.Fatalf("delayed suite re-armed state: %+v", suite)
	}
	state := getState(t, s, owner, repo, number, sha)
	claimedState, claimed, err := s.ClaimSettlement(Key(owner, repo, number, sha), state.Hash(), state.Generation, fake.Now().UnixMilli(), 0)
	if err != nil {
		t.Fatalf("claim settlement: %v", err)
	}
	if !claimed {
		t.Fatal("claim settlement did not claim completed state")
	}
	marked, err := s.MarkSettled(Key(owner, repo, number, sha), claimedState)
	if err != nil {
		t.Fatalf("mark settled: %v", err)
	}
	if !marked {
		t.Fatal("mark settled did not mark claimed state")
	}
	if err := recordCheck(s, owner, repo, number, sha, "unit-tests", "200", "https://example-host/checks/200", "in_progress", "", inProgress); err != nil {
		t.Fatalf("record delayed check after settlement: %v", err)
	}
	if err := recordSuite(s, owner, repo, number, sha, "900", "in_progress", "", "77", inProgress); err != nil {
		t.Fatalf("record delayed suite after settlement: %v", err)
	}
	if !getState(t, s, owner, repo, number, sha).SettledEmitted {
		t.Fatal("delayed observations re-armed settled state")
	}
}

func TestRewatchRestartsStoppedWatcher(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)

	url := conn.ConnectedUrl()
	conn.Close()
	testwait.Until(t, "the stopped watcher to become unhealthy", func() (error, bool) {
		err := s.WatchErr()
		return err, err != nil
	})
	if err := s.Ping(); err == nil {
		t.Fatal("stopped watcher should make the CI store unhealthy")
	}

	replacement := testnats.Connect(t, url)
	defer replacement.Close()
	if err := s.Rewatch(context.Background(), replacement); err != nil {
		t.Fatalf("rewatch store: %v", err)
	}
	if err := s.Ping(); err != nil {
		t.Fatalf("ping after rewatch: %v", err)
	}

	// The write goes over the replacement connection through the jetstream package, whose calls
	// take the test's deadline as their context: nats.go's older KeyValue and Put take none.
	streams, err := jetstream.New(replacement)
	if err != nil {
		t.Fatalf("open replacement JetStream: %v", err)
	}
	kv, err := streams.KeyValue(testnats.Context(t), bus.CIStateBucket)
	if err != nil {
		t.Fatalf("open replacement CI bucket: %v", err)
	}
	state := State{Owner: "replacement", Repo: "repo", Number: "42", SHA: "abc", Checks: map[string]Check{}, Suites: map[string]Suite{}}
	value, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal replacement state: %v", err)
	}
	if _, err := kv.Put(testnats.Context(t), Key(state.Owner, state.Repo, state.Number, state.SHA), value); err != nil {
		t.Fatalf("put replacement state: %v", err)
	}
	testwait.Until(t, "the rewatched store to receive the replacement state", func() ([]State, bool) {
		list := s.List()
		for _, got := range list {
			if got.Owner == state.Owner && got.Repo == state.Repo && got.Number == state.Number && got.SHA == state.SHA {
				return list, true
			}
		}
		return list, false
	})
}

func TestWatchEvictsMalformedState(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567"
	)

	if err := recordCheck(s, owner, repo, number, sha, "build", "300", "https://example-host/checks/300", "completed", "success", ""); err != nil {
		t.Fatalf("record valid state: %v", err)
	}
	waitCacheChecks(t, s, owner, repo, number, sha, 1)
	if _, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), Key(owner, repo, number, sha), []byte("{")); err != nil {
		t.Fatalf("put malformed state: %v", err)
	}
	waitCacheStateMissing(t, s, owner, repo, number, sha)
}

// An earlier listener kept each pull request's head as a record of its own kind in the same bucket.
// Nothing reads one now; one left in the bucket until its TTL is never cached as a commit's state.
func TestWatchSkipsARetiredHeadRecord(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	if _, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), "head."+owner+"."+repo+"."+number,
		[]byte(`{"kind":"head","sha":"`+sha+`","updated_at":"2026-09-07T03:00:00Z","generation":0}`)); err != nil {
		t.Fatalf("put a retired head record: %v", err)
	}
	if err := recordCheck(s, owner, repo, number, sha, "build", "600", "https://example-host/checks/600", "completed", "success", ""); err != nil {
		t.Fatalf("record state: %v", err)
	}
	waitCacheChecks(t, s, owner, repo, number, sha, 1)
	states := s.List()
	if len(states) != 1 || states[0].Owner != owner || states[0].SHA != sha {
		t.Fatalf("the retired head record reached the cache as state: %+v", states)
	}
}

// A repository's name may begin with a dot, end with one, or hold two in a row (`sjawhar/.github`),
// and a KV key's dots separate tokens that must not be empty, so the key writes a dot in the owner
// or the name as `=`, which no GitHub name holds: the checks of such a repository are recorded, `a.b` and `a_b` keep distinct keys, and a name without a dot keys as it always has.
func TestDottedRepositoriesRecordUnderTheirOwnKeys(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	const (
		owner  = "example-org"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	for i, repo := range []string{".example", "a..b", "trailing.", "example.repo", "example_repo"} {
		if err := recordCheck(s, owner, repo, number, sha, "build", strconv.Itoa(700+i), "https://example-host/checks", "completed", "success", ""); err != nil {
			t.Fatalf("record %s/%s's check: %v", owner, repo, err)
		}
		waitCacheChecks(t, s, owner, repo, number, sha, 1)
	}
	if Key(owner, "example.repo", number, sha) == Key(owner, "example_repo", number, sha) {
		t.Fatalf("example.repo and example_repo share the key %s", Key(owner, "example.repo", number, sha))
	}
	if got, want := Key(owner, "example-repo", number, sha), "example-org.example-repo.pr42."+sha; got != want {
		t.Fatalf("Key = %s, want %s", got, want)
	}
}

// The marks' repository spellings use Key's lossless segments but compare letter case aside.
// A dotted name stays separate from the name with an underscore, and each match keeps the case
// actually stored so a caller can read the bucket under that spelling.
func TestTheMarksKeepCaseAndDottedRepositorySpellings(t *testing.T) {
	var spellings KeySpellings
	for _, repo := range []string{".GitHub..v2.", ".github..V2.", "_GitHub__v2_"} {
		spellings.add(Key("Example-Org", repo, "42", "abc"))
	}
	found := map[string]bool{}
	for owner, repo := range spellings.Of("example-org", ".GITHUB..V2.") {
		if Key(owner, repo, "42", "abc") != owner+"."+repo+".pr42.abc" {
			t.Fatalf("the stored spelling %s/%s is rewritten by Key", owner, repo)
		}
		found[owner+"/"+repo] = true
	}
	if len(found) != 2 || !found["Example-Org/=GitHub==v2="] || !found["Example-Org/=github==V2="] {
		t.Fatalf("the dotted repository's spellings are %v, want both stored letter cases and no underscore spelling", found)
	}
	for range spellings.Of("another-org", ".github..v2.") {
		t.Fatal("the spellings of another owner matched")
	}
}

// A record written before a dot in a key segment became `=` sits under its old key until the TTL,
// and the summary loop addresses every cached record by the key its identity builds now: the cache
// holds a record only under that key, so an old-key record is never cached, claimed or published,
// where it would otherwise fail a claim on every tick until it expired.
func TestARecordUnderAnOldKeySpellingIsNotCached(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	pub := &recPub{}
	const (
		owner  = "example-org"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	if err := recordCheck(s, owner, "example.repo", number, sha, "build", "900", "https://example-host/checks/900", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record check: %v", err)
	}
	waitCacheChecks(t, s, owner, "example.repo", number, sha, 1)
	// The bucket's jetstream handle, whose calls take the test's deadline as their context.
	kv, ctx := s.watcher.KV().WatchHandle(), testnats.Context(t)
	entry, err := kv.Get(ctx, Key(owner, "example.repo", number, sha))
	if err != nil {
		t.Fatalf("get the record: %v", err)
	}
	if _, err := kv.Put(ctx, owner+".example.repo.pr"+number+"."+sha, entry.Value()); err != nil {
		t.Fatalf("write the record under its old key: %v", err)
	}
	if err := kv.Delete(ctx, Key(owner, "example.repo", number, sha)); err != nil {
		t.Fatalf("delete the record's current key: %v", err)
	}
	// The watch delivers in order, so a later record reaching the cache means the two writes did.
	if err := recordCheck(s, owner, "example-repo", number, sha, "build", "901", "https://example-host/checks/901", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record the later check: %v", err)
	}
	waitCacheChecks(t, s, owner, "example-repo", number, sha, 1)

	var logs logtest.Buffer
	for range 3 {
		runSummaryTick(s, pub, 0, logging.NewWithWriter("test", &logs))
	}
	if strings.Contains(logs.String(), "checks claim failed") {
		t.Fatalf("a summary tick tried to claim the old-key record:\n%s", logs.String())
	}
	if pub.count() != 1 || pub.last().Topic != "notifications.github.example-org.example-repo.pr.42.checks" {
		t.Fatalf("published %d envelopes, want example-repo's settlement alone", pub.count())
	}
	for _, cached := range s.List() {
		if cached.Repo == "example.repo" {
			t.Fatalf("cached a record under its old key: %+v", cached)
		}
	}
}
func TestRecordSameIDDoesNotRegressCompletedAtEqualOrMissingTimestamps(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)

	const (
		owner     = "example-org"
		repo      = "example-repo"
		number    = "42"
		sha       = "abcdef1234567"
		timestamp = "2026-09-07T03:00:00Z"
	)
	if err := recordCheck(s, owner, repo, number, sha, "build", "800", "https://example.test/800", "completed", "success", timestamp); err != nil {
		t.Fatalf("record completed check: %v", err)
	}
	if err := recordCheck(s, owner, repo, number, sha, "build", "800", "https://example.test/800", "in_progress", "", timestamp); err != nil {
		t.Fatalf("record equal-timestamp in-progress check: %v", err)
	}
	if err := recordCheck(s, owner, repo, number, sha, "build", "800", "https://example.test/800", "in_progress", "", ""); err != nil {
		t.Fatalf("record timestamp-less in-progress check: %v", err)
	}
	if check := getState(t, s, owner, repo, number, sha).Checks["build"]; check.Status != "completed" || check.Conclusion != "success" {
		t.Fatalf("completed check regressed: %+v", check)
	}

	if err := recordSuite(s, owner, repo, number, sha, "900", "completed", "success", "77", timestamp); err != nil {
		t.Fatalf("record completed suite: %v", err)
	}
	if err := recordSuite(s, owner, repo, number, sha, "900", "in_progress", "", "77", timestamp); err != nil {
		t.Fatalf("record equal-timestamp in-progress suite: %v", err)
	}
	if err := recordSuite(s, owner, repo, number, sha, "900", "in_progress", "", "77", ""); err != nil {
		t.Fatalf("record timestamp-less in-progress suite: %v", err)
	}
	if suite := getState(t, s, owner, repo, number, sha).Suites["900"]; suite.Status != "completed" || suite.Conclusion != "success" {
		t.Fatalf("completed suite regressed: %+v", suite)
	}
}

func TestRecordTimestamplessObservationUpdatesTimestamplessState(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)

	if err := recordCheck(s, "example-org", "example-repo", "42", "abcdef1234567", "build", "800", "https://example.test/800", "queued", "", ""); err != nil {
		t.Fatalf("record queued check: %v", err)
	}
	if err := recordCheck(s, "example-org", "example-repo", "42", "abcdef1234567", "build", "800", "https://example.test/800", "in_progress", "", ""); err != nil {
		t.Fatalf("record in-progress check: %v", err)
	}
	if check := getState(t, s, "example-org", "example-repo", "42", "abcdef1234567").Checks["build"]; check.Status != "in_progress" {
		t.Fatalf("timestamp-less observation did not apply: %+v", check)
	}
}

func TestClaimSettlementRefusesWhenHashMoved(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	// The claim runs at the moment the store's fake stamped both records at, so the head is due by
	// its debounce and the refusal can come from nothing the wall clock did.
	fake := standingFake()
	s := openStore(t, conn, WithClock(fake))
	const (
		owner = "example-org"
		repo  = "example-repo"
		pr    = "42"
		sha   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	if err := recordCheck(s, owner, repo, pr, sha, "build", "801", "https://example.test/801", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record initial check: %v", err)
	}
	initial := getState(t, s, owner, repo, pr, sha)
	// Claimable on its own merits, so the refusal below can only come from the
	// hash having moved.
	if !settlementReady(initial) {
		t.Fatalf("fixture is not settlement-ready: %+v", initial)
	}
	if err := recordCheck(s, owner, repo, pr, sha, "build", "802", "https://example.test/802", "completed", "failure", "2026-09-07T03:01:00Z"); err != nil {
		t.Fatalf("record rerun: %v", err)
	}

	_, claimed, err := s.ClaimSettlement(Key(owner, repo, pr, sha), initial.Hash(), initial.Generation, fake.Now().UnixMilli(), 0)
	if err != nil {
		t.Fatalf("claim settlement: %v", err)
	}
	if claimed {
		t.Fatal("ClaimSettlement claimed a state whose hash changed")
	}
	if getState(t, s, owner, repo, pr, sha).Claim != nil {
		t.Fatal("hash-moved state gained a settlement claim")
	}
}

func TestClaimSettlementRechecksDurableDebounce(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	const (
		owner = "example-org"
		repo  = "example-repo"
		pr    = "42"
		sha   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	debounce := time.Second
	if err := recordCheck(s, owner, repo, pr, sha, "build", "801", "https://example.test/801", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record initial terminal check: %v", err)
	}
	stale := getState(t, s, owner, repo, pr, sha)
	if err := recordCheck(s, owner, repo, pr, sha, "build", "801", "https://example.test/801-rerendered", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record changed terminal check: %v", err)
	}
	durable := getState(t, s, owner, repo, pr, sha)
	if stale.Hash() != durable.Hash() || stale.Generation != durable.Generation {
		t.Fatalf("changed terminal metadata altered settlement identity: stale=%+v durable=%+v", stale, durable)
	}

	key := Key(owner, repo, pr, sha)
	_, claimed, err := s.ClaimSettlement(key, stale.Hash(), stale.Generation, durable.LastEventAt+debounce.Milliseconds()-1, debounce)
	if err != nil {
		t.Fatalf("claim inside durable debounce: %v", err)
	}
	if claimed {
		t.Fatal("ClaimSettlement claimed inside the durable debounce window")
	}
	if getState(t, s, owner, repo, pr, sha).Claim != nil {
		t.Fatal("durable-debounce rejection created a claim")
	}

	_, claimed, err = s.ClaimSettlement(key, stale.Hash(), stale.Generation, durable.LastEventAt+debounce.Milliseconds(), debounce)
	if err != nil {
		t.Fatalf("claim after durable debounce: %v", err)
	}
	if !claimed {
		t.Fatal("ClaimSettlement did not claim after the durable debounce window")
	}
}

func TestClaimSettlementStampsClaimAtCASTime(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	// The store's waits, its stamps and the claim's among them, run on a fake no one moves: this
	// row's one writer meets no CAS conflict, so no backoff waits on it. A conflict's backoff would
	// wait on that fake for good (casState's budget is armed on it too), so the claim and the
	// reclaim run inside the shared wait, which then gives up naming the call.
	fake := standingFake()
	s := openStore(t, conn, WithClock(fake))
	const (
		owner = "example-org"
		repo  = "example-repo"
		pr    = "42"
		sha   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	debounce := time.Second
	if err := recordCheck(s, owner, repo, pr, sha, "build", "801", "https://example.test/801", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record terminal check: %v", err)
	}
	key := Key(owner, repo, pr, sha)
	// The bucket's jetstream handle, whose calls take the test's deadline as their context.
	bucket, ctx := s.watcher.KV().WatchHandle(), testnats.Context(t)
	entry, err := bucket.Get(ctx, key)
	if err != nil {
		t.Fatalf("get state: %v", err)
	}
	var state State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	state.LastEventAt = 0
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encode old state: %v", err)
	}
	if _, err := bucket.Update(ctx, key, raw, entry.Revision()); err != nil {
		t.Fatalf("write old state: %v", err)
	}

	tickNow := fake.Now().Add(-3 * debounce).UnixMilli()
	var (
		claimedState State
		claimed      bool
	)
	testwait.Returns(t, "ClaimSettlement of the quiet state to return (a CAS conflict's backoff waits on the store's fake, which nothing moves)", func() {
		claimedState, claimed, err = s.ClaimSettlement(key, state.Hash(), state.Generation, tickNow, debounce)
	})
	if err != nil {
		t.Fatalf("claim settlement: %v", err)
	}
	if !claimed {
		t.Fatal("ClaimSettlement did not claim an already quiet state")
	}
	// The fake holds the store's clock still, so the CAS ran at fake.Now(): a claim stamped with the
	// caller's tick, three debounces earlier, or with any moment but the CAS's, differs from it.
	if claimedState.Claim == nil || claimedState.Claim.ClaimedAt != fake.Now().UnixMilli() {
		t.Fatalf("claim = %+v, want one stamped at the CAS's moment on the store's clock, %d", claimedState.Claim, fake.Now().UnixMilli())
	}
	staleBefore := fake.Now().Add(-2 * debounce).UnixMilli()
	var reclaimed bool
	testwait.Returns(t, "ReclaimSettlement of the fresh claim to return (a CAS conflict's backoff waits on the store's fake, which nothing moves)", func() {
		reclaimed, err = s.ReclaimSettlement(key, claimedState.Generation, staleBefore)
	})
	if err != nil {
		t.Fatalf("reclaim fresh claim: %v", err)
	}
	if reclaimed {
		t.Fatal("ReclaimSettlement reclaimed a claim stamped at CAS time")
	}
}

func TestStateVersionAdvancesWhenClaimsAreReleasedReclaimedAndReplaced(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	// The store stamps the record and its claims on a fake that stands, and each claim and reclaim
	// below judges them at its moment, or a second past it.
	fake := standingFake()
	s := openStore(t, conn, WithClock(fake))
	const (
		owner = "example-org"
		repo  = "example-repo"
		pr    = "42"
		sha   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	if err := recordCheck(s, owner, repo, pr, sha, "build", "900", "https://example.test/900", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record green check: %v", err)
	}
	key := Key(owner, repo, pr, sha)
	initial := getState(t, s, owner, repo, pr, sha)
	claimed, ok, err := s.ClaimSettlement(key, initial.Hash(), initial.Generation, fake.Now().UnixMilli(), 0)
	if err != nil || !ok || claimed.Claim == nil || claimed.Claim.ID == "" {
		t.Fatalf("claim initial settlement = (%+v, %t, %v), want identified claimed state", claimed, ok, err)
	}
	released, err := s.ReleaseClaim(key, claimed.Generation, claimed.Claim.ID, claimed.Claim.ClaimedAt)
	if err != nil || !released {
		t.Fatalf("release identified settlement claim = (%t, %v), want released", released, err)
	}
	afterRelease := getState(t, s, owner, repo, pr, sha)
	if afterRelease.Generation != claimed.Generation || afterRelease.Claim != nil {
		t.Fatalf("released identified state = %+v, want preserved generation %d with no claim", afterRelease, claimed.Generation)
	}

	retried, ok, err := s.ClaimSettlement(key, afterRelease.Hash(), afterRelease.Generation, fake.Now().UnixMilli(), 0)
	if err != nil || !ok || retried.Claim == nil || retried.Claim.ID == "" || retried.Claim.ID == claimed.Claim.ID {
		t.Fatalf("retry claim after identified release = (%+v, %t, %v), want fresh claim ID on generation %d", retried, ok, err, claimed.Generation)
	}
	if _, held, err := s.ClaimStillHeld(key, claimed.Generation, claimed.Hash(), claimed.Claim.ID, claimed.Claim.ClaimedAt, 0, fake.Now().UnixMilli(), 0); err != nil || held {
		t.Fatalf("delayed holder ClaimStillHeld = (%t, %v), want fenced (false, nil)", held, err)
	}
	if released, err := s.ReleaseClaim(key, claimed.Generation, claimed.Claim.ID, claimed.Claim.ClaimedAt); err != nil || released {
		t.Fatalf("delayed holder ReleaseClaim = (%t, %v), want fenced (false, nil)", released, err)
	}
	if marked, err := s.MarkSettled(key, claimed); err != nil || marked {
		t.Fatalf("delayed holder MarkSettled = (%t, %v), want fenced (false, nil)", marked, err)
	}

	legacy, changed, err := s.casState(key, func(st *State) (bool, error) {
		st.Claim.ID = ""
		return true, nil
	})
	if err != nil || !changed {
		t.Fatalf("clear claim ID for legacy release: changed=%t err=%v", changed, err)
	}
	released, err = s.ReleaseClaim(key, legacy.Generation, "", legacy.Claim.ClaimedAt)
	if err != nil || !released {
		t.Fatalf("release unidentified legacy claim = (%t, %v), want released", released, err)
	}
	afterLegacyRelease := getState(t, s, owner, repo, pr, sha)
	if afterLegacyRelease.Generation <= legacy.Generation || afterLegacyRelease.Claim != nil {
		t.Fatalf("released legacy state = %+v, want a newer unclaimed version past %d", afterLegacyRelease, legacy.Generation)
	}

	reclaimedClaim, ok, err := s.ClaimSettlement(key, afterLegacyRelease.Hash(), afterLegacyRelease.Generation, fake.Now().UnixMilli(), 0)
	if err != nil || !ok {
		t.Fatalf("claim released settlement = (%+v, %t, %v), want claimed state", reclaimedClaim, ok, err)
	}
	legacyReclaim, changed, err := s.casState(key, func(st *State) (bool, error) {
		st.Claim.ID = ""
		return true, nil
	})
	if err != nil || !changed {
		t.Fatalf("clear claim ID for legacy reclaim: changed=%t err=%v", changed, err)
	}
	reclaimed, err := s.ReclaimSettlement(key, legacyReclaim.Generation, fake.Now().Add(time.Second).UnixMilli())
	if err != nil || !reclaimed {
		t.Fatalf("reclaim settlement claim = (%t, %v), want reclaimed", reclaimed, err)
	}
	afterReclaim := getState(t, s, owner, repo, pr, sha)
	if afterReclaim.Generation <= legacyReclaim.Generation || afterReclaim.Claim != nil {
		t.Fatalf("reclaimed state = %+v, want a newer unclaimed version", afterReclaim)
	}

	if err := recordCheck(s, owner, repo, pr, sha, "build", "900", "https://example.test/900", "completed", "failure", "2026-09-07T03:01:00Z"); err != nil {
		t.Fatalf("record red replacement: %v", err)
	}
	afterReplacement := getState(t, s, owner, repo, pr, sha)
	if afterReplacement.Generation <= afterReclaim.Generation || afterReplacement.Hash() == afterReclaim.Hash() {
		t.Fatalf("replaced state = %+v, want a newer version for the changed snapshot", afterReplacement)
	}
}

func TestMarkSettledCacheWriteDoesNotOverwriteNewerWatcherRevision(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	// The claim runs at the moment the store's fake stamped the record at.
	fake := standingFake()
	s := openStore(t, conn, WithClock(fake))
	const (
		owner = "example-org"
		repo  = "example-repo"
		pr    = "42"
		sha   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	if err := recordCheck(s, owner, repo, pr, sha, "build", "801", "https://example.test/801", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record check: %v", err)
	}
	state := getState(t, s, owner, repo, pr, sha)
	claimedState, claimed, err := s.ClaimSettlement(Key(owner, repo, pr, sha), state.Hash(), state.Generation, fake.Now().UnixMilli(), 0)
	if err != nil || !claimed {
		t.Fatalf("claim settlement = (%+v, %t, %v), want claimed state", claimedState, claimed, err)
	}

	originalKV := s.watcher.KV()
	// The test's own read and write of the record go through the bucket's jetstream handle, whose
	// calls take the test's deadline as their context.
	bucket, ctx := originalKV.WatchHandle(), testnats.Context(t)
	var watcherRevision uint64
	useKV(t, s, &interleavingKV{
		KeyValue: originalKV.Legacy(),
		afterUpdate: func(key string, _ []byte, _ uint64) {
			entry, err := bucket.Get(ctx, key)
			if err != nil {
				t.Fatalf("get marked state: %v", err)
			}
			var newer State
			if err := json.Unmarshal(entry.Value(), &newer); err != nil {
				t.Fatalf("decode marked state: %v", err)
			}
			newer.Generation++
			newer.SettledEmitted = false
			raw, err := json.Marshal(newer)
			if err != nil {
				t.Fatalf("encode newer watcher state: %v", err)
			}
			watcherRevision, err = bucket.Update(ctx, key, raw, entry.Revision())
			if err != nil {
				t.Fatalf("write newer watcher state: %v", err)
			}
			ciCache{s}.Apply(kvwatch.Entry{Key: key, Value: raw, Revision: watcherRevision}, kvwatch.Read{})
		},
	})

	marked, err := s.MarkSettled(Key(owner, repo, pr, sha), claimedState)
	if err != nil {
		t.Fatalf("mark settled: %v", err)
	}
	if !marked {
		t.Fatal("MarkSettled did not mark the claimed generation")
	}
	key := Key(owner, repo, pr, sha)
	s.mu.RLock()
	cached, _ := s.cache.Get(key)
	cachedRevision := s.cache.FenceFor(s.watcher.Epoch(), key)
	s.mu.RUnlock()
	if cached.Generation <= claimedState.Generation || cached.SettledEmitted {
		t.Fatalf("cached state = %+v, want the newer watcher state", cached)
	}
	if cachedRevision != watcherRevision {
		t.Fatalf("cached revision = %d, want watcher revision %d", cachedRevision, watcherRevision)
	}
}

// TestMain removes the NATS server the package's tests share (testnats.Main).
func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }
