package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/records"
	"github.com/sjawhar/envoy/listenerwire"
)

const session = "session-a"

type sent struct{ subject, word string }

type fakeInbound struct {
	frames chan abi.Frame
	mu     sync.Mutex
	sent   []sent
}

func newInbound() *fakeInbound { return &fakeInbound{frames: make(chan abi.Frame, 64)} }

func (f *fakeInbound) Run(ctx context.Context) error { <-ctx.Done(); return nil }
func (f *fakeInbound) Subscribe(string) error        { return nil }
func (f *fakeInbound) Frames() <-chan abi.Frame      { return f.frames }
func (f *fakeInbound) Connected() bool               { return true }
func (f *fakeInbound) Flush(context.Context) error   { return nil }
func (f *fakeInbound) Publish(subject string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sent{subject, string(data)})
	return nil
}

func (f *fakeInbound) words(subject string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, each := range f.sent {
		if each.subject == subject {
			out = append(out, each.word)
		}
	}
	return out
}

type shownMessage struct {
	message  abi.Message
	pictures []Picture
	settled  func(abi.Evidence)
}

type fakeSink struct {
	mu     sync.Mutex
	shown  []shownMessage
	answer string
	refuse error
}

func (s *fakeSink) Deliver(_ context.Context, m abi.Message, settled func(abi.Evidence)) error {
	s.mu.Lock()
	if s.refuse != nil {
		err := s.refuse
		s.mu.Unlock()
		return err
	}
	s.shown = append(s.shown, shownMessage{message: m, settled: settled})
	answer := s.answer
	s.mu.Unlock()
	if answer != "" {
		settled(abi.Evidence{Status: answer})
	}
	return nil
}

func (s *fakeSink) Withdraw(string, string)                       {}
func (s *fakeSink) Sources(context.Context) ([]abi.Source, error) { return nil, nil }

func (s *fakeSink) messages() []abi.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []abi.Message
	for _, each := range s.shown {
		out = append(out, each.message)
	}
	return out
}

func (s *fakeSink) settle(i int, status string) {
	s.mu.Lock()
	settled := s.shown[i].settled
	s.mu.Unlock()
	settled(abi.Evidence{Status: status})
}

type memStore struct {
	mu         sync.Mutex
	kept       []abi.Record
	appended   []abi.Record
	loadErr    error
	flushFails int
	flushes    int
}

func (m *memStore) Append(_ context.Context, rec abi.Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.appended = append(m.appended, rec)
	return nil
}

func (m *memStore) Load(context.Context) ([]abi.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loadErr != nil {
		return nil, m.loadErr
	}
	if len(m.kept) == 0 && len(m.appended) == 0 {
		return nil, records.ErrAbsent
	}
	return slices.Concat(m.kept, m.appended), nil
}

func (m *memStore) FlushState(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.flushes++
	if m.flushFails > 0 {
		m.flushFails--
		return errors.New("flush refused by the test")
	}
	m.kept = append(m.kept, m.appended...)
	m.appended = nil
	return nil
}

func (m *memStore) durable(kind string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, rec := range m.kept {
		if rec.Kind == kind {
			n++
		}
	}
	return n
}

type rig struct {
	t       *testing.T
	inbound *fakeInbound
	sink    *fakeSink
	store   abi.Store
	engine  *Engine
	now     time.Time
}

func newRig(t *testing.T, store abi.Store) *rig {
	t.Helper()
	r := &rig{t: t, inbound: newInbound(), sink: &fakeSink{answer: abi.Applied}, store: store, now: time.UnixMilli(1_800_000_000_000)}
	engine, err := New(Config{Session: session, Inbound: r.inbound, Sink: r.sink, Store: store, Now: func() time.Time { return r.now }})
	if err != nil {
		t.Fatal(err)
	}
	r.engine = engine
	return r
}

func (r *rig) start() *rig {
	r.engine.load(r.t.Context())
	r.idle()
	return r
}

func (r *rig) receive(f abi.Frame) {
	r.t.Helper()
	r.engine.Receive(f)
	r.idle()
}

func (r *rig) registered(answer abi.Answer) {
	r.t.Helper()
	r.engine.Registered(answer)
	r.idle()
}

func (r *rig) hold() {
	r.t.Helper()
	r.engine.holding(r.t.Context())
	r.idle()
}

func (r *rig) idle() {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		r.engine.mu.Lock()
		busy := r.engine.delivering
		r.engine.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatal("the delivery worker still runs after 10 s")
		}
		time.Sleep(time.Millisecond)
	}
}

func diskStore(t *testing.T, dir string) *records.Store {
	t.Helper()
	store, err := records.Open(dir, session)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func agentMail(id string) listenerwire.Envelope {
	return listenerwire.Envelope{
		EventID: id, Source: "agent", SourceSession: "sender-1", Topic: "notifications.agent." + session,
		DedupeKey: "agent.sender-1." + id, IssuedAt: 1_799_999_000_000, PayloadSummary: "hello " + id, Payload: "hello " + id,
		ExpectsReply: listenerwire.ExpectsReplyNone,
	}
}

func frameOf(stream string, seq uint64, reply string, env listenerwire.Envelope) abi.Frame {
	data, _ := json.Marshal(env)
	return abi.Frame{
		Subject: "notifications.envoy.deliver." + session, Reply: reply, Data: data,
		Header: map[string][]string{
			HeaderSubject: {firstOf(env.Topic, "notifications.agent."+session)}, HeaderStreamID: {stream}, HeaderStreamSeq: {strconv.FormatUint(seq, 10)},
		},
	}
}

func equal(a, b []string) bool { return slices.Equal(a, b) }
