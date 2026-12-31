package cistore

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

type cachedRecord struct {
	contracts.CIHead
	Revision            uint64
	stored              int64
	Generation          uint64
	LastEventAt         int64
	SettledEmitted      bool
	Overflowed          bool
	Schema              int
	Claim               *SettlementClaim
	VerifiedRev         uint64
	VerifyRetryAt       int64
	VerifyHeldRev       uint64
	VerifyHeldStream    int64
	VerifyHeldAt        int64
	VerifyDeferredUntil int64
	ready               bool
	waiting             bool
	rerun               bool
	stopped             bool
	snapshot            [sha256.Size]byte
}

func cachedOf(st State, revision uint64, verdictApp string) cachedRecord {
	snapshot := st.snapshot()
	ready := readyButSuites(st)
	var gaps []suiteGap
	if ready {
		gaps = suiteGaps(st, verdictApp)
	}
	return cachedRecord{
		CIHead:              st.head(),
		Revision:            revision,
		Generation:          st.Generation,
		LastEventAt:         st.LastEventAt,
		SettledEmitted:      st.SettledEmitted,
		Overflowed:          st.Overflowed,
		Schema:              st.Schema,
		Claim:               st.Claim,
		VerifiedRev:         st.VerifiedRev,
		VerifyRetryAt:       st.VerifyRetryAt,
		VerifyHeldRev:       st.VerifyHeldRev,
		VerifyHeldStream:    st.VerifyHeldStream,
		VerifyHeldAt:        st.VerifyHeldAt,
		VerifyDeferredUntil: st.VerifyDeferredUntil,
		ready:               ready && len(gaps) == 0,
		waiting:             waitsOnAnEnd(st) && st.Webhook,
		rerun:               len(shortReruns(gaps)) > 0 && st.Webhook,
		stopped:             st.VerifyStopped != "" && st.VerifyStopped == hex.EncodeToString(snapshot[:]),
		snapshot:            snapshot,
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

// decodeRecord is the row of entry, as decodeRecord reads it. Where entry is the record the store's
// own last write of its key put (writtenRecords), it is the row the write read from the state it
// encoded, and the record is not decoded again.
func (s *Store) decodeRecord(entry kvwatch.Entry) (cachedRecord, bool, error) {
	row, held := s.written.rowOf(entry.Key, entry.Revision, entry.Value)
	if !held {
		return decodeRecord(entry, s.verdictApp)
	}
	if !entry.Created.IsZero() {
		row.stored = entry.Created.UnixMilli()
	}
	if checkWritten != nil {
		checkWritten(entry.Key, row, func() (any, error) {
			decoded, _, err := decodeRecord(entry, s.verdictApp)
			return decoded, err
		})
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
