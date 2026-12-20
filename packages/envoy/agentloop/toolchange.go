package agentloop

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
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

// toolChangeUnsupported is ErrToolChangeUnsupported in the words that name the model and the limit.
type toolChangeUnsupported string

func (e toolChangeUnsupported) Error() string { return string(e) }
func (toolChangeUnsupported) Unwrap() error   { return ErrToolChangeUnsupported }

func (req CallRequest) unsupported(kept []string) error {
	return toolChangeUnsupported(fmt.Sprintf(
		"model %s (%s) has neither mid-conversation tool changes nor allowed tools, so it cannot limit its tools to %s without changing the tools array",
		req.Model.ID, req.Model.Endpoint.Kind, kept))
}

// toolPlan is how one Call renders its tool changes, none of which changes the tools array: choice
// is the tool choice the SDK request is built with, systems the Anthropic system messages, and
// openAI the tool_choice the transport puts in an openai-responses or openai-chat body, nil to
// send the SDK's own.
type toolPlan struct {
	choice  ToolChoice
	systems []toolSystem
	openAI  json.RawMessage
}

// toolSystem is one Anthropic system message as the body carries it, and the request message it
// follows, by its index in History followed by Input.
type toolSystem struct {
	after   int
	message []byte
}

// toolPlan renders the request's tool changes for its model. The newest change decides the limit,
// and a change that keeps every tool ends it. With Model.ToolChanges the provider is told: an
// Anthropic system message per change that changes a tool, or OpenAI's allowed tools. Without it
// only the tool choice can carry the limit: none for no tool kept, and for one tool its forced
// choice until an assistant message follows the change, so that the model makes its one call and
// then answers. A ToolChoiceTool on a model that refuses a forced choice (refusesForcedToolUse)
// becomes a withdrawal of every other tool after the newest message, sent with the default choice
// (providerChoice).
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
		// validate let the choice through with changes only where the newest keeps that tool
		// alone or keeps every tool, so the forced change replaces one at the same message.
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
		var err error
		plan.systems, err = req.toolSystems(changes)
		return plan, err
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

// kept is the tools of the call that change allows, in the order Tools offers them.
func (req CallRequest) kept(change ToolChange) []string {
	kept := make([]string, 0, len(change.Allowed))
	for _, t := range req.Tools {
		if slices.Contains(change.Allowed, t.Name) {
			kept = append(kept, t.Name)
		}
	}
	return kept
}

// answeredAfter is whether an assistant message follows message after of History followed by Input.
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

// toolSystems is the Anthropic system message of each change that changes a tool: a tool_removal
// block for each tool it does not allow that no earlier change withdrew, then a tool_addition block
// for each tool it allows that an earlier change withdrew, each in the order Tools offers them. A
// change that changes no tool sends no message: the API reads a system message with no content as
// one that sets the effort alone.
func (req CallRequest) toolSystems(changes []ToolChange) ([]toolSystem, error) {
	type reference struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	type block struct {
		Type string    `json:"type"`
		Tool reference `json:"tool"`
	}
	withdrawn := make(map[string]bool, len(req.Tools))
	var systems []toolSystem
	for _, change := range changes {
		var blocks []block
		for _, t := range req.Tools {
			if !slices.Contains(change.Allowed, t.Name) && !withdrawn[t.Name] {
				withdrawn[t.Name] = true
				blocks = append(blocks, block{Type: "tool_removal", Tool: reference{Type: "tool_reference", Name: t.Name}})
			}
		}
		for _, t := range req.Tools {
			if slices.Contains(change.Allowed, t.Name) && withdrawn[t.Name] {
				delete(withdrawn, t.Name)
				blocks = append(blocks, block{Type: "tool_addition", Tool: reference{Type: "tool_reference", Name: t.Name}})
			}
		}
		if len(blocks) == 0 {
			continue
		}
		message, err := json.Marshal(struct {
			Role    string  `json:"role"`
			Content []block `json:"content"`
		}{Role: "system", Content: blocks})
		if err != nil {
			return nil, err
		}
		systems = append(systems, toolSystem{after: change.After, message: message})
	}
	return systems, nil
}

