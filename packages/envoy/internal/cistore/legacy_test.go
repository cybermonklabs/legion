package cistore

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type headGatedState struct {
	Owner          string           `json:"owner"`
	Repo           string           `json:"repo"`
	Number         string           `json:"number"`
	SHA            string           `json:"sha"`
	Checks         map[string]Check `json:"checks"`
	Suites         map[string]Suite `json:"suites"`
	LastEventAt    int64            `json:"last_event_at"`
	Generation     uint64           `json:"generation"`
	EmittedCount   uint64           `json:"emitted_count"`
	SettledEmitted bool             `json:"settled_emitted"`
	Claim          *SettlementClaim `json:"claim,omitempty"`
	Overflowed     bool             `json:"overflowed,omitempty"`
}

func (state *headGatedState) UnmarshalJSON(data []byte) error {
	type stateAlias headGatedState
	*state = headGatedState{}
	wire := struct {
		*stateAlias
		Resettled bool `json:"resettled"`
	}{stateAlias: (*stateAlias)(state)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if (wire.Resettled || state.SettledEmitted) && state.EmittedCount == 0 {
		state.EmittedCount = 1
	}
	return nil
}

type liveHeadGatedState struct {
	Owner          string           `json:"owner"`
	Repo           string           `json:"repo"`
	Number         string           `json:"number"`
	SHA            string           `json:"sha"`
	Checks         map[string]Check `json:"checks"`
	Suites         map[string]Suite `json:"suites"`
	LastEventAt    int64            `json:"last_event_at"`
	Generation     uint64           `json:"generation"`
	EmittedCount   uint64           `json:"emitted_count"`
	SettledEmitted bool             `json:"settled_emitted"`
	Claim          *SettlementClaim `json:"claim,omitempty"`
}

func (state *liveHeadGatedState) UnmarshalJSON(data []byte) error {
	type stateAlias liveHeadGatedState
	*state = liveHeadGatedState{}
	wire := struct {
		*stateAlias
		Resettled bool `json:"resettled"`
	}{stateAlias: (*stateAlias)(state)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if (wire.Resettled || state.SettledEmitted) && state.EmittedCount == 0 {
		state.EmittedCount = 1
	}
	return nil
}

func putHeadGatedRecord(t *testing.T, s *Store, h head, lastEventAt int64, edit func(*State)) {
	t.Helper()
	record := State{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		Checks: map[string]Check{
			"build": {Name: "build", CheckRunID: 700, URL: "https://example-host/runs/700", Status: "completed", Conclusion: "success", ObservedAt: "2026-09-25T10:00:00Z"},
		},
		Suites: map[string]Suite{
			"9001": {ID: "9001", AppID: "15368", Status: "completed", Conclusion: "success", ObservedAt: "2026-09-25T10:00:00Z"},
		},
		LastEventAt: lastEventAt,
		Generation:  2,
	}
	if edit != nil {
		edit(&record)
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("encode the head-gated record: %v", err)
	}
	if _, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), h.key(), raw); err != nil {
		t.Fatalf("store the head-gated record: %v", err)
	}
	waitCached(t, s, h.key(), func(st State) bool { return st.LastEventAt == lastEventAt })
}

func waitCached(t *testing.T, s *Store, key string, ok func(State) bool) {
	t.Helper()
	testwait.Until(t, "the cache to reach the expected record for "+key, func() ([]State, bool) {
		list := s.List()
		for _, st := range list {
			if Key(st.Owner, st.Repo, st.Number, st.SHA) == key && ok(st) {
				return list, true
			}
		}
		return list, false
	})
}

func storedSchema(t *testing.T, s *Store, key string) (int, uint64) {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), key)
	if err != nil {
		t.Fatalf("kv get: %v", err)
	}
	var fields struct {
		Schema int `json:"schema"`
	}
	if err := json.Unmarshal(entry.Value(), &fields); err != nil {
		t.Fatalf("decode the stored record: %v", err)
	}
	return fields.Schema, entry.Revision()
}

var legacyHead = head{"example-org", "example-repo", "42", "1e9ac1000000000000000000000000000000beef"}

func legacyFake() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 9, 28, 5, 0, 0, 0, time.UTC))
}

