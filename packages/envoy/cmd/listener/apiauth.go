package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/rolefront"
)

const bearerPrefix = "Bearer "

const (
	credentialSharedToken     = "shared_token"
	credentialNone            = "none"
	credentialNoneBrokerToken = "none_broker_token"
	credentialOIDC            = "oidc"
	credentialGoogle          = "google"
	credentialBroker          = "broker"
	credentialRolePass        = "role_pass"
)

const (
	sharedTokenAdmittedMessage      = "listener: request admitted on the shared token"
	openAdmittedMessage             = "listener: request admitted with no credential"
	unverifiedBrokerAdmittedMessage = "listener: request admitted with a broker token this listener does not verify"
	refusedWithoutBrokerMessage     = "listener: request refused without a broker token"
	admissionWarnEvery              = time.Minute
)

const refusedWithoutBroker = "refused_without_broker_token"

func newListenerRequests(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_listener_requests_total",
		"Requests /v1 admitted, and role sends the role service handed over, by the credential that admitted each (shared_token, none, none_broker_token, oidc, google, broker, or role_pass for a hand-over) and the route it reached")
}

type listenerAPIAuth struct {
	token          string
	verifier       *oidc.LazyVerifier
	accounts       []string
	google         *googleIdentities
	brokers        *brokerTokens
	brokerRequired bool
	edgeProjects   []string
	trustedProxies []netip.Prefix
	proxyRefusals  *metrics.Counter
	directRefusals *metrics.Counter
	allowedHosts   []string
	logger         *logging.Logger
	requests       *metrics.Counter
	refusals       *registrationRefusals
	route          func(*http.Request) string
	clock          clock.Clock
	roleFront      rolefront.Front
}

func (a listenerAPIAuth) clk() clock.Clock {
	if a.clock == nil {
		return clock.Real()
	}
	return a.clock
}

func (a listenerAPIAuth) requiresCredential() bool {
	return a.token != "" || a.verifier != nil || a.google != nil || len(a.edgeProjects) > 0 || a.brokerRequired
}

func listenerRequiresBrokerToken(cfg config.Service, auth listenerAPIAuth, allowUnauthenticated string) bool {
	brokerOnly := auth.brokers != nil && auth.token == "" && auth.verifier == nil && auth.google == nil && len(auth.edgeProjects) == 0
	return brokerOnly && allowUnauthenticated != "1" && !isLoopbackHost(cfg.ListenHost)
}

type googleIdentities struct {
	audience string
	verifier *oidc.LazyVerifier
	accounts []string
}

func (a listenerAPIAuth) admitsGoogle(r *http.Request, raw string) (string, string, time.Time, error) {
	claims, err := identityCheck(r, a.clk(), a.google.verifier, a.google.verifier.VerifyGoogleIdentity, raw)
	account := fold.ASCII(claims.Email)
	var reason string
	switch {
	case err != nil:
		reason = oidc.Reason(err)
	case account == "":
		reason = "no_email"
	case !claims.EmailVerified:
		reason = "email_not_verified"
	case a.workloadPrincipal(account):
		reason = workloadPrincipalReason
	case !a.roleFront.Enforced() && !slices.Contains(a.google.accounts, account):
		reason = "not_listed"
	default:
		return account, claims.Subject, claims.Expiry, nil
	}
	attrs := []slog.Attr{slog.String("reason", reason), requestPath(r)}
	if account != "" {
		attrs = append(attrs, slog.String("account", account))
	}
	a.logger.Warn("listener: Google identity token rejected", attrs...)
	return "", "", time.Time{}, identityRefusal(err, reason)
}

func (a listenerAPIAuth) admitsServiceAccount(r *http.Request, raw string) (string, time.Time, error) {
	verify := a.verifier.Verify
	if a.roleFront.Enforced() {
		verify = a.verifier.VerifyGoogleIdentity
	}
	claims, err := identityCheck(r, a.clk(), a.verifier, verify, raw)
	if err != nil {
		a.logger.Warn("listener: service-account token rejected",
			slog.String("reason", oidc.Reason(err)),
			requestPath(r))
		return "", time.Time{}, err
	}
	if a.roleFront.Enforced() && oidc.CanonicalIssuer(claims.Issuer) == oidc.GoogleIssuer {
		account := fold.ASCII(claims.Email)
		var reason string
		switch {
		case account == "":
			reason = "no_email"
		case !claims.EmailVerified:
			reason = "email_not_verified"
		case a.workloadPrincipal(account):
			reason = workloadPrincipalReason
		}
		if reason != "" {
			attrs := []slog.Attr{slog.String("reason", reason), requestPath(r)}
			if account != "" {
				attrs = append(attrs, slog.String("account", account))
			}
			a.logger.Warn("listener: service-account token rejected", attrs...)
			return "", time.Time{}, identityRefusal(nil, reason)
		}
	}
	if !a.roleFront.Enforced() && len(a.accounts) > 0 && !slices.Contains(a.accounts, claims.Subject) {
		a.logger.Warn("listener: service-account token rejected",
			slog.String("reason", "not_listed"),
			requestPath(r),
			slog.String("account", claims.Subject))
		return "", time.Time{}, identityRefusal(nil, "not_listed")
	}
	return claims.Subject, claims.Expiry, nil
}

