//go:build testhooks

package agentstream

import (
	"context"
	"slices"
	"sync"
)

type Memory struct {
	mu            sync.Mutex
	next          int
	viewers       map[string]map[int]func(Frame)
	replay        map[string]Frame
	history       map[historyKey]Frame
	responder     map[string]bool
	watchSeen     map[string]int
	interrupt     map[string]Frame
	interruptSeen map[string][]string
	set           map[string]error
	setSeen       map[string][]Change
	takeBack      map[string]takeBackAnswer
	takeBackSeen  map[string][]TakeBackCall
}

// TakeBackCall is one call of Memory.TakeBack.
type TakeBackCall struct {
	Cursor string
	Seq    int64
	Writer string
}

type takeBackAnswer struct {
	gone []string
	err  error
}

// Change is one call of Memory.Set.
type Change struct{ Setting, Value, Writer string }

type historyKey struct {
	sessionID string
	before    string
}

func NewMemory() *Memory {
	return &Memory{
		replay:        make(map[string]Frame),
		history:       make(map[historyKey]Frame),
		responder:     make(map[string]bool),
		viewers:       make(map[string]map[int]func(Frame)),
		watchSeen:     make(map[string]int),
		interrupt:     make(map[string]Frame),
		interruptSeen: make(map[string][]string),
		takeBack:      make(map[string]takeBackAnswer),
		takeBackSeen:  make(map[string][]TakeBackCall),
		set:           make(map[string]error),
		setSeen:       make(map[string][]Change),
	}
}

func (m *Memory) Subscribe(sessionID string, deliver func(Frame)) (func(), error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := m.next
	m.next++
	session, found := m.viewers[sessionID]
	if !found {
		session = make(map[int]func(Frame))
		m.viewers[sessionID] = session
	}
	session[id] = deliver
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.viewers[sessionID], id)
	}, nil
}

func (m *Memory) Replay(_ context.Context, sessionID string) (Frame, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.responder[sessionID] {
		return nil, ErrNoResponder
	}
	return m.replay[sessionID], nil
}

func (m *Memory) History(_ context.Context, sessionID, before string) (Frame, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	page, ok := m.history[historyKey{sessionID, before}]
	if !ok {
		return nil, ErrNoResponder
	}
	return page, nil
}

func (m *Memory) SetHistory(sessionID, before string, frame Frame) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := historyKey{sessionID, before}
	if len(frame) == 0 {
		delete(m.history, key)
		return
	}
	m.history[key] = frame
}

func (m *Memory) ResetAnswers() {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.history)
	clear(m.replay)
	clear(m.responder)
	clear(m.interrupt)
	clear(m.takeBack)
	clear(m.set)
}

func (m *Memory) Interrupt(send, _ context.Context, sessionID, turnID, _ string) (Frame, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := send.Err(); err != nil {
		return nil, err
	}
	m.interruptSeen[sessionID] = append(m.interruptSeen[sessionID], turnID)
	frame, ok := m.interrupt[sessionID]
	if !ok {
		return nil, ErrNoResponder
	}
	return frame, nil
}

func (m *Memory) SetInterrupt(sessionID string, frame Frame) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.interrupt[sessionID] = frame
}

func (m *Memory) Interrupts(sessionID string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.interruptSeen[sessionID])
}

// TakeBack answers what SetTakeBack gave for the session, and ErrNoResponder before that.
func (m *Memory) TakeBack(_ context.Context, sessionID, cursor string, seq int64, writer string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.takeBackSeen[sessionID] = append(m.takeBackSeen[sessionID], TakeBackCall{cursor, seq, writer})
	answer, ok := m.takeBack[sessionID]
	if !ok {
		return nil, ErrNoResponder
	}
	return slices.Clone(answer.gone), answer.err
}

// SetTakeBack is what each later TakeBack of the session answers: the messages that left the conversation, or
// the error.
func (m *Memory) SetTakeBack(sessionID string, gone []string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.takeBack[sessionID] = takeBackAnswer{slices.Clone(gone), err}
}

// TakeBacks are the calls of TakeBack for the session, the oldest first.
func (m *Memory) TakeBacks(sessionID string) []TakeBackCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.takeBackSeen[sessionID])
}

// Set answers what SetAnswer gave for the session, and ErrNoResponder before that.
func (m *Memory) Set(_ context.Context, sessionID, setting, value, writer string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSeen[sessionID] = append(m.setSeen[sessionID], Change{setting, value, writer})
	answer, ok := m.set[sessionID]
	if !ok {
		return ErrNoResponder
	}
	return answer
}

// SetAnswer is what each later Set of the session answers, and nil is a change that the session made.
func (m *Memory) SetAnswer(sessionID string, answer error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.set[sessionID] = answer
}

// Sets are the calls of Set for the session, the oldest first.
func (m *Memory) Sets(sessionID string) []Change {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.setSeen[sessionID])
}

func (m *Memory) Watch(sessionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.watchSeen[sessionID]++
	return nil
}

func (m *Memory) Watches(sessionID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.watchSeen[sessionID]
}

func (m *Memory) Disconnected(string) <-chan struct{} {
	return nil
}

func (m *Memory) Viewers(sessionID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.viewers[sessionID])
}

func (m *Memory) SetReplay(sessionID string, frame Frame) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.replay[sessionID] = frame
	m.responder[sessionID] = true
}

func (m *Memory) SetResponder(sessionID string, responding bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.responder[sessionID] = responding
	if !responding {
		delete(m.replay, sessionID)
		for key := range m.history {
			if key.sessionID == sessionID {
				delete(m.history, key)
			}
		}
	}
}

func (m *Memory) Publish(sessionID string, frame Frame) {
	m.mu.Lock()
	delivers := make([]func(Frame), 0, len(m.viewers[sessionID]))
	for _, deliver := range m.viewers[sessionID] {
		delivers = append(delivers, deliver)
	}
	m.mu.Unlock()
	for _, deliver := range delivers {
		deliver(frame)
	}
}

func (m *Memory) Drop(sessionID string) {
	m.Publish(sessionID, nil)
}
