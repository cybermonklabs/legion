package main

// edge_hop.go is a shared listener's admission of a Dispatch agent token that an edge listener
// forwards (dispatch://INFRA-8301): the edge admits the caller's agent token and forwards each of
// the listener's /v1 session routes here, proving the hop with its own projected platform token as
// the bearer and carrying the caller's token in the Envoy-Agent-Token header
// (listenerwire.AgentTokenHeader). This listener verifies the hop with a verifier of its own,
// ENVOY_EDGE_HOP_OIDC_ISSUER and ENVOY_EDGE_HOP_OIDC_AUDIENCE, apart from its ENVOY_OIDC_* pair,
// so configuring the hop closes no listener to its other callers (listenerAPIAuth.requiresBearer
// reads no hop); holds its subject to ENVOY_EDGE_ACCOUNTS, the edge's own accounts; asks the
// Dispatch at ENVOY_AGENT_TOKEN_DISPATCH_URL about the agent token itself (agenttoken.Admit), so
// it takes no word of the edge's about the token; and holds the request to the projects that
// answer names (withAgentHold, edge_bound.go).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerwire"
)

// The settings of the edge hop: all four or none (resolveEdgeHopSettings).
const (
	edgeHopIssuerEnv         = "ENVOY_EDGE_HOP_OIDC_ISSUER"
	edgeHopAudienceEnv       = "ENVOY_EDGE_HOP_OIDC_AUDIENCE"
	edgeAccountsEnv          = "ENVOY_EDGE_ACCOUNTS"
	agentTokenDispatchURLEnv = "ENVOY_AGENT_TOKEN_DISPATCH_URL"
)

// credentialAgentToken is the credential label of envoy_listener_requests_total for a request the
// edge forwarded and this listener admitted on its caller's agent token.
const credentialAgentToken = "agent_token"

// edgeHopSettings are the edge hop's settings as resolveEdgeHopSettings read them: the zero value
// is a listener that admits no edge-forwarded request.
type edgeHopSettings struct {
	issuer, audience string
	accounts         []string
	dispatchURL      string
}

// resolveEdgeHopSettings reads the edge hop's four settings, set all four or none: the issuer and
// the audience of the edge's projected platform token, the edge's accounts that token may name
// (ENVOY_EDGE_ACCOUNTS, each system:serviceaccount:<namespace>:<name>, separated by commas or
// white space as splitAccountList reads them), and the Dispatch base URL agent tokens are asked
// about, an http(s) origin as the edge's own is (edgeOrigin). Any of them set without the others
// is a refusal naming the first one missing, and an account of another shape, or a Dispatch URL
// that is no origin, is a refusal naming the setting: a hop held to no account, or to one no token
// carries, would admit every pod of the cluster or nobody, and a Dispatch URL no request can reach
// would answer every forwarded request 503.
func resolveEdgeHopSettings(getenv func(string) string) (edgeHopSettings, error) {
	values := map[string]string{}
	set := false
	for _, name := range []string{edgeHopIssuerEnv, edgeHopAudienceEnv, edgeAccountsEnv, agentTokenDispatchURLEnv} {
		values[name] = strings.TrimSpace(getenv(name))
		set = set || values[name] != ""
	}
	if !set {
		return edgeHopSettings{}, nil
	}
	for _, name := range []string{edgeHopIssuerEnv, edgeHopAudienceEnv, edgeAccountsEnv, agentTokenDispatchURLEnv} {
		if values[name] == "" {
			return edgeHopSettings{}, fmt.Errorf("%s is required beside the other settings of the edge hop (%s, %s, %s, %s): they are set all four or none", name, edgeHopIssuerEnv, edgeHopAudienceEnv, edgeAccountsEnv, agentTokenDispatchURLEnv)
		}
	}
	if err := oidc.IssuerRefusal(edgeHopIssuerEnv, values[edgeHopIssuerEnv]); err != nil {
		return edgeHopSettings{}, err
	}
	accounts, err := splitAccountList(edgeAccountsEnv, values[edgeAccountsEnv])
	if err != nil {
		return edgeHopSettings{}, err
	}
	if err := checkServiceAccountSubjects(edgeAccountsEnv, accounts); err != nil {
		return edgeHopSettings{}, err
	}
	if _, err := edgeOrigin(agentTokenDispatchURLEnv, values[agentTokenDispatchURLEnv]); err != nil {
		return edgeHopSettings{}, err
	}
	return edgeHopSettings{issuer: values[edgeHopIssuerEnv], audience: values[edgeHopAudienceEnv], accounts: accounts, dispatchURL: values[agentTokenDispatchURLEnv]}, nil
}

