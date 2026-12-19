package api

// auth_series.go is the time Dispatch spends deciding who a request comes from, served on
// /metrics as the histogram envoy_dispatch_auth_duration_seconds, labelled by the credential the
// request presented (the load test's judge and production's scrape read it by this name, so it is
// not renamed).
//
// A request resolves its caller at several places, with its handler's work between them (an
// issue create is the caller gate's resolution, then requireActor), so the series observes the
// sum of those places and never a span from the first to the last: each resolution
// (optionalActor, a DPoP presentation's decision in decideBrokerToken, a non-table mount's
// Identity.Login through TimeSignIn, and the document socket's Identity.Login through
// DocumentSocketIdentity) and each gate (refuseLimitedToken, gateCallerScopes) adds the time it
// took to the request's authTime, and the request is observed once, however many of them it went
// through. A gate's time holds the resolution it makes; a span inside another span adds nothing of
// its own, so no time is counted twice.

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

// authSecondsMetric is the histogram of each request's time on authentication, in seconds.
const authSecondsMetric = "envoy_dispatch_auth_duration_seconds"

// authSecondsBuckets are the histogram's upper bounds: 2.5, 5, 10 and 25 ms, around what a
// resolution from the identity cache or one statement costs, and 50 ms to a second for a
// resolution that waits on the database, the sign-in issuer or the secrets broker.
var authSecondsBuckets = []float64{0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1}

// authCredential is the series' credential label: the kind of credential a request presented,
// one of the labels below and nothing else.
type authCredential string

const (
	// authCookie is Dispatch's own session cookie (identity.CookieIdentity).
	authCookie authCredential = "cookie"
	// authIAP is the assertion Identity-Aware Proxy signs (identity.IAPIdentity).
	authIAP authCredential = "iap"
	// authHeader is a person a test or local harness names in a header (identity.HeaderIdentity).
	authHeader authCredential = "header"
	// authPersonalToken is a person's agent token (personalTokenActor).
	authPersonalToken authCredential = "personal_token"
	// authBrokerToken is an access token the secrets broker issued, under DPoP (brokerTokenActor).
	authBrokerToken authCredential = "broker_token"
	// authSharedToken is the deployment's shared agent token (DISPATCH_AGENT_TOKEN).
	authSharedToken authCredential = "shared_token"
	// authServiceToken is a Kubernetes service-account token (serviceTokenActor).
	authServiceToken authCredential = "service_token"
	// authNone is a request that presented no credential its route could read.
	authNone authCredential = "none"
)

// registerAuthSeconds adds the histogram to registry and answers it. A nil registry, as most of
// this package's tests run, adds none and answers nil, and a server with none times nothing
// (timeAuth).
func registerAuthSeconds(registry *metrics.Registry) *metrics.Histogram {
	if registry == nil {
		return nil
	}
	return registry.NewHistogram(authSecondsMetric,
		"Time each request, and each socket upgrade, spent resolving its credential and in the limited-token and scope gates, summed over every place it did so and never counting its handler's work between them, by the credential it presented: cookie, iap, header, personal_token, broker_token, shared_token, service_token or none.",
		authSecondsBuckets)
}

// authTime is one request's time on authentication, which the layers that resolve its caller add
// to through its context (authTimeOf) and which is observed once. Each piece of work is a span
// (start, stop) read on the real clock, as accesslog.Timing's sums are, whatever clock the
// server's other timings read: an observed second is a second the request waited. A span that
// starts while another is open is part of it and adds nothing of its own, so a gate's time holds
// the resolution the gate makes, counted once. The credential is the one the first resolution
// read (name); a request whose route resolved nothing has none, and is not observed, since it
// spent no time on authentication.
type authTime struct {
	seconds *metrics.Histogram
	mu      sync.Mutex
	// open is how many spans are open, and opened when the outermost of them started.
	open   int
	opened time.Time
	spent  time.Duration
	// credential is the label, set by the first resolution; observed is set by the one
	// observation.
	credential authCredential
	observed   bool
}

// authTimeKey carries a request's *authTime.
type authTimeKey struct{}

// authTimeOf is the authTime of the request whose context ctx is, or nil for a context that
// carries none: a server with no registry, a socket's check (whileCallerResolves), or work no
// request started. Every method of a nil *authTime does nothing, so a caller adds to what it is
// given without asking first.
func authTimeOf(ctx context.Context) *authTime {
	timed, _ := ctx.Value(authTimeKey{}).(*authTime)
	return timed
}

// start opens a span of authentication work.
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

// stop closes the span start opened, adding its time when it is the outermost one open.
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

// name labels the request with the credential r presents as presented (authCredentialOf), unless
// an earlier resolution labelled it: the first resolution reads what the request presented, and
// every later one reads the same request.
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

