// Package dispatchlog reads Dispatch's log lines in each form they take: the Cloud JSON form, which
// the server writes on stderr; Cloud Logging jsonPayload objects; and slog's text and JSON forms,
// which older builds of the server wrote. The daemon's receipt logger writes slog's JSON too.
// It has no test-support or internal dependencies, so tools and both Go modules share one reader.
package dispatchlog

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
)

// Line is one log line, read in one of the forms.
type Line struct {
	Level   string
	Message string
	Attrs   map[string]any
	Raw     string
}

// Field is the attribute name as text: a string as it is, a number as its digits, any other JSON
// value as its JSON text. It is false when the line has no such attribute.
func (l Line) Field(name string) (string, bool) {
	value, ok := l.Attrs[name]
	if !ok {
		return "", false
	}
	switch value := value.(type) {
	case string:
		return value, true
	case json.Number:
		return value.String(), true
	default:
		encoded, err := json.Marshal(value)
		if err != nil {
			return "", false
		}
		return string(encoded), true
	}
}

func cloudSeverity(slogLevel string) string {
	if slogLevel == "WARN" {
		return "WARNING"
	}
	return slogLevel
}

// MemberText is a member's value as text: a string as it is, any other value as its JSON, and ""
// for a member that is not there.
func MemberText(value jsontext.Value) string {
	var text string
	if value.Kind() == '"' && jsonv2.Unmarshal(value, &text) == nil {
		return text
	}
	return string(value)
}
