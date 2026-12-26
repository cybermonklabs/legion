package agentloop

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"

	"github.com/grafana/ai-sdk/provider"
)

type wireWriter struct {
	n      int
	buf    []byte
	write  bool
	inputs [][]byte
	input  int
	texts  []groupText
}

func isCacheMark(o provider.ProviderOptions) bool {
	return len(o) == 1 && o["anthropic"] == anthropicSDK().CacheMark()
}

const maxCacheMarks = 4

func cacheMarks(messages []provider.Message) int {
	n := 0
	for _, m := range messages {
		if anthropicSDK().IsCacheMark(m.ProviderOptions["anthropic"]) {
			n++
		}
	}
	return n
}

const wireCacheControl = `,"cache_control":{"type":"ephemeral"}`

func (w *wireWriter) raw(s string) {
	if w.write {
		w.buf = append(w.buf, s...)
	} else {
		w.n += len(s)
	}
}

func (w *wireWriter) bytes(b []byte) {
	if w.write {
		w.buf = append(w.buf, b...)
	} else {
		w.n += len(b)
	}
}

func (w *wireWriter) str(s string) {
	switch {
	case len(s) >= wireTextBytes:
		if w.write {
			w.texts = append(w.texts, groupText{at: len(w.buf), size: wireStringLen(s), text: s})
		}
	case w.write:
		w.buf = appendWireString(w.buf, s)
	default:
		w.n += wireStringLen(s)
	}
}

const wireHex = "0123456789abcdef"

func wireSafe(b byte) bool {
	return b >= 0x20 && b != '"' && b != '\\' && b != '<' && b != '>' && b != '&'
}

func appendWireString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			if wireSafe(b) {
				i++
				continue
			}
			dst = appendByteEscape(append(dst, s[start:i]...), b)
			i++
			start = i
			continue
		}
		c, size := utf8.DecodeRuneInString(s[i:])
		if wireEscapes(c, size) {
			dst = appendRuneEscape(append(dst, s[start:i]...), c)
			start = i + size
		}
		i += size
	}
	dst = append(dst, s[start:]...)
	return append(dst, '"')
}

func appendByteEscape(dst []byte, b byte) []byte {
	switch b {
	case '\\', '"':
		return append(dst, '\\', b)
	case '\b':
		return append(dst, '\\', 'b')
	case '\f':
		return append(dst, '\\', 'f')
	case '\n':
		return append(dst, '\\', 'n')
	case '\r':
		return append(dst, '\\', 'r')
	case '\t':
		return append(dst, '\\', 't')
	}
	return append(dst, '\\', 'u', '0', '0', wireHex[b>>4], wireHex[b&0xF])
}

func wireEscapes(c rune, size int) bool {
	return c == utf8.RuneError && size == 1 || c == '\u2028' || c == '\u2029'
}

func appendRuneEscape(dst []byte, c rune) []byte {
	if c == utf8.RuneError {
		return append(dst, `\ufffd`...)
	}
	return append(dst, '\\', 'u', '2', '0', '2', wireHex[c&0xF])
}

func wireStringLen(s string) int {
	n := 2
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			switch {
			case wireSafe(b):
				n++
			case b == '\\', b == '"', b == '\b', b == '\f', b == '\n', b == '\r', b == '\t':
				n += 2
			default:
				n += 6
			}
			i++
			continue
		}
		c, size := utf8.DecodeRuneInString(s[i:])
		if wireEscapes(c, size) {
			n += 6
		} else {
			n += size
		}
		i += size
	}
	return n
}

func putWireText(dst []byte, s string) (n, used int) {
	var esc [6]byte
	for used < len(s) && n < len(dst) {
		b, size := s[used], 1
		var enc []byte
		switch {
		case b < utf8.RuneSelf && wireSafe(b):
			end := used + 1
			for end < len(s) && end-used < len(dst)-n && s[end] < utf8.RuneSelf && wireSafe(s[end]) {
				end++
			}
			n += copy(dst[n:], s[used:end])
			used = end
			continue
		case b < utf8.RuneSelf:
			enc = appendByteEscape(esc[:0], b)
		default:
			var c rune
			c, size = utf8.DecodeRuneInString(s[used:])
			if wireEscapes(c, size) {
				enc = appendRuneEscape(esc[:0], c)
			} else {
				enc = append(esc[:0], s[used:used+size]...)
			}
		}
		if len(enc) > len(dst)-n {
			return n, used
		}
		n += copy(dst[n:], enc)
		used += size
	}
	return n, used
}

func noOptions(o provider.ProviderOptions) bool { return len(o) == 0 }

func reasoningRaw(o provider.ProviderOptions) (json.RawMessage, bool) {
	switch len(o) {
	case 0:
		return nil, true
	case 1:
		raw, ok := o["anthropic"].(provider.RawProviderOption)
		return raw.Raw, ok
	}
	return nil, false
}

func reasoningData(raw json.RawMessage) (signature, redacted *string) {
	if raw == nil {
		return nil, nil
	}
	var s struct {
		Signature *string `json:"signature"`
	}
	if json.Unmarshal(raw, &s) == nil {
		signature = s.Signature
	}
	var r struct {
		RedactedData *string `json:"redactedData"`
	}
	if json.Unmarshal(raw, &r) == nil {
		redacted = r.RedactedData
	}
	return signature, redacted
}

func toolInput(in json.RawMessage) ([]byte, bool) {
	if len(in) == 0 {
		return []byte(`{}`), true
	}
	var value any
	if json.Unmarshal(in, &value) != nil {
		return nil, false
	}
	if _, ok := value.(map[string]any); !ok {
		return nil, false
	}
	var compact, escaped bytes.Buffer
	compact.Grow(len(in))
	if json.Compact(&compact, in) != nil {
		return nil, false
	}
	escaped.Grow(compact.Len())
	json.HTMLEscape(&escaped, compact.Bytes())
	return escaped.Bytes(), true
}

