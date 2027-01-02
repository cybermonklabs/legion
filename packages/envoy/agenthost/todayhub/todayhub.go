// Package todayhub receives session frames on today's Envoy NATS hub.
package todayhub

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
)

// Inbound carries a terminal session's delivery, receipts and live-view frames.
type Inbound struct {
	servers    []string
	lookup     func(string) (string, bool)
	credential bus.DialOption
	frames     chan abi.Frame
	receive    sync.Mutex
	mu         sync.Mutex
	wanted     map[string]struct{}
	conn       *nats.Conn
	life       context.Context
	changed    chan struct{}
	started    bool
	stopped    error
}

var _ abi.Inbound = (*Inbound)(nil)

// New creates the session connection using the existing broker sign-in and NATS renewal.
func New(servers []string, lookup func(string) (string, bool), broker *cipherclient.Client) (*Inbound, error) {
	if broker == nil || broker.Key() == nil {
		return nil, errors.New("today's NATS hub requires the session's broker credential")
	}
	option, keeper := natscred.Session(broker)
	return newInbound(servers, lookup, bus.WithCredential(option, keeper))
}

func newInbound(servers []string, lookup func(string) (string, bool), credential bus.DialOption) (*Inbound, error) {
	if len(servers) == 0 {
		return nil, errors.New("today's NATS hub requires a server in envoy.natsUrls or ENVOY_NATS_URL")
	}
	if lookup == nil {
		lookup = func(string) (string, bool) { return "", false }
	}
	return &Inbound{
		servers: slices.Clone(servers), lookup: lookup, wanted: make(map[string]struct{}),
		credential: credential,
		frames:     make(chan abi.Frame, 16), changed: make(chan struct{}),
	}, nil
}

// Run owns the NATS connection until the context ends. The dialer restores core subscriptions on reconnect.
func (h *Inbound) Run(parent context.Context) (err error) {
	h.mu.Lock()
	if h.started {
		h.mu.Unlock()
		return errors.New("today's NATS inbound has already run")
	}
	h.started = true
	ctx, cancel := context.WithCancel(parent)
	h.life = ctx
	h.mu.Unlock()
	defer func() {
		cancel()
		h.mu.Lock()
		h.conn, h.stopped = nil, err
		h.signal()
		h.mu.Unlock()
		h.receive.Lock()
		close(h.frames)
		h.receive.Unlock()
	}()

	conn, err := bus.DialContext(ctx, "agent-host", h.servers, h.lookup,
		h.credential, bus.WithRemoteNATSAuthorization(true),
		bus.WithConnectInBackground(), bus.WithSilentCutDetection(),
		bus.WithConnectionChanges(func(bool, error) {
			h.mu.Lock()
			h.signal()
			h.mu.Unlock()
		}))
	if err != nil {
		return err
	}
	defer conn.Close()
	closed := conn.StatusChanged(nats.CLOSED)
	if err := h.install(conn); err != nil {
		return err
	}
	if !conn.IsClosed() {
		select {
		case <-ctx.Done():
		case <-closed:
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return fmt.Errorf("today's NATS connection closed: %w", nats.ErrConnectionClosed)
}

func (h *Inbound) install(conn *nats.Conn) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, subject := range slices.Sorted(maps.Keys(h.wanted)) {
		if err := h.subscribe(conn, subject); err != nil {
			return err
		}
	}
	h.conn = conn
	h.signal()
	return nil
}

// Subscribe adds a core NATS subscription. Calling it again for the same subject keeps one subscription.
func (h *Inbound) Subscribe(subject string) error {
	parts := strings.Split(subject, ".")
	for i, part := range parts {
		if part == "*" || (part == ">" && i == len(parts)-1) {
			continue
		}
		if part == "" || strings.ContainsAny(part, " \t\r\n\x00*>") {
			return nats.ErrBadSubject
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped != nil {
		return h.stopped
	}
	if _, present := h.wanted[subject]; present {
		return nil
	}
	if h.conn != nil {
		if err := h.subscribe(h.conn, subject); err != nil {
			return err
		}
	}
	h.wanted[subject] = struct{}{}
	return nil
}

func (h *Inbound) subscribe(conn *nats.Conn, subject string) error {
	ctx := h.life
	_, err := conn.Subscribe(subject, func(msg *nats.Msg) {
		h.receive.Lock()
		defer h.receive.Unlock()
		if ctx.Err() != nil {
			return
		}
		frame := abi.Frame{Subject: msg.Subject, Reply: msg.Reply, Header: msg.Header, Data: msg.Data}
		select {
		case h.frames <- frame:
		case <-ctx.Done():
		}
	})
	return err
}

// Publish sends a receipt or live-view frame on the current core NATS connection.
func (h *Inbound) Publish(subject string, data []byte) error {
	conn, _, stopped := h.connection()
	if stopped != nil {
		return stopped
	}
	if conn == nil || !conn.IsConnected() {
		return nats.ErrDisconnected
	}
	return conn.Publish(subject, data)
}

// Frames returns the session's received frames in subscription order.
func (h *Inbound) Frames() <-chan abi.Frame { return h.frames }

// Connected reports whether the session's hub connection is up.
func (h *Inbound) Connected() bool {
	conn, _, _ := h.connection()
	return conn != nil && conn.IsConnected()
}

// LiveView reports whether the session has a connection that can send its live view.
func (h *Inbound) LiveView() bool { return h.Connected() }

// Flush waits for a server response after the pending subscriptions and publications.
func (h *Inbound) Flush(ctx context.Context) error {
	if _, bounded := ctx.Deadline(); !bounded {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, 5*time.Second)
		defer stop()
	}
	for {
		conn, changed, stopped := h.connection()
		if stopped != nil {
			return stopped
		}
		if conn != nil && conn.IsConnected() {
			return conn.FlushWithContext(ctx)
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (h *Inbound) connection() (*nats.Conn, <-chan struct{}, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conn, h.changed, h.stopped
}

func (h *Inbound) signal() {
	close(h.changed)
	h.changed = make(chan struct{})
}