// edgeHop is what a shared listener admits an edge-forwarded request with: the hop's own verifier
// of the edge's platform token, the edge's accounts, and the admission of the agent token the
// request carries. It is nil on a listener whose edge hop settings are unset.
type edgeHop struct {
	// verifier is the ENVOY_EDGE_HOP_OIDC_ISSUER/ENVOY_EDGE_HOP_OIDC_AUDIENCE pair's, never the
	// listener's own ENVOY_OIDC_* verifier. It reads its issuer when first needed, so until it
	// has, a forwarded request is answered 503.
	verifier *oidc.LazyVerifier
	// audience is ENVOY_EDGE_HOP_OIDC_AUDIENCE, which a bearer must name before the hop's
	// verifier is asked about it with no agent token beside it (edgeAccountOnly).
	audience string
	// accounts is ENVOY_EDGE_ACCOUNTS, the subjects the hop's token may name.
	accounts []string
	// tokens asks ENVOY_AGENT_TOKEN_DISPATCH_URL's Dispatch about each agent token.
	tokens *agenttoken.Admission
	// issuer is ENVOY_EDGE_HOP_OIDC_ISSUER, for the boot line alone.
	issuer string
}

// newEdgeHop is the hop the settings read (resolveEdgeHopSettings) describe, nil for none. Its
// verifier reads its issuer's discovery document in the background from now on, as the
// listener's own verifiers do (oidc.LazyVerifier.Run), so a listener started while that issuer
// cannot be read serves every other caller and answers a forwarded request 503 until it is read.
func newEdgeHop(settings edgeHopSettings) *edgeHop {
	if settings.issuer == "" {
		return nil
	}
	verifier := oidc.NewLazyVerifier(settings.issuer, settings.audience, listenerDiscoveryOptions...)
	go verifier.Run(context.Background())
	return &edgeHop{
		verifier: verifier,
		audience: settings.audience,
		accounts: settings.accounts,
		tokens:   agenttoken.New(agenttoken.Options{DispatchURL: settings.dispatchURL}),
		issuer:   settings.issuer,
	}
}

// describe names the hop for the boot line, "" for none.
func (h *edgeHop) describe() string {
	if h == nil {
		return ""
	}
	return "agent tokens the edge forwards, proven by " + redact.URL(h.issuer) + " for " + strings.Join(h.accounts, ", ")
}

// admitsHop judges raw as the edge's projected platform token of an account ENVOY_EDGE_ACCOUNTS
// lists (admitsProjectedToken, which every hop's non-empty list holds to its subjects) and
// answers its subject.
func (a listenerAPIAuth) admitsHop(r *http.Request, raw string) (string, error) {
	return a.admitsProjectedToken(r, raw, a.edgeHop.verifier, a.edgeHop.accounts, "listener: edge hop token rejected")
}

