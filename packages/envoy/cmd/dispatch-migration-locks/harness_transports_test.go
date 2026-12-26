package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type probeTransports struct {
	deadline    time.Time
	mu          sync.Mutex
	accepting   bool
	connections map[*probeTransport]struct{}
	dials       sync.WaitGroup
	stop        chan struct{}
	done        chan struct{}
	finishOnce  sync.Once
	errs        []error
}

type probeTransportOwner struct {
	registry  *probeTransports
	sealed    bool
	connected bool
	dials     sync.WaitGroup
	errs      []error
}

type probeTransport struct {
	net.Conn
	owner *probeTransportOwner
	once  sync.Once
	mu    sync.Mutex
	open  bool
	io    sync.WaitGroup
	err   error
}

func newProbeTransports(deadline time.Time) *probeTransports {
	r := &probeTransports{deadline: deadline, accepting: true, connections: map[*probeTransport]struct{}{}, stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(r.done)
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		select {
		case <-timer.C:
			r.interrupt()
		case <-r.stop:
		}
	}()
	return r
}

func (r *probeTransports) owner() *probeTransportOwner {
	return &probeTransportOwner{registry: r}
}

func (o *probeTransportOwner) established() {
	o.registry.mu.Lock()
	o.connected = true
	o.registry.mu.Unlock()
}

func (o *probeTransportOwner) dial(original pgconn.DialFunc) pgconn.DialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		r := o.registry
		r.mu.Lock()
		if !r.accepting || o.sealed || !time.Now().Before(r.deadline) {
			r.mu.Unlock()
			err := fmt.Errorf("the probe transport owner is closed or its run deadline has ended: %w", context.DeadlineExceeded)
			o.record(err)
			return nil, err
		}
		r.dials.Add(1)
		o.dials.Add(1)
		r.mu.Unlock()
		defer r.dials.Done()
		defer o.dials.Done()
		dialCtx, cancel := context.WithDeadline(ctx, r.deadline)
		defer cancel()
		conn, err := original(dialCtx, network, address)
		if conn == nil {
			if err != nil {
				o.record(fmt.Errorf("dial a probe transport: %w", err))
			}
			return nil, err
		}
		transport := &probeTransport{Conn: conn, owner: o, open: true}
		r.mu.Lock()
		late := !r.accepting || o.sealed || !time.Now().Before(r.deadline)
		r.connections[transport] = struct{}{}
		r.mu.Unlock()
		if dialCtx.Err() != nil {
			err = errors.Join(err, dialCtx.Err())
		}
		if err != nil || late {
			if late {
				err = errors.Join(err, context.DeadlineExceeded)
			}
			err = errors.Join(err, transport.Close())
			o.record(fmt.Errorf("establish a probe transport: %w", err))
			return nil, err
		}
		return transport, nil
	}
}

func (o *probeTransportOwner) record(err error) {
	if err == nil {
		return
	}
	r := o.registry
	r.mu.Lock()
	if o.connected {
		o.errs = append(o.errs, err)
	}
	r.mu.Unlock()
}

func (c *probeTransport) NetConn() net.Conn { return c.Conn }

func (c *probeTransport) Read(p []byte) (int, error) {
	c.mu.Lock()
	if !c.open {
		c.mu.Unlock()
		return 0, net.ErrClosed
	}
	c.io.Add(1)
	c.mu.Unlock()
	defer c.io.Done()
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	closing := !c.open
	c.mu.Unlock()
	if err != nil && !errors.Is(err, io.EOF) && !(closing && errors.Is(err, net.ErrClosed)) {
		c.owner.record(fmt.Errorf("read a probe transport: %w", err))
	}
	return n, err
}

func (c *probeTransport) Write(p []byte) (int, error) {
	c.mu.Lock()
	if !c.open {
		c.mu.Unlock()
		return 0, net.ErrClosed
	}
	c.io.Add(1)
	c.mu.Unlock()
	defer c.io.Done()
	n, err := c.Conn.Write(p)
	c.mu.Lock()
	closing := !c.open
	c.mu.Unlock()
	if err != nil && !(closing && errors.Is(err, net.ErrClosed)) {
		c.owner.record(fmt.Errorf("write a probe transport: %w", err))
	}
	return n, err
}

func (c *probeTransport) Close() error {
	c.once.Do(func() {
		c.mu.Lock()
		c.open = false
		c.mu.Unlock()
		c.err = c.Conn.Close()
		c.io.Wait()
		r := c.owner.registry
		r.mu.Lock()
		delete(r.connections, c)
		if c.err != nil {
			err := fmt.Errorf("close a raw probe transport: %w", c.err)
			c.owner.errs = append(c.owner.errs, err)
		}
		r.mu.Unlock()
	})
	return c.err
}

func (r *probeTransports) interrupt() {
	r.mu.Lock()
	r.accepting = false
	connections := make([]*probeTransport, 0, len(r.connections))
	for conn := range r.connections {
		connections = append(connections, conn)
	}
	if len(connections) != 0 {
		if time.Now().Before(r.deadline) {
			r.errs = append(r.errs, fmt.Errorf("%d probe transports outlived their cleanup owners", len(connections)))
		} else {
			r.errs = append(r.errs, fmt.Errorf("interrupted %d unfinished probe transports at the run's absolute deadline: %w", len(connections), context.DeadlineExceeded))
		}
	}
	r.mu.Unlock()
	for _, conn := range connections {
		_ = conn.Close()
	}
}

func (o *probeTransportOwner) finish() error {
	r := o.registry
	r.mu.Lock()
	o.sealed = true
	r.mu.Unlock()
	o.dials.Wait()
	r.mu.Lock()
	connections := make([]*probeTransport, 0)
	for conn := range r.connections {
		if conn.owner == o {
			connections = append(connections, conn)
		}
	}
	r.mu.Unlock()
	for _, conn := range connections {
		_ = conn.Close()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return errors.Join(o.errs...)
}

func (r *probeTransports) finish() error {
	r.finishOnce.Do(func() {
		r.interrupt()
		r.dials.Wait()
		close(r.stop)
		<-r.done
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	return errors.Join(r.errs...)
}