const identityBudget = 4 * time.Second

var (
	discoveryRetrySpacingBuild string
	discoveryRetryFirstBuild   string
)

var identityGiveUpBuild string

func listenerIdentityWaitArm(value string) oidc.WaitArm {
	if value == "" {
		return nil
	}
	giveUp, err := clock.ParseDeadline(value)
	if err != nil {
		panic("main.identityGiveUpBuild: " + err.Error())
	}
	return func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		return giveUp.WithTimeout(clock.Real(), ctx, bound)
	}
}

var listenerDiscoveryOptions = func() []oidc.LazyOption {
	options := []oidc.LazyOption{
		oidc.WithDiscoveryRetrySpacing(listenerBuildDuration("discoveryRetrySpacingBuild", discoveryRetrySpacingBuild, 0)),
		oidc.WithDiscoveryRetryFirst(listenerBuildDuration("discoveryRetryFirstBuild", discoveryRetryFirstBuild, 0)),
	}
	if arm := listenerIdentityWaitArm(identityGiveUpBuild); arm != nil {
		options = append(options, oidc.WithWaitArm(arm))
	}
	return options
}()

func identityCheck(r *http.Request, clk clock.Clock, verifier *oidc.LazyVerifier, verify func(context.Context, string) (oidc.Claims, error), raw string) (oidc.Claims, error) {
	budget, release := verifier.WaitWithin(r.Context(), clk, identityBudget)
	defer release()
	if !verifier.Discovered() {
		if err := verifier.Discover(budget); err != nil {
			return oidc.Claims{}, err
		}
	}
	return verify(oidc.WithKeysDeadline(r.Context(), budget), raw)
}

func identityRefusal(err error, reason string) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("identity token refused: %s", reason)
}

func refuseIdentityToken(w http.ResponseWriter, r *http.Request, refusals *registrationRefusals, err error) {
	if errors.Is(err, oidc.ErrIssuerUnavailable) {
		w.Header().Set("Retry-After", "1")
		refusals.writeJSON(w, r, refusal.IdentityIssuerUnavailable, http.StatusServiceUnavailable, listenerwire.APIError{
			Code:  listenerwire.CodeIdentityUnchecked,
			Error: "this identity token could not be checked; try again in a minute",
		})
		return
	}
	refusals.writeError(w, r, refusal.IdentityToken, http.StatusUnauthorized, "unauthorized")
}

type verifiedPrincipalKey struct{}

func withVerifiedPrincipal(ctx context.Context, principal string) context.Context {
	return context.WithValue(ctx, verifiedPrincipalKey{}, principal)
}

func verifiedPrincipal(r *http.Request) string {
	principal, _ := verifiedIdentity(r)
	return principal
}

func verifiedIdentity(r *http.Request) (string, bool) {
	principal, ok := r.Context().Value(verifiedPrincipalKey{}).(string)
	return principal, ok
}

type verifiedSubjectKey struct{}

func withVerifiedSubject(ctx context.Context, subject string) context.Context {
	return context.WithValue(ctx, verifiedSubjectKey{}, subject)
}

func verifiedSubject(r *http.Request) string {
	subject, _ := r.Context().Value(verifiedSubjectKey{}).(string)
	return subject
}

type verifiedCredentialExpiresKey struct{}

func withVerifiedCredentialExpires(ctx context.Context, expires time.Time) context.Context {
	return context.WithValue(ctx, verifiedCredentialExpiresKey{}, expires)
}

func verifiedCredentialExpires(r *http.Request) (time.Time, bool) {
	expires, ok := r.Context().Value(verifiedCredentialExpiresKey{}).(time.Time)
	return expires, ok
}

type checkWaitCredentialRefreshKey struct{}

func revalidateCheckWaitCredential(r *http.Request) error {
	refresh, _ := r.Context().Value(checkWaitCredentialRefreshKey{}).(func(context.Context) error)
	if refresh != nil {
		ctx := r.Context()
		return waitForCheckAuthorization(ctx, func() error { return refresh(ctx) })
	}
	if _, broker := brokerCaller(r); broker {
		return errors.New("the admitted broker credential has no refresh check")
	}
	return nil
}

type admissionWarnings struct {
	now     func() time.Time
	mu      sync.Mutex
	windows map[admissionKey]admissionWindow
	swept   time.Time
}

type admissionKey struct{ kind, caller string }

type admissionWindow struct {
	last time.Time
	held int
	line admissionLine
}

type admissionLine struct {
	message, credential, path, presented, remote, agent string
}

