package approval

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/hold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

const (
	sessionCookie = "__Host-broker-session"
	signInCookie  = "__Host-broker-signin"
	signInMaxAge  = 10 * time.Minute
	secretBytes   = 32
	maxFormBytes  = 64 << 10
)

//go:embed templates/*.html assets/approve.css
var files embed.FS

var (
	pages      = template.Must(template.ParseFS(files, "templates/*.html"))
	stylesheet = mustRead("assets/approve.css")
)

func mustRead(name string) []byte {
	b, err := files.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return b
}

type SignIn struct {
	Issuer          string
	ClientID        string
	ClientSecret    string
	Domain          string
	SessionLifetime time.Duration
}

type Config struct {
	SignIn          SignIn
	PublicURL       string
	MachineLoginURL string
	Store           *store.Store
	Machine         *requests.Machine
	Hold            *hold.Gate
	Clock           clock.Clock
	WaitArm         oidc.WaitArm
}

type Page struct {
	cfg         Config
	origin      string
	redirectURL string

	signIn *oidc.CodeFlow
}

func New(cfg Config) (*Page, error) {
	u, err := url.Parse(cfg.PublicURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("approval: the public URL %q is not an absolute http(s) URL", cfg.PublicURL)
	}
	if cfg.Store == nil || cfg.Machine == nil {
		return nil, errors.New("approval: the page needs the store and the request machine")
	}
	signIn := oidc.NewCodeFlow(cfg.SignIn.Issuer, cfg.SignIn.ClientID, cfg.SignIn.ClientSecret, cfg.SignIn.Domain, oidc.WithWaitArm(cfg.WaitArm))
	if cfg.Clock != nil {
		signIn.SpaceFailuresOn(cfg.Clock)
	}
	return &Page{
		cfg: cfg, origin: originOf(u), redirectURL: strings.TrimRight(cfg.PublicURL, "/") + "/signin/callback",
		signIn: signIn,
	}, nil
}

func (p *Page) pageClock() clock.Clock {
	if p.cfg.Clock == nil {
		return clock.Real()
	}
	return p.cfg.Clock
}

func originOf(u *url.URL) string {
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if port == "" || scheme == "https" && port == "443" || scheme == "http" && port == "80" {
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		return scheme + "://" + host
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

type Session struct {
	Login  string
	secret []byte
}

func (s Session) live() bool { return s.Login != "" }

func (p *Page) Authenticate(w http.ResponseWriter, r *http.Request) (Session, bool) {
	secret, ok := sessionSecret(r)
	if !ok {
		return Session{}, true
	}
	login, err := p.cfg.Store.BrowserSession(r.Context(), sha256.Sum256(secret), time.Now())
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Session{}, true
	case err != nil:
		writeUnavailable(w, "read the sign-in session", err)
		return Session{}, false
	}
	return Session{Login: login, secret: secret}, true
}

func sessionSecret(r *http.Request) ([]byte, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil, false
	}
	secret, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil || len(secret) != secretBytes {
		return nil, false
	}
	return secret, true
}