// allowedTools is the tool_choice that limits an OpenAI call to names, in the kind's shape: "none"
// for no tool, else the allowed tools, which the model must call one of where the call's own
// choice requires a tool call.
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

// sentinelPrefix begins the text of the part that marks where system message i goes
// ("\x00agentloop:tool-change:<i>\x00"). The text rule of the harness's log replaces NUL in
// model-visible text, so no message a caller keeps holds one; sentinelMark, the prefix without
// its NUL, finds the blocks worth reading in the request body cheaply.
const sentinelPrefix = "\x00agentloop:tool-change:"

var sentinelMark = []byte(sentinelPrefix[1:])

func sentinel(i int) string { return sentinelPrefix + strconv.Itoa(i) + "\x00" }

// place is messages, the request's messages as the protocol's provider messages, where at maps
// each request message to its index in messages (-1 for one that converts to no part), with the
// sentinel of each Anthropic system message after the message it follows, and what the transport
// does to the body. A sentinel is a user message of its own, which the SDK merges into the user
// turn before it, so that turn keeps the bytes and the cache mark it has in the same request
// without changes. The API takes a system message that changes tools only right after a user turn
// (tool results count) and before an assistant turn or at the end of the messages, which also
// keeps it from coming first, between a tool_use and its tool_result, or after a paused turn: a
// system message anywhere else is an error before any request.
func (p toolPlan) place(messages []provider.Message, at []int) ([]provider.Message, toolRewrite, error) {
	rewrite := toolRewrite{choice: p.openAI}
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
			out = append(out, provider.NewUserMessage(provider.TextPart(sentinel(len(rewrite.systems)))))
			rewrite.systems = append(rewrite.systems, p.systems[next].message)
		}
	}
	return out, rewrite, nil
}

// toolRewrite is what the transport does to a Call's body for its tool changes: systems are the
// Anthropic system messages, the i-th in place of sentinel i, and choice the tool_choice an OpenAI
// body is sent with. The zero value, a Run's and a Decide's, leaves every body as it came.
type toolRewrite struct {
	systems [][]byte
	choice  json.RawMessage
}

// apply is body with the rewrite done. A sentinel the transport did not find where the call put
// it, or one still in the body after the rewrite, fails the call before it is sent: the model
// would read it as text, and the withdrawal would not be made.
func (w toolRewrite) apply(body []byte) ([]byte, error) {
	switch {
	case len(w.systems) > 0:
		out, err := w.withSystems(body)
		if err != nil {
			return nil, err
		}
		if holdsSentinel(out) {
			return nil, errors.New("agentloop: the request body still holds a tool change's sentinel after its system message was put in")
		}
		return out, nil
	case w.choice != nil:
		return withMember(body, "tool_choice", w.choice)
	}
	return body, nil
}

// withSystems is body, a Messages API request body, with each sentinel block taken out of the
// message that holds it and system message i put right after that message, or in its place where
// the sentinel was all it held. Every other byte stays as it came.
func (w toolRewrite) withSystems(body []byte) ([]byte, error) {
	list, start, end, err := messagesOf(body)
	if err != nil {
		return nil, err
	}
	messages, _ := jsonParts(list, jsontext.KindBeginArray)
	put := make([]bool, len(w.systems))
	out := append(make([]byte, 0, len(body)), body[:start]...)
	last := 0
	for _, m := range messages {
		k, without, err := sentinelOf(list[m.start:m.end])
		switch {
		case err != nil:
			return nil, err
		case k < 0:
			continue
		case k >= len(w.systems) || put[k]:
			return nil, fmt.Errorf("agentloop: the request body holds tool change sentinel %d, which the call did not place", k)
		}
		put[k] = true
		out = append(out, list[last:m.start]...)
		if without != nil {
			out = append(append(out, without...), ',')
		}
		out = append(out, w.systems[k]...)
		last = m.end
	}
	if k := slices.Index(put, false); k >= 0 {
		return nil, fmt.Errorf("agentloop: the request body holds no tool change sentinel %d, so its system message has no place", k)
	}
	out = append(out, list[last:]...)
	return append(out, body[end:]...), nil
}

