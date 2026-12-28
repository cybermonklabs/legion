package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/metrics"
)

const authSecondsMetric = "envoy_dispatch_auth_duration_seconds"

var authSecondsBuckets = []float64{0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1}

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

func registerAuthSeconds(registry *metrics.Registry) *metrics.Histogram {
	if registry == nil {
		return nil
	}
	return registry.NewHistogram(authSecondsMetric,
		"Time each request, and each socket upgrade, spent resolving its credential and deciding what its caller sees and what its credential covers. Work done side by side counts once, for the time it took together. Left out: the handler's other work, rules on who may make one change to a record, waits on GitHub with the statements of the recheck they are part of, reads and writes inside an agent's run, an open socket's later checks, a stream's polls, and access conditions inside a statement that reads content, with the grants it resolves itself, as in GET /api/v1/inbox, GET /api/v1/asks/open and POST /api/v2/me/push-subscriptions. By the credential it presented: cookie, iap, header, personal_token, broker_token, shared_token, service_token or none.",
		authSecondsBuckets)
}

type authTime struct {
	seconds    *metrics.Histogram
	mu         sync.Mutex
	open       int
	opened     time.Time
	spent      time.Duration
	credential authCredential
	observed   bool
	idle       chan struct{}
}

type authTimeKey struct{}

func authTimeOf(ctx context.Context) *authTime {
	timed, _ := ctx.Value(authTimeKey{}).(*authTime)
	return timed
}

func withoutAuthTime(ctx context.Context) context.Context {
	return context.WithValue(ctx, authTimeKey{}, (*authTime)(nil))
}

func observeAndClearAuthTime(r *http.Request) *http.Request {
	authTimeOf(r.Context()).observe()
	return r.WithContext(withoutAuthTime(r.Context()))
}

func (t *authTime) span() (stop func()) {
	t.start()
	return t.stop
}

func (t *authTime) start() {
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

func (t *authTime) stop() {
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

func (t *authTime) join() {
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

func (t *authTime) name(presented credentialKind, signIn identity.Identity, r *http.Request) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.credential == "" {
		t.credential = authCredentialOf(presented, signIn, r)
	}
	t.mu.Unlock()
}

func (t *authTime) observe() {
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
	t.seconds.Observe(spent.Seconds(), [2]string{"credential", string(credential)})
}

func (s *server) timeAuth(next http.HandlerFunc) http.HandlerFunc {
	if s.authSeconds == nil {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if _, carried := r.Context().Value(authTimeKey{}).(*authTime); carried {
			next(w, r)
			return
		}
		timed := &authTime{seconds: s.authSeconds}
		defer timed.observe()
		ctx := access.WithSpan(context.WithValue(r.Context(), authTimeKey{}, timed),
			func(ctx context.Context) func() { return authTimeOf(ctx).span() })
		ctx, end := context.WithCancel(ctx)
		defer end()
		next(w, r.WithContext(ctx))
		end()
		timed.join()
	}
}

func authCredentialOf(presented credentialKind, signIn identity.Identity, r *http.Request) authCredential {
	switch presented {
	case credentialSignIn:
		return signInCredential(signIn, r)
	case credentialBrokerToken:
		return authBrokerToken
	case credentialNoBearer:
		return authNone
	case credentialSharedToken:
		return authSharedToken
	case credentialServiceToken:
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

// NameCredential names the credential r presents on its timer, so that a refusal of its kind, before
// anything resolves it, is observed. shared and verifiesServiceTokens are the deployment's
// Deps.AgentTokens and whether it sets Deps.OIDC.
func NameCredential(signIn identity.Identity, r *http.Request, shared *auth.SharedAgentTokens, verifiesServiceTokens bool) {
	presented, _ := presentedCredential(r, shared, verifiesServiceTokens)
	authTimeOf(r.Context()).name(presented, signIn, r)
}

// TimePrincipal reads whether the browser sign-in of r still stands for email, and the account it
// names, on r's timer.
func TimePrincipal(principals identity.PrincipalIdentity, r *http.Request, email string) (auth.Principal, bool, error) {
	defer authTimeOf(r.Context()).span()()
	return principals.Principal(r, email)
}

func TimeSignIn(signIn identity.Identity, r *http.Request) (string, error) {
	timed := authTimeOf(r.Context())
	timed.start()
	defer timed.stop()
	timed.name(credentialSignIn, signIn, r)
	return signIn.Login(r)
}
