// Package relay connects an agent host to its listener's WebSocket relay.
package relay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoysettings"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	subprotocol    = "envoy-relay.v1"
	liveViewHeader = "Envoy-Relay-Live-View"
	deliverySID    = 1
	handshakeLimit = 20 * time.Second
	operationLimit = 20 * time.Second
	pingInterval   = 10 * time.Second
	pongLimit      = 2 * pingInterval
	stableAfter    = time.Minute
	maxFrameBytes  = 2 << 20
	drainLimit     = time.Second
	closeGrace     = 500 * time.Millisecond
)

// ErrDisconnected reports that no socket was available to publish on.
var ErrDisconnected = errors.New("the listener relay is disconnected")

// Relay implements the agent host's inbound transport for one broker session.
type Relay struct {
	url         string
	delivery    string
	liveSubject string
	broker      *cipherclient.Client
	http        *http.Client
	clock       clock.Clock
	queue       *frameQueue
	operations  chan struct{}
	wanted      atomic.Bool

	mu      sync.Mutex
	socket  *socket
	changed chan struct{}
	started bool
	ended   bool
	failure error
}

var _ abi.Inbound = (*Relay)(nil)

// DeliverySubject is the only subscription that the listener grants this session.
func DeliverySubject(session string) string { return "notifications.envoy.deliver." + session }

// New uses the configured listener and broker client for session. The caller supplies the session's
// broker client even when its other HTTP calls use a separate credential.
func New(settings envoysettings.Settings, session string, broker *cipherclient.Client) (*Relay, error) {
	if broker == nil || broker.Key() == nil {
		return nil, &CredentialError{BearerSource: settings.BearerSource}
	}
	if !native.ValidSubjectToken(session) {
		return nil, errors.New("the relay needs a session ID that is one subject token")
	}
	base, err := url.Parse(settings.URL)
	if err != nil || base.Hostname() == "" || base.User != nil || base.ForceQuery || base.RawQuery != "" || base.Fragment != "" ||
		(base.Scheme != "http" && base.Scheme != "https") {
		return nil, errors.New("the relay needs an HTTP or HTTPS listener URL without credentials, query, or fragment")
	}
	if base.Scheme == "http" && !cipheraddr.ThisMachine(base.Hostname()) {
		return nil, errors.New("the relay needs HTTPS for a listener outside this machine")
	}
	target := base.JoinPath("v1", "sessions", url.PathEscape(session), "relay")
	client := redirects.Refused(&http.Client{Transport: cipherclient.NewDPoPTransport(broker.Key(), http.DefaultTransport)})
	return &Relay{
		url: target.String(), delivery: DeliverySubject(session), liveSubject: "agentstream." + session + ".frames",
		broker: broker, http: client, clock: clock.Real(),
		queue: newFrameQueue(), operations: make(chan struct{}, 1), changed: make(chan struct{}),
	}, nil
}

// Run opens the relay and restores its subscription after each interruption until ctx ends.
// Run owns the relay for its lifetime and closes Frames when it returns. When ctx ends, it takes
// back the delivery subscription, waits up to a second for the listener to answer, and closes the
// socket with 1000.
func (r *Relay) Run(ctx context.Context) error {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return errors.New("the listener relay has already run")
	}
	r.started = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.ended, r.failure = true, ctx.Err()
		r.signal()
		r.mu.Unlock()
		r.queue.close()
	}()

	var retry reconnect
	for ctx.Err() == nil {
		err := r.connect(ctx, &retry)
		if ctx.Err() != nil {
			break
		}
		r.mu.Lock()
		r.failure = err
		r.mu.Unlock()
		timer := r.clock.NewTimer(retry.delay(err))
		select {
		case <-timer.C():
		case <-ctx.Done():
			timer.Stop()
		}
	}
	return ctx.Err()
}

