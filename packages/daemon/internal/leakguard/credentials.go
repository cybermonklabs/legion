package leakguard

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/zricethezav/gitleaks/v8/config"
	"github.com/zricethezav/gitleaks/v8/detect"
	"github.com/zricethezav/gitleaks/v8/regexp"
)

func CredentialRules() (*RuleSet, error) {
	rules, err := loadRules([]byte(config.DefaultConfig + dispatchAgentTokenRule))
	if err != nil {
		return nil, err
	}
	if err := pinReleaseAllowlists(rules.detector.Config); err != nil {
		return nil, err
	}
	if err := anchorGlobalBooleanValue(&rules.detector.Config); err != nil {
		return nil, err
	}
	if err := anchorCurlAuthUserPasswords(rules.detector.Config.Rules); err != nil {
		return nil, err
	}
	for _, allowlist := range credentialAllowlists() {
		if err := allowlist.Validate(); err != nil {
			return nil, fmt.Errorf("the allowlist of %s: %w", allowlist.Description, err)
		}
		rules.detector.Config.Allowlists = append(rules.detector.Config.Allowlists, allowlist)
	}
	if err := rules.refuseCredentialCanaries(); err != nil {
		return nil, err
	}
	return rules, nil
}

type credentialCanary struct{ what, text string }

func credentialCanaries() []credentialCanary {
	run := func(seed string) string {
		sum := sha256.Sum256([]byte(seed))
		return base64.RawURLEncoding.EncodeToString(sum[:12])
	}
	hexToken := func(seed string) string {
		sum := sha256.Sum256([]byte(seed))
		return hex.EncodeToString(sum[:20])
	}
	return []credentialCanary{
		{"a PGPASSWORD that starts with true", "PGPASSWORD=True" + run("a canary that starts with true") + " psql"},
		{"a password that holds false", "mysqladmin --password=" + run("a canary that holds false") + "false status"},
		{"an api_key that ends with null", "api_key: " + run("a canary that ends with null") + "null"},
		{"a curl -u password that starts with x", "curl -u deploy:x" + run("a canary that starts with x") + " https://api.example"},
		{"a curl -u password that starts like a variable", "curl -u" + " 'admin:$3cr3t" + run("a canary that starts like a variable") + "' https://api.example"},
		{"a single-quoted curl -u password of $ and mixed case", "curl -u" + " 'admin:$Secret" + hexToken("a canary of a single-quoted literal")[:16] + "' https://api.example"},
		{"a curl -u token user with a placeholder password", "curl -u " + hexToken("a canary token user with x") + ":x https://api.example"},
		{"a curl -u token user with a variable password", "curl -u " + hexToken("a canary token user with a variable") + ":$PASS https://api.example"},
		{"a curl -u token user with a bracketed password", "curl -u" + ` "` + hexToken("a canary token user with brackets") + `:[password]" https://api.example`},
		{"a curl -u pair that starts with <user>:<pw>", "curl -u" + ` "<user>:<pw>` + run("a canary after angle brackets") + `" https://api.example`},
		{"a curl -u pair that starts with user:[password]", "curl -u" + ` "deploy:[password]` + run("a canary after square brackets") + `" https://api.example`},
		{"a curl -u pair that starts with $(command):$(command)", "curl -u" + ` "$(cat /run/user):$(cat /run/pass)` + run("a canary after command substitutions") + `" https://api.example`},
		{"a curl -u pair that starts with {{user}}:{{password}}", "curl -u" + ` "{{user}}:{{password}}` + run("a canary after templates") + `" https://api.example`},
	}
}

func (r *RuleSet) refuseCredentialCanaries() error {
	for _, canary := range credentialCanaries() {
		found, err := r.Credentials(context.Background(), canary.text+"\n")
		if err != nil {
			return err
		}
		if len(found) == 0 {
			return fmt.Errorf("the credential rules pass %s, which an unanchored allowlist of gitleaks allows", canary.what)
		}
	}
	return nil
}

