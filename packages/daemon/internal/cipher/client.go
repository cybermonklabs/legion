// Package cipher is the daemon's side of the secrets broker's token-login, enrollment and
// pod-session registration routes: it logs the daemon in with its own projected Kubernetes
// ServiceAccount token (POST /v1/launcher-credentials/token), which no person approves, holding the
// key the launcher credential is bound to in process memory only, logs in again before that
// credential expires, and enrolls a pod's key under it — authenticating each enrollment call with a
// launcher proof signed by the key. Revoke tears the enrollment down when the pod is gone. The two
// routes it calls with a bearer are the pod-session registration (RegisterPodSession) and its
// release (ReleasePodSessions), whose class authenticates a service by that same ServiceAccount
// token. No key, no token, no launcher credential id, and no grant or brokered secret value ever
// goes into an error, a log line, or the daemon's state; the pod's own `agent-secrets` client
// handles brokered secret values with the pod's own key. A broker that cannot check a token
// because the key set of its issuer could not be read answers 503 with a Retry-After, and no
// request goes to that route again before the wait has passed (awaitRoute).
package cipher

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/tlsalert"

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

const launcherService = "legion-daemon"

var (
	loginRetryInitial       = 30 * time.Second
	loginRetryMax           = 5 * time.Minute
	unavailableRetryInitial = 2 * time.Second
	unavailableRetryMax     = 10 * time.Second
)

const maxRetryAfter = time.Minute

const (
	tokenLoginPath  = "/v1/launcher-credentials/token"
	enrollmentsPath = "/v1/enrollments"
	podSessionsPath = "/v1/oauth/exchange/pod-sessions"
	releasePath     = "/v1/oauth/exchange/pod-sessions/release"
)

// Client speaks the broker's token-login and enrollment routes. URL is the broker's base URL with
// no path (also the request object's audience); HTTP is the client every call goes through, nil
// for http.DefaultClient; TokenFile is the path of the daemon's projected ServiceAccount token,
// read at every login so the kubelet's rotation is always picked up; Log is where each login's
// outcome is reported, nil for slog's default.
//
// state is the login as one snapshot (loginState), so a reader never sees the credential from one
// moment and the failure from another. Its credential is the one the latest login won, cleared
// only when the broker refuses it (doProof). Every login proves the same key again, minting a new
// one only when no credential is held (the first login, or after a refusal), so a renewal never
// moves the broker to another key and a proof in flight during one stays valid: nothing makes an
// Enroll or a Revoke wait for a login. changed wakes the login loop (Start) when a call finds no
// live credential or the broker refuses it.
//
// gates is each gated route's not-before moment (routeGate), set by the broker's last answer of
// 503 with a Retry-After on that route. clock is what those moments, the login loop's waits and the
// held credential's expiry and renewal instant are read and waited on: clock.Real where nil
// (clockOrReal), a test's fake.
type Client struct {
	URL       string
	HTTP      *http.Client
	TokenFile string
	Log       *slog.Logger

	state             atomic.Pointer[loginState]
	changed           chan struct{}
	changedOnce       sync.Once
	registrations     *wakepace.Limiter
	registrationsOnce sync.Once

	clock  clock.Clock
	gateMu sync.Mutex
	gates  map[string]routeGate
}

type loginState struct {
	cred    *credential
	failure string
}

func (c *Client) snapshot() loginState {
	if s := c.state.Load(); s != nil {
		return *s
	}
	return loginState{}
}

func (c *Client) update(next func(loginState) (loginState, bool)) {
	for {
		old := c.state.Load()
		var cur loginState
		if old != nil {
			cur = *old
		}
		changed, ok := next(cur)
		if !ok || c.state.CompareAndSwap(old, &changed) {
			return
		}
	}
}

type credential struct {
	key              *ecdsa.PrivateKey
	id               string
	expires, renewAt time.Time
}

func (c *credential) live(now time.Time) bool { return c != nil && c.expires.After(now) }

// LoginState is the daemon's token login as it knows it. State is one of "none" (no login has
// finished yet), "issued" (a credential that has not expired is held, whatever the latest renewal
// did), or "failed" (no live credential, and the latest login failed or the broker refused the
// credential). reason is why, for noCredentialError; it is unexported so it never reaches
// GET /legion/v1/state.
type LoginState struct {
	State  string
	reason string
}

// PodEnrollment is one pod generation's identity as the daemon knows it: the pod UID the runtime
// recorded at spawn, the thumbprint and projected token the shim's hello carried, and the
// agent's session id — "" before the agent registered, which the broker records as null. The
// broker picks a request's approver at request time, so the enrollment names none.
// Slot names one of several pod enrollments when an issue pod holds claims' processes side by
// side (`<agent>-g<generation>`, the slot its claim runs in and the claim's generation, so two
// claims of one role are two slots); empty is the pod's one identity. Claim is the role claim
// token the process runs for, which every later generation and replacement pod of the role states
// again, so the broker files the pod's requests under that claim rather than under this one
// enrollment; empty states none.
type PodEnrollment struct {
	PodUID, Slot, Thumbprint, PodToken, Session, Claim string
}

