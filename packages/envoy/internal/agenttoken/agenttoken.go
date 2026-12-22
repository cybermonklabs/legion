// Package agenttoken admits a Dispatch agent token: it asks Dispatch who the token is at that
// moment, and answers the caller (the id of the token, the person it acts for and the projects it
// sees now) or why the token is refused. It is this module's one admission of an agent token, made
// a unit of its own so that another perimeter may reuse it as it is. The edge listener's request
// gate and socket recheck, the shared listener's hold of an edge-forwarded session and the NATS
// auth service's admission of an edge session's connection each call Admit.
//
// # Nothing is kept
//
// Every Admit is one GET <DispatchURL>/api/v1/whoami with the token as its bearer. No call takes
// another call's answer, whether the two run at once or one after the other, so a request that
// arrives after Dispatch revoked a token, or took a project off it, is never answered from an ask
// that began before that. A holder of an answer keeps it for AnswerLife at most (LiveAt): the one
// bound every holder obeys.
//
// # What is refused, and how
//
// Each refusal is a typed error, which errors.Is and errors.As read through any wrapping:
//
//   - ErrNotAgentToken: the bearer is not `dsp_` and 43 base64url characters. Dispatch is not
//     asked.
//   - ErrNotAccepted: Dispatch answered, and its answer is no person's agent token that sees a
//     project: a 401 or a 403, or a whoami answer whose kind is not `agent`, that names no owner or
//     no token id (the shared token's and a broker-issued token's answers), whose token id is not
//     one NATS subject token, that names a service, a session or a project scope (a
//     broker-issued token's), that holds the read scope (a read-only token's), or that sees no
//     project.
//   - *UnavailableError: Dispatch gave no answer about the token: the request failed, 5 s passed
//     with no whole answer, Dispatch answered any status but 200, 401 and 403 (a 5xx, a 429, a
//     redirect, any other 4xx), or a body that is not whoami's shape, a body with no projects field
//     among them. So no answer of a Dispatch older than the field is ever read as "no project". Its
//     RetryAfter is the wait Dispatch's Retry-After names, when it names one.
//
// A 403 is a refusal of the token as a 401 is: Dispatch answers it to a credential it will not
// serve the route, which is an answer about the token and lasts until the token changes. Any other
// 4xx is about the request, not the token (a Dispatch URL that names another server, a path a
// proxy does not serve, a rate limit), so it is Dispatch not answering about the token, as a 5xx
// is, and a holder keeps an admitted caller's state until the answer ages out (Caller.Live)
// rather than ending it on a fault of the deployment's.
//
// The token reaches no error's text: an error never quotes the bearer, and of Dispatch's body it
// quotes only a refusal's code of a code's shape and what encoding/json's error names of a body it
// cannot read (a character, a number, a JSON type), never a string the body holds, since a proxy
// in front of Dispatch could echo the request's Authorization header there. The package logs
// nothing and counts nothing, so it puts the token on no log line and in no metric label.
//
// It imports nothing of cmd/listener, internal/dispatch/store or pgx, and holds no state of a
// session, a stream or a NATS connection: an Admission is the URL, the HTTP client and the clock it
// was made with, and is safe for concurrent use.
package agenttoken

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/internal/serverwait"
)

// AnswerLife is how long a holder may act on one answer, from the moment its ask began
// (Caller.AskedAt): the edge's request gate and socket recheck, the shared listener's hold and its
// relay, and the NATS auth service each act on an answer only while LiveAt holds, and the auth
// service ends an edge session's user by AnswerEnds at the latest. Past it the holder asks again;
// a caller that Dispatch has since refused is then refused.
const AnswerLife = 40 * time.Second

// AnswerEnds is the moment an answer whose ask began at askedAt stops being one a holder may act
// on: askedAt + AnswerLife. Every holder that bounds something by an answer's life reads it here,
// a holder that stores only the ask's time (a session's record, a socket's last answer) included.
func AnswerEnds(askedAt time.Time) time.Time {
	return askedAt.Add(AnswerLife)
}

