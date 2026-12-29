package agentloop

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"

	"github.com/grafana/ai-sdk/provider"
)

// RequestPrefix reuses encoding between sequential Calls in one context window. The caller must
// not mutate message blocks (including their arguments and contents) or tool specs once passed to
// Call. Replace a changed block slice instead. Do not share a RequestPrefix between sessions or
// goroutines making simultaneous calls. Its zero value is ready to use.
type RequestPrefix struct {
	key      prefixKey
	tools    []ToolSpec
	neutral  []cachedMessage
	messages []provider.Message
	groups   []wireGroup
	reused   int
}

type prefixKey struct {
	kind                               Kind
	model, system, baseURL, deployment string
}

type cachedMessage struct {
	message Message
	wire    provider.Message
}

func prefixField(kind Kind) string {
	var sdk any
	switch {
	case anthropicKind(kind):
		sdk = anthropicSDK()
	case kind == OpenAIResponses:
		sdk = responsesSDK()
	}
	if p, ok := sdk.(interface{ PromptArrayField() string }); ok {
		return p.PromptArrayField()
	}
	return ""
}

func (p *RequestPrefix) resetFor(req CallRequest) {
	key := prefixKey{req.Model.Endpoint.Kind, req.Model.ID, req.System, req.Model.Endpoint.BaseURL, req.Model.Endpoint.Deployment}
	if p.key != key || !slices.EqualFunc(p.tools, req.Tools, func(a, b ToolSpec) bool {
		return a.Name == b.Name && a.Description == b.Description && bytes.Equal(a.Schema, b.Schema)
	}) {
		*p = RequestPrefix{key: key, tools: slices.Clone(req.Tools)}
	}
}

func (p *RequestPrefix) convert(out []provider.Message, msgs []Message, start int) ([]provider.Message, error) {
	for i, m := range msgs {
		j := start + i
		if j == len(p.neutral) {
			p.neutral = append(p.neutral, cachedMessage{})
		}
		entry := &p.neutral[j]
		if entry.message.Role == "" || !sameMessage(entry.message, m) {
			converted, err := providerMessage(m, p.key.kind)
			if err != nil {
				return nil, fmt.Errorf("message %d: %w", i+1, err)
			}
			*entry = cachedMessage{message: m, wire: converted}
		}
		if len(entry.wire.Content) > 0 {
			out = append(out, entry.wire)
		}
	}
	return out, nil
}

func sameMessage(a, b Message) bool {
	return a.Role == b.Role && sameParts(a.Blocks, b.Blocks)
}

func sameParts[T any](a, b []T) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

type wireGroup struct {
	end, items int
	json       []byte
}

type wirePrompt struct {
	cache    *RequestPrefix
	field    string
	messages []provider.Message
	groups   []wireGroup
	shared   int
}

type prefixModel struct {
	provider.LanguageModel
	prompt    *wirePrompt
	transport *modelTransport
	skip      int
}

func (m *prefixModel) DoStream(ctx context.Context, opts provider.CallOptions) (*provider.StreamResult, error) {
	system := 0
	if m.prompt.cache.key.system != "" && len(opts.Prompt) > 0 && opts.Prompt[0].Role == provider.RoleSystem {
		system = 1
	}
	if len(opts.Prompt) == len(m.prompt.messages)+system {
		m.transport.prompt = m.prompt
		if m.skip > 0 {
			if system == 1 {
				opts.Prompt = append([]provider.Message{opts.Prompt[0]}, opts.Prompt[1+m.skip:]...)
			} else {
				opts.Prompt = opts.Prompt[m.skip:]
			}
		}
	}
	return m.LanguageModel.DoStream(ctx, opts)
}

func (p *RequestPrefix) shares(i, start, end int, messages []provider.Message) bool {
	return i < len(p.groups) && p.groups[i].end == end &&
		slices.EqualFunc(p.messages[start:end], messages[start:end], func(a, b provider.Message) bool {
			return sameParts(a.Content, b.Content) && len(a.ProviderOptions) == len(b.ProviderOptions)
		})
}

func (p *RequestPrefix) prepare(field string, messages []provider.Message) (*wirePrompt, int) {
	if len(messages) == 0 {
		return nil, 0
	}
	if _, ok := independentItems(messages[len(messages)-1], field == "messages"); !ok {
		return nil, 0
	}
	w := &wirePrompt{cache: p, field: field, messages: messages}
	for start := 0; start < len(messages); {
		end := start + 1
		if field == "messages" {
			assistant := messages[start].Role == provider.RoleAssistant
			for end < len(messages) && (messages[end].Role == provider.RoleAssistant) == assistant {
				end++
			}
		}
		if end == len(messages) {
			break
		}
		i := len(w.groups)
		if i == w.shared && p.shares(i, start, end, messages) {
			w.groups = append(w.groups, p.groups[i])
			w.shared++
		} else {
			n := 0
			for _, m := range messages[start:end] {
				count, ok := independentItems(m, field == "messages")
				if !ok {
					return w, w.reusedMessages()
				}
				n += count
			}
			if field == "messages" {
				n = 1
			}
			w.groups = append(w.groups, wireGroup{end: end, items: n})
		}
		start = end
	}
	if len(w.groups) == 0 {
		return nil, 0
	}
	return w, w.reusedMessages()
}

