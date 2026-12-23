package api

import (
	"context"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

// Edge is the broker's edge as RegisterEdge mounts it: the listener BROKER_EDGE_LISTEN_ADDR binds,
// which a caller outside the deployment's private network reaches through a public load balancer,
// and which serves the device login and nothing else of the broker.
type Edge struct {
	// URL is BROKER_EDGE_URL, the broker's address as a caller of the edge reaches it: the
	// audience a login's request object made there names, and the URL every DPoP proof sent
	// there names with its path, in place of BROKER_PUBLIC_URL.
	URL string
	// VerificationURL is BROKER_EDGE_MACHINE_LOGIN_URL, the page a device authorization made at
	// the edge sends its person to.
	VerificationURL string
	// WorkspaceDomains are the domains the Google Workspace owns: BROKER_SIGNIN_DOMAIN and each
	// domain BROKER_SIGNIN_WORKSPACE_DOMAINS lists, each a lowercase domain name as its A-labels.
	// A device authorization naming an address on one of them, or on a subdomain of one, is
	// refused before it spends anything (refuseWorkspaceLogin), and so is a refresh, a device code
	// grant and a trade of a login whose person is on one (edgeTokenHooks).
	WorkspaceDomains []string
	// DeviceLimit bounds the device authorizations the edge takes from every caller together, in
	// one bucket beside each address's own; nil means DefaultEdgeDeviceLimit.
	DeviceLimit *ratelimit.Limit
	// DeviceLogin wraps the edge's device login, the machine-login service's LoginDevice at the
	// edge's address (machine.Service.AtEdge), and answers the one the edge opens logins with; nil
	// means that login as it is. cmd/cipherd leaves it nil. A test sets it to open a login the
	// edge's pre-check refused, to hold what deviceAuthorization does with such a login.
	DeviceLogin func(DeviceLoginFunc) DeviceLoginFunc
	// Now is the clock the edge's health cache reads (cachedPing); nil means time.Now.
	// cmd/cipherd leaves it nil. A test sets it to hold the cache's one-second window still.
	Now func() time.Time
	// PingTimeout bounds one ping of the edge's health cache (cachedPing); zero means healthPingTimeout.
	PingTimeout time.Duration
}

// edgeLoginKeyPrefix opens the key of every per-login bucket the edge spends, so a key the edge
// writes never names a bucket the broker's own address spends, as the separate buckets the edge's
// server holds already ensure; the prefix makes that true of the keys themselves.
const edgeLoginKeyPrefix = "edge:"

// edgeRoutes are the rows of routes() the edge mounts, by method and pattern, each with the gate
// it runs first: the device authorization and the token endpoint, gated on the caller's address,
// on a form body and on what each refuses at the edge, and the health check, which the load
// balancer's own probe calls with no address to read and spends nothing.
var edgeRoutes = map[string]func(Edge, http.ResponseWriter, *http.Request) bool{
	http.MethodPost + " " + deviceAuthorizationPath: edgeDeviceGate,
	http.MethodPost + " " + tokenPath:               edgeTokenGate,
	http.MethodGet + " /healthz":                    nil,
}

// RegisterEdge mounts the broker's edge on mux: of the broker's route table, POST
// /v1/oauth/device_authorization, POST /v1/oauth/token and GET /healthz, and no other, each
// served by the handler the broker's own address serves it with, on a server of the edge's own.
// That server's buckets are its own, so a flood at the edge spends nothing a caller of the
// broker's own address is held to; every bucket keys on the address edgeClientAddress reads, and
// every per-login key opens with edgeLoginKeyPrefix. deps is the broker's own (Register's), and
// under it the edge holds a login's request object and every DPoP proof to edge.URL, and answers
// edge.VerificationURL as a device authorization's verification_uri. Before either login route's
// handler runs, the edge refuses a request whose address it cannot read, a body that is not a
// form, a device authorization naming a person of the Workspace and a grant the outside agent
// does not trade (edgeDeviceGate, edgeTokenGate). Once the library has read whose login a token
// request is, the edge refuses a login of a person of the Workspace, wherever it was opened, and
// the trade of any token but a device login's own (edgeTokenHooks).
//
// It panics on a deps the edge cannot serve, as Register does: no OAuth provider or one serving no
// device grant, either of whose routes the edge would then answer with nothing, and a
// machine-login service, request machine or launcher credentials' chain that does not take
// edge.URL as the address of a record it reads back, so a login the edge opened could never be
// listed, looked up, decided or used (record.VerifyStoredRequestObject).
func RegisterEdge(mux *http.ServeMux, deps Deps, edge Edge) {
	switch {
	case deps.OAuth == nil || !deps.OAuth.DeviceGrant():
		panic("api: the edge serves the device grant, so it needs an OAuth provider with a verification URL")
	case deps.MachineLogin == nil || deps.DeviceLogin == nil || deps.TokenHooks.Before == nil || deps.TokenHooks.After == nil:
		panic("api: Deps.OAuth needs MachineLogin, DeviceLogin and both TokenHooks")
	case deps.MachineLogin.EdgeAudience != edge.URL || deps.Machine == nil || deps.Machine.EdgeAudience != edge.URL ||
		deps.Enroll == nil || deps.Enroll.Chain == nil || deps.Enroll.Chain.EdgeAudience != edge.URL:
		panic("api: the machine-login service, the request machine and the launcher credentials' chain must each take the edge's URL as their EdgeAudience")
	}
	login := deps.MachineLogin.AtEdge()
	edgeDeps := deps
	edgeDeps.PublicURL = edge.URL
	edgeDeps.MachineLogin = login
	edgeDeps.DeviceLogin = login.LoginDevice
	if edge.DeviceLogin != nil {
		edgeDeps.DeviceLogin = edge.DeviceLogin(login.LoginDevice)
	}
	edgeDeps.TokenHooks = edgeTokenHooks(deps.TokenHooks, edge.WorkspaceDomains)
	// The edge's GET /healthz is public, so it answers from the database ping through a
	// one-second cache (cachedPing): a caller on the internet costs the database at most one
	// ping a second per pod however often it asks, and a failing database writes one line a ping,
	// which is why the edge's server sets pingLogsItself.
	now := time.Now
	if edge.Now != nil {
		now = edge.Now
	}
	edgeDeps.DatabasePing = (&cachedPing{
		ping:    deps.pingDatabase,
		now:     now,
		port:    answer.PortEdge,
		timeout: edge.PingTimeout,
		timers:  deps.timers(),
	}).result
	limits := DefaultLauncherLimits
	if deps.LauncherLimits != nil {
		limits = *deps.LauncherLimits
	}
	token := DefaultTokenLimit
	if deps.TokenLimit != nil {
		token = *deps.TokenLimit
	}
	// The gates have refused every request edgeClientAddress reads no address from before a
	// bucket is reached, so the answer dropped here is never false.
	address := func(r *http.Request) string { address, _ := edgeClientAddress(r); return address }
	launchers := newLauncherLimiter(limits, address)
	device := DefaultEdgeDeviceLimit
	if edge.DeviceLimit != nil {
		device = *edge.DeviceLimit
	}
	launchers.overall = ratelimit.NewKeyed(device)
	s := &server{
		deps:              edgeDeps,
		launcherLimiter:   launchers,
		tokenLimiter:      ratelimit.NewKeyed(token),
		address:           address,
		loginKeyPrefix:    edgeLoginKeyPrefix,
		loginKeyByAddress: true,
		verificationURI:   edge.VerificationURL,
		pingLogsItself:    true,
		clock:             deps.timers(),
	}
	for _, route := range routes() {
		pattern := route.Method + " " + route.Pattern
		gate, mounted := edgeRoutes[pattern]
		if !mounted {
			continue
		}
		next := s.handle(route)
		if gate == nil {
			mux.HandleFunc(pattern, next)
			continue
		}
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if gate(edge, w, r) {
				next(w, r)
				return
			}
			// A gate refuses before any bucket is spent, so at whatever rate a caller on the
			// internet chooses: its refusal is counted with port="edge" and writes no refusal
			// line (the edge's access log, outside this mux, still writes its request's line, and
			// edgeTokenGate a refused delegation's own line).
			answer.FromContext(r.Context()).NoteQuiet()
		})
	}
}

