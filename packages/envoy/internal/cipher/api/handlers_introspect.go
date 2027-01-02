package api

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// introspectionResponse is POST /v1/oauth/introspect's answer: oauthwire.Introspection itself,
// named here because the broker's generated HTTP reference documents a route's answer from a type
// this package declares. The route adds no field of its own.
type introspectionResponse = oauthwire.Introspection

// introspect is POST /v1/oauth/introspect: the RFC 7662 request, a form whose token parameter
// names the access token to read back, answered with what the broker knows about it — whether it
// is live and, when it is, the session, the person and the projects it carries, the Google
// account the credential behind a person's token records, the scope it was granted, when it
// expires, the key it is bound to, and how long the answer holds (valid_for, at most
// oauthwire.MaxValidFor), which the provider counts after the token's checks and the hold's.
//
// A token the broker does not know, one it has revoked and one that has expired are all answered
// with active false (RFC 7662 Section 2.2), so the answer discloses nothing to a caller holding a
// string at random; the broker's own failure to read its storage is a refusal, 503, since
// answering that as "not live" would deny a sound token and hide the outage. A row whose stored
// claim this broker could not have written is 500 STORED_CLAIM_MALFORMED, naming the
// session and launcher credential whose token it is, so an operator looks at that row and not at
// the database. A live token whose person Dispatch holds is answered active and held; one whose
// person's hold the gate cannot tell is 503 HOLD_UNCHECKABLE, naming the person and why in fixed
// words, with the gate's own error in the log alone. A caller's own token whose issuer's
// discovery document or key set could not be read is answered before this runs, by
// authenticate: 503 ISSUER_UNAVAILABLE with Retry-After, the key set's spacing of its reads
// (refuseIssuerUnavailable), since the check reached no verdict on that token. Dispatch answers
// each of these 503s as BROKER_UNAVAILABLE, and the Envoy listener answers it with a 503.
//
// A token whose entry BROKER_EXCHANGE_INTROSPECTORS binds is answered live only to the accounts
// its entry names: to reader, the listed account the caller's token proved, when it is not one of
// them, it is active false, as a token the broker does not know is, before the hold is read
// (oauth.Provider.IntrospectAs, which logs that answer naming both). So is a token whose binding
// claim does not read, rather than 500 STORED_CLAIM_MALFORMED, whose message would name its row to
// a caller it may not be bound to.
//
// A request whose envoy_path is "stored" is also answered the mail path of the token's session as it
// is stored now, and why the hub gives the session's program no mail with this token
// (oauth.Provider.IntrospectStoredPathAs). A path that cannot be read is answered as unknown and
// refuses nothing. Without the field, and with any other value, no path is read and the answer names
// none.
//
// envoy_serves with the value "legacy" beside it is a listener's word that it is about to serve the
// session on that path (oauth.Provider.IntrospectServedPathAs). It is 400 INVALID_REQUEST with another
// value or without the question for the stored path, and 403 ACCOUNT_LACKS_POWER from a caller that
// serves no session.
//
// authenticate spends the source address's DefaultIntrospectionLimit bucket once before
// verifying the caller's token. The handler spends nothing more, and an introspection flood
// spends none of the account bucket that protects approval and sign-in traffic. The listed caller
// its own token named is logged only beside a bound token it may not read: reading a token back
// acts on nobody's behalf.
func (s *server) introspect(w http.ResponseWriter, r *http.Request, listed Account, reader identity.Account) {
	// arch: receives id=listener-broker-auth at="Secrets broker"
	// arch: receives id=dispatch-broker-auth at="Secrets broker"
	token, ok := tokenOfForm(w, r)
	if !ok {
		return
	}
	if s.deps.APIAccounts[reader].Name == "listener" && r.PostForm.Get(oauthwire.FormMailProjects) == oauthwire.FormMailProjectsCurrent {
		r = r.WithContext(oauth.WithMailProjects(r.Context()))
	}
	read := s.deps.OAuth.IntrospectAs
	asksForThePath := r.PostForm.Get(oauthwire.FormPath) == oauthwire.FormPathStored
	switch {
	case r.PostForm.Has(oauthwire.FormServes):
		if refuseWithoutPower(w, listed, servesSessions, "POST "+introspectionPath+" with "+oauthwire.FormServes) {
			return
		}
		if !asksForThePath || r.PostForm.Get(oauthwire.FormServes) != oauthwire.FormServesLegacy {
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", fmt.Sprintf("%s takes the one value %s, beside %s=%s",
				oauthwire.FormServes, oauthwire.FormServesLegacy, oauthwire.FormPath, oauthwire.FormPathStored))
			return
		}
		read = s.deps.OAuth.IntrospectServedPathAs
	case asksForThePath:
		read = s.deps.OAuth.IntrospectStoredPathAs
	}
	var answer introspectionResponse
	answer, err := read(r.Context(), token, reader)
	if err != nil {
		refuseIntrospection(w, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// tokenOfForm parses r's form and answers the access token that it asks about, or writes the refusal.
func tokenOfForm(w http.ResponseWriter, r *http.Request) (token string, ok bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxOAuthFormBytes)
	if err := r.ParseForm(); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", fmt.Sprintf("the form must parse and be at most %d bytes", maxOAuthFormBytes))
		return "", false
	}
	token = r.PostForm.Get("token")
	if token == "" {
		writeError(w, http.StatusBadRequest, "TOKEN_REQUIRED", "token is required")
		return "", false
	}
	return token, true
}

// refuseIntrospection writes the refusal of a token that could not be read back: 500
// STORED_CLAIM_MALFORMED, 503 HOLD_UNCHECKABLE or 503 DATABASE_UNAVAILABLE.
func refuseIntrospection(w http.ResponseWriter, err error) {
	var uncheckable *oauth.HoldUncheckableError
	switch {
	case errors.Is(err, oauth.ErrStoredClaimMalformed):
		slog.Error("broker: introspect token failed: a stored claim is malformed", "error", err)
		writeError(w, http.StatusInternalServerError, "STORED_CLAIM_MALFORMED", err.Error())
	case errors.As(err, &uncheckable):
		slog.Error("broker: introspect token failed: whether Dispatch holds its person cannot be read", "person", uncheckable.Verdict.Person, "error", uncheckable.Verdict.Err)
		writeError(w, http.StatusServiceUnavailable, "HOLD_UNCHECKABLE", uncheckable.Error())
	default:
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "introspect token", err)
	}
}