const dispatchAgentTokenRule = `
[[rules]]
id = "dispatch-agent-token"
description = "A Dispatch agent token: dsp_ and 43 URL-safe base64 characters."
regex = '''(?m)(?:^|[^0-9A-Za-z_-])(dsp_[0-9A-Za-z_-]{43})(?:$|[^0-9A-Za-z_-])'''
secretGroup = 1
keywords = ["dsp_"]
`

const globalBooleanValue = `(?i)^true|false|null$`

var wholeBooleanValue = regexp.MustCompile(`(?i)^(?:true|false|null)$`)

var releaseGlobalRegexes = []string{
	globalBooleanValue,
	`^(?i:a+|b+|c+|d+|e+|f+|g+|h+|i+|j+|k+|l+|m+|n+|o+|p+|q+|r+|s+|t+|u+|v+|w+|x+|y+|z+|\*+|\.+)$`,
	`^\$(?:\d+|{\d+})$`,
	`^\$(?:[A-Z_]+|[a-z_]+)$`,
	`^\${(?:[A-Z_]+|[a-z_]+)}$`,
	`^\{\{[ \t]*[\w ().|]+[ \t]*}}$`,
	`^\$\{\{[ \t]*(?:(?:env|github|secrets|vars)(?:\.[A-Za-z]\w+)+[\w "'&./=|]*)[ \t]*}}$`,
	`^%(?:[A-Z_]+|[a-z_]+)%$`,
	`^%[+\-# 0]?[bcdeEfFgGoOpqstTUvxX]$`,
	`^\{\d{0,2}}$`,
	`^@(?:[A-Z_]+|[a-z_]+)@$`,
	`^/Users/(?i)[a-z0-9]+/[\w .-/]+$`,
	`^/(?:bin|etc|home|opt|tmp|usr|var)/[\w ./-]+$`,
}

func releaseCurlAuthUserRegexes() []string {
	regexes := []string{curlPlaceholderPassword, curlVariablePassword}
	for _, pair := range curlPlaceholderPairs {
		regexes = append(regexes, pair.old)
	}
	return regexes
}

func pinReleaseAllowlists(cfg config.Config) error {
	if err := pinRegexes("gitleaks' global allowlists", cfg.Allowlists, releaseGlobalRegexes); err != nil {
		return err
	}
	if err := pinRegexes("the allowlists of gitleaks' rule curl-auth-user", cfg.Rules["curl-auth-user"].Allowlists, releaseCurlAuthUserRegexes()); err != nil {
		return err
	}
	return pinAllowlistDigests(cfg)
}

var releaseAllowlistDigests = map[string]string{
	"":                       "590fa8abd8e3fca43ba91db8010a3d9b3cd41a025bf306c8c80bc2549af9a647",
	"aws-access-token":       "03834869aeaa4c5042c73d4b3fedf4a602493e83ca7b3843c89b0e1fedf774f2",
	"curl-auth-user":         "dba3832337914886247ec2ab4c45782fc44c7af4b26f8878b4a5e317b377981f",
	"gcp-api-key":            "f0222198eb056318f0fe0e09b64e122c8acb5023d2c809d3d6a68ede3c39b599",
	"generic-api-key":        "430bd02535259d4b926af198a920ce5f2bcb5d029785b690deb691c007f1bb2e",
	"github-app-token":       "520276ee531931d5ec7e9ca404cabeab28f656a3cc3df05ea30e8871694bc2b4",
	"github-pat":             "520276ee531931d5ec7e9ca404cabeab28f656a3cc3df05ea30e8871694bc2b4",
	"kubernetes-secret-yaml": "20504822218a0b548ed951582f35bc928bc46af1131d448f7eaf6a03ae5310e6",
	"nuget-config-password":  "65b9203466f4ae8df3c0300247684702c4b2ba226b29c24a06c91c8943f59769",
	"vault-service-token":    "3fd1169de19efb859877afb7eaf4b6bddebb227901ddc7c620b75efee48e2457",
}

