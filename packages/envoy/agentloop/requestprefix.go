package agentloop

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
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

// prefixField is optional on the SDK interfaces. Only the concrete adapters that emit the
// supported Messages or Responses request format opt in.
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

// wireGroup is one complete Anthropic role run, or all Responses items from one source message.
// The newest group always goes through the SDK, which can trim a final Anthropic assistant text;
// an adjacent user/tool turn can also extend that group's contents on the next call.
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

// Trim after the AI SDK normalizes the complete prompt and checks that each tool call
// has a result. It can merge adjacent tool messages; in that case use the full request
// rather than a prefix indexed by the pre-normalization message positions.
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
			// Keep the prefix's system message on the request so the SDK encodes it,
			// including routes that omit it or encode it as a developer message.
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
			// Anthropic marks the message. Responses marks the part, which gets a
			// new slice before it is changed. Both changes force encoding again.
			return sameParts(a.Content, b.Content) && len(a.ProviderOptions) == len(b.ProviderOptions)
		})
}

func (p *RequestPrefix) prepare(field string, messages []provider.Message) (*wirePrompt, int) {
	if len(messages) == 0 {
		return nil, 0
	}
	// At least one suffix message must encode to an item. An unsupported last
	// message can disappear entirely (Anthropic drops empty unsigned thinking).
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
					// SDK features such as image betas and provider-owned tool calls may
					// influence the request outside their message. Leave those to the SDK.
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

// independentItems recognizes text, replayed reasoning, client calls and scalar tool outputs.
// Responses emits one item per assistant or tool part and one per user message. Anthropic groups
// user and tool messages together, separately from assistant messages.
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
				// agentloop provides only a signature, redacted payload or thinking text.
				if b.Text == "" && len(b.ProviderOptions) == 0 {
					return 0, false
				}
			} else if reasoning {
				// Responses may join reasoning parts with the same item ID.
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

// apply takes the already encoded SDK body, saves new complete groups, and inserts the reused
// bytes before the SDK's fresh suffix. It runs before the existing HTTP retry loop. No JSON
// object is decoded and re-encoded; document order and every encoded group stay as the SDK wrote
// them. Responses can place its system/developer message inside the same array, before history.
func (w *wirePrompt) apply(body []byte) (wireBody, error) {
	at, tail, ok := promptArray(body, w.field)
	if ok {
		for i := w.shared; i < len(w.groups); i++ {
			g := &w.groups[i]
			start, end, ok := tail.take(g.items)
			if !ok {
				w.groups = w.groups[:i]
				break
			}
			// Keep only the group's bytes; a subslice would retain the repeated system and tools.
			g.json = bytes.Clone(body[start:end])
		}
		// There must be a suffix after the last learned group. A change in the
		// SDK's item expansion must not warm the cache using a final message.
		if !tail.more() {
			w.groups = w.groups[:w.shared]
		}
	}
	if !ok {
		if w.shared > 0 {
			return wireBody{}, errors.New("agentloop: SDK request has no prompt array for its cached prefix")
		}
		return wireBody{body: body}, nil
	}
	w.cache.messages, w.cache.groups = w.messages, w.groups
	w.cache.reused += w.shared
	if w.shared == 0 {
		return wireBody{body: body}, nil
	}
	if body[at] == ',' { // Responses' system/developer item precedes the history.
		at++
	}
	return wireBody{body: body, insertAt: at, groups: w.groups[:w.shared]}, nil
}

// wireBody lends already encoded bytes to each reader, including a transport
// retry. The SDK's envelope and the cached groups are never written through it.
type wireBody struct {
	body     []byte
	insertAt int
	groups   []wireGroup
}

func (b wireBody) size() int64 {
	size := int64(len(b.body))
	for _, group := range b.groups {
		size += int64(len(group.json)) + 1
	}
	return size
}

func (b wireBody) reopen() (io.ReadCloser, error) {
	if len(b.groups) == 0 {
		return io.NopCloser(bytes.NewReader(b.body)), nil
	}
	return io.NopCloser(&wireReader{next: b.body[:b.insertAt], suffix: b.body[b.insertAt:], groups: b.groups}), nil
}

type wireReader struct {
	next, suffix []byte
	groups       []wireGroup
	comma        bool
}

func (r *wireReader) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		switch {
		case len(r.next) != 0:
			size := copy(p[n:], r.next)
			r.next = r.next[size:]
			n += size
		case r.comma:
			p[n] = ','
			n++
			r.comma = false
		case len(r.groups) != 0:
			r.next, r.groups = r.groups[0].json, r.groups[1:]
			r.comma = true
		default:
			size := copy(p[n:], r.suffix)
			r.suffix = r.suffix[size:]
			n += size
			if len(r.suffix) == 0 {
				return n, io.EOF
			}
		}
	}
	return n, nil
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
			// Peek only at the first item in a second decoder. The primary decoder
			// must still be at the first history item if there is no system item.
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