// LiveAt reports whether a holder may still act at now on an answer whose ask began at askedAt:
// now is before AnswerEnds(askedAt).
func LiveAt(askedAt, now time.Time) bool {
	return now.Before(AnswerEnds(askedAt))
}

// askTimeout bounds one ask of Dispatch, the dial and the read of the body included, on the
// Admission's clock: past it the ask is an UnavailableError.
const askTimeout = 5 * time.Second

// maxAnswerBytes caps the whoami body read from Dispatch. A body past it is an UnavailableError,
// never read in part.
const maxAnswerBytes = 1 << 20

// whoamiPath is the route every Admit asks, under Options.DispatchURL.
const whoamiPath = "/api/v1/whoami"

// The shape of a Dispatch agent token: the prefix and 43 base64url characters, the 32 random bytes
// Dispatch's mint encodes (internal/dispatch/api, newAgentToken).
const (
	agentTokenPrefix       = "dsp_"
	agentTokenSecretLength = 43
)

// scopeRead is the scope whoami names for a read-only token, the value of model.ScopeRead
// (internal/dispatch/model). It is not imported from there: the broker links this package, and
// internal/dispatch/model would add modules to the broker binary that its module list does not
// name (cmd/cipher, TestTheBrokerBinaryLinksItsListedModules).
const scopeRead = "read"

// ErrNotAgentToken is a bearer that is not a Dispatch agent token's shape, `dsp_` and 43 base64url
// characters. Dispatch is not asked about it.
var ErrNotAgentToken = errors.New("agenttoken: the bearer is not a Dispatch agent token (dsp_ and 43 base64url characters)")

// ErrNotAccepted is a token Dispatch answered about, whose answer is no person's agent token that
// sees a project now. The error that wraps it names why.
var ErrNotAccepted = errors.New("agenttoken: dispatch does not accept the token as a person's agent token that sees a project")

// UnavailableError is an ask that got no answer about the token from Dispatch. It is never a
// refusal of the token: the holder of an answer still acts on it while Caller.Live holds, and a
// caller with no answer is refused for now, to ask again later.
type UnavailableError struct {
	// RetryAfter is the wait Dispatch's Retry-After names on its answer (serverwait.Read), and
	// zero where it named none or gave no answer at all: the caller then chooses its own wait.
	RetryAfter time.Duration
	// reason names what failed in fixed words, with an answer's status where there was one, and
	// never a string of the request or of the answer.
	reason string
	// err is the failure under it, when there is one: the transport's, whose text names the URL
	// and never a header, the clock's deadline, or encoding/json's. Error prints it.
	err error
}

// Error names what failed, and the failure under it.
func (e *UnavailableError) Error() string {
	text := "agenttoken: dispatch gave no answer about the token: " + e.reason
	if e.err != nil {
		text += ": " + e.err.Error()
	}
	return text
}

// Unwrap is the failure under it, so errors.Is reads a deadline or a transport's error through it.
func (e *UnavailableError) Unwrap() error { return e.err }

// Options are what New makes an Admission of.
type Options struct {
	// DispatchURL is Dispatch's base URL, the one GET /api/v1/whoami is under, with or without a
	// trailing slash.
	DispatchURL string
	// HTTPClient sends each ask; nil is a client of the Admission's own, on a copy of
	// http.DefaultTransport that keeps idleConnsToDispatch idle connections to Dispatch. A test
	// gives a client of a transport of its own
	// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
	HTTPClient *http.Client
	// Clock is what each ask's start (Caller.AskedAt) is read from and its 5 s bound armed on; nil
	// is clock.Real().
	Clock clock.Clock
}

// Admission asks Dispatch about agent tokens. It keeps no answer.
type Admission struct {
	whoami string
	client *http.Client
	clock  clock.Clock
}

