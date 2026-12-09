package raw

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
)

// SourcedLine retains a daemon payload and the sha256 of its complete gathered source file.
// Encode stores a multiline payload as JSON text so the enclosing record remains one line.
// Parsers also accept the original object form. The raw manifest checks the carried file itself.
type SourcedLine struct {
	SourceSHA256 string          `json:"sourceSha256"`
	Line         json.RawMessage `json:"line"`
}

// Encode wraps the payload without marshaling it again: json.Marshal compacts RawMessage bytes.
func (held SourcedLine) Encode() json.RawMessage {
	encoded := make([]byte, 0, len(held.SourceSHA256)+len(held.Line)+32)
	encoded = append(encoded, '{')
	return append(appendSourcedLine(encoded, held), '}')
}

func appendSourcedLine(encoded []byte, held SourcedLine) []byte {
	encoded = append(encoded, `"sourceSha256":`...)
	encoded = strconv.AppendQuote(encoded, held.SourceSHA256)
	encoded = append(encoded, `,"line":`...)
	if bytes.ContainsAny(held.Line, "\r\n") {
		text, _ := json.Marshal(string(held.Line))
		return append(encoded, text...)
	}
	return append(encoded, held.Line...)
}

func (held *SourcedLine) parse() (LogLine, error) {
	if sum, err := hex.DecodeString(held.SourceSHA256); err != nil || len(sum) != 32 {
		return nil, fmt.Errorf("carried line has invalid source sha256 %q", held.SourceSHA256)
	}
	if len(held.Line) > 0 && held.Line[0] == '"' {
		var text string
		if err := json.Unmarshal(held.Line, &text); err != nil {
			return nil, err
		}
		held.Line = []byte(text)
	}
	return ParseLogLine(held.Line)
}
