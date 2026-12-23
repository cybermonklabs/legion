package cistore

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

type cachedRecord struct {
	contracts.CIHead
	Revision         uint64
	stored           int64
	Generation       uint64
	LastEventAt      int64
	SettledEmitted   bool
	Overflowed       bool
	Schema           int
	Claim            *SettlementClaim
	VerifiedRev      uint64
	VerifyRetryAt    int64
	VerifyHeldRev    uint64
	VerifyHeldStream int64
	VerifyHeldAt     int64
	// ready is settlementReady of the record, with the store's verdict App.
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
	// snapshot is the record's State.Hash, as its bytes.
	snapshot [sha256.Size]byte
}

// cachedOf is the row of st, the record at revision, its readiness read with verdictApp, the
// store's verdict App (WithVerdictApp, settlementReady).
func cachedOf(st State, revision uint64, verdictApp string) cachedRecord {
	snapshot := st.snapshot()
	return cachedRecord{
		CIHead:           st.head(),
		Revision:         revision,
		Generation:       st.Generation,
		LastEventAt:      st.LastEventAt,
		SettledEmitted:   st.SettledEmitted,
		Overflowed:       st.Overflowed,
		Schema:           st.Schema,
		Claim:            st.Claim,
		VerifiedRev:      st.VerifiedRev,
		VerifyRetryAt:    st.VerifyRetryAt,
		VerifyHeldRev:    st.VerifyHeldRev,
		VerifyHeldStream: st.VerifyHeldStream,
		VerifyHeldAt:     st.VerifyHeldAt,
		ready:            settlementReady(st, verdictApp),
		waiting:          waitsOnAnEnd(st) && st.Webhook,
		stopped:          st.VerifyStopped != "" && st.VerifyStopped == hex.EncodeToString(snapshot[:]),
		snapshot:         snapshot,
	}
}

// Hash is the record's snapshot, as State.Hash writes it.
func (r cachedRecord) Hash() string {
	return hex.EncodeToString(r.snapshot[:])
}

// decodeRecord is the row a put record of the bucket leaves in the copy: the row of the state
// DecodeState keeps, read with the store's verdict App (cachedOf), and nothing for a record
// DecodeState keeps nothing of. The decoded state is garbage once its row is made, so the copy
// holds no record's runs, suites or statuses.
func decodeRecord(entry kvwatch.Entry, verdictApp string) (cachedRecord, bool, error) {
	st, keep, err := DecodeState(entry)
	if err != nil || !keep {
		return cachedRecord{}, keep, err
	}
	row := cachedOf(st, entry.Revision, verdictApp)
	if !entry.Created.IsZero() {
		row.stored = entry.Created.UnixMilli()
	}
	return row, true, nil
}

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
	for _, suite := range st.Suites {
		if suiteHolds(suite) {
			return true
		}
	}
	return false
}
