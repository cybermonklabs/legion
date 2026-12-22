package cipherclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/ctxlock"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/internal/serverwait"
)

// AccountSessionConfig is one AccountSession.
type AccountSessionConfig struct {
	// Broker is the broker's base URL, with or without the slashes it ends in, which
	// NewAccountSession drops as New does.
	Broker cipheraddr.Address
	// Account is the Google service account whose identity token each registration trades: the
	// broker maps it to the service the session serves as.
	Account string
	// Session is the session name each trade names: a VM service's entry in the broker fixes none,
	// and the broker refuses a machine's trade that names none.
	Session string
	// Reason is the reason each request signs, which the broker records beside its grant.
	Reason string
	// IAMCredentialsURL is where Account's identity token is minted: Google's own when empty.
	IAMCredentialsURL string
	// HTTP is the client the broker and IAM calls go out on; nil is http.DefaultClient.
	HTTP *http.Client
	// Log reports registration, failed renewal, and stale-policy retries. Nil is slog.Default().
	Log *slog.Logger
	// PodToken and PodService enroll the pod instead of trading a Google account token.
	PodToken   ProjectedToken
	PodService string
}

// AccountSession is an in-process broker enrollment and the grants it requests. It registers
// on first use, renews once half the lease has passed, and registers again if the broker no
// longer holds it. A caller waits for a concurrent call only while its own context lives.
type AccountSession struct {
	cfg    AccountSessionConfig
	http   *http.Client
	log    *slog.Logger
	host   string
	now    func() time.Time
	access oauth2.TokenSource

	// mu is held across a call's broker calls, a trade of up to its whole bound among them, so a
	// call waits for it only while its own context lives (LockContext).
	mu            ctxlock.Mutex
	current       *accountSession
	registrations int
}

// accountSession is one enrollment of a key.
type accountSession struct {
	key        *ecdsa.PrivateKey
	enrollment string
	renewAt    time.Time
}

// AirlockRelease is a grant of one name released in the airlock's form: the placeholder that
// stands for the value in a call the airlock proxy carries, the proxy password that admits such a
// call, and when the grant ends (zero for when its session does).
//
// Registered says the call registered a session, or tried to: the broker held no live session of
// this one's before it, so every grant released earlier has ended. AirlockGrant sets it beside an
// error too.
type AirlockRelease struct {
	Placeholder   string
	ProxyPassword string
	ExpiresAt     time.Time
	Registered    bool
}

var ErrInvalidPodService = errors.New("the broker service name is not valid")

// NewAccountSession is the session cfg describes, registered on first use.
func NewAccountSession(cfg AccountSessionConfig) (*AccountSession, error) {
	cfg.Broker = cipheraddr.New(WithoutTrailingSlashes(strings.TrimSpace(cfg.Broker.Raw())))
	switch {
	case cfg.Broker.Empty():
		return nil, errors.New("cipherclient: an account session names no broker")
	case !TrustedBrokerURL(cfg.Broker.Raw()):
		return nil, errors.New("cipherclient: an account session's broker must be an https URL, or http on a loopback host")
	case cfg.PodToken.Path != "" && (cfg.PodService == "" || cfg.Account != "" || cfg.Session != ""):
		return nil, errors.New("cipherclient: a projected pod token requires a broker service and no Google account or session name")
	case cfg.PodToken.Path == "" && cfg.PodService != "":
		return nil, errors.New("cipherclient: a pod session needs a projected token file")
	case cfg.PodService != "" && !record.ValidService(cfg.PodService):
		return nil, ErrInvalidPodService
	case cfg.PodService == "" && cfg.Account == "":
		return nil, errors.New("cipherclient: an account session names no account")
	case cfg.PodService == "" && cfg.Session == "":
		return nil, errors.New("cipherclient: an account session names no session")
	case cfg.Reason == "":
		return nil, errors.New("cipherclient: an account session names no reason")
	}
	var host string
	var access oauth2.TokenSource
	if cfg.PodService == "" {
		var err error
		host, err = os.Hostname()
		if err != nil {
			return nil, fmt.Errorf("cipherclient: read this host's name, which names the session's runtime: %w", err)
		}
		access = oauth2.ReuseTokenSource(nil, googleidentity.AccessTokenSource())
	}
	httpClient := cfg.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	return &AccountSession{
		cfg: cfg, http: redirects.Refused(httpClient), log: log, host: host, now: time.Now,
		access: access,
	}, nil
}

