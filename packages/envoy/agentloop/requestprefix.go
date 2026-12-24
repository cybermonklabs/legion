package agentloop

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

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
	encoded  int // Anthropic role runs encodeHistory wrote instead of the SDK
}

type prefixKey struct {
	kind                               Kind
	model, system, baseURL, deployment string
}

type cachedMessage struct {
	message Message
	wire    provider.Message
}

// promptShape is how a protocol's prompt array holds the request's messages.
type promptShape uint8

const (
	// shapeTurns is Anthropic's: one wire message per run of assistant, or of other, messages.
	shapeTurns promptShape = iota
	// shapeItems is Responses': one item per user message, and per part of any other message.
	shapeItems
	// shapeMessages is Chat Completions': one wire message per message, and per tool result of a
	// tool message.
	shapeMessages
)

// promptFormat is the request's prompt array and its shape, "" where the cache is off. The
// Messages and Responses adapters opt in through PromptArrayField; Chat Completions is the
// openai-compatible provider this package builds itself (languageModel), whose array it knows.
func promptFormat(kind Kind) (string, promptShape) {
	var sdk any
	shape := shapeTurns
	switch {
	case anthropicKind(kind):
		sdk = anthropicSDK()
	case kind == OpenAIResponses:
		sdk, shape = responsesSDK(), shapeItems
	case kind == OpenAIChat:
		return "messages", shapeMessages
	}
	if p, ok := sdk.(interface{ PromptArrayField() string }); ok {
		return p.PromptArrayField(), shape
	}
	return "", shape
}

func (p *RequestPrefix) resetFor(req CallRequest) {
	key := prefixKey{req.Model.Endpoint.Kind, req.Model.ID, req.System, req.Model.Endpoint.BaseURL, req.Model.Endpoint.Deployment}
	if p.key != key || !slices.EqualFunc(p.tools, req.Tools, func(a, b ToolSpec) bool {
		return a.Name == b.Name && a.Description == b.Description && bytes.Equal(a.Schema, b.Schema)
	}) {
		*p = RequestPrefix{key: key, tools: slices.Clone(req.Tools)}
	}
}

// convert is toProvider through the cache of converted messages: msgs start at index start of
// the request's messages, and are appended to out. Where place is set, at is where each message
// went among those it appended, as toProvider's.
func (p *RequestPrefix) convert(out []provider.Message, msgs []Message, start int, place bool) ([]provider.Message, []int, error) {
	var at []int
	if place {
		at = make([]int, len(msgs))
	}
	base := len(out)
	for i, m := range msgs {
		j := start + i
		if j == len(p.neutral) {
			p.neutral = append(p.neutral, cachedMessage{})
		}
		entry := &p.neutral[j]
		if entry.message.Role == "" || !sameMessage(entry.message, m) {
			converted, err := providerMessage(m, p.key.kind)
			if err != nil {
				return nil, nil, fmt.Errorf("message %d: %w", i+1, err)
			}
			*entry = cachedMessage{message: m, wire: converted}
		}
		if place {
			at[i] = -1
		}
		if len(entry.wire.Content) > 0 {
			if place {
				at[i] = len(out) - base
			}
			out = append(out, entry.wire)
		}
	}
	return out, at, nil
}

func sameMessage(a, b Message) bool {
	return a.Role == b.Role && sameParts(a.Blocks, b.Blocks)
}

func sameParts[T any](a, b []T) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// wireGroup is one complete Anthropic role run, or all Responses items or Chat messages from one
// source message. The newest group always goes through the SDK, which can trim a final Anthropic
// assistant text; an adjacent user/tool turn can also extend that group's contents on the next
// call.
type wireGroup struct {
	end, items int
	json       []byte
}

type wirePrompt struct {
	cache    *RequestPrefix
	field    string
	shape    promptShape
	messages []provider.Message
	groups   []wireGroup
	shared   int
}

// callStreamModel keeps the request-body capture out of the live step. It
// applies an optional wire prefix after the SDK normalizes the prompt.
type callStreamModel struct {
	provider.LanguageModel
	prompt    *wirePrompt
	transport *modelTransport
	skip      int
}

