package sightkit

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/metrics"
)

type AuthCredential string

const (
	authCookie        AuthCredential = "cookie"
	authIAP           AuthCredential = "iap"
	authHeader        AuthCredential = "header"
	authPersonalToken AuthCredential = "personal_token"
	authBrokerToken   AuthCredential = "broker_token"
	authSharedToken   AuthCredential = "shared_token"
	authServiceToken  AuthCredential = "service_token"
	authHostedCIToken AuthCredential = "hosted_ci_token"
	authNone          AuthCredential = "none"
)

type AuthTime struct {
	Seconds    *metrics.Histogram `json:"-" dispatch:"private"`
	mu         sync.Mutex
	open       int
	opened     time.Time
	spent      time.Duration
	credential AuthCredential
	observed   bool
	idle       chan struct{}
}

type AuthTimeKey struct{}

func AuthTimeOf(ctx context.Context) *AuthTime {
	timed, _ := ctx.Value(AuthTimeKey{}).(*AuthTime)
	return timed
}

func WithoutAuthTime(ctx context.Context) context.Context {
	return context.WithValue(ctx, AuthTimeKey{}, (*AuthTime)(nil))
}

func ObserveAndClearAuthTime(r *http.Request) *http.Request {
	AuthTimeOf(r.Context()).Observe()
	return r.WithContext(WithoutAuthTime(r.Context()))
}

func (t *AuthTime) Span() (stop func()) {
	t.Start()
	return t.Stop
}

func (t *AuthTime) Start() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.observed {
		return
	}
	if t.open == 0 {
		t.opened = time.Now()
	}
	t.open++
}

func (t *AuthTime) Stop() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.observed {
		return
	}
	if t.open--; t.open > 0 {
		return
	}
	t.spent += time.Since(t.opened)
	if t.idle != nil {
		close(t.idle)
		t.idle = nil
	}
}

func (t *AuthTime) Join() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for !t.observed && t.open > 0 {
		if t.idle == nil {
			t.idle = make(chan struct{})
		}
		idle := t.idle
		t.mu.Unlock()
		<-idle
		t.mu.Lock()
	}
}

func (t *AuthTime) Name(presented CredentialKind, signIn identity.Identity, r *http.Request) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.credential == "" {
		t.credential = authCredentialOf(presented, signIn, r)
	}
	t.mu.Unlock()
}

func (t *AuthTime) Observe() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.observed || t.credential == "" {
		t.mu.Unlock()
		return
	}
	if t.open > 0 {
		t.spent += time.Since(t.opened)
		t.open = 0
	}
	t.observed = true
	spent, credential := t.spent, t.credential
	t.mu.Unlock()
	t.Seconds.Observe(spent.Seconds(), [2]string{"credential", string(credential)})
}

func authCredentialOf(presented CredentialKind, signIn identity.Identity, r *http.Request) AuthCredential {
	switch presented {
	case CredentialSignIn:
		return signInCredential(signIn, r)
	case CredentialBrokerToken:
		return authBrokerToken
	case CredentialNoBearer:
		return authNone
	case CredentialSharedToken:
		return authSharedToken
	case CredentialServiceToken:
		return authServiceToken
	case CredentialPersonalToken:
		return authPersonalToken
	case CredentialHostedCIToken:
		return authHostedCIToken
	}
	return ""
}

func signInCredential(signIn identity.Identity, r *http.Request) AuthCredential {
	switch signIn.(type) {
	case nil, identity.NoBrowserIdentity:
		return authNone
	case identity.IAPIdentity:
		return presentedAs(identity.HasIAPAssertion(r), authIAP)
	case identity.HeaderIdentity:
		return presentedAs(strings.TrimSpace(r.Header.Get(identity.UserHeader)) != "", authHeader)
	}
	return presentedAs(auth.HasSessionCookie(r), authCookie)
}

func presentedAs(presented bool, credential AuthCredential) AuthCredential {
	if !presented {
		return authNone
	}
	return credential
}

// TimePrincipal reads whether the browser sign-in of r still stands for email, and the account it
// names, on r's timer.
func TimePrincipal(principals identity.PrincipalIdentity, r *http.Request, email string) (auth.Principal, bool, error) {
	defer AuthTimeOf(r.Context()).Span()()
	return principals.Principal(r, email)
}
