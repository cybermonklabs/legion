package config

import (
	"encoding/json"
	"os"
	"os/exec"
	"testing"
)

func TestQuoteMatchesTheSharedTable(t *testing.T) {
	raw, err := os.ReadFile("../../../packages/envoy/scripts/fixtures/shell-quote.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Word, Quoted string }
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if got := ShellQuote(c.Word); got != c.Quoted {
			t.Errorf("ShellQuote(%q) = %q, the table's %q", c.Word, got, c.Quoted)
		}
		expectReadBack(t, c.Word)
	}
}

func TestQuote(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"", "''"},
		{"a-b_c", "a-b_c"},
		{"@%+=:,./-", "@%+=:,./-"},
		{"a b", "'a b'"},
		{"it's", `'it'\''s'`},
		{"line\nbreak", "'line\nbreak'"},
		{"caf\u00e9", "'caf\u00e9'"},
		{"$JS", "'$JS'"},
		{"/tmp/tmp with space/x", "'/tmp/tmp with space/x'"},
		{"/tmp/tmp-sq'x/y", `'/tmp/tmp-sq'\''x/y'`},
		{"/tmp/tmp-q?x/*", "'/tmp/tmp-q?x/*'"},
	}
	for _, c := range cases {
		if got := ShellQuote(c.in); got != c.want {
			t.Errorf("ShellQuote(%q) = %q, want %q", c.in, got, c.want)
		}
		expectReadBack(t, c.in)
	}
}

func expectReadBack(t *testing.T, word string) {
	t.Helper()
	out, err := exec.Command("sh", "-c", "printf '%s' "+ShellQuote(word)).Output()
	if err != nil {
		t.Errorf("sh reading %s: %v", ShellQuote(word), err)
	} else if string(out) != word {
		t.Errorf("sh read %s back as %q, want %q", ShellQuote(word), out, word)
	}
}
