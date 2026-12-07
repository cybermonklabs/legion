package main

// edge.go is the listener's edge mode (dispatch://INFRA-8301): the listener an outside person's
// agents reach Envoy through, with the agent token that person made in Dispatch and the edge's
// address alone. It is on when ENVOY_EDGE_UPSTREAM_URL is set, and the edge is then a front of its
// own, which shares nothing of a shared listener's start: it holds no store, no bucket, no stream
// read, no session consumer, no role lane and no NATS connection of its own, and no setting of it
// names a project. It serves three things.
//
//   - The gate (edgeGate): every request but /healthz, /readyz and /livez first spends one request
//     of its caller's address bucket (edgeAddressLimit, keyed as edge_forwarded.go reads the
//     caller's address), and then needs a bearer that Dispatch accepts at that moment as a person's
//     agent token that sees a project (agenttoken.Admit, asked at every request, no answer kept).
//     Every other request is refused 401 with the body every unknown credential gets, or 503 with
//     Retry-After while Dispatch gives no answer about the token, and nothing of it is forwarded.
//     An accepted request gives its bucket's request back, so only junk spends a caller's bucket.
//   - The forward (edgeForward): the shared listener's /v1 session routes the clients call
//     (packages/envoy-client/src/transport.ts) and the edge's own check of a session, each to
//     ENVOY_EDGE_UPSTREAM_URL, proven with the edge's projected platform token
//     (ENVOY_EDGE_UPSTREAM_TOKEN_FILE) as the bearer and carrying the caller's agent token in
//     listenerwire.AgentTokenHeader, the caller's own Authorization dropped. The shared listener
//     asks Dispatch about the token itself and holds the session to the projects of its answer
//     (edge_hop.go, edge_bound.go). Every other path, each of the broker's among them, is 404 at
//     the edge: the edge holds no broker client and no broker URL.
//   - The relay socket (relay_socket.go): the socket a client opens at the edge is served here, on
//     one NATS connection for each pair of a token and a session that holds a socket on this
//     replica, which the NATS auth service admits with the agent token and grants that session's
//     own delivery subject spelled with the token's id (natscred.EdgeSession, natsgrant.EdgeSession).
//
// The start refuses every setting the edge does not read and that would admit a caller, or serve a
// route, the edge does not (validateEdgeMode), each refusal naming the variable.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

// The settings of edge mode. ENVOY_EDGE_UPSTREAM_URL turns it on, and the edge also needs
// ENVOY_EDGE_UPSTREAM_TOKEN_FILE, ENVOY_AGENT_TOKEN_DISPATCH_URL (agentTokenDispatchURLEnv),
// NATS_URLS, and NATS_SERVICE_TOKEN_FILE or NATS_SERVICE_GOOGLE_AUDIENCE (resolveEdgeSettings).
// ENVOY_EDGE_PROJECTS is retired: a listener that sets it refuses to start, edge or not.
const (
	edgeUpstreamURLEnv       = "ENVOY_EDGE_UPSTREAM_URL"
	edgeUpstreamTokenFileEnv = "ENVOY_EDGE_UPSTREAM_TOKEN_FILE"
	edgeProjectsEnv          = "ENVOY_EDGE_PROJECTS"
)

// edgeRefusedSettings are the settings an edge refuses to start beside: each admits a caller by
// something other than a Dispatch agent token, holds a project list, reaches the secrets broker,
// connects to NATS as a stored seed or through a proxy the edge does not dial, or serves a route
// the edge does not. Every ENVOY_OIDC_* and ENVOY_EDGE_HOP_OIDC_* setting is refused too
// (edgeRefusedPrefixes).
var edgeRefusedSettings = []string{
	"ENVOY_API_TOKEN",
	"ENVOY_DISPATCH_PRINCIPAL",
	"ENVOY_LEGION_DAEMON_PRINCIPALS",
	edgeAccountsEnv,
	"ENVOY_WEBHOOKS",
	"ENVOY_GITHUB_WEBHOOK_SECRET",
	"ENVOY_SLACK_SIGNING_SECRET",
	EnvBrokerURL,
	EnvBrokerAccountTokenFile,
	EnvBrokerGoogleAudience,
	EnvPublicURL,
	bus.NkeySeedEnvVar,
	"NATS_NKEY_SEED_FILE",
	bus.SOCKS5ProxyEnvVar,
}

