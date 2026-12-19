package cistore

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"unique"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// cachedRecord is what the store's copy keeps of one record of the bucket (decodeRecord): the
// head, the fields the summary loop schedules and claims the record by, and two facts it derives
// from the record's check runs, suites and commit statuses -- its snapshot (State.Hash) and whether
// it can settle (SettlementReady) -- but never those runs, suites and statuses themselves.
//
// Those are nearly all of a record's bytes. A row is the same couple of hundred bytes whatever its
// record holds, so the copy grows with the number of heads, not with their size. The loop reads a
// record whole from the bucket only where it needs more than a row: a claim and its publication
// read it (casState, ClaimStillHeld, whose record every settlement is built from), and the line
// that names what holds a head reads the record at the row's revision (logOwed).
type ciRepo struct {
	owner, repo string
}

// cachedExtra holds fields absent on almost all cached rows (non-zero verify retry backoff, a hold
// of the head's verify request, or a non-decimal PR number / non-40-hex SHA) so ordinary settled
// rows stay 128 bytes with no per-row string allocations.
type cachedExtra struct {
	verifyRetryAt int64
	// verifyHeldRev, verifyHeldStream and verifyHeldAt are the record's VerifyHeldRev,
	// VerifyHeldStream and VerifyHeldAt, which the summary loop's verify wait reads (verify.go).
	verifyHeldRev    uint64
	verifyHeldStream int64
	verifyHeldAt     int64
	number           string
	sha              string
	hasNumber        bool
	hasSHA           bool
}

type cachedRecord struct {
	repo     unique.Handle[ciRepo]
	Claim    *SettlementClaim
	extra    *cachedExtra
	Revision uint64
	// stored is when the bucket stored that record, in Unix milliseconds on the server's clock, and
	// 0 where the entry named no time: the bucket's MaxAge expires the record from the bucket with
	// no marker, and the copy drops the row for it (Store.expired).
	stored      int64
	Generation  uint64
	LastEventAt int64
	VerifiedRev uint64
	// snapshot is the record's State.Hash, as its bytes.
	snapshot [sha256.Size]byte
	// sha is the lowercase 40-hex commit SHA as 20 raw bytes when standard (extra == nil || !extra.hasSHA).
	sha [20]byte
	// number is the decimal PR number when standard (-1 for empty), or 0 when extra.hasNumber is set.
	number int32
	// legacySchema records st.Schema == 0 without truncating larger schema numbers.
	legacySchema   bool
	SettledEmitted bool
	Overflowed     bool
	// ready is SettlementReady of the record.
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
}

func (r cachedRecord) head() contracts.CIHead {
	rp := r.repo.Value()
	return contracts.CIHead{
		Owner:  rp.owner,
		Repo:   rp.repo,
		Number: r.numberString(),
		SHA:    r.shaString(),
	}
}

func (r cachedRecord) numberString() string {
	if r.extra != nil && r.extra.hasNumber {
		return r.extra.number
	}
	if r.number < 0 {
		return ""
	}
	return strconv.FormatInt(int64(r.number), 10)
}

func (r cachedRecord) shaString() string {
	if r.extra != nil && r.extra.hasSHA {
		return r.extra.sha
	}
	return hex.EncodeToString(r.sha[:])
}

func (r cachedRecord) verifyRetryAt() int64 {
	if r.extra == nil {
		return 0
	}
	return r.extra.verifyRetryAt
}

// verifyHeld is the record's VerifyHeldRev, VerifyHeldStream and VerifyHeldAt: the hold Dispatch
// last made of the head's verify request, and zeros where it made none.
func (r cachedRecord) verifyHeld() (rev uint64, stream, at int64) {
	if r.extra == nil {
		return 0, 0, 0
	}
	return r.extra.verifyHeldRev, r.extra.verifyHeldStream, r.extra.verifyHeldAt
}

func parseCachedNumber(s string) (int32, bool) {
	if s == "" {
		return -1, true
	}
	n, err := strconv.ParseInt(s, 10, 32)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != s {
		return 0, false
	}
	return int32(n), true
}

func parseCachedSHA(s string) ([20]byte, bool) {
	var out [20]byte
	if len(s) != 40 {
		return out, false
	}
	if _, err := hex.Decode(out[:], []byte(s)); err != nil {
		return out, false
	}
	for i := range len(s) {
		if s[i] >= 'A' && s[i] <= 'F' {
			return out, false
		}
	}
	return out, true
}

// cachedOf is the row of st, the record at revision. It spells the snapshot in hex only for a
// record that holds a snapshot to compare it with (VerifyStopped, SettledHash).
func cachedOf(st State, revision uint64) cachedRecord {
	snapshot := st.snapshot()
	var hash string
	if st.VerifyStopped != "" || st.SettledHash != "" {
		hash = hex.EncodeToString(snapshot[:])
	}
	num, numOK := parseCachedNumber(st.Number)
	sha, shaOK := parseCachedSHA(st.SHA)
	var extra *cachedExtra
	held := st.VerifyHeldRev != 0 || st.VerifyHeldStream != 0 || st.VerifyHeldAt != 0
	if st.VerifyRetryAt != 0 || held || !numOK || !shaOK {
		extra = &cachedExtra{
			verifyRetryAt:    st.VerifyRetryAt,
			verifyHeldRev:    st.VerifyHeldRev,
			verifyHeldStream: st.VerifyHeldStream,
			verifyHeldAt:     st.VerifyHeldAt,
			hasNumber:        !numOK,
			hasSHA:           !shaOK,
		}
		if !numOK {
			extra.number = st.Number
		}
		if !shaOK {
			extra.sha = st.SHA
		}
	}
	return cachedRecord{
		repo:           unique.Make(ciRepo{owner: st.Owner, repo: st.Repo}),
		Claim:          st.Claim,
		extra:          extra,
		Revision:       revision,
		Generation:     st.Generation,
		LastEventAt:    st.LastEventAt,
		VerifiedRev:    st.VerifiedRev,
		snapshot:       snapshot,
		sha:            sha,
		number:         num,
		legacySchema:   st.Schema == 0,
		SettledEmitted: st.SettledEmitted,
		Overflowed:     st.Overflowed,
		ready:          SettlementReady(st),
		waiting:        waitsOnAnEnd(st) && st.Webhook,
		stopped:        st.VerifyStopped != "" && st.VerifyStopped == hash,
		resettled:      resettles(st.SettledHash, hash),
	}
}

// Hash is the record's snapshot, as State.Hash writes it.
func (r cachedRecord) Hash() string {
	return hex.EncodeToString(r.snapshot[:])
}

// decodeRecord is the row a put record of the bucket leaves in the copy: the row of the state
// DecodeState keeps, and nothing for a record DecodeState keeps nothing of. The decoded state is
// garbage once its row is made, so the copy holds no record's runs, suites or statuses.
func decodeRecord(entry kvwatch.Entry) (cachedRecord, bool, error) {
	st, keep, err := DecodeState(entry)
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
// not finished (terminal), or a suite that holds it (suiteHolds). An overflowed record waits on
// nothing a read could bring, since it never settles; neither does a record whose checks have all
// finished but carry no run id, nor one that holds no check at all.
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
