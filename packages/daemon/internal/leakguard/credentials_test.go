package leakguard

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/zricethezav/gitleaks/v8/config"
	"github.com/zricethezav/gitleaks/v8/detect"
)

// plantedGitHubToken is a GitHub token of the shape gitleaks' rule github-pat matches, `ghp_` and 36
// letters and digits, as INFRA-5581's test of the rebuild tool plants one. Its 36 characters are
// hex of a hash, so it clears the rule's entropy bound, and it is written out by this program
// rather than in its source, as the module's other tests write a planted token.
var plantedGitHubToken = func() string {
	sum := sha256.Sum256([]byte("a token the credential rules' test plants"))
	return "ghp_" + hex.EncodeToString(sum[:18])
}()

// plantedKey is a private key of the shape gitleaks' rule private-key matches: its armour lines
// around a body of 64 characters or more. The body is no key: it is base64 of a hash, repeated.
var plantedKey = func() string {
	sum := sha256.Sum256([]byte("a key the credential rules' test plants"))
	body := strings.Repeat(base64.StdEncoding.EncodeToString(sum[:]), 3)
	return "-----BEGIN " + "PRIVATE KEY-----\n" + body + "\n-----END " + "PRIVATE KEY-----"
}()

// credentialRules is CredentialRules compiled: gitleaks' default rule set with the one allowlist of
// a Dispatch document token.
func credentialRules(t *testing.T) *RuleSet {
	t.Helper()
	rules, err := CredentialRules()
	if err != nil {
		t.Fatalf("gitleaks' default rules did not compile: %v", err)
	}
	return rules
}

// gitleaks' default rule set refuses a credential and a private key, naming each one's rule and
// the line its match starts on, and passes what the deployment's private-name rules and the shared
// public check refuse beside a credential: a customer's name in prose and a machine of the
// invented tailnet, which the fixture's private-name rules refuse (TestTheFixtureRulesMatchWhatTheyAreWrittenFor).
// The control row runs the same token through a rule set without gitleaks' default rules, the
// private-name fixture's: it passes there, so the refusal is the default set's own.
func TestCredentialRulesRefuseACredentialAndPassANameInProse(t *testing.T) {
	for _, tc := range []struct {
		name string
		// rules is the set the row scans with, and nil is gitleaks' default rule set.
		rules func(t *testing.T) *RuleSet
		text  string
		want  []CredentialFinding
	}{
		{
			name: "a GitHub token on the second line",
			text: "a title of no interest\nthe token is " + plantedGitHubToken + " for now\n",
			want: []CredentialFinding{{Rule: "github-pat", Line: 2}},
		},
		{
			name: "a private key on the third line",
			text: "a title of no interest\na line of no interest\n" + plantedKey + "\n",
			want: []CredentialFinding{{Rule: "private-key", Line: 3}},
		},
		{
			name: "one token twice on one line and once on another",
			text: plantedGitHubToken + " " + plantedGitHubToken + "\nagain " + plantedGitHubToken + "\n",
			want: []CredentialFinding{{Rule: "github-pat", Line: 1}, {Rule: "github-pat", Line: 2}},
		},
		{
			name: "a customer's name in prose",
			text: "a reader could make Anthropic refuse every INFRA session\n",
		},
		{
			name: "a machine of the invented tailnet",
			text: "the runner answers at " + leakguardtest.RulesHost + " today\n",
		},
		{
			name:  "the token under a rule set without gitleaks' default rules",
			rules: fixtureRules,
			text:  "a title of no interest\nthe token is " + plantedGitHubToken + " for now\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rules := credentialRules
			if tc.rules != nil {
				rules = tc.rules
			}
			found, err := rules(t).Credentials(bound(t), tc.text)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(found, tc.want) {
				t.Errorf("found %v, want %v", found, tc.want)
			}
		})
	}
}

// CheckCredentials refuses a text that holds a credential with a report of the line and the rule
// alone: the whole of what the refusal says is the write, the check that refused it and one line
// for each finding, and nothing of the token or of the line it stands on. A text that holds none is
// cleared, and a context that ended before the scan is a setup failure rather than a clear.
func TestCheckCredentialsReportsTheRuleAndTheLineAlone(t *testing.T) {
	const what = "the rebuilt case"
	text := "a first line of no interest\nthe token is " + plantedGitHubToken + " for now\n"
	err := CheckCredentials(bound(t), what, text)
	if want := "LEAK CHECK: refusing " + what + ": gitleaks' default rules match it\n  line 2: github-pat"; err == nil || err.Error() != want {
		t.Fatalf("CheckCredentials = %v, want the refusal %q", err, want)
	}
	if refusal(t, err).By != byCredentialRules {
		t.Errorf("the refusal names %q, want %q", refusal(t, err).By, byCredentialRules)
	}
	if err := CheckCredentials(bound(t), what, "a reader could make Anthropic refuse every INFRA session\n"); err != nil {
		t.Errorf("a customer's name in prose: %v, want it cleared", err)
	}
	ended, cancel := context.WithCancel(bound(t))
	cancel()
	if failed := setupFailure(t, CheckCredentials(ended, what, text)); failed.Why != "gitleaks' default rules did not finish" {
		t.Errorf("an ended scan failed as %q, want the rules' unfinished scan", failed.Why)
	}
}