// edgeDeviceGate is what the edge checks of a device authorization before its handler runs, and
// reports whether the handler may: the caller's address and the body's form (edgeFormGate), and
// then that the person the request object's login_hint names is no person of the Workspace
// (refuseWorkspaceLogin). Each refusal comes before any bucket is spent or any row is written.
// It also requires exactly one device scope, machine or dispatch (edgeDeviceScope).
func edgeDeviceGate(edge Edge, w http.ResponseWriter, r *http.Request) bool {
	return edgeFormGate(w, r) && edgeDeviceScope(w, r.PostForm) &&
		!refuseWorkspaceLogin(w, r.PostForm.Get("request"), edge.WorkspaceDomains)
}

// edgeDeviceScope reports whether form names one device scope, machine or dispatch, by the one
// rule the broker's device route reads it with (machine.DeviceScope), and answers its refusal,
// 400 invalid_scope SCOPE_INVALID in that route's words, when it does not.
func edgeDeviceScope(w http.ResponseWriter, form url.Values) bool {
	if _, err := machine.DeviceScope(form); err != nil {
		var refusal *oauth.Refusal
		if errors.As(err, &refusal) {
			oauth.WriteRefusal(w, refusal)
			return false
		}
		writeInternal(w, "read a device login's scope", err)
		return false
	}
	return true
}