// Enrollment is what the broker answered: the id every later call names, and the lease the pod's
// renewer keeps alive.
type Enrollment struct {
	ID           string
	LeaseExpires time.Time
}

// APIError is the broker's refusal: its status and the contract's `code`, which callers branch
// on. Status 0 (never a broker status) marks a refusal manufactured client-side: this client has
// no live launcher credential to authenticate with.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("broker answered %d %s: %s", e.Status, e.Code, e.Message)
}

// Permanent is a refusal a retry cannot change: every 4xx but an outage (httpoutage.Is: a 408 or a
// 429), POD_TOKEN_EXPIRED and POD_REGISTRAR_NOT_LISTED. A client-side NO_MACHINE_CREDENTIAL
// (Status 0) is never permanent — the caller retries once the daemon's next token login wins a
// credential — and neither is an expired pod token, which the pod's current token replaces under
// the same key (TokenExpired), nor a registrar the broker does not yet list (RegistrarNotListed).
// A 404 or a 405 is permanent here; RouteUnserved tells it apart for a caller that reads it
// otherwise.
func (e *APIError) Permanent() bool {
	return e.Status >= 400 && e.Status < 500 && !httpoutage.Is(e.Status) && !e.TokenExpired() && !e.RegistrarNotListed()
}

// RouteUnserved is the broker answering 404 or 405: it serves no route of that path and method,
// which a broker of a build before the route answers, and so does one with no OAuth provider,
// which mounts no /v1/oauth/ route; while the broker rolls to a build that has it, one replica of
// several may answer so. Only a route the broker always serves once it has it reads so
// (ReleasePodSessions'): a 404 of a route that names a row, such as Revoke's, is about that row.
func (e *APIError) RouteUnserved() bool {
	return e.Status == http.StatusNotFound || e.Status == http.StatusMethodNotAllowed
}

// TokenExpired is the broker refusing the pod token presented because it has expired
// (POD_TOKEN_EXPIRED): the key stands, and the pod's current token enrolls it.
func (e *APIError) TokenExpired() bool { return e.Code == "POD_TOKEN_EXPIRED" }

// RegistrarNotListed is the broker refusing a pod-session registration with 403
// POD_REGISTRAR_NOT_LISTED: its BROKER_POD_REGISTRARS does not pair the daemon's account with the
// pod's. The broker answers it until the deployment's registrar rows are applied, so a later write
// of the same registration can succeed with nothing about the daemon changed. Every other 403
// stays permanent.
func (e *APIError) RegistrarNotListed() bool {
	return e.Status == http.StatusForbidden && e.Code == "POD_REGISTRAR_NOT_LISTED"
}

// IsPermanent reports whether err is a refusal a retry cannot change: a permanent broker refusal
// (*APIError), a registration the broker answered for another pod or key (*AnswerMismatchError)
// or at a later generation than sent (*SupersededError), one named with no key
// (*MissingThumbprintError), or a release past one call's bounds (*ReleaseTooLargeError). A
// transport failure, a 5xx, a 408, a 429, an expired pod token, a daemon with no credential yet,
// and a call not sent because the wait a 503 asked for had not passed (notBeforeError) are all
// transient.
func IsPermanent(err error) bool {
	var permanent interface{ Permanent() bool }
	return errors.As(err, &permanent) && permanent.Permanent()
}

// Start logs the daemon in with its token now and keeps it logged in until ctx ends
// (keepLoggedIn), under the retry bounds the four retry variables hold at the call. A first login
// that fails starts the loop's wait on the schedule its failure calls for (loginRetry): the short
// one when the broker was not there to decide, the long one when the broker refused it, when the
// fault is on the daemon's own side, and when the login could not be made at all. It returns after
// the first login, with that login's error. No step of it asks a person anything. Call it once.
func (c *Client) Start(ctx context.Context) error {
	retry := newLoginRetry()
	var retryAt time.Time
	_, err := c.Login(ctx)
	if err != nil {
		retryAt = c.retryAfter(ctx, &retry, err)
	}
	go c.keepLoggedIn(ctx, retry, retryAt)
	return err
}

// Login logs the daemon in once and answers when the credential it won expires: it reads the token
// file and posts the token, with a request object signed by the held credential's key (a fresh one
// when none is held), to /v1/launcher-credentials/token. On 200 the client holds the credential the
// broker answered, bound to that key; any other outcome records the login failed and leaves a held
// credential in place, which keeps working until it expires. It logs the login it won, the expiry
// and never the key, the token or the credential's id. A login that failed is logged where the
// wait after it is known (retryAfter), so each failure is one line and not two. Start's loop is its
// one caller; it is not safe to call concurrently with itself.
func (c *Client) Login(ctx context.Context) (time.Time, error) {
	cred, err := c.tokenLogin(ctx)
	if err != nil {
		reason := "token login failed: " + err.Error()
		c.update(func(cur loginState) (loginState, bool) {
			return loginState{cred: cur.cred, failure: reason}, true
		})
		return time.Time{}, err
	}
	c.state.Store(&loginState{cred: cred})
	c.log().Info("agent-secrets: logged in with the daemon's ServiceAccount token", "expires_at", cred.expires.UTC().Format(time.RFC3339))
	return cred.expires, nil
}

