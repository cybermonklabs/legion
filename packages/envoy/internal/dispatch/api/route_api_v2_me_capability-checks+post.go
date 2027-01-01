package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/me/capability-checks", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:    core.SightOwnForAPI,
		Resource: "capability-checks", Kind: core.KindComputationForAPI, CallerIntrospection: true, NoRequestKey: true, NoSession: true,
		Description: "Ask whether this request's credential may make one command's call. command is a tool spec's " +
			"name (dispatch_issue_update) or a route's command binding path (a path with a space); targets maps the " +
			"call's arguments that name an object to the reference the caller would send, unresolved; policy maps its " +
			"other arguments to their values. Each argument takes the forms its tool documents, and is read as the " +
			"dispatch command reads it: a document by its id, slug or file name on the issue or project the call names, " +
			"or left out for the issue's own; an issue by its key or as owner/repo#n; and a comment, a message or an ask " +
			"by its id or its link. A verdict is that of the /api/v2 call the step names: a command that still sends the " +
			"/api/v1 call can get another answer, such as a 409 for a repeat. " +
			"policy.actor is no argument: it is the acting session the write body " +
			"takes for a credential that proves none, which the check puts only in a step whose body takes actor. " +
			"Any other member, a step list among them, is ignored. The server derives the call's steps from the " +
			"declarations it holds (the going catalogue's /api/v2 bindings of the tool, or the route's command " +
			"binding) and judges each step, in one read-only transaction, with the checks the call itself runs, in " +
			"their order: each step is allowed, denied with the code and message its call answers, or at-call with " +
			"its reason: TARGET_NOT_READABLE for a target that is missing or that the caller cannot read, or a name that " +
			"no one document has (the step then names no path, code or message), INPUT_REFUSED for a body the step's " +
			"decoder refuses, naming the input, INPUT_NOT_RESOLVED for a value that only the command finds, by a read of " +
			"its own or from the session it runs in, naming the input and what to send in its place, such as the row's " +
			"id, and RULE_AT_CALL, with that rule's code, for a rule only the write itself or an outside read " +
			"decides, and for one that reads a value the request leaves out. A step refused before its named target is " +
			"looked up names no path. A reply that names only its comment's id goes on the issue or the document that holds " +
			"that comment: it has the one step of that route, and a step on each of the two routes where the caller is " +
			"refused before the comment is read, or cannot read it. A reply that names only its comment's link has the one " +
			"step of the issue or the document that the link names. Each gap is a part of the call no " +
			"step covers: NO_DECLARATION for a command no declaration " +
			"holds, or a step's route no judge covers, INPUT_NOT_DECLARED for an argument no step declares, and " +
			"ROUTE_NOT_CHOSEN where the arguments fill no route, or where the command makes the call on a route of " +
			"another tool, which the message names, as it does for a comment under a message. decision is denied if a " +
			"step is denied, else at-call if a step is at-call or a gap exists, else allowed. " +
			"A body that names no command, a value the tool spec refuses, a call naming more or fewer than one of a set of arguments it takes one of, a name in " +
			"both targets and policy, and an actor in targets are 400 INVALID_BODY, with no verdict. The body of a " +
			"comment, a message, an edit or a handoff, a new ask's question, the reason of an ask's resolution or of a " +
			"retraction, an approval request's summary, a project's name, an issue's spec, and an upload's content may be " +
			"left out: the verdict then assumes the call gives valid prose. The check never sees the file of an upload " +
			"that names path, so the upload is denied only where a file of each kind meets the same refusal. An issue that " +
			"only says where a " +
			"document is found may be left out too, when the call names the document by its id, and so may the title of an " +
			"issue that external imports, since the call then takes that reference as the title. " +
			"Every credential class gets an answer; the answer is advice and authorizes no call. The route writes " +
			"nothing, and an Idempotency-Key changes nothing and is stored nowhere.",
		Handler: (&server{Server: s}).postCapabilityCheck,
		Body:    core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: capabilityCheckRequest{}},
		Shape:   core.RouteShape{Status: http.StatusOK, Response: capabilityCheckAnswer{}},
		Scope:   core.ScopeSessionForAPI,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.CapabilityCallInvalid, Code: apicode.InvalidBody},
			core.DocumentServiceDownRefusal,
		},
		Going: goingapi.Declared{LeftOut: "it asks whether the caller's own credential may make a call and changes nothing"},
	}
})

type capabilityCheckRequest struct {
	Command string                     `json:"command" required:"true"`
	Targets map[string]string          `json:"targets,omitempty" nullable:"false"`
	Policy  map[string]json.RawMessage `json:"policy,omitempty" nullable:"false"`
}

func (request *capabilityCheckRequest) UnmarshalJSON(data []byte) error {
	type plain capabilityCheckRequest
	err := json.Unmarshal(data, (*plain)(request))
	var mistyped *json.UnmarshalTypeError
	if errors.As(err, &mistyped) && mistyped.Type == reflect.TypeFor[map[string]json.RawMessage]() {
		mistyped.Type = reflect.MapOf(reflect.TypeFor[string](), reflect.TypeFor[any]())
	}
	return err
}
