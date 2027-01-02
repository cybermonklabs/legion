package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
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
	spliced  int // texts of the newest Anthropic role run written here instead of the SDK (spliceNewest)
	// pieces are the texts given as pieces (Block.Pieces) that the newest message's provider
	// message holds a token in place of, under their tokens (textOf).
	pieces map[string][]string
}

type prefixKey struct {
	kind                               Kind
	model, system, baseURL, deployment string
}

// cachedMessage is a message and its provider message. byReference is set where the provider
// message holds tokens in place of texts given as pieces, as only the newest message's does.
type cachedMessage struct {
	message     Message
	wire        provider.Message
	compaction  []json.RawMessage
	byReference bool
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
// went among those it appended, as toProvider's. newest is the index of the request's newest
// message, the last of its Input, or -1 where it has no Input: on Anthropic, a user text of it
// given as pieces is left to the transport (textOf), and written out whole in every other message.
func (p *RequestPrefix) convert(out []provider.Message, msgs []Message, start, newest int, place bool, compaction *[]json.RawMessage) ([]provider.Message, []int, error) {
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
		byReference := j == newest && anthropicKind(p.key.kind) && m.Role == User &&
			slices.ContainsFunc(m.Blocks, func(b Block) bool { return b.Kind == TextBlock && len(b.Pieces) > 0 })
		if entry.message.Role == "" || !sameMessage(entry.message, m) || entry.byReference != byReference {
			var pieces map[string][]string
			if byReference {
				if p.pieces == nil {
					p.pieces = map[string][]string{}
				}
				pieces = p.pieces
			}
			var raw []json.RawMessage
			converted, err := providerMessage(m, p.key.kind, pieces, &raw)
			if err != nil {
				return nil, nil, fmt.Errorf("message %d: %w", i+1, err)
			}
			if entry.byReference {
				for _, part := range entry.wire.Content {
					delete(p.pieces, part.Text)
				}
			}
			*entry = cachedMessage{message: m, wire: converted, compaction: raw, byReference: byReference}
		}
		if place {
			at[i] = -1
		}
		*compaction = append(*compaction, entry.compaction...)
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
// call. A group encodeHistory wrote holds its long texts by reference: json holds the rest, and
// each text goes at its offset in json.
type wireGroup struct {
	end, items int
	json       []byte
	texts      []groupText
}

// groupText is a text of a group's message, which the group's bytes hold at at, size bytes
// encoded, but which json does not.
type groupText struct {
	at, size int
	text     string
}

func (g wireGroup) size() int {
	n := len(g.json)
	for _, t := range g.texts {
		n += t.size
	}
	return n
}

type wirePrompt struct {
	cache    *RequestPrefix
	field    string
	shape    promptShape
	messages []provider.Message
	groups   []wireGroup
	shared   int
	// newest is the first of the messages in the newest group, which the SDK encodes, or -1 where
	// a message before it is left to the SDK; texts are the newest group's texts spliceNewest
	// takes out of the SDK's prompt.
	newest int
	texts  []wireText
}

// callStreamModel keeps the request-body capture out of the live step. It
// applies an optional wire prefix after the SDK normalizes the prompt. pieces are the prefix's
// texts given as pieces (RequestPrefix.pieces).
type callStreamModel struct {
	provider.LanguageModel
	prompt    *wirePrompt
	transport *modelTransport
	skip      int
	pieces    map[string][]string
}

// DoStream sends opts, as the SDK calls it for each attempt, each time from the same prompt, so
// each attempt's request is the same.
func (m *callStreamModel) DoStream(ctx context.Context, opts provider.CallOptions) (*provider.StreamResult, error) {
	if m.prompt != nil {
		opts.Prompt = m.trim(opts.Prompt)
	}
	opts.Prompt = wholeTexts(opts.Prompt, m.pieces)
	result, err := m.LanguageModel.DoStream(ctx, opts)
	if result != nil {
		// Call exposes reply and usage, not the SDK's duplicate HTTP request.
		result.Request = nil
	}
	return result, err
}

// wholeTexts is prompt with the text written out whole in place of each token of a text given as
// pieces still in it, which spliceNewest did not take out: a copy where it holds one. The SDK
// then encodes the text as it would the same text given whole.
func wholeTexts(prompt []provider.Message, pieces map[string][]string) []provider.Message {
	if len(pieces) == 0 {
		return prompt
	}
	copied := false
	for i, m := range prompt {
		if m.Role != provider.RoleUser {
			continue
		}
		var content []provider.ContentPart
		for j, p := range m.Content {
			all, ok := pieces[p.Text]
			if p.Type != provider.ContentPartTypeText || !ok {
				continue
			}
			if content == nil {
				content = slices.Clone(m.Content)
			}
			content[j].Text = Block{Pieces: all}.wholeText()
		}
		if content == nil {
			continue
		}
		if !copied {
			prompt, copied = slices.Clone(prompt), true
		}
		prompt[i].Content = content
	}
	return prompt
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
	if m.skip > 0 && system == 1 {
		prompt = append([]provider.Message{prompt[0]}, prompt[1+m.skip:]...)
	} else if m.skip > 0 {
		prompt = prompt[m.skip:]
	}
	if m.prompt.shape == shapeTurns && m.prompt.newest >= 0 {
		prompt = m.prompt.spliceNewest(prompt, system+m.prompt.newest-m.skip)
	}
	return prompt
}

func (p *RequestPrefix) shares(i, start, end int, messages []provider.Message) bool {
	return i < len(p.groups) && p.groups[i].end == end &&
		slices.EqualFunc(p.messages[start:end], messages[start:end], func(a, b provider.Message) bool {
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
	if _, ok := independentItems(messages[len(messages)-1], shape); !ok {
		return nil, 0
	}
	w := &wirePrompt{cache: p, field: field, shape: shape, messages: messages, newest: -1}
	start := 0
	for start < len(messages) {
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
	w.newest = start
	if len(w.groups) == 0 && shape != shapeTurns {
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

// reusedCompactions counts the placeholders omitted from the SDK request. The Anthropic
// history writer leaves these parts to the SDK, so their cached groups already hold the
// restored provider JSON from prepareBody.
func (w *wirePrompt) reusedCompactions() int {
	n := 0
	for _, m := range w.messages[:w.reusedMessages()] {
		if m.Role != provider.RoleAssistant {
			continue
		}
		for _, part := range m.Content {
			if raw, ok := part.ProviderOptions["anthropic"].(provider.RawProviderOption); ok &&
				part.Type == provider.ContentPartTypeText && isCompactionJSON(raw.Raw) {
				n++
			}
		}
	}
	return n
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
				if b.Text == "" && len(b.ProviderOptions) == 0 {
					return 0, false
				}
			} else if reasoning && shape == shapeItems {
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
		if !tail.more() {
			w.groups = w.groups[:w.shared]
		}
	}
	if !ok {
		if w.shared > 0 || len(w.texts) > 0 {
			return wireBody{}, errors.New("agentloop: SDK request has no prompt array for its cached prefix")
		}
		return wireBody{body: body}, nil
	}
	if len(w.groups) > 0 {
		w.cache.messages, w.cache.groups = w.messages, w.groups
	}
	w.cache.reused += w.shared
	b := wireBody{body: body}
	if w.shared > 0 {
		if body[at] == ',' {
			at++
		}
		b.insertAt, b.groups = at, w.groups[:w.shared]
	}
	if err := w.spliceTexts(&b, at); err != nil {
		return wireBody{}, err
	}
	return b, nil
}

// wireText is one text of the newest group that spliceNewest took out of the SDK's prompt: the
// SDK writes placeholder in its place, at body[at:end] with its quotes, and the request carries
// there instead the text as the SDK writes it, size bytes: of its wireBody's spliced, or, for a
// text given as pieces, the pieces themselves, encoded as the transport reads them.
type wireText struct {
	placeholder, text string
	pieces            []string
	at, end, size     int
}

// wireTextBytes is the shortest text spliceNewest takes out of the SDK's prompt, and the shortest
// a group encodeHistory writes holds by reference.
const wireTextBytes = 4 << 10

// spliceNewest replaces each text of at least wireTextBytes, and each text given as pieces, in
// the newest group's user and tool messages, prompt[from:], with a placeholder unique to the call,
// in a copy of prompt, and returns the copy. The SDK then copies the placeholder through each level
// of its encoding instead of the text, and spliceTexts puts the text where the SDK wrote the
// placeholder. The adapter writes a user text and a text tool output as they are
// (convertUserContent, toolResultContent); an assistant text it may trim, so assistant messages
// stay whole.
func (w *wirePrompt) spliceNewest(prompt []provider.Message, from int) []provider.Message {
	w.texts = w.texts[:0]
	nonce := rand.Uint64()
	copied := false
	for i := from; i < len(prompt); i++ {
		m := prompt[i]
		var content []provider.ContentPart
		for j, p := range m.Content {
			var text string
			var pieces []string
			switch {
			case p.Type == provider.ContentPartTypeText && m.Role == provider.RoleUser && noOptions(p.ProviderOptions):
				text, pieces = p.Text, w.cache.pieces[p.Text]
			case p.Type == provider.ContentPartTypeToolResult && m.Role == provider.RoleTool && !p.ProviderExecuted &&
				noOptions(p.ProviderOptions) && p.Output != nil && noOptions(p.Output.ProviderOptions) &&
				(p.Output.Type == provider.ToolOutputText || p.Output.Type == provider.ToolOutputErrorText):
				text = p.Output.Text
			}
			if pieces != nil {
				text = ""
			} else if len(text) < wireTextBytes {
				continue
			}
			if content == nil {
				content = slices.Clone(m.Content)
			}
			// ASCII letters, digits and hyphens: the SDK writes it quoted and unescaped.
			placeholder := fmt.Sprintf("agentloop-text-%016x-%d", nonce, len(w.texts))
			if p.Type == provider.ContentPartTypeText {
				content[j].Text = placeholder
			} else {
				output := *p.Output
				output.Text = placeholder
				content[j].Output = &output
			}
			w.texts = append(w.texts, wireText{placeholder: placeholder, text: text, pieces: pieces})
		}
		if content == nil {
			continue
		}
		if !copied {
			prompt, copied = slices.Clone(prompt), true
		}
		prompt[i].Content = content
	}
	return prompt
}

// spliceTexts finds where the SDK wrote each placeholder, from the prompt array on, and encodes
// the texts given whole one after another into one buffer for b to carry there, sized beforehand
// with wireStringLen. Each such text's size is the bytes appendWireString wrote for it, so reopen
// slices each text where it was written even if the two ever disagreed, which would only grow
// the buffer. Only b holds the buffer: the wirePrompt lives as long as its call, through the
// reply, and b no longer than the request. A text given as pieces stays in its pieces, which
// the caller holds anyway: b carries them, and each reader encodes them as it reads.
func (w *wirePrompt) spliceTexts(b *wireBody, from int) error {
	if len(w.texts) == 0 {
		return nil
	}
	size := 0
	for i := range w.texts {
		t := &w.texts[i]
		at := bytes.Index(b.body[from:], []byte(t.placeholder))
		if at < 1 || from+at+len(t.placeholder) >= len(b.body) ||
			b.body[from+at-1] != '"' || b.body[from+at+len(t.placeholder)] != '"' {
			return errors.New("agentloop: the SDK request does not hold a text it was to carry")
		}
		t.at, t.end = from+at-1, from+at+len(t.placeholder)+1
		if t.pieces != nil {
			t.size = 2
			for _, piece := range t.pieces {
				t.size += wireStringLen(piece) - 2
			}
			continue
		}
		size += wireStringLen(t.text)
	}
	slices.SortFunc(w.texts, func(a, b wireText) int { return a.at - b.at })
	if size > 0 {
		b.spliced = make([]byte, 0, size)
	}
	for i := range w.texts {
		t := &w.texts[i]
		if t.pieces != nil {
			continue
		}
		written := len(b.spliced)
		b.spliced = appendWireString(b.spliced, t.text)
		t.size = len(b.spliced) - written
	}
	b.texts = w.texts
	w.cache.spliced += len(w.texts)
	return nil
}

// wireBody lends already encoded bytes to each reader, including a transport retry: the SDK's
// body, with the cached groups inserted at insertAt and each spliced text in place of its
// placeholder, the texts given whole one after another in spliced. The SDK's envelope, the
// cached groups and the texts are never written through it.
type wireBody struct {
	body     []byte
	insertAt int
	groups   []wireGroup
	texts    []wireText
	spliced  []byte
}

func (b wireBody) size() int64 {
	size := int64(len(b.body) + len(b.spliced))
	for _, group := range b.groups {
		size += int64(group.size()) + 1
	}
	for _, t := range b.texts {
		size -= int64(t.end - t.at)
		if t.pieces != nil {
			size += int64(t.size)
		}
	}
	return size
}

var (
	wireComma = []byte{','}
	wireQuote = []byte{'"'}
)

func (b wireBody) reopen() (io.ReadCloser, error) {
	if len(b.groups) == 0 && len(b.texts) == 0 {
		return io.NopCloser(bytes.NewReader(b.body)), nil
	}
	count := 2 + 2*len(b.texts)
	for _, t := range b.texts {
		if t.pieces != nil {
			count += 1 + len(t.pieces)
		}
	}
	for _, group := range b.groups {
		count += 2 + 4*len(group.texts)
	}
	parts := make([]wirePart, 0, count)
	parts = append(parts, wirePart{b: b.body[:b.insertAt]})
	for _, group := range b.groups {
		at := 0
		for _, t := range group.texts {
			parts = append(parts, wirePart{b: group.json[at:t.at]}, wirePart{b: wireQuote}, wirePart{text: t.text}, wirePart{b: wireQuote})
			at = t.at
		}
		parts = append(parts, wirePart{b: group.json[at:]}, wirePart{b: wireComma})
	}
	at, spliced := b.insertAt, b.spliced
	for _, t := range b.texts {
		parts = append(parts, wirePart{b: b.body[at:t.at]})
		if t.pieces != nil {
			parts = append(parts, wirePart{b: wireQuote})
			for _, piece := range t.pieces {
				parts = append(parts, wirePart{text: piece})
			}
			parts = append(parts, wirePart{b: wireQuote})
		} else {
			parts = append(parts, wirePart{b: spliced[:t.size:t.size]})
			spliced = spliced[t.size:]
		}
		at = t.end
	}
	return io.NopCloser(&wireReader{parts: append(parts, wirePart{b: b.body[at:]})}), nil
}

// wirePart is bytes to send as they are, or, where b is empty, a text to send encoded as the SDK
// writes a string between its quotes.
type wirePart struct {
	b    []byte
	text string
}

// wireReader reads its parts one after another. It encodes a text as it reads it, straight into
// the reader's buffer, so the request never holds a text's encoding whole.
type wireReader struct {
	parts []wirePart
}

func (r *wireReader) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) && len(r.parts) > 0 {
		part := &r.parts[0]
		switch {
		case len(part.b) > 0:
			size := copy(p[n:], part.b)
			n += size
			part.b = part.b[size:]
		case part.text != "":
			size, used := putWireText(p[n:], part.text)
			if size == 0 && n > 0 {
				return n, nil
			}
			if size == 0 {
				// p cannot hold the next character's encoding: it is sent from a part of its own.
				var esc [6]byte
				size, used = putWireText(esc[:], part.text)
				part.text = part.text[used:]
				r.parts = slices.Insert(r.parts, 0, wirePart{b: slices.Clone(esc[:size])})
				continue
			}
			n += size
			part.text = part.text[used:]
		}
		if len(part.b) == 0 && part.text == "" {
			r.parts = r.parts[1:]
		}
	}
	if len(r.parts) == 0 {
		return n, io.EOF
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
