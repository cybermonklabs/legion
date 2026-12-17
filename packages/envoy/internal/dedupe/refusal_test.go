package dedupe

import (
	"encoding/json"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// testRefusalKey is a stored message relayed to a session whose id is no key token as it stands.
var testRefusalKey = RefusalKey{StreamID: "stream-a", Seq: 7, SessionID: "ses.dotted"}

// addClass is a change that adds class to the record and writes it, recording each record it was
// handed in seen.
func addClass(class string, seen *[]RefusalRecord) RefusalChange {
	return func(current RefusalRecord, found bool) (RefusalRecord, bool) {
		*seen = append(*seen, current)
		if !slices.Contains(current.Classes, class) {
			current.Classes = append(current.Classes, class)
		}
		return current, true
	}
}

// Each ledger creates a key's record at its first write, hands that record to the next change,
// and writes nothing for a change that answers no write.
func TestRefusals_AChangeReadsTheRecordTheLastWriteLeft(t *testing.T) {
	ledgers := map[string]func(t *testing.T) Refusals{
		"kv":     func(t *testing.T) Refusals { return NewKVRefusals(openTestRefusalsBucket(t), testDurable) },
		"memory": func(*testing.T) Refusals { return NewMemoryRefusals(time.Minute, time.Now) },
	}
	for name, open := range ledgers {
		t.Run(name, func(t *testing.T) {
			ledger := open(t)
			var seen []RefusalRecord
			record, written, err := ledger.Change(testRefusalKey, addClass("busy", &seen))
			if err != nil || !written || !slices.Equal(record.Classes, []string{"busy"}) {
				t.Fatalf("the first change answered %+v, %v, %v, want busy written", record, written, err)
			}
			if _, _, err := ledger.Change(testRefusalKey, addClass("switch", &seen)); err != nil {
				t.Fatalf("the second change: %v", err)
			}
			record, written, err = ledger.Change(testRefusalKey, func(current RefusalRecord, found bool) (RefusalRecord, bool) {
				if !found {
					t.Error("the third change found no record")
				}
				return current, false
			})
			if err != nil || written || !slices.Equal(record.Classes, []string{"busy", "switch"}) {
				t.Fatalf("a change that writes nothing answered %+v, %v, %v, want busy+switch and no write", record, written, err)
			}
			if len(seen) != 2 || len(seen[0].Classes) != 0 || !slices.Equal(seen[1].Classes, []string{"busy"}) {
				t.Fatalf("the changes were handed %+v, want no record and then busy", seen)
			}
		})
	}
}

// A KV record is a key of the refusals bucket, `refusal.<durable>.<first 32 hex of sha256(stream id,
// NUL, sequence)>.<session token>` (bus.RefusalPrefix), so a grant scopes a machine's records to the
// machine, and its value is the record's JSON.
func TestKVRefusals_ARecordIsAKeyOfTheMachinesRefusals(t *testing.T) {
	kv := openTestRefusalsBucket(t)
	ledger := NewKVRefusals(kv, testDurable)
	key := ledger.Key(testRefusalKey)
	want := regexp.MustCompile(`^` + regexp.QuoteMeta(bus.RefusalPrefix(testDurable)) + `[0-9a-f]{32}\.=[0-9a-f]{32}$`)
	if !want.MatchString(key) || key != ledger.Key(testRefusalKey) || key == ledger.Key(RefusalKey{StreamID: "stream-a", Seq: 8, SessionID: "ses.dotted"}) {
		t.Fatalf("the key is %q, want one of the machine's ledger keys, %s, the same for one message and another for the next", key, want)
	}
	if _, _, err := ledger.Change(testRefusalKey, func(RefusalRecord, bool) (RefusalRecord, bool) {
		return RefusalRecord{Classes: []string{"busy"}, FirstRefusalAt: 1, LastRefusalAt: 2, Emitted: true}, true
	}); err != nil {
		t.Fatalf("write: %v", err)
	}
	entry, err := kv.Get(key)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	var stored map[string]any
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		t.Fatalf("decode %s: %v", entry.Value(), err)
	}
	if stored["first_refusal_at_ms"] != float64(1) || stored["last_refusal_at_ms"] != float64(2) || stored["emitted"] != true {
		t.Fatalf("the record is %s, want first_refusal_at_ms 1, last_refusal_at_ms 2 and emitted true", entry.Value())
	}
}

// racingBucket is the listener state bucket whose first two reads each wait until both have been
// made, so two changes of one key both read it before either writes.
type racingBucket struct {
	bus.KeyValue
	mu    sync.Mutex
	reads int
	both  chan struct{}
}

func (b *racingBucket) Get(key string) (nats.KeyValueEntry, error) {
	entry, err := b.KeyValue.Get(key)
	b.mu.Lock()
	b.reads++
	reads := b.reads
	if reads == 2 {
		close(b.both)
	}
	b.mu.Unlock()
	if reads <= 2 {
		<-b.both
	}
	return entry, err
}

