// Package brokercall is the broker's session routes as a client calls them: a thin HTTP client of
// the routes the broker's HTTP API reference (https://cybermonklabs.github.io/legion/broker/reference/api/)
// defines, each signed per call through a Signer, producing exactly the Proof header
// internal/cipher/proof.Verifier expects. CreateRequest additionally needs a signed
// credential-request object (record.Sign) embedded in its body, since the broker carries
// authorization_details and reason inside that signed object rather than as plain top-level JSON
// fields; building it is also a Signer responsibility (Signer.SignRequestObject), since a machine
// session's key never leaves agent-secrets-helper.
//
// The request and release calls (CreateRequest, GetRequest, GrantValues with its AirlockRelease,
// RevokeGrant), the session's own read (Self), its renewal (RenewEnrollment), a pod's enrolment
// (TokenLogin, CreatePodEnrollment) and the Signer they take are agent-secrets's (cmd/cipher) and,
// through the public cipherclient package, any service's: Grant asks for a grant of one profile
// entry, waits for its decision and releases it, and AirlockTransport sends through the airlock's
// proxy with its CA and placeholder, as webhook intake's processor does (R13 of
// dispatch://INFRA-8421). Every method that a command may need to print verbatim under --json
// (request, status, self) returns both its decoded result and the exact raw response bytes, so no
// command re-marshals a Go struct in place of the wire body.
//
// It lives apart from internal/cipherclient's token client because it links the broker's request
// object and proof (internal/cipher/record, internal/cipher/proof), which the token client's
// callers, the receiver of webhook intake among them, must not link.
package brokercall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/serverwait"
)

// Client is one broker's session routes, called over one HTTP client.
type Client struct {
	base cipheraddr.Address
	http *http.Client
	// grantClock paces pending answers returned before the broker's requested hold.
	grantClock clock.Clock
}

// New is the client of the broker at base, every call of which goes out on httpClient. A caller
// that signs a Proof header refuses redirects on httpClient (redirects.Refused): a 3xx answered
// for the broker must not hand that proof to a host the deployment never named.
func New(base cipheraddr.Address, httpClient *http.Client) *Client {
	return &Client{base: base, http: httpClient, grantClock: clock.Real()}
}

// Base is the broker's address as the client was given it.
func (c *Client) Base() cipheraddr.Address { return c.base }

// TerminalRenewal is the closed set of renewal refusals `agent-secrets renew` stops on, exiting 76
// so the worker shim does not restart it; every other refusal keeps the retry backoff. Each member
// is an answer no retry can change: POD_TOKEN_REQUIRED is a pod enrollment's renewal that carried
// no token, and ENROLLMENT_NOT_LIVE an enrollment that has ended, lapsed or never existed. A
// broker that predates ENROLLMENT_NOT_LIVE answers an ended enrollment PROOF_INVALID with a message
// saying "not live" (its renew handler's "enrollment is not live" and its proof check's "proof
// invalid: not live"), which no recoverable proof failure says. POD_IDENTITY_MISMATCH is not a
// member: an older broker answers it for a token it could not verify while its issuer or key set
// was unreachable (a current one answers 503 ISSUER_UNAVAILABLE, whose Retry-After renew waits
// out), and a real mismatch ends with the lease, after which the next renewal is
// ENROLLMENT_NOT_LIVE.
var TerminalRenewal = struct {
	Codes                     []string
	LegacyCode, LegacyMessage string
}{
	Codes:         []string{"POD_TOKEN_REQUIRED", EnrollmentEndedCode},
	LegacyCode:    "PROOF_INVALID",
	LegacyMessage: "not live",
}

// EnrollmentEndedCode is the renew route's own answer to a proof naming an enrollment the broker
// no longer holds, written once here and read by TerminalRenewal and by APIError.EnrollmentEnded.
const EnrollmentEndedCode = "ENROLLMENT_NOT_LIVE"

// Route is path's URL at the broker, built from the address as configured (Raw) to be sent and
// signed, never printed: a message names it through Base().Call.
func (c *Client) Route(path string) string { return c.base.Raw() + path }