// observe records the request's time under its credential, once: a later call records nothing,
// and so does a call on a request nothing labelled.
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

// timeAuth serves next with a fresh authTime on its request, and observes it once next returns,
// a panic's return included. A row of the route table mounts it just outside its access-log line
// (routeHandler), outside every layer that resolves the caller, so the request is observed as its
// line is written, once, whatever the layers inside resolved; the mounts beside the table that
// resolve a caller (the /auth routes that resolve one, the RUM forward and the GitHub proxy) wrap
// their access-log lines with it through Background.TimeAuth. A
// socket mounts it just inside whileCallerResolves, so the socket's checks, which run on a copy of
// the request taken outside it, carry none and add nothing; its upgrade is observed when the
// upgrade's resolution returns (serveLiveSocket, DocumentSocketIdentity), because the upgraded
// request runs for the socket's whole life, and this observes it only where the request ended
// before that resolution. A server with no registry times nothing and adds no layer.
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

// authCredentialOf is the label of a request that presents presented: the bearer's or the
// broker-issued token's own kind, and for a request with no Authorization header the browser
// credential signIn, the deployment's sign-in, reads (signInCredential). An Authorization header
// Dispatch reads no token from presents no credential. A kind it does not name answers no label,
// which labels nothing (authTime.name), so such a request goes unobserved:
// TestEveryCredentialKindHasAnAuthLabel fails every such kind.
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

// signInCredential is the label of a request with no Authorization header under signIn: the one
// browser credential signIn reads, where r carries it, and none where r carries nothing signIn
// reads, so a request that presented nothing is told apart from one whose credential was read and
// refused. A cookie server with no sign-in (identity.NoBrowserIdentity), and a server with no
// sign-in at all, read nothing. An Identity of another kind is a test's stand-in for the sign-in
// cookie, and is read as one. TestEveryCredentialKindHasAnAuthLabel holds every implementation in
// package identity to a label here.
func signInCredential(signIn identity.Identity, r *http.Request) authCredential {
	switch signIn.(type) {
	case nil, identity.NoBrowserIdentity:
		return authNone
	case identity.IAPIdentity:
		return presentedAs(identity.HasIAPAssertion(r), authIAP)
	case identity.HeaderIdentity:
		// Read as its Login reads it: a header of spaces names nobody.
		return presentedAs(strings.TrimSpace(r.Header.Get(identity.UserHeader)) != "", authHeader)
	}
	// identity.CookieIdentity, and a test's stand-in for it.
	return presentedAs(auth.HasSessionCookie(r), authCookie)
}

// presentedAs is credential where the request presented it, and none where it did not.
func presentedAs(presented bool, credential authCredential) authCredential {
	if !presented {
		return authNone
	}
	return credential
}

// TimeSignIn runs signIn.Login(r) as a span of r's authentication time (authTimeOf), under the
// browser credential signIn reads (signInCredential), for the mounts beside the route table that
// resolve a caller (the /auth routes that resolve one, the RUM forward and the GitHub proxy).
// Unlike DocumentSocketIdentity, it does not observe as it returns:
// the mount's Background.TimeAuth observes once the request finishes, as every row of the route
// table does. On a request no TimeAuth wrapped, it runs signIn.Login(r) alone.
func TimeSignIn(signIn identity.Identity, r *http.Request) (string, error) {
	timed := authTimeOf(r.Context())
	timed.start()
	defer timed.stop()
	timed.name(credentialSignIn, signIn, r)
	return signIn.Login(r)
}

// DocumentSocketIdentity is signIn as a document socket's upgrade reads it: the API's own read of
// the upgrade's sign-in (seenDocumentSocket), and the document service's socket admission
// (docs.Service.requestActor) for a room the API hands it unread. Each Login there is the upgrade's
// one resolution of its caller, so it adds its time to the upgrade's authentication time, under
// the browser credential signIn reads (signInCredential), and observes it as it returns, because
// the upgraded request runs for the socket's whole life (timeAuth). cmd/dispatch hands it to the
// document service, which it builds before the API exists; the API's other reads of signIn, its
// socket checks among them (signInStillReadsRoom), read it bare, and each request is observed once
// it ends, which a Login that observed would cut short. A Login on a request no API mount timed,
// as a test's document server of its own serves, adds and observes nothing.
func DocumentSocketIdentity(signIn identity.Identity) identity.Identity {
	return documentSocketIdentity{signIn: signIn}
}

// documentSocketIdentity is DocumentSocketIdentity's Identity.
type documentSocketIdentity struct{ signIn identity.Identity }

// Login is signIn's Login, timed and observed as the document socket's upgrade.
func (i documentSocketIdentity) Login(r *http.Request) (string, error) {
	login, err := TimeSignIn(i.signIn, r)
	authTimeOf(r.Context()).observe()
	return login, err
}
