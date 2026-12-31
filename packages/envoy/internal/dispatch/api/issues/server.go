package issues

import (
	"fmt"

	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// requireCallerScope refuses a request whose credential does not hold one scope, for a field
// that is not a route's own gate: the claim's `force` (issue_claim.go), which every
// authenticated caller may send and only a person's own credential may set. Where such a check
// passes a caller it lacks the scope for rather than refusing it, callerHoldsScope above is the
// predicate to read instead.
func (s *Server) requireCallerScope(w http.ResponseWriter, r *http.Request, scope string) bool {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return false
	}
	if err := FieldScopeRefusal(caller.Credential, scope); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func FieldScopeRefusal(credential *model.Credential, scope string) error {
	if credential.Holds(scope) {
		return nil
	}
	return core.MissingScopeError(scope, fmt.Sprintf(
		"this request's credential does not hold the %s scope, which this field requires", scope))
}