func (l admissionLine) log(logger *logging.Logger, held int, idle bool) {
	attrs := make([]slog.Attr, 0, 7)
	if l.credential != "" {
		attrs = append(attrs, slog.String("credential", l.credential))
	}
	attrs = append(attrs, slog.String("path", l.path))
	if l.presented != "" {
		attrs = append(attrs, slog.String("presented", l.presented))
	}
	attrs = append(attrs, slog.String("remote", l.remote), slog.String("user_agent", l.agent), slog.Int("held", held))
	if idle {
		attrs = append(attrs, slog.Bool("idle", true))
	}
	logger.Warn(l.message, attrs...)
}

const callerTextBytes = 256

func callerText(text string) string {
	text, _ = credentialform.MaskCut(text, callerTextBytes)
	return text
}

func requestPath(r *http.Request) slog.Attr { return slog.String("path", callerText(r.URL.Path)) }

func newAdmissionWarnings(now func() time.Time) *admissionWarnings {
	return &admissionWarnings{now: now, windows: map[admissionKey]admissionWindow{}}
}

func (w *admissionWarnings) admitted(logger *logging.Logger, credential, path string, r *http.Request) {
	var message string
	switch credential {
	case credentialSharedToken:
		message = sharedTokenAdmittedMessage
	case credentialNone:
		message = openAdmittedMessage
	case credentialNoneBrokerToken:
		message = unverifiedBrokerAdmittedMessage
	default:
		return
	}
	w.warn(logger, credential, admissionLine{message: message, credential: credential, path: path}, r)
}

func (w *admissionWarnings) refused(logger *logging.Logger, path string, r *http.Request) {
	w.warn(logger, refusedWithoutBroker, admissionLine{message: refusedWithoutBrokerMessage, path: path, presented: presentedClass(r)}, r)
}

func (w *admissionWarnings) warn(logger *logging.Logger, kind string, line admissionLine, r *http.Request) {
	key := admissionKey{kind: kind, caller: listenerSourceAddress(r)}
	now := w.now()
	w.mu.Lock()
	window, logged := w.windows[key]
	if logged && now.Sub(window.last) < admissionWarnEvery {
		window.held++
		w.windows[key] = window
		w.mu.Unlock()
		return
	}
	delete(w.windows, key)
	var passed []admissionWindow
	if now.Sub(w.swept) >= admissionWarnEvery {
		passed, w.swept = w.forgetPassed(now), now
	}
	line.remote = callerPeer(r)
	line.agent = callerText(r.UserAgent())
	w.windows[key] = admissionWindow{last: now, line: line}
	w.mu.Unlock()
	for _, gone := range passed {
		gone.line.log(logger, gone.held, true)
	}
	line.log(logger, window.held, false)
}

func (w *admissionWarnings) forgetPassed(now time.Time) []admissionWindow {
	var passed []admissionWindow
	for key, window := range w.windows {
		age := now.Sub(window.last)
		switch {
		case window.held == 0 && age >= admissionWarnEvery:
			delete(w.windows, key)
		case window.held > 0 && age >= 2*admissionWarnEvery:
			delete(w.windows, key)
			passed = append(passed, window)
		}
	}
	return passed
}