func (c *Client) tokenLogin(ctx context.Context) (*credential, error) {
	token, err := c.serviceToken()
	if err != nil {
		return nil, fmt.Errorf("agent-secrets login: %w", err)
	}
	if err := c.awaitRoute(ctx, http.MethodPost, tokenLoginPath); err != nil {
		return nil, unansweredLogin(ctx, err)
	}
	var key *ecdsa.PrivateKey
	if held := c.snapshot().cred; held != nil {
		key = held.key
	} else if key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		return nil, fmt.Errorf("agent-secrets login: generate key: %w", err)
	}
	now, issued := time.Now(), c.clockOrReal().Now()
	request, err := signRequestObject(key, c.URL, launcherService, now)
	if err != nil {
		return nil, fmt.Errorf("agent-secrets login: sign request object: %w", err)
	}
	status, header, body, cut, err := c.do(ctx, http.MethodPost, tokenLoginPath, map[string]string{"token": token, "request": request}, answerBytes, nil)
	if err != nil {
		return nil, unansweredLogin(ctx, err)
	}
	if httpoutage.Is(status) {
		return nil, &brokerUnavailableError{err: refusal(status, body, cut), asked: rateLimitWait(status, header, c.clockOrReal().Now())}
	}
	if status != http.StatusOK {
		return nil, refusal(status, body, cut)
	}
	var answer struct {
		CredentialID string    `json:"credential_id"`
		ExpiresAt    time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("broker answered %d with a body that is not the contract's shape: %w", status, err)
	}
	if answer.CredentialID == "" || answer.ExpiresAt.IsZero() {
		return nil, fmt.Errorf("broker answered %d with no credential_id or no expires_at", status)
	}
	return &credential{key: key, id: answer.CredentialID, expires: answer.ExpiresAt, renewAt: issued.Add(answer.ExpiresAt.Sub(issued) / 2)}, nil
}

func unansweredLogin(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	unavailable := &brokerUnavailableError{err: err}
	var notBefore *notBeforeError
	if errors.As(err, &notBefore) {
		unavailable.asked = notBefore.left
	}
	return unavailable
}

func rateLimitWait(status int, header http.Header, now time.Time) time.Duration {
	switch status {
	case http.StatusTooManyRequests:
		return retryAfterValue(header, now)
	case http.StatusServiceUnavailable:
		return min(retryAfterValue(header, now), maxRetryAfter)
	}
	return 0
}

func retryAfterValue(header http.Header, now time.Time) time.Duration {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		if seconds > uint64(math.MaxInt64/time.Second) {
			return math.MaxInt64
		}
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(at.Sub(now), 0)
	}
	return 0
}

func (c *Client) serviceToken() (string, error) {
	raw, err := os.ReadFile(c.TokenFile)
	if err != nil {
		return "", fmt.Errorf("read the ServiceAccount token: its file cannot be read: %w", fileerr.Err(err))
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", errors.New("the ServiceAccount token file is empty")
	}
	return token, nil
}

func daemonSideFault(err error) bool {
	var verify *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var dns *net.DNSError
	return errors.As(err, &verify) || errors.As(err, &record) || errors.Is(err, http.ErrSchemeMismatch) ||
		tlsalert.In(err) || (errors.As(err, &dns) && dns.IsNotFound)
}

// LoginStatus reports the login as LoginState describes it, from one snapshot, the credential's
// expiry read on the client's clock, as the login loop reads it (nextDue).
func (c *Client) LoginStatus() LoginState {
	s := c.snapshot()
	if s.cred.live(c.clockOrReal().Now()) {
		return LoginState{State: "issued"}
	}
	if s.failure != "" {
		return LoginState{State: "failed", reason: s.failure}
	}
	if s.cred != nil {
		return LoginState{State: "failed", reason: "the launcher credential expired before a login renewed it"}
	}
	return LoginState{State: "none"}
}

func (c *Client) keepLoggedIn(ctx context.Context, retry loginRetry, retryAt time.Time) {
	clk := c.clockOrReal()
	for {
		now := clk.Now()
		timer := clk.NewTimer(c.nextDue(now, retryAt).Sub(now))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-c.changes():
			timer.Stop()
			continue
		case <-timer.C():
		}
		if _, err := c.Login(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			retryAt = c.retryAfter(ctx, &retry, err)
			continue
		}
		retry.won()
		retryAt = time.Time{}
	}
}

func (c *Client) retryAfter(ctx context.Context, retry *loginRetry, err error) time.Time {
	class, wait := retry.failed(err)
	if ctx.Err() == nil {
		c.log().Error("agent-secrets: the token login failed; retrying",
			"class", string(class), "schedule", class.schedule(), "retry_in", wait, "error", err)
	}
	return c.clockOrReal().Now().Add(wait)
}

func (c *Client) nextDue(now, retryAt time.Time) time.Time {
	due := retryAt
	if cred := c.snapshot().cred; cred.live(now) && cred.renewAt.After(due) {
		due = cred.renewAt
	}
	if due.Before(now) {
		return now
	}
	return due
}

