package dedupe

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// RefusalKey names one stored message relayed to one session: the stream it was stored on, its
// sequence there, and the session.
type RefusalKey struct {
	StreamID  string
	Seq       uint64
	SessionID string
}

// RefusalRecord is what every pod of a machine knows of one session's refusals of one stored
// message, so the pod that relays the session after a hand-over ends the message with the history
// the pod before it heard: the classes of the refusals, in the order the writer keeps them in
// (cmd/listener's relayRefusalClasses); the wall-clock milliseconds of the first and the last
// refusal, 0 for none; and whether a pod has emitted the message's end (cmd/listener's
// refused_message_end event), which a write conditioned on the record it read flips once.
type RefusalRecord struct {
	Classes        []string `json:"classes"`
	FirstRefusalAt int64    `json:"first_refusal_at_ms"`
	LastRefusalAt  int64    `json:"last_refusal_at_ms"`
	Emitted        bool     `json:"emitted"`
}

// RefusalChange answers the record to write in place of current, which found says the key holds,
// and whether to write it. A ledger may call it more than once for one Change, each time with the
// record as it reads it then.
type RefusalChange func(current RefusalRecord, found bool) (next RefusalRecord, write bool)

// Refusals is the refusal ledger: the RefusalRecord of each refused stored message, by RefusalKey.
// KVRefusals is the one every pod of a machine shares, MemoryRefusals the one of a listener with
// no listener state bucket, and JoiningRefusals moves from the one to the other, as Ledger's
// implementations do.
type Refusals interface {
	// Change reads key's record, hands it to change, and, when change answers a write, writes
	// what it answers conditioned on the record it read: a create where the key held none, else
	// an update at the revision read. When another writer changed the record between the read
	// and the write, it reads the record again and asks change again. It answers the record
	// change answered last and whether that record was written.
	Change(key RefusalKey, change RefusalChange) (RefusalRecord, bool, error)
}

// RefusalBucket is what KVRefusals reads and writes of the listener state bucket: bus.KeyValue's
// Get, Create and Update.
type RefusalBucket interface {
	Get(key string) (nats.KeyValueEntry, error)
	Create(key string, value []byte) (uint64, error)
	Update(key string, value []byte, last uint64) (uint64, error)
}

// kvRefusalRaces bounds the reads one Change makes when other writers change the record between
// its read and its write: each refusal of the message the relay hears writes it, and so does each
// end of it on any pod.
const kvRefusalRaces = 8

// KVRefusals is the refusal ledger every pod of one machine shares, keys of the refusals bucket
// (bus.RefusalsBucket) under the machine's own prefix (bus.RefusalPrefix), so a grant scopes a
// machine's records to the machine, and the bucket drops each one nobody wrote for its age, the
// stream's duplicate window.
type KVRefusals struct {
	bucket RefusalBucket
	prefix string
}

// NewKVRefusals makes the refusal ledger of durable's machine (bus.ListenerDurable) over bucket,
// the refusals bucket.
func NewKVRefusals(bucket RefusalBucket, durable string) *KVRefusals {
	return &KVRefusals{bucket: bucket, prefix: bus.RefusalPrefix(durable)}
}

// Key is key's record's key, `refusal.<durable>.<first 32 hex of sha256(stream id, NUL,
// sequence)>.<session token>` (bus.RefusalPrefix, SessionToken).
func (l *KVRefusals) Key(key RefusalKey) string {
	return l.prefix + digest(key.StreamID+"\x00"+strconv.FormatUint(key.Seq, 10)) + "." + SessionToken(key.SessionID)
}

