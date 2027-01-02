package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/http2"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/tunnel"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// linkOpener opens one link to the harness: *tunnel.Client.
type linkOpener interface {
	Open(ctx context.Context, link string, incarnation uuid.UUID) (net.Conn, error)
}

type tunnelOpener struct{ c *tunnel.Client }

func (o tunnelOpener) Open(ctx context.Context, link string, incarnation uuid.UUID) (net.Conn, error) {
	conn, err := o.c.Open(ctx, link, incarnation)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

// logLink is the transport of the pod's log client: one HTTP/2 connection over a log link, opened
// again when it can take no more requests. It opens unregistered until the registration succeeds,
// and afterwards resumes that registration's incarnation.
type logLink struct {
	opener linkOpener

	mu          sync.Mutex
	incarnation uuid.UUID
	cc          *http2.ClientConn
}

var _ http.RoundTripper = (*logLink)(nil)

func (l *logLink) RoundTrip(req *http.Request) (*http.Response, error) {
	cc, err := l.conn(req.Context())
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	resp, err := cc.RoundTrip(req)
	if err != nil {
		l.drop(cc)
	}
	return resp, err
}

// conn answers the open connection, or opens a link when there is none that can take a request.
func (l *logLink) conn(ctx context.Context) (*http2.ClientConn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cc != nil && l.cc.CanTakeNewRequest() {
		return l.cc, nil
	}
	if l.cc != nil {
		_ = l.cc.Close()
		l.cc = nil
	}
	conn, err := l.opener.Open(ctx, tunnel.LinkLog, l.incarnation)
	if err != nil {
		return nil, err
	}
	cc, err := (&http2.Transport{}).NewClientConn(conn)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("start HTTP/2 on the log link: %w", err)
	}
	l.cc = cc
	return cc, nil
}

func (l *logLink) drop(cc *http2.ClientConn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cc == cc {
		_ = l.cc.Close()
		l.cc = nil
	}
}

// resume makes every later link resume incarnation.
func (l *logLink) resume(incarnation uuid.UUID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.incarnation = incarnation
}

func (l *logLink) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cc != nil {
		_ = l.cc.Close()
		l.cc = nil
	}
}

// podRegistrar registers the pod's executor on its log link. It is the one writer of the
// container's termination message: each registration appends its incarnation there first and does
// not register when that fails, so the pod's final status names every incarnation that could have
// run in it. The mutex keeps the check of the file's room and the registration together, so
// registrations one after another never pass the file's bound.
type podRegistrar struct {
	link        *logLink
	log         *tunnel.LogClient
	terminate   func(incarnation uuid.UUID) error
	prepared    *executor.Prepared
	executorID  string
	mu          sync.Mutex
	registered  bool
	credential  sessionlog.ExecutorCredential
	backoffBase time.Duration
	backoffMax  time.Duration
	logger      *slog.Logger
}

// errTerminationMessage marks a registration refused because its incarnation could not be written
// to the termination message first.
var errTerminationMessage = errors.New("the incarnation could not be written to the termination message, so it is not registered")

// registerOnce makes one attempt: a fresh incarnation, its line in the termination message, then
// the registration.
func (r *podRegistrar) registerOnce(ctx context.Context) (sessionlog.ExecutorCredential, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.registered {
		return r.credential, nil
	}
	// The link is opened before an incarnation is chosen, so a harness that cannot be reached
	// spends no line of the termination message.
	if _, err := r.link.conn(ctx); err != nil {
		return sessionlog.ExecutorCredential{}, err
	}
	registration := r.prepared.Registration()
	if err := r.terminate(registration.Incarnation); err != nil {
		return sessionlog.ExecutorCredential{}, fmt.Errorf("%w: %w", errTerminationMessage, err)
	}
	credential, err := r.log.Register(ctx, registration)
	if err != nil {
		return sessionlog.ExecutorCredential{}, err
	}
	if credential.ExecutorID != r.executorID || credential.Incarnation != registration.Incarnation {
		return sessionlog.ExecutorCredential{}, fmt.Errorf("the harness registered executor %q at incarnation %s, not %q at %s, the one the termination message names",
			credential.ExecutorID, credential.Incarnation, r.executorID, registration.Incarnation)
	}
	r.link.resume(credential.Incarnation)
	r.registered, r.credential = true, credential
	return credential, nil
}

