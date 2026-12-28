package cistore

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

const natsDefaultMaxPayload = 1 << 20

// If this test fails because it is brittle, delete it.
func TestACommitRecordRefusesACheckPastItsBoundsAndNeverSettles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		char       string
		conclusion string
		bound      string
	}{
		{"passing checks named in `<`, which meet the record's bound", "<", "success", "record"},
		{"failing checks named in `\"`, which meet the settlement's bound", `"`, "failure", "settlement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			store := openStore(t, conn)
			pub := &recPub{}
			const (
				owner  = "example-org"
				repo   = "example-repo"
				number = "42"
				sha    = "abcdef1234567890abcdef1234567890abcdef12"
			)

			name := func(i int) string { return fmt.Sprintf("%s%04d", strings.Repeat(tc.char, 2044), i) }
			recorded := 0
			var refused error
			for i := range 200 {
				err := recordCheck(store, owner, repo, number, sha, name(i), strconv.Itoa(1000+i),
					"https://github.com/example-org/example-repo/runs/"+strconv.Itoa(1000+i), "completed", tc.conclusion, "2026-09-27T00:00:00Z")
				if err != nil {
					refused = err
					break
				}
				recorded++
			}
			if !errors.Is(refused, bus.ErrTooLarge) || !strings.Contains(refused.Error(), "'s "+tc.bound+" would be") {
				t.Fatalf("after %d checks the store answered %v, want a check past the %s's bound refused with bus.ErrTooLarge", recorded, refused, tc.bound)
			}

			entry, err := store.watcher.KV().WatchHandle().Get(testnats.Context(t), Key(owner, repo, number, sha))
			if err != nil {
				t.Fatalf("read the record: %v", err)
			}
			if len(entry.Value()) > maxRecordBytes {
				t.Fatalf("the record is %d bytes, past its %d-byte bound", len(entry.Value()), maxRecordBytes)
			}
			var stored State
			if err := json.Unmarshal(entry.Value(), &stored); err != nil {
				t.Fatalf("decode the record: %v", err)
			}
			if !stored.Overflowed || len(stored.Checks) != recorded {
				t.Fatalf("record overflowed=%v with %d checks, want overflowed with the %d it recorded", stored.Overflowed, len(stored.Checks), recorded)
			}
			accepted := stored
			accepted.Overflowed = false
			settlement, err := settlementSize(accepted)
			if err != nil {
				t.Fatalf("settlement size: %v", err)
			}
			if settlement > natsDefaultMaxPayload {
				t.Fatalf("the %d checks the store accepted settle in %d bytes, past NATS's default max payload (%d)", recorded, settlement, natsDefaultMaxPayload)
			}

			waitCacheChecks(t, store, owner, repo, number, sha, recorded)
			runSummaryTick(store, pub, 0, logging.New("test"))
			if pub.count() != 0 {
				t.Fatalf("published %d settlements for a commit whose record overflowed, want none", pub.count())
			}
		})
	}
}

type failingPub struct {
	err      error
	mu       sync.Mutex
	attempts int
}

func (p *failingPub) Publish(contracts.Envelope) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attempts++
	return p.err
}

func (p *failingPub) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attempts
}

func overflow(t *testing.T, s *Store, key string) {
	t.Helper()
	if _, _, err := s.casState(key, func(st *State) (bool, error) {
		st.Overflowed = true
		return true, nil
	}); err != nil {
		t.Fatalf("mark the record %s overflowed: %v", key, err)
	}
}

func TestASettlementNATSRefusesIsNotPublishedAgain(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	open := func() *Store { return openStore(t, conn, WithClock(stampsOn(t, fake))) }
	first, second := open(), open()
	refused := fmt.Errorf("publish: %w", bus.ErrTooLarge)
	pub, other := &failingPub{err: refused}, &failingPub{err: refused}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "43"
		sha    = "1234567890abcdef1234567890abcdef12345678"
	)
	if err := recordCheck(first, owner, repo, number, sha, "build", "900", "https://github.com/example-org/example-repo/runs/900", "completed", "success", "2026-09-27T00:00:00Z"); err != nil {
		t.Fatalf("record check: %v", err)
	}
	waitCacheChecks(t, first, owner, repo, number, sha, 1)
	waitCacheChecks(t, second, owner, repo, number, sha, 1)
	fake.Advance(recoveryDebounce)
	secondPass := func() {
		t.Helper()
		st := getState(t, first, owner, repo, number, sha)
		waitCached(t, second, Key(owner, repo, number, sha), func(cached State) bool {
			return cached.Generation == st.Generation && cached.Overflowed == st.Overflowed && (cached.Claim == nil) == (st.Claim == nil)
		})
		runSummaryTick(second, other, recoveryDebounce, logging.New("second"))
	}
	swaps := 0
	first.casHook = func(string) {
		if pub.count() != 0 {
			swaps++
			secondPass()
		}
	}

	runSummaryTick(first, pub, recoveryDebounce, logging.New("first"))
	secondPass()
	runSummaryTick(first, pub, recoveryDebounce, logging.New("first"))
	if pub.count() != 1 || other.count() != 0 || swaps == 0 {
		t.Fatalf("a settlement NATS refused was attempted %d times by the first listener and %d times by the second, whose passes ran before each of the %d swaps after the refusal, want 1 and 0 over at least one swap",
			pub.count(), other.count(), swaps)
	}
	if got := getState(t, first, owner, repo, number, sha); !got.Overflowed || got.Claim != nil {
		t.Fatalf("the settlement NATS refused left the record overflowed %v with the claim %+v, want it marked overflowed and its claim let go", got.Overflowed, got.Claim)
	}
}