// edgeTokenGate is what the edge checks of a token request before its handler runs, and reports
// whether the handler may: the caller's address and the body's form (edgeFormGate), and then
// that the request is one of the grants an agent outside the deployment trades (edgeGrant). A
// grant it does not take is 400 unsupported_grant_type, naming EDGE_GRANT_REFUSED, before any
// bucket is spent: the pod's, the workflow run's and the Google trades are the deployment's
// own, and their callers reach the broker on its own address.
//
// Like every gate refusal, these write no refusal line (RegisterEdge's NoteQuiet), but one: a
// refused grant whose parsed form carries delegation fields (delegationFields) writes the
// registered-session delegation's refusal line, with no verified actor and the subject the
// provider's line would name (oauth.DelegationLogSubject), since every refused delegation names
// its code, actor and subject. A form the gate could not parse identifies no grant and writes
// nothing.
func edgeTokenGate(_ Edge, w http.ResponseWriter, r *http.Request) bool {
	if !edgeFormGate(w, r) {
		return false
	}
	if !edgeGrant(r.PostForm) {
		if delegationFields(r.PostForm) {
			slog.Warn("broker: registered-session delegation refused at the edge",
				"code", "EDGE_GRANT_REFUSED", "actor", "unverified", "subject", oauth.DelegationLogSubject(r.PostForm))
		}
		oauth.WriteRefusal(w, &oauth.Refusal{Status: http.StatusBadRequest, OAuthError: "unsupported_grant_type", Code: "EDGE_GRANT_REFUSED",
			Message: "the broker's edge takes the device code, a refresh token and the trade of one of its own access tokens with no actor token, and no other grant"})
		return false
	}
	return true
}

// edgeFormGate refuses, 400 invalid_request REQUEST_INVALID, a login request the edge cannot
// judge: one whose X-Forwarded-For is not one line naming a client address (edgeClientAddress),
// one whose body is not application/x-www-form-urlencoded, and one whose form does not parse
// within maxOAuthFormBytes (readOAuthForm). It reports whether the request passed, its form parsed.
//
// The body's type is held because the provider's library reads a multipart body as a form too,
// after the broker's own parse has read nothing of it, so a gate that judged the form the broker
// parsed would judge an empty one while the provider served what the multipart body named.
func edgeFormGate(w http.ResponseWriter, r *http.Request) bool {
	if _, ok := edgeClientAddress(r); !ok {
		oauth.WriteRefusal(w, &oauth.Refusal{Status: http.StatusBadRequest, Code: "REQUEST_INVALID",
			Message: "the broker's edge reads its caller's address from the second-to-last entry of one X-Forwarded-For line, the entry its load balancer appends, and this request carries no such line"})
		return false
	}
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/x-www-form-urlencoded" {
		oauth.WriteRefusal(w, &oauth.Refusal{Status: http.StatusBadRequest, Code: "REQUEST_INVALID",
			Message: "the broker's edge takes a body of type application/x-www-form-urlencoded and no other"})
		return false
	}
	return readOAuthForm(w, r)
}

// edgeGrant reports whether form, a token request's, is one of the grants an agent outside the
// deployment trades at the edge: one grant_type, which is the device code, a refresh token, or
// the RFC 8693 trade of one of the broker's own access tokens (subject_token_type
// urn:ietf:params:oauth:token-type:access_token, given once). No grant may carry delegation
// fields (delegationFields), so the provider never sees them from the edge. Every other grant,
// every other subject token type and a parameter given twice are refused.
func edgeGrant(form url.Values) bool {
	if delegationFields(form) {
		return false
	}
	grants := form["grant_type"]
	if len(grants) != 1 {
		return false
	}
	switch oauth2.GrantType(grants[0]) {
	case oauth2.GrantTypeDeviceCode, oauth2.GrantTypeRefreshToken:
		return true
	case oauth2.GrantTypeTokenExchange:
		types := form[oauth.FormSubjectTokenType]
		return len(types) == 1 && types[0] == oauthwire.SubjectTokenTypeAccessToken
	}
	return false
}

// delegationFields reports whether form, a token request's, carries a field of registered-session
// delegation: an actor token, an actor token type, or the registered-session subject token type.
func delegationFields(form url.Values) bool {
	_, actor := form["actor_token"]
	_, actorType := form["actor_token_type"]
	return actor || actorType || slices.Contains(form[oauth.FormSubjectTokenType], oauthwire.SubjectTokenTypeRegisteredSession)
}

