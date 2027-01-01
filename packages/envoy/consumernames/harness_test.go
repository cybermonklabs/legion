package consumernames

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

type memStore struct {
	mu               sync.Mutex
	sentinel         []byte
	sentinelRevision uint64
	missing          error
	records          map[string]memRecord
	deleted          map[string]bool
	seq              uint64
	reads            int
	beforeWrite      func(logical string, record Record) error
}

type memRecord struct {
	record   Record
	revision uint64
}

func newMemStore() *memStore {
	m := emptyMemStore()
	if _, err := m.WriteSentinel(context.Background(), StoreState{Cutover: CutoverDone}, 0); err != nil {
		panic(err)
	}
	return m
}

func emptyMemStore() *memStore {
	return &memStore{records: map[string]memRecord{}, deleted: map[string]bool{}}
}

func (m *memStore) State(context.Context) (StoreState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.missing != nil {
		return StoreState{}, m.missing
	}
	if m.sentinel == nil {
		return StoreState{}, fmt.Errorf("%w: the store holds no %s", ErrNoSentinel, SentinelKey)
	}
	return DecodeSentinel(SentinelKey, SessionFamily, m.sentinel)
}

func (m *memStore) WriteSentinel(_ context.Context, state StoreState, revision uint64) (uint64, error) {
	data, err := EncodeSentinel(state, SentinelKey, SessionFamily)
	if err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sentinelRevision != revision {
		return 0, fmt.Errorf("%w: %s at revision %d, not %d", ErrConflict, SentinelKey, m.sentinelRevision, revision)
	}
	m.seq++
	m.sentinel, m.sentinelRevision = data, m.seq
	return m.seq, nil
}

func (m *memStore) PutSentinel(data []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	m.sentinel, m.sentinelRevision = slices.Clone(data), m.seq
}

func (m *memStore) setState(t *testing.T, change func(*StoreState)) {
	t.Helper()
	m.mu.Lock()
	state, err := DecodeSentinel(SentinelKey, SessionFamily, m.sentinel)
	revision := m.sentinelRevision
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	change(&state)
	if _, err := m.WriteSentinel(context.Background(), state, revision); err != nil {
		t.Fatal(err)
	}
}

func (m *memStore) Read(_ context.Context, logical string) (Record, uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	if m.missing != nil {
		return Record{}, 0, m.missing
	}
	if m.deleted[logical] {
		return Record{}, 0, fmt.Errorf("%w: %s", ErrRecordDeleted, logical)
	}
	stored, ok := m.records[logical]
	if !ok {
		return Record{}, 0, ErrNoRecord
	}
	return stored.record.clone(), stored.revision, nil
}

func (m *memStore) readCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reads
}

func (m *memStore) Write(_ context.Context, logical string, record Record, revision uint64) (uint64, error) {
	m.mu.Lock()
	hook := m.beforeWrite
	m.mu.Unlock()
	if hook != nil {
		if err := hook(logical, record); err != nil {
			return 0, err
		}
	}
	record.Key = logical
	if record.check(logical) != nil {
		_, err := EncodeRecord(record)
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.missing != nil {
		return 0, m.missing
	}
	if stored := m.records[logical]; stored.revision != revision {
		return 0, fmt.Errorf("%w: %s at revision %d, not %d", ErrConflict, logical, stored.revision, revision)
	}
	m.seq++
	m.records[logical] = memRecord{record: record.clone(), revision: m.seq}
	return m.seq, nil
}

func (m *memStore) record(t *testing.T, logical string) Record {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	stored, ok := m.records[logical]
	if !ok {
		t.Fatalf("no record for %s", logical)
	}
	return stored.record.clone()
}

func (m *memStore) put(logical string, record Record) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	m.records[logical] = memRecord{record: record.clone(), revision: m.seq}
}

type reservedStore struct {
	Store
	reserved func(ctx context.Context, op Op)
}

func (s reservedStore) Write(ctx context.Context, logical string, record Record, revision uint64) (uint64, error) {
	written, err := s.Store.Write(ctx, logical, record, revision)
	if err == nil && record.Op != nil {
		s.reserved(ctx, *record.Op)
	}
	return written, err
}

type fakeConsumer struct {
	start  Start
	floor  uint64
	logic  string
	native Native
}