func (m *callStreamModel) DoStream(ctx context.Context, opts provider.CallOptions) (*provider.StreamResult, error) {
	if m.prompt != nil {
		opts.Prompt = m.trim(opts.Prompt)
	}
	result, err := m.LanguageModel.DoStream(ctx, opts)
	if result != nil {
		// Call exposes reply and usage, not the SDK's duplicate HTTP request.
		result.Request = nil
	}
	return result, err
}

func (m *callStreamModel) trim(prompt []provider.Message) []provider.Message {
	system := 0
	if m.prompt.cache.key.system != "" && len(prompt) > 0 && prompt[0].Role == provider.RoleSystem {
		system = 1
	}
	// The SDK may merge adjacent tool messages. Do not index the normalized
	// prompt using the old positions in that case.
	if len(prompt) != len(m.prompt.messages)+system {
		return prompt
	}
	m.transport.prompt = m.prompt
	if m.skip == 0 {
		return prompt
	}
	if system == 1 {
		return append([]provider.Message{prompt[0]}, prompt[1+m.skip:]...)
	}
	return prompt[m.skip:]
}

func (p *RequestPrefix) shares(i, start, end int, messages []provider.Message) bool {
	return i < len(p.groups) && p.groups[i].end == end &&
		slices.EqualFunc(p.messages[start:end], messages[start:end], func(a, b provider.Message) bool {
			// Anthropic marks the message. Responses marks the part, which gets a
			// new slice before it is changed. Both changes force encoding again.
			return sameParts(a.Content, b.Content) && len(a.ProviderOptions) == len(b.ProviderOptions)
		})
}

// prepare finds the wire groups of messages that come before the newest, reuses those the cache
// holds and encodes the rest it can. marked is how many cache marks the request holds before its
// messages, on the tools and the system prompt.
//
// The Anthropic adapter keeps the first four cache marks in the order it converts them: tools,
// system prompt, then each message (convert_request.go buildParamsWithCapabilities, with
// cache_control.go getCacheControl), and drops the rest. A request that holds at most four keeps
// them all, so a reused or encoded group holds the marks the SDK would write, and the SDK's count
// over the suffix keeps every mark the suffix holds. Past four, the SDK would count the suffix's
// marks from a different place than in the whole request, and a group learned from that request
// could lack a mark the adapter dropped there only: the SDK encodes that request whole.
func (p *RequestPrefix) prepare(field string, shape promptShape, messages []provider.Message, marked int) (*wirePrompt, int) {
	if len(messages) == 0 || shape == shapeTurns && marked+cacheMarks(messages) > maxCacheMarks {
		return nil, 0
	}
	// At least one suffix message must encode to an item. An unsupported last
	// message can disappear entirely (Anthropic drops empty unsigned thinking).
	if _, ok := independentItems(messages[len(messages)-1], shape); !ok {
		return nil, 0
	}
	w := &wirePrompt{cache: p, field: field, shape: shape, messages: messages}
	for start := 0; start < len(messages); {
		end := start + 1
		if shape == shapeTurns {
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
				count, ok := independentItems(m, shape)
				if !ok {
					// SDK features such as file betas, mid-conversation system messages and
					// provider-owned tool calls may influence the request outside their
					// message. Leave those to the SDK.
					if shape == shapeTurns {
						w.encodeHistory()
					}
					return w, w.reusedMessages()
				}
				n += count
			}
			if shape == shapeTurns {
				n = 1
			}
			w.groups = append(w.groups, wireGroup{end: end, items: n})
		}
		start = end
	}
	if len(w.groups) == 0 {
		return nil, 0
	}
	if shape == shapeTurns {
		w.encodeHistory()
	}
	return w, w.reusedMessages()
}

func (w *wirePrompt) reusedMessages() int {
	if w.shared == 0 {
		return 0
	}
	return w.groups[w.shared-1].end
}