func (r *Relay) connect(ctx context.Context, retry *reconnect) error {
	trade, stopTrade := r.clock.WithTimeout(ctx, handshakeLimit)
	token, err := r.broker.Token(trade)
	stopTrade()
	if err != nil {
		return &tradeError{err}
	}
	upgrade, stopUpgrade := r.clock.WithTimeout(ctx, handshakeLimit)
	conn, response, err := websocket.Dial(upgrade, r.url, &websocket.DialOptions{
		HTTPClient:   r.http,
		HTTPHeader:   http.Header{"Authorization": {"DPoP " + token.AccessToken}},
		Subprotocols: []string{subprotocol},
	})
	late := ctx.Err() == nil && errors.Is(upgrade.Err(), context.DeadlineExceeded)
	stopUpgrade()
	if err != nil {
		if response == nil {
			if late {
				return fmt.Errorf("the listener relay did not answer the WebSocket upgrade within %s: %w", handshakeLimit, err)
			}
			return err
		}
		if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
			r.broker.Drop(token)
		}
		refused := &UpgradeError{Status: response.StatusCode}
		if response.StatusCode == http.StatusUnauthorized && uncodedRefusal(response) {
			refused.ProvedFor = r.url
		}
		return refused
	}
	if conn.Subprotocol() != subprotocol {
		_ = conn.CloseNow()
		return errors.New("the listener relay did not negotiate envoy-relay.v1")
	}
	opened := r.clock.Now()
	retry.opened()
	s := newSocket(context.WithoutCancel(ctx), conn, response.Header.Get(liveViewHeader) == "true")
	err = r.serve(ctx, s)
	if r.clock.Now().Sub(opened) >= stableAfter {
		retry.reset()
	}
	var closed *CloseError
	if errors.As(err, &closed) && (closed.Code == closeExpired || closed.Code == closeRefused) {
		r.broker.Drop(token)
	}
	return err
}

func (r *Relay) serve(run context.Context, s *socket) (err error) {
	if err := r.acquire(run); err != nil {
		_ = s.conn.CloseNow()
		return err
	}
	r.mu.Lock()
	r.socket, r.failure = s, nil
	r.signal()
	r.mu.Unlock()

	read := make(chan struct{})
	go func() {
		defer close(read)
		s.cancel(s.read(r))
	}()
	defer func() {
		s.cancel(err)
		r.mu.Lock()
		r.socket, r.failure = nil, context.Cause(s.ctx)
		r.signal()
		r.mu.Unlock()
		_ = s.conn.CloseNow()
		<-read
	}()
	if r.wanted.Load() {
		ctx, cancel := context.WithTimeout(run, operationLimit)
		err = s.sendWithin(ctx, request{Op: "sub", SID: deliverySID, Subject: r.delivery})
		cancel()
		if _, refused := errors.AsType[*RefusalError](err); refused {
			r.wanted.Store(false)
			err = nil
		}
	}
	if err == nil {
		s.ready.Store(true)
	}
	r.release()
	if err != nil {
		return err
	}
	ticks := r.clock.NewTimer(pingInterval)
	defer ticks.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return context.Cause(s.ctx)
		case <-run.Done():
			r.drain(s)
			return run.Err()
		case <-ticks.C():
			ticks.Reset(pingInterval)
			ctx, cancel := r.clock.WithTimeout(s.ctx, pongLimit)
			unwatch := context.AfterFunc(run, cancel)
			err := s.ping(ctx)
			unanswered := ctx.Err() != nil && s.ctx.Err() == nil && run.Err() == nil
			unwatch()
			cancel()
			switch {
			case run.Err() != nil && s.ctx.Err() == nil:
				r.drain(s)
				return run.Err()
			case unanswered:
				return &CloseError{Code: int(websocket.StatusAbnormalClosure), Reason: "no pong within 20 s"}
			case err != nil:
				return err
			}
		}
	}
}

func (r *Relay) drain(s *socket) {
	ctx, cancel := context.WithTimeout(s.ctx, drainLimit)
	defer cancel()
	if r.acquire(ctx) == nil {
		if data, err := encode(request{Op: "unsub", SID: deliverySID, Subject: r.delivery}); err == nil && r.wanted.Load() {
			_ = s.conn.Write(ctx, websocket.MessageText, data)
		}
		_ = s.ping(ctx)
		r.release()
	}
	s.closeWithin(websocket.StatusNormalClosure, "the session closed its relay socket", closeGrace)
}

