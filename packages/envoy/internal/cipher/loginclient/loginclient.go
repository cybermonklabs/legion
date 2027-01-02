// Package loginclient asks the program that answers the NATS hub in the broker's place for the mail paths and the lists
// of projects of sessions. Its answers are those of the stores behind that program.
package loginclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"syscall"

	"github.com/sjawhar/envoy/internal/cipher/loginwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
)

const (
	askTell    = "tell"
	askStored  = "stored"
	askServes  = "serves"
	askDiffers = "differs"

	answered = "answered"
	refused  = "refused"
	failed   = "failed"
	left     = "left"

	sendableAgain = "Idempotency-Key"
)

// Client asks the program, and bounds no question: its caller's context does.
type Client struct {
	address  string
	account  ciphertoken.Account
	http     *http.Client
	requests *metrics.FixedCounter
	log      *slog.Logger
	failing  atomic.Bool
}

// New is a Client that asks the program at address with the token of account. A nil client is one with
// ciphertoken.NewTransport.
func New(address string, account ciphertoken.Account, client *http.Client, registry *metrics.Registry, log *slog.Logger) *Client {
	if client == nil {
		client = &http.Client{Transport: ciphertoken.NewTransport()}
	}
	return &Client{
		address: address, account: account, http: redirects.Refused(client), log: log,
		requests: registry.NewFixedCounter("broker_nats_login_requests_total",
			"Questions of the broker to the program that answers the NATS hub in its place, by ask (tell: a token's mail path, stored: a session's stored path, "+
				"serves: the same for a listener that is about to serve the session, differs: the session's list of projects) and outcome (answered, "+
				"refused: another status than 200, failed: no answer that can be read, left: whoever needed the answer went away).",
			metrics.Label{Name: "ask", Values: []string{askTell, askStored, askServes, askDiffers}},
			metrics.Label{Name: "outcome", Values: []string{answered, refused, failed, left}}),
	}
}

// Tell is sessionpath.Store.Tell at the program.
func (c *Client) Tell(ctx context.Context, r sessionpath.TokenRequest) (sessionpath.Told, error) {
	told, err := ask[loginwire.Told](ctx, c, askTell, loginwire.TellPath, loginwire.TokenRequest(r))
	return sessionpath.Told(told), err
}

// Stored is sessionpath.Store.Stored at the program.
func (c *Client) Stored(ctx context.Context, l sessionpath.Login) (sessionpath.Standing, error) {
	standing, err := ask[loginwire.Standing](ctx, c, askStored, loginwire.StoredPath, loginwire.LoginOf(l, false))
	return sessionpath.Standing(standing), err
}

// Serves is sessionpath.Store.Serves at the program.
func (c *Client) Serves(ctx context.Context, l sessionpath.Login) (sessionpath.Standing, error) {
	standing, err := ask[loginwire.Standing](ctx, c, askServes, loginwire.StoredPath, loginwire.LoginOf(l, true))
	return sessionpath.Standing(standing), err
}

// ListDiffers is sessionlist.Store.Differs at the program.
func (c *Client) ListDiffers(ctx context.Context, session string, list sessionlist.List) ([]string, error) {
	parts, err := ask[loginwire.Parts](ctx, c, askDiffers, loginwire.DiffersPath, loginwire.ListOf(session, list))
	return parts.Differs, err
}

func ask[A any](ctx context.Context, c *Client, name, path string, question any) (A, error) {
	var got loginwire.Answered[A]
	outcome, err := c.read(ctx, path, question, &got)
	if err == nil && got.Answer == nil {
		outcome, err = failed, errors.New("its answer has no member answer, so it comes from another server")
	}
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		outcome = left
	}
	c.requests.Inc(name, outcome)
	if outcome != left {
		c.logChange(err)
	}
	if err != nil {
		var none A
		return none, fmt.Errorf("loginclient: ask the program that answers the NATS hub: %w", err)
	}
	return *got.Answer, nil
}

func (c *Client) read(ctx context.Context, path string, question, into any) (outcome string, err error) {
	body, err := json.Marshal(question)
	if err != nil {
		return failed, err
	}
	token, err := c.account.Read()
	if err != nil {
		return failed, err
	}
	response, err := c.send(ctx, path, token, body)
	if err != nil {
		return failed, redact.Error(err, c.address)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, loginwire.MaxBytes))
	if err != nil {
		return failed, fmt.Errorf("read its answer: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		var refusal loginwire.Refusal
		_ = json.Unmarshal(answer, &refusal)
		return refused, fmt.Errorf("it answered %d %s %s", response.StatusCode, refusal.Code, refusal.Error)
	}
	if err := json.Unmarshal(answer, into); err != nil {
		return failed, fmt.Errorf("decode its answer: %w", err)
	}
	return answered, nil
}

func (c *Client) send(ctx context.Context, path, token string, body []byte) (*http.Response, error) {
	for again := false; ; again = true {
		request, err := http.NewRequestWithContext(context.WithoutCancel(ctx), http.MethodPost, c.address+path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header[sendableAgain] = nil
		response, err := c.http.Do(request)
		if again || !errors.Is(err, syscall.ECONNREFUSED) {
			return response, err
		}
	}
}

func (c *Client) logChange(err error) {
	switch {
	case err != nil && !c.failing.Swap(true):
		c.log.Error("broker: the program that answers the NATS hub does not say which mail path a session has, so tokens name none until it does", "error", err)
	case err == nil && c.failing.Swap(false):
		c.log.Info("broker: the program that answers the NATS hub says again which mail path a session has")
	}
}
