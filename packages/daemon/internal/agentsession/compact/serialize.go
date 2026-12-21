package compact

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

const (
	argumentChars  = 500
	toolLineChars  = 2000
	toolResultHead = toolLineChars * 3 / 5
)

func serializeSnapcompact(items []event.Item, frame func(item, offset int, url string) bool) string {
	var out strings.Builder
	for i, item := range items {
		switch item.Type {
		case event.ItemMessage:
			out.WriteString(string(item.Role))
			out.WriteString(": ")
			for _, p := range item.Content {
				if frame != nil && p.Type == "input_image" && frame(i, out.Len(), p.ImageURL) {
					continue
				}
				out.WriteString(transcriptPart(p))
			}
		case event.ItemFunctionCall:
			out.WriteString("assistant: ")
			out.WriteString(snapToolCall(item.Name, item.Arguments))
		case event.ItemFunctionCallOutput:
			out.WriteString("tool: ")
			writeToolOutput(&out, item.Output)
		default:
			continue
		}
		out.WriteByte('\n')
	}
	return out.String()
}

func transcriptPart(p event.Part) string {
	if p.Text != "" {
		return p.Text
	}
	if p.Refusal != "" {
		return p.Refusal
	}
	switch p.Type {
	case "input_image":
		return "[image]"
	case "input_file":
		return "[file]"
	default:
		return ""
	}
}

func snapToolCall(name, args string) string {
	var call strings.Builder
	call.WriteString(runePrefix(name, toolLineChars))
	call.WriteByte('(')
	cut := false
	if !strings.HasPrefix(strings.TrimSpace(args), "{") || !json.Valid([]byte(args)) {
		call.WriteString(markedPrefix(args, argumentChars))
	} else {
		dec := json.NewDecoder(strings.NewReader(args))
		_, _ = dec.Token() // json.Valid and the opening brace establish the object.
		call.WriteByte('{')
		sep := ""
		for dec.More() && utf8.RuneCountInString(call.String()) < toolLineChars {
			key, _ := dec.Token()
			var value json.RawMessage
			_ = dec.Decode(&value)
			quotedKey := snapJSONText(markedPrefix(key.(string), toolLineChars))
			call.WriteString(sep)
			call.Write(quotedKey)
			call.WriteByte(':')
			if value[0] == '"' {
				var text string
				_ = json.Unmarshal(value, &text)
				call.Write(snapJSONText(markedPrefix(text, argumentChars)))
			} else {
				call.WriteString(markedPrefix(string(value), argumentChars))
			}
			sep = ","
		}
		cut = dec.More()
		call.WriteByte('}')
	}
	call.WriteByte(')')
	text := call.String()
	prefix := runePrefix(text, toolLineChars)
	if cut || len(prefix) < len(text) {
		return prefix + " [...call cut...]"
	}
	return text
}

func snapJSONText(s string) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})
}

func writeToolOutput(out *strings.Builder, parts event.Parts) {
	n := 0
	for _, part := range parts {
		n += utf8.RuneCountInString(transcriptPart(part))
	}
	if n <= toolLineChars {
		for _, part := range parts {
			out.WriteString(transcriptPart(part))
		}
		return
	}
	// The removed middle can cut an escape in half. Strip each edge before
	// joining them so a byte from the tail cannot complete a cut escape.
	var bounded strings.Builder
	head, skip, split := toolResultHead, n-toolLineChars, 0
	for _, part := range parts {
		text := transcriptPart(part)
		if head > 0 {
			prefix := runePrefix(text, head)
			bounded.WriteString(prefix)
			head -= utf8.RuneCountInString(prefix)
			split = bounded.Len()
			text = text[len(prefix):]
		}
		if skip > 0 {
			prefix := runePrefix(text, skip)
			skip -= utf8.RuneCountInString(prefix)
			text = text[len(prefix):]
		}
		bounded.WriteString(text)
	}
	out.WriteString(stripEscapes(bounded.String()[:split]))
	out.WriteString(cutMark(n - toolLineChars))
	out.WriteString(stripEscapes(bounded.String()[split:]))
}

func cutMark(n int) string { return fmt.Sprintf(" [...%d characters cut...] ", n) }

func markedPrefix(text string, maxChars int) string {
	if prefix := runePrefix(text, maxChars); len(prefix) < len(text) {
		return prefix + cutMark(utf8.RuneCountInString(text[len(prefix):]))
	}
	return text
}

func runePrefix(text string, n int) string {
	if n >= len(text) {
		return text
	}
	for i := range text {
		if n == 0 {
			return text[:i]
		}
		n--
	}
	return text
}