// edgeRefusedPrefixes begin every setting of the shared listener's identity-token credentials
// (ENVOY_OIDC_ISSUER and the rest) and of the edge hop it verifies (ENVOY_EDGE_HOP_OIDC_ISSUER,
// ENVOY_EDGE_HOP_OIDC_AUDIENCE): an edge admits no identity token, and proves its own hop rather
// than verifying one.
var edgeRefusedPrefixes = []string{"ENVOY_OIDC_", "ENVOY_EDGE_HOP_OIDC_"}

// edgeSettings is what edge mode reads, once resolveEdgeSettings has refused every setting it does
// not.
type edgeSettings struct {
	// upstream is ENVOY_EDGE_UPSTREAM_URL, the shared listener the edge forwards to: an http(s)
	// origin that names no project.
	upstream *url.URL
	// hopToken reads ENVOY_EDGE_UPSTREAM_TOKEN_FILE afresh at each forward: the edge's projected
	// platform token for the shared listener's hop audience, which the kubelet rewrites in place.
	hopToken natscred.TokenReader
	// dispatchURL is ENVOY_AGENT_TOKEN_DISPATCH_URL, the Dispatch the gate and the socket ask
	// about each agent token.
	dispatchURL string
	// natsURLs is NATS_URLS, the hub the socket's session connections reach.
	natsURLs []string
	// natsToken reads the platform token each session connection presents to the auth service as
	// a service's: NATS_SERVICE_TOKEN_FILE's file, or this VM's Google identity token for
	// NATS_SERVICE_GOOGLE_AUDIENCE.
	natsToken natscred.TokenReader
}

// validateEdgeMode refuses a start whose environ, the process's environment as os.Environ writes
// it, sets ENVOY_EDGE_PROJECTS, retired since the edge reads each agent token's projects from
// Dispatch, on any listener; and, where edge mode is on, a start beside any setting
// edgeRefusedSettings or edgeRefusedPrefixes names. A setting set blank is unset. Each refusal
// names the variable.
func validateEdgeMode(edge bool, environ []string) error {
	env := make(map[string]string, len(environ))
	var prefixed []string
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		if strings.TrimSpace(value) == "" {
			continue
		}
		env[name] = value
		for _, prefix := range edgeRefusedPrefixes {
			if strings.HasPrefix(name, prefix) {
				prefixed = append(prefixed, name)
			}
		}
	}
	if _, set := env[edgeProjectsEnv]; set {
		return fmt.Errorf("%s is retired: the edge listener (%s) names no project, and reads the projects of each agent token from Dispatch (%s) at every request, so unset it",
			edgeProjectsEnv, edgeUpstreamURLEnv, agentTokenDispatchURLEnv)
	}
	if !edge {
		return nil
	}
	slices.Sort(prefixed)
	var refused []string
	for _, name := range edgeRefusedSettings {
		if _, set := env[name]; set {
			refused = append(refused, name)
		}
	}
	refused = append(refused, prefixed...)
	if len(refused) > 0 {
		return fmt.Errorf("%s set beside %s: an edge listener admits a Dispatch agent token alone, holds no project list, no broker setting and no stored NATS seed, and serves no webhook, so unset it",
			strings.Join(refused, ", "), edgeUpstreamURLEnv)
	}
	return nil
}