func apiAuth(auth listenerAPIAuth, next http.Handler) http.Handler {
	if auth.logger == nil {
		panic("listener API auth built without its logger")
	}
	if auth.google != nil && auth.google.verifier == nil {
		panic("listener API auth built with Google identities but no verifier for them")
	}
	open := !auth.requiresCredential()
	proxies := forwardingProxies(len(auth.edgeProjects) > 0, auth.trustedProxies)
	warnings := newAdmissionWarnings(auth.clk().Now)
	routeOf := func(r *http.Request) string {
		if auth.route != nil {
			return auth.route(r)
		}
		return r.Pattern
	}
	admit := func(w http.ResponseWriter, r *http.Request, credential string) {
		if principal, identity := verifiedIdentity(r); identity && auth.refusesWithoutFrontRole(w, r, principal) {
			return
		}
		path := routeOf(r)
		auth.requests.Inc([2]string{"credential", credential}, [2]string{"path", path})
		if record := requestRecordOf(r); record != nil {
			record.credential = credential
			switch credential {
			case credentialBroker:
				caller, _ := brokerCaller(r)
				record.principal = caller.Session
			case credentialOIDC, credentialGoogle:
				record.principal = verifiedPrincipal(r)
			}
		}
		warnings.admitted(auth.logger, credential, path, r)
		next.ServeHTTP(w, r)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAPIAuthExemptPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if isStopRequest(r) {
			var release context.CancelFunc
			r, release = stopOutlivesItsCaller(r, auth.clk())
			defer release()
		}
		r, read := auth.readForwardedCaller(w, r, proxies)
		if !read {
			return
		}
		_, presented := ciphertoken.Presented(r)
		viaTrustedProxy := fromForwardingProxy(r.RemoteAddr, auth.trustedProxies)
		if !(auth.brokers != nil && presented) && viaTrustedProxy {
			auth.refuseProxiedWithoutBrokerToken(w, r, routeOf(r))
			return
		}
		if open && !servesHost(r.Host, auth.allowedHosts) {
			auth.logger.Warn("listener: request for a host it does not serve",
				slog.String("host", callerText(r.Host)),
				requestPath(r))
			auth.refusals.writeError(w, r, refusal.HostNotAllowed, http.StatusMisdirectedRequest,
				fmt.Sprintf("request Host %q is not a host this listener serves; an unauthenticated listener serves loopback and the names in ENVOY_ALLOWED_HOSTS", r.Host))
			return
		}
		if r.ContentLength != 0 {
			contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || contentType != "application/json" {
				auth.refusals.writeError(w, r, refusal.ContentTypeNotJSON, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
				return
			}
		}
		if auth.brokers != nil && presented {
			if r.ContentLength == 0 && (len(auth.edgeProjects) > 0 || viaTrustedProxy) {
				spend := &proofSpend{}
				r = r.WithContext(withProofSpend(r.Context(), spend))
				w = &proofReleasingWriter{ResponseWriter: w, r: r, spend: spend, logger: auth.logger}
			}
			verified, err := auth.brokers.verify(r)
			if err != nil {
				if reason := brokerTokenReason(err); viaTrustedProxy && brokerTokenRefused(reason) {
					auth.recordProxyRefusal(r, routeOf(r), reason)
				}
				refuseBrokerToken(w, auth.logger, r, auth.brokers, auth.refusals, err)
				return
			}
			caller := verified.Caller
			if caller.Held {
				refuseHeldBrokerToken(w, auth.logger, r, auth.refusals, caller)
				return
			}
			if caller.Delegated && (r.Method != http.MethodPost || r.URL.EscapedPath() != sendRoute) {
				auth.logger.Warn("listener: delegated token refused a route",
					slog.String("session", caller.Session),
					slog.String("method", callerText(r.Method)),
					requestPath(r))
				auth.refusals.writeJSON(w, r, refusal.DelegationOnly, http.StatusForbidden, delegationOnlyRefusal())
				return
			}
			ctx := withBrokerTokenExpires(withBrokerCaller(r.Context(), caller), verified.Expires())
			if len(auth.edgeProjects) > 0 {
				if err := EdgeAdmits(auth.edgeProjects, caller); err != nil {
					auth.logger.Warn("listener: edge listener refused a broker token",
						slog.String("session", caller.Session),
						slog.String("reason", err.Error()),
						slog.Any("served", auth.edgeProjects),
						requestPath(r))
					auth.refusals.writeJSON(w, r, refusal.TokenNotAdmitted, http.StatusForbidden, listenerwire.EdgeRefusal{Reason: refusal.TokenNotAdmitted.String(), Error: err.Error()})
					return
				}
				ctx = withEdgeHold(ctx, auth.logger)
			}
			if r.URL.Path == listenerwire.CheckWaitPath && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
				ctx = context.WithValue(ctx, checkWaitCredentialRefreshKey{}, func(ctx context.Context) error {
					return auth.brokers.recheckWaitCredential(ctx, r, caller)
				})
			}
			admit(w, r.WithContext(ctx), credentialBroker)
			return
		}
		if open {
			if presented {
				admit(w, r, credentialNoneBrokerToken)
				return
			}
			admit(w, r, credentialNone)
			return
		}
		if len(auth.edgeProjects) > 0 {
			auth.refusals.writeError(w, r, refusal.EdgeCredential, http.StatusUnauthorized, "unauthorized")
			return
		}

		authorization := r.Header.Get("Authorization")
		if auth.token != "" && subtle.ConstantTimeCompare(
			[]byte(authorization),
			[]byte(bearerPrefix+auth.token),
		) == 1 {
			admit(w, r, credentialSharedToken)
			return
		}

		if raw, ok := strings.CutPrefix(authorization, bearerPrefix); ok && oidc.LooksLikeJWT(raw) {
			switch {
			case auth.google != nil && (auth.verifier == nil || auth.google.verifier.Issues(raw)):
				account, subject, expires, err := auth.admitsGoogle(r, raw)
				if err == nil {
					ctx := withVerifiedSubject(withVerifiedCredentialExpires(withVerifiedPrincipal(r.Context(), account), expires), subject)
					admit(w, r.WithContext(ctx), credentialGoogle)
					return
				}
				refuseIdentityToken(w, r, auth.refusals, err)
				return
			case auth.verifier != nil:
				subject, expires, err := auth.admitsServiceAccount(r, raw)
				if err == nil {
					ctx := withVerifiedSubject(withVerifiedCredentialExpires(withVerifiedPrincipal(r.Context(), subject), expires), subject)
					admit(w, r.WithContext(ctx), credentialOIDC)
					return
				}
				refuseIdentityToken(w, r, auth.refusals, err)
				return
			}
		}

		if auth.brokerRequired {
			path := routeOf(r)
			auth.directRefusals.Inc([2]string{"path", path})
			warnings.refused(auth.logger, path, r)
			auth.refusals.writeError(w, r, refusal.BrokerTokenRequired, http.StatusUnauthorized, "unauthorized")
			return
		}
		auth.refusals.writeError(w, r, refusal.Unauthorized, http.StatusUnauthorized, "unauthorized")
	})
}