// TrustedBrokerURL is whether raw is a broker URL a session may send an identity token to: https,
// or plain http on a loopback host. The broker names the audience the token is minted for, so
// whoever answers a plain-http URL on the network could take a token good for themselves.
func TrustedBrokerURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		host := u.Hostname()
		if strings.EqualFold(host, "localhost") {
			return true
		}
		addr, err := netip.ParseAddr(host)
		return err == nil && addr.IsLoopback()
	}
	return false
}

// AirlockGrant asks for name alone on the session and releases its grant in the airlock's form. A
// request the broker denies is an error naming the broker's reason; one it holds for an approver
// is cancelled, since the caller waits for nobody. A release that hands the value over itself, or
// names no placeholder, is refused.
func (s *AccountSession) AirlockGrant(ctx context.Context, name string) (AirlockRelease, error) {
	if err := s.mu.LockContext(ctx); err != nil {
		return AirlockRelease{}, fmt.Errorf("wait for the session, which another call holds: %w", err)
	}
	defer s.mu.Unlock()
	registrations := s.registrations
	release, err := s.airlockGrant(ctx, name)
	release.Registered = s.registrations != registrations
	return release, err
}

func (s *AccountSession) airlockGrant(ctx context.Context, name string) (AirlockRelease, error) {
	answer, err := s.requestAndRelease(ctx, name, nil)
	if err != nil {
		return AirlockRelease{}, err
	}
	if _, handed := answer.Values[name]; handed {
		return AirlockRelease{}, errors.New("the broker handed the value over itself, where the caller reaches it through the airlock proxy alone")
	}
	if answer.Airlock == nil || answer.Airlock.ProxyPassword == "" || answer.Airlock.Names[name].Value == "" {
		return AirlockRelease{}, errors.New("the broker released no placeholder behind the airlock proxy")
	}
	release := AirlockRelease{Placeholder: answer.Airlock.Names[name].Value, ProxyPassword: answer.Airlock.ProxyPassword}
	if answer.ExpiresAt != nil {
		release.ExpiresAt = *answer.ExpiresAt
	}
	return release, nil
}

func (s *AccountSession) requestAndRelease(ctx context.Context, name string, locations []string) (releaseAnswer, error) {
	session, err := s.liveSession(ctx)
	if err != nil {
		return releaseAnswer{}, err
	}
	answer, err := s.request(ctx, session, name, locations)
	if notLive(err) {
		if session, err = s.register(ctx); err != nil {
			return releaseAnswer{}, err
		}
		answer, err = s.request(ctx, session, name, locations)
	}
	if err != nil {
		return releaseAnswer{}, err
	}
	switch {
	case answer.State == "granted" && answer.GrantID != nil:
	case answer.State == "pending":
		if cancelErr := s.cancel(ctx, session, answer.RequestID); cancelErr != nil {
			return releaseAnswer{}, fmt.Errorf("the broker holds the request for an approver, and cancelling it failed: %w", cancelErr)
		}
		return releaseAnswer{}, errors.New("the broker held the request for an approver, so it was cancelled")
	default:
		detail := ""
		if answer.Detail != nil {
			detail = ": " + s.cfg.Broker.Words(*answer.Detail)
		}
		return releaseAnswer{}, fmt.Errorf("the request is %s%s", s.cfg.Broker.Words(answer.State), detail)
	}
	return s.release(ctx, session, *answer.GrantID)
}

