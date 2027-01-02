//go:build testhooks

package apitest

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/listenerwire"
)

type FakeSession struct {
	Title        string
	Capabilities []string
	Stopped      bool
	crashed      bool
	DropsSends   bool
	Hold         *SendHold
}

type SendHold struct {
	Arrived, Release chan struct{}
	once, freed      sync.Once
}

func (h *SendHold) Free() { h.freed.Do(func() { close(h.Release) }) }

// QueueingListener is an Envoy that refuses a send for a connected session alone where the session has stopped.
type QueueingListener struct {
	*envoytest.Envoy

	mu       sync.Mutex
	sessions map[string]FakeSession
	refused  []envoytest.Send
}

const StoppedLastSeen = 1762000000000

func NewQueueingListener(t *testing.T, sessions map[string]FakeSession) *QueueingListener {
	t.Helper()
	listener := &QueueingListener{Envoy: envoytest.New(t), sessions: map[string]FakeSession{}}
	for id, session := range sessions {
		listener.AddSession(id, session)
	}
	listener.Before(func(_ context.Context, call envoytest.Call) error {
		if call.Ask != envoytest.AskResolve || !call.Send.ConnectedOnly {
			return nil
		}
		listener.mu.Lock()
		defer listener.mu.Unlock()
		if session := listener.sessions[call.Send.Session]; session.Stopped || session.crashed {
			listener.refused = append(listener.refused, *call.Send)
		}
		return nil
	})
	listener.Landed(func(_ context.Context, send envoytest.Send) error {
		listener.mu.Lock()
		session := listener.sessions[send.Session]
		listener.mu.Unlock()
		if session.DropsSends {
			return envoytest.Unacknowledged()
		}
		if session.Hold != nil {
			session.Hold.once.Do(func() { close(session.Hold.Arrived) })
			<-session.Hold.Release
		}
		return nil
	})
	return listener
}

func (l *QueueingListener) AddSession(id string, session FakeSession) {
	l.mu.Lock()
	l.sessions[id] = session
	l.mu.Unlock()
	row := envoytest.Live(id, session.Title, session.Capabilities...)
	if session.Stopped {
		row = envoytest.Stopped(id, session.Title, time.UnixMilli(StoppedLastSeen), session.Capabilities...)
	}
	if session.crashed {
		row.Probe = listenerwire.ResolvedStopped
	}
	row.MachineID, row.Host = "m1", "m1"
	l.Set(row)
}

func (l *QueueingListener) RefusedFor(target string) []envoytest.Send {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(l.refused), func(send envoytest.Send) bool { return send.Session != target })
}

func StoppedAndLive(t *testing.T) *QueueingListener {
	t.Helper()
	modes := []string{"aside", "btw", "steer"}
	return NewQueueingListener(t, map[string]FakeSession{
		"s1":      {Title: "planner", Capabilities: modes, Stopped: true},
		"s2":      {Title: "tester", Capabilities: modes},
		"crashed": {Title: "crashed", Capabilities: modes, crashed: true},
	})
}
