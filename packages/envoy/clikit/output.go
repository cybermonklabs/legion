package clikit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

// Output stores a command's output format flags. Cut, when set, cuts long text output for a host
// that caps what it reads. Color makes the labels of several selected fields bold in text.
type Output struct {
	JSON   bool
	Fields string
	Cut    *TextCut
	Color  bool
}

// HostTextLimit is the most characters of text output that a host which caps what it reads,
// such as Claude Code or Codex, takes whole.
const HostTextLimit = 25000

// TextCut cuts text output longer than Limit characters when Capped reports a host that caps
// what it reads. The output keeps the start of the text and ends with a line that names a new
// file in Dir that holds the rest of the text byte for byte; when the file cannot be written, the
// line says why. With a Limit longer than that line, the whole output is at most Limit
// characters. JSON output is never cut.
type TextCut struct {
	Limit  int
	Dir    string
	Capped func() bool
}

// SpillIndexName is the file in a TextCut's Dir that lists each file the cut wrote there, one
// SpillIndexLine of JSON on each line.
const SpillIndexName = "index.jsonl"

// SpillIndexVersion is the version of SpillIndexLine, which each line of the spill index names in
// its v field.
const SpillIndexVersion = 1

// SpillIndexLine declares one line of the spill index; TextCut is its one writer. V is
// SpillIndexVersion, File is the name of the spill file in the index's directory, Limit is the
// number of characters the printed output kept, and Bytes is the size of the rest that the file
// holds.
type SpillIndexLine struct {
	V     int    `json:"v"`
	File  string `json:"file"`
	Limit int    `json:"limit"`
	Bytes int    `json:"bytes"`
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
		return o.writeText(w, text)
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
				if label := field + ":"; len(selection) > 1 && o.Color {
					rendered.WriteString(bold(label) + " ")
				} else if len(selection) > 1 {
					rendered.WriteString(label + " ")
				}
				fmt.Fprintln(&rendered, fieldText(value))
			}
		}
		objects = append(objects, object)
	}
	if !o.JSON {
		return o.writeText(w, rendered.String())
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

func (o Output) writeText(w io.Writer, text string) error {
	if o.Cut != nil {
		text = o.Cut.apply(text)
	}
	_, err := io.WriteString(w, text)
	return err
}

func (c *TextCut) apply(text string) string {
	if utf8.RuneCountInString(text) <= c.Limit || c.Capped == nil || !c.Capped() {
		return text
	}
	start := func(note string) (string, string) {
		keep := max(c.Limit-utf8.RuneCountInString(note)-1, 0)
		at := 0
		for range keep {
			_, size := utf8.DecodeRuneInString(text[at:])
			at += size
		}
		return text[:at] + "\n" + note, text[at:]
	}
	unsaved := func(err error) string {
		out, _ := start(fmt.Sprintf("[The answer is longer than %d characters, and the rest could not be saved: %v]\n", c.Limit, err))
		return out
	}
	file, err := c.create()
	if err != nil {
		return unsaved(err)
	}
	out, rest := start(fmt.Sprintf("[The answer is longer than %d characters; the rest is in %s]\n", c.Limit, file.Name()))
	_, err = io.WriteString(file, rest)
	if err = errors.Join(err, file.Close()); err == nil {
		err = c.index(file.Name(), len(rest))
	}
	if err != nil {
		_ = os.Remove(file.Name())
		return unsaved(err)
	}
	return out
}

func (c *TextCut) create() (*os.File, error) {
	if c.Dir == "" {
		return nil, errors.New("no directory was given for it")
	}
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return nil, err
	}
	return os.CreateTemp(c.Dir, "answer-*.txt")
}

func (c *TextCut) index(file string, size int) error {
	line, err := json.Marshal(SpillIndexLine{V: SpillIndexVersion, File: filepath.Base(file), Limit: c.Limit, Bytes: size})
	if err != nil {
		return err
	}
	index, err := os.OpenFile(filepath.Join(c.Dir, SpillIndexName), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = index.Write(append(line, '\n'))
	return errors.Join(err, index.Close())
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
