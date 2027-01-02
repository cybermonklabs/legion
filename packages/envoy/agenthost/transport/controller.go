package transport

import (
	"context"
	"errors"
	"sync"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/cipherclient"
)

// Status is the selected transport, executable build and current connection state.
type Status struct {
	Transport Kind
	Build     string
	Connected bool
}

// Controller owns one session's receiver and keeps the same frame channel across transport changes.
type Controller struct {
	registry *Registry
	cfg      Config
	frames   chan abi.Frame

	mu     sync.Mutex
	life   context.Context
	ended  bool
	active *receiver
	wanted []string
}

var _ abi.Inbound = (*Controller)(nil)

var errInboundEnded = errors.New("the session's inbound has ended")

type receiver struct {
	kind    Kind
	inbound abi.Inbound
	stop    context.CancelFunc
	done    chan struct{}
	err     error
}

// Run starts the first receiver and closes Frames when the session or the active receiver ends.
func (c *Controller) Run(parent context.Context) error {
	c.mu.Lock()
	if c.life != nil {
		c.mu.Unlock()
		return errors.New("the session's inbound has already run")
	}
	life, stop := context.WithCancel(parent)
	c.life = life
	c.active.start(life, c.frames)
	c.mu.Unlock()
	defer func() {
		stop()
		c.mu.Lock()
		c.ended = true
		active := c.active
		c.mu.Unlock()
		<-active.done
		close(c.frames)
	}()
	for {
		c.mu.Lock()
		active := c.active
		c.mu.Unlock()
		select {
		case <-life.Done():
			return life.Err()
		case <-active.done:
			c.mu.Lock()
			if c.active == active {
				c.ended = true
				c.mu.Unlock()
				if err := life.Err(); err != nil {
					return err
				}
				return active.err
			}
			c.mu.Unlock()
		}
	}
}

func (r *receiver) start(parent context.Context, output chan<- abi.Frame) {
	ctx, stop := context.WithCancel(parent)
	r.stop = stop
	r.done = make(chan struct{})
	go func() {
		defer close(r.done)
		defer stop()
		running := make(chan error, 1)
		go func() { running <- r.inbound.Run(ctx) }()
		frames := r.inbound.Frames()
		for {
			select {
			case <-ctx.Done():
				r.err = <-running
				return
			case r.err = <-running:
				return
			case frame, ok := <-frames:
				if !ok {
					frames = nil
					continue
				}
				if ctx.Err() == nil {
					select {
					case output <- frame:
					case r.err = <-running:
						return
					case <-ctx.Done():
					}
				}
			}
		}
	}()
}

// Switch applies a new broker answer after the old receiver has closed.
// A refused answer leaves the current receiver and its subscriptions in place.
func (c *Controller) Switch(ctx context.Context, answer *cipherclient.Token) error {
	kind, err := c.registry.Select(c.cfg, answer)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.ended || (c.life != nil && c.life.Err() != nil) {
		return errInboundEnded
	}
	if (answer == nil || answer.Path == "") && c.active.inbound.Connected() {
		return nil
	}
	if kind == c.active.kind {
		if refresher, ok := c.active.inbound.(interface {
			UpdateToken(*cipherclient.Token) error
		}); ok {
			return refresher.UpdateToken(answer)
		}
		return nil
	}
	inbound, err := c.registry.open(c.cfg, kind)
	if err != nil {
		return err
	}
	for _, subject := range c.wanted {
		if err := inbound.Subscribe(subject); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	previous := c.active
	next := &receiver{kind: kind, inbound: inbound}
	if c.life != nil {
		previous.stop()
		<-previous.done
		next.start(c.life, c.frames)
	}
	c.active = next
	return nil
}

// Subscribe retains a subject for the current receiver and every replacement.
func (c *Controller) Subscribe(subject string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return errInboundEnded
	}
	for _, wanted := range c.wanted {
		if subject == wanted {
			return nil
		}
	}
	if err := c.active.inbound.Subscribe(subject); err != nil {
		return err
	}
	c.wanted = append(c.wanted, subject)
	return nil
}

// Frames returns the session's channel, including after a transport change.
func (c *Controller) Frames() <-chan abi.Frame { return c.frames }

// Status reports the current selected transport and build.
func (c *Controller) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Status{Transport: c.active.kind, Build: c.cfg.Build, Connected: !c.ended && c.active.inbound.Connected()}
}

// Connected reports whether the selected receiver is connected.
func (c *Controller) Connected() bool { return c.Status().Connected }

// LiveView reports whether the selected, connected receiver can publish live view.
func (c *Controller) LiveView() bool {
	inbound, err := c.current()
	if err != nil {
		return false
	}
	capable, ok := inbound.(interface{ LiveView() bool })
	return ok && capable.LiveView()
}

// Publish sends on the selected transport.
func (c *Controller) Publish(subject string, data []byte) error {
	inbound, err := c.current()
	if err != nil {
		return err
	}
	return inbound.Publish(subject, data)
}

// Flush waits for the receiver selected when the call began.
func (c *Controller) Flush(ctx context.Context) error {
	inbound, err := c.current()
	if err != nil {
		return err
	}
	return inbound.Flush(ctx)
}

// Registrar selects the current receiver's registrar, or the listener registrar where the receiver has none.
func (c *Controller) Registrar(listener abi.Registrar) abi.Registrar {
	c.mu.Lock()
	defer c.mu.Unlock()
	if registrar, ok := c.active.inbound.(abi.Registrar); ok {
		return registrar
	}
	return listener
}

// Recent reads the inbox of the selected receiver if it delivers directly to the terminal.
func (c *Controller) Recent(limit int, listener func(int) []abi.Message) []abi.Message {
	if inbound, err := c.current(); err == nil {
		if recent, ok := inbound.(interface{ Recent(int) []abi.Message }); ok {
			return recent.Recent(limit)
		}
	}
	return listener(limit)
}

func (c *Controller) current() (abi.Inbound, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return nil, errInboundEnded
	}
	return c.active.inbound, nil
}