// register tries until one registration succeeds, ctx ends, or the harness's answer says no later
// attempt can succeed.
func (r *podRegistrar) register(ctx context.Context) (sessionlog.ExecutorCredential, error) {
	wait := r.backoffBase
	for {
		credential, err := r.registerOnce(ctx)
		if err == nil {
			return credential, nil
		}
		if final(err) || errors.Is(err, errTerminationMessage) || ctx.Err() != nil {
			return sessionlog.ExecutorCredential{}, err
		}
		r.logger.Warn("the executor's registration failed; trying again", "error", err, "after", wait)
		select {
		case <-ctx.Done():
			return sessionlog.ExecutorCredential{}, ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, r.backoffMax)
	}
}

// final reports an answer after which no attempt of this process can succeed: the harness says
// this pod is not the claim's current one, the key's enrolment belongs to another key, the link or
// the registration is malformed, the broker refused the proof, or this build cannot sign.
func final(err error) bool {
	var refusal *tunnel.Refusal
	if errors.As(err, &refusal) {
		switch refusal.Code {
		case tunnel.CodeStale, tunnel.CodePod, tunnel.CodeEnrolled, tunnel.CodeMalformed, tunnel.CodeProof:
			return true
		}
	}
	return errors.Is(err, sessionlog.ErrBadRegistration) || errors.Is(err, errNoSigner)
}

// serveLinks keeps one serve link open for the registered incarnation and serves the executor
// protocol on it, opening it again with backoff when it ends. It returns when ctx ends, or with
// the refusal that says the incarnation may no longer serve.
func serveLinks(ctx context.Context, opener linkOpener, incarnation uuid.UUID, handler http.Handler, base, most time.Duration, logger *slog.Logger) error {
	wait := base
	for ctx.Err() == nil {
		conn, err := opener.Open(ctx, tunnel.LinkServe, incarnation)
		if err == nil {
			wait = base
			served := make(chan struct{})
			stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
			go func() {
				defer close(served)
				(&http2.Server{}).ServeConn(conn, &http2.ServeConnOpts{Context: ctx, Handler: handler})
			}()
			<-served
			stop()
			_ = conn.Close()
			if ctx.Err() != nil {
				return nil
			}
			logger.Warn("the serve link ended; opening it again", "after", wait)
		} else {
			var refusal *tunnel.Refusal
			if errors.As(err, &refusal) && (refusal.Code == tunnel.CodeStale || refusal.Code == tunnel.CodePod || refusal.Code == tunnel.CodeIncarnation) {
				return fmt.Errorf("the harness refused the serve link of incarnation %s: %w", incarnation, err)
			}
			if final(err) {
				return err
			}
			if ctx.Err() != nil {
				return nil
			}
			logger.Warn("the serve link could not open; trying again", "error", err, "after", wait)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		wait = min(2*wait, most)
	}
	return nil
}

// readiness is what /readyz answers: ready from the first registration on, until the executor is
// lost. A harness link that is down does not make the pod unready: the executor still holds its
// tools, and the kubelet restarting it would end them.
type readiness struct {
	mu   sync.Mutex
	lost <-chan struct{}
}

// registered makes the pod ready until lost closes.
func (r *readiness) registered(lost <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lost = lost
}

func (r *readiness) ready() bool {
	r.mu.Lock()
	lost := r.lost
	r.mu.Unlock()
	if lost == nil {
		return false
	}
	select {
	case <-lost:
		return false
	default:
		return true
	}
}

func (r *readiness) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path != "/readyz" || (req.Method != http.MethodGet && req.Method != http.MethodHead) {
		http.NotFound(w, req)
		return
	}
	if !r.ready() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// serveReadiness serves r on ln until ctx ends.
func serveReadiness(ctx context.Context, ln net.Listener, r *readiness) func() {
	srv := &http.Server{Handler: r, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return func() {
		bound, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(bound); err != nil {
			_ = srv.Close()
		}
	}
}

// placeholderToken is the token a prepared executor carries before it registers. The executor's
// config needs one to be prepared; the harness issues the token the executor serves with, which
// New takes from the credential.
func placeholderToken() string { return rand.Text() }