func allowlistDigest(allowlists []*config.Allowlist) string {
	sources := func(regexes []*regexp.Regexp) []string {
		var each []string
		for _, re := range regexes {
			each = append(each, re.String())
		}
		slices.Sort(each)
		return each
	}
	var each []string
	for _, allowlist := range allowlists {
		each = append(each, fmt.Sprintf("condition %v\ntarget %q\nregexes %q\nstopwords %q\npaths %q\ncommits %q",
			allowlist.MatchCondition, allowlist.RegexTarget, sources(allowlist.Regexes),
			slices.Sorted(slices.Values(allowlist.StopWords)), sources(allowlist.Paths),
			slices.Sorted(slices.Values(allowlist.Commits))))
	}
	slices.Sort(each)
	sum := sha256.Sum256([]byte(strings.Join(each, "\n\x00\n")))
	return hex.EncodeToString(sum[:])
}

func heldAllowlistDigests(cfg config.Config) map[string]string {
	held := map[string]string{}
	if len(cfg.Allowlists) > 0 {
		held[""] = allowlistDigest(cfg.Allowlists)
	}
	for id, rule := range cfg.Rules {
		if len(rule.Allowlists) > 0 {
			held[id] = allowlistDigest(rule.Allowlists)
		}
	}
	return held
}

