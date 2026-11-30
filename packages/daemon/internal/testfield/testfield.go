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
		if strings.HasPrefix(value, `"`) {
			unquoted, err := strconv.Unquote(value)
			if err != nil {
				return "", fmt.Errorf("the text gives %s as %s, which is no quoted string: %w", key, value, err)
			}
			value = unquoted
		}
		return value, nil
	}
	return "", fmt.Errorf("the text gives no %s field", key)
}
