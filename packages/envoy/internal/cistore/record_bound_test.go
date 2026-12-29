package cistore

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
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

func TestASettlementNATSRefusesIsNotPublishedAgain(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	pub := &failingPub{err: fmt.Errorf("publish: %w", bus.ErrTooLarge)}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "43"
		sha    = "1234567890abcdef1234567890abcdef12345678"
	)
	if err := recordCheck(store, owner, repo, number, sha, "build", "900", "https://github.com/example-org/example-repo/runs/900", "completed", "success", "2026-09-27T00:00:00Z"); err != nil {
		t.Fatalf("record check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)

	runSummaryTick(store, pub, 0, logging.New("test"))
	if pub.count() != 1 {
		t.Fatalf("the first tick attempted %d settlements, want one", pub.count())
	}
	if got := getState(t, store, owner, repo, number, sha); !got.Overflowed {
		t.Fatal("the record of a settlement NATS refused is not marked overflowed")
	}
	runSummaryTick(store, pub, 0, logging.New("test"))
	if pub.count() != 1 {
		t.Fatalf("a settlement NATS refused was attempted %d times, want once", pub.count())
	}
}

// casWriteMargin is the most that the writes no bound holds add to a CI record. A CI write stores
// the record within maxRecordBytes (sealRecord), or marks it overflowed (atBounds). The writes
// through casRecord are not measured against the bound: the settlement claim (ClaimSettlement,
// refreshClaim, TakeOverClaim); a release, a reclaim or a stopped verify, which moves the
// generation and names the stopped snapshot (ReleaseClaim, ReclaimSettlement, stopEpisode); the
// settled mark (MarkSettled); the overflow mark (markOverflowed); and Dispatch's held mark
// (Writer.MarkHeld). A write through casState also stamps the record's schema, which a record an
// older writer stored lacks. The fields they write, each at its widest, the overflow mark's 18
// bytes among them, add at most this margin, as
// TestARecordAtItsBoundFitsTheHubsMaxPayloadWithWhatItsUnboundedWritesAdd measures.
const casWriteMargin = 1 << 10

// The listener stores each CI record as one NATS message, which the hub refuses past its max
// payload. The hub's configuration sets no max_payload (packages/envoy/infra renders none), so the
// hub takes nats-server's default, which this test reads from a server started with none. A record
// at its bound, with what the writes no bound holds add and the header of the compare-and-swap put
// that stores it, fits under that max payload.
func TestARecordAtItsBoundFitsTheHubsMaxPayloadWithWhatItsUnboundedWritesAdd(t *testing.T) {
	t.Parallel()
	hash := State{}.Hash()
	st := State{Owner: "example-org", Repo: "example-repo", Number: "42", SHA: "1234567890abcdef1234567890abcdef12345678"}
	before, err := json.Marshal(&st)
	if err != nil {
		t.Fatalf("encode the record with no schema: %v", err)
	}
	// Each field at its widest: a number at the most digits its type can take, the claim's ID as
	// id.New makes it, each snapshot hash as State.Hash writes it. settled_emitted stays false, its
	// wider form, and encodeRecord stamps the schema the baseline lacks.
	st.Claim = &SettlementClaim{ID: id.New(), Hash: hash, Generation: math.MaxUint64, ClaimedAt: math.MinInt64, Verify: true}
	st.Generation, st.EmittedCount, st.SettledHash = math.MaxUint64, math.MaxUint64, hash
	st.Overflowed = true
	st.VerifyStopped, st.VerifyStops, st.VerifyRetryAt = hash, math.MinInt, math.MinInt64
	st.VerifyHeldRev, st.VerifyHeldStream, st.VerifyHeldAt = math.MaxUint64, math.MinInt64, math.MinInt64
	after, err := encodeRecord(&st)
	if err != nil {
		t.Fatalf("encode the record with the fields of every write no bound holds: %v", err)
	}
	added := len(after) - len(before)
	if added <= 0 || added > casWriteMargin {
		t.Fatalf("the writes no bound holds add %d bytes to a record, want more than 0 and at most casWriteMargin, %d", added, casWriteMargin)
	}

	_, uri := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	conn := testnats.Connect(t, uri)
	defer conn.Close()
	maxPayload := conn.MaxPayload()
	if maxPayload <= 0 {
		t.Fatalf("UNKNOWN: the server announced a max payload of %d bytes", maxPayload)
	}
	put := natsgo.NewMsg("$KV.envoy_ci_state.key")
	put.Header.Set(natsgo.ExpectedLastSubjSeqHdr, strconv.FormatUint(math.MaxUint64, 10))
	header := bus.MessageBytes(put)
	if size := int64(maxRecordBytes + casWriteMargin + header); size > maxPayload {
		t.Fatalf("a record at its %d-byte bound with the %d-byte margin of the writes no bound holds and its put's %d-byte header takes %d bytes, past the hub's max payload of %d",
			maxRecordBytes, casWriteMargin, header, size, maxPayload)
	}
	t.Logf("the writes no bound holds add %d bytes and the put's header %d: a record at its %d-byte bound takes at most %d of the hub's %d-byte max payload",
		added, header, maxRecordBytes, maxRecordBytes+added+header, maxPayload)
}