func (c *Client) changes() chan struct{} {
	c.changedOnce.Do(func() { c.changed = make(chan struct{}, 1) })
	return c.changed
}

func (c *Client) wake() {
	select {
	case c.changes() <- struct{}{}:
	default:
	}
}

func (c *Client) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

type enrollmentBody struct {
	Kind       string  `json:"kind"`
	RuntimeID  string  `json:"runtime_id"`
	Slot       string  `json:"slot,omitempty"`
	Operator   *string `json:"operator"`
	Thumbprint string  `json:"thumbprint"`
	SessionID  *string `json:"session_id"`
	PodToken   string  `json:"pod_token"`
	Claim      string  `json:"claim,omitempty"`
}

func (b enrollmentBody) withoutNewFields() enrollmentBody {
	b.Claim = ""
	return b
}

func refusesAnUnknownField(status int, raw []byte, cut bool) bool {
	var api *APIError
	return status == http.StatusBadRequest && errors.As(refusal(status, raw, cut), &api) &&
		api.Code == "INVALID_ENROLLMENT" && strings.Contains(api.Message, "unknown field")
}

type enrollmentAnswer struct {
	EnrollmentID   string    `json:"enrollment_id"`
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
}

// Enroll is POST /v1/enrollments for a pod, authenticated with a launcher proof. A 201 is a fresh
// enrollment and a 200 the live one with the same thumbprint (the idempotent re-enrollment the
// contract adopted); both are the enrollment to record. With no live launcher credential — not yet
// won, or just refused — it returns a non-permanent *APIError{Code: "NO_MACHINE_CREDENTIAL"}, so
// the caller retries after the next token login. Any other broker answer is an *APIError, a
// transport failure a plain error.
//
// A 503 with a Retry-After, the broker's answer when it cannot check the pod's token because the
// key set of its issuer could not be read, is such an *APIError, never permanent, and no enrolment
// or renewal goes to the broker before its wait has passed: a call that arrives first waits for it
// inside ctx where ctx's deadline leaves room, and otherwise answers the outage at once, sending
// nothing (awaitRoute).
//
// A broker from before the claim refuses the field as unknown, and a 4xx other than a 408 or a
// 429 is permanent to the caller (APIError.Permanent), which would drop the pod's identity and
// enrol it never (supervise.PermanentError). So that one refusal, met by a body that carries a new
// field, is asked once more without the new fields (withoutNewFields), and what that answers is
// the enrollment: the pod enrols, and its requests stay its own enrollment's, as every pod's were
// before the claim. Any other refusal, and the second answer whatever it is, is returned as it
// came.
func (c *Client) Enroll(ctx context.Context, e PodEnrollment) (Enrollment, error) {
	body := enrollmentBody{
		Kind: "pod", RuntimeID: e.PodUID, Slot: e.Slot, Operator: nil,
		Thumbprint: e.Thumbprint, PodToken: e.PodToken, Claim: e.Claim,
	}
	if e.Session != "" {
		session := e.Session
		body.SessionID = &session
	}
	status, raw, cut, err := c.doProof(ctx, http.MethodPost, enrollmentsPath, body, answerBytes)
	if err != nil {
		return Enrollment{}, err
	}
	if older := body.withoutNewFields(); older != body && refusesAnUnknownField(status, raw, cut) {
		c.log().Warn("agent-secrets: the broker does not read an enrollment's claim; enrolling the pod without it, so its requests stay this enrollment's alone",
			"pod_uid", e.PodUID, "slot", e.Slot)
		status, raw, cut, err = c.doProof(ctx, http.MethodPost, enrollmentsPath, older, answerBytes)
		if err != nil {
			return Enrollment{}, err
		}
	}
	if status != http.StatusCreated && status != http.StatusOK {
		return Enrollment{}, refusal(status, raw, cut)
	}
	var answer enrollmentAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return Enrollment{}, fmt.Errorf("broker answered %d with a body that is not the contract's shape: %w", status, err)
	}
	if answer.EnrollmentID == "" {
		return Enrollment{}, fmt.Errorf("broker answered %d with no enrollment_id", status)
	}
	return Enrollment{ID: answer.EnrollmentID, LeaseExpires: answer.LeaseExpiresAt}, nil
}

// Revoke is DELETE /v1/enrollments/{id}, authenticated with a launcher proof: 204 and 404 are
// both "revoked" (the route is idempotent).
func (c *Client) Revoke(ctx context.Context, id string) error {
	status, raw, cut, err := c.doProof(ctx, http.MethodDelete, "/v1/enrollments/"+url.PathEscape(id), nil, answerBytes)
	if err != nil {
		return err
	}
	if status == http.StatusNoContent || status == http.StatusNotFound {
		return nil
	}
	return refusal(status, raw, cut)
}

// CarriedEnrollment is one enrollment POST /v1/enrollments/carried answers: a pod enrollment this
// daemon's login launched, of one of the session ids asked, that is live or still carries a grant
// or a request for the next enrollment of its session id. State is "live" or "dormant"; EndsAt is
// when the live one's lease ends, unless its process renews it, or the dormant one's carry ends.
type CarriedEnrollment struct {
	SessionID    string    `json:"session_id"`
	EnrollmentID string    `json:"enrollment_id"`
	State        string    `json:"state"`
	EndsAt       time.Time `json:"ends_at"`
}