func setCookie(w http.ResponseWriter, name, value string, maxAge time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: int(maxAge / time.Second),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

func clearCookie(w http.ResponseWriter, name string) {
	setCookie(w, name, "", -time.Second)
}

func randomBytes() []byte {
	b := make([]byte, secretBytes)
	_, _ = rand.Read(b)
	return b
}

func randomValue() string {
	return base64.RawURLEncoding.EncodeToString(randomBytes())
}

func (p *Page) sameOrigin(r *http.Request) bool {
	switch origins := r.Header.Values("Origin"); len(origins) {
	case 0:
		return r.Header.Get("Sec-Fetch-Site") == "same-origin"
	case 1:
		return origins[0] == p.origin
	}
	return false
}

func refuseOrigin(w http.ResponseWriter) {
	writeMessage(w, http.StatusForbidden, codeOriginRefused, say("Refused",
		"This request did not come from the secrets broker's own page, so nothing was changed."))
}

func (*Page) WriteRateLimited(w http.ResponseWriter, retryAfter int) {
	w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	writeMessage(w, http.StatusTooManyRequests, codeRateLimited, say("Too many requests",
		"Too many requests have come from this address. Try again in a moment."))
}

const ContentSecurityPolicy = "default-src 'none'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

func setHeaders(h http.Header) {
	h.Set("Content-Security-Policy", ContentSecurityPolicy)
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
}

func redirect(w http.ResponseWriter, status int, location string) {
	setHeaders(w.Header())
	w.Header().Set("Location", location)
	w.WriteHeader(status)
}

type chrome struct {
	Title         string
	Login, Record string
}

type link struct{ Href, Text string }

type message struct {
	chrome
	Lines    []string
	Link     *link
	AnswerID string
}

func say(title string, lines ...string) message {
	return message{chrome: chrome{Title: title}, Lines: lines}
}

const (
	codeRecordIDInput          = "RECORD_ID_INPUT"
	codeRecordNotFound         = "NOT_FOUND"
	codeRestrictedViewer       = "NOT_APPROVER"
	codeFormUnreadable         = "FORM_UNREADABLE"
	codeDecisionInvalid        = "DECISION_INVALID"
	codeDecisionRecordsInvalid = "DECISION_RECORDS_INVALID"
	codePageTokenInvalid       = "PAGE_TOKEN_INVALID"
	codePageExpired            = "PAGE_EXPIRED"
	codeRecordNotPrinted       = "RECORD_NOT_PRINTED"
	codeOriginRefused          = "ORIGIN_REFUSED"
	codeRateLimited            = "RATE_LIMITED"
	codeSignInNotStarted       = "SIGN_IN_NOT_STARTED"
	codeSignInStateInvalid     = "SIGN_IN_STATE_INVALID"
	codeSignInNextInvalid      = "SIGN_IN_NEXT_INVALID"
	codeSignInProviderRefused  = "SIGN_IN_PROVIDER_REFUSED"
	codeSignInCodeInvalid      = "SIGN_IN_CODE_INVALID"
	codeSignInUnverified       = "SIGN_IN_UNVERIFIED"
	codeSignInAccountRefused   = "SIGN_IN_ACCOUNT_REFUSED"
	codeSignInAccountReplaced  = "SIGN_IN_ACCOUNT_REPLACED"
)

func writeMessage(w http.ResponseWriter, status int, code string, m message) {
	recorder := answer.FromWriter(w)
	recorder.NoteCode(code)
	if answer.Refused(status, code) {
		m.AnswerID = recorder.ID()
	}
	writePage(w, status, "message.html", m)
}

func writeUnavailable(w http.ResponseWriter, op string, err error) {
	slog.Error("approval page: "+op, "error", err)
	writeMessage(w, http.StatusServiceUnavailable, "", unavailable(op))
}

func unavailable(op string) message {
	return say("Unavailable", "The secrets broker could not "+op+" just now. Try again shortly.")
}

func writePage(w http.ResponseWriter, status int, name string, view any) {
	var buf bytes.Buffer
	setHeaders(w.Header())
	if err := pages.ExecuteTemplate(&buf, name, view); err != nil {
		slog.Error("approval page: render", "page", name, "error", err)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("the approval page failed to render\n"))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func ServeStylesheet(w http.ResponseWriter, _ *http.Request) {
	setHeaders(w.Header())
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write(stylesheet)
}

func (p *Page) writeSignInUnavailable(w http.ResponseWriter, err error) {
	slog.Error("approval sign-in: reach the provider", "issuer", redact.URL(p.cfg.SignIn.Issuer), "error", err)
	w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(oidc.RetryAfterOrDefault(err))))
	writeMessage(w, http.StatusServiceUnavailable, "", say("Sign-in unavailable",
		"The secrets broker could not reach its sign-in provider, "+redact.URL(p.cfg.SignIn.Issuer)+". Try again shortly."))
}
