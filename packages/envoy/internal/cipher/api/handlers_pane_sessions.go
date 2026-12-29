package api

import (
	"bytes"
	"encoding/json"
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

// paneSessionBody is POST /v1/oauth/exchange/pane-sessions's exact shape, which its decode holds
// it to (UnmarshalJSON).
type paneSessionBody struct {
	// The session name the pane may trade under: the role's session. Required, and a name a trade
	// could carry (exchange.SessionRule).
	Session string `json:"session"`
	// The RFC 7638 SHA-256 thumbprint of the key the pane proves (the key agent-secrets made in
	// the pane's own key directory), 43 base64url characters: the exchange admits a trade under
	// the session only with a DPoP proof of that key. Required.
	Thumbprint string `json:"thumbprint"`
	// The registrar's own order of its writes for this session, which the Legion daemon sets to
	// the role's launch generation: 0 or more, 0 when absent. A write of a lower generation than
	// the live row's leaves that row as it stands.
	Generation int64 `json:"generation"`
}

// UnmarshalJSON reads a registration's body as readJSON reads every body, with no field the body
// does not declare, and refuses a body outside the route's shape: no session, or one no trade could
// carry; no thumbprint, or one that is not 43 base64url characters; or a negative generation. The
// refusal is a decode error, so readJSON answers it 400 INVALID_REQUEST, as it answers any
// malformed body. readJSON's own DisallowUnknownFields does not reach a method of this kind, which
// decodes the bytes it is handed itself, so the decoder here sets its own.
func (b *paneSessionBody) UnmarshalJSON(data []byte) error {
	type paneSessionBody struct {
		Session    *string `json:"session"`
		Thumbprint *string `json:"thumbprint"`
		Generation int64   `json:"generation"`
	}
	var sent paneSessionBody
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&sent); err != nil {
		return err
	}
	switch {
	case sent.Session == nil || !paneSessionNamed(*sent.Session):
		return errors.New("session is required, and " + exchange.SessionRule)
	case sent.Thumbprint == nil || !thumbprintShape.MatchString(*sent.Thumbprint):
		return errors.New("thumbprint is required, and is a key's RFC 7638 SHA-256 thumbprint: 43 base64url characters, unpadded")
	case sent.Generation < 0:
		return fmt.Errorf("generation is 0 or more, not %d", sent.Generation)
	}
	b.Session, b.Thumbprint, b.Generation = *sent.Session, *sent.Thumbprint, sent.Generation
	return nil
}