// If this test fails because it is brittle, delete it.
func TestAHeadGatedListenersUnsettledRecordPastTheGraceIsNotSettled(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := legacyFake()
	store := openStore(t, conn, WithClock(fake))
	pub := &recPub{}
	debounce := 50 * time.Millisecond
	old := fake.Now().Add(-65 * time.Hour).UnixMilli()
	claimed := head{legacyHead.owner, legacyHead.repo, "43", "c1a1c1000000000000000000000000000000beef"}
	putHeadGatedRecord(t, store, legacyHead, old, func(st *State) { st.RunsWhole = true })
	putHeadGatedRecord(t, store, claimed, old, func(st *State) {
		st.RunsWhole = true
		st.Claim = &SettlementClaim{Hash: "stale", Generation: st.Generation, ClaimedAt: old}
	})
	_, before := storedSchema(t, store, legacyHead.key())
	_, beforeClaimed := storedSchema(t, store, claimed.key())

	for range 2 {
		if held := runSummaryTick(store, pub, debounce, logging.New("test")); held != 2 {
			t.Fatalf("the tick held back %d records, want 2", held)
		}
	}

	if got := pub.count(); got != 0 {
		t.Fatalf("the head-gated backlog published %d settlements, want none: %+v", got, pub.all())
	}
	if _, after := storedSchema(t, store, legacyHead.key()); after != before {
		t.Fatalf("the backlog record was written (revision %d -> %d), want it left as it was", before, after)
	}
	if _, after := storedSchema(t, store, claimed.key()); after != beforeClaimed {
		t.Fatalf("the backlog record's stale claim was reclaimed (revision %d -> %d), want it left as it was", beforeClaimed, after)
	}
	cached := getState(t, store, legacyHead.owner, legacyHead.repo, legacyHead.number, legacyHead.sha)
	if _, claimedNow, err := store.ClaimSettlement(legacyHead.key(), cached.Hash(), cached.Generation, fake.Now().UnixMilli(), debounce); err != nil || claimedNow {
		t.Fatalf("ClaimSettlement on the durable backlog record = (%v, %v), want refused", claimedNow, err)
	}
}

func TestANewCheckRunOnAHeadGatedRecordWaitsForHeadRecoveryThenSettlesOnce(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := legacyFake()
	store := openStore(t, conn, WithClock(fake))
	pub := &recPub{}
	debounce := 20 * time.Millisecond
	putHeadGatedRecord(t, store, legacyHead, fake.Now().Add(-30*time.Hour).UnixMilli(), nil)
	if held := runSummaryTick(store, pub, debounce, logging.New("test")); held != 0 {
		t.Fatalf("the incomplete record was counted as ready legacy backlog: %d", held)
	}
	if got := pub.count(); got != 0 {
		t.Fatalf("the untouched backlog record published %d settlements, want none", got)
	}

	if err := record(store, legacyHead.check("lint", 701, "completed", "success", "2026-09-28T05:00:00Z")); err != nil {
		t.Fatalf("record the new check run: %v", err)
	}
	if schema, _ := storedSchema(t, store, legacyHead.key()); schema != recordSchema {
		t.Fatalf("stored schema after the new check run = %d, want %d", schema, recordSchema)
	}
	waitCacheChecks(t, store, legacyHead.owner, legacyHead.repo, legacyHead.number, legacyHead.sha, 2)
	fake.Advance(2 * debounce)
	runSummaryTick(store, pub, debounce, logging.New("test"))
	runSummaryTick(store, pub, debounce, logging.New("test"))
	if got := pub.count(); got != 0 {
		t.Fatalf("a new check run published the incomplete legacy census: %d settlements", got)
	}
	if st := getState(t, store, legacyHead.owner, legacyHead.repo, legacyHead.number, legacyHead.sha); st.RunsWhole {
		t.Fatal("a new check run asserted legacy census completeness")
	}
	writer := dispatchWriter(t, conn, WithWriterClock(fake))
	if changed, err := writer.RecordHeadRuns(t.Context(), contracts.CIHead{
		Owner: legacyHead.owner, Repo: legacyHead.repo, Number: legacyHead.number, SHA: legacyHead.sha,
	}, []contracts.CIObservation{
		legacyHead.check("build", 700, "completed", "success", "2026-09-25T10:00:00Z"),
		legacyHead.check("lint", 701, "completed", "success", "2026-09-28T05:00:00Z"),
	}); err != nil || !changed {
		t.Fatalf("recover the legacy head listing = %t, %v", changed, err)
	}
	awaitRowAtStored(t, store, legacyHead)
	fake.Advance(2 * debounce)
	runSummaryTick(store, pub, debounce, logging.New("test"))

	if got := pub.count(); got != 1 {
		t.Fatalf("the touched record published %d settlements, want 1", got)
	}
	var summary Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &summary); err != nil {
		t.Fatalf("decode the settlement: %v", err)
	}
	assertCheckRuns(t, summary.CheckRuns, map[string]uint64{"build": 700, "lint": 701})
	if !getState(t, store, legacyHead.owner, legacyHead.repo, legacyHead.number, legacyHead.sha).SettledEmitted {
		t.Fatal("the touched record was not marked settled")
	}
}

