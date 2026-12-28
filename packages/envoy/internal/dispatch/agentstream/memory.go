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
	replayFrames  map[string][]string
	watchSeen     map[string]int
	interrupt     map[string]Frame
	interruptSeen map[string][]string
	approval      map[string]Frame
	approvalSeen  map[string][]ApprovalDecision
}

type historyKey struct {
	sessionID string
	before    string
}

func NewMemory() *Memory {
	return &Memory{
		replay:        make(map[string]Frame),
		history:       make(map[historyKey]Frame),
		responder:     make(map[string]bool),
		replayFrames:  make(map[string][]string),
		viewers:       make(map[string]map[int]func(Frame)),
		watchSeen:     make(map[string]int),
		interrupt:     make(map[string]Frame),
		interruptSeen: make(map[string][]string),
		approval:      make(map[string]Frame),
		approvalSeen:  make(map[string][]ApprovalDecision),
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

func (m *Memory) Replay(_ context.Context, sessionID string, frames []string) (Frame, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.replayFrames[sessionID] = slices.Clone(frames)
	if !m.responder[sessionID] {
		return nil, ErrNoResponder
	}
	return m.replay[sessionID], nil
}

func (m *Memory) ReplayFrames(sessionID string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.replayFrames[sessionID])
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
	clear(m.approval)
}

func (m *Memory) Interrupt(send, _ context.Context, sessionID, turnID string) (Frame, error) {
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

func (m *Memory) Decide(ctx context.Context, sessionID string, decision ApprovalDecision) (Frame, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.approvalSeen[sessionID] = append(m.approvalSeen[sessionID], decision)
	frame, ok := m.approval[sessionID]
	if !ok {
		return nil, ErrNoResponder
	}
	return frame, nil
}

func (m *Memory) SetApprovalReply(sessionID string, frame Frame) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.approval[sessionID] = frame
}

func (m *Memory) Approvals(sessionID string) []ApprovalDecision {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.approvalSeen[sessionID])
}

func (m *Memory) Watch(sessionID string, _ bool) error {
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

func (m *Memory) Disconnected() <-chan struct{} {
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
