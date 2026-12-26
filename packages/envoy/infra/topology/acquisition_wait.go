package topology

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

type acquisitionStateKey struct{}

type acquisitionStatus uint8

const (
	acquisitionPending acquisitionStatus = iota
	acquisitionAccepted
	acquisitionDisposed
)

type acquisitionState struct {
	mu         sync.Mutex
	status     acquisitionStatus
	parent     context.Context
	ctx        context.Context
	cancel     context.CancelFunc
	stop       func() bool
	socket     net.Conn
	socketStop func() bool
	reads      sync.WaitGroup
	conn       *nats.Conn
	err        error
}

type acquiredConnection struct {
	conn  *nats.Conn
	owner *acquisitionState
}

func newAcquisition(parent context.Context) *acquisitionState {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	state := &acquisitionState{parent: parent, cancel: cancel}
	state.ctx = context.WithValue(ctx, acquisitionStateKey{}, state)
	if parent.Err() != nil {
		state.status = acquisitionDisposed
		cancel()
	}
	state.stop = context.AfterFunc(parent, state.abandon)
	return state
}

func (a *acquisitionState) finish(conn *nats.Conn, err error) {
	a.mu.Lock()
	if a.status == acquisitionDisposed {
		a.mu.Unlock()
		disposeConnection(conn)
		return
	}
	a.conn, a.err = conn, err
	a.mu.Unlock()
}

func (a *acquisitionState) answer() (*nats.Conn, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status == acquisitionDisposed {
		return nil, a.parent.Err()
	}
	return a.conn, a.err
}

func (a *acquisitionState) accept(c admissionClock, end time.Time, bounded bool) bool {
	eligible := !bounded || c.Now().Before(end)
	a.mu.Lock()
	if a.status != acquisitionPending || a.parent.Err() != nil || !eligible || !a.stop() {
		a.mu.Unlock()
		return false
	}
	a.status = acquisitionAccepted
	a.conn = nil
	stop := a.socketStop
	a.socket, a.socketStop = nil, nil
	a.mu.Unlock()
	if stop != nil {
		stop()
	}
	return true
}

func (a *acquisitionState) abandon() {
	a.mu.Lock()
	if a.status != acquisitionPending {
		a.mu.Unlock()
		return
	}
	conn := a.endLocked()
	a.mu.Unlock()
	a.cancel()
	disposeConnection(conn)
}

func (a *acquisitionState) dispose() {
	a.mu.Lock()
	conn := a.endLocked()
	a.mu.Unlock()
	a.stop()
	a.cancel()
	a.reads.Wait()
	disposeConnection(conn)
}

func (a *acquisitionState) endLocked() *nats.Conn {
	a.status = acquisitionDisposed
	conn := a.conn
	a.conn = nil
	a.socket, a.socketStop = nil, nil
	return conn
}

func ownAcquisitionRead(ctx context.Context) (func(), error) {
	state, _ := ctx.Value(acquisitionStateKey{}).(*acquisitionState)
	if state == nil {
		return func() {}, ctx.Err()
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.status == acquisitionDisposed {
		return nil, context.Canceled
	}
	state.reads.Add(1)
	return state.reads.Done, nil
}

func (a *acquisitionState) ownSocket(conn net.Conn) error {
	a.mu.Lock()
	if a.status == acquisitionDisposed {
		a.mu.Unlock()
		return context.Canceled
	}
	var superseded net.Conn
	if a.status == acquisitionPending {
		superseded = a.socket
		if a.socketStop != nil {
			a.socketStop()
		}
		a.socket = conn
		a.socketStop = context.AfterFunc(a.ctx, func() { _ = conn.Close() })
	}
	a.mu.Unlock()
	if superseded != nil {
		_ = superseded.Close()
	}
	return nil
}

func disposeConnection(conn *nats.Conn) {
	if conn != nil {
		go conn.Close()
	}
}

func waitForAcquisition(state *acquisitionState, servers, seedFile string, readToken func(context.Context, bool) (string, error), handler nats.Option) (*nats.Conn, error) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := connect(state.ctx, servers, seedFile, readToken, handler, true)
		state.finish(conn, err)
	}()
	select {
	case <-done:
		return state.answer()
	case <-state.parent.Done():
		return nil, state.parent.Err()
	}
}
