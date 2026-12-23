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

func stepEvery(tick time.Duration) time.Duration { return tick - tick/10 }

const (
	clockKey    = session.CensusKeyPrefix + "clock"
	statePrefix = session.CensusKeyPrefix + "s."
)

func sessionKey(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return statePrefix + hex.EncodeToString(sum[:])
}

func validToken(token string) bool {
	return len(token) == 32 && strings.Trim(token, "0123456789abcdef") == ""
}

type absenceRecord struct {
	Window   int64
	Activity string
	Since    uint64
	Absent   bool
}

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
	Record      absenceRecord
	Written     time.Time
	Attempt     uint64
	KeepSince   time.Time
	Unconfirmed bool
}

type clockRecord struct {
	Version    int    `json:"v"`
	Owner      string `json:"o"`
	Observed   uint64 `json:"c"`
	Previous   int64  `json:"t"`
	Start      int64  `json:"s"`
	Paused     uint64 `json:"p"`
	Gap        uint64 `json:"g"`
	Credit     bool   `json:"q"`
	Seen       uint8  `json:"m"`
	Unexpected bool   `json:"f"`
	Cause      cause  `json:"r"`
}

type cause uint8

const (
	causeFirst cause = iota
	causeOlderBuild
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
