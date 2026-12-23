package api

// A request may resolve its caller at more than one place, so the series observes the sum of those
// places and never a span from the first to the last: each resolution (optionalActor, a DPoP
// presentation's decision in decideBrokerToken, a non-table mount's Identity.Login through
// TimeSignIn, and the document socket's sign-in in refuseDocumentSocketCredential) and each gate
// (refuseLimitedToken, the caller gate's scope part gateCallerScopes) adds the time it took to the
// request's authTime, and the request is observed once, however many of them it went through. A
// gate's time holds the resolution it makes; a span inside another span adds nothing of its own, so
// no time is counted twice.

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
		"Time each request, and each socket upgrade, spent resolving its credential and in the limited-token and scope gates, summed over every place it did so and never counting its handler's work between them, by the credential it presented: cookie, iap, header, personal_token, broker_token, shared_token, service_token or none.",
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
}

type authTimeKey struct{}

func authTimeOf(ctx context.Context) *authTime {
	timed, _ := ctx.Value(authTimeKey{}).(*authTime)
	return timed
}

func (t *authTime) start() {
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

func (t *authTime) stop() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.open--; t.open == 0 {
		t.spent += time.Since(t.opened)
	}
	t.mu.Unlock()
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
		timed := &authTime{seconds: s.authSeconds}
		defer timed.observe()
		next(w, r.WithContext(context.WithValue(r.Context(), authTimeKey{}, timed)))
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

// TimeSignIn runs signIn.Login(r) as a span of r's authentication time (authTimeOf), under the
// browser credential signIn reads (signInCredential), for the mounts beside the route table that
// resolve a caller (the /auth routes that resolve one, the RUM forward and the GitHub proxy).
// It does not observe as it returns: the mount's Background.TimeAuth observes once the request
// finishes, as every row of the route table does. On a request no TimeAuth wrapped, it runs
// signIn.Login(r) alone.
func TimeSignIn(signIn identity.Identity, r *http.Request) (string, error) {
	timed := authTimeOf(r.Context())
	timed.start()
	defer timed.stop()
	timed.name(credentialSignIn, signIn, r)
	return signIn.Login(r)
}
