package clikit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

// Output stores a command's output format flags.
type Output struct {
	JSON   bool
	Fields string
}

// AddOutputFlags adds --json and --fields to a result command.
func AddOutputFlags(cmd *cobra.Command) *Output {
	var out Output
	cmd.Flags().BoolVar(&out.JSON, "json", false, "Print JSON")
	cmd.Flags().StringVar(&out.Fields, "fields", "", "Select comma-separated field names or JSON Pointers")
	return &out
}

// ValidateFields refuses any selection that the schema does not declare. A schema entry is a
// field name or a JSON Pointer to a nested field, in which the token "-" stands for any index of
// an array. A selected name must be a declared name; a selected pointer must match a declared
// pointer token by token, or be the one-token pointer of a declared name.
func ValidateFields(selection string, schema []string) error {
	if selection == "" {
		return nil
	}
	for index, field := range strings.Split(selection, ",") {
		if !declaredField(field, schema) {
			return Usage(fmt.Sprintf("--fields selection %d is not in the output schema. Available fields: %s", index+1, strings.Join(schema, ", ")))
		}
	}
	return nil
}

func declaredField(field string, schema []string) bool {
	if !strings.HasPrefix(field, "/") {
		return slices.Contains(schema, field)
	}
	selected, ok := pointerTokens(field)
	if !ok {
		return false
	}
	for _, entry := range schema {
		declared := []string{entry}
		if strings.HasPrefix(entry, "/") {
			if declared, ok = pointerTokens(entry); !ok {
				continue
			}
		}
		if slices.EqualFunc(selected, declared, func(token, want string) bool {
			if want == "-" {
				return arrayIndex(token)
			}
			return token == want
		}) {
			return true
		}
	}
	return false
}

func pointerTokens(pointer string) ([]string, bool) {
	tokens := strings.Split(pointer[1:], "/")
	for i, token := range tokens {
		decoded, ok := decodePointerToken(token)
		if !ok {
			return nil, false
		}
		tokens[i] = decoded
	}
	return tokens, true
}

func arrayIndex(token string) bool {
	index, err := strconv.Atoi(token)
	return err == nil && index >= 0 && strconv.Itoa(index) == token
}

// Write emits a successful result. With --json and no selection it writes body byte for byte.
// With --fields it projects an object or the rows of a list. A list envelope keeps its other members.
// The caller supplies text for the command's ordinary human-readable output.
func (o Output) Write(w io.Writer, kind Kind, body []byte, text string) error {
	if o.Fields == "" {
		if o.JSON {
			_, err := w.Write(body)
			return err
		}
		_, err := io.WriteString(w, text)
		return err
	}
	selection := strings.Split(o.Fields, ",")
	var rows []json.RawMessage
	var envelope map[string]json.RawMessage
	if kind == List {
		items := json.RawMessage(body)
		if bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
			if err := json.Unmarshal(body, &envelope); err != nil {
				return err
			}
			items = envelope["items"]
		}
		if err := json.Unmarshal(items, &rows); err != nil {
			return err
		}
	} else {
		rows = []json.RawMessage{body}
	}
	objects := make([]map[string]json.RawMessage, 0, len(rows))
	var rendered strings.Builder
	for _, row := range rows {
		object := make(map[string]json.RawMessage, len(selection))
		for _, field := range selection {
			value := fieldValue(row, field)
			object[field] = value
			if !o.JSON {
				if len(selection) > 1 {
					rendered.WriteString(field + ": ")
				}
				fmt.Fprintln(&rendered, fieldText(value))
			}
		}
		objects = append(objects, object)
	}
	if !o.JSON {
		_, err := io.WriteString(w, rendered.String())
		return err
	}
	encoder := json.NewEncoder(w)
	switch {
	case kind != List:
		return encoder.Encode(objects[0])
	case envelope == nil:
		return encoder.Encode(objects)
	default:
		items, err := json.Marshal(objects)
		if err != nil {
			return err
		}
		envelope["items"] = items
		return encoder.Encode(envelope)
	}
}

func decodePointerToken(token string) (string, bool) {
	for i := 0; i < len(token); i++ {
		if token[i] == '~' {
			i++
			if i == len(token) || token[i] != '0' && token[i] != '1' {
				return "", false
			}
		}
	}
	return strings.NewReplacer("~1", "/", "~0", "~").Replace(token), true
}

func fieldValue(row json.RawMessage, field string) json.RawMessage {
	tokens := []string{field}
	if strings.HasPrefix(field, "/") {
		tokens = strings.Split(field[1:], "/")
		for i, token := range tokens {
			tokens[i], _ = decodePointerToken(token)
		}
	}
	for _, token := range tokens {
		row = bytes.TrimSpace(row)
		if len(row) == 0 {
			return nil
		}
		switch row[0] {
		case '{':
			var object map[string]json.RawMessage
			_ = json.Unmarshal(row, &object)
			row = object[token]
		case '[':
			if !arrayIndex(token) {
				return nil
			}
			index, _ := strconv.Atoi(token)
			var values []json.RawMessage
			if json.Unmarshal(row, &values) != nil || index >= len(values) {
				return nil
			}
			row = values[index]
		default:
			return nil
		}
	}
	return row
}

func fieldText(raw json.RawMessage) string {
	switch {
	case len(raw) == 0 || bytes.Equal(raw, []byte("null")):
		return ""
	case raw[0] == '"':
		var text string
		_ = json.Unmarshal(raw, &text)
		return text
	default:
		return string(raw)
	}
}