// APIError is the broker's {"code":...,"error":...,"answer_id":...} error envelope, plus the HTTP
// status it came with. AnswerID is the id the broker's own record of the answer names: the body's
// answer_id, else the X-Broker-Answer-Id header every answer the broker itself writes carries, so
// a refusal whose body is not the envelope (the broker's 404 for a path it does not serve) still
// names it. A broker from before the id sends neither, and neither does an answer net/http writes
// before any of the broker's code runs, such as its 400 for a malformed request, 431 and 417.
//
// Code is the answer's code as it came, which the refusals this client tells apart compare, and
// said its words as they came, which they read (Says): nothing prints said, a *string, as
// cipheraddr.Address's address is, so fmt prints the pointer, never the text, where it prints this
// struct field by field (%#v). Message and AnswerID are the words and the answer id as a message
// may print them (cipheraddr.Address.Words): beside an address that is not clean, whoever answers
// can repeat the credential the address carries in any text it answers, so there Message is
// cipheraddr.WordsNotPrinted, withheld is set where DoStatus builds the refusal, and the refusal
// prints as its status and Message alone, with neither its code nor its answer id, as the token
// client prints such an answer (internal/cipherclient). The one line that names a code whatever
// the address, renew's exit on a terminal refusal, names one of TerminalRenewal's, which this
// client matched it against.
//
// RetryAfter is the wait a 503's Retry-After names (serverwait.Read), read as at most
// MaxRetryAfter, and zero for every other answer and for a 503 that names none. The broker answers
// 503 ISSUER_UNAVAILABLE, refusing nothing, when it could not check the token a call carries
// because the key set of the token's issuer could not be read, and asks for the spacing of its
// reads of that set: enroll --pod waits it out, and renew waits at least it before its next
// renewal. It is a span this client reads and prints itself, which no credential the address
// carries can fill, so it is read whatever the address.
//
// typed is the refusal the body names by its code, which errors.As reads through Unwrap: a
// GRANT_REQUIRES_LIFETIME's bound (cipherclient.LifetimeBound), a GRANT_NEVER_ENDS
// (cipherclient.GrantNeverEnds) or a SUCCESSOR_NOT_LATER with the replaced grant's end
// (cipherclient.SuccessorNotLater). It is nil for every other answer, for a GRANT_REQUIRES_LIFETIME
// from a broker from before max_lifetime_seconds and for a SUCCESSOR_NOT_LATER that names no end:
// nothing reads a bound or an end from the message's words. Each holds a number of seconds or a
// time, which no credential the address carries can fill either, and nothing a refusal prints
// reads it, so the refusal prints as it did before the broker named it.
type APIError struct {
	Status     int
	Code       string
	Message    string
	AnswerID   string
	RetryAfter time.Duration
	said       *string
	// withheld is whether the answer came from an address that is not clean, so that none of
	// its text prints: the decision DoStatus made, read by Error and Withheld.
	withheld bool
	typed    error
}

// MaxRetryAfter caps the wait a 503's Retry-After asks for (APIError.RetryAfter), as the broker's
// token client caps it (internal/cipherclient, maxRetryAfter), so no answer's large value, the
// broker's or a proxy's before it, holds a call back for longer than a minute. The broker asks for
// the spacing of its reads of a key set that failed, 5 s by default.
const MaxRetryAfter = time.Minute

// IssuerUnavailable is the code the broker answers 503 with when it could not check the token a
// call carries because the key set of the token's issuer could not be read
// (internal/cipher/api, refuseIssuerUnavailable).
const IssuerUnavailable = "ISSUER_UNAVAILABLE"

