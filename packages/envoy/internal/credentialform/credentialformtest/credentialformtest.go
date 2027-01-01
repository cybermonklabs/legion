// Package credentialformtest holds made-up credentials of the forms of credentialform.
package credentialformtest

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform"
)

// Planted is one made-up credential. Its random-looking part spells NotASecret.
type Planted struct{ Name, Text string }

// Planteds are made-up credentials of every form in credentialform.Forms. It fails t for a form
// that has none here, so a test that ranges over them leaves out no form that the list gains.
func Planteds(t testing.TB) []Planted {
	t.Helper()
	planteds := []Planted{
		{"a classic GitHub token", spelled("gh", "p_", repeated("NotASecret", 36))},
		{"a GitHub OAuth token", spelled("gh", "o_", repeated("NotASecret", 36))},
		{"a GitHub App user token", spelled("gh", "u_", repeated("NotASecret", 36))},
		{"a GitHub App installation token", spelled("gh", "s_", repeated("NotASecret", 36))},
		{"a GitHub refresh token", spelled("gh", "r_", repeated("NotASecret", 76))},
		{"a fine-grained GitHub token", spelled("github", "_pat_", "11NOTASECRET0000000000", "_", repeated("NotASecret", 59))},
		{"an AWS access key id", spelled("AK", "IA", "NOTASECRET000000")},
		{"a temporary AWS access key id", spelled("AS", "IA", "NOTASECRET111111")},
		{"a Google access token", spelled("ya", "29.", "NotASecret-token_0")},
		{"a Slack bot token", spelled("xo", "xb-", "0000-NotASecret")},
		{"a Slack cookie", spelled("xo", "xd-", "NotASecret+NotA/Secret==")},
		{"an encoded Slack cookie", spelled("xo", "xd-", "NotASecret%2BNotA%2FSecret%3D%3D")},
		{"a Tailscale key", spelled("ts", "key-", "api-kNotASecret0CNTRL-NotASecret")},
		{"an Anthropic key", spelled("sk", "-ant-", "oat01-NotASecret_NotA-Secret")},
		{"a Dispatch agent token", spelled("ds", "p_", repeated("NotA_Secret-", 43))},
		{"a signed JWT", spelled("ey", "JhbGciOiJFUzI1NiJ9", ".", "eyJub3RlIjoiTm90QVNlY3JldCJ9", ".", repeated("NotA_Secret-", 86))},
		{"a PEM private key", spelled("-----BEGIN ", "RSA PRIVATE KEY-----\n", "NotASecret\n", "-----END RSA PRIVATE KEY-----")},
	}
	for _, form := range credentialform.Forms {
		if !slices.ContainsFunc(planteds, func(p Planted) bool { return form.Whole.FindString(p.Text) == p.Text }) {
			t.Fatalf("no made-up credential here is a whole one of the form %s: add one", form.Whole)
		}
	}
	return planteds
}

// Named is the made-up credential of Planteds with that name.
func Named(t testing.TB, name string) Planted {
	t.Helper()
	planteds := Planteds(t)
	i := slices.IndexFunc(planteds, func(p Planted) bool { return p.Name == name })
	if i < 0 {
		t.Fatalf("no made-up credential here is named %q", name)
	}
	return planteds[i]
}

// Ordinary are texts that hold no credential, and look like a part of one or like a random value.
var Ordinary = []string{
	"d4feba47f372d573501fa226c42513b515c4f834",
	"01a29900-a983-707d-a155-d564ac0fbb74",
	"6f1c2b9e-3d47-4c1a-9f0e-8b7a6c5d4e3f",
	"INFRA-7350",
	"sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
	"47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU=",
	"https://dispatch.example.com/issues?project=OPS&status=open&limit=50",
	"eyJ",
	"a page_token of eyJwYWdlIjozfQ and .publicKeyJwk.kty.value",
	"ghp_NotLongEnough",
	"ghx_NotASecretNotASecretNotASecretNotASecret",
	"github_pat_short",
	"AKIA, ASIA and AKIASHORT",
	"keys open with sk-ant- and nothing after it, or with tskey- or xoxb-, or ya29.",
	"dsp_prefix",
	"-----BEGIN CERTIFICATE-----\nNotASecret\n-----END CERTIFICATE-----",
}

func spelled(parts ...string) string { return strings.Join(parts, "") }

func repeated(text string, length int) string {
	return strings.Repeat(text, length/len(text)+1)[:length]
}