// refuseWorkspaceLogin writes 400 invalid_request EDGE_WORKSPACE_LOGIN and reports true when the
// request object's login_hint names no person outside the Workspace (outsidePerson). It reads the
// hint with the compact parse alone (record.ClaimedLoginHint), without verifying the signature
// and without spending replay or any bucket, so the hint authenticates nobody and can only refuse.
// A request it does not refuse passes to the handler with nothing the gate read, and the handler
// spends its buckets and verifies the request object in full before it opens a login. An object
// this gate cannot read, or one with no login_hint, is the handler's to refuse.
func refuseWorkspaceLogin(w http.ResponseWriter, compact string, domains []string) bool {
	login := record.CanonicalLogin(record.ClaimedLoginHint(compact))
	if login == "" || outsidePerson(login, domains) {
		return false
	}
	oauth.WriteRefusal(w, &oauth.Refusal{Status: http.StatusBadRequest, Code: "EDGE_WORKSPACE_LOGIN",
		Message: "the broker's edge opens a machine login only for a person outside the Workspace; a person of the Workspace logs a machine in on the broker's own address"})
	return true
}

// outsidePerson reports whether login, a canonical login (record.CanonicalLogin), is a person
// outside the Workspace: an address whose domain is not one of domains nor a subdomain of one,
// by the one rule of the Workspace's domains (oidc.OnWorkspaceDomain). A login that is no address
// at all names no person outside it.
func outsidePerson(login string, domains []string) bool {
	at := strings.LastIndexByte(login, '@')
	return at >= 0 && !oidc.OnWorkspaceDomain(login[at+1:], domains)
}

// edgeTokenHooks are hooks as the edge runs them. A refresh or a device code grant of a login
// whose operator, the person who approved it, is no person outside the Workspace (outsidePerson)
// is refused 400 invalid_grant EDGE_WORKSPACE_LOGIN before hooks.Before runs, so it moves no
// credential's expiry and issues nothing: a person of the Workspace opens and uses machine logins
// on the broker's own address alone, wherever the login was opened. An operator claim that is no
// string names no person, and is refused so too. A trade of one of the broker's own access tokens
// (hooks.Trade) is refused 400 invalid_request: EDGE_WORKSPACE_LOGIN for a device
// login's token whose person is no person outside the Workspace, and EDGE_GRANT_REFUSED for a
// token the device login's client was not issued. The library already refuses the exchange's
// client a trade of a token its own trades minted (a Google machine's, a person sign-in's, a
// session's); the client check holds the edge to the device login's tokens without resting on
// that rule. Every other request runs hooks as the broker's own address runs them, a login
// whose other claims do not read among them: hooks.Before answers it (machine.loginOf), so a
// malformed credential_id ends the login invalid_grant here as there.
func edgeTokenHooks(hooks oauth.TokenHooks, domains []string) oauth.TokenHooks {
	before := hooks.Before
	hooks.Before = func(ctx context.Context, grant oauth2.GrantType, extra map[string]any) error {
		// The login's operator (oauthwire.Claims.Operator), read through the one reader. A claim
		// that does not read is named in a *oauthwire.ClaimsError, and every claim that does is
		// read: an operator that does not read is none, which the check below refuses, and any
		// other is before's to answer. An error of another kind is answered as it is.
		login, err := oauthwire.ReadClaims(extra)
		var malformed *oauthwire.ClaimsError
		if err != nil && !errors.As(err, &malformed) {
			return err
		}
		if !outsidePerson(login.Operator, domains) {
			return &oauth.Refusal{Status: http.StatusBadRequest, OAuthError: "invalid_grant", Code: "EDGE_WORKSPACE_LOGIN",
				Message: "the broker's edge serves the machine login of a person outside the Workspace only; a person of the Workspace uses a machine login on the broker's own address"}
		}
		return before(ctx, grant, extra)
	}
	hooks.Trade = func(_ context.Context, subjectToken map[string]any) error {
		if client, _ := subjectToken["client_id"].(string); client != oauthwire.ClientID {
			return &oauth.Refusal{Status: http.StatusBadRequest, Code: "EDGE_GRANT_REFUSED",
				Message: "the broker's edge trades the access token of a device login only, and this token was minted by another trade"}
		}
		if person, _ := subjectToken["sub"].(string); !outsidePerson(person, domains) {
			return &oauth.Refusal{Status: http.StatusBadRequest, Code: "EDGE_WORKSPACE_LOGIN",
				Message: "the broker's edge trades the token of a person outside the Workspace only; a person of the Workspace trades on the broker's own address"}
		}
		return nil
	}
	return hooks
}
