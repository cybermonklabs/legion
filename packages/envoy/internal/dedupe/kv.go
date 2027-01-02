package dedupe

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

const (
	stateAttempted = "attempted"
	stateDelivered = "delivered"
	stateCleared   = "cleared"
)

type kvRecord struct {
	State    string      `json:"state"`
	Boot     string      `json:"boot"`
	Forwards []kvForward `json:"forwards,omitempty"`
	Intended []kvForward `json:"intended,omitempty"`
}

type kvForward struct {
	Digest   []byte `json:"digest"`
	Holder   string `json:"holder"`
	Sequence uint64 `json:"sequence"`
	MsgID    string `json:"msg_id,omitempty"`
}

func (r kvRecord) forwards() []Forward {
	return readForwards(r.Forwards)
}

func (r kvRecord) intended() []Forward {
	if len(r.Intended) == 0 {
		return nil
	}
	return readForwards(r.Intended)
}

func readForwards(stored []kvForward) []Forward {
	forwards := make([]Forward, 0, len(stored))
	for _, forward := range stored {
		forwards = append(forwards, Forward{Digest: string(forward.Digest), Holder: forward.Holder, Sequence: forward.Sequence, MsgID: forward.MsgID})
	}
	return forwards
}

func kvForwards(forwards []Forward) []kvForward {
	stored := make([]kvForward, 0, len(forwards))
	for _, forward := range forwards {
		stored = append(stored, kvForward{Digest: []byte(forward.Digest), Holder: forward.Holder, Sequence: forward.Sequence, MsgID: forward.MsgID})
	}
	return stored
}

const kvAttemptRaces = 4

// KVConfig configures a KV ledger.
type KVConfig struct {
	Durable       string
	Boot          string
	TakeoverAfter time.Duration
	GoneBoot      func(boot string) (gone bool, settling time.Duration)
	Now           func() time.Time
}

// KV is the delivery ledger every pod of one machine shares, the `delivery.` keys of the listener
// state bucket: one record per (dedupe key, session) pair, under
// `delivery.<durable>.<first 32 hex of sha256(dedupe key)>.<session token>` (bus.ListenerLedgerPrefix,
// bus.SessionKeyToken).
type KV struct {
	bucket func() bus.KeyValue
	prefix string
	cfg    KVConfig

	mu        sync.Mutex
	writing   map[Key]chan struct{}
	held      map[Key]heldAttempt
	lastSweep time.Time
}

type heldAttempt struct {
	revision uint64
	at       time.Time
	kept     bool
}

// NewKV makes the ledger cfg describes over the listener state bucket, whose handle bucket answers
// at each call: a ledger over a delivery lease follows the handle a reopen of the bucket replaces
// (cmd/listener's lease.bucket), so it writes on the connection the lease dialled again once
// nats.go closed the old one for good.
func NewKV(bucket func() bus.KeyValue, cfg KVConfig) *KV {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &KV{
		bucket:  bucket,
		prefix:  bus.ListenerLedgerPrefix(cfg.Durable),
		cfg:     cfg,
		writing: make(map[Key]chan struct{}),
		held:    make(map[Key]heldAttempt),
	}
}

func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}

// Key returns the ledger key of (dedupeKey, sessionID).
func (l *KV) Key(dedupeKey, sessionID string) string {
	return l.prefix + digest(dedupeKey) + "." + bus.SessionKeyToken(sessionID)
}

func (l *KV) value(state string, intended ...Forward) []byte {
	value, _ := json.Marshal(kvRecord{State: state, Boot: l.cfg.Boot, Intended: kvForwards(intended)})
	return value
}

// Attempt writes an attempted record for the pair with Create. When the key holds a record it
// reads it: delivered within DeliveredAge is Delivered; attempted by this boot is InFlight while
// this process holds the attempt that wrote it (unsettled and younger than TakeoverAfter, or
// kept and younger than AttemptedAge, aged on this process's clock from when it made the
// attempt), and taken over otherwise; attempted by a boot GoneBoot reports gone is taken over at
// once when that boot can settle nothing more, and Deferred for as long as GoneBoot says it is
// still settling; attempted by another boot (or a record this build cannot read) younger than
// TakeoverAfter is Deferred until it reaches that age; anything older, or cleared, is taken over
// with Update at its revision, which is Proceed. An attempted record names the forwards intended
// for the pair, and a take-over answers those of the record it took over as InDoubt. A delivered
// record, another boot's attempt and a record this build cannot read are aged from the server's
// timestamp of the record's last write (the entry's Created), on this process's clock; a cleared
// record is taken over at any age. Two Attempts of this process for one pair run one after the
// other.
func (l *KV) Attempt(dedupeKey, sessionID string, intended ...Forward) (Attempt, error) {
	pair := Key{DedupeKey: dedupeKey, SessionID: sessionID}
	writing := l.claim(pair)
	attempt, err := l.attempt(pair, l.Key(dedupeKey, sessionID), intended)
	l.release(pair, attempt, writing)
	return attempt, err
}

