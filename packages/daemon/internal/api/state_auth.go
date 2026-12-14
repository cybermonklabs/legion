package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// stateClaimHeader names the claim whose registration's secret a state read presents as its
// bearer: a role's own claim token, or the project's controller token.
const stateClaimHeader = "Legion-Claim"

// invalidStateReader is the refusal of a state read that presents no credential of this daemon.
const invalidStateReader = "Invalid state read credential: present the operator's bearer, the daemon's read-only bearer " +
	"(state_token_file), or a registered session's secret as the bearer with its claim token in Legion-Claim"

// stateReader admits a read of the project's state (GET /legion/v1/state, its observed view,
// GET /legion/v1/issues/{key}/record, and GET /legion/v1/issues/pod-release-records, whose records
// the state's issue carries too) only for a caller holding a credential of this daemon, which
// serves one project: the operator's bearer, the read-only bearer Dispatch's whole read presents
// (Options.StateToken), or the secret a registration of this daemon issued, presented as the
// bearer with the claim it was issued for in Legion-Claim (a role's claim, or the project's
// controller token for the controller). Anything else is refused 403 before the state is read. A
// caller's address and the contract it states choose the shape it is served (contractsFor), never
// whether it is served. The read-only bearer opens no other route.
func (s *server) stateReader(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.readsState(r) {
			s.refuse(w, r, http.StatusForbidden, invalidStateReader)
			return
		}
		next(w, r)
	}
}

// readsState reports whether r presents a credential stateReader admits. A store that cannot be
// read admits no one. The operator's bearer is checked by operatorAuthorized, and the controller's
// secret by controllerSecretHeld, as every other route checks them. The controller's record is
// read without controllerMu: the controller's token can be derived (claim.ControllerToken), so any
// caller can name it with a bearer of its own choosing, and a read under the lock would let a
// stream of such reads hold back the controller's mint, registration and grant. A compare needs
// no order against a mint: it reads the secret hash the store holds when it reads, the replaced
// one before the mint commits and the new one after.
func (s *server) readsState(r *http.Request) bool {
	given, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !bearer || given == "" {
		return false
	}
	token := claim.Token(r.Header.Get(stateClaimHeader))
	switch {
	case token == "":
		return s.operatorAuthorized(r) || (s.stateTokenSet && secureBearerEqual(s.stateTokenHash, given))
	case token == claim.ControllerToken(s.project):
		if s.controller == nil {
			return false
		}
		stored, found, err := s.controller.Controller(r.Context(), s.project)
		if err != nil {
			s.logRequestFailure(r, err, "api: read the controller record for a state read")
			return false
		}
		return found && controllerSecretHeld(stored, given)
	case s.supervisor != nil:
		_, _, ok := s.authenticated(token, given)
		return ok
	}
	return false
}
