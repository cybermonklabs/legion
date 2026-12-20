package census

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain removes the NATS server the package's tests share (testnats.Main).
func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// knownBucket opens the known-session store over a bucket made with config, and the census's
// store over that store's handle and census view.
func knownBucket(t *testing.T, config natsgo.KeyValueConfig) (*knownBucketStore, *session.KnownSessions) {
	t.Helper()
	client := bustest.HeldClient(t, testnats.URL(t))
	conn := bustest.Fixture(client.Connection())
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	config.Bucket = bus.KnownSessionBucket
	if _, err := bus.EnsureKeyValue(t.Context(), conn, js, &config); err != nil {
		t.Fatal(err)
	}
	known, err := session.OpenKnownSessions(t.Context(), conn, session.WithKnownSessionReplicas(1), session.WithKnownSessionCensusView(true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(known.StopWatch)
	if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return &knownBucketStore{bucket: known.Bucket, rows: known.EachCensusRow}, known
}

// caughtUp waits until the known-session watcher has applied what the bucket holds now.
func caughtUp(t *testing.T, known *session.KnownSessions) {
	t.Helper()
	if observed, err := known.Observe(testwait.Context(t), time.Minute); err != nil || !observed.CaughtUp {
		t.Fatalf("the known-session watcher did not catch up: %+v, %v", observed, err)
	}
}

// Per-key compare-and-set cannot fence a late write of a deposed owner to a key the new owner
// has not written; the condition on the clock subject's last sequence does. The state is read
// back through the known-session watcher's census view.
func TestAStaleOwnersStateWritesAreRefusedOnTheClockSubject(t *testing.T) {
	t.Parallel()
	store, known := knownBucket(t, natsgo.KeyValueConfig{History: 1, TTL: 30 * 24 * time.Hour})
	ctx := t.Context()
	empty, err := store.readClock(ctx)
	if err != nil || empty.Record.Version != 0 {
		t.Fatalf("an empty bucket's clock: %+v, %v", empty, err)
	}
	first, err := store.writeClock(ctx, empty.Revision, clockRecord{Version: 1, Owner: token("a")})
	if err != nil || first.Stored.IsZero() {
		t.Fatalf("the first clock write: %+v, %v", first, err)
	}
	_, _, window := first.totals()
	held := absenceRecord{Window: window, Activity: token("b"), Since: 7, Absent: true}
	if err := store.put(ctx, first.Revision, sessionKey("held"), held); err != nil {
		t.Fatal(err)
	}
	second, err := store.writeClock(ctx, first.Revision, first.next(token("c"), Tick, false, 0, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.writeClock(ctx, first.Revision, first.next(token("a"), Tick, true, 0, false)); !errors.Is(err, errFenced) {
		t.Fatalf("a deposed owner's clock write: %v, want it fenced", err)
	}
	if err := store.put(ctx, first.Revision, sessionKey("late"), held); !errors.Is(err, errFenced) {
		t.Fatalf("a deposed owner's write of a new key: %v, want it fenced", err)
	}
	if err := store.put(ctx, first.Revision, sessionKey("held"), absenceRecord{Window: window, Activity: token("d")}); !errors.Is(err, errFenced) {
		t.Fatalf("a deposed owner's rewrite: %v, want it fenced", err)
	}
	caughtUp(t, known)
	marks, err := store.load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(marks) != 1 || marks[sessionKey("held")].Record != held || marks[sessionKey("held")].Written.IsZero() {
		t.Fatalf("the state after the deposed owner's writes: %+v", marks)
	}
	if store.maxAge() != 30*24*time.Hour {
		t.Fatalf("the bucket's age read at load: %s", store.maxAge())
	}
	current, err := store.readClock(ctx)
	if err != nil || current.Revision != second.Revision || current.Record.Owner != token("c") || !current.Stored.Equal(second.Stored) {
		t.Fatalf("the clock read back: %+v, %v; want %+v", current, err, second)
	}
	if _, found := known.Get(sessionKey("held")); found {
		t.Fatal("a census state record reads as a known session")
	}
}

// A state write the bucket refuses at its byte bound is a refusal the producer counts and pauses
// on, never a loss of the clock lease.
func TestAStateWriteRefusedAtTheBucketBoundIsNoOwnershipLoss(t *testing.T) {
	t.Parallel()
	store, _ := knownBucket(t, natsgo.KeyValueConfig{History: 1, MaxBytes: 2048})
	clock, err := store.writeClock(t.Context(), 0, clockRecord{Version: 1, Owner: token("a")})
	if err != nil {
		t.Fatal(err)
	}
	record := absenceRecord{Window: 1, Activity: token("f"), Since: 1 << 63, Absent: true}
	for i := range 64 {
		err = store.put(t.Context(), clock.Revision, sessionKey(strings.Repeat("s", i+1)), record)
		if err != nil {
			break
		}
	}
	if !errors.Is(err, errStoreBound) || errors.Is(err, errFenced) {
		t.Fatalf("the write at the bucket's byte bound answered %v, want the store bound and not a lost lease", err)
	}
	if current, err := store.readClock(t.Context()); err != nil || current.Revision != clock.Revision {
		t.Fatalf("the refused write moved the clock: %+v, %v", current, err)
	}
}

func TestOnlyTheStreamsByteBoundCountsAsARefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
		full bool
	}{
		{"legacy byte limit", &natsgo.APIError{Code: 503, ErrorCode: 10077, Description: "maximum bytes exceeded"}, true},
		{"modern byte limit", errors.Join(errors.New("write failed"), &jetstream.APIError{Code: 503, ErrorCode: 10077, Description: "maximum bytes exceeded"}), true},
		{"another store failure", &jetstream.APIError{Code: 503, ErrorCode: 10077, Description: "could not create storage directory"}, false},
		{"unstructured text", errors.New("maximum bytes exceeded"), false},
		{"deadline", context.DeadlineExceeded, false},
		{"disconnect", natsgo.ErrConnectionClosed, false},
		{"no error", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			mapped := storeBound(row.err)
			if full := errors.Is(mapped, errStoreBound); full != row.full || !errors.Is(mapped, row.err) {
				t.Fatalf("mapped %v to %v (full %v, want %v), or lost the original cause", row.err, mapped, full, row.full)
			}
		})
	}
}