// paneSessionNamed reports whether name has the shape of a session name a trade could carry
// (exchange.SessionRule). A person's pod's name has that shape too: it is the registration, not
// the decode, that refuses it, with the other names that are another caller's own (400
// SESSION_INVALID).
func paneSessionNamed(name string) bool {
	return exchange.ValidSession(name) || exchange.ValidPersonPodSession(name)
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
	if s.refuseAccountAddress(w, r, noPower) {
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
// The refusals come in this order: the caller (paneMachine); the body (400 INVALID_REQUEST, for
// any body outside paneSessionBody's shape); the list (403 PANE_REGISTRAR_NOT_LISTED); the
// machine's entry (403 MACHINE_REFUSED); the session (400 SESSION_INVALID); and then the name's
// holder (409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR), read only for a session no check before
// refuses, in the store's write under the name's hold lock, which an actor binding's registration
// takes too. That 409 also refuses a name held with no expiry, as the configuration or an actor
// binding holds one, or a name a live actor binding holds whatever its hold's expiry, where this
// broker cannot tell the person it is held for: a replica that a rollout of the settings fixing
// the name has not reached fails closed. The list is BROKER_PANE_REGISTRARS
// (oauth.ExchangeConfig.PaneRegistrars), the registration's authority: a machine it does not list
// is refused, naming the machine, the one 403 a registrar retries, and with the setting unset
// every registration is. The machine's exchange entry must name a person and give no job list,
// since a pane's token acts for that person. The session must not be another caller's own: a
// Legion daemon's, a person's pod's, or one an exchange entry fixes (the machine's own, another
// machine's or the actor pilot's).
//
// A session name belongs, for good, to the person the machine that first registered it acted for
// (oauthstore.Store.RegisterPaneSession). Past the checks above, a machine whose exchange entry
// names that person registers it unless the name's live session binding refuses it, and a write
// by a machine acting for another person is 409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR, naming the
// name and not the person, logged at Warn naming the machine, the session, the machine that
// registered it first and the person it belongs to. So is a write of a name whose live session
// binding an identity acting for another person holds, a pod's among them, whatever its pane rows
// (oauth.Provider.RegisterPaneSession); the log line then names that identity as the holder, with
// binding true, and the 409 says that the name's session binding refuses the write and refuses
// nothing once it lapses, unless a live actor binding holds the name, not that the name belongs to
// another person. A name bound before names were bound to a person belongs to the person its
// machine's entry names now, and one whose machine no exchange entry lists now or whose machine's
// entry names none now is held by that machine alone, which the 409 names unless the name's live
// session binding refuses the write first. The answer is always the registration as stored after
// the write: a write of a lower generation than the machine's live row's leaves that row as it
// stands, is answered it and logged at Warn, though on a name that records no person it still
// records the machine's person; an applied write is logged at Info naming the machine, the
// session, the thumbprint and generation sent beside the ones stored, and the thumbprint it
// replaced when it took a key off a live row, since the registrar is the authority here and these
// lines are the one record of which pane may trade under which name.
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
		slog.Warn("broker: a pane's session registration was refused: the machine's person does not hold the session name",
			"machine", machine.Principal, "session", body.Session, "holder", held.Holder, "holder_person", held.Person, "binding", held.Bound)
		refusal := fmt.Sprintf("the session name %s belongs to another person, and only that person's machines register it", held.Session)
		switch {
		case held.Bound && held.Person == "":
			refusal = fmt.Sprintf("the session name %s is held with no expiry or for a live actor binding, and this broker cannot tell the person it is held for", held.Session)
		case held.Bound:
			refusal = fmt.Sprintf("the session name %s is held under its session binding by an identity that this broker resolves to another person than the one this machine's exchange entry names, and that binding refuses no registration once it lapses, unless a live actor binding holds the name", held.Session)
		case held.Person == "":
			refusal = fmt.Sprintf("the session name %s is bound to %s, which registered it first and which no exchange entry lists now or whose exchange entry names no person now, and no other machine registers it", held.Session, held.Holder)
		}
		writeError(w, http.StatusConflict, "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR", refusal)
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

// paneSessionReleaseBody is POST /v1/oauth/exchange/pane-sessions/release's exact shape, which its
// decode holds it to (UnmarshalJSON).
type paneSessionReleaseBody struct {
	// The session name whose registration by the caller's machine the call releases.
	Session string `json:"session"`
	// The generation of the incarnation that ends: 0 or more, 0 when absent. A registration of a
	// higher generation, which a later incarnation wrote, stays live.
	Generation int64 `json:"generation"`
}

// UnmarshalJSON reads a release's body as readJSON reads every body, with no field the body does
// not declare, and refuses a negative generation. The refusal is a decode error, so readJSON
// answers it 400 INVALID_REQUEST, as it answers any malformed body. The decoder sets its own
// DisallowUnknownFields, as paneSessionBody's does.
func (b *paneSessionReleaseBody) UnmarshalJSON(data []byte) error {
	type paneSessionReleaseBody struct {
		Session    string `json:"session"`
		Generation int64  `json:"generation"`
	}
	var sent paneSessionReleaseBody
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&sent); err != nil {
		return err
	}
	if sent.Generation < 0 {
		return fmt.Errorf("generation is 0 or more, not %d", sent.Generation)
	}
	b.Session, b.Generation = sent.Session, sent.Generation
	return nil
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
// Nothing is deleted, no expiry moves, the name stays bound to its person, and only the
// machine's next registration of the name makes the machine's registration live again.
//
// The caller is refused as at the registration (paneMachine). BROKER_PANE_REGISTRARS does not gate
// a release, as BROKER_POD_REGISTRARS gates no pod-session release, so a machine taken off the
// list still releases what it registered. A body outside paneSessionReleaseBody's shape is 400
// INVALID_REQUEST. Any string is a name: one no registration could have taken matches nothing and
// is released with nothing to release. It revokes no access token: one minted before the release
// commits lives to its own expiry. Each release is logged at Info naming the machine, the session,
// the generation and the count.
func (s *server) releasePaneSession(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.paneMachine(w, r)
	if !ok {
		return
	}
	var body paneSessionReleaseBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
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
