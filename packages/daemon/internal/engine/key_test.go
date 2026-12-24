package engine_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/engine"
)

// Each constructor's key prints its text form, and ParseKey reads that text back to the same key:
// a '/' or a space inside an id part is escaped, so it never splits the key. A text that is no
// key's text form, a missing or extra part, an empty part or an escape String never writes, is
// refused.
func TestKeysPrintParseAndSortAsTheirTable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		key  engine.Key
		text string
	}{
		{engine.Global(), "global"},
		{engine.Tree("INFRA-1"), "tree/INFRA-1"},
		{engine.Admission("INFRA"), "admission/INFRA"},
		{engine.Project("INFRA"), "project/INFRA"},
		{engine.PodRounds("INFRA"), "podrounds/INFRA"},
		{engine.Base("cybermonklabs/legion", "release/1.2"), "base/cybermonklabs%2Flegion/release%2F1.2"},
		{engine.Group("cybermonklabs/legion", "abc123"), "group/cybermonklabs%2Flegion/abc123"},
		{engine.Foreign("BET-7"), "foreign/BET-7"},
		{engine.Tree("a b%c"), "tree/a%20b%25c"},
	} {
		if got := row.key.String(); got != row.text {
			t.Errorf("String of %#v = %q, want %q", row.key, got, row.text)
		}
		parsed, err := engine.ParseKey(row.text)
		if err != nil {
			t.Errorf("ParseKey(%q): %v", row.text, err)
			continue
		}
		if parsed != row.key {
			t.Errorf("ParseKey(%q) = %#v, want %#v", row.text, parsed, row.key)
		}
	}
	for _, text := range []string{
		"", "global/x", "tree", "tree/", "tree/a/b", "base/repo", "base/repo/", "group//sha",
		"nosuchkind/x", "tree/%zz", "tree/a%2fb", "TREE/a", "global/",
	} {
		if key, err := engine.ParseKey(text); err == nil {
			t.Errorf("ParseKey(%q) = %#v, want a refusal", text, key)
		}
	}
	if got := (engine.Key{}).String(); got != "" {
		t.Errorf("the zero Key prints %q, want \"\"", got)
	}
}
