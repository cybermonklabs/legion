package leakguard

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/zricethezav/gitleaks/v8/config"
	"github.com/zricethezav/gitleaks/v8/detect"
	"github.com/zricethezav/gitleaks/v8/regexp"
)

// plantedGitHubToken is a GitHub token of the shape gitleaks' rule github-pat matches, `ghp_` and 36
// letters and digits. Its 36 characters are hex of a hash, so it clears the rule's entropy bound,
// and it is written out by this program rather than in its source, as the module's other tests
// write a planted token.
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

// credentialRules is CredentialRules compiled: gitleaks' default rule set and the rule of
// Dispatch's agent token, with the allowlists of credentialAllowlists.
func credentialRules(t *testing.T) *RuleSet {
	t.Helper()
	rules, err := CredentialRules()
	if err != nil {
		t.Fatalf("the credential rules did not compile: %v", err)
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
	if want := "LEAK CHECK: refusing " + what + ": the credential rules match it\n  line 2: github-pat\n  rules: github-pat"; err == nil || err.Error() != want {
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
	if failed := setupFailure(t, CheckCredentials(ended, what, text)); failed.Why != "the credential rules did not finish" {
		t.Errorf("an ended scan failed as %q, want the rules' unfinished scan", failed.Why)
	}
}

// plantedAgentToken is a Dispatch agent token of the shape newAgentToken writes: `dsp_` and 32
// bytes in URL-safe base64 with no padding, 43 characters. Its bytes are a hash's, so it is no
// token Dispatch issued.
var plantedAgentToken = func() string {
	sum := sha256.Sum256([]byte("an agent token the credential rules' test plants"))
	return "dsp_" + base64.RawURLEncoding.EncodeToString(sum[:])
}()

// A bare Dispatch agent token in prose, which gitleaks' default rules pass, is refused by the rule
// dispatch-agent-token at the line it stands on: in a sentence, and at the start of the line after
// another token's.
func TestTheCredentialRulesRefuseABareDispatchAgentToken(t *testing.T) {
	text := "a first line of no interest\nthe agent token " + plantedAgentToken + "\n" + plantedAgentToken + " again\n"
	found, err := credentialRules(t).Credentials(bound(t), text)
	if err != nil {
		t.Fatal(err)
	}
	want := []CredentialFinding{{Rule: "dispatch-agent-token", Line: 2}, {Rule: "dispatch-agent-token", Line: 3}}
	if !slices.Equal(found, want) {
		t.Errorf("found %v, want %v", found, want)
	}
}

// The rule dispatch-agent-token matches the token's one shape: 42 or 44 of its characters, or the
// characters after another prefix, are not refused by it.
func TestTheDispatchAgentTokenRuleMatchesNoOtherShape(t *testing.T) {
	rules := credentialRules(t)
	for _, tc := range []struct{ name, value string }{
		{"42 characters", plantedAgentToken[:len(plantedAgentToken)-1]},
		{"44 characters", plantedAgentToken + "A"},
		{"another prefix", "dsx_" + plantedAgentToken[len("dsp_"):]},
		{"the prefix inside a word", "x" + plantedAgentToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			found, err := rules.Credentials(bound(t), "the agent token "+tc.value+" for now\n")
			if err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(found, func(f CredentialFinding) bool { return f.Rule == "dispatch-agent-token" }) {
				t.Errorf("found %v, want no finding of dispatch-agent-token", found)
			}
		})
	}
}

// A refusal names the id of every rule that matched on its last line, however many findings it
// shows: 41 lines of a GitHub token fill the report's 40 lines and a count, and the agent token
// past them is named on the rules line all the same, while no line holds the text of either.
func TestCheckCredentialsNamesEveryRuleThatMatched(t *testing.T) {
	var text strings.Builder
	for line := range 41 {
		fmt.Fprintf(&text, "line %d holds %s\n", line, plantedGitHubToken)
	}
	text.WriteString("the agent token " + plantedAgentToken + "\n")
	lines := refusal(t, CheckCredentials(bound(t), "the rebuilt case", text.String())).Lines
	if got, want := lines[len(lines)-1], "rules: dispatch-agent-token,github-pat"; got != want {
		t.Errorf("the refusal's last line is %q, want %q", got, want)
	}
	if got, want := lines[len(lines)-2], "… and 2 more matches not shown"; got != want {
		t.Errorf("the refusal's count is %q, want %q", got, want)
	}
	for _, line := range lines {
		if strings.Contains(line, plantedGitHubToken) || strings.Contains(line, plantedAgentToken) {
			t.Errorf("the refusal shows a token: %q", line)
		}
	}
}

// prose is n bytes or more of lines of words, each line its number and the same sentence, which no
// credential rule matches.
func prose(n int) string {
	var text strings.Builder
	for line := 0; text.Len() < n; line++ {
		fmt.Fprintf(&text, "line %d of the plan says the owner reads the spec before the first task\n", line)
	}
	return text.String()
}

// pemKey is a private key of the shape gitleaks' rule private-key matches, its body lines lines of
// 64 characters, as PEM writes them. The body is no key: it is base64 of hashes.
func pemKey(lines int) string {
	var key strings.Builder
	key.WriteString("-----BEGIN " + "PRIVATE KEY-----\n")
	for line := range lines {
		sum := sha256.Sum256(fmt.Appendf(nil, "a key line %d", line))
		key.WriteString(base64.StdEncoding.EncodeToString(append(sum[:], sum[:16]...))[:64] + "\n")
	}
	key.WriteString("-----END " + "PRIVATE KEY-----\n")
	return key.String()
}

// A private key that starts in one fragment of the scan and ends in the next is found once, at its
// first line in the whole text: the next fragment starts in the overlap, before the key's first
// line, and the first fragment holds no whole key.
func TestCredentialsFindAKeyAcrossTwoFragmentsOnce(t *testing.T) {
	head := prose(credentialFragmentBytes - 1024)
	key := pemKey(40)
	text := head + key + prose(4096)
	fragments := credentialFragments(newRecordText(text), credentialFragmentBytes, credentialOverlapBytes)
	if len(fragments) < 2 || strings.Contains(fragments[0].text, key) || !strings.Contains(fragments[0].text, "-----BEGIN") {
		t.Fatalf("the key does not straddle the first fragment's end: %d fragments", len(fragments))
	}
	found, err := credentialRules(t).Credentials(bound(t), text)
	if err != nil {
		t.Fatal(err)
	}
	want := []CredentialFinding{{Rule: "private-key", Line: strings.Count(head, "\n") + 1}}
	if !slices.Equal(found, want) {
		t.Errorf("found %v, want %v", found, want)
	}
}

// plantedText is n bytes or more of prose with a credential of each kind planted every so often:
// a GitHub token, an agent token, a private key, and a Dispatch document token after the word
// token, which the credential rules match and allow, as a captured case holds many.
func plantedText(n int) string {
	var text strings.Builder
	for text.Len() < n {
		text.WriteString(prose(16 << 10))
		text.WriteString("the token is " + plantedGitHubToken + " for now\n")
		for range 20 {
			text.WriteString("the spec's token sha256:" + plantedDocumentDigits + " as read\n")
		}
		text.WriteString(prose(8 << 10))
		text.WriteString("the agent token " + plantedAgentToken + "\n")
		text.WriteString(pemKey(20))
	}
	return text.String()
}

// The findings of a text scanned in fragments are those of the text scanned whole, each at its
// line in the whole text and each once: a text of a mebibyte and more with credentials of each kind
// all through it, the agent token's line among them.
func TestCredentialsInFragmentsFindWhatTheWholeTextHolds(t *testing.T) {
	text := plantedText(1 << 20)
	if fragments := credentialFragments(newRecordText(text), credentialFragmentBytes, credentialOverlapBytes); len(fragments) < 4 {
		t.Fatalf("the text is %d fragments, want 4 or more", len(fragments))
	}
	rules := credentialRules(t)
	whole, err := rules.credentials(bound(t), text, len(text), 0)
	if err != nil {
		t.Fatal(err)
	}
	found, err := rules.Credentials(bound(t), text)
	if err != nil {
		t.Fatal(err)
	}
	if len(whole) == 0 || !slices.Equal(found, whole) {
		t.Errorf("in fragments the scan found %d findings, and %d of the whole text; they first differ at %s", len(found), len(whole), firstDifference(found, whole))
	}
}

// A line too long to fit in a fragment that starts in the overlap of the fragment before it starts
// no run of fragments that each hold one line less of that fragment and end where it ends: each
// fragment ends past the one before it, and each line before the long one is in at most two
// fragments. A private key whose first line ends the first fragment and whose body and last
// armour line are that long line is still found once, at its first line, as the text scanned
// whole finds it. The bounds are a few kilobytes, so the text is too.
func TestCredentialFragmentsScanTheLinesBeforeALongLineTwiceAtMost(t *testing.T) {
	const fragmentBytes, overlapBytes = 4 << 10, 1 << 10
	head := prose(3000)
	var body strings.Builder
	for line := 0; body.Len() < 3400; line++ {
		sum := sha256.Sum256(fmt.Appendf(nil, "a key line %d", line))
		body.WriteString(base64.StdEncoding.EncodeToString(append(sum[:], sum[:16]...))[:64])
	}
	begin := "-----BEGIN " + "PRIVATE KEY-----\n"
	text := head + begin + body.String() + "-----END " + "PRIVATE KEY-----\n" + prose(2000)
	fragments := credentialFragments(newRecordText(text), fragmentBytes, overlapBytes)
	if !strings.HasSuffix(fragments[0].text, begin) {
		t.Fatalf("the first fragment does not end at the key's first line: %d fragments", len(fragments))
	}
	long := strings.Count(head, "\n") + 1
	in := make([]int, long)
	ended := -1
	for i, fragment := range fragments {
		last := fragment.firstLine + strings.Count(fragment.text, "\n") - 1
		if !strings.HasSuffix(fragment.text, "\n") {
			last++
		}
		if last <= ended {
			t.Errorf("fragment %d ends at line %d, and the one before it at line %d", i, last, ended)
		}
		ended = last
		for line := fragment.firstLine; line <= last && line < long; line++ {
			in[line]++
		}
	}
	for line, count := range in {
		if count > 2 {
			t.Errorf("line %d, before the long line %d, is in %d fragments, want 2 at most", line, long, count)
		}
	}
	rules := credentialRules(t)
	whole, err := rules.credentials(bound(t), text, len(text), 0)
	if err != nil {
		t.Fatal(err)
	}
	found, err := rules.credentials(bound(t), text, fragmentBytes, overlapBytes)
	if err != nil {
		t.Fatal(err)
	}
	key := CredentialFinding{Rule: "private-key", Line: long}
	if !slices.Contains(found, key) || !slices.Equal(found, whole) {
		t.Errorf("in fragments the scan found %v, want %v as the text scanned whole finds it, %v among them", found, whole, key)
	}
}

// firstDifference is the first place two lists of findings differ, and what each holds there.
func firstDifference(a, b []CredentialFinding) string {
	at := func(list []CredentialFinding, i int) string {
		if i < len(list) {
			return fmt.Sprintf("%+v", list[i])
		}
		return "nothing"
	}
	for i := range max(len(a), len(b)) {
		if i >= len(a) || i >= len(b) || a[i] != b[i] {
			return fmt.Sprintf("%d: %s and %s", i, at(a, i), at(b, i))
		}
	}
	return "no place"
}

// sparseText is n bytes or more of prose with a few credentials planted in it, one of each kind:
// a GitHub token, an agent token, a private key and a Dispatch document token.
func sparseText(n int) string {
	part := prose(n / 5)
	return part + "the token is " + plantedGitHubToken + " for now\n" +
		part + "the agent token " + plantedAgentToken + "\n" +
		part + pemKey(20) +
		part + "the spec's token sha256:" + plantedDocumentDigits + " as read\n" + part
}

// The time of a scan of a text of 8 MiB, whole as one fragment and in fragments (Credentials):
// prose with a few credentials in it (sparse), and prose with credentials of each kind every 24 KiB
// or so (dense, plantedText). `go test -run '^$' -bench CredentialScan -benchtime 1x
// ./internal/leakguard/`.
func BenchmarkCredentialScan(b *testing.B) {
	rules, err := CredentialRules()
	if err != nil {
		b.Fatal(err)
	}
	for _, text := range []struct {
		name string
		text string
	}{{"sparse", sparseText(8 << 20)}, {"dense", plantedText(8 << 20)}} {
		b.Run(text.name+"/whole", func(b *testing.B) {
			for b.Loop() {
				if _, err := rules.credentials(context.Background(), text.text, len(text.text), 0); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(text.name+"/fragments", func(b *testing.B) {
			for b.Loop() {
				if _, err := rules.Credentials(context.Background(), text.text); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// plantedDocumentDigits are the 64 lowercase hexadecimal digits of a Dispatch document token: the
// sha256 of a text, as Dispatch writes one, so they clear generic-api-key's entropy bound.
var plantedDocumentDigits = func() string {
	sum := sha256.Sum256([]byte("a document the credential rules' test plants"))
	return hex.EncodeToString(sum[:])
}()

// defaultRulesAlone is gitleaks' default rule set as the release writes it, its global allowlist
// included, with no allowlist of this package's: what the release's own rules match, which
// CredentialRules runs with two of their allowlists anchored and its own beside them.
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
// and the allowlist is shaped by that (credentialAllowlists). The same line written as JSON is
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

// A document token that ends a sentence, as a person or a session writes one in a comment ("The
// token of v4 is sha256:<64 digits>."), is cleared too: gitleaks' rule generic-api-key reads the
// period into the secret it found, so the allowlist lets the match end with one period
// (credentialAllowlists).
func TestTheCredentialRulesAllowADocumentTokenThatEndsASentence(t *testing.T) {
	defaults, rules := defaultRulesAlone(t), credentialRules(t)
	for _, tc := range []struct{ name, line string }{
		{"at the line's end", "The token of v4 is sha256:" + plantedDocumentDigits + ".\n"},
		{"before another sentence", "The token of v4 is sha256:" + plantedDocumentDigits + ". Review that version.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alone, err := defaults.Credentials(bound(t), tc.line)
			if err != nil {
				t.Fatal(err)
			}
			if want := []CredentialFinding{{Rule: "generic-api-key", Line: 1}}; !slices.Equal(alone, want) {
				t.Fatalf("gitleaks' default rules alone found %v, want %v: the row plants no value they refuse", alone, want)
			}
			found, err := rules.Credentials(bound(t), tc.line)
			if err != nil {
				t.Fatal(err)
			}
			if len(found) != 0 {
				t.Errorf("the credentials form found %v in a document token that ends a sentence, want it allowed", found)
			}
		})
	}
}

// The allowlist allows the document token's one shape and no other: each row is a value after the
// word token that gitleaks' default rules refuse on their own (generic-api-key), and the
// credentials form still refuses it, with the same findings: 63 digits, 63 digits that end a
// sentence, uppercase digits, another hash's prefix, the digits with no prefix after the colon, and
// the digits followed by two periods.
func TestTheDocumentTokenAllowlistAllowsNoOtherShape(t *testing.T) {
	defaults, rules := defaultRulesAlone(t), credentialRules(t)
	for _, tc := range []struct{ name, value string }{
		{"63 digits", " sha256:" + plantedDocumentDigits[:63]},
		{"63 digits that end a sentence", " sha256:" + plantedDocumentDigits[:63] + "."},
		{"uppercase digits", " sha256:" + strings.ToUpper(plantedDocumentDigits)},
		{"another prefix", " sha512:" + plantedDocumentDigits},
		{"no prefix", ": " + plantedDocumentDigits},
		{"two periods", " sha256:" + plantedDocumentDigits + ".."},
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

// plantedTokenID is the id of a personal token, as a Dispatch act names it: a canonical lowercase
// UUID, made of a hash.
var plantedTokenID = func() string {
	sum := sha256.Sum256([]byte("a token id the test plants"))
	digits := hex.EncodeToString(sum[:16])
	return digits[:8] + "-" + digits[8:12] + "-" + digits[12:16] + "-" + digits[16:20] + "-" + digits[20:]
}()

// plantedFingerprint is an SSH key's fingerprint as ssh-keygen writes it: `SHA256:` and the 43
// characters of a hash in base64 with no padding. The hash is of no key.
var plantedFingerprint = func() string {
	sum := sha256.Sum256([]byte("a public key the test plants"))
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}()

// plainFingerprint is a fingerprint of the same shape whose 43 characters hold no `+` and no `/`,
// which gitleaks' rule generic-api-key reads, with a period after them, as one secret of 44
// characters: the hash is of no key, and its seed was chosen for that.
var plainFingerprint = func() string {
	sum := sha256.Sum256([]byte("a public key the test plants, 9"))
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}()

// allowedShapes are lines that each hold one of the shapes the credentials form allows beside the
// document token: a personal token's id in a Dispatch act, and an SSH key's fingerprint after the
// word key (credentialAllowlists).
var allowedShapes = []struct{ name, line string }{
	{"a token id in a Dispatch act", `{"act":{"token_id":"` + plantedTokenID + `","token_name":"ci"}}`},
	{"a token id with white space", `"token_id": "` + plantedTokenID + `"`},
	{"a key fingerprint in prose", "the deploy key " + plantedFingerprint + " was added"},
	{"a key fingerprint at the line's end", "Key " + plantedFingerprint},
	{"a key fingerprint that ends a sentence", "the deploy key " + plainFingerprint + "."},
}

// Each shape the credentials form allows beside the document token is one gitleaks' default rules
// refuse on their own, by generic-api-key, and the form clears it.
func TestTheCredentialRulesAllowATokenIdAndAKeyFingerprint(t *testing.T) {
	defaults, rules := defaultRulesAlone(t), credentialRules(t)
	for _, tc := range allowedShapes {
		t.Run(tc.name, func(t *testing.T) {
			alone, err := defaults.Credentials(bound(t), tc.line+"\n")
			if err != nil {
				t.Fatal(err)
			}
			if want := []CredentialFinding{{Rule: "generic-api-key", Line: 1}}; !slices.Equal(alone, want) {
				t.Fatalf("gitleaks' default rules alone found %v, want %v: the row plants no value they refuse", alone, want)
			}
			found, err := rules.Credentials(bound(t), tc.line+"\n")
			if err != nil {
				t.Fatal(err)
			}
			if len(found) != 0 {
				t.Errorf("the credentials form found %v, want %s allowed", found, tc.name)
			}
		})
	}
}

// A credential on the same line as an allowed shape is refused all the same: each allowlist reads
// a finding's own match, never the line it stands on.
func TestTheCredentialRulesRefuseACredentialBesideAnAllowedShape(t *testing.T) {
	rules := credentialRules(t)
	for _, tc := range allowedShapes {
		t.Run(tc.name, func(t *testing.T) {
			found, err := rules.Credentials(bound(t), tc.line+" beside "+plantedGitHubToken+" for now\n")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(found, CredentialFinding{Rule: "github-pat", Line: 1}) {
				t.Errorf("found %v beside %s, want github-pat on line 1", found, tc.name)
			}
		})
	}
}

// The two allowlists allow their one shape and no other: each row is a value gitleaks' default
// rules refuse on their own (generic-api-key), and the credentials form refuses it with the same
// findings: the UUID as the value of another name, a share link's query among them, or in upper
// case, and the fingerprint after another word, of 42 characters, or followed by two periods.
func TestTheTokenIdAndFingerprintAllowlistsAllowNoOtherShape(t *testing.T) {
	defaults, rules := defaultRulesAlone(t), credentialRules(t)
	for _, tc := range []struct{ name, line string }{
		{"a share link's token", "https://example.test/share?token=" + plantedTokenID},
		{"a token id under another name", `{"my_token_id":"` + plantedTokenID + `"}`},
		{"an upper-case token id", `{"token_id":"` + strings.ToUpper(plantedTokenID) + `"}`},
		{"a fingerprint after the word token", "token " + plantedFingerprint},
		{"a fingerprint under another name", "deploy_key " + plantedFingerprint},
		{"a fingerprint of 42 characters", "key " + plantedFingerprint[:len(plantedFingerprint)-1]},
		{"a fingerprint and two periods", "key " + plainFingerprint + ".."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alone, err := defaults.Credentials(bound(t), tc.line+"\n")
			if err != nil {
				t.Fatal(err)
			}
			if want := []CredentialFinding{{Rule: "generic-api-key", Line: 1}}; !slices.Equal(alone, want) {
				t.Fatalf("gitleaks' default rules alone found %v, want %v: the row plants no value they refuse", alone, want)
			}
			found, err := rules.Credentials(bound(t), tc.line+"\n")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(found, alone) {
				t.Errorf("the credentials form found %v, want %v: an allowlist allowed %s", found, alone, tc.name)
			}
		})
	}
}

// plantedSecret is a secret of the shape gitleaks' rule generic-api-key takes after a key's name:
// 40 hexadecimal digits of a hash, which clear the rule's entropy bound. It is the key of nothing.
var plantedSecret = func() string {
	sum := sha256.Sum256([]byte("a secret the credential rules' test plants beside a token id"))
	return hex.EncodeToString(sum[:20])
}()

// The rebuild stage's scan feeds the credentials form each quoted part of a captured text on a
// line of its own (credential-scans.ts scanString), so a Dispatch act's `"token_id":"<uuid>"`
// reaches it as the member's name, a line of its colon and a line of the UUID. gitleaks' default
// rules alone refuse those lines by generic-api-key, as one key and its secret, and the
// credentials form clears them (credentialAllowlists). Its controls, in the same split form, are
// refused all the same: a real-looking secret in a member beside the token id, the UUID under
// another name, an upper-case UUID, a secret in place of the UUID, and the UUID followed by more
// text.
func TestTheCredentialRulesAllowATokenIdInTheScansSplitLines(t *testing.T) {
	defaults, rules := defaultRulesAlone(t), credentialRules(t)
	for _, tc := range []struct {
		name  string
		lines []string
		// alone is the lines gitleaks' default rules alone refuse by generic-api-key, and want
		// those the credentials form refuses by it.
		alone, want []int
	}{
		{name: "the member", lines: []string{"token_id", ":", plantedTokenID}, alone: []int{1}},
		{
			name:  "the member in an act",
			lines: []string{"act", ":{", "token_id", ":", plantedTokenID, ",", "token_name", ":", "ci"},
			alone: []int{3},
		},
		{name: "white space around the colon", lines: []string{"token_id", " : ", plantedTokenID}, alone: []int{1}},
		{
			name:  "a real-looking secret beside the member",
			lines: []string{"token_id", ":", plantedTokenID, ",", "token", ":", plantedSecret},
			alone: []int{1, 5},
			want:  []int{5},
		},
		{name: "the UUID under another name", lines: []string{"my_token_id", ":", plantedTokenID}, alone: []int{1}, want: []int{1}},
		{name: "an upper-case UUID", lines: []string{"token_id", ":", strings.ToUpper(plantedTokenID)}, alone: []int{1}, want: []int{1}},
		{name: "a secret in place of the UUID", lines: []string{"token_id", ":", plantedSecret}, alone: []int{1}, want: []int{1}},
		{name: "the UUID followed by more text", lines: []string{"token_id", ":", plantedTokenID + "0a"}, alone: []int{1}, want: []int{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := strings.Join(tc.lines, "\n") + "\n"
			findings := func(lines []int) []CredentialFinding {
				var out []CredentialFinding
				for _, line := range lines {
					out = append(out, CredentialFinding{Rule: "generic-api-key", Line: line})
				}
				return out
			}
			alone, err := defaults.Credentials(bound(t), text)
			if err != nil {
				t.Fatal(err)
			}
			if want := findings(tc.alone); !slices.Equal(alone, want) {
				t.Fatalf("gitleaks' default rules alone found %v, want %v: the row plants no value they refuse", alone, want)
			}
			found, err := rules.Credentials(bound(t), text)
			if err != nil {
				t.Fatal(err)
			}
			if want := findings(tc.want); !slices.Equal(found, want) {
				t.Errorf("the credentials form found %v in %s, want %v", found, tc.name, want)
			}
		})
	}
}

// hashRun is 16 URL-safe base64 characters of a hash of seed: a run of the shape gitleaks' rule
// generic-api-key takes as a secret after a key's name, of the key of nothing.
func hashRun(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return base64.RawURLEncoding.EncodeToString(sum[:12])
}

// The credential rules refuse a secret that starts with true, holds false or ends with null.
// gitleaks' global allowlist passes each, since its regex `(?i)^true|false|null$` binds its
// alternation looser than its anchors, and each row checks that gitleaks' default rules as the
// release writes them pass it, so the row reaches that allowlist. Plain configuration passes, as
// it does with that allowlist: a flag set to true, false or null, a variable reference, a template
// and a placeholder where a secret goes.
func TestTheCredentialRulesRefuseASecretThatStartsWithTrueHoldsFalseOrEndsWithNull(t *testing.T) {
	holdsFalse := hashRun("holds false")[:8] + "false" + hashRun("holds false")[8:]
	defaults, rules := defaultRulesAlone(t), credentialRules(t)
	for _, tc := range []struct{ name, line, rule string }{
		{"a PGPASSWORD that starts with true", "PGPASS" + "WORD=True" + hashRun("starts with true") + " psql -h db.example", "generic-api-key"},
		{"a token that starts with true", "export API_TO" + "KEN=true" + hashRun("a token that starts with true"), "generic-api-key"},
		{"a --password= flag that holds false", "mysqladmin --pass" + "word=" + holdsFalse + " status", "generic-api-key"},
		{"a curl -u password that holds false", "curl -u deploy:" + holdsFalse + " https://api.example/v1", "curl-auth-user"},
		{"an api_key that ends with null", "api" + "_key: " + hashRun("ends with null") + "null", "generic-api-key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := tc.line + "\n"
			alone, err := defaults.Credentials(bound(t), text)
			if err != nil {
				t.Fatal(err)
			}
			if len(alone) != 0 {
				t.Fatalf("gitleaks' default rules alone found %v, want none: the row does not reach their global allowlist", alone)
			}
			found, err := rules.Credentials(bound(t), text)
			if err != nil {
				t.Fatal(err)
			}
			if want := []CredentialFinding{{Rule: tc.rule, Line: 1}}; !slices.Equal(found, want) {
				t.Errorf("the credentials form found %v, want %v", found, want)
			}
			if err := CheckCredentials(bound(t), "the rebuilt case", text); err == nil {
				t.Errorf("CheckCredentials cleared %s, want it refused", tc.name)
			}
		})
	}
	for _, line := range []string{
		"enabled=true",
		`{"verified": false, "token": null}`,
		"auth_required = false",
		"api_key: null",
		`PGPASSWORD="$PGPASSWORD" psql -h db.example`,
		// The flag and its word are split, so no line of this file gives curl a credential
		// (textcheck's TestNoTextGivesACredentialAsACommandArgument).
		"curl -u" + ` "$DEPLOY_USER:$DEPLOY_TOKEN" https://api.example/v1`,
		"password: ${{ secrets.DB_PASSWORD }}",
		"api_key: {{ .Values.apiKey }}",
		"PASS" + "WORD=$PGPASSWORD",
		"PGPASS" + "WORD=${DB_PASSWORD}",
		"GITHUB_TO" + "KEN: ${{ secrets.GITHUB_TOKEN }}",
		"DB_PASS" + "WORD={{.Values.db.password}}",
		"API_" + "KEY=xxxxxxxxxxxxxxxx",
		"OPENAI_API" + "_KEY=<your-api-key>",
	} {
		if err := CheckCredentials(bound(t), "the rebuilt case", line+"\n"); err != nil {
			t.Errorf("CheckCredentials of %q = %v, want it cleared", line, err)
		}
	}
}

// gitleaks' rule curl-auth-user ships an allowlist for a placeholder password (changeit, changeme,
// pass, password, pwd, test, token, asterisks or x's) with no anchor after the word, so it allows
// any password that starts with one. The credential rules refuse such a password in each form the
// rule reads it in: bare, in double quotes and in single quotes. A placeholder that is the whole
// password passes.
func TestTheCredentialRulesRefuseACurlPasswordThatOnlyStartsWithAPlaceholder(t *testing.T) {
	defaults, rules := defaultRulesAlone(t), credentialRules(t)
	for _, word := range []string{"x", "test", "token", "pass", "pwd", "changeit", "changeme"} {
		password := word + hashRun("a curl password after "+word)
		for _, form := range []string{"deploy:" + password, `"deploy:` + password + `"`, "'deploy:" + password + "'"} {
			t.Run(form[:min(len(form), 16)], func(t *testing.T) {
				text := "curl -u " + form + " https://api.example/v1\n"
				alone, err := defaults.Credentials(bound(t), text)
				if err != nil {
					t.Fatal(err)
				}
				if len(alone) != 0 {
					t.Fatalf("gitleaks' default rules alone found %v, want none: the row does not reach the placeholder allowlist", alone)
				}
				found, err := rules.Credentials(bound(t), text)
				if err != nil {
					t.Fatal(err)
				}
				if want := []CredentialFinding{{Rule: "curl-auth-user", Line: 1}}; !slices.Equal(found, want) {
					t.Errorf("the credentials form found %v, want %v", found, want)
				}
			})
		}
	}
	for _, form := range []string{
		"user:changeme", "deploy:test", "deploy:xxxx", `"deploy:password"`, "'deploy:token'", `"deploy:****"`,
		"$GITHUB_TOKEN:x-oauth-basic", `"${GITHUB_TOKEN}:x-oauth-basic"`,
		"deploy:$DEPLOY_PASSWORD", `"deploy:${DEPLOY_PASSWORD}"`, "'deploy:$1'",
	} {
		if err := CheckCredentials(bound(t), "the rebuilt case", "curl -u "+form+" https://api.example/v1\n"); err != nil {
			t.Errorf("CheckCredentials of curl -u %s = %v, want it cleared", form, err)
		}
	}
	oauth := "curl -u $DEPLOY_USER:x-oauth-basic" + hashRun("a password after the OAuth word") + " https://api.example/v1\n"
	if err := CheckCredentials(bound(t), "the rebuilt case", oauth); err == nil {
		t.Error("CheckCredentials cleared a curl -u password that only starts with x-oauth-basic, want it refused")
	}
}

// gitleaks' rule curl-auth-user ships an allowlist for a password that is a variable reference
// ($NAME, ${NAME}, a positional $1) with no anchor after it, so it allows any password that starts
// with $ and a word character, such as `$3cr3t…`. The credential rules refuse such a password,
// bare and in single quotes, as gitleaks' default rules alone pass it.
func TestTheCredentialRulesRefuseACurlPasswordThatOnlyStartsLikeAVariable(t *testing.T) {
	defaults, rules := defaultRulesAlone(t), credentialRules(t)
	password := "$3cr3t" + hashRun("a curl password that starts like a variable")
	for _, form := range []string{"admin:" + password, "'admin:" + password + "'"} {
		t.Run(form[:min(len(form), 10)], func(t *testing.T) {
			// The flag and its word are split, so no line of this file gives curl a credential
			// (textcheck's TestNoTextGivesACredentialAsACommandArgument).
			text := "curl -u" + " " + form + " https://api.example/v1\n"
			alone, err := defaults.Credentials(bound(t), text)
			if err != nil {
				t.Fatal(err)
			}
			if len(alone) != 0 {
				t.Fatalf("gitleaks' default rules alone found %v, want none: the row does not reach the variable allowlist", alone)
			}
			found, err := rules.Credentials(bound(t), text)
			if err != nil {
				t.Fatal(err)
			}
			if want := []CredentialFinding{{Rule: "curl-auth-user", Line: 1}}; !slices.Equal(found, want) {
				t.Errorf("the credentials form found %v, want %v", found, want)
			}
		})
	}
}

// gitleaks' rule curl-auth-user ships allowlists for a user and password that are both
// placeholders, <user>:<password> or <user:password>, user:[password], $(command):$(command) and
// {{user}}:{{password}}, with no anchor at their end, so each allows a password that starts with
// such a placeholder and goes on with a secret. The credential rules refuse each such pair, as
// gitleaks' default rules alone pass it, and pass each whole placeholder pair.
func TestTheCredentialRulesRefuseACurlPairThatOnlyStartsWithPlaceholders(t *testing.T) {
	defaults, rules := defaultRulesAlone(t), credentialRules(t)
	secret := hashRun("a secret after a placeholder pair")
	for _, tc := range []struct {
		// whole is the pair alone, which passes; start is the pair a secret follows, a password
		// generic-api-key does not read, so the row reaches the placeholder allowlist.
		whole, start string
	}{
		{"<user>:<password>", "<user>:<pw>"},
		{"<deploy:password>", "<deploy:pw>"},
		{"deploy:[password]", "deploy:[password]"},
		{"$(cat /run/user):$(cat /run/pass)", "$(cat /run/user):$(cat /run/pass)"},
		{"{{user}}:{{password}}", "{{user}}:{{password}}"},
	} {
		// The flag and its word are split, so no line of this file gives curl a credential
		// (textcheck's TestNoTextGivesACredentialAsACommandArgument).
		whole := "curl -u" + ` "` + tc.whole + `" https://api.example/v1` + "\n"
		if err := CheckCredentials(bound(t), "the rebuilt case", whole); err != nil {
			t.Errorf("CheckCredentials of the whole pair %s = %v, want it cleared", tc.whole, err)
		}
		t.Run(tc.start, func(t *testing.T) {
			text := "curl -u" + ` "` + tc.start + secret + `" https://api.example/v1` + "\n"
			alone, err := defaults.Credentials(bound(t), text)
			if err != nil {
				t.Fatal(err)
			}
			if len(alone) != 0 {
				t.Fatalf("gitleaks' default rules alone found %v, want none: the row does not reach the placeholder allowlist", alone)
			}
			found, err := rules.Credentials(bound(t), text)
			if err != nil {
				t.Fatal(err)
			}
			if want := []CredentialFinding{{Rule: "curl-auth-user", Line: 1}}; !slices.Equal(found, want) {
				t.Errorf("the credentials form found %v, want %v", found, want)
			}
		})
	}
}

// A curl -u user that is a token, 20 or more hexadecimal digits or a GitHub token, is refused
// with a placeholder, variable or bracketed password: gitleaks' allowlists for those passwords read
// any user, so they pass the token. A user that is a word, or shorter than 20 hexadecimal digits,
// passes with the same passwords.
func TestTheCredentialRulesRefuseATokenAsTheCurlUser(t *testing.T) {
	sum := sha256.Sum256([]byte("a token as the curl user"))
	for _, user := range []string{hex.EncodeToString(sum[:20]), "ghp_" + hex.EncodeToString(sum[:18])} {
		for _, form := range []string{user + ":x", user + ":changeme", user + ":$PASS", `"` + user + `:[password]"`} {
			// The flag and its word are split, so no line of this file gives curl a credential
			// (textcheck's TestNoTextGivesACredentialAsACommandArgument).
			if err := CheckCredentials(bound(t), "the rebuilt case", "curl -u"+" "+form+" https://api.example/v1\n"); err == nil {
				t.Errorf("CheckCredentials cleared curl -u %s…, want a token as the user refused", form[:12])
			}
		}
	}
	for _, form := range []string{"deploy:x", "deadbeef:changeme", "ci-bot:$PASS", `"deploy:[password]"`} {
		if err := CheckCredentials(bound(t), "the rebuilt case", "curl -u"+" "+form+" https://api.example/v1\n"); err != nil {
			t.Errorf("CheckCredentials of curl -u %s = %v, want it cleared", form, err)
		}
	}
}

// In single quotes a shell writes $ as it is, so there a password is a variable placeholder only in
// the forms gitleaks' global allowlist reads as one: $NAME in one case, ${NAME}, $1 or ${1}. A
// single-quoted password such as `$Secret…` is a literal and is refused. Unquoted or in double
// quotes the shell expands any $NAME, so it passes.
func TestTheCredentialRulesReadASingleQuotedDollarAsALiteral(t *testing.T) {
	sum := sha256.Sum256([]byte("a single-quoted dollar password"))
	literal := "'admin:$Secret" + hex.EncodeToString(sum[:8]) + "'"
	if err := CheckCredentials(bound(t), "the rebuilt case", "curl -u"+" "+literal+" https://api.example/v1\n"); err == nil {
		t.Error("CheckCredentials cleared a single-quoted curl -u password of $ and mixed-case letters and digits, want it refused")
	}
	for _, form := range []string{
		"'deploy:$PASSWORD'", "'deploy:$password'", "'deploy:${DEPLOY_PASSWORD}'", "'deploy:$1'",
		"deploy:$DeployPassword1", `"deploy:${Deploy_Password1}"`,
	} {
		if err := CheckCredentials(bound(t), "the rebuilt case", "curl -u"+" "+form+" https://api.example/v1\n"); err != nil {
			t.Errorf("CheckCredentials of curl -u %s = %v, want it cleared", form, err)
		}
	}
}

// An allowlist regex the credential rules anchor is anchored wherever the release holds it: a
// release that repeats gitleaks' true, false or null regex in a second global allowlist keeps no
// copy of it.
func TestTheCredentialRulesAnchorEveryCopyOfARegex(t *testing.T) {
	unanchored := func() *config.Allowlist {
		return &config.Allowlist{Regexes: []*regexp.Regexp{regexp.MustCompile(globalBooleanValue)}}
	}
	cfg := config.Config{Allowlists: []*config.Allowlist{unanchored(), unanchored()}}
	if err := anchorGlobalBooleanValue(&cfg); err != nil {
		t.Fatal(err)
	}
	for i, allowlist := range cfg.Allowlists {
		for _, re := range allowlist.Regexes {
			if re.String() == globalBooleanValue {
				t.Errorf("global allowlist %d still holds %s", i, globalBooleanValue)
			}
		}
	}
}

// gitleaks' global allowlist holds more than its true, false and null regex: its stopwords, the
// lower-case alphabet and a placeholder UUID, which match any secret that holds them. The
// credential rules keep it, so code that names an alphabet after a word such as token or key
// passes, as two production files of this repository do, and so does the placeholder UUID.
func TestTheCredentialRulesKeepGitleaksGlobalStopwords(t *testing.T) {
	for _, line := range []string{
		`if token == "" || strings.Trim(token, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {`,
		`const TOKEN_ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";`,
		`token: "dsp_abcdefghijklmnopqrstuvwxyz0123456789-ABCDEFG",`,
		"api_key: 014df517-39d1-4453-b7b3-9930c563627c",
	} {
		if err := CheckCredentials(bound(t), "the rebuilt case", line+"\n"); err != nil {
			t.Errorf("CheckCredentials of %q = %v, want it cleared", line, err)
		}
	}
}

// A release that holds none of an unanchored regex, the global true, false or null value or
// curl-auth-user's placeholder or variable password, is an error of the credential rules, not a
// set with that allowlist left as the release wrote it. The control is the release this module
// links, which holds all three.
func TestTheCredentialRulesFailWhereTheReleaseHoldsNoAllowlistTheyAnchor(t *testing.T) {
	if err := anchorGlobalBooleanValue(&config.Config{}); err == nil {
		t.Error("anchoring the true, false or null value of a release with no global allowlist answered no error")
	}
	if err := anchorCurlAuthUserPasswords(map[string]config.Rule{"curl-auth-user": {RuleID: "curl-auth-user"}}); err == nil {
		t.Error("anchoring a curl-auth-user with no allowlist answered no error")
	}
	placeholderOnly := map[string]config.Rule{"curl-auth-user": {RuleID: "curl-auth-user", Allowlists: []*config.Allowlist{
		{Regexes: []*regexp.Regexp{regexp.MustCompile(curlPlaceholderPassword)}},
	}}}
	if err := anchorCurlAuthUserPasswords(placeholderOnly); err == nil {
		t.Error("anchoring a curl-auth-user with no variable password allowlist answered no error")
	}
	release := defaultRulesAlone(t).detector.Config
	if err := anchorGlobalBooleanValue(&release); err != nil {
		t.Errorf("anchoring the linked release's true, false or null value = %v, want it anchored", err)
	}
	if err := anchorCurlAuthUserPasswords(release.Rules); err != nil {
		t.Errorf("anchoring the linked release's curl-auth-user = %v, want it anchored", err)
	}
}

// The credential rules pin every regex of gitleaks' global allowlists and of curl-auth-user's
// allowlists: a release that adds one, such as an unanchored `[^:]+:hunter` that no canary covers,
// drops one or holds one twice is an error. The control is the release this module links.
func TestTheCredentialRulesPinTheReleaseAllowlistRegexes(t *testing.T) {
	if err := pinReleaseAllowlists(defaultRulesAlone(t).detector.Config); err != nil {
		t.Fatalf("pinning the linked release's allowlists = %v, want them as pinned", err)
	}
	extra := func(source string) *config.Allowlist {
		return &config.Allowlist{Regexes: []*regexp.Regexp{regexp.MustCompile(source)}}
	}
	for _, tc := range []struct {
		name   string
		change func(cfg *config.Config)
	}{
		{"a curl-auth-user regex added", func(cfg *config.Config) {
			rule := cfg.Rules["curl-auth-user"]
			rule.Allowlists = append(slices.Clone(rule.Allowlists), extra(`[^:]+:hunter`))
			cfg.Rules["curl-auth-user"] = rule
		}},
		{"a global regex added", func(cfg *config.Config) {
			cfg.Allowlists = append(slices.Clone(cfg.Allowlists), extra(`^hunter`))
		}},
		{"a global regex held twice", func(cfg *config.Config) {
			cfg.Allowlists = append(slices.Clone(cfg.Allowlists), extra(releaseGlobalRegexes[1]))
		}},
		{"a curl-auth-user regex dropped", func(cfg *config.Config) {
			rule := cfg.Rules["curl-auth-user"]
			rule.Allowlists = nil
			cfg.Rules["curl-auth-user"] = rule
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := defaultRulesAlone(t).detector.Config
			tc.change(&cfg)
			if err := pinReleaseAllowlists(cfg); err == nil {
				t.Errorf("pinning a release with %s answered no error", tc.name)
			}
		})
	}
}

// The credential rules refuse each of credentialCanaries before they answer, so a set in which
// one of the regexes they anchor is left unanchored, as a release that holds it where the
// anchoring does not reach would leave it, is an error rather than a set that passes it; the
// command exits 2. The control is the set CredentialRules builds, which refuses every canary.
func TestTheCredentialRulesFailWhereAnUnanchoredRegexLetsACanaryPass(t *testing.T) {
	if err := credentialRules(t).refuseCredentialCanaries(); err != nil {
		t.Fatalf("the credential rules: %v, want every canary refused", err)
	}
	cases := []struct{ name, rule, regex string }{
		{"the global true, false or null value", "", globalBooleanValue},
		{"curl-auth-user's placeholder password", "curl-auth-user", curlPlaceholderPassword},
		{"curl-auth-user's variable password", "curl-auth-user", curlVariablePassword},
	}
	for _, pair := range curlPlaceholderPairs {
		cases = append(cases, struct{ name, rule, regex string }{"curl-auth-user's pair " + pair.old, "curl-auth-user", pair.old})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rules := credentialRules(t)
			unanchored := &config.Allowlist{Regexes: []*regexp.Regexp{regexp.MustCompile(tc.regex)}}
			if err := unanchored.Validate(); err != nil {
				t.Fatal(err)
			}
			if tc.rule == "" {
				rules.detector.Config.Allowlists = append(rules.detector.Config.Allowlists, unanchored)
			} else {
				rule := rules.detector.Config.Rules[tc.rule]
				rule.Allowlists = append(slices.Clone(rule.Allowlists), unanchored)
				rules.detector.Config.Rules[tc.rule] = rule
			}
			if err := rules.refuseCredentialCanaries(); err == nil {
				t.Errorf("a set with %s unanchored answered no error, want a canary it passes", tc.name)
			}
		})
	}
}
