package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/oidc"
)

// launcherLoginKey is the per-login bucket a person's machine login spends on the broker's own
// address: person:<login>, the person its login_hint names. At the edge the key also names the
// caller's address (edgePersonKey). A request naming a service never reaches the limiter:
// Deps.DeviceLogin (machine.Service.LoginDevice) refuses it first.
func launcherLoginKey(obj record.RequestObject) string {
	return "person:" + record.CanonicalLogin(obj.LoginHint)
}

// tokenLoginBody is POST /v1/launcher-credentials/token's exact shape.
type tokenLoginBody struct {
	// The service's projected Kubernetes ServiceAccount token, whose audience is one the broker
	// takes (BROKER_K8S_OIDC_AUDIENCE lists it) and whose account BROKER_SERVICE_LOGINS names.
	Token string `json:"token"`
	// A machine request object signed by the key the credential is bound to: a compact ES256 JWS
	// carrying that public key, with one launcher_credential detail naming the account's service.
	Request string `json:"request"`
}

// tokenLoginResponse is POST /v1/launcher-credentials/token's answer.
type tokenLoginResponse struct {
	// The launcher credential's id, which every launcher proof the key signs names.
	CredentialID string `json:"credential_id"`
	// When the credential expires: the token's own expiry, at most an hour after the login. The
	// service logs in again before then with its current token, and no person approves it.
	ExpiresAt time.Time `json:"expires_at"`
}

// tokenLogin is POST /v1/launcher-credentials/token: public. A service (the Legion daemon) logs
// in with its own projected Kubernetes ServiceAccount token, and no person approves it
// (machine.Service's VerifyServiceToken, then TokenLogin). The account's one launcher credential
// moves to the request's key and the token's expiry. Every token login spends its source address's bucket before
// the token is verified (refuseAddress), so no flood of tokens, forged or real, costs the broker a
// verification (and a fetch of the issuer's keys) past that bucket; a verified account then spends a
// bucket of its own too (refuseAccount). The pair is the device-code route's, address then login.
// A login whose token verified and that the broker then could not complete (5xx, such as one the
// database was away for) gives back both buckets. A login whose token check reached no verdict
// because the issuer's discovery document or key set could not be read (503 ISSUER_UNAVAILABLE,
// with Retry-After) gives back its address's request, the one bucket it reached. The Legion
// daemon retries such logins through the outage, and the broker decided nothing about their
// requests, so there is nothing to slow, and spent, those retries would leave the daemon's first
// login after the outage refused 429. A key set that cannot be read is read at most once per its
// FailureSpacing however many tokens arrive (oidc.Keys), so the request given back costs the
// issuer no extra read. Every other answer keeps what its login spent: a refused credential (any
// 4xx), since the limits exist to slow guessing, and any other 5xx before the token verified,
// since the address's bucket is what guards the verifier's fetches of the issuer's keys. So a
// token the check refuses keeps its address's request whatever else is down, the database
// included.
// A token that has expired is 401 TOKEN_EXPIRED, one that does not verify 401 TOKEN_INVALID, one
// that lives longer than an hour from its issue 401 TOKEN_TOO_LONG_LIVED, one whose account
// BROKER_SERVICE_LOGINS does not name for the requested service 403 ACCOUNT_NOT_LISTED, and for a
// person's pod of a role namespace each refusal writePodPersonRefusal answers, a request
// object that does not verify or repeats a jti 400 REQUEST_INVALID, a key another live credential
// holds 409 KEY_HOLDS_LIVE_CREDENTIAL, a key a live read token is bound to 409
// KEY_BINDS_READ_TOKEN, and a broker that trusts no Kubernetes token issuer answers 404
// TOKEN_LOGIN_OFF. A token whose check reached no verdict because the issuer's discovery document
// or key set could not be read is no refusal: 503 ISSUER_UNAVAILABLE, with Retry-After.
func (s *server) tokenLogin(w http.ResponseWriter, r *http.Request) {
	// The route takes no credential of the broker's, but the login is the token it carries: a
	// refusal before that token verifies is the authentication's, and after it the service's.
	recorder := answer.FromContext(r.Context())
	recorder.NoteCaller(answer.CallerUnauthenticated, "")
	var body tokenLoginBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
		return
	}
	giveBackAddress, refused := s.launcherLimiter.refuseAddress(w, r)
	if refused {
		return
	}
	login := s.deps.MachineLogin
	account, err := login.VerifyServiceToken(r.Context(), body.Token)
	if err != nil {
		writeTokenLoginRefusal(w, err)
		if errors.Is(err, oidc.ErrIssuerUnavailable) || errors.Is(err, podperson.ErrClusterUnavailable) {
			giveBackAddress()
		}
		return
	}
	recorder.NoteCaller(answer.CallerService, serviceIdentity(account))
	giveBackAccount, refused := s.launcherLimiter.refuseAccount(w, account.Subject)
	if refused {
		return
	}
	cred, err := login.TokenLogin(r.Context(), account, body.Request)
	if err != nil {
		if writeTokenLoginRefusal(w, err) {
			giveBackAccount()
			giveBackAddress()
		}
		return
	}
	writeJSON(w, http.StatusOK, tokenLoginResponse{CredentialID: cred.ID, ExpiresAt: cred.ExpiresAt})
}