// Error is the broker's message and code, and the answer id to quote when it named one; where
// the answer's text is withheld, the status and Message alone. The code is the broker's, so it
// prints on one line as Message does (redact.OneLine): as it came, or Go-quoted where a control
// character in it would start a line of its own.
func (e *APIError) Error() string {
	if e.withheld {
		return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
	}
	var text string
	if e.Code == "" {
		text = fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
	} else {
		text = fmt.Sprintf("%s (%s)", e.Message, redact.OneLine(e.Code))
	}
	if e.AnswerID != "" {
		text += " (answer " + e.AnswerID + ")"
	}
	return text
}

// Withheld reports whether the answer came from an address that is not clean, so that none of its
// text prints: a line that names the refusal prints its status and Message alone.
func (e *APIError) Withheld() bool { return e.withheld }

// Says reports whether the broker's error text holds phrase. A refusal this client made itself
// (a redirect) holds no broker text, and says nothing.
func (e *APIError) Says(phrase string) bool {
	return e.said != nil && strings.Contains(*e.said, phrase)
}

// Said is the broker's error text as its answer carried it, and whether the answer carried any: a
// refusal this client made itself (a redirect) carries none. Unlike Message it is never cleaned,
// so no line prints it; a caller reads from it a value the broker's sentence names, as cmd/cipher's
// pendingRequestOf reads the pending request's id.
func (e *APIError) Said() (string, bool) {
	if e.said == nil {
		return "", false
	}
	return *e.said, true
}

// NewAPIError is the refusal Do decodes from a clean address's answer of status with the error
// envelope's code and text said, for a test of a caller that reads it.
func NewAPIError(status int, code, said string) *APIError {
	return &APIError{Status: status, Code: code, Message: said, said: &said}
}

// Unwrap is the typed refusal this refusal's body names (typed), so a caller reads it with
// errors.As, and nil where it names none.
func (e *APIError) Unwrap() error { return e.typed }

// EnrollmentEnded reports whether this refusal is the broker's answer to a proof naming an
// enrollment it no longer holds: the lease lapsed, or it was revoked. Only the renew route
// answers ENROLLMENT_NOT_LIVE; every other session route says PROOF_INVALID with "not live" in
// its message, which no recoverable proof failure (iat skew, key, URL) says.
func (e *APIError) EnrollmentEnded() bool {
	return e.Code == EnrollmentEndedCode ||
		(e.Code == TerminalRenewal.LegacyCode && e.Says(TerminalRenewal.LegacyMessage))
}

// Permanent reports whether this refusal is one of TerminalRenewal's: a code it lists, or the
// ended enrollment its legacy code spells (EnrollmentEnded).
func (e *APIError) Permanent() bool {
	return slices.Contains(TerminalRenewal.Codes, e.Code) || e.EnrollmentEnded()
}

// Do sends the request and, on a 2xx response, returns its raw body; any other status decodes
// the broker's error envelope into an *APIError.
func (c *Client) Do(ctx context.Context, method, url string, body []byte, headers map[string]string) ([]byte, error) {
	_, data, err := c.DoStatus(ctx, method, url, body, headers)
	return data, err
}

// answerNote is the context key of the function a call hands the headers of each answer it reads
// (noteAnswers): Grant's record of the answers to one request, and SelfAnswered's.
type answerNote struct{}

// noteAnswers is ctx with the headers of each answer the broker sent handed to note, in the order
// the answers came, the refusals' and the successes' alike.
func noteAnswers(ctx context.Context, note func(header http.Header)) context.Context {
	return context.WithValue(ctx, answerNote{}, note)
}