func delegationOnlyRefusal() listenerwire.APIError {
	return listenerwire.APIError{
		Code:  listenerwire.CodeDelegationOnlyToken,
		Error: "this delegated token permits only POST /v1/messages/send with a nonempty source_session equal to its subject session, a nonempty target_session and no role",
	}
}

func (a listenerAPIAuth) readForwardedCaller(w http.ResponseWriter, r *http.Request, proxies []netip.Prefix) (*http.Request, bool) {
	address, forwarded, err := forwardedCallerAddress(r, proxies)
	if err != nil {
		a.logger.Warn("listener: request from a forwarding proxy without the address it forwards",
			slog.String("reason", err.Error()),
			requestPath(r),
			slog.String("remote", r.RemoteAddr))
		a.refusals.writeError(w, r, refusal.CallerAddressMissing, http.StatusBadRequest, forwardedRefusal)
		return nil, false
	}
	if !forwarded {
		return r, true
	}
	if record := requestRecordOf(r); record != nil {
		record.peer = address
	}
	return r.WithContext(withCallerAddress(r.Context(), address)), true
}

const proxiedNeedsBrokerToken = "a request through a trusted proxy (ENVOY_TRUSTED_PROXY_RANGES) is served only on a broker access token under the DPoP scheme"

func (a listenerAPIAuth) refuseProxiedWithoutBrokerToken(w http.ResponseWriter, r *http.Request, path string) {
	a.recordProxyRefusal(r, path, "no_broker_token")
	a.refusals.writeError(w, r, refusal.ProxiedWithoutBrokerToken, http.StatusUnauthorized, proxiedNeedsBrokerToken)
}

func (a listenerAPIAuth) recordProxyRefusal(r *http.Request, path, reason string) {
	a.proxyRefusals.Inc([2]string{"path", path})
	a.logger.Warn("listener: request through a trusted proxy without a broker token",
		slog.String("caller", callerPeer(r)),
		slog.String("path", path),
		slog.String("presented", presentedClass(r)),
		slog.String("reason", reason),
		slog.String("remote", r.RemoteAddr))
}

func presentedClass(r *http.Request) string {
	authorization := r.Header.Get("Authorization")
	scheme, rest, split := strings.Cut(authorization, " ")
	switch {
	case strings.TrimSpace(authorization) == "":
		return "none"
	case !split || strings.TrimSpace(rest) == "":
		return "other"
	case strings.EqualFold(scheme, "bearer"):
		return "bearer"
	case strings.EqualFold(scheme, "dpop"):
		return "dpop"
	}
	return "other"
}

func newProxyRefusals(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_listener_proxy_refusals_total",
		"Requests /v1 refused because they came through a trusted proxy (ENVOY_TRUSTED_PROXY_RANGES) without a broker token, by route")
}

func newDirectRefusals(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_listener_direct_refusals_total",
		"Requests /v1 refused because they came from a peer outside ENVOY_TRUSTED_PROXY_RANGES without a broker token, on a listener whose only credential is a broker token it requires, by route")
}

func refuseBrokerToken(w http.ResponseWriter, logger *logging.Logger, r *http.Request, brokers *brokerTokens, refusals *registrationRefusals, err error) {
	reason := brokerTokenReason(err)
	logger.Warn("listener: broker token rejected",
		slog.String("reason", reason),
		requestPath(r))
	switch {
	case errors.Is(err, errBrokerTokensStarting):
		w.Header().Set("Retry-After", "1")
		refusals.writeJSON(w, r, refusal.TokensOpening, http.StatusServiceUnavailable,
			listenerwire.APIError{Code: listenerwire.CodeServiceStarting, Error: listenerwire.ServiceStarting})
	case errors.Is(err, ciphertoken.ErrStandingLapsed):
		refuseLapsedBrokerToken(w, r, refusals)
	case errors.Is(err, ciphertoken.ErrBrokerUnreachable):
		retryAfter := 1
		if wait, named := ciphertoken.RetryAfter(err); named {
			retryAfter = ratelimit.RetryAfterSeconds(wait)
		}
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		refusals.writeJSON(w, r, refusal.BrokerUnreachable, http.StatusServiceUnavailable,
			listenerwire.APIError{Code: listenerwire.CodeBrokerUnreachable, Error: "the secrets broker cannot be reached; try again in a minute"})
	case errors.Is(err, ciphertoken.ErrRateLimited):
		w.Header().Set("Retry-After", strconv.Itoa(brokers.retryAfter()))
		refusals.writeError(w, r, refusal.RateLimited, http.StatusTooManyRequests, "too many access tokens checked from this address")
	case reason == brokerTokenCheckFailed:
		w.Header().Set("Retry-After", "1")
		refusals.writeJSON(w, r, refusal.TokenCheckFailed, http.StatusServiceUnavailable,
			listenerwire.APIError{Code: listenerwire.CodeTokenUnchecked, Error: "this access token could not be checked; try again in a minute"})
	case errors.Is(err, ciphertoken.ErrNotActive):
		refusals.writeJSON(w, r, refusal.TokenNotActive, http.StatusUnauthorized, listenerwire.APIError{Code: listenerwire.CodeBrokerTokenNotActive, Error: "unauthorized"})
	default:
		refusals.writeError(w, r, refusal.TokenRefused, http.StatusUnauthorized, "unauthorized")
	}
}

