package api

import (
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

const StateClaimHeader = "Legion-Claim"

const invalidStateReader = "Invalid state read credential: present the operator's bearer, the daemon's read-only bearer " +
	"(state_token_file), or a registered session's secret, or the one that the project's present controller was started with, as the bearer with its claim token in Legion-Claim"

func (s *server) stateReader(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.readsState(r) {
			s.refuse(w, r, http.StatusForbidden, invalidStateReader)
			return
		}
		next(w, r)
	}
}

func (s *server) readsState(r *http.Request) bool {
	given, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !bearer || given == "" {
		return false
	}
	token := claim.Token(r.Header.Get(StateClaimHeader))
	switch {
	case token == "":
		return s.operatorAuthorized(r) || (s.stateTokenSet && secureBearerEqual(s.stateTokenHash, given))
	case token == claim.ControllerToken(s.project):
		if s.controller == nil {
			return false
		}
		stored, current, err := s.controllerStartedWith(r.Context(), given)
		if err != nil {
			s.logRequestFailure(r, err, "api: read the controller record for a state read")
			return false
		}
		return current || controllerSecretHeld(stored, given)
	case s.supervisor != nil:
		_, _, ok := s.authenticated(token, given)
		return ok
	}
	return false
}
