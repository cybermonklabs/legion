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

// ErrTooManyViewers: this process has 2,000 viewers. Nothing was sent.
var ErrTooManyViewers = errors.New("acprelay: this process has as many viewers as it can have")

// Dialer dials agents for a process with many viewers. It opens a NATS connection for each hundred of them,
// when they come, and keeps it. A viewer that reads nothing holds up to roomEach bytes of the process.
type Dialer struct {
	// Connect opens one more connection with the login of the process.
	Connect func() (*nats.Conn, error)

	mu     sync.Mutex
	links  []*link
	closed bool
}

// link is one connection to NATS. Its nc and err are there once ready is closed.
type link struct {
	ready   chan struct{}
	nc      *nats.Conn
	err     error
	viewers int
}

// Dial opens a connection to the agent of a session.
func (d *Dialer) Dial(ctx context.Context, session string) (io.ReadWriteCloser, error) {
	l, err := d.take()
	if err != nil {
		return nil, err
	}
	viewer, err := l.dial(ctx, session)
	if err != nil {
		d.leave(l)
		return nil, err
	}
	go func() {
		<-viewer.done
		d.leave(l)
	}()
	return viewer, nil
}

// Close ends every viewer.
func (d *Dialer) Close() {
	d.mu.Lock()
	links := d.links
	d.links, d.closed = nil, true
	d.mu.Unlock()
	for _, l := range links {
		<-l.ready
		if l.err == nil {
			l.nc.Close()
		}
	}
}

// take gives a viewer its place on a connection.
func (d *Dialer) take() (*link, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, nats.ErrConnectionClosed
	}
	d.links = slices.DeleteFunc(d.links, (*link).ended)
	for _, l := range d.links {
		if l.viewers < viewersEach {
			l.viewers++
			return l, nil
		}
	}
	if len(d.links) == connectionsMost {
		return nil, ErrTooManyViewers
	}
	l := &link{ready: make(chan struct{}), viewers: 1}
	d.links = append(d.links, l)
	go func() {
		defer close(l.ready)
		l.nc, l.err = d.Connect()
	}()
	return l, nil
}

func (d *Dialer) leave(l *link) {
	d.mu.Lock()
	defer d.mu.Unlock()
	l.viewers--
}

// ended reports a connection that never came or does not come back.
func (l *link) ended() bool {
	select {
	case <-l.ready:
		return l.err != nil || l.nc.IsClosed()
	default:
		return false
	}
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