// writeTokenLoginRefusal answers a token login's refusal with the code tokenLogin documents, and
// reports couldNotComplete when it answered 5xx, which decided nothing about the login: 503
// ISSUER_UNAVAILABLE for a token whose check reached no verdict because the issuer's discovery
// document or key set could not be read (refuseIssuerUnavailable), and 500 for a refusal that is
// none of the documented ones, such as the database being away. tokenLogin gives back both of
// the login's buckets on that report only once the token has verified. Before then it reads no
// report: it gives back the address's request for oidc.ErrIssuerUnavailable alone, and any other
// 5xx keeps it.
func writeTokenLoginRefusal(w http.ResponseWriter, err error) (couldNotComplete bool) {
	if refused, unavailable := writePodPersonRefusal(w, err); refused {
		return unavailable
	}
	switch {
	case errors.Is(err, oidc.ErrIssuerUnavailable):
		refuseIssuerUnavailable(w, "verify the token login's ServiceAccount token", err)
		return true
	case errors.Is(err, machine.ErrTokenLoginsOff):
		writeError(w, http.StatusNotFound, "TOKEN_LOGIN_OFF", err.Error())
	case errors.Is(err, machine.ErrTokenExpired):
		writeError(w, http.StatusUnauthorized, "TOKEN_EXPIRED", err.Error())
	case errors.Is(err, machine.ErrTokenInvalid):
		writeError(w, http.StatusUnauthorized, "TOKEN_INVALID", err.Error())
	case errors.Is(err, machine.ErrTokenTooLongLived):
		writeError(w, http.StatusUnauthorized, "TOKEN_TOO_LONG_LIVED", err.Error())
	case errors.Is(err, machine.ErrAccountNotListed):
		writeError(w, http.StatusForbidden, "ACCOUNT_NOT_LISTED", err.Error())
	case errors.Is(err, record.ErrRequestInvalid):
		writeError(w, http.StatusBadRequest, "REQUEST_INVALID", err.Error())
	case errors.Is(err, machine.ErrKeyHoldsLiveCredential):
		writeError(w, http.StatusConflict, "KEY_HOLDS_LIVE_CREDENTIAL", err.Error())
	case errors.Is(err, machine.ErrKeyBindsReadToken):
		writeError(w, http.StatusConflict, "KEY_BINDS_READ_TOKEN", err.Error())
	default:
		writeInternal(w, "token login", err)
		return true
	}
	return false
}

// writePodPersonRefusal answers a refusal of a person's pod that the cluster or the roster made
// (podperson.Persons.PersonOfPod), at its login, its enrolment or its renewal, and reports whether
// it answered and whether its answer was 503: a pod whose owner a fresh read of the namespace's
// roster group does not list is 403 PERSON_NOT_ENTITLED, which is final; a group with no fresh
// read 503 ROSTER_UNAVAILABLE (rosterUnavailable), which the pod sends again; a pod whose owner
// label names no person 403 POD_UNOWNED; a token the cluster no longer accepts for a live pod 403
// POD_GONE (the token login answers this one 401 TOKEN_INVALID, machine.ErrTokenInvalid wrapping
// it); an account the rosters do not hold 403 POD_IDENTITY_MISMATCH; and a cluster that did not
// answer 503 CLUSTER_UNAVAILABLE, which the pod sends again. Each names the pod and never the
// token.
func writePodPersonRefusal(w http.ResponseWriter, err error) (answered, unavailable bool) {
	switch {
	case err == nil || errors.Is(err, machine.ErrTokenInvalid) || errors.Is(err, machine.ErrAccountNotListed):
		return false, false
	case rosterUnavailable(w, "decide a person's pod", err):
		return true, true
	case errors.Is(err, podperson.ErrClusterUnavailable):
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "CLUSTER_UNAVAILABLE", err.Error())
		return true, true
	case errors.Is(err, podperson.ErrNotEntitled):
		writeError(w, http.StatusForbidden, "PERSON_NOT_ENTITLED", err.Error())
	case errors.Is(err, podperson.ErrPodUnowned):
		writeError(w, http.StatusForbidden, "POD_UNOWNED", err.Error())
	case errors.Is(err, podperson.ErrPodGone):
		writeError(w, http.StatusForbidden, "POD_GONE", err.Error())
	case errors.Is(err, podperson.ErrNotRostered), errors.Is(err, podperson.ErrNotBoundToPod):
		writeError(w, http.StatusForbidden, "POD_IDENTITY_MISMATCH", err.Error())
	default:
		return false, false
	}
	return true, false
}

// rosterUnavailable answers err 503 ROSTER_UNAVAILABLE with a Retry-After, and reports that it
// did, where err is podperson.ErrRosterUnavailable: a person's pod whose namespace's roster group
// has no read two hours old or newer, wherever that surfaces (its login and enrolment through
// writePodPersonRefusal, a proof of its login in launcherCaller and of its enrollment in
// sessionCaller, its renewal among them). Such a group admits nobody, and its answer says nothing
// about the person, so the pod sends the call again rather than stopping. The answer names the
// operation alone, as every unavailable answer does (answerUnavailable); the log line holds the
// reason, which names the group, the namespace and the person. Any other err it leaves to the
// caller. op names the operation.
func rosterUnavailable(w http.ResponseWriter, op string, err error) bool {
	if !errors.Is(err, podperson.ErrRosterUnavailable) {
		return false
	}
	logUnavailable(op, err)
	w.Header().Set("Retry-After", "30")
	answerUnavailable(w, "ROSTER_UNAVAILABLE", op)
	return true
}
