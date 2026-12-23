// Package dispatchlog reads Dispatch's log lines in each form they take: slog's text, which the
// server's default logger writes; slog's JSON, which its own-handler writers and the daemon's
// receipt logger write; the Cloud JSON form of stderr; and Cloud Logging jsonPayload objects.
// It has no test-support or internal dependencies, so tools and both Go modules share one reader.
package dispatchlog

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
)

// Line is one log line, read in one of the forms.
type Line struct {
	// Level is the line's level in Cloud Logging's words (DEBUG, INFO, WARNING, ERROR) whatever
	// its form: slog's WARN reads as WARNING. It is "" for a jsonPayload, whose severity is its
	// entry's.
	Level string
	// Message is the line's message: the Cloud form's message, slog's msg.
	Message string
	// Attrs is every other member of the line, its time among them. A JSON form's values are as
	// encoding/json decodes them with numbers kept as json.Number, so a whole number keeps its
	// digits; the text form's values are strings, unquoted.
	Attrs map[string]any
	// Raw is the line as written, without its newline.
	Raw string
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

// cloudSeverity is slog's level word as Cloud Logging names it, as logging.NewCloudHandler writes
// it, so a reader compares one word whichever form a line takes.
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
