package sessionproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"cloud.google.com/go/cloudsqlconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"golang.org/x/oauth2"
	"google.golang.org/api/googleapi"
)

const (
	signinsPerRound   = 32
	loginEarlyRefresh = 10 * time.Minute
	minimumLoginLife  = 50 * time.Minute
)

// Set the margin on the impersonation library's own cache before its first use.
// Wrapping it in a second, independent cache would still return its old token.
func earlyLoginSource(source oauth2.TokenSource) oauth2.TokenSource {
	return oauth2.ReuseTokenSourceWithExpiry(nil, source, loginEarlyRefresh)
}

type connectorSettings struct {
	opts       []cloudsqlconn.Option
	api, login oauth2.TokenSource
}

func (s connectorSettings) options(login oauth2.TokenSource, lazy bool) []cloudsqlconn.Option {
	opts := make([]cloudsqlconn.Option, len(s.opts), len(s.opts)+2)
	copy(opts, s.opts)
	opts = append(opts, cloudsqlconn.WithIAMAuthNTokenSources(s.api, login))
	if lazy {
		opts = append(opts, cloudsqlconn.WithLazyRefresh())
	}
	return opts
}

func (s connectorSettings) newDialer(ctx context.Context, login oauth2.TokenSource, lazy bool) (Dialer, error) {
	d, err := cloudsqlconn.NewDialer(ctx, s.options(login, lazy)...)
	if err != nil {
		return nil, credentialError{operation: "build connector", cause: err}
	}
	return connectorDialer{dialer: d}, nil
}

// API error bodies can echo the login token, even through several wrapped errors.
// Keep the operation, cancellation, HTTP status and network error kind, not remote
// text. Unwrap preserves errors.Is/As without formatting the credential-bearing cause.
// The same rule applies to main-dialer errors, which Start and serve also report.
type credentialError struct {
	operation string
	cause     error
}

func (e credentialError) Error() string {
	kind := "credential or connection error"
	var api *googleapi.Error
	var retrieve *oauth2.RetrieveError
	var network net.Error
	switch {
	case errors.Is(e.cause, context.Canceled):
		kind = "context canceled"
	case errors.Is(e.cause, context.DeadlineExceeded):
		kind = "deadline exceeded"
	case errors.As(e.cause, &api):
		kind = fmt.Sprintf("HTTP %d", api.Code)
	case errors.As(e.cause, &retrieve) && retrieve.Response != nil:
		kind = fmt.Sprintf("HTTP %d", retrieve.Response.StatusCode)
	case errors.As(e.cause, &network) && network.Timeout():
		kind = "network timeout"
	case errors.Is(e.cause, io.EOF):
		kind = "EOF"
	}
	return e.operation + ": " + kind
}

func (e credentialError) Unwrap() error { return e.cause }

type roundTiming struct {
	round, attempt, retry time.Duration
}

type roundToken struct {
	token    oauth2.Token
	replaces time.Time
}

type signinRounds struct {
	startup  pgproto3.StartupMessage
	settings connectorSettings
	timing   roundTiming
	logf     func(string, ...any)
	mu       sync.Mutex
	last     oauth2.Token
	pending  []roundToken
	wake     chan struct{}
}

func newSigninRounds(user, database string, settings connectorSettings, timing *roundTiming, logf func(string, ...any)) *signinRounds {
	r := &signinRounds{
		startup: pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{
			"user": user, "database": database,
		}},
		settings: settings, logf: logf,
		timing: roundTiming{round: 2 * time.Minute, attempt: 10 * time.Second, retry: 100 * time.Millisecond},
		wake:   make(chan struct{}, 1),
	}
	if timing != nil {
		r.timing = *timing
	}
	return r
}

// Only acquiring the token is on the connector's path. No certificate request,
// round dial or PostgreSQL handshake runs while the token source is locked.
type roundLoginSource struct {
	source oauth2.TokenSource
	rounds *signinRounds
}

func (s *roundLoginSource) Token() (*oauth2.Token, error) {
	token, err := s.source.Token()
	if err != nil {
		return nil, credentialError{operation: "fetch login token", cause: err}
	}
	r := s.rounds
	r.mu.Lock()
	defer r.mu.Unlock()
	if token.AccessToken == r.last.AccessToken {
		return token, nil
	}
	r.pending = append(r.pending, roundToken{token: *token, replaces: r.last.Expiry})
	r.last = *token
	select {
	case r.wake <- struct{}{}:
	default:
	}
	return token, nil
}

