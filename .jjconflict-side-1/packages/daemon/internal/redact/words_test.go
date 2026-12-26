package redact

import "testing"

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

func TestTokenRunsShownReplacesEachRunTokenShapedFinds(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"error: key DEADBEEF01 not found", "error: key [run] not found"},
		{"token madeup0token1base36 refused", "token [run] refused"},
		{"app/" + "AKIA" + "QWERTYUIOPASDFGH" + ": denied", "app/[run]: denied"},
		{"--name=" + "akia" + "qwertyuiopasdfgh", "--name=[run]"},
		{"the secretsd daemon is unreachable", "the secretsd daemon is unreachable"},
	} {
		if got := TokenRunsShown(tc.text, "[run]"); got != tc.want {
			t.Errorf("TokenRunsShown(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
}
