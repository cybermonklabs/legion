package conversations

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"

	"github.com/swaggest/jsonschema-go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// The members of a take back.
const (
	takeBackTurn = "take_back_turn"
	takeBackSeq  = "seq"
)

// agentChangeInput is one change of an agent. A change of a setting holds exactly one of model and thinking, with
// the new value. A take back holds take_back_turn, the takeBackCursor of the message in the live view from which
// the agent takes its conversation back, and seq, the highest seq that the caller's live view has.
type agentChangeInput struct {
	Model        string `json:"model,omitempty"`
	Thinking     string `json:"thinking,omitempty"`
	TakeBackTurn string `json:"take_back_turn,omitempty"`
	Seq          int64  `json:"seq,omitempty"`
}

var _ routing.JSONBodyValidator = (*agentChangeInput)(nil)

// ValidateJSONBody reads the raw members, not the decoded fields: the decoder keeps a string under a repeated
// name that is null. A body that asks for two changes makes none.
func (input *agentChangeInput) ValidateJSONBody(body []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		return core.InvalidJSONBody(err)
	}
	_, model := members[agentstream.Model]
	_, thinking := members[agentstream.Thinking]
	_, takeBack := members[takeBackTurn]
	*input = agentChangeInput{}
	switch {
	case takeBack && (model || thinking):
		return core.Errorf(apicode.InvalidBody, "The body asks to change a setting and to take back a turn. Send each change in a request of its own.")
	case takeBack:
		return input.readTakeBack(members)
	}
	return input.readSetting(members)
}

func (input *agentChangeInput) readSetting(members map[string]json.RawMessage) error {
	names := slices.Sorted(maps.Keys(members))
	for _, name := range names {
		if name != agentstream.Model && name != agentstream.Thinking {
			return core.Errorf(apicode.SettingInput, "The body names %q. It takes model or thinking, with the new value, or take_back_turn.", name)
		}
	}
	switch len(names) {
	case 0:
		return core.Errorf(apicode.SettingInput, "The body names no setting. Give model or thinking, with the new value, or take_back_turn.")
	case 2:
		return core.Errorf(apicode.SettingInput, "The body names both model and thinking. Give one of them in each request.")
	}
	var value *string
	if err := json.Unmarshal(members[names[0]], &value); err != nil || value == nil || *value == "" {
		return core.Errorf(apicode.SettingInput, "The new value of %s is empty or null.", names[0])
	}
	if names[0] == agentstream.Thinking {
		input.Thinking = *value
	} else {
		input.Model = *value
	}
	return nil
}

func (input *agentChangeInput) readTakeBack(members map[string]json.RawMessage) error {
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if name != takeBackTurn && name != takeBackSeq {
			return core.Errorf(apicode.RewindInput, "The body names %q. A take back holds take_back_turn and seq.", name)
		}
	}
	var turn *string
	if err := json.Unmarshal(members[takeBackTurn], &turn); err != nil || turn == nil || *turn == "" || len(*turn) > contracts.AgentStreamHistoryCursorBytes {
		return core.Errorf(apicode.RewindInput, "take_back_turn must be the takeBackCursor of a message in the live view.")
	}
	var seq *int64
	if raw, ok := members[takeBackSeq]; !ok || json.Unmarshal(raw, &seq) != nil || seq == nil || *seq < 1 {
		return core.Errorf(apicode.RewindInput, "seq must be the highest seq that the live view has.")
	}
	input.TakeBackTurn, input.Seq = *turn, *seq
	return nil
}

func (agentChangeInput) PrepareJSONSchema(schema *jsonschema.Schema) error {
	for _, name := range []string{agentstream.Model, agentstream.Thinking, takeBackTurn} {
		schema.Properties[name].TypeObject.WithMinLength(1)
	}
	schema.Properties[takeBackSeq].TypeObject.WithMinimum(1)
	closed := false
	schema.WithAdditionalProperties(jsonschema.SchemaOrBool{TypeBoolean: &closed})
	schema.WithOneOf(
		jsonschema.SchemaOrBool{TypeObject: &jsonschema.Schema{Required: []string{agentstream.Model}}},
		jsonschema.SchemaOrBool{TypeObject: &jsonschema.Schema{Required: []string{agentstream.Thinking}}},
		jsonschema.SchemaOrBool{TypeObject: &jsonschema.Schema{Required: []string{takeBackTurn, takeBackSeq}}},
	)
	return nil
}

// setting names the setting that a valid change of a setting changes, and its new value.
func (input agentChangeInput) setting() (setting, value string) {
	if input.Thinking != "" {
		return agentstream.Thinking, input.Thinking
	}
	return agentstream.Model, input.Model
}

// agentChangeResponse says what the agent did with the change: the setting and its value, or the turn it took back.
type agentChangeResponse struct {
	Setting      string `json:"setting,omitempty" enum:"model,thinking"`
	Value        string `json:"value,omitempty"`
	TakeBackTurn string `json:"take_back_turn,omitempty"`
	Outcome      string `json:"outcome" enum:"set,taken_back,refused"`
	Reason       string `json:"reason,omitempty"`
}

// changeAgent makes the one change that the body names. Each change is a handler of its own, which checks its
// caller itself, so that each can become an entry of its own behind the route's switch (INFRA-10470).
func (s *Server) changeAgent(w http.ResponseWriter, r *http.Request) {
	if core.V2Body[agentChangeInput](r).TakeBackTurn != "" {
		s.takeBackAgentTurn(w, r)
		return
	}
	s.changeAgentSetting(w, r)
}
