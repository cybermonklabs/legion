package api

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/oidc"
)

// subjectTokenTypeHeader names the RFC 8693 subject token type of the machine subject token a
// pane route's caller presents as its bearer, the subject_token_type its trades name.
const subjectTokenTypeHeader = "X-Subject-Token-Type"

// paneSessionBody is POST /v1/oauth/exchange/pane-sessions's exact shape.
type paneSessionBody struct {
	// The session name the pane may trade under: the role's session.
	Session string `json:"session"`
	// The RFC 7638 SHA-256 thumbprint of the key the pane proves (the key agent-secrets made in
	// the pane's own key directory): the exchange admits a trade under the session only with a
	// DPoP proof of that key. Required.
	Thumbprint string `json:"thumbprint"`
	// The registrar's own order of its writes for this session, which the Legion daemon sets to
	// the role's launch generation: a write of a lower generation than the live row's changes
	// nothing.
	Generation int64 `json:"generation"`
}

// paneSessionResponse is POST /v1/oauth/exchange/pane-sessions's answer: the registration as it
// stands after the write, so a registrar reads back what the broker honours and until when.
type paneSessionResponse struct {
	// The principal of the machine identity the caller's subject token proved, which is the
	// registrar and the registration's owner.
	Machine string `json:"machine"`
	// The session name the panes may trade under.
	Session string `json:"session"`
	// The thumbprint of the key the registration is bound to, as it now stands.
	Thumbprint string `json:"thumbprint"`
	// The generation of the write that last set the registration, as it now stands.
	Generation int64 `json:"generation"`
	// When the broker stops honouring the registration unless it is written again
	// (oauthstore.PodSessionRetention past its last write).
	ExpiresAt time.Time `json:"expires_at"`
}

// paneMachine authenticates a pane route's caller: a box's own daemon presenting the box's
// machine subject token, the token its own trades present, as its bearer, with that token's
// subject_token_type in X-Subject-Token-Type, and no DPoP proof. The request first spends its
// source address's bucket, the account class's (refuseAccountAddress), so a flood of forged tokens
// costs no verification. The token is verified exactly as the token exchange verifies a subject
// token, and decided as a trade naming no session (oauth.Provider.VerifyMachineToken); the
// decision's principal is the caller. An expired token is 401 MACHINE_TOKEN_EXPIRED, which the
// daemon retries with a fresh one; every other token that does not verify, a missing header or an
// unknown type included, is 401 MACHINE_TOKEN_INVALID; a token whose check reached no verdict,
// because its issuer's discovery document or key set could not be read, is 503
// ISSUER_UNAVAILABLE with Retry-After (refuseIssuerUnavailable); and a verified token the
// exchange's own decision refuses, an identity no entry lists among them, is 403 MACHINE_REFUSED,
// with the decision's words, which name the identity and never repeat the token.
func (s *server) paneMachine(w http.ResponseWriter, r *http.Request) (exchange.Claims, bool) {
	recorder := answer.FromContext(r.Context())
	recorder.NoteCaller(answer.CallerUnauthenticated, "")
	if s.refuseAccountAddress(w, r) {
		return exchange.Claims{}, false
	}
	claims, err := s.deps.OAuth.VerifyMachineToken(r.Context(), r.Header.Get(subjectTokenTypeHeader), bearer(r))
	switch {
	case errors.Is(err, oidc.ErrIssuerUnavailable):
		refuseIssuerUnavailable(w, "verify the machine subject token", err)
		return exchange.Claims{}, false
	case errors.Is(err, oauth.ErrMachineTokenExpired):
		writeError(w, http.StatusUnauthorized, "MACHINE_TOKEN_EXPIRED", "the machine subject token has expired")
		return exchange.Claims{}, false
	case errors.Is(err, oauth.ErrMachineRefused):
		writeError(w, http.StatusForbidden, "MACHINE_REFUSED", err.Error())
		return exchange.Claims{}, false
	case err != nil:
		writeError(w, http.StatusUnauthorized, "MACHINE_TOKEN_INVALID",
			"the machine subject token does not verify as the token exchange verifies the subject token of the type "+subjectTokenTypeHeader+" names")
		return exchange.Claims{}, false
	}
	recorder.NoteCaller(answer.CallerService, claims.Principal)
	return claims, true
}

