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

	"github.com/sjawhar/envoy/clock"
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

type Client struct {
	URL       string
	HTTP      *http.Client
	TokenFile string
	Service   string
	Log       *slog.Logger
	Machine   MachineIdentity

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

type LoginState struct {
	State  string
	reason string
}

type PodEnrollment struct {
	PodUID, Slot, Thumbprint, PodToken, Session, Claim string
}

type Enrollment struct {
	Created      bool
	ID           string
	LeaseExpires time.Time
}

type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("broker answered %d %s: %s", e.Status, e.Code, e.Message)
}

func (e *APIError) Permanent() bool {
	return e.Status >= 400 && e.Status < 500 && !httpoutage.Is(e.Status) && !e.TokenExpired() && !e.MachineTokenExpired() && !e.RegistrarNotListed()
}

func (e *APIError) MachineTokenExpired() bool { return e.Code == "MACHINE_TOKEN_EXPIRED" }

func (e *APIError) RouteUnserved() bool {
	return e.Status == http.StatusNotFound || e.Status == http.StatusMethodNotAllowed
}

func (e *APIError) TokenExpired() bool { return e.Code == "POD_TOKEN_EXPIRED" }

func (e *APIError) RegistrarNotListed() bool {
	return e.Status == http.StatusForbidden && (e.Code == "POD_REGISTRAR_NOT_LISTED" || e.Code == "PANE_REGISTRAR_NOT_LISTED")
}

func IsPermanent(err error) bool {
	var permanent interface{ Permanent() bool }
	return errors.As(err, &permanent) && permanent.Permanent()
}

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
	c.log().Info("agent-secrets: logged in with the daemon's ServiceAccount token", "service", c.loginService(), "expires_at", cred.expires.UTC().Format(time.RFC3339))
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
	service := c.loginService()
	request, err := signRequestObject(key, c.URL, service, now)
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

