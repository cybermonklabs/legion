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

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/machine"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
)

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

const edgeLoginKeyPrefix = "edge:"

var edgeRoutes = map[string]func(Edge, http.ResponseWriter, *http.Request) bool{
	http.MethodPost + " " + deviceAuthorizationPath: edgeDeviceGate,
	http.MethodPost + " " + tokenPath:               edgeTokenGate,
	http.MethodGet + " /healthz":                    nil,
}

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
	address := func(r *http.Request) string { address, _ := edgeClientAddress(r); return address }
	launchers := newLauncherLimiter(limits, address, deps.timers().Now)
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
			answer.FromContext(r.Context()).NoteQuiet()
		})
	}
}

func edgeDeviceGate(edge Edge, w http.ResponseWriter, r *http.Request) bool {
	return edgeFormGate(w, r) && edgeDeviceScope(w, r.PostForm) &&
		!refuseWorkspaceLogin(w, r.PostForm.Get("request"), edge.WorkspaceDomains)
}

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