// DoStatus is Do, also answering the 2xx status itself, which tells apart the two answers a
// route gives for success — POST /v1/enrollments's 201 for a new enrollment and 200 for the one
// this key already holds.
//
// A failure names the call by its URL without the query, as its proof does: the only query this
// client sends is one it builds itself (GetRequest's wait), and the redactor prints no URL that
// holds a query, so a read that asked the broker to hold it would otherwise name neither its
// call nor its cause.
func (c *Client) DoStatus(ctx context.Context, method, url string, body []byte, headers map[string]string) (int, []byte, error) {
	named, query, _ := strings.Cut(url, "?")
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		// With a base that prints as written, the part that did not parse is the path this
		// client built, so the error says so (through Error, which prints it as net/url wrote it
		// only where that is clean). With any other base, the parser's own text could quote a bad
		// escape in a password, so the message says only that the address is not valid.
		if c.base.Clean() {
			return 0, nil, fmt.Errorf("the request could not be built: %w", c.base.Error(err))
		}
		return 0, nil, &UnreachableError{What: "the broker's address is not a valid URL", Base: c.base, Method: method, URL: named, Cause: ErrNothingSent}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, Unreachable(c.base, method, named, withoutQuery(err, query))
	}
	defer resp.Body.Close()
	if note, ok := ctx.Value(answerNote{}).(func(http.Header)); ok {
		note(resp.Header)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, &CutOffError{Base: c.base, Method: method, URL: named, Cause: c.base.Error(err)}
	}
	if resp.StatusCode/100 == 3 {
		// A redirect this client refuses to follow (redirects.Refused), handed back as the
		// non-2xx it is. Its body is not printed: net/http writes the target into the body
		// of a redirect it answers a GET with (`<a href="…">Found</a>`), and that target,
		// with whatever query it carries, is what refusing the redirect keeps out of this
		// process. The status alone says what happened.
		return resp.StatusCode, nil, &APIError{Status: resp.StatusCode, Message: "a redirect, which this client does not follow"}
	}
	if resp.StatusCode/100 != 2 {
		var envelope struct {
			Code     string `json:"code"`
			Error    string `json:"error"`
			AnswerID string `json:"answer_id"`
		}
		_ = json.Unmarshal(data, &envelope)
		if envelope.Error == "" {
			// A body that was not the envelope is the message as it came, a line ending and
			// all (the mux's "404 page not found\n"): it is cut at its trailing line endings
			// before Words, which would otherwise quote it for them, so the id goes after it
			// on the same line.
			envelope.Error = strings.TrimRight(string(data), "\r\n")
		}
		if envelope.AnswerID == "" {
			envelope.AnswerID = resp.Header.Get(AnswerIDHeader)
		}
		var retryAfter time.Duration
		if resp.StatusCode == http.StatusServiceUnavailable {
			if wait, named := serverwait.Read(resp.Header, time.Now()); named {
				retryAfter = min(wait, MaxRetryAfter)
			}
		}
		// Beside an address that is not clean, whoever answers can repeat its credential in
		// any text of its answer: the refusal prints as its status alone (APIError.withheld).
		return resp.StatusCode, nil, &APIError{
			Status:     resp.StatusCode,
			Code:       envelope.Code,
			Message:    c.base.Words(envelope.Error),
			AnswerID:   c.base.Words(envelope.AnswerID),
			RetryAfter: retryAfter,
			said:       &envelope.Error,
			withheld:   !c.base.Clean(),
			typed:      typedRefusal(envelope.Code, data),
		}
	}
	return resp.StatusCode, data, nil
}

// typedRefusal is the typed refusal of code that body names (APIError.typed), and nil where it
// names none. Each reader answers a nil pointer for a body it does not read, which is returned as
// no error at all rather than as an error holding that nil pointer.
func typedRefusal(code string, body []byte) error {
	switch code {
	case cipherclient.GrantRequiresLifetimeCode:
		if bound := cipherclient.LifetimeBound(body); bound != nil {
			return bound
		}
	case cipherclient.GrantNeverEndsCode:
		if endless := cipherclient.GrantNeverEnds(body); endless != nil {
			return endless
		}
	case cipherclient.SuccessorNotLaterCode:
		if notLater := cipherclient.SuccessorNotLater(body); notLater != nil {
			return notLater
		}
	}
	return nil
}

// AnswerIDHeader is the header every answer the broker itself writes names its answer id in
// (answer.Header in internal/cipher/answer, which this client does not link); net/http's own
// 400, 431 and 417, written before any of the broker's code runs, carry none.
const AnswerIDHeader = "X-Broker-Answer-Id"

