package agentloop

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"

	"github.com/grafana/ai-sdk/provider"
)

// The history of an Anthropic request, encoded here instead of by the SDK. The SDK marshals each
// parameter level into a buffer of its own and copies it into its parent's, so a cold request
// of N bytes allocated about 8 N in the SDK alone (A40-outside). A role run of history is
// written here into one buffer of exactly its size, less its long texts, which the messages
// already hold and the transport encodes as it reads the request (A48), and spliced into the
// SDK's request as a cached wire group; the SDK encodes only what follows it. The bytes are the
// ones the Grafana adapter (providers/anthropic v0.1.0-alpha.3, convert_request.go) and
// anthropic-sdk-go v1.84.0 write for the same messages: a run holding anything outside the cases
// below is left to the SDK, so a case is added here only with a byte-for-byte test against the
// SDK (TestAnthropicHistoryIsTheSDKsBytes).

// wireWriter counts the bytes a run encodes to, or writes them. A text of at least wireTextBytes
// it neither counts nor writes: written, it notes where the text goes, and the request encodes the
// text there as the transport reads it (wireReader), from the string the message already holds.
type wireWriter struct {
	n      int
	buf    []byte
	write  bool
	inputs [][]byte // each tool call's input, compacted and escaped once, in order
	input  int
	texts  []groupText
}

// isCacheMark reports options that are exactly agentloop's cache mark on a message (markCache).
// The adapter writes it as cache_control on the message's last part, where that part can carry one.
func isCacheMark(o provider.ProviderOptions) bool {
	return len(o) == 1 && o["anthropic"] == anthropicSDK().CacheMark()
}

// maxCacheMarks is how many cache_control marks the Anthropic adapter keeps in one request,
// Anthropic's limit (cache_control.go maxCacheBreakpoints); it drops each mark after them.
const maxCacheMarks = 4

// cacheMarks counts the messages that carry agentloop's cache mark (markCache), with or without
// other options. The adapter counts a message's mark only where its last part can carry one, so
// this count is never below the adapter's.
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

// str writes s as the SDK's encoder quotes a string: HTML characters, U+2028 and U+2029 escaped,
// and each invalid UTF-8 byte as \ufffd (internal/encoding/json/encode.go appendString).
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

// wireSafe reports an ASCII byte the encoder writes unescaped with HTML escaping on.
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

// appendByteEscape appends the escape the encoder writes for an ASCII byte wireSafe rejects.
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

// wireEscapes reports a character of size bytes, at or above utf8.RuneSelf, that the encoder
// escapes: an invalid byte, and U+2028 and U+2029.
func wireEscapes(c rune, size int) bool {
	return c == utf8.RuneError && size == 1 || c == '\u2028' || c == '\u2029'
}

// appendRuneEscape appends the escape of a character wireEscapes reports: \ufffd for an invalid
// byte.
func appendRuneEscape(dst []byte, c rune) []byte {
	if c == utf8.RuneError {
		return append(dst, `\ufffd`...)
	}
	return append(dst, '\\', 'u', '2', '0', '2', wireHex[c&0xF])
}

// wireStringLen is len(appendWireString(nil, s)).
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

// putWireText writes into dst as much of s, encoded as appendWireString writes it between its
// quotes, as fits whole: it stops before a character whose encoding does not fit. It reports the
// bytes it wrote and how many bytes of s they encode, which end at a character's start, so the
// rest of s encodes on its own to the rest of the encoding.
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

// noOptions reports options that change nothing the adapter writes for a text, tool call or tool
// result part: none at all.
func noOptions(o provider.ProviderOptions) bool { return len(o) == 0 }

// anthropicRaw is the raw anthropic option of a reasoning part, the only option the adapter reads
// from it; false where the part has any other option.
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

// reasoningData is the signature and the redacted payload the adapter reads from a reasoning
// part's raw anthropic option, each read on its own as extractSignature and extractRedactedData do.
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

// toolInput is the input the adapter hands the SDK (toAnthropicToolInput), as the SDK writes a
// json.RawMessage: compacted, with HTML characters, U+2028 and U+2029 escaped. False for an input
// the adapter rewrites: one that json.Unmarshal cannot decode into a Go value, such as a number
// past float64's range, which json.Valid passes, and anything but a JSON object. The decode is
// the adapter's own, which the SDK's path makes for every tool call too.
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

// anthropicRun writes one wire message: a run of user and tool messages, or of assistant
// messages. It reports false, having written nothing, for a run it leaves to the SDK.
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
	// The adapter moves each tool_use block after the blocks that follow it, up to the next
	// thinking block (moveToolUseBlocksToEnd).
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
			// The adapter puts a message's cache mark on its last part (resolveCacheControl).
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

// supported reports a run made only of the parts this file encodes, and readies each tool call's
// input. It also requires the run to write at least one block: the adapter writes no message
// for an assistant run without blocks, and a user message without content differently.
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

// encodeHistory writes each new Anthropic role run that follows the shared groups, as far as
// every run is one this file encodes, each into a buffer of exactly its size, and makes those
// runs shared: the SDK then encodes only the messages after them. A buffer holds no long text
// (wireWriter): its group notes where each goes, and the messages it is built from keep them.
//
// A buffer of its own per run: the next call encodes again a run whose cache mark moved while it
// reuses the runs before it, so one buffer for all of a call's runs would keep each dropped run's
// bytes alive behind the runs the cache still holds, for the rest of the window.
//
// A run writes each cache mark it holds: prepare reuses and encodes nothing for a request that
// holds more marks than the adapter keeps, so the adapter keeps every one.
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