// registerPaneSession is POST /v1/oauth/exchange/pane-sessions: a box's own daemon, presenting
// the box's machine subject token (paneMachine), records that the pane proving one key may trade
// under one session name. Under the tmux runtime a pane has no identity of its own and never holds
// the machine token; this row is what admits the pane's trade, which names the answer's machine as
// the subject of oauthwire.SubjectTokenTypePaneSession, the session and a DPoP proof of the key,
// as its role's own session, the shape a sandbox session's trade gets (oauth.Provider's
// paneDecision).
//
// The refusals come in this order: the caller (paneMachine); the body (400 INVALID_REQUEST); the
// list (403 PANE_REGISTRAR_NOT_LISTED); the thumbprint (400 THUMBPRINT_INVALID); the generation
// (400 GENERATION_INVALID); the machine's entry (403 MACHINE_REFUSED); the session (400
// SESSION_INVALID); and then the store's (409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR). The list
// is BROKER_PANE_REGISTRARS (oauth.ExchangeConfig.PaneRegistrars), the registration's authority: a
// machine it does not list is refused, naming the machine, the one 403 a registrar retries, and
// with the setting unset every registration is. The thumbprint is required and must be a key's
// RFC 7638 SHA-256 thumbprint, 43 base64url characters. The machine's exchange entry must name a
// person and give no job list, since a pane's token acts for that person. The session is held to
// the rule the pod-session registration holds it to, a name a trade could name and not a Legion
// daemon's or a person's pod's, and must not be the session the machine's entry fixes.
//
// A session name belongs, for good, to the machine that first registered it
// (oauthstore.Store.RegisterPaneSession), and another machine's write of it is 409
// SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR, naming the name and the machine that holds it, logged at
// Warn. The answer is always the registration as stored after the write: a write of a lower
// generation than the live row's changes nothing, is answered the row unchanged and logged at
// Warn; an applied write is logged at Info naming the machine, the session, the thumbprint and
// generation sent beside the ones stored, and the thumbprint it replaced when it took a key off a
// live row, since the registrar is the authority here and these lines are the one record of which
// pane may trade under which name.
func (s *server) registerPaneSession(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.paneMachine(w, r)
	if !ok {
		return
	}
	var body paneSessionBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
		return
	}
	if !s.deps.OAuth.PaneRegistrar(machine.Principal) {
		writeError(w, http.StatusForbidden, "PANE_REGISTRAR_NOT_LISTED",
			fmt.Sprintf("%s is not listed to register pane sessions (BROKER_PANE_REGISTRARS)", machine.Principal))
		return
	}
	if !thumbprintShape.MatchString(body.Thumbprint) {
		writeError(w, http.StatusBadRequest, "THUMBPRINT_INVALID",
			"the thumbprint is required and must be a key's RFC 7638 SHA-256 thumbprint: 43 base64url characters, unpadded")
		return
	}
	if body.Generation < 0 {
		writeError(w, http.StatusBadRequest, "GENERATION_INVALID",
			fmt.Sprintf("the generation must be 0 or more, not %d", body.Generation))
		return
	}
	stored, err := s.deps.OAuth.RegisterPaneSession(r.Context(), machine.Principal, body.Session, body.Thumbprint, body.Generation)
	var held *oauthstore.PaneSessionHeldError
	switch {
	case errors.Is(err, oauth.ErrPaneRegistrarNotListed):
		writeError(w, http.StatusForbidden, "PANE_REGISTRAR_NOT_LISTED", err.Error())
	case errors.Is(err, oauth.ErrMachineRefused):
		writeError(w, http.StatusForbidden, "MACHINE_REFUSED", err.Error())
	case errors.Is(err, exchange.ErrSessionInvalid):
		writeError(w, http.StatusBadRequest, "SESSION_INVALID", err.Error())
	case errors.As(err, &held):
		slog.Warn("broker: a pane's session registration was refused: another machine holds the session name",
			"machine", machine.Principal, "holder", held.Holder, "session", body.Session)
		writeError(w, http.StatusConflict, "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR",
			fmt.Sprintf("the session name %s is bound to another registrar, %s, which registered it first and holds it for good", held.Session, held.Holder))
	case err != nil:
		writeInternal(w, "register the pane's session name", err)
	default:
		attrs := []any{"machine", machine.Principal, "session", body.Session, "sent_thumbprint", body.Thumbprint, "sent_generation", body.Generation,
			"thumbprint", stored.JKT, "generation", stored.Generation}
		switch {
		case !stored.Applied:
			slog.Warn("broker: a pane's session registration was not written: the registration holds a later generation", attrs...)
		case stored.Replaced != "":
			slog.Info("broker: registered a pane to trade under a session name", append(attrs, "replaced_thumbprint", stored.Replaced)...)
		default:
			slog.Info("broker: registered a pane to trade under a session name", attrs...)
		}
		writeJSON(w, http.StatusOK, paneSessionResponse{Machine: machine.Principal, Session: body.Session, Thumbprint: stored.JKT, Generation: stored.Generation, ExpiresAt: stored.ExpiresAt})
	}
}

