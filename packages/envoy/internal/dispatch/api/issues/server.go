package issues

import (
	"fmt"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// The reasons a route's DecisionBlockExempt gives for leaving an ask block in its body unrefused.
// The ask writes are left alone by one decision: the same card is drawn for an ask block written
// in an ask's question, an option's label, an answer's text or a resolution's reason, and none of
// those writes is refused, because an ask already reaches a person, so a block inside one is ugly
// rather than silent; because that wording is held by the ask's own check
// (asking.RefuseLongWording) and not by the body bound the rule sits beside; and because refusing a
// person's answer text would stop the person answering the ask, which the rule exists to keep
// possible. Each /api/v2 route of the same writes is left alone for its /api/v1 route's reason.
const (
	handoffExemption = "the body is one JSON object, held to contracts.DispatchHandoffBodyMax and stored as sent with each CR LF and lone CR of its whitespace written as a line feed (handoffs.go); every reader is given its fields as JSON and none of it as Markdown, so no decision card is ever drawn from it"
)
