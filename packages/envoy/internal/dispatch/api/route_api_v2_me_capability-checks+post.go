package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/me/capability-checks", Auth: authAny, Versions: onlyV2,
		Sight:    sightOwn,
		Resource: "capability-checks", Kind: kindComputation, CallerIntrospection: true, NoRequestKey: true,
		Description: "Ask whether this request's credential may make one command's call. command is a tool spec's " +
			"name (dispatch_issue_update) or a route's command binding path (a path with a space); targets maps the " +
			"call's arguments that name an object to the reference the caller would send, unresolved; policy maps its " +
			"other arguments to their values. policy.actor is no argument: it is the acting session the write body " +
			"takes for a credential that proves none, which the check puts only in a step whose body takes actor. " +
			"Any other member, a step list among them, is ignored. The server derives the call's steps from the " +
			"declarations it holds (the going catalogue's /api/v2 bindings of the tool, or the route's command " +
			"binding) and judges each step, in one read-only transaction, with the checks the call itself runs, in " +
			"their order: each step is allowed, denied with the code and message its call answers, or at-call with " +
			"its reason: TARGET_NOT_READABLE for a target that is missing or that the caller cannot read (the step " +
			"then names no path, code or message), INPUT_REFUSED for a body the step's decoder refuses, naming the " +
			"input, and RULE_AT_CALL, with that rule's code, for a rule only the write itself or an outside read " +
			"decides. Each gap is a part of the call no step covers: NO_DECLARATION for a command no declaration " +
			"holds, or a step's route no judge covers, INPUT_NOT_DECLARED for an argument no step reads, and " +
			"ROUTE_NOT_CHOSEN where the arguments fill no route. decision is denied if a step is denied, else " +
			"at-call if a step is at-call or a gap exists, else allowed. A value the tool spec refuses, a call naming " +
			"more or fewer than one of a set of arguments it takes one of, a name in both targets and policy, and an " +
			"actor in targets are 400 INVALID_BODY, with no verdict. A required argument left out is judged as the " +
			"call's body without it. Every credential class gets an answer; the answer is advice and authorizes no " +
			"call. The route writes nothing, and an Idempotency-Key changes nothing and is stored nowhere.",
		Handler: s.postCapabilityCheck,
		Body:    requestBody{Kind: bodyJSON, Type: capabilityCheckRequest{}},
		Shape:   routeShape{Status: http.StatusOK, Response: capabilityCheckAnswer{}},
		Scope:   scopeSession,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.CapabilityCallInvalid, Code: apicode.InvalidBody},
		},
	}
})

// capabilityCheckRequest is the body of POST /api/v2/me/capability-checks: the command, its
// targets as the caller would name them, and its other arguments.
type capabilityCheckRequest struct {
	Command string            `json:"command" required:"true"`
	Targets map[string]string `json:"targets,omitempty" nullable:"false"`
	Policy  map[string]any    `json:"policy,omitempty" nullable:"false"`
}