// Subscribe asks the listener for a subject and retains the session's subscription across reconnects.
func (r *Relay) Subscribe(subject string) error {
	ctx, cancel := context.WithTimeout(context.Background(), operationLimit)
	defer cancel()
	if err := r.acquire(ctx); err != nil {
		return err
	}
	defer r.release()
	s, err := r.current()
	if err != nil && r.stopped() {
		return err
	}
	if subject == r.delivery && r.wanted.Load() {
		return nil
	}
	if subject != r.delivery {
		if s == nil {
			return &RefusalError{Code: "subject_not_granted", Subject: subject}
		}
		return s.send(request{Op: "sub", SID: deliverySID + 1, Subject: subject})
	}
	r.wanted.Store(true)
	if s == nil {
		return nil
	}
	err = s.send(request{Op: "sub", SID: deliverySID, Subject: subject})
	if _, refused := errors.AsType[*RefusalError](err); refused {
		r.wanted.Store(false)
	}
	return err
}

// Unsubscribe removes the delivery subscription and prevents restoring it after a reconnect.
func (r *Relay) Unsubscribe(subject string) error {
	ctx, cancel := context.WithTimeout(context.Background(), operationLimit)
	defer cancel()
	if err := r.acquire(ctx); err != nil {
		return err
	}
	defer r.release()
	if subject != r.delivery || !r.wanted.Swap(false) {
		return nil
	}
	s, _ := r.current()
	if s == nil {
		return nil
	}
	return s.send(request{Op: "unsub", SID: deliverySID, Subject: subject})
}

// Publish writes on the current socket and returns the listener's refusal, if any.
// The matching pong lets the caller distinguish a silent success from a refusal without a request ID.
// An older listener gets no live-view frame, including when it replaced a listener that served the grant.
func (r *Relay) Publish(subject string, data []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), operationLimit)
	defer cancel()
	if err := r.acquire(ctx); err != nil {
		return err
	}
	defer r.release()
	s, err := r.current()
	if err != nil {
		return err
	}
	if subject == r.liveSubject && !s.liveView {
		return &RefusalError{Code: "publish_not_granted", Subject: subject}
	}
	return s.send(request{Op: "pub", Subject: subject, Data: data})
}

// Frames receives messages forwarded by the listener after Subscribe. A queue with no limit feeds
// it, so a slow reader never ends the socket; the listener's in-flight limit bounds the queue.
// Frames it has not handed over when Run returns are dropped, and the listener sends them again.
func (r *Relay) Frames() <-chan abi.Frame { return r.queue.out }

// Connected reports whether the relay has an open, negotiated WebSocket on which the saved
// delivery subscription is sent.
func (r *Relay) Connected() bool {
	s, _ := r.current()
	return s != nil && s.ready.Load()
}

// LiveView reports whether the current socket's upgrade granted live-view publication.
func (r *Relay) LiveView() bool {
	s, _ := r.current()
	return s != nil && s.liveView
}

// Flush waits for a pong on the socket it selected, after all preceding operations.
func (r *Relay) Flush(ctx context.Context) error {
	for {
		r.mu.Lock()
		s, changed, ended, err := r.socket, r.changed, r.ended, r.failure
		r.mu.Unlock()
		if s != nil && s.ctx.Err() == nil {
			if err := r.acquire(ctx); err != nil {
				return err
			}
			defer r.release()
			return s.ping(ctx)
		}
		if ended {
			return err
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (r *Relay) current() (*socket, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.socket != nil {
		if cause := context.Cause(r.socket.ctx); cause != nil {
			return nil, cause
		}
		return r.socket, nil
	}
	if r.failure != nil {
		return nil, r.failure
	}
	return nil, ErrDisconnected
}

func (r *Relay) stopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ended
}

func (r *Relay) signal() {
	close(r.changed)
	r.changed = make(chan struct{})
}

func (r *Relay) acquire(ctx context.Context) error {
	select {
	case r.operations <- struct{}{}:
		if err := ctx.Err(); err != nil {
			r.release()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Relay) release() { <-r.operations }
