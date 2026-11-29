package redact

import "testing"

// Withheld replaces each word wherever it stands, the longest first, and withholds a text that still
// holds a 10-character run of a word, compared without case, unless the word is Exact; a word
// shorter than the run never withholds. The secret is made up.
func TestWithheldReplacesEachWordAndWithholdsARunOfOne(t *testing.T) {
	const secret = "madeUpWithheldSecret0123"
	for _, tc := range []struct {
		name, text string
		words      []Word
		want       string
		ok         bool
	}{
		{"an exact copy, inside a longer word too", "no " + secret + " and x" + secret + "y",
			[]Word{{Text: secret, Shown: "[w]"}}, "no [w] and x[w]y", true},
		{"the longest first", "OMP=" + secret, []Word{{Text: secret, Shown: "[v]"}, {Text: "OMP=" + secret, Shown: "[whole]", Exact: true}},
			"[whole]", true},
		{"a folded copy is withheld", "no MADEUPWITHHELDSECRET0123", []Word{{Text: secret, Shown: "[w]"}}, "", false},
		{"a cut copy is withheld", "no madeUpWithheldSe…", []Word{{Text: secret, Shown: "[w]"}}, "", false},
		{"a run of an Exact word stays", "OMP=other", []Word{{Text: "OMP=" + secret, Shown: "[whole]", Exact: true}}, "OMP=other", true},
		{"a short word never withholds", "short--x", []Word{{Text: "short--", Shown: "[s]"}}, "[s]x", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Withheld(tc.text, tc.words)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("Withheld(%q) = %q, %v; want %q, %v", tc.text, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// TokenShaped finds a token's run in a name read in lower case, an upper-case token's included, an
// access key id whose base32 suffix holds no digit among them, and none in a provider's variable,
// a configuration key or a command's name. The tokens are made up; the access key ids are joined so
// that no scanner of this file reads one in them.
func TestTokenShapedFindsATokensRunInAnyCase(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"AKIA" + "MADEUP0123456789", true},
		{"AKIA" + "QWERTYUIOPASDFGH", true},
		{"MADEUP_TOKEN_DEADBEEF", true},
		{"madeup0token1base36", true},
		{"ANTHROPIC_API_KEY", false},
		{"OPENROUTER_API_KEY", false},
		{"CLOUDFLARE_API_TOKEN", false},
		{"GEMINI_API_KEY", false},
		{"HUGGINGFACE_HUB_TOKEN", false},
		{"GOOGLE_APPLICATION_CREDENTIALS", false},
		{"omp-proxy-wrapper", false},
		{"pod_update_max_open_rounds", false},
	} {
		if got := TokenShaped(tc.name); got != tc.want {
			t.Errorf("TokenShaped(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}
