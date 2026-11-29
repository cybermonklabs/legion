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
// Those are nearly all of a record's bytes: a head of 116 check runs stores about 15 kB. A row is
// the same couple of hundred bytes whatever its record holds, so the copy grows with the number of
// heads, not with their size. The loop reads a record whole from the bucket only where it needs
// more than a row:
// a claim and its publication read it already (casState, ClaimStillHeld), the line that names what
// holds a head reads the record at the row's revision (logOwed), and a publication after a verify
// answer reads it from the stream leader (checkVerify).
type cachedRecord struct {
	contracts.CIHead
	// Revision is the revision of the record the row was made from.
	Revision uint64
	// stored is when the bucket stored that record, in Unix milliseconds on the server's clock, and
	// 0 where the entry named no time: the bucket's MaxAge expires the record from the bucket with
	// no marker, and the copy drops the row for it (Store.pruneExpired).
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
	// stopped says the record's VerifyStopped is its own snapshot: the summary loop gave up the
	// episode of that snapshot, and no observation has changed the record since (verifyStopped).
	stopped bool
	// snapshot is the record's State.Hash, as its bytes.
	snapshot [sha256.Size]byte
}

// cachedOf is the row of st, the record at revision.
func cachedOf(st State, revision uint64) cachedRecord {
	snapshot := st.snapshot()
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
		stopped:        st.VerifyStopped != "" && st.VerifyStopped == hex.EncodeToString(snapshot[:]),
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
