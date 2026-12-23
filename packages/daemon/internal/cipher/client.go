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
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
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

// launcherService is the authorization_details "service" this daemon's token logins always
// request: a Legion daemon's launcher credential is a service credential, never an operator's own
// machine credential. It is also the request object's identifier, which the broker does not read
// for a token login: it names the credential after the token's ServiceAccount instead.
const launcherService = "legion-daemon"

// loginRetryInitial and loginRetryMax bound the wait after a token login that no wait of seconds
// changes: one the broker refused (any answer but an outage or a 200 with a body of the contract's
// shape, so every 4xx but a 408 and a 429), one a fault on the daemon's own side ended (a TLS
// handshake that failed or a TLS alert, or a host name that does not resolve — daemonSideFault),
// and one that could not be made at all (a token file that could not be read or was empty). The
// first wait is loginRetryInitial, each one after it doubles, up to loginRetryMax.
// unavailableRetryInitial and unavailableRetryMax bound the wait after a login the broker was not
// there to decide: one given no HTTP answer at all, or an outage from the broker or its front door
// (httpoutage.Is: a 5xx, a 408 or a 429). They bound it the same way and on the pod renewer's
// schedule: the broker is down, out of reach, cannot reach its database or will not take a login
// yet, nothing it decided needs a slower retry, and every pod enrollment waits on the login, so the
// daemon logs in again within seconds of the broker serving again. A 429 waits at least the
// Retry-After it names, the time until the broker's rate limit takes the login again, though never
// longer than loginRetryMax (loginRetry.failed); a 503 waits at least the Retry-After it names,
// the time until the broker reads again a key set it could not read, though never longer than
// maxRetryAfter (rateLimitWait). A login that succeeds resets both. No person sees a failed login,
// so nothing is asked of anyone while it retries.
// Package-level so tests can shrink them.
var (
	loginRetryInitial       = 30 * time.Second
	loginRetryMax           = 5 * time.Minute
	unavailableRetryInitial = 2 * time.Second
	unavailableRetryMax     = 10 * time.Second
)

// maxRetryAfter is the longest wait a 503's Retry-After closes a route for (awaitRoute), however
// long it asks: a minute, as the envoy module's clients read it, so no answer's large value, the
// broker's or a proxy's before it, holds the daemon's calls back for longer. The broker asks for
// the spacing of its reads of a key set it could not read, 5 s by default. A 429's on the token
// login keeps its own bound (loginRetry.failed).
const maxRetryAfter = time.Minute

// The routes this client calls whose token the broker checks against the key set of the token's
// issuer: the token login's ServiceAccount token, the pod enrolment's pod token (the renewal of a
// live enrolment included), and the pod-session registration's and its release's bearer. A broker
// that cannot read that key set answers 503 with a Retry-After, and each of these routes keeps its
// own moment before which no request goes to it (gatedRoute, awaitRoute).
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
	// MachineLauncher trades the daemon's host identity instead of reading a pod token.
	MachineLauncher func(context.Context) (string, *ecdsa.PrivateKey, error)

	state             atomic.Pointer[loginState]
	changed           chan struct{}
	changedOnce       sync.Once
	registrations     *wakepace.Limiter
	registrationsOnce sync.Once

	clock  clock.Clock
	gateMu sync.Mutex
	gates  map[string]routeGate
}

// loginState is one snapshot of the login: cred is the held launcher credential, nil before the
// first login wins and after the broker refuses it; failure is why no live credential is held —
// the latest login's failure, or the broker's refusal of the credential — "" once a login wins.
// A snapshot is never changed after it is stored; each change stores a new one.
type loginState struct {
	cred    *credential
	failure string
}

// snapshot is the login as it stands: the zero loginState before any login finished.
func (c *Client) snapshot() loginState {
	if s := c.state.Load(); s != nil {
		return *s
	}
	return loginState{}
}

