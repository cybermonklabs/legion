package compact

import (
	"bytes"
	"encoding/json"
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
	dec := json.NewDecoder(strings.NewReader(args))
	if first, err := dec.Token(); err != nil || first != json.Delim('{') {
		call.WriteString(runePrefix(args, argumentChars))
	} else {
		call.WriteByte('{')
		sep := ""
		for dec.More() && utf8.RuneCountInString(call.String()) < toolLineChars {
			key, err := dec.Token()
			if err != nil {
				break
			}
			var value json.RawMessage
			if err := dec.Decode(&value); err != nil {
				break
			}
			quotedKey := snapJSONText(runePrefix(key.(string), toolLineChars))
			call.WriteString(sep)
			call.Write(quotedKey)
			call.WriteByte(':')
			if value[0] == '"' {
				var text string
				_ = json.Unmarshal(value, &text)
				call.Write(snapJSONText(runePrefix(text, argumentChars)))
			} else {
				call.WriteString(runePrefix(string(value), argumentChars))
			}
			sep = ","
		}
		call.WriteByte('}')
	}
	call.WriteByte(')')
	return runePrefix(call.String(), toolLineChars)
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
	out.WriteString(stripEscapes(bounded.String()[split:]))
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
