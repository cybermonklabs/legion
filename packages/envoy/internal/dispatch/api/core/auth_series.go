package core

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

type authCredential string

const (
	authCookie        authCredential = "cookie"
	authIAP           authCredential = "iap"
	authHeader        authCredential = "header"
	authPersonalToken authCredential = "personal_token"
	authBrokerToken   authCredential = "broker_token"
	authSharedToken   authCredential = "shared_token"
	authServiceToken  authCredential = "service_token"
	authNone          authCredential = "none"
)

type AuthTime struct {
	Seconds    *metrics.Histogram `json:"-" dispatch:"private"`
	mu         sync.Mutex
	open       int
	opened     time.Time
	spent      time.Duration
	credential authCredential
	observed   bool
}

type AuthTimeKey struct{}

func AuthTimeOf(ctx context.Context) *AuthTime {
	timed, _ := ctx.Value(AuthTimeKey{}).(*AuthTime)
	return timed
}

func (t *AuthTime) Start() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.open == 0 {
		t.opened = time.Now()
	}
	t.open++
	t.mu.Unlock()
}

func (t *AuthTime) Stop() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.open--; t.open == 0 {
		t.spent += time.Since(t.opened)
	}
	t.mu.Unlock()
}

func (t *AuthTime) Name(presented credentialKind, signIn identity.Identity, r *http.Request) {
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
	t.observed = true
	spent, credential := t.spent, t.credential
	t.mu.Unlock()
	t.Seconds.Observe(spent.Seconds(), [2]string{"credential", string(credential)})
}

func authCredentialOf(presented credentialKind, signIn identity.Identity, r *http.Request) authCredential {
	switch presented {
	case CredentialSignIn:
		return signInCredential(signIn, r)
	case CredentialBrokerToken:
		return authBrokerToken
	case credentialNoBearer:
		return authNone
	case credentialSharedToken:
		return authSharedToken
	case CredentialServiceToken:
		return authServiceToken
	case credentialPersonalToken:
		return authPersonalToken
	}
	return ""
}

func signInCredential(signIn identity.Identity, r *http.Request) authCredential {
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

func presentedAs(presented bool, credential authCredential) authCredential {
	if !presented {
		return authNone
	}
	return credential
}
