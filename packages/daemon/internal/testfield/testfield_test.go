package testfield

import (
	"fmt"
	"maps"
	"testing"
)

// stopped is what a recorder's Fatalf panics with, as a real test's Fatalf ends the test, so that
// Of's code after the call does not run.
type stopped struct{}

// recorder is the testing.TB Of fails, which keeps the message of the failure and ends the call.
type recorder struct {
	testing.TB
	message string
}

func (*recorder) Helper() {}

func (r *recorder) Fatalf(format string, args ...any) {
	r.message = fmt.Sprintf(format, args...)
	panic(stopped{})
}

// failureOf is the message Of fails with for key in text, and whether it failed at all.
func failureOf(text, key string) (message string, failed bool) {
	r := &recorder{}
	defer func() {
		if recovered := recover(); recovered != nil {
			if _, ok := recovered.(stopped); !ok {
				panic(recovered)
			}
			message, failed = r.message, true
		}
	}()
	Of(r, text, key)
	return "", false
}

func TestOfGivesTheValueOfAFieldAsTheEncoderWroteIt(t *testing.T) {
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
		if got := Of(t, text, tc.key); got != tc.want {
			t.Errorf("Of(%q) = %q, want %q", tc.key, got, tc.want)
		}
	}
}

func TestFieldsGivesEveryFieldByItsKeyAsOfGivesIt(t *testing.T) {
	t.Parallel()
	text := "kind: worker-died\nissue: LEGION-1\nwhy: \"it said \\\"no\\\"\\nand left\"\nempty: \nother: x: y\n" +
		"steps[2]: \"a b\",c\nissue: LEGION-2\nno colon in this line\n" +
		"reported[2]{by,note}:\n  tester,\"a: b\"\n  planner,c\nkept[1]:\n  - nested: x\n"
	want := map[string]string{"kind": "worker-died", "issue": "LEGION-1", "why": "it said \"no\"\nand left", "empty": "",
		"other": "x: y", "steps[2]": "\"a b\",c"}
	if got := Fields(text); !maps.Equal(got, want) {
		t.Errorf("Fields = %q, want %q: each key's first line, a quoted string unquoted, an inline list that opens a quote as written, and no entry for a line with no field or a line that begins with a space", got, want)
	}
	for key := range want {
		if _, failed := failureOf(text, key); !failed && Of(t, text, key) != Fields(text)[key] {
			t.Errorf("Of(%q) = %q but Fields gives %q", key, Of(t, text, key), Fields(text)[key])
		}
	}
}

func TestOfFailsWhereTheTextHasNoSuchFieldOrAValueIsNoQuotedString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text, key string
	}{
		{"no line of the key", "kind: x\nissue: LEGION-1\n", "why"},
		{"the key only as a prefix of another", "issue_title: a\n", "issue"},
		{"a value that opens a quote and never closes it", "why: \"never closed\n", "why"},
	} {
		if message, failed := failureOf(tc.text, tc.key); !failed {
			t.Errorf("%s: Of(%q) did not fail, want it to fail the test", tc.name, tc.key)
		} else if message == "" {
			t.Errorf("%s: Of(%q) failed with no message", tc.name, tc.key)
		}
	}
}