// Change is Refusals.Change over the bucket: a write is a Create where the read found no record,
// and an Update at the read's revision where it found one, and either that another writer beat is
// read again, at most kvRefusalRaces times. A record that does not decode is an error.
func (l *KVRefusals) Change(key RefusalKey, change RefusalChange) (RefusalRecord, bool, error) {
	name := l.Key(key)
	for range kvRefusalRaces {
		var current RefusalRecord
		var revision uint64
		entry, err := l.bucket.Get(name)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
		case err != nil:
			return RefusalRecord{}, false, fmt.Errorf("read refusal record %s: %w", name, err)
		default:
			if err := json.Unmarshal(entry.Value(), &current); err != nil {
				return RefusalRecord{}, false, fmt.Errorf("decode refusal record %s: %w", name, err)
			}
			revision = entry.Revision()
		}
		next, write := change(current, revision != 0)
		if !write {
			return next, false, nil
		}
		value, _ := json.Marshal(next)
		if revision == 0 {
			_, err = l.bucket.Create(name, value)
		} else {
			_, err = l.bucket.Update(name, value, revision)
		}
		if err == nil {
			return next, true, nil
		}
		if !bus.IsCASConflict(err) {
			return RefusalRecord{}, false, fmt.Errorf("write refusal record %s: %w", name, err)
		}
	}
	return RefusalRecord{}, false, fmt.Errorf("refusal record %s: changed by another writer at each of %d reads", name, kvRefusalRaces)
}

// MemoryRefusals is the refusal ledger of one listener process that shares none. It keeps a record
// for age after its last write, as the refusals bucket keeps a key, on the clock now, and a write
// drops every record past that age at most once per age, so it holds no more than the records of
// the last two ages.
type MemoryRefusals struct {
	age time.Duration
	now func() time.Time

	mu        sync.Mutex
	records   map[RefusalKey]memoryRefusal
	lastSweep time.Time
}

// memoryRefusal is one record of MemoryRefusals and when it was last written.
type memoryRefusal struct {
	record  RefusalRecord
	written time.Time
}

// NewMemoryRefusals makes an in-process refusal ledger that keeps a record for age after its last
// write, on the clock now (time.Now in production).
func NewMemoryRefusals(age time.Duration, now func() time.Time) *MemoryRefusals {
	return &MemoryRefusals{age: age, now: now, records: map[RefusalKey]memoryRefusal{}}
}

// Change is Refusals.Change under one lock, so no other write comes between its read and its
// write. It never fails.
func (l *MemoryRefusals) Change(key RefusalKey, change RefusalChange) (RefusalRecord, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	held, found := l.records[key]
	if found && now.Sub(held.written) >= l.age {
		held, found = memoryRefusal{}, false
	}
	next, write := change(held.record, found)
	if !write {
		return next, false, nil
	}
	if now.Sub(l.lastSweep) >= l.age {
		for other, record := range l.records {
			if now.Sub(record.written) >= l.age {
				delete(l.records, other)
			}
		}
		l.lastSweep = now
	}
	l.records[key] = memoryRefusal{record: next, written: now}
	return next, true, nil
}

// JoiningRefusals is the refusal ledger of a listener that started without the listener state
// bucket and joins its machine's lease once a grant lets it open the bucket, as Joining is its
// delivery ledger: a MemoryRefusals until Join hands it the ledger it uses under the lease, and that
// one from then on. The memory's records are not copied at the join: a message refused before it
// and ending after it ends with the relay's own record of its refusals.
type JoiningRefusals struct {
	memory *MemoryRefusals
	joined atomic.Pointer[Refusals]
}

// NewJoiningRefusals makes the refusal ledger of a listener that starts without the listener state
// bucket, its memory keeping a record for age on the wall clock.
func NewJoiningRefusals(age time.Duration) *JoiningRefusals {
	return &JoiningRefusals{memory: NewMemoryRefusals(age, time.Now)}
}

// Join hands the ledger joined, the one the listener uses under the lease it joined (the machine's
// KVRefusals, or its own where its grant refuses the refusals bucket): every Change from here on is
// joined's. It is called once.
func (j *JoiningRefusals) Join(joined Refusals) {
	j.joined.Store(&joined)
}

// Joined is the ledger Join handed, nil before the join.
func (j *JoiningRefusals) Joined() Refusals {
	if joined := j.joined.Load(); joined != nil {
		return *joined
	}
	return nil
}

// Change is the memory's before the join and the joined ledger's after it.
func (j *JoiningRefusals) Change(key RefusalKey, change RefusalChange) (RefusalRecord, bool, error) {
	if joined := j.Joined(); joined != nil {
		return joined.Change(key, change)
	}
	return j.memory.Change(key, change)
}
