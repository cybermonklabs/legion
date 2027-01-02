package agentloop

import (
	"bytes"
	"context"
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
	encoded  int
	spliced  int
	pieces   map[string][]string
}

type prefixKey struct {
	kind                               Kind
	model, system, baseURL, deployment string
}

type cachedMessage struct {
	message     Message
	wire        provider.Message
	byReference bool
}

type promptShape uint8

const (
	shapeTurns promptShape = iota
	shapeItems
	shapeMessages
)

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

func (p *RequestPrefix) convert(out []provider.Message, msgs []Message, start, newest int, place bool) ([]provider.Message, []int, error) {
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
			converted, err := providerMessage(m, p.key.kind, pieces)
			if err != nil {
				return nil, nil, fmt.Errorf("message %d: %w", i+1, err)
			}
			if entry.byReference {
				for _, part := range entry.wire.Content {
					delete(p.pieces, part.Text)
				}
			}
			*entry = cachedMessage{message: m, wire: converted, byReference: byReference}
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

type wireGroup struct {
	end, items int
	json       []byte
	texts      []groupText
}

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
	newest   int
	texts    []wireText
}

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
		result.Request = nil
	}
	return result, err
}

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

func inlineImage(mediaType string, data provider.DataContent) bool {
	return strings.HasPrefix(mediaType, "image/") && data.IsData() && !data.IsURL() && !data.IsReference() && !data.IsText()
}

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

type wireText struct {
	placeholder, text string
	pieces            []string
	at, end, size     int
}

const wireTextBytes = 4 << 10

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

type wirePart struct {
	b    []byte
	text string
}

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