// idleConnsToDispatch is how many idle connections the Admission's own client keeps to Dispatch,
// where http.DefaultTransport keeps two to a host: every ask of a listener's gate, its sockets'
// rechecks and the auth service's connects goes to that one host, and past two at once each would
// otherwise dial, and shake hands, anew.
const idleConnsToDispatch = 64

// New is an Admission of the Dispatch at o.DispatchURL. It sends on a copy of o.HTTPClient that
// follows no redirect (redirects.Refused), so every Admit is exactly one request, to DispatchURL's
// whoami, and the token is sent nowhere else: a redirect is an answer that is not whoami's
// (UnavailableError).
func New(o Options) *Admission {
	client := o.HTTPClient
	if client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.MaxIdleConnsPerHost = idleConnsToDispatch
		client = &http.Client{Transport: transport}
	}
	c := o.Clock
	if c == nil {
		c = clock.Real()
	}
	return &Admission{whoami: strings.TrimRight(o.DispatchURL, "/") + whoamiPath, client: redirects.Refused(client), clock: c}
}

// Caller is who Dispatch answered an agent token is, at AskedAt.
type Caller struct {
	// TokenID is the id of the token's row in Dispatch (whoami's token_id), never the token nor
	// anything derived from it, and one NATS subject token (bus.SubjectToken): no `.`, `*`, `>`,
	// white space or control character, and not empty.
	TokenID string
	// Owner is the login of the person the token acts for, in lower case.
	Owner string
	// Projects is the key of each project the token sees now, as Dispatch answered them, sorted,
	// each once and each one NATS subject token; never empty.
	Projects []string
	// AskedAt is the moment the ask began, read from the Admission's clock before the request was
	// sent: an answer is no newer than that.
	AskedAt time.Time
}

// Live reports whether a holder may still act on c at now (LiveAt of c.AskedAt).
func (c Caller) Live(now time.Time) bool {
	return LiveAt(c.AskedAt, now)
}

// Admit asks Dispatch who raw is now, in one GET of whoami with raw as its bearer, and answers the
// Caller it names, or a refusal (ErrNotAgentToken, ErrNotAccepted, *UnavailableError: the package
// doc says which is which). The ask ends at ctx's end or 5 s after it began, whichever is first.
func (a *Admission) Admit(ctx context.Context, raw string) (Caller, error) {
	if !agentTokenShape(raw) {
		return Caller{}, ErrNotAgentToken
	}
	askedAt := a.clock.Now()
	ctx, cancel := a.clock.WithTimeout(ctx, askTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.whoami, nil)
	if err != nil {
		return Caller{}, &UnavailableError{reason: "the request to Dispatch could not be made", err: err}
	}
	request.Header.Set("Authorization", "Bearer "+raw)
	request.Header.Set("Accept", "application/json")
	response, err := a.client.Do(request)
	if err != nil {
		return Caller{}, &UnavailableError{reason: "the request to Dispatch failed", err: err}
	}
	defer response.Body.Close()
	switch status := response.StatusCode; {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		// The status decides: a body cut short only leaves the error without its code.
		code, _ := io.ReadAll(io.LimitReader(response.Body, maxAnswerBytes))
		return Caller{}, fmt.Errorf("%w: dispatch answered %d%s", ErrNotAccepted, status, refusalCode(code))
	case status != http.StatusOK:
		// Read what a bounded body holds, so the connection goes back to the pool rather than
		// closing while Dispatch is overloaded or down.
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxAnswerBytes))
		wait, _ := serverwait.Read(response.Header, a.clock.Now())
		return Caller{}, &UnavailableError{RetryAfter: wait, reason: fmt.Sprintf("dispatch answered %d", status)}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxAnswerBytes+1))
	if err != nil {
		return Caller{}, &UnavailableError{reason: "dispatch's answer was cut short", err: err}
	}
	if len(body) > maxAnswerBytes {
		return Caller{}, &UnavailableError{reason: fmt.Sprintf("dispatch's answer is over %d bytes", maxAnswerBytes)}
	}
	return readAnswer(body, askedAt)
}

