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
	rerunsAlone      bool
	refused          bool
	owesMembership   bool
	owesFacts        bool
	owesResult       bool
	snapshot         [sha256.Size]byte
}

// runsRead is what a record's row and its evidence both read of its runs.
type runsRead struct {
	view     runView
	runs     []projectedRun
	gaps     []suiteGap
	snapshot [sha256.Size]byte
}

func readRuns(st State, verdictApp string) runsRead {
	view := projectRuns(st)
	runs := observedRuns(st, view.runs)
	return runsRead{view: view, runs: runs, gaps: membershipGaps(st, runs, verdictApp), snapshot: st.snapshotOf(view)}
}

func cachedOf(st State, revision uint64, verdictApp string) cachedRecord {
	return rowFrom(st, readRuns(st, verdictApp), revision, verdictApp)
}

func rowFrom(st State, read runsRead, revision uint64, verdictApp string) cachedRecord {
	runs, gaps, snapshot := read.runs, read.gaps, read.snapshot
	ready := readyWithRuns(st, runs)
	refused := st.RefusedHash != "" && st.RefusedHash == hex.EncodeToString(snapshot[:])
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
		ready:            ready && len(gaps) == 0 && !refused,
		waiting:          waitsWithRuns(st, runs) && st.Webhook,
		rerun:            ready && len(gaps) > 0 && st.Webhook && len(shortReruns(gapsOf(st, suiteRuns(st, verdictApp)))) > 0,
		stopped:          st.VerifyStopped != "" && st.VerifyStopped == hex.EncodeToString(snapshot[:]),
		rerunsAlone:      len(shortReruns(gaps)) == len(gaps),
		refused:          refused,
		owesMembership:   !st.SettledEmitted && !st.Overflowed && len(gaps) > 0,
		owesFacts:        refused && !st.Overflowed && (!st.HoldsEverySuite() || HeadRecord{state: st}.LacksAnAttempt(verdictApp)),
		owesResult:       st.Webhook && !st.Overflowed && lacksAResult(runs),
		snapshot:         snapshot,
	}
}

func (r cachedRecord) withOwnClaim() cachedRecord {
	if r.Claim != nil {
		claim := *r.Claim
		r.Claim = &claim
	}
	return r
}

func (r cachedRecord) Hash() string {
	return hex.EncodeToString(r.snapshot[:])
}

func decodeRecord(entry kvwatch.Entry, verdictApp string) (cachedRecord, bool, error) {
	row, _, _, keep, err := readRecord(entry, verdictApp)
	return row, keep, err
}

func readRecord(entry kvwatch.Entry, verdictApp string) (row cachedRecord, st State, read runsRead, keep bool, err error) {
	st, keep, err = DecodeState(entry)
	if err != nil || !keep {
		return cachedRecord{}, State{}, runsRead{}, keep, err
	}
	read = readRuns(st, verdictApp)
	row = rowFrom(st, read, entry.Revision, verdictApp)
	if !entry.Created.IsZero() {
		row.stored = entry.Created.UnixMilli()
	}
	return row, st, read, true, nil
}

// decodeRecord is the row of entry, as decodeRecord reads it. Where entry is the record the store's
// own last write of its key put (writtenRecords), it is the row the write read from the state it
// encoded, and the record is not decoded again. Where another store wrote it, the state goes to this
// store's next write of the key.
func (s *Store) decodeRecord(entry kvwatch.Entry) (cachedRecord, bool, error) {
	row, held := s.written.rowOf(entry.Key, entry.Revision, entry.Value)
	if !held {
		row, st, read, keep, err := readRecord(entry, s.verdictApp)
		if err != nil || !keep {
			return cachedRecord{}, keep, err
		}
		s.written.saw(entry, st, func() recordEvidence { return s.evidenceFrom(st, read) })
		return row.withOwnClaim(), true, nil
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