func (l *KV) attempt(pair Key, key string, intended []Forward) (Attempt, error) {
	for range kvAttemptRaces {
		revision, err := l.bucket().Create(key, l.value(stateAttempted, intended...))
		if err == nil {
			return Attempt{Verdict: Proceed, pair: pair, key: key, revision: revision, intended: intended}, nil
		}
		if !bus.IsCASConflict(err) {
			return Attempt{}, fmt.Errorf("create delivery record %s: %w", key, err)
		}
		entry, err := l.bucket().Get(key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return Attempt{}, fmt.Errorf("read delivery record %s: %w", key, err)
		}
		verdict, retryIn, forwards, inDoubt, holds := l.judge(pair, entry)
		if holds {
			return Attempt{Verdict: verdict, RetryIn: retryIn, Forwards: forwards, pair: pair, key: key}, nil
		}
		named := withIntended(inDoubt, intended...)
		revision, err = l.bucket().Update(key, l.value(stateAttempted, named...), entry.Revision())
		if err == nil {
			return Attempt{Verdict: Proceed, InDoubt: inDoubt, pair: pair, key: key, revision: revision, intended: named}, nil
		}
		if !bus.IsCASConflict(err) {
			return Attempt{}, fmt.Errorf("take over delivery record %s: %w", key, err)
		}
	}
	return Attempt{}, fmt.Errorf("delivery record %s: changed by another writer at each of %d tries", key, kvAttemptRaces)
}

func (l *KV) judge(pair Key, entry nats.KeyValueEntry) (verdict Verdict, retryIn time.Duration, forwards, inDoubt []Forward, holds bool) {
	age := l.age(entry)
	var record kvRecord
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		record = kvRecord{}
	}
	switch {
	case record.State == stateDelivered:
		return Delivered, 0, record.forwards(), nil, deliveredStops(age)
	case record.State == stateCleared:
		return Deferred, 0, nil, record.intended(), false
	case record.State == stateAttempted && record.Boot == l.cfg.Boot:
		return InFlight, 0, nil, record.intended(), l.holds(pair, entry.Revision())
	}
	if record.State == stateAttempted && record.Boot != "" && l.cfg.GoneBoot != nil {
		if gone, settling := l.cfg.GoneBoot(record.Boot); gone {
			return Deferred, settling, nil, record.intended(), settling > 0
		}
	}
	return Deferred, l.cfg.TakeoverAfter - age, nil, record.intended(), age < l.cfg.TakeoverAfter
}

func (l *KV) age(entry nats.KeyValueEntry) time.Duration {
	return l.cfg.Now().Sub(entry.Created())
}

func (l *KV) claim(pair Key) chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	for {
		l.sweepLocked(l.cfg.Now())
		writing, locked := l.writing[pair]
		if !locked {
			writing = make(chan struct{})
			l.writing[pair] = writing
			return writing
		}
		l.mu.Unlock()
		<-writing
		l.mu.Lock()
	}
}

func (l *KV) release(pair Key, attempt Attempt, writing chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if attempt.Verdict == Proceed {
		l.held[pair] = heldAttempt{revision: attempt.revision, at: l.cfg.Now()}
	}
	delete(l.writing, pair)
	close(writing)
}

func (l *KV) holds(pair Key, revision uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	held := l.held[pair]
	return held.revision == revision && attemptHolds(l.cfg.Now().Sub(held.at), held.kept, l.cfg.TakeoverAfter)
}

func (l *KV) forget(attempt Attempt) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if held, ok := l.held[attempt.pair]; ok && held.revision == attempt.revision {
		delete(l.held, attempt.pair)
	}
}

func (l *KV) sweepLocked(now time.Time) {
	if now.Sub(l.lastSweep) < sweepEvery {
		return
	}
	l.lastSweep = now
	limit := max(AttemptedAge, l.cfg.TakeoverAfter)
	for pair, held := range l.held {
		if _, writing := l.writing[pair]; !writing && now.Sub(held.at) >= limit {
			delete(l.held, pair)
		}
	}
}

// Record writes the pair's delivered record with forwards in one write, at attempt's revision or,
// when another writer has written the key since, at that writer's revision, keeping the forwards of
// a delivered record it finds there, so a late Record drops no forward another pod recorded. A
// record the bucket does not take keeps the attempt (Keep): the pair was delivered, and a repeat
// within AttemptedAge is not delivered again.
func (l *KV) Record(attempt Attempt, forwards ...Forward) error {
	if attempt.Verdict != Proceed {
		return nil
	}
	if err := l.recordDelivered(attempt, forwards); err != nil {
		l.Keep(attempt)
		return fmt.Errorf("record delivery %s: %w", attempt.key, err)
	}
	l.forget(attempt)
	return nil
}