type carriedBody struct {
	SessionIDs []string `json:"session_ids"`
}

type carriedAnswer struct {
	Carried *[]CarriedEnrollment `json:"carried"`
}

const carriedAnswerBytes = 8 << 20

// CarriedAnswerTooLargeError is a 200 Carried answer longer than Limit bytes: more enrollments
// carry something for the ids than one answer the daemon reads can list. It is no outage, since
// the broker answered, and an answer that long names at least one enrollment, so the machine reads
// it as a carry it cannot list (supervise.UnlistedCarryError).
type CarriedAnswerTooLargeError struct{ Limit int }

func (e *CarriedAnswerTooLargeError) Error() string {
	return fmt.Sprintf("the broker's answer is longer than the %d bytes the daemon reads of one, so it names more enrollments than it can list", e.Limit)
}

// UnlistedCarry is true: the answer named enrollments the daemon could not read.
func (*CarriedAnswerTooLargeError) UnlistedCarry() bool { return true }

// Carried is POST /v1/enrollments/carried, authenticated with a launcher proof: every enrollment
// this daemon's login launched, of one of sessionIDs, that the broker still carries something
// for. An empty answer is none; a 200 whose body names no carried list at all is not the
// contract's shape and an error, never read as none; a 200 longer than carriedAnswerBytes is a
// CarriedAnswerTooLargeError. With no live launcher credential it answers the non-permanent
// NO_MACHINE_CREDENTIAL, as Enroll does; any other refusal is an *APIError.
func (c *Client) Carried(ctx context.Context, sessionIDs []string) ([]CarriedEnrollment, error) {
	status, raw, cut, err := c.doProof(ctx, http.MethodPost, "/v1/enrollments/carried", carriedBody{SessionIDs: sessionIDs}, carriedAnswerBytes)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, refusal(status, raw, cut)
	}
	if cut {
		return nil, &CarriedAnswerTooLargeError{Limit: carriedAnswerBytes}
	}
	var answer carriedAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, fmt.Errorf("broker answered %d with a body that is not the contract's shape: %w", status, err)
	}
	if answer.Carried == nil {
		return nil, fmt.Errorf("broker answered %d with no carried list", status)
	}
	return *answer.Carried, nil
}

type podSessionBody struct {
	PodToken   string `json:"pod_token"`
	Session    string `json:"session"`
	Thumbprint string `json:"thumbprint,omitempty"`
	Generation int64  `json:"generation,omitempty"`
}

// RegisterPodSession is POST /v1/oauth/exchange/pod-sessions: it records at the broker that the pod
// podToken names — podUID, by the daemon's own record of the process — may trade under session
// with the key thumbprint names, the role's own, and answers when the broker stops honouring that
// registration unless it is written again (expires_at). The route's class is the broker's
// serviceAuth, which verifies the Authorization bearer with the token login's own check
// (serviceCaller, MachineLogin.VerifyServiceToken), so the call carries the daemon's own projected
// ServiceAccount token as that bearer, read from TokenFile at each call as a login reads it, and
// no launcher proof; it needs no won launcher credential.
//
// It sends nothing for an empty thumbprint — a registration with none would leave the session to
// every role of the pod — and answers a *MissingThumbprintError, permanent; nor for a token file it
// cannot read. It sends generation, the launch generation of the process it registers, which rises
// with each launch of a claim. The broker answers the registration as it stands after the write:
// the pod uid it read from the token (pod_uid), its generation and the key the row is bound to
// (thumbprint). An answer at a later generation than sent is a registration the broker kept: a
// *SupersededError, permanent. An answer naming another pod than podUID, or
// another key than thumbprint, is an *AnswerMismatchError, permanent, since the token presented
// was not that pod's or the broker did not bind the role's key. Any other answer than 200 is an
// *APIError carrying the broker's code (Permanent says which a retry can change), and a transport
// failure is a plain error; none repeats a token. A 503 with a Retry-After is such an *APIError,
// never permanent, and no registration goes to the broker before its wait has passed: a call that
// arrives first waits for it inside ctx where ctx's deadline leaves room, and otherwise answers the
// outage at once, sending nothing (awaitRoute).
func (c *Client) RegisterPodSession(ctx context.Context, podUID, podToken, session, thumbprint string, generation int64) (time.Time, error) {
	expires, _, err := c.registerPodSession(ctx, podUID, podToken, session, thumbprint, generation)
	return expires, err
}