func (w *wireWriter) anthropicRun(msgs []provider.Message) bool {
	if len(msgs) == 0 {
		return false
	}
	assistant := msgs[0].Role == provider.RoleAssistant
	for _, m := range msgs {
		if !(noOptions(m.ProviderOptions) || isCacheMark(m.ProviderOptions)) || (m.Role == provider.RoleAssistant) != assistant {
			return false
		}
		switch m.Role {
		case provider.RoleUser, provider.RoleTool, provider.RoleAssistant:
		default:
			return false
		}
	}
	if !w.write && !w.supported(msgs) {
		return false
	}
	w.raw(`{"content":[`)
	blocks := 0
	sep := func() {
		if blocks > 0 {
			w.raw(",")
		}
		blocks++
	}
	type toolUse struct {
		part  provider.ContentPart
		cache bool
	}
	var pending []toolUse
	flush := func() {
		for _, u := range pending {
			sep()
			w.raw(`{"id":`)
			w.str(u.part.ToolCallID)
			w.raw(`,"input":`)
			w.bytes(w.inputs[w.input])
			w.input++
			w.raw(`,"name":`)
			w.str(u.part.ToolName)
			if u.cache {
				w.raw(wireCacheControl)
			}
			w.raw(`,"type":"tool_use"}`)
		}
		pending = pending[:0]
	}
	for _, m := range msgs {
		marked := isCacheMark(m.ProviderOptions)
		for i, p := range m.Content {
			cache := marked && i == len(m.Content)-1
			switch p.Type {
			case provider.ContentPartTypeText:
				sep()
				w.raw(`{"text":`)
				w.str(p.Text)
				if cache {
					w.raw(wireCacheControl)
				}
				w.raw(`,"type":"text"}`)
			case provider.ContentPartTypeToolResult:
				sep()
				w.raw(`{"tool_use_id":`)
				w.str(p.ToolCallID)
				if p.Output.Type == provider.ToolOutputErrorText {
					w.raw(`,"is_error":true`)
				}
				if cache {
					w.raw(wireCacheControl)
				}
				w.raw(`,"content":[{"text":`)
				w.str(p.Output.Text)
				w.raw(`,"type":"text"}],"type":"tool_result"}`)
			case provider.ContentPartTypeToolCall:
				pending = append(pending, toolUse{part: p, cache: cache})
			case provider.ContentPartTypeReasoning:
				raw, _ := reasoningRaw(p.ProviderOptions)
				signature, redacted := reasoningData(raw)
				switch {
				case signature != nil:
					flush()
					sep()
					w.raw(`{"signature":`)
					w.str(*signature)
					w.raw(`,"thinking":`)
					w.str(p.Text)
					w.raw(`,"type":"thinking"}`)
				case redacted != nil:
					flush()
					sep()
					w.raw(`{"data":`)
					w.str(*redacted)
					w.raw(`,"type":"redacted_thinking"}`)
				case p.Text != "":
					flush()
					sep()
					w.raw(`{"signature":"","thinking":`)
					w.str(p.Text)
					w.raw(`,"type":"thinking"}`)
				}
			}
		}
	}
	flush()
	if assistant {
		w.raw(`],"role":"assistant"}`)
	} else {
		w.raw(`],"role":"user"}`)
	}
	return blocks > 0
}

func (w *wireWriter) supported(msgs []provider.Message) bool {
	blocks := 0
	for _, m := range msgs {
		for _, p := range m.Content {
			switch {
			case p.Type == provider.ContentPartTypeText && m.Role != provider.RoleTool && noOptions(p.ProviderOptions):
			case p.Type == provider.ContentPartTypeToolResult && m.Role == provider.RoleTool && !p.ProviderExecuted &&
				noOptions(p.ProviderOptions) && p.Output != nil && noOptions(p.Output.ProviderOptions) &&
				(p.Output.Type == provider.ToolOutputText || p.Output.Type == provider.ToolOutputErrorText):
			case p.Type == provider.ContentPartTypeToolCall && m.Role == provider.RoleAssistant && !p.ProviderExecuted &&
				noOptions(p.ProviderOptions):
				in, ok := toolInput(p.Input)
				if !ok {
					return false
				}
				w.inputs = append(w.inputs, in)
			case p.Type == provider.ContentPartTypeReasoning && m.Role == provider.RoleAssistant:
				raw, ok := reasoningRaw(p.ProviderOptions)
				if !ok {
					return false
				}
				if raw == nil && p.Text == "" {
					continue
				}
			default:
				return false
			}
			blocks++
		}
	}
	return blocks > 0
}

func (w *wirePrompt) encodeHistory() {
	var sizing wireWriter
	var sizes []int
	start, stop := w.reusedMessages(), w.shared
	for stop < len(w.groups) {
		sizing.n = 0
		if !sizing.anthropicRun(w.messages[start:w.groups[stop].end]) {
			break
		}
		sizes = append(sizes, sizing.n)
		start = w.groups[stop].end
		stop++
	}
	if stop == w.shared {
		return
	}
	out := wireWriter{write: true, inputs: sizing.inputs}
	start = w.reusedMessages()
	for i := w.shared; i < stop; i++ {
		out.buf, out.texts = make([]byte, 0, sizes[i-w.shared]), nil
		out.anthropicRun(w.messages[start:w.groups[i].end])
		g := &w.groups[i]
		g.json, g.texts = out.buf, out.texts
		start = g.end
	}
	w.cache.encoded += stop - w.shared
	w.shared = stop
}
