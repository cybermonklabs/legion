package cistore

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestAStoredStopStaysSilentUntilItsRetryTime(t *testing.T) {
	t.Parallel()
	const debounce = 5 * time.Second
	start := time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC)
	retryAt := start.Add(30 * time.Minute)
	for _, tc := range []struct {
		name    string
		retries bool
		want    int
	}{
		{name: "no retry time", want: 0},
		{name: "a retry time", retries: true, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := clocktest.New(start)
			s := openStore(t, conn, WithClock(stampsOn(t, fake)))
			h := head{"example-org", "example-repo", "77", "5e1d000000000000000000000000000000000077"}
			putRecord(t, s, h, func(st *State) {
				st.Checks = map[string]Check{"build": {Name: "build", CheckRunID: 7701, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T00:05:00Z"}}
				st.Suites = nil
				st.LastEventAt = start.Add(-time.Hour).UnixMilli()
				st.VerifyStopped = st.Hash()
				if tc.retries {
					st.VerifyRetryAt = retryAt.UnixMilli()
				}
			})
			stored := getState(t, s, h.owner, h.repo, h.number, h.sha)
			if !SettlementReady(stored) || stored.VerifyStopped != stored.Hash() {
				t.Fatalf("the stored record is not a stopped head that is ready to settle: %+v", stored)
			}
			cachedAsStored(t, s, h)
			pub, logger := &recPub{}, logging.New("test")

			for _, at := range []time.Time{start, retryAt.Add(-time.Millisecond)} {
				fake.Set(at)
				runSummaryTick(s, pub, debounce, logger)
				if got := pub.count(); got != 0 {
					t.Fatalf("at %s the stopped head published %d settlements, want none", at.Format(time.RFC3339Nano), got)
				}
			}
			for _, at := range []time.Time{retryAt, retryAt.Add(time.Hour), retryAt.Add(48 * time.Hour)} {
				fake.Set(at)
				runSummaryTick(s, pub, debounce, logger)
				cachedAsStored(t, s, h)
				if got := pub.count(); got != tc.want {
					t.Fatalf("at %s the stopped head published %d settlements, want %d", at.Format(time.RFC3339Nano), got, tc.want)
				}
			}
			if st := getState(t, s, h.owner, h.repo, h.number, h.sha); st.SettledEmitted != (tc.want == 1) || st.Claim != nil {
				t.Fatalf("the record ends settled %t with claim %+v, want settled %t and no claim", st.SettledEmitted, st.Claim, tc.want == 1)
			}
		})
	}
}

func TestAClaimAnEarlierListenerLeftWaitingIsAnnouncedOnceItsWindowEnds(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	start := time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	h := head{"example-org", "example-repo", "78", "5e1d000000000000000000000000000000000078"}
	putRecord(t, s, h, func(st *State) { st.LastEventAt = start.Add(-time.Minute).UnixMilli() })
	record := rawRecord(t, s, h)
	record["claim"] = map[string]any{"id": "earlier", "hash": getState(t, s, h.owner, h.repo, h.number, h.sha).Hash(), "generation": 1, "claimed_at": start.UnixMilli(), "verify": true}
	record["verify_held_rev"], record["verify_held_stream"], record["verify_held_at"], record["verify_stops"] = 9, 4, start.UnixMilli(), 1
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	if _, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), h.key(), raw); err != nil {
		t.Fatalf("store the record an earlier listener left: %v", err)
	}
	cachedAsStored(t, s, h)
	pub, logger := &recPub{}, logging.New("test")

	for _, at := range []time.Time{start, start.Add(4 * time.Minute)} {
		fake.Set(at)
		runSummaryTick(s, pub, 0, logger)
		if st := getState(t, s, h.owner, h.repo, h.number, h.sha); pub.count() != 0 || st.Claim == nil || st.Generation != 1 {
			t.Fatalf("%s into the claim the listener published %d settlements and left generation %d with claim %+v, want the earlier listener's claim untouched",
				at.Sub(start), pub.count(), st.Generation, st.Claim)
		}
	}
	fake.Set(start.Add(4*time.Minute + time.Millisecond))
	for range 3 {
		runSummaryTick(s, pub, 0, logger)
		cachedAsStored(t, s, h)
	}
	if st := getState(t, s, h.owner, h.repo, h.number, h.sha); pub.count() != 1 || !st.SettledEmitted || st.Claim != nil {
		t.Fatalf("past the claim's window the listener published %d settlements and left the record settled %t with claim %+v, want one settlement marked", pub.count(), st.SettledEmitted, st.Claim)
	}
}

func rawRecord(t *testing.T, s *Store, h head) map[string]any {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	var record map[string]any
	decoder := json.NewDecoder(bytes.NewReader(entry.Value()))
	decoder.UseNumber()
	if err := decoder.Decode(&record); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	return record
}

func TestARequestOfAnEarlierListenerIsNoRecord(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	h := head{"example-org", "example-repo", "54", "5e1d000000000000000000000000000000000054"}
	keys := map[string]string{}
	for _, kind := range []string{"verify", "read"} {
		keys[kind] = kind + "." + h.key()
		value := `{"kind":"` + kind + `","owner":"` + h.owner + `","repo":"` + h.repo + `","number":"` + h.number + `","sha":"` + h.sha + `","generation":1,"claim_id":"earlier"}`
		if _, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), keys[kind], []byte(value)); err != nil {
			t.Fatalf("store the %s request an earlier listener left: %v", kind, err)
		}
	}
	marker := head{"example-org", "example-repo", "55", "5e1d000000000000000000000000000000000055"}
	if err := record(s, marker.check("build", 9701, "completed", "success", "2026-11-30T01:00:00Z")); err != nil {
		t.Fatalf("record the marker: %v", err)
	}
	cachedAsStored(t, s, marker)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for kind, key := range keys {
		if _, cached := s.cache.Get(key); cached {
			t.Errorf("the listener's copy keeps an entry of a %s request", kind)
		}
	}
}
