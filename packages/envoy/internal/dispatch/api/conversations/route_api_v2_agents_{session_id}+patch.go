package conversations

import (
	"net/http"
	"time"

	"github.com/swaggest/jsonschema-go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// agentSettingCase is the case of a change of a setting that a person makes: model or thinking.
const agentSettingCase = "setting"

// agentChangeFields are the members of the body that name a change; a body names exactly one of them.
var agentChangeFields = []string{heldMessagesChange, agentstream.Model, agentstream.Thinking}

// agentChangeBody is the body of PATCH /agents/{session_id} as a whole. It names exactly one change, and the change
// names its case (agentChangeBy); each case reads the body by its own type.
type agentChangeBody struct {
	Actor        *model.Actor       `json:"actor,omitempty"`
	HeldMessages *core.HeldMessages `json:"held_messages,omitempty"`
	Model        string             `json:"model,omitempty"`
	Thinking     string             `json:"thinking,omitempty"`
}

func (agentChangeBody) PrepareJSONSchema(schema *jsonschema.Schema) error {
	var one []jsonschema.SchemaOrBool
	for _, change := range agentChangeFields {
		one = append(one, jsonschema.SchemaOrBool{TypeObject: &jsonschema.Schema{Required: []string{change}}})
	}
	schema.WithOneOf(one...)
	return nil
}

// agentChangeBy tells the two senders of a change apart by the member that the body names: held_messages is the
// report of the session's own program, and model or thinking is a setting that a person changes. A body that names
// none of them, or held_messages beside a setting, goes to neither case.
var agentChangeBy = core.CaseChoice{
	Fields: agentChangeFields, Names: []string{heldMessagesChange, agentSettingCase},
	Pick: func(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
		held, setting := sent.Has(heldMessagesChange), sent.Has(agentstream.Model) || sent.Has(agentstream.Thinking)
		switch {
		case held && setting:
			return "", sent.Refuse(heldMessagesChange, "a request names one change: held_messages, model or thinking")
		case held:
			return heldMessagesChange, nil
		case setting:
			return agentSettingCase, nil
		}
		return "", core.RefuseNoCase(sent, agentChangeFields)
	},
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	held, setting := heldMessagesEntry(s), agentSettingEntry(s)
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/agents/{session_id}", Versions: core.OnlyV2ForAPI,
		Description: "Change one thing of an agent's session. The body names exactly one change, and the change decides " +
			"who may send it: held_messages is the report of the session's own program, and model or thinking is a " +
			"setting that a person changes. A body that names none of held_messages, model and thinking, or " +
			"held_messages beside model or thinking, is 400 INVALID_BODY and changes nothing. held_messages: " +
			held.Description + " model and thinking: " + setting.Description,
		Resource: "agents", Kind: core.KindItemForAPI, Key: "{session_id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: agentChangeBody{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: agentSettingResponse{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: agentInterruptNoAnswerResponse{}}},
		},
		RefusalForm: core.RefusalProblem,
		By:          agentChangeBy,
		Cases:       core.Cases{heldMessagesChange: {Entry: held}, agentSettingCase: {Entry: setting}},
	}
})

// heldMessagesEntry is the report of the messages that a session holds. It keeps the name of the address, which
// it had alone before a person could change a setting there.
func heldMessagesEntry(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/agents/{session_id}", Caller: core.CallerRule{Kind: core.CallerNamedSessionForAPI, Refusal: apicode.ActorSessionMismatch},
		Versions: core.OnlyV2ForAPI, Sight: core.SightOwnForAPI,
		Description: "The change held_messages, {count, reason}, beside actor, is the report of the session's own program: " +
			"how many messages the session holds because its own message records do not answer, and why. count is 0 or " +
			"more, and reason, record_unsaved, comes with a count above 0 alone. The report states the whole value, so a " +
			"count of 0 clears it, and a report of the stored value writes nothing. GET /api/v1/agents, GET /api/v2/agents " +
			"and both routes of agent states show it as held_messages; nothing that decides a delivery reads it. Only the " +
			"session itself reports its held messages: a credential that proves no session names it in actor (400 " +
			"ACTOR_KIND otherwise), and another session and a person are 403 ACTOR_SESSION_MISMATCH. So is a credential that " +
			"proves no session where a project of the session records proven sessions: the project Dispatch's record of " +
			"the session places it in, one that a credential of the session listed, or one that it wrote in. Each " +
			"refusal writes nothing. A member the route does not take, a count that is missing, below 0 or above " +
			"2147483647, a count above 0 without a reason Dispatch knows, a count of 0 with a reason, and a session_id " +
			"that is no session id are 400 INVALID_INPUT. Answers 200 {outcome: set, held_messages}, with the value as it " +
			"is now stored. 503 SESSION_UNRECORDED where Dispatch holds no record of the session, which it makes at the " +
			"session's use and which this change never makes: send it again.",
		Handler:  (&Server{Server: s}).changeAgent,
		Resource: "agents", Kind: core.KindItemForAPI, Key: "{session_id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: agentChangeInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: agentSettingResponse{}},
		Scope: core.ScopeSessionForAPI, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ActingSessionMismatchRefusal, core.ValueInvalidRefusal,
			heldReportUnrecordedRefusal,
		},
		RefusalForm: core.RefusalProblem,
	}
}

// agentSettingEntry is the change of a setting that a person makes. Its name is no address: a request reaches it
// at PATCH /agents/{session_id} alone.
func agentSettingEntry(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/agents/{session_id}/settings", Caller: core.CallerRule{Kind: core.CallerPersonForAPI},
		Versions: core.OnlyV2ForAPI, Sight: core.SightOpenOnlyForAPI,
		Description: "A person changes one setting of an agent, its model or its thinking level, under the same caller rules as " +
			"sending the session a message. The body holds exactly one of model and thinking, with the new value, one of " +
			"the values that the live view lists. A body that names both, names another member or gives an empty value " +
			"is 400 INVALID_BODY. The change serves the sessions whose settings in the live view carry settable; a " +
			"person changes those of any other session with a message, and here it answers 409 AGENT_NO_ANSWER with " +
			"cause no_responder, as for a session that the caller may not see. Dispatch sends the change to the agent in " +
			"the caller's name and waits up to " +
			core.CountInWords(core.WholeDurationUnits(time.Duration(contracts.AgentStreamInterruptAnswerMS)*time.Millisecond, time.Second), "second") +
			" for the answer, even if the client disconnects. Outcome set, with setting and value, means that the agent " +
			"took the change, and the live view shows the new value when the agent reports it. Outcome refused includes " +
			"the agent's reason, and nothing changed. With no answer in time it is 409 AGENT_NO_ANSWER with cause " +
			"timeout, and the setting may still change. An unconfigured or failed relay is 503 STREAM_UNAVAILABLE. " +
			"Dispatch stores nothing.",
		Handler:     (&Server{Server: s}).changeAgentSetting,
		GoingExempt: "the change belongs to the live view, not the command bar's graph operations",
		Resource:    "agents", Kind: core.KindItemForAPI, Key: "{session_id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: agentSettingInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: agentSettingResponse{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: agentInterruptNoAnswerResponse{}}},
		},
		Scope: core.ScopeSessionForAPI, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.InterruptSessionNotUUID, Code: apicode.SessionIDInput},
			{Condition: apicode.SettingInvalid, Code: apicode.InvalidBody},
			{Condition: apicode.InterruptUnanswered, Code: apicode.AgentNoAnswer},
			{Condition: apicode.InterruptUnavailable, Code: apicode.StreamUnavailable},
		},
		RefusalForm: core.RefusalProblem,
	}
}
