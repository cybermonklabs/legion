package agentloop

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/grafana/ai-sdk/provider"
)

// ToolChange limits the tools the model may call to Allowed (each one of CallRequest.Tools; empty
// withdraws every tool; every one of Tools ends the limit) for everything after message After of
// History followed by Input. On Anthropic its system message goes right after message After.
// Changes are ordered by After, one per After.
type ToolChange struct {
	After   int
	Allowed []string
}

// InlineToolsBeta is the anthropic-beta value under which the Messages API takes tool_addition and
// tool_removal blocks in a system message. Anthropic's document names it for the Claude API, Claude
// Platform on AWS, Google Cloud (Anthropic managed) and Microsoft Foundry; Bedrock and Google Cloud
// (Google managed) take only mid-conversation-tool-changes-2026-07-01, which this package does not
// send, so a deployment leaves Model.ToolChanges false there
// (https://platform.claude.com/docs/en/build-with-claude/mid-conversation-system-messages).
const InlineToolsBeta = "inline-tools-2026-09-15"

// ErrToolChangeUnsupported is a call whose tool limit its model could take only as a change of the
// tools array: a model with neither provider feature takes a limit as its tool choice alone, which
// can name no tool or one tool, and one only on a model that takes a forced choice.
var ErrToolChangeUnsupported = errors.New("agentloop: the model cannot limit its tools without changing the tools array")

type toolChangeUnsupported string

func (e toolChangeUnsupported) Error() string { return string(e) }
func (toolChangeUnsupported) Unwrap() error   { return ErrToolChangeUnsupported }

const unsupportedWords = " has neither mid-conversation tool changes nor allowed tools, so it cannot limit its tools to "

// ToolChangeUnsupportedText recognizes the recorded message of ErrToolChangeUnsupported when
// the original Go error chain is no longer available.
func ToolChangeUnsupportedText(text string) bool {
	return strings.Contains(text, unsupportedWords)
}

func (req CallRequest) unsupported(kept []string) error {
	return toolChangeUnsupported(fmt.Sprintf(
		"model %s (%s)"+unsupportedWords+"%s without changing the tools array",
		req.Model.ID, req.Model.Endpoint.Kind, kept))
}

type toolPlan struct {
	choice  ToolChoice
	systems []toolSystem
	openAI  json.RawMessage
}

type toolSystem struct {
	after          int
	removed, added []string
}

func (req CallRequest) toolPlan() (toolPlan, error) {
	plan := toolPlan{choice: req.ToolChoice}
	model, kind := req.Model, req.Model.Endpoint.Kind
	refuses := refusesForcedToolUse(kind, model.ID)
	changes := req.ToolChanges
	if req.ToolChoice.Type == ToolChoiceTool && refuses {
		last := len(req.History) + len(req.Input) - 1
		switch {
		case !model.ToolChanges:
			return toolPlan{}, req.unsupported([]string{req.ToolChoice.Name})
		case last < 0:
			return toolPlan{}, fmt.Errorf("agentloop: model %s refuses a forced tool choice, and the call holds no message to withdraw the other tools after", model.ID)
		}
		forced := ToolChange{After: last, Allowed: []string{req.ToolChoice.Name}}
		if n := len(changes); n > 0 && changes[n-1].After == last {
			changes = append(slices.Clone(changes[:n-1]), forced)
		} else {
			changes = append(slices.Clone(changes), forced)
		}
	}
	if len(changes) == 0 {
		return plan, nil
	}
	newest := changes[len(changes)-1]
	kept := req.kept(newest)
	switch {
	case model.ToolChanges && anthropicKind(kind):
		plan.systems = req.toolSystems(changes)
	case model.ToolChanges:
		if len(kept) < len(req.Tools) && req.ToolChoice.Type != ToolChoiceNone {
			var err error
			plan.openAI, err = allowedTools(kind, kept, req.ToolChoice.Type)
			return plan, err
		}
	case len(kept) == len(req.Tools), req.ToolChoice.Type == ToolChoiceNone:
	case len(kept) == 0:
		plan.choice = ToolChoice{Type: ToolChoiceNone}
	case len(kept) == 1 && !refuses:
		plan.choice = ToolChoice{Type: ToolChoiceTool, Name: kept[0]}
		if req.answeredAfter(newest.After) {
			plan.choice = ToolChoice{Type: ToolChoiceNone}
		}
	default:
		return toolPlan{}, req.unsupported(kept)
	}
	return plan, nil
}

func (req CallRequest) kept(change ToolChange) []string {
	kept := make([]string, 0, len(change.Allowed))
	for _, t := range req.Tools {
		if slices.Contains(change.Allowed, t.Name) {
			kept = append(kept, t.Name)
		}
	}
	return kept
}

func (req CallRequest) answeredAfter(after int) bool {
	for i, m := range req.History {
		if i > after && m.Role == Assistant {
			return true
		}
	}
	for i, m := range req.Input {
		if len(req.History)+i > after && m.Role == Assistant {
			return true
		}
	}
	return false
}

