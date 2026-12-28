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
	rerun            bool
	stopped          bool
	readDues         []readDue
	snapshot         [sha256.Size]byte
}

func cachedOf(st State, revision uint64, verdictApp string) cachedRecord {
	snapshot := st.snapshot()
	ready := readyButSuites(st)
	var gaps []suiteGap
	if ready {
		gaps = suiteGaps(st, verdictApp)
	}
	row := cachedRecord{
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
		ready:            ready && len(gaps) == 0,
		waiting:          waitsOnAnEnd(st) && st.Webhook,
		rerun:            len(shortReruns(gaps)) > 0 && st.Webhook,
		stopped:          st.VerifyStopped != "" && st.VerifyStopped == hex.EncodeToString(snapshot[:]),
		snapshot:         snapshot,
	}
	switch {
	case row.waiting:
		row.readDues = readPlan(st)
	case row.rerun:
		// A re-run whose only holds are short suites asks on its own schedule (oweReadLocked).
	case !row.ready && st.Webhook && ready && st.Overflowed:
		if dues := suiteEndPlan(st, verdictApp); dues != nil {
			row.waiting, row.readDues = true, dues
		}
	}
	return row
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