// Two changes of one key that both read it before either writes each land: the one whose write
// finds the record changed reads it again and makes its change on the other's, so the record holds
// both, and a change that flips a flag flips it once.
func TestKVRefusals_AWriteThatLosesARaceReadsTheRecordAgain(t *testing.T) {
	kv := openTestRefusalsBucket(t)
	key := RefusalKey{StreamID: "stream-a", Seq: 9, SessionID: "ses_race"}
	if _, _, err := NewKVRefusals(kv, testDurable).Change(key, func(RefusalRecord, bool) (RefusalRecord, bool) {
		return RefusalRecord{Classes: []string{"busy"}}, true
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	ledger := NewKVRefusals(&racingBucket{KeyValue: kv, both: make(chan struct{})}, testDurable)
	flips := make(chan bool, 2)
	var wg sync.WaitGroup
	for _, class := range []string{"switch", "shutdown"} {
		wg.Go(func() {
			_, written, err := ledger.Change(key, func(current RefusalRecord, _ bool) (RefusalRecord, bool) {
				if current.Emitted {
					return current, false
				}
				current.Classes = append(current.Classes, class)
				current.Emitted = true
				return current, true
			})
			if err != nil {
				t.Errorf("the change adding %s: %v", class, err)
			}
			flips <- written
		})
	}
	wg.Wait()
	close(flips)
	written := 0
	for flipped := range flips {
		if flipped {
			written++
		}
	}
	record, _, err := ledger.Change(key, func(current RefusalRecord, _ bool) (RefusalRecord, bool) { return current, false })
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if written != 1 || len(record.Classes) != 2 || !record.Emitted {
		t.Fatalf("%d of the two racing changes wrote, leaving %+v, want one flip over busy and one class", written, record)
	}
}

// A record no write has changed for the memory's age is gone, as the listener state bucket drops a
// key nobody wrote for its age.
func TestMemoryRefusals_ARecordLastsItsAgeFromItsLastWrite(t *testing.T) {
	now := time.Unix(1000, 0)
	ledger := NewMemoryRefusals(time.Minute, func() time.Time { return now })
	var seen []RefusalRecord
	if _, _, err := ledger.Change(testRefusalKey, addClass("busy", &seen)); err != nil {
		t.Fatalf("write: %v", err)
	}
	now = now.Add(59 * time.Second)
	if _, _, err := ledger.Change(testRefusalKey, addClass("switch", &seen)); err != nil {
		t.Fatalf("write: %v", err)
	}
	now = now.Add(59 * time.Second)
	found := false
	if _, _, err := ledger.Change(testRefusalKey, func(_ RefusalRecord, held bool) (RefusalRecord, bool) {
		found = held
		return RefusalRecord{}, false
	}); err != nil || !found {
		t.Fatalf("a record written 59 s ago is found %v (%v), want found", found, err)
	}
	now = now.Add(time.Second)
	if _, _, err := ledger.Change(testRefusalKey, func(_ RefusalRecord, held bool) (RefusalRecord, bool) {
		found = held
		return RefusalRecord{}, false
	}); err != nil || found {
		t.Fatalf("a record written a minute ago is found %v (%v), want gone", found, err)
	}
}

// A joining ledger keeps its records in memory until it joins the machine's KV ledger, and makes
// every change there from then on.
func TestJoiningRefusals_AJoinMovesEveryChangeToTheKVLedger(t *testing.T) {
	kv := openTestRefusalsBucket(t)
	shared := NewKVRefusals(kv, testDurable)
	joining := NewJoiningRefusals(time.Minute)
	if joining.Joined() != nil {
		t.Fatal("a joining ledger names a joined ledger before its join")
	}
	key := RefusalKey{StreamID: "stream-a", Seq: 10, SessionID: "ses_join"}
	var seen []RefusalRecord
	if _, _, err := joining.Change(key, addClass("busy", &seen)); err != nil {
		t.Fatalf("write before the join: %v", err)
	}
	if _, err := kv.Get(shared.Key(key)); err == nil {
		t.Fatal("a change before the join wrote the KV ledger")
	}
	joining.Join(shared)
	if joining.Joined() != shared {
		t.Fatalf("the joining ledger names %v as joined, want the KV ledger it joined", joining.Joined())
	}
	if _, _, err := joining.Change(key, addClass("switch", &seen)); err != nil {
		t.Fatalf("write after the join: %v", err)
	}
	record, _, err := shared.Change(key, func(current RefusalRecord, _ bool) (RefusalRecord, bool) { return current, false })
	if err != nil || !slices.Equal(record.Classes, []string{"switch"}) {
		t.Fatalf("the KV ledger holds %+v (%v) after the join, want the change made after it alone", record, err)
	}
}

// openTestRefusalsBucket opens the refusals bucket on the test's NATS as the listener does, keeping
// a record for the stream's duplicate window.
func openTestRefusalsBucket(t *testing.T) bus.KeyValue {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{
		Bucket:  bus.RefusalsBucket,
		History: 1,
		TTL:     72 * time.Hour,
		Storage: nats.FileStorage,
	})
	if err != nil {
		t.Fatalf("open the refusals bucket: %v", err)
	}
	return kv
}