// independentItems recognizes text, inline images, replayed reasoning, client calls and tool
// outputs that encode inside their own message and nowhere else, and counts the prompt items the
// message encodes to. Responses emits one item per assistant or tool part and one per user
// message; Chat Completions one message per user or assistant message and one per tool result;
// Anthropic groups user and tool messages together, separately from assistant messages. A system
// message in the history, such as a tool change's, is never independent: Anthropic sets betas
// from it.
func independentItems(m provider.Message, shape promptShape) (int, bool) {
	if m.Role == provider.RoleSystem {
		return 0, false
	}
	reasoning, results := false, 0
	for _, b := range m.Content {
		switch b.Type {
		case provider.ContentPartTypeText:
		case provider.ContentPartTypeFile:
			if m.Role != provider.RoleUser || b.Data == nil || !inlineImage(b.MediaType, *b.Data) {
				return 0, false
			}
		case provider.ContentPartTypeToolCall:
			if b.ProviderExecuted {
				return 0, false
			}
		case provider.ContentPartTypeToolResult:
			if b.ProviderExecuted || !independentOutput(b.Output) {
				return 0, false
			}
			results++
		case provider.ContentPartTypeReasoning:
			if shape == shapeTurns {
				// agentloop provides only a signature, redacted payload or thinking text.
				if b.Text == "" && len(b.ProviderOptions) == 0 {
					return 0, false
				}
			} else if reasoning && shape == shapeItems {
				// Responses may join reasoning parts with the same item ID.
				return 0, false
			}
			reasoning = true
		default:
			return 0, false
		}
	}
	switch {
	case m.Role == provider.RoleUser:
		return 1, true
	case shape == shapeMessages && m.Role == provider.RoleTool:
		return results, true
	case shape == shapeMessages:
		return 1, true
	}
	return len(m.Content), true
}

// independentOutput is a tool output that encodes inside its tool result: text, and text with
// inline images. Each protocol keeps an image of a tool result in that result's own item
// (TestRequestPrefixSendsTheSDKBody, images, with two results in one tool message).
func independentOutput(out *provider.ToolResultOutput) bool {
	switch {
	case out == nil:
		return false
	case out.Type == provider.ToolOutputText, out.Type == provider.ToolOutputErrorText:
		return true
	case out.Type != provider.ToolOutputContent:
		return false
	}
	for _, v := range out.Content {
		if v.Type != provider.ToolContentText && (v.Type != provider.ToolContentFile || v.Data == nil || !inlineImage(v.MediaType, *v.Data)) {
			return false
		}
	}
	return true
}

// inlineImage is an image whose bytes the request carries, which no protocol needs a beta or an
// uploaded file for; a file reference sets Anthropic's files beta, and a PDF its PDF beta.
func inlineImage(mediaType string, data provider.DataContent) bool {
	return strings.HasPrefix(mediaType, "image/") && data.IsData() && !data.IsURL() && !data.IsReference() && !data.IsText()
}

// apply takes the already encoded SDK body, saves new complete groups, and inserts the reused
// bytes before the SDK's fresh suffix. It runs before the existing HTTP retry loop. No JSON
// object is decoded and re-encoded; document order and every encoded group stay as the SDK wrote
// them. Responses and Chat Completions place the system message inside the same array, before
// history.
func (w *wirePrompt) apply(body []byte) (wireBody, error) {
	at, tail, ok := promptArray(body, w.field, w.shape != shapeTurns)
	if ok {
		learned := 0
		for i := w.shared; i < len(w.groups); i++ {
			g := &w.groups[i]
			start, end, ok := tail.take(g.items)
			if !ok {
				w.groups = w.groups[:i]
				break
			}
			g.json = body[start:end:end]
			learned += end - start
		}
		// When the new groups are most of the body, as on the call that first learns a long
		// history, the body itself is the cache: a copy beside it would hold the history twice
		// while the call sends. Otherwise keep only the groups' bytes, so the cache does not hold
		// each call's repeated system prompt, tools and newest message.
		if learned*4 < len(body)*3 {
			for i := w.shared; i < len(w.groups); i++ {
				w.groups[i].json = bytes.Clone(w.groups[i].json)
			}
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

func promptArray(body []byte, field string, leadingSystem bool) (int, arrayTail, bool) {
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
		if leadingSystem && d.PeekKind() == '{' {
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