func (r *signinRounds) run(ctx context.Context, instance string) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
		}
		for {
			r.mu.Lock()
			if len(r.pending) == 0 {
				r.mu.Unlock()
				break
			}
			token := r.pending[0]
			r.pending[0] = roundToken{}
			r.pending = r.pending[1:]
			r.mu.Unlock()
			r.round(ctx, instance, token)
		}
	}
}

func (r *signinRounds) round(parent context.Context, instance string, token roundToken) {
	started := time.Now()
	completed, failed := 0, 0
	first := ""
	failure := func(err error) {
		failed++
		if first == "" {
			first = err.Error()
		}
	}
	defer func() {
		result := "complete"
		if completed != signinsPerRound {
			result = "incomplete"
		}
		r.logf("sessionproxy: sign-in round instance=%s started=%s token_expiry=%s token_life=%s completed=%d failed=%d duration=%s result=%s first_error=%q",
			instance, started.UTC().Format(time.RFC3339Nano), token.token.Expiry.UTC().Format(time.RFC3339Nano), token.token.Expiry.Sub(started), completed, failed, time.Since(started), result, first)
	}()
	if token.token.Expiry.Sub(started) < minimumLoginLife {
		failure(errors.New("round token has less than 50 minutes remaining"))
		return
	}
	deadline := started.Add(r.timing.round)
	// Leave a margin even when the previous token's expiry bounds the round.
	if !token.replaces.IsZero() && token.replaces.Add(-time.Second).Before(deadline) {
		deadline = token.replaces.Add(-time.Second)
	}
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	if err := ctx.Err(); err != nil {
		failure(credentialError{operation: "round ended", cause: err})
		return
	}
	// This connector cannot use the main connector's previous certificate. Its
	// first, lazy refresh issues a certificate with this round's fixed token.
	dialer, err := r.settings.newDialer(ctx, oauth2.StaticTokenSource(&token.token), true)
	if err != nil {
		failure(err)
		return
	}
	defer func() { _ = dialer.Close() }()
	for completed < signinsPerRound && ctx.Err() == nil {
		attempt, stop := context.WithTimeout(ctx, r.timing.attempt)
		err := r.signin(attempt, dialer, instance)
		stop()
		if err == nil {
			completed++
			continue
		}
		failure(err)
		timer := time.NewTimer(r.timing.retry)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
	if completed < signinsPerRound && first == "" {
		failure(credentialError{operation: "round ended", cause: ctx.Err()})
	}
}

func (r *signinRounds) signin(ctx context.Context, dialer Dialer, instance string) error {
	conn, err := dialer.Dial(ctx, instance)
	if err != nil {
		return credentialError{operation: "round dial", cause: err}
	}
	defer conn.Close()
	// A socket deadline bounds a silent peer; cancellation closes it immediately,
	// rather than waiting for that deadline during Proxy.Close.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return credentialError{operation: "set startup deadline", cause: err}
		}
	}
	frontend := pgproto3.NewFrontend(conn, conn)
	frontend.Send(&r.startup)
	if err := frontend.Flush(); err != nil {
		return credentialError{operation: "send startup", cause: err}
	}
	authenticated := false
	for {
		message, err := frontend.Receive()
		if err != nil {
			return credentialError{operation: "receive startup", cause: err}
		}
		switch message.(type) {
		case *pgproto3.AuthenticationOk:
			if authenticated {
				return errors.New("duplicate AuthenticationOk during startup")
			}
			authenticated = true
		case *pgproto3.ReadyForQuery:
			if !authenticated {
				return errors.New("ReadyForQuery before AuthenticationOk")
			}
			frontend.Send(&pgproto3.Terminate{})
			if err := frontend.Flush(); err != nil {
				return credentialError{operation: "send Terminate", cause: err}
			}
			return nil
		case *pgproto3.ErrorResponse:
			// Never include server-controlled text: it can echo credentials.
			return errors.New("PostgreSQL ErrorResponse during startup")
		case *pgproto3.ParameterStatus, *pgproto3.BackendKeyData, *pgproto3.NoticeResponse:
			// Normal startup metadata does not complete authentication.
		default:
			return errors.New("unexpected PostgreSQL startup response")
		}
	}
}