// EnrollmentNotLive reports whether err is a refusal (*APIError) naming an enrollment the broker
// no longer holds, which is APIError.EnrollmentEnded's question asked of an error.
func EnrollmentNotLive(err error) bool {
	var refusal *APIError
	return errors.As(err, &refusal) && refusal.EnrollmentEnded()
}

// DoProof signs the request with signer.Sign against exactly this method and URL less any query
// path carries, the shape proof.Verifier.Verify compares htm/htu against (the broker rebuilds the
// htu from BROKER_PUBLIC_URL and the request's path, never its query).
func (c *Client) DoProof(ctx context.Context, signer ProofSigner, method, path string, body []byte) ([]byte, error) {
	_, data, err := c.DoProofStatus(ctx, signer, method, path, body)
	return data, err
}

// DoProofStatus is DoProof, also answering the 2xx status (DoStatus).
//
// A signer that can register itself again (Reenroller) gets exactly one retry when the broker
// says the enrollment its proof named is not live. A sign-in's enrollment its renewer did not keep,
// and a machine's own session enrollment, end after BROKER_LEASE_SECONDS, and every call on that
// box would then fail with the dead id still in its record, and only signing in again would cure
// it — making a second box key and a second sign-in on the person's list. One retry, because a
// second refusal is the broker saying no to the enrollment this call just made, which no further
// retry changes.
func (c *Client) DoProofStatus(ctx context.Context, signer ProofSigner, method, path string, body []byte) (int, []byte, error) {
	return c.DoProofBuilt(ctx, signer, method, path, func(bool) ([]byte, error) { return body, nil })
}

// DoProofBuilt is DoProofStatus for a body the session's own key signs part of, which build
// makes: build(false) for the first call, and build(true) again for the retry after the session
// registered again, since a machine registers again under a key of its own and the broker takes
// only what the enrollment's own key signed.
func (c *Client) DoProofBuilt(ctx context.Context, signer ProofSigner, method, path string, build func(reregistered bool) ([]byte, error)) (int, []byte, error) {
	body, err := build(false)
	if err != nil {
		return 0, nil, err
	}
	status, data, err := c.ProofCall(ctx, signer, method, path, body)
	again, ok := signer.(Reenroller)
	if !ok || !EnrollmentNotLive(err) {
		return status, data, err
	}
	if reErr := again.Reenroll(ctx); reErr != nil {
		return status, data, fmt.Errorf("%w; registering this session again: %v", err, reErr)
	}
	if body, err = build(true); err != nil {
		return 0, nil, err
	}
	return c.ProofCall(ctx, signer, method, path, body)
}

// ProofCall is one signed call, which is all `renew` may make: its whole contract is to report
// the enrollment the broker no longer holds (TerminalRenewal, exit 76) rather than quietly
// register another.
func (c *Client) ProofCall(ctx context.Context, signer ProofSigner, method, path string, body []byte) (int, []byte, error) {
	url := c.Route(path)
	signedPath, _, _ := strings.Cut(path, "?")
	token, err := signer.Sign(method, c.Route(signedPath))
	if err != nil {
		return 0, nil, &SignError{err: err}
	}
	return c.DoStatus(ctx, method, url, body, map[string]string{"Proof": token})
}

// SignError is ProofCall's failure to sign the proof, before anything was sent: the signer's own
// error, which a caller tells apart from any answer of the broker's.
type SignError struct{ err error }

func (e *SignError) Error() string { return "sign proof: " + e.err.Error() }
func (e *SignError) Unwrap() error { return e.err }

// Decode reads raw, a broker answer, into v, and refuses one it cannot read with call and the
// decoder's words as the address lets the answer's own words print (cipheraddr.Address.Words):
// encoding/json's error can quote the answer (a time field's value whole, through time.Parse),
// and whoever answers at an address that is not clean can repeat its credential in any text of
// its answer. Every answer decoder of this client reads through it, enroll --pod's among them.
func (c *Client) Decode(raw []byte, v any, call string) error {
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %s", call, c.base.Words(err.Error()))
	}
	return nil
}