// whoamiAnswer is the part of whoami's body (internal/dispatch/api, whoamiAgent) an admission
// reads. Each field that may be null or left out is a pointer, so null and left out read apart from
// an empty value where that matters: projects null or left out is no answer, projects [] sees
// nothing. Every other field of the body is passed over, so a field Dispatch adds changes nothing.
type whoamiAnswer struct {
	Kind         string    `json:"kind"`
	Owner        *string   `json:"owner"`
	TokenID      *string   `json:"token_id"`
	Service      *string   `json:"service"`
	Session      *string   `json:"session"`
	ProjectScope *string   `json:"project_scope"`
	Scopes       []string  `json:"scopes"`
	Projects     *[]string `json:"projects"`
}

// readAnswer is the Caller a 200's body names, asked at askedAt: an UnavailableError for a body
// that is not whoami's shape, and ErrNotAccepted, naming why, for one that is no person's agent
// token that sees a project. The shape is read first, so a body with no projects field is never
// read as a token that sees none.
func readAnswer(body []byte, askedAt time.Time) (Caller, error) {
	var answer whoamiAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return Caller{}, &UnavailableError{reason: "dispatch's answer is not whoami's shape", err: err}
	}
	if answer.Projects == nil {
		return Caller{}, &UnavailableError{reason: "dispatch's answer names no projects field, as a Dispatch older than the field answers"}
	}
	projects := slices.Clone(*answer.Projects)
	if slices.ContainsFunc(projects, func(key string) bool { return !bus.SubjectToken(key) }) {
		return Caller{}, &UnavailableError{reason: "dispatch's answer names a project key that is not one NATS subject token"}
	}
	slices.Sort(projects)
	projects = slices.Compact(projects)
	if reason := refusal(answer, projects); reason != "" {
		return Caller{}, fmt.Errorf("%w: %s", ErrNotAccepted, reason)
	}
	return Caller{TokenID: *answer.TokenID, Owner: strings.ToLower(*answer.Owner), Projects: projects, AskedAt: askedAt}, nil
}

// refusal is why answer, whose projects are projects, is no person's agent token that sees a
// project now, and empty when it is one.
func refusal(answer whoamiAnswer, projects []string) string {
	switch {
	case answer.Kind != "agent":
		return "the answer is not an agent's"
	case answer.Owner == nil || *answer.Owner == "":
		return "the answer names no person"
	case answer.TokenID == nil:
		return "the answer names no personal token (token_id is null)"
	case !bus.SubjectToken(*answer.TokenID):
		return "the answer's token_id is not one NATS subject token"
	case answer.Service != nil:
		return "the answer names a service"
	case answer.Session != nil:
		return "the answer names a session, as a broker-issued token's does"
	case answer.ProjectScope != nil:
		return "the answer names a project scope, as a broker-issued token's does"
	case slices.Contains(answer.Scopes, scopeRead):
		return "the token is read-only"
	case len(projects) == 0:
		return "the token sees no project"
	}
	return ""
}

// agentTokenShape reports whether raw is `dsp_` and 43 base64url characters.
func agentTokenShape(raw string) bool {
	secret, found := strings.CutPrefix(raw, agentTokenPrefix)
	if !found || len(secret) != agentTokenSecretLength {
		return false
	}
	for i := range len(secret) {
		switch c := secret[i]; {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// refusalCode is the code a refusal's body names, as ` <CODE>` for the error to add after the
// status, and empty for a body that names none or names something that is not a code's shape:
// capital letters, digits and underscores, at most 64 of them. Anything else of the body is never
// quoted, since a proxy in front of Dispatch could write anything there, the request's own
// Authorization header among it.
func refusalCode(body []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(body, &refusal) != nil || refusal.Code == "" || len(refusal.Code) > 64 {
		return ""
	}
	for i := range len(refusal.Code) {
		switch c := refusal.Code[i]; {
		case 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '_':
		default:
			return ""
		}
	}
	return " " + refusal.Code
}