// resolveEdgeSettings is edge mode's start: nil for a listener that is no edge, whose
// ENVOY_EDGE_UPSTREAM_URL is unset or blank, once validateEdgeMode passed it, and otherwise the
// settings the edge reads. lookup is the process's environment (os.LookupEnv) and environ the same
// as os.Environ writes it. Each refusal names the variable: one validateEdgeMode refuses, an
// upstream that is no http(s) origin, a hop token file or a Dispatch URL missing, a hop token file
// that cannot be read, no NATS platform token or both of them, and a NATS server URL that is not
// this machine's unless ENVOY_ALLOW_REMOTE_NATS=1, as every listener's bus client refuses one.
func resolveEdgeSettings(cfg config.Service, lookup func(string) (string, bool), environ []string) (*edgeSettings, error) {
	value := func(name string) string {
		raw, _ := lookup(name)
		return strings.TrimSpace(raw)
	}
	upstream := value(edgeUpstreamURLEnv)
	if err := validateEdgeMode(upstream != "", environ); err != nil {
		return nil, err
	}
	if upstream == "" {
		return nil, nil
	}
	upstreamURL, err := edgeOrigin(edgeUpstreamURLEnv, upstream)
	if err != nil {
		return nil, err
	}
	tokenFile := value(edgeUpstreamTokenFileEnv)
	if tokenFile == "" {
		return nil, fmt.Errorf("%s is required beside %s: it names the edge's projected platform token, which proves each forward to the shared listener", edgeUpstreamTokenFileEnv, edgeUpstreamURLEnv)
	}
	hopToken := natscred.ServiceFile(tokenFile, edgeUpstreamTokenFileEnv)
	if _, err := hopToken.Read(); err != nil {
		return nil, err
	}
	dispatchURL := value(agentTokenDispatchURLEnv)
	if dispatchURL == "" {
		return nil, fmt.Errorf("%s is required beside %s: it is the Dispatch the edge asks about each agent token", agentTokenDispatchURLEnv, edgeUpstreamURLEnv)
	}
	if _, err := edgeOrigin(agentTokenDispatchURLEnv, dispatchURL); err != nil {
		return nil, err
	}
	natsToken, err := edgeNATSToken(value)
	if err != nil {
		return nil, err
	}
	urls, position, why := natsurl.Check(cfg.NATSURLs)
	if why != "" {
		return nil, fmt.Errorf("NATS_URLS: server URL %d of %d cannot be read: %s", position, len(cfg.NATSURLs), why)
	}
	if value(bus.AllowRemoteEnvVar) != "1" {
		// Positions count in the list as configured, blank entries included, as the refusal
		// above and every listener's bus client count them (bus.refuseRemoteNATS).
		for index, raw := range cfg.NATSURLs {
			if strings.TrimSpace(raw) == "" || bus.LocalNATSURL(raw) {
				continue
			}
			return nil, fmt.Errorf("NATS_URLS: server URL %d of %d names another machine (set %s=1 to reach it)", index+1, len(cfg.NATSURLs), bus.AllowRemoteEnvVar)
		}
	}
	return &edgeSettings{upstream: upstreamURL, hopToken: hopToken, dispatchURL: dispatchURL, natsURLs: urls, natsToken: natsToken}, nil
}

// edgeOrigin is raw, setting's value, read as an http(s) URL naming a host and no user, query or
// fragment, or a refusal naming setting and never the value, which can hold a credential pasted
// there.
func edgeOrigin(setting, raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("%s must be an http or https URL naming a host, with no user, query or fragment", setting)
	}
	return parsed, nil
}

