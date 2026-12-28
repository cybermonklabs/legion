package api

import (
	"context"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
)

const eventMarksKept = 32

type eventMarks struct {
	mu     sync.Mutex
	boot   events.Mark
	recent []events.Mark
}

func (m *eventMarks) setBoot(mark events.Mark) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.boot = mark
}

func (m *eventMarks) add(mark events.Mark) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.recent) >= eventMarksKept {
		kept := m.recent[:0]
		for i, mark0 := range m.recent {
			if i%2 == 0 {
				kept = append(kept, mark0)
			}
		}
		m.recent = kept
	}
	m.recent = append(m.recent, mark)
}

func (m *eventMarks) forget() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recent = nil
}

func (m *eventMarks) candidates() []events.Mark {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]events.Mark, 0, len(m.recent)+1)
	for i := len(m.recent) - 1; i >= 0; i-- {
		out = append(out, m.recent[i])
	}
	if m.boot.Xid != 0 {
		out = append(out, m.boot)
	}
	return out
}

func (s *server) writerFloor(ctx context.Context) (floor int64, ok bool, newest int64, err error) {
	horizon := s.horizon()
	mark, err := horizon.Mark(ctx)
	if err != nil {
		return 0, false, 0, err
	}
	s.eventMarks.add(mark)
	floor, ok, err = horizon.WriterFloor(ctx, s.eventMarks.candidates()...)
	if err != nil || ok {
		return floor, ok, mark.Newest, err
	}
	persisted, err := horizon.Persisted(ctx)
	return max(floor, persisted), false, mark.Newest, err
}