// plantedDocumentDigits are the 64 lowercase hexadecimal digits of a Dispatch document token: the
// sha256 of a text, as Dispatch writes one, so they clear generic-api-key's entropy bound.
var plantedDocumentDigits = func() string {
	sum := sha256.Sum256([]byte("a document the credential rules' test plants"))
	return hex.EncodeToString(sum[:])
}()

// defaultRulesAlone is gitleaks' default rule set with no allowlist of this package's: what the
// release's own rules match, which CredentialRules runs with the document token allowed.
func defaultRulesAlone(t *testing.T) *RuleSet {
	t.Helper()
	rules, err := LoadRules([]byte(config.DefaultConfig))
	if err != nil {
		t.Fatalf("gitleaks' default rules did not compile: %v", err)
	}
	return rules
}

// A Dispatch document token, `token sha256:` and 64 lowercase hexadecimal digits, as a rebuilt
// case's captured text writes it, is cleared by the credentials form. gitleaks' rule
// generic-api-key matches it on its own, with the 64 digits alone as the secret it found and not
// the `sha256:` before them: the row logs the rule and the secret's length and first characters,
// and the allowlist is shaped by that (documentTokenAllowlist). The same line written as JSON is
// matched by no rule.
func TestTheCredentialRulesAllowADispatchDocumentToken(t *testing.T) {
	line := "the spec's token sha256:" + plantedDocumentDigits + " as the owner read it\n"
	matched := defaultRulesAlone(t).detector.DetectContext(bound(t), detect.Fragment{Raw: line})
	if len(matched) != 1 {
		t.Fatalf("gitleaks' default rules alone found %d matches in the document token's line, want 1", len(matched))
	}
	finding := matched[0]
	t.Logf("gitleaks' default rules alone: rule %s, a secret of %d characters that begins %q",
		finding.RuleID, len(finding.Secret), finding.Secret[:min(8, len(finding.Secret))])
	if finding.RuleID != "generic-api-key" || finding.Secret != plantedDocumentDigits {
		t.Errorf("gitleaks' default rules alone matched the rule %s with a secret of %d characters, want generic-api-key with the token's 64 digits alone",
			finding.RuleID, len(finding.Secret))
	}
	rules := credentialRules(t)
	for _, text := range []string{line, `{"token":"sha256:` + plantedDocumentDigits + `"}` + "\n"} {
		found, err := rules.Credentials(bound(t), text)
		if err != nil {
			t.Fatal(err)
		}
		if len(found) != 0 {
			t.Errorf("the credentials form found %v in a document token, want it allowed", found)
		}
		if err := CheckCredentials(bound(t), "the rebuilt case", text); err != nil {
			t.Errorf("CheckCredentials of a document token = %v, want it cleared", err)
		}
	}
}

// A credential on the same line as an allowed document token is refused all the same: the
// allowlist reads each finding's own match, never the line the token stands on.
func TestTheCredentialRulesRefuseACredentialBesideADocumentToken(t *testing.T) {
	text := "token sha256:" + plantedDocumentDigits + " beside " + plantedGitHubToken + " for now\n"
	found, err := credentialRules(t).Credentials(bound(t), text)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(found, CredentialFinding{Rule: "github-pat", Line: 1}) {
		t.Errorf("found %v beside a document token, want github-pat on line 1", found)
	}
}

// The allowlist allows the document token's one shape and no other: each row is a value after the
// word token that gitleaks' default rules refuse on their own (generic-api-key), and the
// credentials form still refuses it, with the same findings: 63 digits, uppercase digits, another
// hash's prefix, and the digits with no prefix after the colon.
func TestTheDocumentTokenAllowlistAllowsNoOtherShape(t *testing.T) {
	defaults, rules := defaultRulesAlone(t), credentialRules(t)
	for _, tc := range []struct{ name, value string }{
		{"63 digits", " sha256:" + plantedDocumentDigits[:63]},
		{"uppercase digits", " sha256:" + strings.ToUpper(plantedDocumentDigits)},
		{"another prefix", " sha512:" + plantedDocumentDigits},
		{"no prefix", ": " + plantedDocumentDigits},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := "the spec's token" + tc.value + " as the owner read it\n"
			alone, err := defaults.Credentials(bound(t), text)
			if err != nil {
				t.Fatal(err)
			}
			if want := []CredentialFinding{{Rule: "generic-api-key", Line: 1}}; !slices.Equal(alone, want) {
				t.Fatalf("gitleaks' default rules alone found %v, want %v: the row plants no value they refuse", alone, want)
			}
			found, err := rules.Credentials(bound(t), text)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(found, alone) {
				t.Errorf("the credentials form found %v, want %v: the allowlist allowed %s", found, alone, tc.name)
			}
		})
	}
}