func refuseHeldBrokerToken(w http.ResponseWriter, logger *logging.Logger, r *http.Request, refusals *registrationRefusals, caller ciphertoken.Caller) {
	logger.Warn("listener: broker token rejected",
		slog.String("reason", relaySocketReasonMembershipHeld),
		requestPath(r))
	held := caller.Person + "'s credentials"
	if caller.Person == "" {
		held = "the credentials of the person this session's name belongs to"
	}
	refusals.writeJSON(w, r, refusal.MembershipHeld, http.StatusUnauthorized, listenerwire.APIError{Code: listenerwire.CodeMembershipHeld, Error: fmt.Sprintf(
		"Dispatch holds %s; they work again once Dispatch confirms them", held)})
}

func refuseLapsedBrokerToken(w http.ResponseWriter, r *http.Request, refusals *registrationRefusals) {
	w.Header().Set("Retry-After", "60")
	refusals.writeJSON(w, r, refusal.MembershipLapsed, http.StatusServiceUnavailable, listenerwire.APIError{Code: listenerwire.CodeBrokerUnavailable,
		Error: "whether this token's person may still act could not be read; try again in a minute"})
}

const brokerTokenCheckFailed = "check_failed"

func brokerTokenReason(err error) string {
	switch {
	case errors.Is(err, errBrokerTokensStarting):
		return "starting"
	case errors.Is(err, ciphertoken.ErrNotActive):
		return "not_active"
	case errors.Is(err, ciphertoken.ErrKeyMismatch):
		return "key_mismatch"
	case errors.Is(err, ciphertoken.ErrProofInvalid), errors.Is(err, ciphertoken.ErrNotPresented):
		return "proof_invalid"
	case errors.Is(err, ciphertoken.ErrNotASession):
		return "not_a_session"
	case errors.Is(err, ciphertoken.ErrRateLimited):
		return "rate_limited"
	case errors.Is(err, ciphertoken.ErrStandingLapsed):
		return relaySocketReasonDeadlinePassed
	case errors.Is(err, ciphertoken.ErrBrokerUnreachable):
		return "unavailable"
	}
	return brokerTokenCheckFailed
}

func brokerTokenRefused(reason string) bool {
	switch reason {
	case "starting", "rate_limited", "unavailable", brokerTokenCheckFailed:
		return false
	}
	return true
}

func servesHost(host string, allowedHosts []string) bool {
	name := config.HostName(host)
	if name == "" {
		return false
	}
	return isLoopbackHost(name) || slices.Contains(allowedHosts, name)
}

func isAPIAuthExemptPath(path string) bool {
	return path == "/healthz" || path == "/metrics" || strings.HasPrefix(path, "/webhook/")
}

func isStopRequest(r *http.Request) bool {
	switch r.Method {
	case http.MethodPost:
		return r.URL.Path == "/v1/interests/unsubscribe"
	case http.MethodDelete:
		session, found := strings.CutPrefix(r.URL.Path, "/v1/sessions/")
		return found && session != "" && !strings.Contains(session, "/")
	}
	return false
}

func stopOutlivesItsCaller(r *http.Request, clk clock.Clock) (*http.Request, context.CancelFunc) {
	caller := stopCaller{ctx: r.Context(), clock: clk, arrived: clk.Now()}
	ctx, release := clock.WithShownTimeout(clk, context.WithValue(context.WithoutCancel(caller.ctx), stopCallerKey{}, caller), stopRequestBound())
	return r.WithContext(ctx), release
}

type stopCallerKey struct{}

type stopCaller struct {
	ctx     context.Context
	clock   clock.Clock
	arrived time.Time
}

func callerContext(r *http.Request) context.Context {
	if caller, ok := r.Context().Value(stopCallerKey{}).(stopCaller); ok {
		return caller.ctx
	}
	return r.Context()
}

