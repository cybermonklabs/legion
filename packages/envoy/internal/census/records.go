package census

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/session"
)

// Window is how long an absence counts, in observed clock.
const Window = 72 * time.Hour

// Tick is the unit of the clock lease, 20 seconds. The owner writes the clock a little more often
// than once a tick (stepEvery) and exports only while its last clock write landed within one
// tick. A contender takes the clock only after its revision has not changed for takeoverTicks
// ticks, 60 seconds, of the contender's own monotonic clock.
const (
	Tick          = 20 * time.Second
	takeoverTicks = 3
	maximumStep   = 60 * time.Second
)

// stepEvery is how often a producer of tick steps: a tenth under the tick, so a healthy owner's
// next clock write lands before its last one is a tick old.
func stepEvery(tick time.Duration) time.Duration { return tick - tick/10 }

// The census's keys in the known-session bucket, which no session id can take.
const (
	clockKey    = session.CensusKeyPrefix + "clock"
	statePrefix = session.CensusKeyPrefix + "s."
)

// sessionKey is the key of sessionID's state record. The digest keeps the key one length
// whatever the id's, and keeps the id itself out of the census's keys.
func sessionKey(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return statePrefix + hex.EncodeToString(sum[:])
}

func validToken(token string) bool {
	return len(token) == 32 && strings.Trim(token, "0123456789abcdef") == ""
}

// absenceRecord is one session's state in one window: the admission token last seen, and for an
// absent session the observed clock of its last token change. The owner writes it when the
// session is first active in the window and at each change between active and absent.
type absenceRecord struct {
	Window   int64
	Activity string
	Since    uint64
	Absent   bool
}

// storedState is absenceRecord in the bucket. c is there for an absent session alone, so its
// presence is the state.
type storedState struct {
	Version  int     `json:"v"`
	Window   int64   `json:"w"`
	Activity string  `json:"a"`
	Since    *uint64 `json:"c,omitempty"`
}

func (r absenceRecord) encode() ([]byte, error) {
	stored := storedState{Version: 1, Window: r.Window, Activity: r.Activity}
	if r.Absent {
		stored.Since = &r.Since
	}
	return json.Marshal(stored)
}

// decodeState reads a state record, false for a value that is not one: the census then holds no
// record of that session.
func decodeState(value []byte) (absenceRecord, bool) {
	var stored storedState
	if json.Unmarshal(value, &stored) != nil || stored.Version != 1 || (stored.Activity != "" && !validToken(stored.Activity)) {
		return absenceRecord{}, false
	}
	record := absenceRecord{Window: stored.Window, Activity: stored.Activity}
	if stored.Since != nil {
		record.Since, record.Absent = *stored.Since, true
	}
	return record, true
}

type storedMark struct {
	Record  absenceRecord
	Written time.Time
	// A state PUT can land after its caller stops waiting. Its clock fence must be replaced
	// before any stored time bounds that PUT from above; KeepSince is that replacement's time.
	// A loaded record has its actual stored time in Written and needs neither field.
	Attempt   uint64
	KeepSince time.Time
	// A lost answer reserves room but proves no value, so an identical desired value must retry.
	Unconfirmed bool
}

// clockRecord is the lease and the clock. A value cannot hold its own stored time, so it carries
// the totals through the write before it, and what decides the credit of the interval that ends
// at its own stored time (clockEntry.totals).
type clockRecord struct {
	Version  int    `json:"v"`
	Owner    string `json:"o"`
	Observed uint64 `json:"c"`
	Previous int64  `json:"t"`
	// Start is the stored time of the window's first clock write, and names the window in every
	// state record.
	Start  int64  `json:"s"`
	Paused uint64 `json:"p"`
	Gap    uint64 `json:"g"`
	Credit bool   `json:"q"`
	// Seen has bit i set once the i-th configured machine registered a session in the window, and
	// Unexpected says one outside them did.
	Seen       uint8 `json:"m"`
	Unexpected bool  `json:"f"`
	// Cause is why the window started (cause).
	Cause cause `json:"r"`
}

// cause is why a window started.
type cause uint8

const (
	// causeFirst: the bucket held no clock.
	causeFirst cause = iota
	// causeOlderBuild: a registry record written in the window has no written_at, or one that is
	// not its updated_at, so a build that does not stamp it wrote that record.
	causeOlderBuild
	// causeClockReplaced: the owner read a clock it did not write last, after a writer hold or a
	// restore of the bucket put an earlier clock and earlier records back.
	causeClockReplaced
)

func (c cause) String() string {
	switch c {
	case causeOlderBuild:
		return "older_build_write"
	case causeClockReplaced:
		return "clock_replaced"
	}
	return "first"
}

type clockEntry struct {
	Record   clockRecord
	Stored   time.Time
	Revision uint64
}

// totals is the clock through this entry's own stored time. The interval since the write before
// it is credited only where that write's owner wrote this one with both caches continuous, and
// only up to the owner's own monotonic gap; a stored or monotonic gap past maximumStep credits
// nothing.
func (e clockEntry) totals() (observed, paused uint64, start int64) {
	r := e.Record
	observed, paused, start = r.Observed, r.Paused, r.Start
	if start == 0 {
		start = e.Stored.UnixNano()
	}
	if r.Previous == 0 || e.Stored.UnixNano() <= r.Previous {
		return observed, paused, start
	}
	gap := uint64(e.Stored.UnixNano() - r.Previous)
	var credited uint64
	if r.Credit && gap <= uint64(maximumStep) && r.Gap <= uint64(maximumStep) {
		credited = min(gap, r.Gap)
	}
	return saturatedAdd(observed, credited), saturatedAdd(paused, gap-credited), start
}

// next is the record owner writes over e, gap after its own last write.
func (e clockEntry) next(owner string, gap time.Duration, continuous bool, seen uint8, unexpected bool) clockRecord {
	observed, paused, start := e.totals()
	return clockRecord{
		Version: 1, Owner: owner, Observed: observed, Paused: paused,
		Start: start, Previous: e.Stored.UnixNano(), Gap: uint64(max(gap, 0)),
		Credit:     continuous && e.Record.Owner == owner,
		Seen:       e.Record.Seen | seen,
		Unexpected: e.Record.Unexpected || unexpected,
		Cause:      e.Record.Cause,
	}
}

func saturatedAdd(a, b uint64) uint64 {
	if math.MaxUint64-a < b {
		return math.MaxUint64
	}
	return a + b
}