func TestAHeadGatedRecordInsideTheGraceWaitsForHeadRecovery(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := legacyFake()
	store := openStore(t, conn, WithClock(fake))
	pub := &recPub{}
	debounce := 50 * time.Millisecond
	putHeadGatedRecord(t, store, legacyHead, fake.Now().Add(-10*time.Second).UnixMilli(), nil)

	runSummaryTick(store, pub, debounce, logging.New("test"))
	runSummaryTick(store, pub, debounce, logging.New("test"))
	if got := pub.count(); got != 0 {
		t.Fatalf("the incomplete handover head published %d settlements", got)
	}
	writer := dispatchWriter(t, conn, WithWriterClock(fake))
	if changed, err := writer.RecordHeadRuns(t.Context(), contracts.CIHead{
		Owner: legacyHead.owner, Repo: legacyHead.repo, Number: legacyHead.number, SHA: legacyHead.sha,
	}, []contracts.CIObservation{legacyHead.check("build", 700, "completed", "success", "2026-09-25T10:00:00Z")}); err != nil || !changed {
		t.Fatalf("recover the handover head listing = %t, %v", changed, err)
	}
	awaitRowAtStored(t, store, legacyHead)
	fake.Advance(2 * debounce)
	runSummaryTick(store, pub, debounce, logging.New("test"))

	if got := pub.count(); got != 1 {
		t.Fatalf("the handover head published %d settlements, want 1", got)
	}
	if st := getState(t, store, legacyHead.owner, legacyHead.repo, legacyHead.number, legacyHead.sha); !st.SettledEmitted {
		t.Fatalf("the handover head's record = %+v, want settled", st)
	}
}

func TestAStampedRecordPendingAcrossARestartSettles(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := legacyFake()
	before := openStore(t, conn, WithClock(fake))
	if err := record(before, legacyHead.check("build", 702, "completed", "failure", "2026-09-25T10:00:00Z")); err != nil {
		t.Fatalf("record the check run: %v", err)
	}
	waitCacheChecks(t, before, legacyHead.owner, legacyHead.repo, legacyHead.number, legacyHead.sha, 1)
	setLastEventAt(t, before, legacyHead.owner, legacyHead.repo, legacyHead.number, legacyHead.sha, fake.Now().Add(-72*time.Hour).UnixMilli())
	before.StopWatch()

	after := openStore(t, conn, WithClock(fake))
	pub := &recPub{}
	runSummaryTick(after, pub, 50*time.Millisecond, logging.New("test"))
	runSummaryTick(after, pub, 50*time.Millisecond, logging.New("test"))

	if got := pub.count(); got != 1 {
		t.Fatalf("the stamped pending record published %d settlements after the restart, want 1", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheHeldBacklogIsCountedAndLoggedOnce(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := legacyFake()
	store := openStore(t, conn, WithClock(fake))
	pub := &recPub{}
	debounce := 20 * time.Millisecond
	old := fake.Now().Add(-65 * time.Hour).UnixMilli()
	touched := head{legacyHead.owner, legacyHead.repo, "44", "7ac4ed000000000000000000000000000000beef"}
	putHeadGatedRecord(t, store, legacyHead, old, func(st *State) { st.RunsWhole = true })
	putHeadGatedRecord(t, store, touched, old, func(st *State) { st.RunsWhole = true })
	putHeadGatedRecord(t, store, head{legacyHead.owner, legacyHead.repo, "45", "5e7713000000000000000000000000000000beef"}, old,
		func(st *State) { st.SettledEmitted = true; st.EmittedCount = 1 })
	met := metrics.New()
	backlog := &backlogHeld{gauge: met.NewGauge("envoy_ci_legacy_records_held", "held")}
	var logs logtest.Buffer
	logger := logging.NewWithWriter("test", &logs)
	gauge := func() string {
		recorder := httptest.NewRecorder()
		met.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
		for _, line := range strings.Split(recorder.Body.String(), "\n") {
			if strings.HasPrefix(line, "envoy_ci_legacy_records_held ") {
				return line
			}
		}
		return ""
	}
	const logLine = "checks held back a head-gated listener's unsettled records, at least"

	backlog.observe(runSummaryTick(store, pub, debounce, logger), logger)
	backlog.observe(runSummaryTick(store, pub, debounce, logger), logger)
	if got := gauge(); got != "envoy_ci_legacy_records_held 2" {
		t.Fatalf("gauge after two ticks over the backlog = %q, want 2 held", got)
	}
	if n := strings.Count(logs.String(), logLine); n != 1 || !strings.Contains(logs.String(), `"records":2`) {
		t.Fatalf("held-backlog log lines = %d, want one naming 2 records:\n%s", n, logs.String())
	}

	if err := record(store, touched.check("lint", 706, "completed", "success", "2026-09-28T05:00:00Z")); err != nil {
		t.Fatalf("record the new check run: %v", err)
	}
	waitCacheChecks(t, store, touched.owner, touched.repo, touched.number, touched.sha, 2)
	fake.Advance(2 * debounce)
	backlog.observe(runSummaryTick(store, pub, debounce, logger), logger)
	if got := gauge(); got != "envoy_ci_legacy_records_held 1" || pub.count() != 1 {
		t.Fatalf("after the touched record settled: gauge %q, %d settlements, want 1 held and 1 settlement", got, pub.count())
	}
	if n := strings.Count(logs.String(), logLine); n != 1 {
		t.Fatalf("held-backlog log lines = %d after a later tick, want still one", n)
	}
}