func pinAllowlistDigests(cfg config.Config) error {
	held := heldAllowlistDigests(cfg)
	var changed []string
	for id := range held {
		if held[id] != releaseAllowlistDigests[id] {
			changed = append(changed, id)
		}
	}
	for id := range releaseAllowlistDigests {
		if _, ok := held[id]; !ok {
			changed = append(changed, id)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	slices.Sort(changed)
	names := make([]string, len(changed))
	digests := make([]string, len(changed))
	for i, id := range changed {
		names[i] = "rule " + id
		if id == "" {
			names[i] = "the global allowlists"
		}
		digests[i] = fmt.Sprintf("%s: held %s, pinned %s", names[i], cmp.Or(held[id], "none"), cmp.Or(releaseAllowlistDigests[id], "none"))
	}
	return fmt.Errorf("gitleaks' allowlists of %s are not the ones this package pins (%s); after a gitleaks upgrade, "+
		"read what it changed in those allowlists, then put each held digest, which heldAllowlistDigests computes "+
		"for the linked release, in releaseAllowlistDigests", strings.Join(names, ", "), strings.Join(digests, "; "))
}

func pinRegexes(what string, allowlists []*config.Allowlist, want []string) error {
	var held []string
	for _, allowlist := range allowlists {
		for _, re := range allowlist.Regexes {
			held = append(held, re.String())
		}
	}
	if slices.Equal(slices.Sorted(slices.Values(held)), slices.Sorted(slices.Values(want))) {
		return nil
	}
	added := slices.DeleteFunc(slices.Clone(held), func(re string) bool { return slices.Contains(want, re) })
	dropped := slices.DeleteFunc(slices.Clone(want), func(re string) bool { return slices.Contains(held, re) })
	var repeated []string
	for i, re := range held {
		if slices.Contains(held[:i], re) && !slices.Contains(repeated, re) {
			repeated = append(repeated, re)
		}
	}
	return fmt.Errorf("%s hold %d regexes where this package pins %d: added %q, dropped %q, repeated %q", what, len(held), len(want), added, dropped, repeated)
}

func anchorGlobalBooleanValue(cfg *config.Config) error {
	allowlists, found, err := replaceAllowlistRegex(cfg.Allowlists, globalBooleanValue, wholeBooleanValue)
	if err != nil {
		return fmt.Errorf("gitleaks' global allowlist: %w", err)
	}
	if !found {
		return fmt.Errorf("gitleaks' global allowlists hold no %s", globalBooleanValue)
	}
	cfg.Allowlists = allowlists
	return nil
}

const curlPlaceholderPassword = `[^:]+:(?:change(?:it|me)|pass(?:word)?|pwd|test|token|\*+|x+)`

const curlUser = `['"]?(?:[^:'"]*[^0-9A-Fa-f:'"-][^:'"]*|[0-9A-Fa-f-]{0,19})['"]?`

var wholeCurlPlaceholderPassword = regexp.MustCompile(`^` + curlUser + `:(?:change(?:it|me)|pass(?:word)?|pwd|test|token|\*+|x+)['"]?$`)

var curlTokenWithOAuthPassword = regexp.MustCompile(`^['"]?(?:\$\{?\w+\}?|<[^>]+>):x-oauth-basic['"]?$`)

const curlVariablePassword = `['"]?[^:]+['"]?:['"]?\$(?:\d|\w+|\{(?:\d|\w+)})['"]?`

var wholeCurlVariablePassword = regexp.MustCompile(`^` + curlUser + `:"?\$(?:\d|[A-Za-z_]\w*|\{(?:\d+|[A-Za-z_]\w*)\})"?$`)

var quotedCurlVariablePassword = regexp.MustCompile(`^` + curlUser + `:['"]?\$(?:\d|\{\d+\}|[A-Z_]+|[a-z_]+|\{(?:[A-Z_]+|[a-z_]+)\})['"]?$`)

var curlPlaceholderPairs = []struct {
	old   string
	whole *regexp.Regexp
}{
	{`['"]?<[^>]+>['"]?:['"]?<[^>]+>|<[^:]+:[^>]+>['"]?`, regexp.MustCompile(`^(?:['"]?<[^>]+>['"]?:['"]?<[^>]+>['"]?|['"]?<[^:]+:[^>]+>['"]?)$`)},
	{`[^:]+:\[[^]]+]`, regexp.MustCompile(`^` + curlUser + `:\[[^]]+\]['"]?$`)},
	{`\$\([^)]+\):\$\([^)]+\)`, regexp.MustCompile(`^['"]?\$\([^)]+\):\$\([^)]+\)['"]?$`)},
	{`['"]?\$?{{[^}]+}}['"]?:['"]?\$?{{[^}]+}}['"]?`, regexp.MustCompile(`^['"]?\$?{{[^}]+}}['"]?:['"]?\$?{{[^}]+}}['"]?$`)},
}

func anchorCurlAuthUserPasswords(rules map[string]config.Rule) error {
	const id = "curl-auth-user"
	type swap struct {
		old  string
		with []*regexp.Regexp
	}
	swaps := []swap{
		{curlPlaceholderPassword, []*regexp.Regexp{wholeCurlPlaceholderPassword, curlTokenWithOAuthPassword}},
		{curlVariablePassword, []*regexp.Regexp{wholeCurlVariablePassword, quotedCurlVariablePassword}},
	}
	for _, pair := range curlPlaceholderPairs {
		swaps = append(swaps, swap{pair.old, []*regexp.Regexp{pair.whole}})
	}
	rule := rules[id]
	for _, swap := range swaps {
		allowlists, found, err := replaceAllowlistRegex(rule.Allowlists, swap.old, swap.with...)
		if err != nil {
			return fmt.Errorf("the allowlists of %s: %w", id, err)
		}
		if !found {
			return fmt.Errorf("gitleaks' rule %s has no allowlist that holds %s", id, swap.old)
		}
		rule.Allowlists = allowlists
	}
	rules[id] = rule
	return nil
}

func replaceAllowlistRegex(allowlists []*config.Allowlist, old string, with ...*regexp.Regexp) ([]*config.Allowlist, bool, error) {
	replaced := slices.Clone(allowlists)
	found := false
	for i, allowlist := range allowlists {
		if !slices.ContainsFunc(allowlist.Regexes, func(re *regexp.Regexp) bool { return re.String() == old }) {
			continue
		}
		found = true
		var regexes []*regexp.Regexp
		for _, re := range allowlist.Regexes {
			if re.String() == old {
				regexes = append(regexes, with...)
			} else {
				regexes = append(regexes, re)
			}
		}
		rebuilt := &config.Allowlist{
			Description:    allowlist.Description,
			MatchCondition: allowlist.MatchCondition,
			Commits:        allowlist.Commits,
			Paths:          allowlist.Paths,
			RegexTarget:    allowlist.RegexTarget,
			Regexes:        regexes,
			StopWords:      allowlist.StopWords,
		}
		if err := rebuilt.Validate(); err != nil {
			return nil, true, err
		}
		replaced[i] = rebuilt
	}
	return replaced, found, nil
}

func credentialAllowlists() []*config.Allowlist {
	const end = `\.?(?:[\x60'"\s;]|\\[nr])?$`
	const uuid = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`
	return []*config.Allowlist{
		{
			Description: "a Dispatch document token: sha256: and 64 lowercase hexadecimal digits",
			RegexTarget: "match",
			Regexes:     []*regexp.Regexp{regexp.MustCompile(`sha256:[0-9a-f]{64}` + end)},
		},
		{
			Description: `a personal token's id in a Dispatch act: "token_id":"<uuid>", as JSON or as the scan's split lines`,
			RegexTarget: "match",
			Regexes: []*regexp.Regexp{regexp.MustCompile(
				`^token_id(?:"\s*:\s*"` + uuid + `"?|\n[ \t]*:[ \t]*\n` + uuid + `\n?)$`)},
		},
		{
			Description: "an SSH key's fingerprint: key SHA256: and 43 base64 characters",
			RegexTarget: "match",
			Regexes:     []*regexp.Regexp{regexp.MustCompile(`^(?i:key)[ \t]+SHA256:[A-Za-z0-9+/]{43}` + end)},
		},
	}
}

type CredentialFinding struct {
	Rule string
	Line int
}

func (r *RuleSet) Credentials(ctx context.Context, text string) ([]CredentialFinding, error) {
	return r.credentials(ctx, text, credentialFragmentBytes, credentialOverlapBytes)
}

const (
	credentialFragmentBytes = 256 << 10
	credentialOverlapBytes  = 32 << 10
)

func (r *RuleSet) credentials(ctx context.Context, text string, bound, overlap int) ([]CredentialFinding, error) {
	var found []CredentialFinding
	for _, fragment := range credentialFragments(newRecordText(text), bound, overlap) {
		findings := r.detector.DetectContext(ctx, detect.Fragment{Raw: fragment.text})
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(findings) == 0 {
			continue
		}
		lines := newRecordText(fragment.text)
		for i := range findings {
			line := fragment.firstLine + r.place(lines, &findings[i]).line + 1
			found = append(found, CredentialFinding{Rule: findings[i].RuleID, Line: line})
		}
	}
	if len(found) == 0 {
		return nil, nil
	}
	slices.SortFunc(found, func(a, b CredentialFinding) int {
		return cmp.Or(cmp.Compare(a.Line, b.Line), strings.Compare(a.Rule, b.Rule))
	})
	return slices.Compact(found), nil
}

type textFragment struct {
	firstLine int
	text      string
}

func credentialFragments(whole *recordText, bound, overlap int) []textFragment {
	lines := len(whole.newlines) + 1
	past := func(k int) int {
		if k < len(whole.newlines) {
			return whole.newlines[k] + 1
		}
		return len(whole.text)
	}
	var fragments []textFragment
	for first := 0; ; {
		begin, last := whole.start(first), first
		for last+1 < lines && past(last+1)-begin <= bound {
			last++
		}
		fragments = append(fragments, textFragment{firstLine: first, text: whole.text[begin:past(last)]})
		if last+1 == lines {
			return fragments
		}
		next := last + 1
		for next > first+1 && past(last)-whole.start(next) < overlap {
			next--
		}
		for next <= last && past(last+1)-whole.start(next) > bound {
			next++
		}
		first = next
	}
}

func CheckCredentials(ctx context.Context, what, text string) error {
	rules, err := CredentialRules()
	if err != nil {
		return &SetupFailure{What: what, Why: "the credential rules did not compile", Err: err}
	}
	found, err := rules.Credentials(ctx, text)
	if err != nil {
		return &SetupFailure{What: what, Why: "the credential rules did not finish", Err: err}
	}
	if len(found) == 0 {
		return nil
	}
	var report shownReport
	ids := make([]string, len(found))
	for i, finding := range found {
		report.add(fmt.Sprintf("line %d: %s", finding.Line, finding.Rule))
		ids[i] = finding.Rule
	}
	slices.Sort(ids)
	lines := append(report.lines(), "rules: "+strings.Join(slices.Compact(ids), ","))
	return &Refusal{What: what, By: byCredentialRules, Lines: lines}
}