// Renew a held session halfway through its lease. A pod must prove its current identity on
// renewal, so do not ask for a new grant under the old lease if that proof was refused.
func (s *AccountSession) liveSession(ctx context.Context) (*accountSession, error) {
	if s.current == nil {
		return s.register(ctx)
	}
	if s.now().Before(s.current.renewAt) {
		return s.current, nil
	}
	err := s.renew(ctx, s.current)
	if notLive(err) {
		return s.register(ctx)
	}
	if err != nil {
		if s.cfg.PodService != "" {
			return nil, fmt.Errorf("renew the pod's session: %w", err)
		}
		s.log.WarnContext(ctx, "cipherclient: account session renewal failed", "broker", s.cfg.Broker, "session", s.cfg.Session, "enrollment", s.current.enrollment, "error", err)
	}
	return s.current, nil
}

// accountIdentity is an account's Google identity token as the trade presents it: one IAM
// Credentials generateIdToken for audience, with includeEmail set, that spends this machine's own
// access token, which access reads from its metadata server and reuses until it expires.
type accountIdentity struct {
	account, audience, iamURL string
	http                      *http.Client
	access                    oauth2.TokenSource
}

func (a accountIdentity) Token(ctx context.Context) (string, string, error) {
	access, err := a.access.Token()
	if err != nil {
		return "", "", fmt.Errorf("read this machine's own access token, which mints the identity token of %s: %w", a.account, err)
	}
	token, err := generateIDToken(ctx, a.http, a.iamURL, a.account, a.account, a.audience, access.AccessToken)
	if err != nil {
		return "", "", err
	}
	return token, oauthwire.SubjectTokenTypeGoogle, nil
}

func (a accountIdentity) Describe() string {
	return "the Google identity token of " + a.account
}

// register drops the previous session even if its replacement cannot be made.
func (s *AccountSession) register(ctx context.Context) (*accountSession, error) {
	s.current = nil
	s.registrations++
	if s.cfg.PodService != "" {
		return s.registerPod(ctx)
	}
	audience, err := s.audience(ctx)
	if err != nil {
		return nil, err
	}
	identity := accountIdentity{account: s.cfg.Account, audience: audience, iamURL: s.cfg.IAMCredentialsURL, http: s.http, access: s.access}
	key, err := proof.NewKey()
	if err != nil {
		return nil, err
	}
	trader, err := New(Config{
		BrokerURL: s.cfg.Broker, Key: key, Subject: identity, Session: s.cfg.Session, HTTP: s.http, Log: s.log,
	})
	if err != nil {
		return nil, err
	}
	token, err := trader.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("trade %s's identity token: %w", s.cfg.Account, err)
	}
	if token.CredentialID == "" {
		return nil, errors.New("the broker took the identity token and named no launcher credential")
	}
	// Each registration trades with a new key, and the broker keys a machine's credential by its
	// account and key, so the new session never meets the enrollment of the old. The broker refuses
	// a second key for a runtime whose enrollment is live under one credential, so each key enrolls
	// for a runtime of its own, this host and a random suffix, which keeps that true were a key
	// ever used twice.
	return s.enroll(ctx, key, key, token.CredentialID, map[string]string{"kind": "session", "runtime_id": s.host + ":" + rand.Text()})
}

func (s *AccountSession) enroll(ctx context.Context, key, launcher *ecdsa.PrivateKey, credential string, fields map[string]string) (*accountSession, error) {
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	fields["thumbprint"] = thumbprint
	body, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	raw, err := s.call(ctx, http.MethodPost, "/v1/enrollments", body, func(method, target string) (string, error) {
		return proof.SignLauncher(launcher, credential, method, target, s.now())
	})
	if err != nil {
		return nil, fmt.Errorf("enroll the session: %w", err)
	}
	var enrolled struct {
		EnrollmentID   string    `json:"enrollment_id"`
		LeaseExpiresAt time.Time `json:"lease_expires_at"`
	}
	if err := json.Unmarshal(raw, &enrolled); err != nil || enrolled.EnrollmentID == "" || url.PathEscape(enrolled.EnrollmentID) != enrolled.EnrollmentID {
		return nil, errors.New("the broker enrolled the session and named no usable enrollment")
	}
	s.current = &accountSession{key: key, enrollment: enrolled.EnrollmentID, renewAt: s.renewalAt(enrolled.LeaseExpiresAt)}
	s.log.InfoContext(ctx, "cipherclient: account session registered", "broker", s.cfg.Broker, "account", s.cfg.Account, "session", s.cfg.Session, "service", s.cfg.PodService, "enrollment", enrolled.EnrollmentID)
	return s.current, nil
}

