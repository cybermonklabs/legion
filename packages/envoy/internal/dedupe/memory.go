package dedupe

import (
	"slices"
	"sync"
	"time"
)

const (
	sweepEvery   = time.Minute
	forwardsKept = 16
)

type memoryRecord struct {
	delivered bool
	kept      bool
	attempt   uint64
	at        time.Time
	forwards  []Forward
	intended  []Forward
}

// Memory is the delivery ledger of a listener that cannot open the listener state bucket (its
// NATS user lacks the grant) and so delivers as the machine's one process: it keeps the records
// in process, and a restart forgets them. No other process writes to it, so it never defers.
type Memory struct {
	mu            sync.Mutex
	records       map[Key]memoryRecord
	attempts      uint64
	takeoverAfter time.Duration
	now           func() time.Time
	lastSweep     time.Time
}

// NewMemory makes an empty in-process ledger. takeoverAfter is how long an attempt nothing has
// settled holds the pair, as KVConfig.TakeoverAfter: the longest a delivery can take and a margin.
func NewMemory(takeoverAfter time.Duration) *Memory {
	return &Memory{records: make(map[Key]memoryRecord), takeoverAfter: takeoverAfter, now: time.Now}
}

// Attempt is Delivered for a pair delivered within DeliveredAge, and InFlight for one whose attempt
// nothing has settled within the takeover age or that Keep kept within AttemptedAge, Holding that attempt's intended
// forwards; otherwise it records the attempt with its intended forwards and is Proceed, InDoubt those of an attempt it replaced.
func (m *Memory) Attempt(dedupeKey, sessionID string, intended ...Forward) (Attempt, error) {
	pair := Key{DedupeKey: dedupeKey, SessionID: sessionID}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if attempt, held := m.heldLocked(pair, now); held {
		return attempt, nil
	}
	m.sweepLocked(now)
	var inDoubt []Forward
	if earlier, ok := m.records[pair]; ok && !earlier.delivered {
		inDoubt = earlier.intended
	}
	m.attempts++
	m.records[pair] = memoryRecord{attempt: m.attempts, at: now, intended: withIntended(inDoubt, intended...)}
	return Attempt{Verdict: Proceed, InDoubt: inDoubt, pair: pair, revision: m.attempts}, nil
}

func (m *Memory) held(pair Key) (Attempt, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.sweepLocked(now)
	return m.heldLocked(pair, now)
}

func (m *Memory) heldLocked(pair Key, now time.Time) (Attempt, bool) {
	record, ok := m.records[pair]
	if !ok || !m.live(record, now) {
		return Attempt{}, false
	}
	if record.delivered {
		return Attempt{Verdict: Delivered, Forwards: record.forwards, pair: pair}, true
	}
	return Attempt{Verdict: InFlight, Holding: slices.Clone(record.intended), pair: pair}, true
}

// Record marks the attempt's pair delivered with forwards, keeping the forwards of a delivered
// record already there, as KV's Record does.
func (m *Memory) Record(attempt Attempt, forwards ...Forward) error {
	if attempt.Verdict != Proceed {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	record := memoryRecord{delivered: true, at: m.now()}
	if earlier := m.records[attempt.pair]; earlier.delivered {
		record.forwards = earlier.forwards
	}
	record.forwards = withForward(record.forwards, forwards...)
	m.records[attempt.pair] = record
	return nil
}

func (m *Memory) RecordForward(dedupeKey, sessionID string, forward Forward) error {
	pair := Key{DedupeKey: dedupeKey, SessionID: sessionID}
	m.mu.Lock()
	defer m.mu.Unlock()
	if record, ok := m.records[pair]; ok && record.delivered {
		record.forwards, record.at = withForward(record.forwards, forward), m.now()
		m.records[pair] = record
	}
	return nil
}

func withForward(forwards []Forward, added ...Forward) []Forward {
	forwards = slices.Clone(forwards)
	for _, forward := range added {
		forwards = slices.DeleteFunc(forwards, func(earlier Forward) bool { return earlier.Digest == forward.Digest })
		forwards = append(forwards, forward)
	}
	return forwards[max(0, len(forwards)-forwardsKept):]
}

// Clear drops the attempt's pair, or leaves it to the next Attempt at once when the attempt took forwards over in doubt, unless
// it has since been recorded delivered or another attempt has taken the pair over (the record holds another attempt number),
// which a take-over past the takeover age leaves, as KV's Clear is fenced by the revision its attempt wrote.
func (m *Memory) Clear(attempt Attempt) error {
	if attempt.Verdict != Proceed {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	record, ok := m.records[attempt.pair]
	switch {
	case !ok || record.delivered || record.attempt != attempt.revision:
	case len(attempt.InDoubt) > 0:
		record.at, record.kept = m.now().Add(-m.takeoverAfter), false
		m.records[attempt.pair] = record
	default:
		delete(m.records, attempt.pair)
	}
	return nil
}

// Keep holds the attempt's pair until the attempt is AttemptedAge old, unless it has since been
// recorded delivered or dropped, or another attempt has taken the pair over (the record holds
// another attempt number), as KV's Keep is fenced by the revision its attempt wrote.
func (m *Memory) Keep(attempt Attempt) {
	if attempt.Verdict != Proceed {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if record, ok := m.records[attempt.pair]; ok && !record.delivered && record.attempt == attempt.revision {
		record.kept = true
		m.records[attempt.pair] = record
	}
}

func (m *Memory) live(record memoryRecord, now time.Time) bool {
	age := now.Sub(record.at)
	if record.delivered {
		return deliveredStops(age)
	}
	return attemptHolds(age, record.kept, m.takeoverAfter)
}

func (m *Memory) sweepLocked(now time.Time) {
	if now.Sub(m.lastSweep) < sweepEvery {
		return
	}
	m.lastSweep = now
	attemptLimit := max(AttemptedAge, m.takeoverAfter)
	for pair, record := range m.records {
		if record.delivered && !m.live(record, now) || !record.delivered && now.Sub(record.at) >= attemptLimit {
			delete(m.records, pair)
		}
	}
}