type fakeServer struct {
	mu          sync.Mutex
	consumers   map[string]*fakeConsumer
	creates     []string
	deletes     []string
	capacity    int
	createFault func(name string) (applied bool, err error)
	lastSeq     uint64
	deleteFault func(name string) error
}

func newFakeServer() *fakeServer {
	return &fakeServer{consumers: map[string]*fakeConsumer{}, lastSeq: 100}
}

var errAnswerLost = errors.New("the create's answer was lost")

func (f *fakeServer) Info(_ context.Context, name string) (*jetstream.ConsumerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.consumers[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	return f.infoLocked(name, c), nil
}

func (f *fakeServer) infoLocked(name string, c *fakeConsumer) *jetstream.ConsumerInfo {
	info := &jetstream.ConsumerInfo{Name: name}
	info.Config.Durable = name
	info.Config.Metadata = map[string]string{LogicalMetadataKey: c.logic}
	switch c.native {
	case NativeNew:
		info.Config.DeliverPolicy = jetstream.DeliverNewPolicy
	case NativeAll:
		info.Config.DeliverPolicy = jetstream.DeliverAllPolicy
	default:
		info.Config.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		info.Config.OptStartSeq = c.start.Seq
	}
	info.AckFloor.Stream = c.floor
	info.Delivered.Stream = c.floor
	return info
}

func (f *fakeServer) Delete(_ context.Context, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletes = append(f.deletes, name)
	if f.deleteFault != nil {
		if err := f.deleteFault(name); err != nil {
			return false, err
		}
	}
	_, held := f.consumers[name]
	delete(f.consumers, name)
	return held, nil
}

func (f *fakeServer) create(logical string) CreateFunc {
	return func(_ context.Context, name string, start Start) (*jetstream.ConsumerInfo, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.creates = append(f.creates, name)
		if _, ok := f.consumers[name]; ok {
			return nil, &jetstream.APIError{Code: 400, ErrorCode: jetstream.JSErrCodeConsumerExists, Description: "consumer already exists"}
		}
		if f.capacity > 0 && len(f.consumers) >= f.capacity {
			return nil, fmt.Errorf("%w: %s", ErrConsumerLimit, name)
		}
		applied, err := true, error(nil)
		if f.createFault != nil {
			applied, err = f.createFault(name)
		}
		if !applied {
			return nil, err
		}
		c := &fakeConsumer{start: start, logic: logical, native: start.Native}
		if start.Native == "" && start.Seq > 0 {
			c.floor = start.Seq - 1
		}
		if start.Native == NativeNew {
			c.floor = f.lastSeq
		}
		f.consumers[name] = c
		if err != nil {
			return nil, err
		}
		return f.infoLocked(name, c), nil
	}
}

func (f *fakeServer) setFloor(name string, floor uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.consumers[name].floor = floor
}

func (f *fakeServer) holds(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.consumers[name]
	return ok
}

func (f *fakeServer) startOf(name string) Start {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.consumers[name].start
}

func (f *fakeServer) createdTwice(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := map[string]bool{}
	for _, name := range f.creates {
		if seen[name] {
			t.Fatalf("%s was sent to the server's create twice: %v", name, f.creates)
		}
		seen[name] = true
	}
}

type harness struct {
	store  *memStore
	server *fakeServer
}

func newHarness() *harness {
	return &harness{store: newMemStore(), server: newFakeServer()}
}

const testCreateBound = 10 * time.Second

const testSettleAge = 2 * time.Second

func (h *harness) names(owner string) *Names {
	return New(Config{
		Store:  h.store,
		Server: h.server,
		Prefix: func(string) string { return "session" },
		Fixed:  func(string) string { return "session" },
		Floor:  func(info *jetstream.ConsumerInfo) uint64 { return info.AckFloor.Stream },
		StreamID: func(context.Context) (string, error) {
			return "stream-1", nil
		},
		Owner:       owner,
		SettleAge:   testSettleAge,
		Poll:        time.Millisecond,
		CreateBound: testCreateBound,
	})
}

func first(seq uint64) func(context.Context) (Start, error) {
	return func(context.Context) (Start, error) { return Start{Seq: seq}, nil }
}
