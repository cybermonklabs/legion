// Package testfield holds the one reader of a field of a text the daemon rendered from its kind's
// record (texts.Render) that the daemon's tests share: the rest of the line `key: value`, unquoted
// where the encoder quotes it. A test that reads one field of a task or a notice, where it asserts
// a record's fields and never its prose, takes the value from here rather than cutting the line
// again.
package testfield

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// Of is the value of the field key in text, and fails t where text has no such field or where the
// encoder's quoted value does not unquote.
func Of(t testing.TB, text, key string) string {
	t.Helper()
	value, err := Read(text, key)
	if err != nil {
		t.Fatalf("%v:\n%s", err, text)
	}
	return value
}

// Read is the value of the field key in text: the rest of the first line that begins `key: `,
// unquoted where it is a quoted string. It fails where text has no such line, or where the value
// begins with a quote and is no quoted string.
func Read(text, key string) (string, error) {
	for line := range strings.SplitSeq(text, "\n") {
		value, ok := strings.CutPrefix(line, key+": ")
		if !ok {
			continue
		}
		unquoted, err := unquote(value)
		if err != nil {
			return "", fmt.Errorf("the text gives %s as %s, which is no quoted string: %w", key, value, err)
		}
		return unquoted, nil
	}
	return "", fmt.Errorf("the text gives no %s field", key)
}

// Fields is every field of text by its key, for a test that compares the fields of a text as a
// whole or reads one that may be absent (the map gives "" for it): each line `key: value`, cut at
// its first `: `, with the first line of a key standing for it and its value as Read gives it. A
// value that opens a quote and is no quoted string as a whole, as an inline list whose first item
// is quoted is, stays as the encoder wrote it.
func Fields(text string) map[string]string {
	fields := map[string]string{}
	for line := range strings.SplitSeq(text, "\n") {
		key, value, ok := strings.Cut(line, ": ")
		if _, seen := fields[key]; !ok || seen {
			continue
		}
		if unquoted, err := unquote(value); err == nil {
			value = unquoted
		}
		fields[key] = value
	}
	return fields
}

// unquote is value as the encoder wrote it, unquoted where it opens a quote.
func unquote(value string) (string, error) {
	if !strings.HasPrefix(value, `"`) {
		return value, nil
	}
	return strconv.Unquote(value)
}