// edgeNATSToken is the platform token every session connection presents to the NATS auth service,
// read as a service's: NATS_SERVICE_TOKEN_FILE's file, read once here so a start whose file cannot
// be read refuses, or this VM's Google identity token for NATS_SERVICE_GOOGLE_AUDIENCE, one token
// every pair's connection presents until edgeGoogleTokenMargin before its expiry
// (natscred.ReusedUntil), so a replica's reconnects ask the metadata server for one token, not one
// each. Exactly one of the two is required.
func edgeNATSToken(value func(string) string) (natscred.TokenReader, error) {
	file, audience := value(bus.ServiceTokenFileEnvVar), value(bus.ServiceGoogleAudienceEnvVar)
	switch {
	case file != "" && audience != "":
		return nil, fmt.Errorf("%s and %s are both set; an edge's session connections present one platform token, so set one", bus.ServiceTokenFileEnvVar, bus.ServiceGoogleAudienceEnvVar)
	case audience != "":
		return natscred.ReusedUntil(natscred.ServiceGoogle(audience, bus.ServiceGoogleAudienceEnvVar), edgeGoogleTokenMargin), nil
	case file == "":
		return nil, fmt.Errorf("%s or %s is required beside %s: each session connection of the edge presents that platform token to the NATS auth service", bus.ServiceTokenFileEnvVar, bus.ServiceGoogleAudienceEnvVar, edgeUpstreamURLEnv)
	}
	reader := natscred.ServiceFile(file, bus.ServiceTokenFileEnvVar)
	if _, err := reader.Read(); err != nil {
		return nil, err
	}
	return reader, nil
}

// edgeGoogleTokenMargin is how long before its expiry the edge stops presenting a Google identity
// token it read and reads another: above the 30 s the auth service gives an edge session's user,
// so a connection admitted on a token reconnects before that token lapses.
const edgeGoogleTokenMargin = time.Minute

// edgeAddressLimit is the bucket each caller's address has at the edge, spent once by every gated
// request before Dispatch is asked about its token: the broker-token check's introspection bucket,
// a burst of 20 and five a second (ciphertoken.DefaultAddressLimit), which bounds the asks one
// address makes Dispatch do. An admitted request gives its request back (edgeGate), so a caller
// whose token Dispatch accepts never runs its bucket dry, and only junk spends it.
var edgeAddressLimit = ciphertoken.DefaultAddressLimit

// edgeGate is the edge's admission (R1): the caller's address bucket, then Dispatch's answer for
// the request's bearer, asked at every request.
type edgeGate struct {
	tokens *agenttoken.Admission
	bucket *ratelimit.Keyed
	logger *logging.Logger
	now    func() time.Time
}

func newEdgeGate(tokens *agenttoken.Admission, logger *logging.Logger) *edgeGate {
	return &edgeGate{tokens: tokens, bucket: ratelimit.NewKeyed(edgeAddressLimit), logger: logger, now: time.Now}
}

// edgeCallerKey is the context key the gate carries an admitted caller under (withEdgeCaller).
type edgeCallerKey struct{}

// edgeAdmitted is a caller the gate admitted: Dispatch's answer for its token, and the token
// itself, which the forward carries in listenerwire.AgentTokenHeader and the relay socket presents
// at each recheck and on its session connection. The token reaches no log line.
type edgeAdmitted struct {
	caller agenttoken.Caller
	token  string
}

func withEdgeCaller(ctx context.Context, admitted edgeAdmitted) context.Context {
	return context.WithValue(ctx, edgeCallerKey{}, admitted)
}

// edgeCallerOf is the caller the gate admitted r on, and whether it admitted one.
func edgeCallerOf(r *http.Request) (edgeAdmitted, bool) {
	admitted, ok := r.Context().Value(edgeCallerKey{}).(edgeAdmitted)
	return admitted, ok
}

// edgeHealthPath reports whether path is one of the three routes the edge serves with no
// credential, none of which names a session or a project.
func edgeHealthPath(path string) bool {
	return path == "/healthz" || path == "/readyz" || path == "/livez"
}