// renewalAt is when a lease that ends at end is renewed: half of what is left of it.
func (s *AccountSession) renewalAt(end time.Time) time.Time {
	now := s.now()
	if !end.After(now) {
		return now
	}
	return now.Add(end.Sub(now) / 2)
}

// audience is the Google exchange audience GET /v1/settings names, which the account's token is
// minted for.
func (s *AccountSession) audience(ctx context.Context) (string, error) {
	raw, err := s.call(ctx, http.MethodGet, "/v1/settings", nil, nil)
	if err != nil {
		return "", fmt.Errorf("read the broker's Google exchange audience: %w", err)
	}
	var settings struct {
		GoogleExchangeAudience string `json:"google_exchange_audience"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return "", errors.New("the broker's settings are not JSON")
	}
	if settings.GoogleExchangeAudience == "" {
		return "", errors.New("the broker names no Google exchange audience, so it takes no machine's identity token")
	}
	return settings.GoogleExchangeAudience, nil
}

// renew extends session's lease.
func (s *AccountSession) renew(ctx context.Context, session *accountSession) error {
	var body []byte
	if s.cfg.PodService != "" {
		token, _, err := s.cfg.PodToken.Token(ctx)
		if err != nil {
			return err
		}
		body, err = json.Marshal(map[string]string{"pod_token": token})
		if err != nil {
			return err
		}
	}
	raw, err := s.sessionCall(ctx, session, http.MethodPost, "/v1/enrollments/"+session.enrollment+"/renew", body)
	if err != nil {
		return err
	}
	var renewed struct {
		LeaseExpiresAt time.Time `json:"lease_expires_at"`
	}
	if err := json.Unmarshal(raw, &renewed); err != nil {
		return errors.New("the broker's renewal is not JSON")
	}
	session.renewAt = s.renewalAt(renewed.LeaseExpiresAt)
	return nil
}

// requestAnswer is POST /v1/requests's answer, as far as the session reads it.
type requestAnswer struct {
	RequestID string  `json:"request_id"`
	State     string  `json:"state"`
	GrantID   *string `json:"grant_id"`
	Detail    *string `json:"detail"`
}

func (s *AccountSession) request(ctx context.Context, session *accountSession, name string, locations []string) (requestAnswer, error) {
	details := record.SecretDetails([]string{name}, locations)
	raw, err := RetryPolicyStale(ctx, s.log, "request a grant", func(ctx context.Context) ([]byte, error) {
		object, err := record.Sign(session.key, s.cfg.Broker.Raw(), details, s.cfg.Reason, "", nil, s.now())
		if err != nil {
			return nil, fmt.Errorf("sign the request: %w", err)
		}
		body, err := json.Marshal(map[string]string{"request": object})
		if err != nil {
			return nil, err
		}
		return s.sessionCall(ctx, session, http.MethodPost, "/v1/requests", body)
	})
	if err != nil {
		return requestAnswer{}, err
	}
	var answer requestAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return requestAnswer{}, errors.New("the broker's answer to the request is not JSON")
	}
	return answer, nil
}

// cancel ends request id, which the broker holds for an approver.
func (s *AccountSession) cancel(ctx context.Context, session *accountSession, id string) error {
	if id == "" || url.PathEscape(id) != id {
		return errors.New("the broker named no usable request id")
	}
	_, err := s.sessionCall(ctx, session, http.MethodPost, "/v1/requests/"+id+"/cancel", nil)
	return err
}

// releaseAnswer is POST /v1/grants/{id}/values's answer, as far as the session reads it.
type releaseAnswer struct {
	grantID       string
	Values        map[string]string              `json:"values"`
	ExpiresAt     *time.Time                     `json:"expires_at"`
	Locations     []string                       `json:"locations"`
	GitHubLeftOut map[string]map[string][]string `json:"github_left_out"`
	Airlock       *struct {
		ProxyPassword string `json:"proxy_password"`
		Names         map[string]struct {
			Value string `json:"value"`
		} `json:"names"`
	} `json:"airlock"`
}

func (s *AccountSession) release(ctx context.Context, session *accountSession, id string) (releaseAnswer, error) {
	if id == "" || url.PathEscape(id) != id {
		return releaseAnswer{}, errors.New("the broker named no usable grant id")
	}
	path := "/v1/grants/" + id + "/values"
	raw, err := RetryPolicyStale(ctx, s.log, "release a grant", func(ctx context.Context) ([]byte, error) {
		return s.sessionCall(ctx, session, http.MethodPost, path, nil)
	})
	if err != nil {
		return releaseAnswer{}, fmt.Errorf("release the grant: %w", err)
	}
	var answer releaseAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return releaseAnswer{}, errors.New("the broker's release is not JSON")
	}
	answer.grantID = id
	return answer, nil
}

// sessionCall is call with session's proof.
func (s *AccountSession) sessionCall(ctx context.Context, session *accountSession, method, path string, body []byte) ([]byte, error) {
	return s.call(ctx, method, path, body, func(method, target string) (string, error) {
		return proof.Sign(session.key, session.enrollment, method, target, s.now())
	})
}

// SessionRefusal is a broker answer to an account session's call that is not 2xx: its status and
// its error envelope's code as the broker sent them. It prints the code and the broker's words as
// the broker's address lets them print, since whoever answers at an address that carries a
// credential can repeat it.
type SessionRefusal struct {
	Status     int
	Code       string
	said       string
	shown      string
	retryAfter time.Duration
}

func (r *SessionRefusal) Error() string {
	if r.Code == "" {
		return fmt.Sprintf("the broker answered HTTP %d", r.Status)
	}
	return fmt.Sprintf("the broker answered HTTP %d %s", r.Status, r.shown)
}

// PolicyStaleRetryAfter reads the wait from a stale-policy refusal alone.
func (r *SessionRefusal) PolicyStaleRetryAfter() (time.Duration, bool) {
	return r.retryAfter, IsPolicyStale(r.Status, r.Code)
}

// notLive reports whether err is the broker's refusal of a session it no longer holds: the renew
// route's ENROLLMENT_NOT_LIVE, or every other route's PROOF_INVALID saying "not live".
func notLive(err error) bool {
	var refusal *SessionRefusal
	return errors.As(err, &refusal) && (refusal.Code == "ENROLLMENT_NOT_LIVE" ||
		refusal.Code == "PROOF_INVALID" && strings.Contains(refusal.said, "not live"))
}

// call sends one broker call, signed by sign where it is set, and answers the body of a 2xx
// answer; any other answer is a *SessionRefusal.
func (s *AccountSession) call(ctx context.Context, method, path string, body []byte, sign func(method, target string) (string, error)) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	broker := s.cfg.Broker
	target := broker.Raw() + path
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, broker.Error(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if sign != nil {
		signed, err := sign(method, target)
		if err != nil {
			return nil, fmt.Errorf("sign the proof: %w", err)
		}
		req.Header.Set("Proof", signed)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, broker.Call(target), broker.Cause(err))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%s %s: read the answer: %w", method, broker.Call(target), broker.Cause(err))
	}
	if resp.StatusCode/100 == 2 {
		return raw, nil
	}
	var envelope struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &envelope)
	var retryAfter time.Duration
	if IsPolicyStale(resp.StatusCode, envelope.Code) {
		retryAfter, _ = serverwait.Read(resp.Header, time.Now())
	}
	return nil, fmt.Errorf("%s %s: %w", method, broker.Call(target), &SessionRefusal{
		Status: resp.StatusCode, Code: envelope.Code, said: envelope.Error,
		shown:      broker.Words(envelope.Code + ": " + envelope.Error),
		retryAfter: retryAfter,
	})
}
