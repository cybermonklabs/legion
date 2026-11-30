package testfield

import (
	"maps"
	"testing"
)

func TestReadGivesTheValueOfAFieldAsTheEncoderWroteIt(t *testing.T) {
	t.Parallel()
	text := "kind: worker-died\nissue: LEGION-1\nwhy: \"it said \\\"no\\\"\\nand left\"\nempty: \nother: x: y\n"
	for _, tc := range []struct {
		key, want string
	}{
		{"issue", "LEGION-1"},
		{"why", "it said \"no\"\nand left"},
		{"empty", ""},
		{"other", "x: y"},
	} {
		got, err := Read(text, tc.key)
		if err != nil || got != tc.want {
			t.Errorf("Read(%q) = %q, %v, want %q", tc.key, got, err, tc.want)
		}
	}
}

func TestFieldsGivesEveryFieldByItsKeyAsReadGivesIt(t *testing.T) {
	t.Parallel()
	text := "kind: worker-died\nissue: LEGION-1\nwhy: \"it said \\\"no\\\"\\nand left\"\nempty: \nother: x: y\n" +
		"steps[2]: \"a b\",c\nissue: LEGION-2\nno colon in this line\n"
	want := map[string]string{"kind": "worker-died", "issue": "LEGION-1", "why": "it said \"no\"\nand left", "empty": "",
		"other": "x: y", "steps[2]": "\"a b\",c"}
	if got := Fields(text); !maps.Equal(got, want) {
		t.Errorf("Fields = %q, want %q: each key's first line, a quoted string unquoted, an inline list that opens a quote as written, and no entry for a line with no field", got, want)
	}
	for key := range want {
		if read, err := Read(text, key); err == nil && read != Fields(text)[key] {
			t.Errorf("Read(%q) = %q but Fields gives %q", key, read, Fields(text)[key])
		}
	}
}

func TestReadFailsWhereTheTextHasNoSuchFieldOrAValueIsNoQuotedString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text, key string
	}{
		{"no line of the key", "kind: x\nissue: LEGION-1\n", "why"},
		{"the key only as a prefix of another", "issue_title: a\n", "issue"},
		{"a value that opens a quote and never closes it", "why: \"never closed\n", "why"},
	} {
		if got, err := Read(tc.text, tc.key); err == nil {
			t.Errorf("%s: Read(%q) = %q, want an error", tc.name, tc.key, got)
		}
	}
}
