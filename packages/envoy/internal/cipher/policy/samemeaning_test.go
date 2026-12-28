package policy

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// meaningRow is a profile row of one GitHub App, with the scope and the private kind given as
// written: what a person's file holds, before any reader puts it in its own form.
func meaningRow(t *testing.T, scope, private string) policyrev.ProfileRow {
	t.Helper()
	row := policyrev.ProfileRow{
		Name: "MEANING_READ", Credential: "MEANING_APP", Tier: TierHuman,
		GitHub: json.RawMessage(scope),
	}
	if private != "" {
		row.ProxyKind, row.PrivateKind = "meaningxread", json.RawMessage(private)
	}
	return row
}

const (
	// meaningScope names one repository of one account, with the metadata every token carries.
	meaningScope = `{"accounts": ["acme"], "repositories": ["acme/widgets"], "permissions": {"metadata": "read"}, "value": "installations"}`
	// meaningKind is one kind of the profile's own, written whole as the store holds it.
	meaningKind = `{"name":"meaningxread","hosts":["api.github.com"],"headers":["authorization"],"variables":[],"ways":["mint"],"allow":null}`
)

// TestARewriteOfOneMeaningIsTheSameRow holds SameProfileMeaning to the two differences no reader
// of a row can see, and to nothing else. A rewrite that means the same leaves the live row as it
// stands, so none of the profile's live grants ends; a rewrite that changes any part a reader
// weighs is a change, and ends them.
//
// Its control is the mutant policy/testdata/mutants/policy-row-meaning-reads-the-spelling.patch,
// which takes the fold off the repository's name: under it the first case below is a change, the
// revision moves, and every live grant of a profile whose file was rewritten in another case ends.
func TestARewriteOfOneMeaningIsTheSameRow(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		what    string
		scope   string
		private string
		same    bool
	}{
		{
			what:  "the repository is written in another case, which GitHub and every reader here fold",
			scope: `{"accounts": ["acme"], "repositories": ["acme/Widgets"], "permissions": {"metadata": "read"}, "value": "installations"}`,
			same:  true,
		},
		{
			what:  "the account is written in another case, which the row's own reader folds",
			scope: `{"accounts": ["ACME"], "repositories": ["ACME/widgets"], "permissions": {"metadata": "read"}, "value": "installations"}`,
			same:  true,
		},
		{
			what:  "the default value is left out, which the row's own reader writes",
			scope: `{"accounts": ["acme"], "repositories": ["acme/widgets"], "permissions": {"metadata": "read"}}`,
			same:  true,
		},
		{
			what:  "another repository of the same account",
			scope: `{"accounts": ["acme"], "repositories": ["acme/gadgets"], "permissions": {"metadata": "read"}, "value": "installations"}`,
			same:  false,
		},
		{
			what:  "a second repository beside it",
			scope: `{"accounts": ["acme"], "repositories": ["acme/gadgets", "acme/widgets"], "permissions": {"metadata": "read"}, "value": "installations"}`,
			same:  false,
		},
		{
			what:  "no repositories at all, which is every repository of the installation",
			scope: `{"accounts": ["acme"], "permissions": {"metadata": "read"}, "value": "installations"}`,
			same:  false,
		},
		{
			what:  "one more permission",
			scope: `{"accounts": ["acme"], "repositories": ["acme/widgets"], "permissions": {"metadata": "read", "contents": "read"}, "value": "installations"}`,
			same:  false,
		},
		{
			what:    "the private kind's members come in another order",
			scope:   meaningScope,
			private: `{"ways":["mint"],"headers":["authorization"],"name":"meaningxread","allow":null,"variables":[],"hosts":["api.github.com"]}`,
			same:    true,
		},
		{
			what:    "the private kind binds another host",
			scope:   meaningScope,
			private: `{"name":"meaningxread","hosts":["api.github.com","codeload.github.com"],"headers":["authorization"],"variables":[],"ways":["mint"],"allow":null}`,
			same:    false,
		},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			live := meaningRow(t, meaningScope, cmpPrivate(c.private))
			written := meaningRow(t, c.scope, cmpPrivate(c.private))
			if c.private != "" {
				written.PrivateKind = json.RawMessage(c.private)
			}
			if got := SameProfileMeaning(written, live); got != c.same {
				t.Fatalf("SameProfileMeaning with %s = %t; want %t", c.what, got, c.same)
			}
		})
	}

	t.Run("the conversion's provenance is the store's own and no part of the meaning", func(t *testing.T) {
		t.Parallel()
		live := meaningRow(t, meaningScope, "")
		live.ConvertedDigest, live.ConvertedContent = "sha256:was", "sha256:inputs"
		if !SameProfileMeaning(meaningRow(t, meaningScope, ""), live) {
			t.Fatal("a written row that carries no provenance differs from the live row that does; the provenance is the store's bookkeeping, and the write path is what carries it forward")
		}
	})

	t.Run("a tier of its own is part of the meaning", func(t *testing.T) {
		t.Parallel()
		written := meaningRow(t, meaningScope, "")
		written.Tier = TierAgent
		if SameProfileMeaning(written, meaningRow(t, meaningScope, "")) {
			t.Fatal("a row served at another tier means the same as the live one; the tier decides who is granted it and how long for")
		}
	})

	t.Run("a column this broker cannot read is no meaning at all", func(t *testing.T) {
		t.Parallel()
		unreadable := meaningRow(t, `{"accounts": ["acme"], "repository": ["acme/widgets"], "permissions": {"metadata": "read"}}`, "")
		if SameProfileMeaning(unreadable, unreadable) {
			t.Fatal("two rows the load refuses are one row; a row nobody serves has no meaning to keep, and taking it for the live one would keep a row that serves nobody")
		}
	})
}

// cmpPrivate is the live row's private kind for a case that gives one: the kind as the store
// holds it, which the case's own spelling is weighed against.
func cmpPrivate(private string) string {
	if private == "" {
		return ""
	}
	return meaningKind
}