func (w *wirePrompt) reusedMessages() int {
	if w.shared == 0 {
		return 0
	}
	return w.groups[w.shared-1].end
}

func independentItems(m provider.Message, anthropic bool) (int, bool) {
	reasoning := false
	for _, b := range m.Content {
		switch b.Type {
		case provider.ContentPartTypeText:
		case provider.ContentPartTypeToolCall:
			if b.ProviderExecuted {
				return 0, false
			}
		case provider.ContentPartTypeToolResult:
			if b.ProviderExecuted || b.Output == nil || (b.Output.Type != provider.ToolOutputText && b.Output.Type != provider.ToolOutputErrorText) {
				return 0, false
			}
		case provider.ContentPartTypeReasoning:
			if anthropic {
				if b.Text == "" && len(b.ProviderOptions) == 0 {
					return 0, false
				}
			} else if reasoning {
				return 0, false
			}
			reasoning = true
		default:
			return 0, false
		}
	}
	if m.Role == provider.RoleUser {
		return 1, true
	}
	return len(m.Content), true
}

func (w *wirePrompt) apply(body []byte) ([]byte, error) {
	at, tail, ok := promptArray(body, w.field)
	if ok {
		for i := w.shared; i < len(w.groups); i++ {
			g := &w.groups[i]
			start, end, ok := tail.take(g.items)
			if !ok {
				w.groups = w.groups[:i]
				break
			}
			g.json = bytes.Clone(body[start:end])
		}
		if !tail.more() {
			w.groups = w.groups[:w.shared]
		}
	}
	if !ok {
		if w.shared > 0 {
			return nil, errors.New("agentloop: SDK request has no prompt array for its cached prefix")
		}
		return body, nil
	}
	w.cache.messages, w.cache.groups = w.messages, w.groups
	w.cache.reused += w.shared
	if w.shared == 0 {
		return body, nil
	}
	n := 0
	for _, g := range w.groups[:w.shared] {
		n += len(g.json) + 1
	}
	out := make([]byte, 0, len(body)+n)
	out = append(out, body[:at]...)
	if body[at] == ',' {
		out = append(out, ',')
		at++
	}
	for _, g := range w.groups[:w.shared] {
		out = append(out, g.json...)
		out = append(out, ',')
	}
	return append(out, body[at:]...), nil
}

type arrayTail struct{ d *jsontext.Decoder }

func (a arrayTail) more() bool { return a.d.PeekKind() == '{' }

func (a arrayTail) take(n int) (start, end int, ok bool) {
	for i := range n {
		if !a.more() {
			return 0, 0, false
		}
		v, err := a.d.ReadValue()
		if err != nil {
			return 0, 0, false
		}
		end = int(a.d.InputOffset())
		if i == 0 {
			start = end - len(v)
		}
	}
	return start, end, n > 0
}

func promptArray(body []byte, field string) (int, arrayTail, bool) {
	d := jsontext.NewDecoder(bytes.NewReader(body))
	if tok, err := d.ReadToken(); err != nil || tok.Kind() != '{' {
		return 0, arrayTail{}, false
	}
	for d.PeekKind() == '"' {
		key, err := d.ReadToken()
		if err != nil {
			break
		}
		if key.String() != field {
			if err := d.SkipValue(); err != nil {
				break
			}
			continue
		}
		if tok, err := d.ReadToken(); err != nil || tok.Kind() != '[' {
			break
		}
		at := int(d.InputOffset())
		if field == "input" && d.PeekKind() == '{' {
			probe := jsontext.NewDecoder(bytes.NewReader(body[at:]))
			if systemItem(probe) {
				if err := d.SkipValue(); err != nil {
					break
				}
				at = int(d.InputOffset())
			}
		}
		if d.PeekKind() == '{' {
			return at, arrayTail{d}, true
		}
		break
	}
	return 0, arrayTail{}, false
}

func systemItem(d *jsontext.Decoder) bool {
	if tok, err := d.ReadToken(); err != nil || tok.Kind() != '{' {
		return false
	}
	for d.PeekKind() == '"' {
		key, err := d.ReadToken()
		if err != nil {
			return false
		}
		if key.String() == "role" {
			role, err := d.ReadToken()
			return err == nil && (role.String() == "system" || role.String() == "developer")
		}
		if err := d.SkipValue(); err != nil {
			return false
		}
	}
	return false
}