// admitForwarded is apiAuth's branch for a request that carries an agent token
// (listenerwire.AgentTokenHeader), taken before every other: it is admitted only on a listener
// with an edge hop, only when its bearer is a platform token the hop's verifier verifies of an
// account ENVOY_EDGE_ACCOUNTS lists (admitsHop), and only for an agent token Dispatch accepts at
// that moment (agenttoken.Admit, asked at every request), and the admitted request is held to the
// projects of that answer (withAgentHold). Every other such request is the 401 and the body every
// unknown credential gets, so the answer tells the caller nothing of which part failed and names
// no session or project: an agent token with no bearer, beside the shared token, beside a broker
// token, beside a token of another issuer or of an unlisted account, or one Dispatch refused. A
// hop whose issuer could not be read is the 503 refuseIdentityToken answers, and an agent token
// Dispatch gave no answer about the 503 with Retry-After it named, or 1, and the code
// listenerwire.CodeAgentTokenUnanswered: neither is the token's own failure.
func (a listenerAPIAuth) admitForwarded(w http.ResponseWriter, r *http.Request, raw string, admit func(http.ResponseWriter, *http.Request, string)) {
	if a.edgeHop == nil {
		a.logger.Warn("listener: agent token refused: this listener admits no request an edge forwards",
			slog.String("path", r.URL.Path))
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
	if !ok || !oidc.LooksLikeJWT(bearer) {
		a.logger.Warn("listener: agent token refused: the request carries no edge hop token",
			slog.String("path", r.URL.Path))
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if _, err := a.admitsHop(r, bearer); err != nil {
		refuseIdentityToken(w, err)
		return
	}
	caller, err := a.edgeHop.tokens.Admit(r.Context(), raw)
	if err != nil {
		var unavailable *agenttoken.UnavailableError
		if errors.As(err, &unavailable) {
			a.logger.Warn("listener: Dispatch gave no answer about an edge-forwarded agent token",
				slog.String("path", r.URL.Path), slog.String("error", err.Error()))
			writeAgentTokenUnanswered(w, unavailable)
			return
		}
		a.logger.Warn("listener: edge-forwarded agent token refused",
			slog.String("path", r.URL.Path), slog.String("reason", err.Error()))
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	admit(w, r.WithContext(withAgentHold(r.Context(), caller, a.privateProjects, a.logger)), credentialAgentToken)
}

// writeAgentTokenUnanswered is the answer to a request whose agent token Dispatch gave no answer
// about, at the edge's gate and on the shared listener alike: 503 with the Retry-After Dispatch
// named, or 1 (ratelimit.RetryAfterSeconds), and the code listenerwire.CodeAgentTokenUnanswered,
// since it is not the token's own failure.
func writeAgentTokenUnanswered(w http.ResponseWriter, unavailable *agenttoken.UnavailableError) {
	w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(unavailable.RetryAfter)))
	writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{
		Error: "Dispatch gave no answer about the agent token; try again shortly", Code: listenerwire.CodeAgentTokenUnanswered})
}

// edgeAccountOnly reports whether r, which carries no agent token, presents the edge's own
// platform token as its bearer: an edge account only forwards, so apiAuth answers it 403 rather
// than serve the edge as a caller of its own. Only a bearer that is of the hop's issuer, names the
// hop's audience and names as its subject an account ENVOY_EDGE_ACCOUNTS lists, each read without
// verifying anything, is asked of the hop's verifier. So a token of the listener's own
// ENVOY_OIDC_* pair, which may share the hop's issuer and its audience too, is judged by its own
// branch alone, verified once and with no edge hop token rejected line, unless it names an edge
// account, which is the edge's own token. A token the hop's verifier refuses, or could not judge,
// is left to the other branches too.
func (a listenerAPIAuth) edgeAccountOnly(r *http.Request) bool {
	hop := a.edgeHop
	if hop == nil {
		return false
	}
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
	if !ok || !oidc.LooksLikeJWT(raw) || !hop.verifier.Issues(raw) || !oidc.NamesAudience(raw, hop.audience) || !oidc.NamesSubject(raw, hop.accounts) {
		return false
	}
	_, err := a.admitsHop(r, raw)
	return err == nil
}
