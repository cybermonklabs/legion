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

// credentialRules is gitleaks' default rule set, compiled.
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
