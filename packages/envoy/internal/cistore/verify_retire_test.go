package cistore

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

// foreignSnapshot is a claim's snapshot as a listener of another release computes it, which this
// release's Hash never gives the record: a stop marks it as the claim carries it.
const foreignSnapshot = "f00d000000000000000000000000000000000000000000000000000000000000"

// stopping is a head a listener with ENVOY_CI_VERIFY on has claimed, and a reader's writer of the
// same bucket: the listener's connection, store, summary loop and its log, the writer, and the fake
// both stamp on (verifyFake; the writer through WithWriterClock), which the row moves.
type stopping struct {
	conn   *natsgo.Conn
	fake   *clocktest.Fake
	s      *Store
	writer *Writer
	z      *summarizer
	pub    *recPub
	logger *logging.Logger
}

// stoppingHead readies recordRunsHead on a listener's store whose bucket keeps a record for ttl,
// leaves the head quiet for idle on the fake, and has the summary loop claim it (claim).
func stoppingHead(t *testing.T, ttl, idle time.Duration) *stopping {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	h := &stopping{conn: conn, fake: fake, s: openVerifyingStoreWithTTL(t, conn, fake, ttl), pub: &recPub{}}
	h.writer = dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	h.logger = logging.NewWithWriter("listener", &logtest.Buffer{})
	h.z = testSummarizer(h.s, 0)
	readyHead(t, h.s)
	fake.Advance(idle)
	h.claim(t)
	return h
}

// claim has the summary loop pass at the fake's moment, where it claims the head for verify.
func (h *stopping) claim(t *testing.T) State {
	t.Helper()
	h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())
	claimed, _ := recordRunsStored(t, h.s)
	if _, held := waiting(h.z); !held || claimed.Claim == nil || !claimed.Claim.Verify {
		t.Fatalf("the pass left the record %+v (waiting %v); want a verify claim", claimed, held)
	}
	return claimed
}

// stop is the listener's own give-up of the record's claim as the bucket holds it (stopVerify),
// which must commit: it answers the record the stop wrote.
func (h *stopping) stop(t *testing.T) State {
	t.Helper()
	held, _ := recordRunsStored(t, h.s)
	stopped, ok, err := h.s.stopVerify(verifyRecordKey, held.Generation, held.Claim.Hash, held.Claim.ID, held.Claim.ClaimedAt, h.fake.Now().UnixMilli())
	if err != nil || !ok {
		t.Fatalf("the give-up of the claim of %+v stopped %v (%v); want the stop written", held, ok, err)
	}
	return stopped
}

// changeRecord writes change into recordRunsHead's record through s, as a writer of the record
// does, and fails t unless it lands.
func changeRecord(t *testing.T, s *Store, what string, change func(*State)) {
	t.Helper()
	if _, changed, err := s.casState(verifyRecordKey, func(st *State) (bool, error) {
		change(st)
		return true, nil
	}); err != nil || !changed {
		t.Fatalf("%s: changed %v, %v", what, changed, err)
	}
}

// CarriesHead reports a stopped record as not carried, whatever it holds, and stopped: a record
// whose claim was given up (stopped), one stopped for good (stopped for good, still stopped an hour
// past its stop), and one whose claim carried another release's snapshot (another release's
// snapshot), which a stop holds without a hash of the record. A record whose claim waits (claimed),
// a stop whose backoff has run out (backoff run out), a stopped record since settled (settled) are
// not stopped, and carry their head as their runs say. An overflowed record with an active stop
// still reports its overflow as well as its stop.
func TestCarriesHeadReportsAStoppedRecordAsNotCarried(t *testing.T) {
	for _, tc := range []struct {
		name    string
		idle    time.Duration
		foreign bool
		after   func(t *testing.T, h *stopping, stopped State)
		stopped bool
	}{
		{name: "stopped", stopped: true},
		{name: "stopped for good", idle: time.Hour, stopped: true, after: func(t *testing.T, h *stopping, _ State) {
			h.fake.Advance(time.Hour)
		}},
		{name: "another release's snapshot", foreign: true, stopped: true},
		{name: "claimed", after: func(t *testing.T, h *stopping, _ State) {
			if err := h.s.Record(t.Context(), recordRunsCheck("lint", 2, "completed", "success", "2026-11-22T00:06:00Z")); err != nil {
				t.Fatalf("record a changed snapshot within the stop's backoff: %v", err)
			}
			waitHeadCached(t, func(st State) bool { return len(st.Checks) == 2 && st.Claim == nil }, h.s)
			if claimed := h.claim(t); claimed.VerifyStopped == "" || claimed.VerifyRetryAt <= h.fake.Now().UnixMilli() {
				t.Fatalf("the new claim lost the active stop fields: %+v", claimed)
			}
		}},
		{name: "backoff run out", after: func(t *testing.T, h *stopping, stopped State) {
			h.fake.Set(time.UnixMilli(stopped.VerifyRetryAt))
		}},
		{name: "settled", after: func(t *testing.T, h *stopping, _ State) {
			changeRecord(t, h.s, "mark the record settled", func(st *State) { st.SettledEmitted = true })
		}},
		{name: "overflowed", stopped: true, after: func(t *testing.T, h *stopping, _ State) {
			changeRecord(t, h.s, "mark the record overflowed", func(st *State) { st.Overflowed = true })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := stoppingHead(t, time.Hour, tc.idle)
			if tc.foreign {
				changeRecord(t, h.s, "carry another release's snapshot in the claim", func(st *State) { st.Claim.Hash = foreignSnapshot })
			}
			stopped := h.stop(t)
			if tc.after != nil {
				tc.after(t, h, stopped)
			}
			st, _ := recordRunsStored(t, h.s)
			carriage, err := h.writer.CarriesHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
			if err != nil {
				t.Fatalf("CarriesHead: %v", err)
			}
			want := Carriage{Carried: true, Overflowed: st.Overflowed}
			if tc.stopped {
				want = Carriage{Overflowed: st.Overflowed, Stopped: true}
			}
			if carriage != want {
				t.Fatalf("CarriesHead of %+v at %v = %+v, want %+v", st, h.fake.Now(), carriage, want)
			}
		})
	}
}