// holdsSentinel is whether a Messages API request body holds a sentinel block, or a block of the
// form that sentinelOf cannot read.
func holdsSentinel(body []byte) bool {
	if !bytes.Contains(body, sentinelMark) {
		return false
	}
	list, _, _, err := messagesOf(body)
	if err != nil {
		return true
	}
	messages, _ := jsonParts(list, jsontext.KindBeginArray)
	for _, m := range messages {
		if k, _, err := sentinelOf(list[m.start:m.end]); err != nil || k >= 0 {
			return true
		}
	}
	return false
}

// messagesOf is a Messages API request body's messages array and where it lies in the body.
func messagesOf(body []byte) (list []byte, start, end int, err error) {
	members, ok := jsonParts(body, jsontext.KindBeginObject)
	if !ok {
		return nil, 0, 0, errors.New("agentloop: the request body is no JSON object")
	}
	i := memberIndex(members, "messages")
	if i < 0 {
		return nil, 0, 0, errors.New("agentloop: the request body holds no messages")
	}
	start, end = members[i].start, members[i].end
	if _, ok := jsonParts(body[start:end], jsontext.KindBeginArray); !ok {
		return nil, 0, 0, errors.New("agentloop: the request body's messages are no JSON array")
	}
	return body[start:end], start, end, nil
}

// sentinelOf is the index of the sentinel block a Messages API message holds, -1 for none, and the
// message without that block, nil where the block was all it held. A text block that begins as a
// sentinel does but is none, or a second sentinel in one message, is an error: neither is the
// call's.
func sentinelOf(message []byte) (k int, without []byte, err error) {
	if !bytes.Contains(message, sentinelMark) {
		return -1, nil, nil
	}
	members, ok := jsonParts(message, jsontext.KindBeginObject)
	if !ok {
		return -1, nil, nil
	}
	c := memberIndex(members, "content")
	if c < 0 {
		return -1, nil, nil
	}
	content := message[members[c].start:members[c].end]
	blocks, ok := jsonParts(content, jsontext.KindBeginArray)
	if !ok {
		return -1, nil, nil
	}
	k, at := -1, 0
	for j, b := range blocks {
		block := content[b.start:b.end]
		if !bytes.Contains(block, sentinelMark) {
			continue
		}
		var text struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(block, &text) != nil || text.Type != "text" || !strings.HasPrefix(text.Text, sentinelPrefix) {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(text.Text, sentinelPrefix), "\x00"))
		switch {
		case err != nil || n < 0 || text.Text != sentinel(n):
			return -1, nil, fmt.Errorf("agentloop: the request body holds a text block that begins as a tool change sentinel and is none: %q", text.Text)
		case k >= 0:
			return -1, nil, fmt.Errorf("agentloop: one message of the request body holds tool change sentinels %d and %d", k, n)
		}
		k, at = n, j
	}
	if k < 0 || len(blocks) == 1 {
		return k, nil, nil
	}
	return k, slices.Concat(message[:members[c].start], withoutMember(content, blocks, at), message[members[c].end:]), nil
}

// withMember is object, a JSON object, with its member name set to value: the member's value
// replaced where the object has the member, else the member added last. Every other byte stays as
// it came.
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

// withInlineTools adds InlineToolsBeta to a request's anthropic-beta header, in the one
// comma-separated value Anthropic's SDK writes its own betas in.
func withInlineTools(h http.Header) {
	betas := h.Values("anthropic-beta")
	for _, value := range betas {
		if slices.Contains(strings.Split(value, ","), InlineToolsBeta) {
			return
		}
	}
	h.Set("anthropic-beta", strings.Join(append(betas, InlineToolsBeta), ","))
}