// wrap is the gate in front of next, the edge's routes. A request from Google's load balancer that
// names no address the balancer forwarded is refused 400 (edgeCallerAddress); one whose address has
// no request left in its bucket is refused 429 with the wait as Retry-After, with nothing asked of
// Dispatch. A bearer Dispatch does not accept as a person's agent token that sees a project, and a
// request with no bearer, is refused 401 with the body every unknown credential gets; one Dispatch
// gave no answer about is refused 503 with the Retry-After Dispatch named, or 1, and the code
// listenerwire.CodeAgentTokenUnanswered. An admitted request gives back the request it took and
// reaches next carrying its caller (withEdgeCaller). Each refusal logs one line naming the path and
// the class, never the token.
func (g *edgeGate) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if edgeHealthPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		address, forwarded, err := edgeCallerAddress(r)
		if err != nil {
			g.logger.Warn("edge: request without the address Google's load balancer forwards",
				slog.String("reason", err.Error()), slog.String("path", r.URL.Path), slog.String("remote", r.RemoteAddr))
			writeJSONError(w, http.StatusBadRequest, edgeForwardedRefusal)
			return
		}
		if forwarded {
			r = r.WithContext(withCallerAddress(r.Context(), address))
		}
		key := listenerSourceAddress(r)
		giveBack, ok := g.bucket.TakeAt(key, g.now())
		if !ok {
			g.logger.Warn("edge: request refused: its address has no request left in its bucket",
				slog.String("path", r.URL.Path), slog.String("address", key))
			w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(g.bucket.WaitAt(key, g.now()))))
			writeJSONError(w, http.StatusTooManyRequests, "too many requests from this address; try again after the wait Retry-After names")
			return
		}
		raw, bearer := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
		if !bearer {
			g.logger.Warn("edge: request refused: it presents no bearer", slog.String("path", r.URL.Path))
			writeJSONError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		caller, err := g.tokens.Admit(r.Context(), raw)
		if err != nil {
			var unavailable *agenttoken.UnavailableError
			if errors.As(err, &unavailable) {
				g.logger.Warn("edge: Dispatch gave no answer about a request's agent token",
					slog.String("path", r.URL.Path), slog.String("error", err.Error()))
				writeAgentTokenUnanswered(w, unavailable)
				return
			}
			g.logger.Warn("edge: request refused: its bearer is no agent token Dispatch accepts",
				slog.String("path", r.URL.Path), slog.String("reason", err.Error()))
			writeJSONError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		giveBack(g.now())
		next.ServeHTTP(w, r.WithContext(withEdgeCaller(r.Context(), edgeAdmitted{caller: caller, token: raw})))
	})
}

// edgeForwardedPatterns are the routes the edge forwards to the shared listener (R4): the client's
// /v1 session routes (packages/envoy-client/src/transport.ts) and the edge's own check of a
// session (edgeCheckPattern), which the relay socket forwards too. The edge forwards no other path.
var edgeForwardedPatterns = []string{
	http.MethodPost + " /v1/interests/subscribe",
	http.MethodPost + " /v1/interests/unsubscribe",
	http.MethodGet + " /v1/interests/{session}",
	http.MethodPost + " " + sendRoute,
	http.MethodPost + " " + publishRoute,
	http.MethodPost + " /v1/roles/set",
	http.MethodGet + " /v1/roles/{role}",
	http.MethodGet + " /v1/sessions",
	http.MethodDelete + " /v1/sessions/{session}",
	http.MethodPost + " " + edgeCheckPattern,
}

// newEdgeMux is the edge's routes behind the gate: each of edgeForwardedPatterns to forward, the
// relay socket to socket, the three health routes, and 404 for every other path, the broker's
// among them. registered, when set, is told each pattern as it is registered: the seam the route
// inventory reads (TestEdgeAgentTokenRefusesEveryRouteWithoutAnAcceptedToken), so a route added
// here fails that test until a row covers it.
func newEdgeMux(forward, socket http.Handler, registered func(pattern string)) *http.ServeMux {
	mux := http.NewServeMux()
	handle := func(pattern string, handler http.Handler) {
		mux.Handle(pattern, handler)
		if registered != nil {
			registered(pattern)
		}
	}
	handle("/healthz", http.HandlerFunc(edgeServing))
	handle("/readyz", http.HandlerFunc(edgeServing))
	handle("/livez", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	for _, pattern := range edgeForwardedPatterns {
		handle(pattern, forward)
	}
	handle(http.MethodGet+" "+relaySocketPattern, socket)
	handle("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSONError(w, http.StatusNotFound, "not found")
	}))
	return mux
}

