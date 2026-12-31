package acprelay

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"
)

const (
	// viewersEach is how many viewers fit on one NATS connection, as roomEach says.
	viewersEach     = 100
	connectionsMost = 20
)

// ErrTooManyViewers: all 20 connections of this process are full, stalled or lost. Nothing was sent.
var ErrTooManyViewers = errors.New("acprelay: this process has as many viewers as it can have")

// Dialer dials agents for a process with many viewers. It opens a NATS connection for each hundred of them,
// when they come, and keeps it. A viewer that reads nothing holds up to roomEach bytes of the process.
type Dialer struct {
	// Connect opens one more connection with the login of the process. Its pings may come every five seconds
	// (nats.PingInterval), not every second: the answer to a ping waits behind what is on its way to the
	// viewers, so under full load a healthy connection would be given up.
	Connect func() (*nats.Conn, error)

	// mu is never held for a call of nats.go, which can wait for a connection that stalls.
	mu     sync.Mutex
	links  []*link
	closed bool
	// life ends with Close, and with it each dial. closing are the connections that Close closes.
	life    context.Context
	end     context.CancelCauseFunc
	closing sync.WaitGroup
}

// link is one connection to NATS. Its nc and err are there once ready is closed.
type link struct {
	ready   chan struct{}
	nc      *nats.Conn
	err     error
	viewers int
	// held is how many dials did not come back at the end of their time.
	held int
	// away is true while the connection is lost and nats.go connects again.
	away bool
}

// Dial opens a connection to the agent of a session.
func (d *Dialer) Dial(ctx context.Context, session string) (io.ReadWriteCloser, error) {
	l, err := d.take()
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	defer context.AfterFunc(d.life, func() { stop(context.Cause(d.life)) })()
	return within(ctx, func() (*conn, error) {
		held := make(chan struct{})
		back := context.AfterFunc(ctx, func() {
			d.count(l, 0, 1)
			close(held)
		})
		viewer, err := l.dial(ctx, session)
		if !back() {
			<-held
			d.count(l, 0, -1)
		}
		if err != nil {
			d.count(l, -1, 0)
			return nil, err
		}
		go func() {
			<-viewer.done
			d.count(l, -1, 0)
		}()
		return viewer, nil
	})
}

// Close ends every viewer and every dial. It returns when each connection is closed, and none waits for
// another.
func (d *Dialer) Close() {
	d.mu.Lock()
	for _, l := range d.links {
		d.closing.Go(func() {
			<-l.ready
			if l.err == nil {
				l.nc.Close()
			}
		})
	}
	if d.life != nil {
		d.end(nats.ErrConnectionClosed)
	}
	d.links, d.closed = nil, true
	d.mu.Unlock()
	d.closing.Wait()
}

// take gives a viewer its place on a connection.
func (d *Dialer) take() (*link, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, nats.ErrConnectionClosed
	}
	if d.life == nil {
		d.life, d.end = context.WithCancelCause(context.Background())
	}
	for _, l := range d.links {
		if l.viewers < viewersEach && l.held == 0 && !l.away {
			l.viewers++
			return l, nil
		}
	}
	if len(d.links) == connectionsMost {
		return nil, ErrTooManyViewers
	}
	l := &link{ready: make(chan struct{}), viewers: 1}
	d.links = append(d.links, l)
	go d.connect(l)
	return l, nil
}

// connect opens the connection of a link, and forgets the link once the connection does not come back.
func (d *Dialer) connect(l *link) {
	if l.nc, l.err = d.Connect(); l.err != nil {
		d.forget(l)
		close(l.ready)
		return
	}
	close(l.ready)
	// nats.go forgets a change when ten wait to be read, so a change says only that it is time to look.
	changed := l.nc.StatusChanged()
	for status := l.nc.Status(); status != nats.CLOSED; status = l.nc.Status() {
		d.mu.Lock()
		l.away = status != nats.CONNECTED
		d.mu.Unlock()
		<-changed
	}
	d.forget(l)
}

func (d *Dialer) forget(l *link) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.links = slices.DeleteFunc(d.links, func(each *link) bool { return each == l })
}

func (d *Dialer) count(l *link, viewers, held int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	l.viewers += viewers
	l.held += held
}

func (l *link) dial(ctx context.Context, session string) (*conn, error) {
	select {
	case <-l.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if l.err != nil {
		return nil, l.err
	}
	return dial(ctx, l.nc, session)
}