func (c *Client) registerPodSession(ctx context.Context, podUID, podToken, session, thumbprint string, generation int64) (expires time.Time, answered bool, err error) {
	if thumbprint == "" {
		return time.Time{}, false, &MissingThumbprintError{Session: session}
	}
	token, err := c.serviceToken()
	if err != nil {
		return time.Time{}, false, fmt.Errorf("agent-secrets registration: %w", err)
	}
	if err := c.awaitRoute(ctx, http.MethodPost, podSessionsPath); err != nil {
		return time.Time{}, false, err
	}
	status, _, raw, cut, err := c.do(ctx, http.MethodPost, podSessionsPath, podSessionBody{PodToken: podToken, Session: session, Thumbprint: thumbprint, Generation: generation}, answerBytes, func(req *http.Request) {
		req.Header.Set("Authorization", "Bearer "+token)
	})
	if err != nil {
		return time.Time{}, status != 0, err
	}
	if status != http.StatusOK {
		return time.Time{}, true, refusal(status, raw, cut)
	}
	var answer struct {
		PodUID     string    `json:"pod_uid"`
		Thumbprint string    `json:"thumbprint"`
		Generation int64     `json:"generation"`
		ExpiresAt  time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return time.Time{}, true, fmt.Errorf("broker answered %d with a body that is not the contract's shape: %w", status, err)
	}
	if answer.PodUID != podUID {
		return time.Time{}, true, &AnswerMismatchError{Field: "pod_uid", Pod: podUID, Session: session, Sent: podUID, Answered: answer.PodUID}
	}
	if answer.Generation > generation {
		return time.Time{}, true, &SupersededError{Pod: podUID, Session: session, Sent: generation, Answered: answer.Generation}
	}
	if answer.Thumbprint != thumbprint {
		return time.Time{}, true, &AnswerMismatchError{Field: "thumbprint", Pod: podUID, Session: session, Sent: thumbprint, Answered: answer.Thumbprint}
	}
	if answer.ExpiresAt.IsZero() {
		return time.Time{}, true, fmt.Errorf("broker answered %d with no expires_at", status)
	}
	return answer.ExpiresAt, true, nil
}

// AnswerMismatchError is a registration the broker answered otherwise than the daemon wrote it:
// for Pod under Session, the answer's Field (pod_uid, the pod the broker read from the token
// presented, or thumbprint, the key the row is bound to) is Answered where the daemon sent Sent.
// Its message names the pod, the session and both values, never a token.
type AnswerMismatchError struct {
	Field, Pod, Session, Sent, Answered string
}

func (e *AnswerMismatchError) Error() string {
	return fmt.Sprintf("the broker answered the registration of pod %s for session %s with %s %q, where the daemon sent %q", e.Pod, e.Session, e.Field, e.Answered, e.Sent)
}

// Permanent is true: no later write of the same registration presents another token or key.
func (*AnswerMismatchError) Permanent() bool { return true }

// MissingThumbprintError is a registration of Session named with no thumbprint, which
// RegisterPodSession never sends.
type MissingThumbprintError struct{ Session string }

func (e *MissingThumbprintError) Error() string {
	return fmt.Sprintf("the registration of session %s names no thumbprint of the role's own key; a registration is never sent without one", e.Session)
}

// Permanent is true: the registration names no key, however often it is tried.
func (*MissingThumbprintError) Permanent() bool { return true }

// SupersededError is a registration of Pod under Session written at generation Sent and answered
// at generation Answered, a later one: the broker holds a registration it took at that generation
// and kept. Foreign is whether Answered is above Latest, the claim's current generation
// (PodSessionRenewal.Latest), so that no process of this claim made it — another claim of this
// daemon registered the session, or another process of the daemon's account wrote the row;
// otherwise a later process of this claim registered the session since. Its message names the
// pod, the session and the generations, never a token.
type SupersededError struct {
	Pod, Session           string
	Sent, Answered, Latest int64
	Foreign                bool
}

func (e *SupersededError) Error() string {
	if e.Foreign {
		return fmt.Sprintf("the broker holds the registration of pod %s for session %s at generation %d, above this claim's generation %d (this write's was generation %d): a registration this daemon never made", e.Pod, e.Session, e.Answered, e.Latest, e.Sent)
	}
	return fmt.Sprintf("the broker holds the registration of pod %s for session %s at generation %d, later than this write's generation %d: a later process of this claim registered the session", e.Pod, e.Session, e.Answered, e.Sent)
}

// Permanent is true: this process's generation never rises, so no later write of it is taken.
func (*SupersededError) Permanent() bool { return true }

const (
	maxReleasedSessions = 4096
	maxReleaseBodyBytes = 1 << 20
)

type podSessionReleaseBody struct {
	Sessions []string `json:"sessions"`
}

