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
	ready            bool
	waiting          bool
	stopped          bool
	webhook          bool
	runsWhole        bool
	owesCensus       bool
	owesCount        bool
	others           bool
	snapshot         [sha256.Size]byte
}

func cachedOf(st State, revision uint64, verdictApp string) cachedRecord {
	runs := currentRuns(st)
	snapshot := st.snapshotOf(runs)
	runs = observedRuns(st, runs)
	gaps := membershipGaps(st, verdictApp)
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
		ready:            readyWithRuns(st, runs) && len(gaps) == 0,
		waiting:          waitsWithRuns(st, runs) && st.Webhook,
		stopped:          st.VerifyStopped != "" && st.VerifyStopped == hex.EncodeToString(snapshot[:]),
		webhook:          st.Webhook,
		runsWhole:        st.RunsWhole,
		owesCensus:       st.Webhook && !st.RunsWhole && !st.Overflowed,
		owesCount:        st.Webhook && !st.SettledEmitted && !st.Overflowed && owesCount(st, verdictApp, gaps),
		others:           st.Others != nil || st.SettledDigest != "",
		snapshot:         snapshot,
	}
}

func (r cachedRecord) Hash() string {
	return hex.EncodeToString(r.snapshot[:])
}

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
	return waitsWithRuns(st, observedRuns(st, currentRuns(st)))
}

func waitsWithRuns(st State, runs []projectedRun) bool {
	if st.Overflowed {
		return false
	}
	if waitsOnRun(runs) {
		return true
	}
	for _, suite := range st.Suites {
		if suiteHolds(suite) {
			return true
		}
	}
	return false
}