// edgeServing is the edge's /healthz and /readyz: 200 serving whenever the process serves, since
// the edge waits on nothing of its own. A replica that cannot reach Dispatch, the shared listener
// or the hub still answers each request with that one's refusal, which no other replica would
// answer otherwise.
func edgeServing(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "serving", "mode": "edge"})
}

// edgeUpstreamWait bounds one forward's wait for the shared listener's answer headers, and the
// edge's check of a session whole: above the budget the shared listener gives a route
// (sendRequestBudget), so its own answer, a refusal or a 503, is what reaches the client.
const edgeUpstreamWait = 30 * time.Second

// edgeForward is the forward (R4) to the shared listener at upstream, each request proven with
// the token hopToken reads at that moment.
type edgeForward struct {
	upstream *url.URL
	hopToken natscred.TokenReader
	proxy    *httputil.ReverseProxy
	client   *http.Client
	logger   *logging.Logger
}

// edgeHopKey is the context key a forward carries the hop token it read under, for the proxy's
// rewrite.
type edgeHopKey struct{}

func newEdgeForward(upstream *url.URL, hopToken natscred.TokenReader, logger *logging.Logger) *edgeForward {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = edgeUpstreamWait
	// Every forward and every socket's check goes to the one upstream host: keep as many idle
	// connections to it as a replica holds sockets, not the default two.
	transport.MaxIdleConnsPerHost = relaySocketMaxPerListener
	f := &edgeForward{upstream: upstream, hopToken: hopToken, logger: logger, client: &http.Client{Transport: transport, Timeout: edgeUpstreamWait}}
	f.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			admitted, _ := edgeCallerOf(pr.In)
			hop, _ := pr.In.Context().Value(edgeHopKey{}).(string)
			pr.SetURL(upstream)
			edgeHopHeaders(pr.Out.Header, hop, admitted.token)
		},
		Transport: transport,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			f.unreached(w, r.URL.Path, err)
		},
	}
	return f
}

// edgeHopHeaders makes header, a forward's, the hop's: the caller's own credentials are dropped,
// its bearer, a DPoP proof, its cookies and any agent token header it wrote itself, and the
// edge's own platform token is the bearer, with the admitted caller's agent token in
// listenerwire.AgentTokenHeader. Every other header is the caller's, as the shared listener's
// routes read it (Content-Type, listenerwire.ReadsHeader).
func edgeHopHeaders(header http.Header, hopToken, agentToken string) {
	for _, name := range []string{"Authorization", "DPoP", "Cookie", listenerwire.AgentTokenHeader} {
		header.Del(name)
	}
	header.Set("Authorization", bearerPrefix+hopToken)
	header.Set(listenerwire.AgentTokenHeader, agentToken)
}

// ServeHTTP forwards r, a request the gate admitted on one of edgeForwardedPatterns, to the shared
// listener, and answers the client with the shared listener's answer as it is. A hop token that
// cannot be read, and a shared listener that does not answer, are 503 with Retry-After 1, logged.
func (f *edgeForward) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hop, err := f.hopToken.Read()
	if err != nil {
		f.unreached(w, r.URL.Path, err)
		return
	}
	f.proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), edgeHopKey{}, hop)))
}

// unreached answers a forward that reached no answer of the shared listener, for err, which is
// logged with path.
func (f *edgeForward) unreached(w http.ResponseWriter, path string, err error) {
	f.logger.Warn("edge: a forward to the shared listener got no answer",
		slog.String("path", path), slog.String("upstream", redact.URL(f.upstream.String())), slog.String("error", err.Error()))
	w.Header().Set("Retry-After", "1")
	writeJSONError(w, http.StatusServiceUnavailable, "the edge could not reach the listener it forwards to; try again shortly")
}

// upstreamAnswer is the shared listener's answer to the edge's check of a session: its status, the
// headers a refusal is written back with, and its body.
type upstreamAnswer struct {
	status int
	header http.Header
	body   []byte
}

// edgeCheckBodyLimit caps the body of an edge check's answer the edge reads, a small JSON object.
const edgeCheckBodyLimit = 64 << 10