// update stores next(the snapshot as it stands), loading it again when another store lands
// between the load and the swap; next answering false leaves the snapshot as it is.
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

// credential is a won launcher credential: the key it is bound to (which never leaves process
// memory), the id the broker answered, when it expires, and when the login loop renews it, halfway
// from the login that won it to its expiry.
type credential struct {
	key              *ecdsa.PrivateKey
	id               string
	expires, renewAt time.Time
}

// live reports whether c is a credential that has not expired at now.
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

// tokenLogin is one POST /v1/launcher-credentials/token, answering the credential the broker
// issued. A POST the broker gave no HTTP answer to, while ctx has not ended, or one answered with
// an outage (httpoutage.Is: a 5xx, a 408 or a 429), fails with a *brokerUnavailableError; the
// outage one wraps the answer's *APIError, and a 429's or a 503's carries the wait its Retry-After
// asks (rateLimitWait). A login not sent because the wait an earlier 503 asked for runs past ctx
// (awaitRoute), or because another call's 503 closed the route again after that wait and before
// the login was sent (send), fails with one too, carrying what is left of that wait. A transport
// failure that is a fault on the daemon's own side is wrapped the same way, and classify reads it
// out of the wrapper, so the login loop waits the long schedule for that one.
func (c *Client) tokenLogin(ctx context.Context) (*credential, error) {
	token, err := c.serviceToken()
	if err != nil {
		return nil, fmt.Errorf("agent-secrets login: %w", err)
	}
	// Before the request object is signed, so one signed after a wait is fresh.
	if err := c.awaitRoute(ctx, http.MethodPost, tokenLoginPath); err != nil {
		return nil, unansweredLogin(ctx, err)
	}
	var key *ecdsa.PrivateKey
	if held := c.snapshot().cred; held != nil {
		key = held.key
	} else if key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		return nil, fmt.Errorf("agent-secrets login: generate key: %w", err)
	}
	// The request object carries the wall clock's time, which the broker checks it against. The
	// credential's renewal instant is reckoned on the client's clock, which the login loop waits on.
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

// unansweredLogin is a token login that err ended before the broker answered it: while ctx has
// not ended, a *brokerUnavailableError, asking for what was left of the wait an earlier 503 asked
// for where the login was not sent for it (notBeforeError); once ctx has ended, which is the
// daemon stopping, err itself.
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

// rateLimitWait is the wait an answer of status asks for before the next request to its route,
// read from its Retry-After (RFC 9110 Section 10.2.3) at now: a number of seconds or an HTTP date,
// the time until which is the wait. Two outages that name their own wait are read. A 429, as the
// envoy module's helper reads only a 429's on its refresh: the broker's token login route answers
// one with the wait its buckets refill in, by default 30 s per source address or a minute per
// account; a wait too long for a time.Duration is the longest one, and loginRetry.failed caps it.
// And a 503, which every route that checks a token answers when the broker cannot read the key
// set of the token's issuer, with the spacing of its reads of that set; it is read as at most
// maxRetryAfter. It is zero for any other status, and where the answer names none, names a time
// already past or names neither form.
func rateLimitWait(status int, header http.Header, now time.Time) time.Duration {
	switch status {
	case http.StatusTooManyRequests:
		return retryAfterValue(header, now)
	case http.StatusServiceUnavailable:
		return min(retryAfterValue(header, now), maxRetryAfter)
	}
	return 0
}