// paneSessionReleaseBody is POST /v1/oauth/exchange/pane-sessions/release's exact shape.
type paneSessionReleaseBody struct {
	// The session name whose registration by the caller's machine the call releases.
	Session string `json:"session"`
	// The generation of the incarnation that ends: a registration of a higher generation, which
	// a later incarnation wrote, stays live.
	Generation int64 `json:"generation"`
}

// paneSessionReleaseResponse is POST /v1/oauth/exchange/pane-sessions/release's answer.
type paneSessionReleaseResponse struct {
	// The session name the request named, as it named it.
	Session string `json:"session"`
	// 1 when the caller's machine holds a live registration of the name at a generation at most
	// the request's, released after the call by this call or an earlier one, and 0 otherwise.
	Released int `json:"released"`
}

// releasePaneSession is POST /v1/oauth/exchange/pane-sessions/release: a box's own daemon,
// presenting the box's machine subject token (paneMachine), releases the registration it wrote of
// one pane's session as the pane ends, so a trade under it, still holding the pane's key and the
// machine subject token, is admitted no more. The registration of the caller's machine of the name
// is marked released when its generation is at most the request's, and the answer is 200
// {"session", "released"}, released 1 for a registration released after the call, by this call
// or an earlier one, and 0 otherwise: a registration of a higher generation, which a later
// incarnation of the role wrote, stays live and counts 0, so an old incarnation's release never
// ends its successor's trades (oauthstore.Store.ReleasePaneSession). A repeat answers the same.
// Nothing is deleted, no expiry moves, the name stays bound to the machine, and only the
// machine's next registration of the name makes it live again.
//
// The caller is refused as at the registration (paneMachine). BROKER_PANE_REGISTRARS does not gate
// a release, as BROKER_POD_REGISTRARS gates no pod-session release, so a machine taken off the
// list still releases what it registered. The body is exactly {"session", "generation"}, 400
// INVALID_REQUEST otherwise, and a negative generation is 400 GENERATION_INVALID. Any string is a
// name: one no registration could have taken matches nothing and is released with nothing to
// release. It revokes no access token: one minted before the release commits lives to its own
// expiry. Each release is logged at Info naming the machine, the session, the generation and the
// count.
func (s *server) releasePaneSession(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.paneMachine(w, r)
	if !ok {
		return
	}
	var body paneSessionReleaseBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
		return
	}
	if body.Generation < 0 {
		writeError(w, http.StatusBadRequest, "GENERATION_INVALID",
			fmt.Sprintf("the generation must be 0 or more, not %d", body.Generation))
		return
	}
	released, err := s.deps.OAuth.ReleasePaneSession(r.Context(), machine.Principal, body.Session, body.Generation)
	if err != nil {
		writeInternal(w, "release the pane's session name", err)
		return
	}
	slog.Info("broker: released a pane's session registration",
		"machine", machine.Principal, "session", body.Session, "generation", body.Generation, "released", released)
	writeJSON(w, http.StatusOK, paneSessionReleaseResponse{Session: body.Session, Released: released})
}