// check forwards the edge's check of session, POST /v1/sessions/<session>/edge-check, as the token
// token's caller, and answers the shared listener's answer, or an error for a check that got none
// (a hop token that cannot be read, a transport error, a body past edgeCheckBodyLimit).
func (f *edgeForward) check(ctx context.Context, session, token string) (upstreamAnswer, error) {
	hop, err := f.hopToken.Read()
	if err != nil {
		return upstreamAnswer{}, err
	}
	target := f.upstream.JoinPath("v1", "sessions", session, "edge-check")
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), http.NoBody)
	if err != nil {
		return upstreamAnswer{}, err
	}
	edgeHopHeaders(request.Header, hop, token)
	response, err := f.client.Do(request)
	if err != nil {
		return upstreamAnswer{}, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, edgeCheckBodyLimit+1))
	if err != nil {
		return upstreamAnswer{}, err
	}
	if len(body) > edgeCheckBodyLimit {
		return upstreamAnswer{}, fmt.Errorf("the edge check's answer is past %d bytes", edgeCheckBodyLimit)
	}
	return upstreamAnswer{status: response.StatusCode, header: response.Header, body: body}, nil
}

// write answers the client with a, a refusal of the shared listener's: its status, its
// Content-Type and Retry-After, and its body as it is.
func (a upstreamAnswer) write(w http.ResponseWriter) {
	for _, name := range []string{"Content-Type", "Retry-After"} {
		if value := a.header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	w.WriteHeader(a.status)
	_, _ = w.Write(a.body)
}

// listenerSocket is the socket cfg serves on: the one ENVOY_LISTEN_FD names, adopted, or a new one
// bound at cfg's address.
func listenerSocket(cfg config.Service) (net.Listener, error) {
	if cfg.ListenSocket != nil {
		return listenfd.Adopt(*cfg.ListenSocket)
	}
	return net.Listen("tcp", cfg.ListenAddress())
}

// runEdge runs the edge from settings until SIGTERM or SIGINT: it serves the gate and its routes
// on cfg's address, logs the listening line every listener logs ("envoy-listener listening"),
// and at the signal closes every relay socket 1012, so its client opens it again on another
// replica at once, stops serving within stopHTTPGrace, and closes every session connection. A
// socket it cannot serve on, and a serve that fails, end the process.
func runEdge(cfg config.Service, settings edgeSettings, logger *logging.Logger) {
	tokens := agenttoken.New(agenttoken.Options{DispatchURL: settings.dispatchURL})
	forward := newEdgeForward(settings.upstream, settings.hopToken, logger)
	conns := newEdgeSessionConns(settings.natsURLs, settings.natsToken, cfg.MachineID, logger)
	sockets := newRelaySockets(tokens, forward, conns, logger)
	gate := newEdgeGate(tokens, logger)
	ln, err := listenerSocket(cfg)
	if err != nil {
		log.Fatal(err)
	}
	logger.Info("edge listener: admitting Dispatch agent tokens and forwarding each session route",
		slog.String("upstream", redact.URL(settings.upstream.String())),
		slog.String("dispatch", redact.URL(settings.dispatchURL)),
		slog.Int("nats_servers", len(settings.natsURLs)))
	server := newHTTPServer(gate.wrap(newEdgeMux(forward, http.HandlerFunc(sockets.serve), nil)), 10*time.Second)
	fatal := make(chan error, 1)
	go func() {
		if err := server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			fatal <- err
		}
	}()
	logger.Info("envoy-listener listening", slog.String("addr", ln.Addr().String()))
	stopping, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	select {
	case err := <-fatal:
		logger.Error("fatal error", slog.String("error", err.Error()))
		sockets.stop()
		os.Exit(1)
	case <-stopping.Done():
		logger.Info("received signal, shutting down", slog.String("signal", context.Cause(stopping).Error()))
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), stopHTTPGrace)
	defer cancel()
	sockets.stop()
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Warn("http shutdown error", slog.String("error", err.Error()))
	}
	logger.Info("envoy-listener shutdown complete")
}
