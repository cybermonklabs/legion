package dedupe

import (
	"sync"
	"time"
)

// sweepEvery is how often a ledger sweeps out records past their age (Memory.sweepLocked,
// KV.sweepLocked).
const sweepEvery = time.Minute

type memoryRecord struct {
	delivered bool
	// kept marks an attempt Keep settled: it holds for AttemptedAge, an unsettled one for the
	// takeover age.
	kept bool
	// attempt is the number Memory gave the attempt this record is of (Memory.attempts), which
	// that attempt's Clear and Keep act only while the record still holds; zero for a delivered
	// record, which no settle touches.
	attempt uint64
	at      time.Time
}

// Memory is the delivery ledger of a listener that cannot open the listener state bucket (its
// NATS user lacks the grant) and so delivers as the machine's one process: it keeps the records
// in process, and a restart forgets them. No other process writes to it, so it never defers.
type Memory struct {
	mu      sync.Mutex
	records map[Key]memoryRecord
	// attempts counts the attempts Attempt has recorded: each takes the next number, which its
	// record and its Attempt (revision) carry, so a Clear or Keep of an attempt another attempt
	// has since taken over finds another number on the record and leaves it, as KV's settles are
	// fenced by the revision their attempt wrote.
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
// nothing has settled within the takeover age or that Keep kept within AttemptedAge; otherwise it
// records the attempt and is Proceed.
func (m *Memory) Attempt(dedupeKey, sessionID string) (Attempt, error) {
	pair := Key{DedupeKey: dedupeKey, SessionID: sessionID}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if attempt, held := m.heldLocked(pair, now); held {
		return attempt, nil
	}
	m.sweepLocked(now)
	m.attempts++
	m.records[pair] = memoryRecord{attempt: m.attempts, at: now}
	return Attempt{Verdict: Proceed, pair: pair, revision: m.attempts}, nil
}

// held answers the pair from the record Memory holds of it, without writing one: Delivered or
// InFlight as Attempt would answer, and false when no record of the pair still stops a delivery
// (live). Joining asks it before the KV ledger once it has joined, and from then on makes no
// Attempt here, so held sweeps as Attempt does (sweepLocked): the records made before the join
// go once past their age rather than stay for the life of the process.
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
		return Attempt{Verdict: Delivered, pair: pair}, true
	}
	return Attempt{Verdict: InFlight, pair: pair}, true
}

// Record marks the attempt's pair delivered.
func (m *Memory) Record(attempt Attempt) error {
	if attempt.Verdict != Proceed {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records[attempt.pair] = memoryRecord{delivered: true, at: m.now()}
	return nil
}

// Clear drops the attempt's pair unless it has since been recorded delivered or another attempt
// has taken the pair over (the record holds another attempt number), which a take-over past the
// takeover age leaves, as KV's Clear is fenced by the revision its attempt wrote.
func (m *Memory) Clear(attempt Attempt) error {
	if attempt.Verdict != Proceed {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if record, ok := m.records[attempt.pair]; ok && !record.delivered && record.attempt == attempt.revision {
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

// live reports whether record still stops a delivery of its pair, by the ledgers' shared rules: a
// delivered record by deliveredStops, an attempt by attemptHolds.
func (m *Memory) live(record memoryRecord, now time.Time) bool {
	age := now.Sub(record.at)
	if record.delivered {
		return deliveredStops(age)
	}
	return attemptHolds(age, record.kept, m.takeoverAfter)
}

// sweepLocked drops every record past the longest age it can hold for, at most once per
// sweepEvery: an attempt Keep may still keep is kept until AttemptedAge. The cutoff is exclusive,
// as the hold rules are and as KV's sweep is: a record exactly that old is dropped.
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