func unsubscribeContext(r *http.Request, clk clock.Timeouts, topics []string) (context.Context, context.CancelFunc) {
	caller, noted := r.Context().Value(stopCallerKey{}).(stopCaller)
	ordinary := slices.ContainsFunc(topics, func(topic string) bool { return !store.TopicOfRole(topic) })
	if !noted || !ordinary {
		return clock.WithShownTimeout(clk, r.Context(), listenerSendRequestBudget)
	}
	spent := caller.clock.Now().Sub(caller.arrived)
	ctx, cancel := clock.WithShownTimeout(clk, r.Context(), listenerSendRequestBudget-spent)
	forget := context.AfterFunc(caller.ctx, cancel)
	if caller.ctx.Err() != nil {
		cancel()
	}
	return ctx, func() {
		forget()
		cancel()
	}
}

func stopRequestBound() time.Duration {
	return ciphertoken.IntrospectTimeout + spentProofCreateBound() + listenerSendRequestBudget
}

func resolveListenerOIDCConfig(getenv func(string) string) (issuer, audience string, err error) {
	return oidc.ConfigFromEnv(getenv, "ENVOY_OIDC_ISSUER", "ENVOY_OIDC_AUDIENCE")
}

const serviceAccountSubjectPrefix = "system:serviceaccount:"

func resolveListenerOIDCAccounts(getenv func(string) string, issuer string) ([]string, error) {
	value := getenv("ENVOY_OIDC_ACCOUNTS")
	if value == "" {
		return nil, nil
	}
	if strings.TrimFunc(value, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) == "" {
		return nil, errors.New("ENVOY_OIDC_ACCOUNTS is set but names no account; list the system:serviceaccount:<namespace>:<name> subjects to admit, or leave it unset to admit every subject the ENVOY_OIDC_ISSUER/ENVOY_OIDC_AUDIENCE pair verifies")
	}
	accounts, err := splitAccountList("ENVOY_OIDC_ACCOUNTS", value)
	if err != nil {
		return nil, err
	}
	if issuer == "" {
		return nil, errors.New("ENVOY_OIDC_ACCOUNTS needs ENVOY_OIDC_ISSUER and ENVOY_OIDC_AUDIENCE: it names the projected-token callers that pair's verifier admits")
	}
	for _, account := range accounts {
		rest, prefixed := strings.CutPrefix(account, serviceAccountSubjectPrefix)
		namespace, name, found := strings.Cut(rest, ":")
		if !prefixed || !found || namespace == "" || name == "" || strings.Contains(name, ":") {
			return nil, fmt.Errorf("ENVOY_OIDC_ACCOUNTS must be system:serviceaccount:<namespace>:<name> subjects separated by commas or spaces, got %q", account)
		}
	}
	return accounts, nil
}

func resolveListenerGoogleConfig(getenv func(string) string, front rolefront.Front) (audience string, accounts []string, err error) {
	audience = strings.TrimSpace(getenv("ENVOY_OIDC_GOOGLE_AUDIENCE"))
	if value := fold.ASCII(getenv("ENVOY_OIDC_GOOGLE_ACCOUNTS")); strings.TrimSpace(value) != "" {
		if accounts, err = splitAccountList("ENVOY_OIDC_GOOGLE_ACCOUNTS", value); err != nil {
			return "", nil, err
		}
	}
	switch {
	case audience == "" && len(accounts) == 0:
		return "", nil, nil
	case len(accounts) == 0 && front.Enforced():
		return audience, nil, nil
	case len(accounts) == 0:
		return "", nil, errors.New("ENVOY_OIDC_GOOGLE_ACCOUNTS is required when ENVOY_OIDC_GOOGLE_AUDIENCE is set: an audience no account is listed for admits no caller")
	case audience == "":
		return "", nil, errors.New("ENVOY_OIDC_GOOGLE_AUDIENCE is required when ENVOY_OIDC_GOOGLE_ACCOUNTS is set: it is the audience the listed accounts' tokens must carry")
	}
	for _, account := range accounts {
		if !oidc.EmailShape.MatchString(account) {
			return "", nil, fmt.Errorf("ENVOY_OIDC_GOOGLE_ACCOUNTS must be Google account addresses separated by commas or spaces, got %q", account)
		}
	}
	return audience, accounts, nil
}

const dispatchPrincipalShape = "ENVOY_DISPATCH_PRINCIPAL must be one system:serviceaccount:<namespace>:<name> subject or one Google service account address, got %q"