// ReleasePodSessions is POST /v1/oauth/exchange/pod-sessions/release: it tells the broker that the
// daemon releases names, so that from the release's commit on the broker refuses every exchange
// under each of them that a registration this daemon wrote admitted. It is sent as
// RegisterPodSession sends its call: the daemon's own projected ServiceAccount token as the
// Authorization bearer, read from TokenFile at the call, and no launcher proof. The caller stops
// every write of the names first, since a registration write after the release makes that
// registration live again.
//
// It sends nothing for a list of more than maxReleasedSessions entries, or whose body is longer
// than maxReleaseBodyBytes, and answers a *ReleaseTooLargeError naming the bound, permanent; nor
// for a token file it cannot read. It answers nil only for a 200 whose sessions is the number of
// distinct names sent: the broker released every one, whether or not a registration of this
// daemon's held it. A 200 with another count, or none, is an answer it cannot read and an error.
// Any other answer is an *APIError carrying the broker's code (a 404 or a 405 is a broker with no
// such route, RouteUnserved), and a transport failure is a plain error; none releases anything,
// and a repeat of the call after any of them is safe. A 503 with a Retry-After is such an
// *APIError, never permanent, and no release goes to the broker before its wait has passed: a call
// that arrives first waits for it inside ctx where ctx's deadline leaves room, and otherwise answers
// the outage at once, sending nothing (awaitRoute), which the caller reads as unanswered.
func (c *Client) ReleasePodSessions(ctx context.Context, names []string) error {
	if len(names) > maxReleasedSessions {
		return &ReleaseTooLargeError{Bound: fmt.Sprintf("it names %d sessions, more than the %d one release carries", len(names), maxReleasedSessions)}
	}
	body, err := json.Marshal(podSessionReleaseBody{Sessions: names})
	if err != nil {
		return err
	}
	if len(body) > maxReleaseBodyBytes {
		return &ReleaseTooLargeError{Bound: fmt.Sprintf("its body is %d bytes, longer than the %d the broker reads", len(body), maxReleaseBodyBytes)}
	}
	token, err := c.serviceToken()
	if err != nil {
		return fmt.Errorf("agent-secrets release: %w", err)
	}
	if err := c.awaitRoute(ctx, http.MethodPost, releasePath); err != nil {
		return err
	}
	status, _, raw, cut, err := c.send(ctx, http.MethodPost, releasePath, body, answerBytes, func(req *http.Request) {
		req.Header.Set("Authorization", "Bearer "+token)
	})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return refusal(status, raw, cut)
	}
	var answer struct {
		Sessions *int `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return fmt.Errorf("broker answered %d with a body that is not the contract's shape: %w", status, err)
	}
	if sent := len(slices.Compact(slices.Sorted(slices.Values(names)))); answer.Sessions == nil || *answer.Sessions != sent {
		counted := "no count of sessions"
		if answer.Sessions != nil {
			counted = fmt.Sprintf("%d sessions", *answer.Sessions)
		}
		return fmt.Errorf("broker answered %d releasing %s, where the daemon sent %d distinct names: an answer it cannot read, so it takes no name as released", status, counted, sent)
	}
	return nil
}

// ReleaseTooLargeError is a release ReleasePodSessions sends nothing for: past one of the broker's
// bounds of one call, which Bound names.
type ReleaseTooLargeError struct{ Bound string }

func (e *ReleaseTooLargeError) Error() string {
	return "the release of the pod sessions is not sent: " + e.Bound
}

// Permanent is true: the same names are past the same bound however often they are sent.
func (*ReleaseTooLargeError) Permanent() bool { return true }

func (c *Client) doProof(ctx context.Context, method, path string, body any, limit int) (int, []byte, bool, error) {
	if gatedRoute(path) {
		if err := c.awaitRoute(ctx, method, path); err != nil {
			return 0, nil, false, err
		}
	}
	cred := c.snapshot().cred
	if !cred.live(c.clockOrReal().Now()) {
		c.wake()
		return 0, nil, false, c.noCredentialError()
	}
	proof, err := signLauncherProof(cred.key, cred.id, method, c.URL+path, time.Now())
	if err != nil {
		return 0, nil, false, err
	}
	status, _, raw, cut, err := c.do(ctx, method, path, body, limit, func(req *http.Request) {
		req.Header.Set("Proof", proof)
	})
	if err != nil {
		return 0, nil, false, err
	}
	if status == http.StatusUnauthorized {
		c.update(func(cur loginState) (loginState, bool) {
			return loginState{failure: "the broker refused the daemon's launcher credential; logging in again"}, cur.cred == cred
		})
		c.wake()
		return 0, nil, false, c.noCredentialError()
	}
	return status, raw, cut, nil
}

type backoff struct {
	initial, most time.Duration
	failed        int
}

func (b backoff) wait() time.Duration {
	wait := b.initial
	for i := 1; i < b.failed && wait < b.most; i++ {
		wait *= 2
	}
	return min(wait, b.most)
}

type loginRetry struct {
	short, long backoff
}

func newLoginRetry() loginRetry {
	return loginRetry{
		short: backoff{initial: unavailableRetryInitial, most: unavailableRetryMax},
		long:  backoff{initial: loginRetryInitial, most: loginRetryMax},
	}
}

type loginClass string

const (
	brokerUnavailable loginClass = "broker-unavailable"
	daemonSide        loginClass = "daemon-side-fault"
	brokerRefusal     loginClass = "broker-refusal"
	loginNotMade      loginClass = "login-not-made"
)

func classify(err error) loginClass {
	var unavailable *brokerUnavailableError
	var refused *APIError
	switch {
	case daemonSideFault(err):
		return daemonSide
	case errors.As(err, &unavailable):
		return brokerUnavailable
	case errors.As(err, &refused):
		return brokerRefusal
	default:
		return loginNotMade
	}
}

func (c loginClass) short() bool { return c == brokerUnavailable }

func (c loginClass) schedule() string {
	if c.short() {
		return "short"
	}
	return "long"
}

func (r *loginRetry) failed(err error) (loginClass, time.Duration) {
	class := classify(err)
	taken, ended := &r.long, &r.short
	if class.short() {
		taken, ended = &r.short, &r.long
	}
	ended.failed = 0
	taken.failed++
	wait := taken.wait()
	var unavailable *brokerUnavailableError
	if errors.As(err, &unavailable) {
		wait = max(wait, min(unavailable.asked, r.long.most))
	}
	return class, wait
}

func (r *loginRetry) won() { r.short.failed, r.long.failed = 0, 0 }

type brokerUnavailableError struct {
	err   error
	asked time.Duration
}

func (e *brokerUnavailableError) Error() string { return e.err.Error() }

func (e *brokerUnavailableError) Unwrap() error { return e.err }

func (c *Client) noCredentialError() error {
	state := c.LoginStatus()
	message := "no token login yet"
	switch state.State {
	case "failed":
		message = state.reason
	case "issued":
		message = "the broker refused the launcher credential this call proved; a newer one is held"
	}
	return &APIError{Code: "NO_MACHINE_CREDENTIAL", Message: message}
}

const answerBytes = 1 << 16

func (c *Client) do(ctx context.Context, method, path string, body any, limit int, mutate func(*http.Request)) (int, http.Header, []byte, bool, error) {
	var encoded []byte
	if body != nil {
		var err error
		if encoded, err = json.Marshal(body); err != nil {
			return 0, nil, nil, false, err
		}
	}
	return c.send(ctx, method, path, encoded, limit, mutate)
}

func (c *Client) send(ctx context.Context, method, path string, body []byte, limit int, mutate func(*http.Request)) (int, http.Header, []byte, bool, error) {
	gated := gatedRoute(path)
	if gated {
		if left, outage := c.routeWait(path, c.clockOrReal().Now()); outage != nil {
			return 0, nil, nil, false, &notBeforeError{method: method, path: path, left: left, outage: outage, raced: true}
		}
	}
	var payload io.Reader
	if body != nil {
		payload = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, payload)
	if err != nil {
		return 0, nil, nil, false, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if mutate != nil {
		mutate(req)
	}
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, false, fmt.Errorf("broker %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, cut, err := redact.ReadBounded(resp.Body, limit)
	if err != nil {
		return resp.StatusCode, nil, nil, false, fmt.Errorf("broker %s %s: read the answer: %w", method, path, err)
	}
	if gated {
		c.closeRoute(path, resp.StatusCode, resp.Header, raw, cut)
	}
	return resp.StatusCode, resp.Header, raw, cut, nil
}

func gatedRoute(path string) bool {
	switch path {
	case tokenLoginPath, enrollmentsPath, podSessionsPath, releasePath:
		return true
	}
	return false
}

type routeGate struct {
	until  time.Time
	outage *APIError
}

type notBeforeError struct {
	method, path string
	left         time.Duration
	outage       *APIError
	raced        bool
}

func (e *notBeforeError) Error() string {
	why := "which this call's context does not leave"
	if e.raced {
		why = "which another call's answer asked for after this call had waited for the route"
	}
	return fmt.Sprintf("broker %s %s: not sent, since the broker asked for %s more before the next request, %s: %v",
		e.method, e.path, e.left, why, e.outage)
}

func (e *notBeforeError) Unwrap() error { return e.outage }

func (c *Client) clockOrReal() clock.Clock {
	if c.clock != nil {
		return c.clock
	}
	return clock.Real()
}

func (c *Client) routeWait(path string, now time.Time) (time.Duration, *APIError) {
	c.gateMu.Lock()
	defer c.gateMu.Unlock()
	if gate, ok := c.gates[path]; ok && now.Before(gate.until) {
		return gate.until.Sub(now), gate.outage
	}
	return 0, nil
}

func (c *Client) closeRoute(path string, status int, header http.Header, raw []byte, cut bool) {
	if status != http.StatusServiceUnavailable {
		return
	}
	now := c.clockOrReal().Now()
	wait := rateLimitWait(status, header, now)
	if wait <= 0 {
		return
	}
	outage, _ := refusal(status, raw, cut).(*APIError)
	c.gateMu.Lock()
	defer c.gateMu.Unlock()
	if c.gates == nil {
		c.gates = map[string]routeGate{}
	}
	c.gates[path] = routeGate{until: now.Add(wait), outage: outage}
}

func (c *Client) awaitRoute(ctx context.Context, method, path string) error {
	clk := c.clockOrReal()
	for {
		left, outage := c.routeWait(path, clk.Now())
		if outage == nil {
			return nil
		}
		closed := &notBeforeError{method: method, path: path, left: left, outage: outage}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= left {
			return closed
		}
		if clk.Sleep(ctx, left) != nil {
			return closed
		}
	}
}

func refusal(status int, raw []byte, cut bool) error {
	var body struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &body); err != nil || body.Code == "" {
		return &APIError{Status: status, Code: "UNKNOWN", Message: redact.Read(string(raw), cut)}
	}
	return &APIError{Status: status, Code: body.Code, Message: body.Error}
}