// retryAfterValue is the wait header's Retry-After names at now, as rateLimitWait reads it.
func retryAfterValue(header http.Header, now time.Time) time.Duration {
	value := strings.TrimSpace(header.Get("Retry-After"))
	// ParseUint takes digits alone, no sign; ErrRange is a number of them past uint64's range.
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

// serviceToken is the daemon's projected ServiceAccount token as the file holds it now: read at
// every use, so the kubelet's rotation is always picked up. Its errors name neither the token nor
// the file's path, which runtime.kubernetes.agent_secrets.token_file sets and a token pasted there
// would be: a file that cannot be read is named by why (fileerr.Err), which still unwraps to the
// read's error.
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

// daemonSideFault reports whether err, from a login POST that got no HTTP answer, is a fault on
// the daemon's own side rather than a broker out of reach: a TLS failure — a handshake that failed
// (a certificate that does not verify: crypto/tls wraps a missing or wrong trust root, a host name
// that does not match and an expired certificate alike as *tls.CertificateVerificationError; or an
// answer that is not TLS at all), or a TLS alert on the handshake or on a later record, the far
// side's or one this client sent itself on an answer it could not take — and a host name that does
// not resolve. Nothing the daemon waits for fixes one of these: its trust store, its broker URL or
// its resolver has to change, so the login takes the long schedule, as the daemon's Dispatch
// client keeps the same certificate and alert shapes out of the class it waits out
// (TransportRefusal, internal/dispatch). Every other transport failure — a refused or reset
// connection, a timeout, an unreachable network, a resolver that failed for any other reason — is
// the broker out of reach, which the next seconds may fix.
//
// Two shapes are read as the standard library leaves them. net/http answers a plain-HTTP port with
// http.ErrSchemeMismatch in place of the tls.RecordHeaderError it read (net/http/client.go), so
// both of those are read here. An alert, the far side's or this client's own, is read by
// tlsalert.In.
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

// keepLoggedIn is Start's loop, retry counting the logins in a row that have failed so far and
// retryAt when the next is due after the latest failure: it logs in again when nextDue says, and
// recomputes that whenever a call wakes it. After a failed login it waits as retry says before the
// next, so a login the broker keeps refusing (a 4xx but a 408 and a 429), a token file it cannot
// read and a fault on the daemon's own side are retried at 30 s doubling to 5 min, and one the
// broker gives no HTTP answer, or an outage (a 5xx, a 408 or a 429), at 2 s doubling to 10 s, a 429
// at least as long as its Retry-After asks, at most 5 min, and a 503 at least as long as its
// Retry-After asks, at most a minute, never in a tight loop, whether or not a credential is still
// held. It waits on the client's clock (clockOrReal).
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

// retryAfter records a login that failed with err on its schedule and answers when the next login
// is due. It writes the one log line a failed login gets — the class, the schedule that class
// takes, the wait and the cause — because only a caller holding the schedule knows the wait, and a
// second line per failure is noise an operator reads. A login that failed while ctx was ending is
// the daemon stopping, and says nothing. The moment it answers is on the client's clock, which the
// login loop waits on.
func (c *Client) retryAfter(ctx context.Context, retry *loginRetry, err error) time.Time {
	class, wait := retry.failed(err)
	if ctx.Err() == nil {
		c.log().Error("agent-secrets: the token login failed; retrying",
			"class", string(class), "schedule", class.schedule(), "retry_in", wait, "error", err)
	}
	return c.clockOrReal().Now().Add(wait)
}

// nextDue is when the next login is due: with a live credential, the later of its renewal instant
// and retryAt (the wait after the last failed login, zero after one that won); with none, or an
// expired one, retryAt; and never before now.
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

// changes is the channel wake signals: one pending signal at most, so a burst of refusals wakes
// the login loop once.
func (c *Client) changes() chan struct{} {
	c.changedOnce.Do(func() { c.changed = make(chan struct{}, 1) })
	return c.changed
}

// wake tells the login loop a call found no live credential or the broker refused it.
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

// enrollmentBody is POST /v1/enrollments's body as the daemon sends it. Claim is newer than the
// rest, so a broker from before it refuses a body that carries it (withoutNewFields).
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

// withoutNewFields is b with every field a broker from before the claim does not declare left
// empty, which omitempty then leaves out of the JSON: the body such a broker enrols.
func (b enrollmentBody) withoutNewFields() enrollmentBody {
	b.Claim = ""
	return b
}

// refusesAnUnknownField reports whether a broker answered status and raw, cut where do's bound cut
// it, the way a broker from before a field refuses a body carrying it: 400 INVALID_ENROLLMENT
// naming an unknown field, since its readJSON decodes the body with DisallowUnknownFields.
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

// EnrollTmux creates a key for one launch. Only the public thumbprint goes to
// the broker, and the returned private key is for this enrollment alone.
func (c *Client) EnrollTmux(ctx context.Context, claim string, generation int64) (string, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", nil, err
	}
	jkt, err := PublicKeyThumbprint(&key.PublicKey)
	if err != nil {
		return "", nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", nil, err
	}
	body := struct {
		Kind       string `json:"kind"`
		RuntimeID  string `json:"runtime_id"`
		Claim      string `json:"claim"`
		Thumbprint string `json:"thumbprint"`
		Generation int64  `json:"generation"`
	}{"tmux", claim, claim, jkt, generation}
	status, raw, cut, err := c.doProof(ctx, http.MethodPost, enrollmentsPath, body, answerBytes)
	if err != nil {
		return "", nil, err
	}
	if status != http.StatusCreated && status != http.StatusOK {
		return "", nil, refusal(status, raw, cut)
	}
	var answer enrollmentAnswer
	if cut || json.Unmarshal(raw, &answer) != nil || answer.EnrollmentID == "" {
		return "", nil, errors.New("the broker did not return the tmux enrollment id")
	}
	return answer.EnrollmentID, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// GitHubRoleStep recovers the broker's previous step, including an ended step.
func (c *Client) GitHubRoleStep(ctx context.Context, id string) (string, bool, error) {
	status, raw, cut, err := c.doProof(ctx, http.MethodGet, "/v1/enrollments/"+url.PathEscape(id)+"/github-role-step", nil, answerBytes)
	if err != nil {
		return "", false, err
	}
	if status != http.StatusOK {
		return "", false, refusal(status, raw, cut)
	}
	var state struct {
		Step   *string `json:"step"`
		Active *bool   `json:"active"`
	}
	if cut || json.Unmarshal(raw, &state) != nil || state.Step == nil || state.Active == nil || (*state.Active && *state.Step == "") {
		return "", false, errors.New("the broker did not return the GitHub role step")
	}
	return *state.Step, *state.Active, nil
}

// SetGitHubRoleStep records a step with the daemon's launcher proof. The pod receives
// neither that credential nor the authority to choose the profile.
func (c *Client) SetGitHubRoleStep(ctx context.Context, id, step, previous, role string, active bool) error {
	body := struct {
		Step         string `json:"step"`
		PreviousStep string `json:"previous_step,omitempty"`
		Role         string `json:"role,omitempty"`
		Active       bool   `json:"active"`
	}{step, previous, role, active}
	status, raw, cut, err := c.doProof(ctx, http.MethodPut, "/v1/enrollments/"+url.PathEscape(id)+"/github-role-step", body, answerBytes)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		return refusal(status, raw, cut)
	}
	return nil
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

// carriedAnswerBytes bounds the Carried answer the daemon reads, in place of answerBytes, which
// holds about 390 rows of 36-byte ids and would cut a longer answer short (side review of #4355).
// The broker answers at most 4,096 ids a question (envoy's enroll.MaxCarriedSessionIDs), each of
// at most 255 bytes; one row of the longest id, every byte written as JSON's longest escape, is
// under 1,700 bytes, so 8 MiB holds a row for each of 4,096 such ids. A longer answer is a
// CarriedAnswerTooLargeError.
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

// podSessionBody is POST /v1/oauth/exchange/pod-sessions's body: the pod's own projected token for
// the broker's audience, which names the pod (its account and uid), the session name that pod may
// trade under, the RFC 7638 thumbprint of the role's own key, which binds the registration to
// that key (the broker refuses a trade for the session proved with any other), and the launch
// generation of the process the registration is for, by which the broker orders two processes'
// writes of one registration: it writes one only when its generation is at least the one it holds.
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

// registerPodSession also reports whether the broker answered, even when its answer could not
// be read as a registration. A failure before an HTTP answer leaves answered false.
func (c *Client) registerPodSession(ctx context.Context, podUID, podToken, session, thumbprint string, generation int64) (expires time.Time, answered bool, err error) {
	if thumbprint == "" {
		return time.Time{}, false, &MissingThumbprintError{Session: session}
	}
	token, err := c.serviceToken()
	if err != nil {
		return time.Time{}, false, fmt.Errorf("agent-secrets registration: %w", err)
	}
	// send only checks the route, never waiting for it, so the call waits for it here.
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

// maxReleasedSessions and maxReleaseBodyBytes are the broker's bounds of one release
// (ReleasePodSessions): the most entries its session list may hold, counted as sent (envoy's
// maxReleasedSessions), and the longest body the broker reads (envoy's maxJSONBodyBytes). A claim
// holds at most 2,048 names (supervise.MaxHeldNamesPerClaim) of at most 255 bytes
// (claim.MaxSessionNameBytes), about half a MiB as JSON, so one call carries every name a release
// frees under both.
const (
	maxReleasedSessions = 4096
	maxReleaseBodyBytes = 1 << 20
)

// podSessionReleaseBody is POST /v1/oauth/exchange/pod-sessions/release's body: the session names
// whose registrations by this daemon the broker releases.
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

// doProof signs a launcher proof over this call with the held credential's key and sends it as
// the Proof header — never Authorization, which only the pod-session routes read. It takes
// no lock: a renewal proves the same key again, so the broker keeps the credential's id and key
// and a proof in flight during one stays valid. With no live credential it wakes the login loop
// and answers NO_MACHINE_CREDENTIAL. A 401 (LAUNCHER_INVALID) clears the credential that failed,
// wakes the login loop, and answers NO_MACHINE_CREDENTIAL; a 401 on a credential a login already
// replaced clears nothing. It reads the answer as do does, and answers whether do's bound cut it.
// A call to a gated route (gatedRoute) waits for the route first (awaitRoute), so the proof it
// signs after that wait is fresh.
func (c *Client) doProof(ctx context.Context, method, path string, body any, limit int) (int, []byte, bool, error) {
	if gatedRoute(path) {
		if err := c.awaitRoute(ctx, method, path); err != nil {
			return 0, nil, false, err
		}
	}
	if c.MachineLauncher != nil {
		id, key, err := c.MachineLauncher(ctx)
		if err != nil {
			return 0, nil, false, err
		}
		if id == "" || key == nil {
			return 0, nil, false, errors.New("the broker did not issue a launcher credential to this daemon")
		}
		proof, err := signLauncherProof(key, id, method, c.URL+path, time.Now())
		if err != nil {
			return 0, nil, false, err
		}
		status, _, raw, cut, err := c.do(ctx, method, path, body, limit, func(req *http.Request) {
			req.Header.Set("Proof", proof)
		})
		return status, raw, cut, err
	}
	cred := c.snapshot().cred
	// Whether the credential is live is read on the client's clock, as the login loop reads it
	// (nextDue), so a call that finds none wakes a loop that finds none either. The proof carries
	// the wall clock's time, which the broker checks it against.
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

// backoff is a wait after failed consecutive logins: initial after the first, doubled for each one
// after it, never more than most.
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

// loginRetry is the login loop's wait after failed logins, on two schedules. short counts the run
// of logins the broker was not there to decide — no HTTP answer, or an outage (a 5xx, a 408 or a
// 429) from the broker or its front door — at unavailableRetryInitial doubling to
// unavailableRetryMax, because the broker serving again is all such a login waits for; a 429 waits
// at least the Retry-After it names, though never longer than long's most, since the broker's 429
// says when its bucket takes the login again. long counts the run of every other failed login —
// the broker's refusal, a fault on the daemon's own side, and a login that could not be made at
// all — at loginRetryInitial doubling to loginRetryMax, because no wait of seconds changes one of
// those. A failure of one kind ends the other kind's run, so when the kind changes, that kind's
// schedule starts fresh; a login that wins ends both.
type loginRetry struct {
	short, long backoff
}

// newLoginRetry is a loginRetry under the bounds the retry variables hold now.
func newLoginRetry() loginRetry {
	return loginRetry{
		short: backoff{initial: unavailableRetryInitial, most: unavailableRetryMax},
		long:  backoff{initial: loginRetryInitial, most: loginRetryMax},
	}
}

// loginClass is what a failed login was, as its one log line names it.
type loginClass string

const (
	// brokerUnavailable: the broker was not there to decide — no HTTP answer, or an outage.
	brokerUnavailable loginClass = "broker-unavailable"
	// daemonSide: the fault is on the daemon's own side (daemonSideFault).
	daemonSide loginClass = "daemon-side-fault"
	// brokerRefusal: the broker answered and refused the login.
	brokerRefusal loginClass = "broker-refusal"
	// loginNotMade: no login reached a decision — the token file, the key, the request object, or
	// an answer that is not the contract's shape.
	loginNotMade loginClass = "login-not-made"
)

// classify sorts a failed login into its class. A fault on the daemon's own side is read first:
// tokenLogin wraps every transport failure that was not ctx ending as a *brokerUnavailableError,
// and daemonSideFault reads such a fault out of that wrapper, since errors.As walks Unwrap. An
// outage (a 5xx, a 408 or a 429) is a *brokerUnavailableError around the answer's *APIError, so
// the broker's absence is read before its refusal.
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

// short answers whether c takes the short schedule, which only a broker that was not there to
// decide does. It is the one place that decides, so the backoff a failure counts against and
// the word its log line carries can never say different things.
func (c loginClass) short() bool { return c == brokerUnavailable }

// schedule is the word the log line carries for c's schedule.
func (c loginClass) schedule() string {
	if c.short() {
		return "short"
	}
	return "long"
}

// failed records a login that failed with err and answers its class and the wait before the next.
// The class names which of the two backoffs counts the failure; the other kind's run has ended,
// and starts fresh when it comes again. A 429's or a 503's Retry-After
// (brokerUnavailableError.asked) raises the wait to what it asks, at most long's most; a 503's is
// at most maxRetryAfter already (rateLimitWait).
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

// won records a login that won a credential.
func (r *loginRetry) won() { r.short.failed, r.long.failed = 0, 0 }

// brokerUnavailableError is a token login the broker gave no answer this client could read: the
// POST failed before a response came back, or while it was read, or it was answered with an
// outage (a 5xx, a 408 or a 429), by the broker or by a front door with no broker behind it, or it
// was not sent for the wait an earlier 503 asked for (notBeforeError). err is the transport's
// error, which names the route and never the token or the request object, the outage answer's
// *APIError, or the *notBeforeError; its message is err's. asked is the wait a 429's or a 503's
// Retry-After asks for (rateLimitWait), or what was left of the earlier 503's wait
// (notBeforeError), zero for every other failure. A transport failure that is a fault on the
// daemon's own side comes wrapped in one of these too, and classify reads it out again
// (daemonSideFault), so it is no sign on its own that waiting a few seconds is what the login
// needs.
type brokerUnavailableError struct {
	err   error
	asked time.Duration
}

func (e *brokerUnavailableError) Error() string { return e.err.Error() }

func (e *brokerUnavailableError) Unwrap() error { return e.err }

// noCredentialError is the fail-closed refusal Enroll/Revoke return with no live launcher
// credential: non-permanent, naming why — the latest login's failure, the broker's refusal of the
// credential, its expiry, or that no login has finished — never the key, the token or the
// credential id.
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

// answerBytes bounds the answer of every broker call but Carried (carriedAnswerBytes): none of
// their answers comes near it, and a longer one is cut there.
const answerBytes = 1 << 16

// do sends one broker call with body encoded as JSON, nil for none, and reads its answer as send
// does.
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

// send sends one broker call whose JSON body is already encoded, nil for none, and reads its
// answer through redact.ReadBounded: its status, its headers, its first limit bytes, and whether
// the bound cut it, which a caller that must tell a whole answer from one cut short reads
// (Carried), and so does refusal, which quotes a body that is not the contract's shape; every
// other caller reads the cut body as its contract's shape or not. Of the callers only the token
// login reads the headers (rateLimitWait). A read that fails is an error, keeping the status so
// the caller can distinguish a broken answer from a call the broker never answered.
//
// A call to a gated route (gatedRoute) has waited for the route already, before it signed or built
// what it sends (awaitRoute), and is not sent while the route is closed: a 503 another call's
// answer brought since then answers a *notBeforeError at once, so nothing already signed is held
// here for the wait. The route's answer, its Retry-After read here, may close it again
// (closeRoute), so no request goes to it before the wait a 503 asked for has passed, whichever
// call's answer asked for it.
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

// gatedRoute reports whether path is one of the routes a 503's Retry-After closes: tokenLoginPath,
// enrollmentsPath, podSessionsPath and releasePath.
func gatedRoute(path string) bool {
	switch path {
	case tokenLoginPath, enrollmentsPath, podSessionsPath, releasePath:
		return true
	}
	return false
}

// routeGate is a gated route's not-before moment: the broker answered a request to it 503 with a
// Retry-After, and no request goes to it before until. outage is that answer.
type routeGate struct {
	until  time.Time
	outage *APIError
}

// notBeforeError is a call this client sent nothing for: the broker answered a request to its
// route 503 with a Retry-After, left of whose wait was still to run, and the call's context ended,
// or had a deadline, before that wait did (awaitRoute); or, where raced is set, the call had
// waited for the route and another call's 503 closed it again before this one was sent (send). It
// unwraps to that 503's *APIError, so it is no permanent refusal (APIError.Permanent): the call may
// be made again once the wait has passed.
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

// clockOrReal is the client's clock: clock.Real where none is set.
func (c *Client) clockOrReal() clock.Clock {
	if c.clock != nil {
		return c.clock
	}
	return clock.Real()
}

// routeWait is what is left at now of the wait the broker's last 503 on path asked for, and that
// answer: zero and nil once the wait has passed, and for a route no such answer closed.
func (c *Client) routeWait(path string, now time.Time) (time.Duration, *APIError) {
	c.gateMu.Lock()
	defer c.gateMu.Unlock()
	if gate, ok := c.gates[path]; ok && now.Before(gate.until) {
		return gate.until.Sub(now), gate.outage
	}
	return 0, nil
}

// closeRoute records the broker's answer of status, header and body (raw, cut where do's bound cut
// it) to a request to path: a 503 whose Retry-After names a wait (rateLimitWait, at most
// maxRetryAfter) closes the route until that wait has passed on the client's clock, with the
// answer as its outage. Any other answer leaves the route as it is.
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

// awaitRoute holds a call to path until the route's not-before moment (routeWait) has passed on
// the client's clock, and answers nil then, or at once where none is set. A call whose ctx has a
// deadline that does not leave the wait, read as what is left of it on the wall clock, sends
// nothing and answers a *notBeforeError at once; one whose ctx ends during the wait answers one
// then. The wait holds no lock, so no other call waits behind it. Each call to a gated route makes
// it before it signs or builds what it sends (tokenLogin, doProof, RegisterPodSession,
// ReleasePodSessions), and send only checks the route again, never waiting.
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

// refusal is the broker's error body as an *APIError; a body that is not the contract's shape
// still yields one, with the status and the body's text as its message. raw is the body as do read
// it, and cut whether do's bound cut it, which can stop inside a URL before its "@": the message
// is what redact.Read keeps of raw.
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