func (l *KV) recordDelivered(attempt Attempt, forwards []Forward) error {
	revision, earlier := attempt.revision, []Forward(nil)
	for range kvAttemptRaces {
		value, err := json.Marshal(kvRecord{State: stateDelivered, Boot: l.cfg.Boot, Forwards: kvForwards(withForward(earlier, forwards...))})
		if err != nil {
			return err
		}
		if revision == 0 {
			_, err = l.bucket().Create(attempt.key, value)
		} else {
			_, err = l.bucket().Update(attempt.key, value, revision)
		}
		if !bus.IsCASConflict(err) {
			return err
		}
		entry, err := l.bucket().Get(attempt.key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			revision, earlier = 0, nil
			continue
		}
		if err != nil {
			return err
		}
		var record kvRecord
		revision, earlier = entry.Revision(), nil
		if json.Unmarshal(entry.Value(), &record) == nil && record.State == stateDelivered {
			earlier = record.forwards()
		}
	}
	return fmt.Errorf("changed by another writer at each of %d tries", kvAttemptRaces)
}

func (l *KV) RecordForward(dedupeKey, sessionID string, forward Forward) error {
	key := l.Key(dedupeKey, sessionID)
	for range kvAttemptRaces {
		entry, err := l.bucket().Get(key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read delivery record %s: %w", key, err)
		}
		var record kvRecord
		if json.Unmarshal(entry.Value(), &record) != nil || record.State != stateDelivered {
			return nil
		}
		record.Forwards = kvForwards(withForward(record.forwards(), forward))
		value, err := json.Marshal(record)
		if err != nil {
			return fmt.Errorf("encode delivery record %s: %w", key, err)
		}
		if _, err = l.bucket().Update(key, value, entry.Revision()); err == nil {
			return nil
		}
		if !bus.IsCASConflict(err) {
			return fmt.Errorf("record a forward in delivery record %s: %w", key, err)
		}
	}
	return fmt.Errorf("delivery record %s: changed by another writer at each of %d tries", key, kvAttemptRaces)
}

// Clear gives the attempt up in this process and deletes the pair's record at the revision attempt wrote, or marks it cleared with its forwards
// when it took forwards over in doubt, so any boot's next Attempt takes them over at once; a record another process has written since (a
// take-over, a delivery) stays, and one the bucket refuses to change is one this process's next Attempt for the pair takes over.
func (l *KV) Clear(attempt Attempt) error {
	if attempt.Verdict != Proceed {
		return nil
	}
	l.forget(attempt)
	var err error
	if len(attempt.InDoubt) > 0 {
		_, err = l.bucket().Update(attempt.key, l.value(stateCleared, attempt.intended...), attempt.revision)
	} else {
		err = l.bucket().Delete(attempt.key, nats.LastRevision(attempt.revision))
	}
	if err == nil || bus.IsCASConflict(err) {
		return nil
	}
	return fmt.Errorf("clear delivery attempt %s: %w", attempt.key, err)
}

// Keep holds attempt in this process until it is AttemptedAge old: its record stands, and Attempt
// answers InFlight for the pair until then.
func (l *KV) Keep(attempt Attempt) {
	if attempt.Verdict != Proceed {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if held, ok := l.held[attempt.pair]; ok && held.revision == attempt.revision {
		held.kept = true
		l.held[attempt.pair] = held
	}
}

func (l *KV) Answered(dedupeKey, sessionID string) error {
	key := l.Key(dedupeKey, sessionID)
	for range kvAttemptRaces {
		_, err := l.bucket().Create(key, l.value(stateDelivered))
		if err == nil {
			return nil
		}
		if !bus.IsCASConflict(err) {
			return fmt.Errorf("record answer %s: %w", key, err)
		}
		entry, err := l.bucket().Get(key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read delivery record %s: %w", key, err)
		}
		var held kvRecord
		if json.Unmarshal(entry.Value(), &held) != nil {
			held = kvRecord{}
		}
		value, err := json.Marshal(kvRecord{State: stateDelivered, Boot: l.cfg.Boot, Forwards: held.Forwards})
		if err != nil {
			return fmt.Errorf("encode delivery record %s: %w", key, err)
		}
		if _, err = l.bucket().Update(key, value, entry.Revision()); err == nil {
			return nil
		}
		if !bus.IsCASConflict(err) {
			return fmt.Errorf("record answer %s: %w", key, err)
		}
	}
	return fmt.Errorf("delivery record %s: changed by another writer at each of %d tries", key, kvAttemptRaces)
}

func (l *KV) WasAnswered(dedupeKey, sessionID string) (bool, error) {
	key := l.Key(dedupeKey, sessionID)
	entry, err := l.bucket().Get(key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read answer %s: %w", key, err)
	}
	var record kvRecord
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		return false, fmt.Errorf("decode answer %s: %w", key, err)
	}
	return record.State == stateDelivered && deliveredStops(l.age(entry)), nil
}