func resolveListenerDispatchPrincipal(getenv func(string) string, front rolefront.Front, issuer string, accounts, googleAccounts []string) (string, error) {
	value := strings.TrimSpace(getenv("ENVOY_DISPATCH_PRINCIPAL"))
	if value == "" {
		return "", nil
	}
	if rest, prefixed := strings.CutPrefix(value, serviceAccountSubjectPrefix); prefixed {
		namespace, name, found := strings.Cut(rest, ":")
		switch {
		case !found || namespace == "" || name == "" || strings.Contains(name, ":") || strings.ContainsFunc(value, unicode.IsSpace):
			return "", fmt.Errorf(dispatchPrincipalShape, value)
		case front.Enforced():
		case issuer == "":
			return "", fmt.Errorf("ENVOY_DISPATCH_PRINCIPAL %q is a service-account subject, which only a projected token proves, and needs ENVOY_OIDC_ISSUER and ENVOY_OIDC_AUDIENCE", value)
		case len(accounts) > 0 && !slices.Contains(accounts, value):
			return "", fmt.Errorf("ENVOY_DISPATCH_PRINCIPAL %q is not one of the subjects ENVOY_OIDC_ACCOUNTS admits, so no token of it could be admitted", value)
		}
		return value, nil
	}
	address := fold.ASCII(value)
	switch {
	case !oidc.EmailShape.MatchString(address):
		return "", fmt.Errorf(dispatchPrincipalShape, value)
	case front.Enforced():
	case len(googleAccounts) == 0:
		return "", fmt.Errorf("ENVOY_DISPATCH_PRINCIPAL %q is an address, which only a Google identity token proves, and needs ENVOY_OIDC_GOOGLE_AUDIENCE and ENVOY_OIDC_GOOGLE_ACCOUNTS", value)
	case !slices.Contains(googleAccounts, address):
		return "", fmt.Errorf("ENVOY_DISPATCH_PRINCIPAL %q is not one of the accounts ENVOY_OIDC_GOOGLE_ACCOUNTS admits, so no token of it could be admitted", value)
	}
	return address, nil
}

func splitAccountList(setting, value string) ([]string, error) {
	pieces := strings.Split(value, ",")
	var entries []string
	for i, piece := range pieces {
		fields := strings.Fields(piece)
		if len(fields) == 0 {
			return nil, fmt.Errorf("%s holds an empty entry, number %d of the %d its commas separate in %q; separate its entries with one comma or with spaces, and end it with no comma", setting, i+1, len(pieces), value)
		}
		entries = append(entries, fields...)
	}
	return entries, nil
}

func describeListenerAPIAuth(auth listenerAPIAuth, issuer string) string {
	named := make([]string, 0, 4)
	if auth.token != "" {
		named = append(named, "shared token")
	}
	if issuer != "" {
		described := "oidc " + redact.URL(issuer)
		if len(auth.accounts) > 0 && !auth.roleFront.Enforced() {
			described += " for " + strings.Join(auth.accounts, ", ")
		}
		named = append(named, described)
	}
	if auth.google != nil {
		described := "google " + auth.google.audience
		if len(auth.google.accounts) > 0 && !auth.roleFront.Enforced() {
			described += " for " + strings.Join(auth.google.accounts, ", ")
		}
		named = append(named, described)
	}
	if auth.roleFront.Enforced() {
		named = append(named, "identity tokens only beside a role that the role front gives, with no account list deciding ("+config.RoleFrontEnvVar+"=enforce)")
	}
	if described := auth.brokers.describe(); described != "" {
		if len(auth.edgeProjects) > 0 {
			described += " alone, as the edge listener of " + strings.Join(auth.edgeProjects, ", ")
		}
		named = append(named, described)
	}
	if len(named) == 0 {
		return "disabled"
	}
	return strings.Join(named, " and ")
}

func describeListenerAPIHosts(auth listenerAPIAuth) string {
	if auth.requiresCredential() {
		if len(auth.allowedHosts) > 0 {
			return "any (a credential is required, so ENVOY_ALLOWED_HOSTS is unused)"
		}
		return "any (a credential is required)"
	}
	if len(auth.allowedHosts) == 0 {
		return "loopback"
	}
	return "loopback, " + strings.Join(auth.allowedHosts, ", ")
}

func validateListenerAPIAuth(cfg config.Service, auth listenerAPIAuth, allowUnauthenticated string) error {
	if auth.requiresCredential() || allowUnauthenticated == "1" || isLoopbackHost(cfg.ListenHost) {
		return nil
	}
	listen := fmt.Sprintf("ENVOY_LISTEN_HOST=%q is not loopback", cfg.ListenHost)
	if cfg.ListenSocket != nil {
		listen = cfg.ListenSocket.String() + ", is not on loopback"
	}
	return fmt.Errorf("ENVOY_API_TOKEN, the ENVOY_OIDC_ISSUER/ENVOY_OIDC_AUDIENCE pair, the ENVOY_OIDC_GOOGLE_AUDIENCE/ENVOY_OIDC_GOOGLE_ACCOUNTS pair or %s with the broker-token settings beside it is required when %s. Set ENVOY_API_ALLOW_UNAUTHENTICATED=1 only where something else fences the port. The clustered hub's tailnet-only session listener sets it, behind a NetworkPolicy that admits the tailnet entry's pods alone; one that pods of the cluster reach takes the ENVOY_OIDC_ISSUER/ENVOY_OIDC_AUDIENCE pair with ENVOY_OIDC_ACCOUNTS", EnvBrokerURL, listen)
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
