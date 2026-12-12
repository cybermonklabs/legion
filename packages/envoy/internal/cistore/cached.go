package cistore

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// cachedRecord is what the store's copy keeps of one record of the bucket (decodeRecord): the
// head, the fields the summary loop schedules and claims the record by, and two facts it derives
// from the record's check runs, suites and commit statuses -- its snapshot (State.Hash) and whether
// it can settle (settlementReady) -- but never those runs, suites and statuses themselves.
//
// Those are nearly all of a record's bytes. A row is the same couple of hundred bytes whatever its
// record holds, so the copy grows with the number of heads, not with their size. The loop reads a
// record whole from the bucket only where it needs more than a row: a claim and its publication
// read it (casState, ClaimStillHeld, whose record every settlement is built from), and the line
// that names what holds a head reads the record at the row's revision (logOwed).
type cachedRecord struct {
	contracts.CIHead
	Revision uint64
	// stored is when the bucket stored that record, in Unix milliseconds on the server's clock, and
	// 0 where the entry named no time: the bucket's MaxAge expires the record from the bucket with
	// no marker, and the copy drops the row for it (Store.expired).
	stored         int64
	Generation     uint64
	LastEventAt    int64
	SettledEmitted bool
	Overflowed     bool
	Schema         int
	Claim          *SettlementClaim
	VerifiedRev    uint64
	VerifyRetryAt  int64
	// ready is settlementReady of the record.
	ready bool
	// waiting is waitsOnAnEnd of a record a webhook wrote (State.Webhook): it holds a check run
	// that has not finished or a suite that holds it, the holds a lost end webhook leaves and a
	// read of GitHub can mend. A record without the webhook mark is never waiting: Dispatch's pass
	// reads its head again on a wait of its own, so a read request would read it twice.
	waiting bool
	// stopped says the record's VerifyStopped is its own snapshot: the episode of that snapshot was
	// given up (giveUp, Writer.RetireVerify), and no observation has changed the record since
	// (verifyStopped).
	stopped bool
	// resettled says the record's snapshot matches its verified SettledHash (resettles), so a
	// store with verify on settles it again without a verify request.
	resettled bool
	// publishing says the record's Ext marks publishing the generation and snapshot of the claim it
	// carries (State.markCounts): the claim's settlement may have left the listener, so a stale
	// claim is renewed with its generation rather than reclaimed (RenewSettlement).
	publishing bool
	// snapshot is the record's State.Hash, as its bytes.
	snapshot [sha256.Size]byte
}

// cachedOf is the row of st, the record at revision. It spells the snapshot in hex only for a
// record that holds a snapshot to compare it with (VerifyStopped, SettledHash).
func cachedOf(st State, revision uint64) cachedRecord {
	snapshot := st.snapshot()
	var hash string
	if st.VerifyStopped != "" || st.SettledHash != "" {
		hash = hex.EncodeToString(snapshot[:])
	}
	return cachedRecord{
		CIHead:         st.head(),
		Revision:       revision,
		Generation:     st.Generation,
		LastEventAt:    st.LastEventAt,
		SettledEmitted: st.SettledEmitted,
		Overflowed:     st.Overflowed,
		Schema:         st.Schema,
		Claim:          st.Claim,
		VerifiedRev:    st.VerifiedRev,
		VerifyRetryAt:  st.VerifyRetryAt,
		ready:          settlementReady(st),
		waiting:        waitsOnAnEnd(st) && st.Webhook,
		stopped:        st.VerifyStopped != "" && st.VerifyStopped == hash,
		resettled:      resettles(st.SettledHash, hash),
		publishing:     st.publishingMarked(),
		snapshot:       snapshot,
	}
}

// Hash is the record's snapshot, as State.Hash writes it.
func (r cachedRecord) Hash() string {
	return hex.EncodeToString(r.snapshot[:])
}

// decodeRecord is the row a put record of the bucket leaves in the copy: the row of the state
// decodeState keeps, and nothing for a record decodeState keeps nothing of. The decoded state is
// garbage once its row is made, so the copy holds no record's runs, suites or statuses.
func decodeRecord(entry kvwatch.Entry) (cachedRecord, bool, error) {
	st, keep, err := decodeState(entry)
	if err != nil || !keep {
		return cachedRecord{}, keep, err
	}
	row := cachedOf(st, entry.Revision)
	if !entry.Created.IsZero() {
		row.stored = entry.Created.UnixMilli()
	}
	return row, true, nil
}

// waitsOnAnEnd reports whether st holds its head on something GitHub ends: a check run that has
// not finished (terminal), its Ext's OtherRuns included, or a suite that holds it (suiteHolds). An
// overflowed record waits on nothing a read could bring, since it never settles; neither does a
// record whose checks have all finished but carry no run id, nor one that holds no check at all.
func waitsOnAnEnd(st State) bool {
	if st.Overflowed {
		return false
	}
	for _, check := range st.Checks {
		switch classify(check) {
		case catRunning, catQueued:
			return true
		}
	}
	if holdsOtherRun(st) {
		return true
	}
	for _, suite := range st.Suites {
		if suiteHolds(suite) {
			return true
		}
	}
	return false
}
