package leakguard

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/zricethezav/gitleaks/v8/config"
	"github.com/zricethezav/gitleaks/v8/detect"
	"github.com/zricethezav/gitleaks/v8/regexp"
)

// CredentialRules is gitleaks' own default rule set: the gitleaks.toml that the linked release of
// gitleaks embeds (config.DefaultConfig), the rules `gitleaks detect` runs when no configuration
// names others. Those rules detect credentials and private keys and nothing else: no private name,
// no customer, none of the deployment's rules and no shared check. Nobody here writes or keeps a
// list of credential shapes; the release packages/daemon/go.mod pins, which
// .github/scripts/check-gitleaks-version.sh holds, decides what the set holds. The one value it
// allows that a default rule matches is a Dispatch document token (documentTokenAllowlist).
//
// It is compiled as a deployment's rule file is (LoadRules): through a viper of this package's own,
// never the process's, and with the engine's inline `gitleaks:allow` escape turned off, so a text
// cannot exempt one of its own lines.
func CredentialRules() (*RuleSet, error) {
	rules, err := LoadRules([]byte(config.DefaultConfig))
	if err != nil {
		return nil, err
	}
	allowlist := documentTokenAllowlist()
	if err := allowlist.Validate(); err != nil {
		return nil, fmt.Errorf("the document token's allowlist: %w", err)
	}
	rules.detector.Config.Allowlists = append(rules.detector.Config.Allowlists, allowlist)
	return rules, nil
}

// documentTokenAllowlist allows a Dispatch document token, `sha256:` and 64 lowercase hexadecimal
// digits, the token a document's version, text and blocks carry, which a rebuilt case's captured
// Dispatch text holds wherever it read a document. gitleaks' rule generic-api-key matches it after
// the word token ("token sha256:<64 digits>"): it reads `sha256` as the end of the key's name and
// the colon as its assignment, so the secret it finds is the 64 digits alone, without the prefix.
// So the allowlist reads the rule's whole match (regexTarget "match"), not that secret: the match
// must end in `sha256:`, exactly 64 lowercase hexadecimal digits and at most the one character
// the rule ends a secret on, which leaves the secret those 64 digits after `sha256:` and nothing
// else. Any other secret, on the same line as such a token or not, is matched as before. It is a
// global allowlist, so it holds for every rule, and every default rule stays. Each call makes a
// new one, since Validate writes into it.
func documentTokenAllowlist() *config.Allowlist {
	return &config.Allowlist{
		Description: "a Dispatch document token: sha256: and 64 lowercase hexadecimal digits",
		RegexTarget: "match",
		Regexes:     []*regexp.Regexp{regexp.MustCompile(`sha256:[0-9a-f]{64}(?:[\x60'"\s;]|\\[nr])?$`)},
	}
}

// CredentialFinding is one match of a rule in a text: the id of the gitleaks rule that matched
// and the line of the text, counted from 1, that its match starts on. It holds nothing of the text,
// so a report of it can go where the text must not.
type CredentialFinding struct {
	Rule string
	Line int
}

// Credentials is the pass of the set over text, answered as the rules that matched and the lines
// their matches start on: each pair once, in the order of the line and then of the rule's id, and
// nil where no rule matches. It keeps nothing of what matched. A text carries no path, so no path
// rule of the set matches it. Its error is a scan that did not finish: the context ended under it,
// which stops the engine's own loop and leaves it answering no finding, so the error is answered
// rather than a text that holds nothing (RuleSet.scan).
func (r *RuleSet) Credentials(ctx context.Context, text string) ([]CredentialFinding, error) {
	findings := r.detector.DetectContext(ctx, detect.Fragment{Raw: text})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(findings) == 0 {
		return nil, nil
	}
	lines := newRecordText(text)
	found := make([]CredentialFinding, len(findings))
	for i := range findings {
		found[i] = CredentialFinding{Rule: findings[i].RuleID, Line: r.place(lines, &findings[i]).line + 1}
	}
	slices.SortFunc(found, func(a, b CredentialFinding) int {
		return cmp.Or(cmp.Compare(a.Line, b.Line), strings.Compare(a.Rule, b.Rule))
	})
	return slices.Compact(found), nil
}

// CheckCredentials is the check of text, a write of what, by gitleaks' default rules alone, with
// the one allowlist of a Dispatch document token (CredentialRules): no shared check, no
// private-name rule, no visibility read and no read of any
// environment. `legion leak-check credentials` runs it over a text that may stay inside the
// company but must hold no secret, such as a rebuilt case a build bucket holds for its runs.
//
// It answers nil where no rule matches; a *Refusal by byCredentialRules whose report is one line
// for each finding, "line <n>: <rule id>", to maxLinesShown lines and one more that counts the rest
// (shownReport), never the text that matched or the line it stands on, since a caller may keep the
// report where the text must not go; and a *SetupFailure where the rules did not compile or the
// scan did not finish.
func CheckCredentials(ctx context.Context, what, text string) error {
	rules, err := CredentialRules()
	if err != nil {
		return &SetupFailure{What: what, Why: "gitleaks' default rules did not compile", Err: err}
	}
	found, err := rules.Credentials(ctx, text)
	if err != nil {
		return &SetupFailure{What: what, Why: "gitleaks' default rules did not finish", Err: err}
	}
	if len(found) == 0 {
		return nil
	}
	var report shownReport
	for _, finding := range found {
		report.add(fmt.Sprintf("line %d: %s", finding.Line, finding.Rule))
	}
	return &Refusal{What: what, By: byCredentialRules, Lines: report.lines()}
}
