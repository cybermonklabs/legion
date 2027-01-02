// Package dispatchhttp is the Dispatch read client of the agent-host hooks: the same requests, deadlines,
// retries and failure texts as the plugins' DispatchClient, for the reads a hook makes.
package dispatchhttp

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

// Credential gives the headers that authorise one request.
type Credential interface {
	Headers(ctx context.Context, method, url, session string) (http.Header, error)
}

// StaleCredential is a credential that can drop a token Dispatch called no longer active, so that the
// next Headers call gets a new one.
type StaleCredential interface {
	Credential
	Stale()
}

// Options bound and name a client's reads.
type Options struct {
	Deadline     time.Duration
	UserAgent    string
	RetryNoRoute bool
	Held         *hookkit.Held
}

// Client reads one Dispatch.
type Client struct {
	base       string
	credential Credential
	options    Options
}

// New is a client of the Dispatch at baseURL.
func New(baseURL string, credential Credential, options Options) *Client {
	return &Client{base: baseURL, credential: credential, options: options}
}

// Answer is one read's body as JSON.parse gives it (hookkit.DecodeJS values), with the cut Dispatch
// named: AsOf from Dispatch-As-Of, and Absent from Dispatch-As-Of-Absent when AsOf is set.
type Answer struct {
	Value  any
	AsOf   *string
	Absent []string
}

// AnswersQuery is the query of a session answers read, sent in this field order.
type AnswersQuery struct {
	Since            *string
	MaxChars         int
	CommandOutcomes  bool
	TargetedComments bool
}

var errNotPorted = errors.New("the Dispatch read client is not ported yet")

// OpenAsks reads GET /api/v1/asks/open?author_session=<session>.
func (c *Client) OpenAsks(ctx context.Context, session string) (Answer, error) {
	return Answer{}, errNotPorted
}

// SessionAnswers reads GET /api/v1/agents/<session>/answers with q.
func (c *Client) SessionAnswers(ctx context.Context, session string, q AnswersQuery) (Answer, error) {
	return Answer{}, errNotPorted
}