func (c *Client) loginService() string {
	if c.Service != "" {
		return c.Service
	}
	return launcherService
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
		c.log().Error("agent-secrets: the token login failed; retrying", "service", c.loginService(),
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
	return Enrollment{Created: status == http.StatusCreated, ID: answer.EnrollmentID, LeaseExpires: answer.LeaseExpiresAt}, nil
}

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

type CarriedAnswerTooLargeError struct{ Limit int }

func (e *CarriedAnswerTooLargeError) Error() string {
	return fmt.Sprintf("the broker's answer is longer than the %d bytes the daemon reads of one, so it names more enrollments than it can list", e.Limit)
}

func (*CarriedAnswerTooLargeError) UnlistedCarry() bool { return true }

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

func (c *Client) RegisterPodSession(ctx context.Context, podUID, podToken, session, thumbprint string, generation int64) (time.Time, error) {
	expires, _, err := c.registerPodSession(ctx, podUID, podToken, session, thumbprint, generation, false)
	return expires, err
}

func (c *Client) registerPodSession(ctx context.Context, podUID, podToken, session, thumbprint string, generation int64, exact bool) (expires time.Time, answered bool, err error) {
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
		Session    string    `json:"session"`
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
	if exact && answer.Generation != generation {
		return time.Time{}, true, &AnswerMismatchError{Field: "generation", Pod: podUID, Session: session,
			Sent: fmt.Sprint(generation), Answered: fmt.Sprint(answer.Generation)}
	}
	if exact && answer.Session != session {
		return time.Time{}, true, &AnswerMismatchError{Field: "session", Pod: podUID, Session: session, Sent: session, Answered: answer.Session}
	}
	if _, supervised := ctx.Value(registrationKey{}).(*registrationBody); supervised && answer.Generation != generation {
		return time.Time{}, true, errors.New("unexpected registration generation")
	}
	if answer.Thumbprint != thumbprint {
		return time.Time{}, true, &AnswerMismatchError{Field: "thumbprint", Pod: podUID, Session: session, Sent: thumbprint, Answered: answer.Thumbprint}
	}
	if answer.ExpiresAt.IsZero() {
		return time.Time{}, true, fmt.Errorf("broker answered %d with no expires_at", status)
	}
	return answer.ExpiresAt, true, nil
}

type AnswerMismatchError struct {
	Field, Pod, Session, Sent, Answered string
}

func (e *AnswerMismatchError) Error() string {
	return fmt.Sprintf("the broker answered %s with %s %q, where the daemon sent %q", registrationOf(e.Pod, e.Session), e.Field, e.Answered, e.Sent)
}

func registrationOf(pod, session string) string {
	if pod == "" {
		return "the pane registration of session " + session
	}
	return fmt.Sprintf("the registration of pod %s for session %s", pod, session)
}

func (*AnswerMismatchError) Permanent() bool { return true }

type MissingThumbprintError struct{ Session string }

func (e *MissingThumbprintError) Error() string {
	return fmt.Sprintf("the registration of session %s names no thumbprint of the role's own key; a registration is never sent without one", e.Session)
}

func (*MissingThumbprintError) Permanent() bool { return true }

type SupersededError struct {
	Pod, Session           string
	Sent, Answered, Latest int64
	Foreign                bool
}

func (e *SupersededError) Error() string {
	if e.Foreign {
		return fmt.Sprintf("the broker holds %s at generation %d, above this claim's generation %d (this write's was generation %d): a registration this daemon never made", registrationOf(e.Pod, e.Session), e.Answered, e.Latest, e.Sent)
	}
	return fmt.Sprintf("the broker holds %s at generation %d, later than this write's generation %d: a later process of this claim registered the session", registrationOf(e.Pod, e.Session), e.Answered, e.Sent)
}

func (*SupersededError) Permanent() bool { return true }

const (
	maxReleasedSessions = 4096
	maxReleaseBodyBytes = 1 << 20
)

type podSessionReleaseBody struct {
	Sessions []string `json:"sessions"`
}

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

type ReleaseTooLargeError struct{ Bound string }

func (e *ReleaseTooLargeError) Error() string {
	return "the release of the pod sessions is not sent: " + e.Bound
}

func (*ReleaseTooLargeError) Permanent() bool { return true }

// proofNotSent marks failures before the authenticated request can reach transport.
type proofNotSent struct{ error }

func (e *proofNotSent) Unwrap() error { return e.error }

// EnrollmentRefused reports only definite no-effect outcomes. A transport
// error or an unreadable successful response cannot authorize another create.
func EnrollmentRefused(err error) bool {
	var unsent *proofNotSent
	if errors.As(err, &unsent) {
		return true
	}
	var refusal *APIError
	if !errors.As(err, &refusal) {
		return false
	}
	// A rejected proof also wakes login and returns the local no-credential error.
	return refusal.Status == 0 && refusal.Code == "NO_MACHINE_CREDENTIAL" ||
		refusal.Status >= 400 && refusal.Status < 500 &&
			(refusal.Permanent() || refusal.TokenExpired() || refusal.MachineTokenExpired())
}

func (c *Client) doProof(ctx context.Context, method, path string, body any, limit int) (int, []byte, bool, error) {
	if gatedRoute(path) {
		if err := c.awaitRoute(ctx, method, path); err != nil {
			return 0, nil, false, &proofNotSent{err}
		}
	}
	cred := c.snapshot().cred
	if !cred.live(c.clockOrReal().Now()) {
		c.wake()
		return 0, nil, false, &proofNotSent{c.noCredentialError()}
	}
	proof, err := signLauncherProof(cred.key, cred.id, method, c.URL+path, time.Now())
	if err != nil {
		return 0, nil, false, &proofNotSent{err}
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

type registrationKey struct{}

// Only this attempt's transport can read the selected credential. Copy
// directly into its buffer while authorized. The transport does all I/O
// after Read returns. Close can race a blocked Read.
type registrationBody struct {
	ctx       context.Context
	cancel    context.CancelFunc
	payload   podSessionBody
	tokenSize int
	release   func(context.Context, func(string) error) error
	offset    int
	complete  atomic.Bool
	closed    atomic.Bool
}

func (b *registrationBody) Close() error {
	b.closed.Store(true)
	b.cancel()
	return nil
}

func (b *registrationBody) Read(dst []byte) (int, error) {
	if b.complete.Load() {
		return 0, io.EOF
	}
	if b.closed.Load() || b.ctx.Err() != nil {
		return 0, io.ErrClosedPipe
	}
	if len(dst) == 0 {
		return 0, nil
	}
	var n, total int
	err := b.release(b.ctx, func(value string) error {
		body := b.payload
		body.PodToken = value
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		if b.closed.Load() || b.ctx.Err() != nil || b.offset >= len(data) {
			return io.ErrClosedPipe
		}
		total = len(data)
		n = copy(dst, data[b.offset:])
		return nil
	})
	if err != nil || b.closed.Load() || b.ctx.Err() != nil || n == 0 {
		clear(dst[:n])
		b.closed.Store(true)
		if err == nil {
			err = io.ErrClosedPipe
		}
		return 0, err
	}
	b.offset += n
	b.complete.Store(b.offset == total)
	return n, nil
}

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
	if attempt, ok := ctx.Value(registrationKey{}).(*registrationBody); ok && path == podSessionsPath && method == http.MethodPost {
		req.Body = attempt
		req.GetBody = nil
		// The placeholder encoded an empty JSON string including its quotes.
		req.ContentLength += int64(attempt.tokenSize - 2)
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
	case tokenLoginPath, enrollmentsPath, podSessionsPath, releasePath, paneSessionsPath, paneReleasePath:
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