func (req CallRequest) toolSystems(changes []ToolChange) []toolSystem {
	withdrawn := make(map[string]bool, len(req.Tools))
	var systems []toolSystem
	for _, change := range changes {
		s := toolSystem{after: change.After}
		for _, t := range req.Tools {
			if !slices.Contains(change.Allowed, t.Name) && !withdrawn[t.Name] {
				withdrawn[t.Name] = true
				s.removed = append(s.removed, t.Name)
			}
		}
		for _, t := range req.Tools {
			if slices.Contains(change.Allowed, t.Name) && withdrawn[t.Name] {
				delete(withdrawn, t.Name)
				s.added = append(s.added, t.Name)
			}
		}
		if len(s.removed)+len(s.added) > 0 {
			systems = append(systems, s)
		}
	}
	return systems
}

func allowedTools(kind Kind, names []string, choice ToolChoiceType) (json.RawMessage, error) {
	if len(names) == 0 {
		return json.RawMessage(`"none"`), nil
	}
	mode := "auto"
	if choice == ToolChoiceRequired || choice == ToolChoiceTool {
		mode = "required"
	}
	if kind == OpenAIChat {
		type function struct {
			Name string `json:"name"`
		}
		type tool struct {
			Type     string   `json:"type"`
			Function function `json:"function"`
		}
		type allowed struct {
			Mode  string `json:"mode"`
			Tools []tool `json:"tools"`
		}
		value := struct {
			Type    string  `json:"type"`
			Allowed allowed `json:"allowed_tools"`
		}{Type: "allowed_tools", Allowed: allowed{Mode: mode}}
		for _, name := range names {
			value.Allowed.Tools = append(value.Allowed.Tools, tool{Type: "function", Function: function{Name: name}})
		}
		return json.Marshal(value)
	}
	type tool struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	value := struct {
		Type  string `json:"type"`
		Mode  string `json:"mode"`
		Tools []tool `json:"tools"`
	}{Type: "allowed_tools", Mode: mode}
	for _, name := range names {
		value.Tools = append(value.Tools, tool{Type: "function", Name: name})
	}
	return json.Marshal(value)
}

func (p toolPlan) place(messages []provider.Message, at []int) ([]provider.Message, toolRewrite, error) {
	rewrite := toolRewrite{choice: p.openAI, inlineTools: len(p.systems) > 0}
	if len(p.systems) == 0 {
		return messages, rewrite, nil
	}
	for _, s := range p.systems {
		i := at[s.after]
		switch {
		case i < 0:
			return nil, toolRewrite{}, fmt.Errorf("agentloop: a tool change follows message %d, which holds nothing the protocol takes", s.after)
		case messages[i].Role != provider.RoleUser && messages[i].Role != provider.RoleTool,
			i+1 < len(messages) && messages[i+1].Role != provider.RoleAssistant:
			return nil, toolRewrite{}, fmt.Errorf("agentloop: a tool change follows message %d, and its system message must directly follow a user message (tool results count) and come before an assistant message or end the request", s.after)
		}
	}
	out := make([]provider.Message, 0, len(messages)+len(p.systems))
	next := 0
	for i, m := range messages {
		out = append(out, m)
		for ; next < len(p.systems) && at[p.systems[next].after] == i; next++ {
			system := provider.NewSystemMessage("")
			system.ProviderOptions = withOption(nil, anthropicSDK().ToolChanges(p.systems[next].removed, p.systems[next].added))
			out = append(out, system)
		}
	}
	return out, rewrite, nil
}

const (
	sdkSystemMessageBeta = "mid-conversation-system-2026-04-07"
	sdkToolChangesBeta   = "mid-conversation-tool-changes-2026-07-01"
)

type toolRewrite struct {
	inlineTools bool
	choice      json.RawMessage
}

func (w toolRewrite) apply(body []byte) ([]byte, error) {
	if w.choice == nil {
		return body, nil
	}
	return withMember(body, "tool_choice", w.choice)
}

func (w toolRewrite) betas(h http.Header) (string, error) {
	if !w.inlineTools {
		return "", nil
	}
	var betas []string
	sent := false
	for _, value := range h.Values("anthropic-beta") {
		for _, beta := range strings.Split(value, ",") {
			switch beta = strings.TrimSpace(beta); beta {
			case sdkToolChangesBeta:
				sent = true
			case "", sdkSystemMessageBeta, InlineToolsBeta:
			default:
				betas = append(betas, beta)
			}
		}
	}
	if !sent {
		return "", errors.New("agentloop: the request holds no tool changes beta, so the SDK rendered none of the call's tool changes")
	}
	return strings.Join(append(betas, InlineToolsBeta), ","), nil
}

func withMember(object []byte, name string, value []byte) ([]byte, error) {
	members, ok := jsonParts(object, jsontext.KindBeginObject)
	if !ok {
		return nil, errors.New("agentloop: the request body is no JSON object")
	}
	if i := memberIndex(members, name); i >= 0 {
		return slices.Concat(object[:members[i].start], value, object[members[i].end:]), nil
	}
	member, err := jsontext.AppendQuote(nil, name)
	if err != nil {
		return nil, err
	}
	if len(members) > 0 {
		member = append([]byte{','}, member...)
	}
	end := bytes.LastIndexByte(object, '}')
	return slices.Concat(object[:end], member, []byte{':'}, value, object[end:]), nil
}
