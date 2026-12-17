package leakguard

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/zricethezav/gitleaks/v8/config"
	"github.com/zricethezav/gitleaks/v8/detect"
	"github.com/zricethezav/gitleaks/v8/regexp"
)

// CredentialRules is gitleaks' own default rule set, the gitleaks.toml that the linked release of
// gitleaks embeds (config.DefaultConfig), the rules `gitleaks detect` runs when no configuration
// names others, and one rule of this package's own beside them, for Dispatch's agent token
// (dispatchAgentTokenRule). Those rules detect credentials and private keys and nothing else: no
// private name, no customer, none of the deployment's rules and no shared check. Nobody here keeps
// a list of gitleaks' credential shapes; the release packages/daemon/go.mod pins, which
// .github/scripts/check-gitleaks-version.sh holds, decides what the default set holds. Seven
// allowlist regexes of the release are anchored, wherever it holds them, and every other stays as
// gitleaks writes it: the global allowlist's regex `(?i)^true|false|null$` anchors only its first
// and last words, so it lets through any secret that starts with true, holds false or ends with
// null (anchorGlobalBooleanValue), and curl-auth-user's six, for a placeholder, a variable or a
// pair of placeholders as the password, have no anchor at their end, read any user, a token among
// them, and read a single-quoted $ as a variable (anchorCurlAuthUserPasswords). The global
// allowlist's stopwords, the lower-case alphabet and a placeholder UUID, and its regexes for
// placeholders such as $VAR stay. Beside them the set allows three shapes no secret has that a rule
// matches (credentialAllowlists): a Dispatch document token, a personal token's id in a Dispatch
// act, and an SSH key's fingerprint. generic-api-key does not match a short or low-entropy password
// (its length and entropy bounds) or one that holds one of its stopwords, some 1,450 common words
// such as admin, so the set passes `PGPASSWORD=Admin…`.
//
// It is compiled as a deployment's rule file is (LoadRules): through a viper of this package's own,
// never the process's, and with the engine's inline `gitleaks:allow` escape turned off, so a text
// cannot exempt one of its own lines. A release whose global or curl-auth-user allowlist regexes,
// or whose allowlists of the global set or of any rule, are not the ones pinned
// (pinReleaseAllowlists), or a set that passes one of credentialCanaries, is an error, so a release
// that adds, drops or changes an allowlist, a regex or a stopword is read before it ships.
func CredentialRules() (*RuleSet, error) {
	rules, err := LoadRules([]byte(config.DefaultConfig + dispatchAgentTokenRule))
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

// credentialCanary is a credential that one allowlist regex gitleaks ships unanchored allows: what
// a refusal calls it, and its text.
type credentialCanary struct{ what, text string }

// credentialCanaries are the credentials the set must refuse, one or more for each regex
// CredentialRules anchors. Their secrets end in 16 characters of a hash, so no line of this file
// holds a value a scanner reads as a secret.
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

// refuseCredentialCanaries is an error naming the first of credentialCanaries that r passes.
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

// dispatchAgentTokenRule is the rule CredentialRules adds to gitleaks' default set, as a table of
// its rule file: a Dispatch agent token, `dsp_` and the 43 characters 32 random bytes take in
// URL-safe base64 with no padding (newAgentToken, packages/envoy/internal/dispatch/api/
// agent_tokens.go), the credential captured Dispatch text is the likeliest to hold. gitleaks'
// generic-api-key matches one only after a keyword and an assignment, so a bare one in prose
// passes the default set. The token is matched whole: between the start of a line or a character
// no token holds, and the end of a line or such a character, so 42 or 44 of its characters, or
// another prefix, are no match. The end of a line is tried first, so the newline after a token is
// left for a token at the start of the next line.
const dispatchAgentTokenRule = `
[[rules]]
id = "dispatch-agent-token"
description = "A Dispatch agent token: dsp_ and 43 URL-safe base64 characters."
regex = '''(?m)(?:^|[^0-9A-Za-z_-])(dsp_[0-9A-Za-z_-]{43})(?:$|[^0-9A-Za-z_-])'''
secretGroup = 1
keywords = ["dsp_"]
`

// globalBooleanValue is the regex of gitleaks' global allowlist for a value that is true, false or
// null. Its alternation binds looser than its anchors, so it allows any secret that starts with
// true, holds false or ends with null.
const globalBooleanValue = `(?i)^true|false|null$`

// wholeBooleanValue allows true, false or null only as the whole secret.
var wholeBooleanValue = regexp.MustCompile(`(?i)^(?:true|false|null)$`)

// releaseGlobalRegexes are the regexes of the global allowlist of the release packages/daemon/go.mod
// pins, as it writes them: globalBooleanValue, which CredentialRules anchors, and the others it
// keeps, each anchored at both ends already.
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

// releaseCurlAuthUserRegexes are the regexes of the allowlists of the release's curl-auth-user, as
// it writes them, every one of which CredentialRules anchors.
func releaseCurlAuthUserRegexes() []string {
	regexes := []string{curlPlaceholderPassword, curlVariablePassword}
	for _, pair := range curlPlaceholderPairs {
		regexes = append(regexes, pair.old)
	}
	return regexes
}

// pinReleaseAllowlists is an error where the regexes of cfg's global allowlists, or of its
// curl-auth-user's allowlists, are not exactly releaseGlobalRegexes or releaseCurlAuthUserRegexes,
// or where the allowlists of the global set or of any rule are not the ones releaseAllowlistDigests
// pins: a release that adds, drops or changes an allowlist, a regex or a stopword is read before it
// ships, since what it adds would allow what the anchors above, or a rule, refuse.
func pinReleaseAllowlists(cfg config.Config) error {
	if err := pinRegexes("gitleaks' global allowlists", cfg.Allowlists, releaseGlobalRegexes); err != nil {
		return err
	}
	if err := pinRegexes("the allowlists of gitleaks' rule curl-auth-user", cfg.Rules["curl-auth-user"].Allowlists, releaseCurlAuthUserRegexes()); err != nil {
		return err
	}
	return pinAllowlistDigests(cfg)
}

// releaseAllowlistDigests is the allowlistDigest of the global allowlists, under "", and of each
// rule's allowlists, under its id, in the release packages/daemon/go.mod pins; a rule it does not
// name has none.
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

// allowlistDigest is a SHA-256, in hexadecimal, of what allowlists allow: each one's condition,
// target, regexes, stopwords, paths and commits, each list sorted and the allowlists sorted, so an
// order change is no change.
func allowlistDigest(allowlists []*config.Allowlist) string {
	sources := func(regexes []*regexp.Regexp) []string {
		var each []string
		for _, re := range regexes {
			each = append(each, re.String())
		}
		return slices.Sorted(slices.Values(each))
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

// heldAllowlistDigests is the allowlistDigest of cfg's global allowlists, under "", and of the
// allowlists of each of its rules that has any, under its id.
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

// pinAllowlistDigests is an error naming every rule, and the global allowlists, whose allowlists
// in cfg are not the ones releaseAllowlistDigests pins, with the digest each holds beside the one
// pinned: after a gitleaks upgrade, the held digest is the new pin once what changed is read.
func pinAllowlistDigests(cfg config.Config) error {
	held := heldAllowlistDigests(cfg)
	var changed []string
	for id := range maps.Keys(held) {
		if held[id] != releaseAllowlistDigests[id] {
			changed = append(changed, id)
		}
	}
	for id := range maps.Keys(releaseAllowlistDigests) {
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

// pinRegexes is an error naming the regexes allowlists hold beside want, those of want they do not
// hold, and those they hold more than once, where they hold other than each of want once.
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

// anchorGlobalBooleanValue puts wholeBooleanValue in place of globalBooleanValue in cfg's global
// allowlists. It is an error that the release holds no such allowlist, so a release that changes
// it is read before it ships.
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

// curlPlaceholderPassword is the regex of the allowlist gitleaks' rule curl-auth-user ships for a
// placeholder password. It has no anchor after the word, so it allows any password that starts
// with x, test, token, pass, pwd, changeit, changeme or an asterisk.
const curlPlaceholderPassword = `[^:]+:(?:change(?:it|me)|pass(?:word)?|pwd|test|token|\*+|x+)`

// curlUser is a curl -u user that is no token: it holds a character no hexadecimal token holds, or
// is shorter than 20 characters, empty among them, as Azure DevOps writes a token as the password
// (`":$PAT"`), and the quotes of a quoted user or pair may stand round it. A user of 20 or more
// hexadecimal digits (and dashes, as a UUID writes them) is a credential whatever its password,
// which gitleaks' allowlists, reading any user, pass.
const curlUser = `['"]?(?:[^:'"]*[^0-9A-Fa-f:'"-][^:'"]*|[0-9A-Fa-f-]{0,19})['"]?`

// wholeCurlPlaceholderPassword allows those placeholders only as the whole password, after a user
// that is no token. The secret the rule takes is the user, a colon and the password, with the
// quotes round them where the command quotes the pair.
var wholeCurlPlaceholderPassword = regexp.MustCompile(`^` + curlUser + `:(?:change(?:it|me)|pass(?:word)?|pwd|test|token|\*+|x+)['"]?$`)

// curlTokenWithOAuthPassword allows a variable reference or a placeholder in angle brackets as the
// user and x-oauth-basic as the password: GitHub's documentation gives a token as the user and that
// fixed password (`"<token>:x-oauth-basic"`), and the unanchored placeholder regex allowed it for
// its leading x.
var curlTokenWithOAuthPassword = regexp.MustCompile(`^['"]?(?:\$\{?\w+\}?|<[^>]+>):x-oauth-basic['"]?$`)

// curlVariablePassword is the regex of the allowlist gitleaks' rule curl-auth-user ships for a
// password that is a variable reference. It has no anchor after the reference, and its name may
// start with a digit, so it allows any password that starts with $ and a word character.
const curlVariablePassword = `['"]?[^:]+['"]?:['"]?\$(?:\d|\w+|\{(?:\d|\w+)})['"]?`

// wholeCurlVariablePassword allows a password that is only a reference the shell expands, $NAME,
// ${NAME}, or a positional $1 or ${12}, after a user that is no token, where no single quote ends
// the password: unquoted or in double quotes.
var wholeCurlVariablePassword = regexp.MustCompile(`^` + curlUser + `:"?\$(?:\d|[A-Za-z_]\w*|\{(?:\d+|[A-Za-z_]\w*)\})"?$`)

// quotedCurlVariablePassword allows, in single quotes too, where the shell writes $ as it is, a
// password in only the forms gitleaks' global allowlist reads as a placeholder: $NAME in one case,
// ${NAME}, $1 or ${12}. Unbraced, a shell reads one digit as the positional, so `$31415` is $3 and
// the literal 1415.
var quotedCurlVariablePassword = regexp.MustCompile(`^` + curlUser + `:['"]?\$(?:\d|\{\d+\}|[A-Z_]+|[a-z_]+|\{(?:[A-Z_]+|[a-z_]+)\})['"]?$`)

// curlPlaceholderPairs are the other allowlist regexes gitleaks' rule curl-auth-user ships, each for
// a user and a password that are both placeholders: <user>:<password> or <user:password>,
// user:[password], $(command):$(command) and {{user}}:{{password}}. None has an anchor at its end,
// so each allows a password that starts with such a placeholder and goes on with a secret. Each is
// anchored to the whole secret, the quotes of a quoted pair included, and user:[password] to a
// user that is no token (curlUser).
var curlPlaceholderPairs = []struct {
	old   string
	whole *regexp.Regexp
}{
	{`['"]?<[^>]+>['"]?:['"]?<[^>]+>|<[^:]+:[^>]+>['"]?`, regexp.MustCompile(`^(?:['"]?<[^>]+>['"]?:['"]?<[^>]+>['"]?|['"]?<[^:]+:[^>]+>['"]?)$`)},
	{`[^:]+:\[[^]]+]`, regexp.MustCompile(`^` + curlUser + `:\[[^]]+\]['"]?$`)},
	{`\$\([^)]+\):\$\([^)]+\)`, regexp.MustCompile(`^['"]?\$\([^)]+\):\$\([^)]+\)['"]?$`)},
	{`['"]?\$?{{[^}]+}}['"]?:['"]?\$?{{[^}]+}}['"]?`, regexp.MustCompile(`^['"]?\$?{{[^}]+}}['"]?:['"]?\$?{{[^}]+}}['"]?$`)},
}

// anchorCurlAuthUserPasswords puts wholeCurlPlaceholderPassword and curlTokenWithOAuthPassword in
// place of curlPlaceholderPassword, wholeCurlVariablePassword and quotedCurlVariablePassword in
// place of curlVariablePassword, and each of curlPlaceholderPairs' anchored regexes in place of its
// own, in the allowlists of rules' curl-auth-user. It is an error that the release holds one of
// those regexes nowhere, so a release that changes one is read before it ships.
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

// replaceAllowlistRegex answers allowlists with every one that holds the regex old rebuilt to hold
// the regexes with in its place, each time it holds it, and its other checks unchanged; and whether
// any held old. A rebuilt allowlist is a new one, since Validate keeps the regex it joined from the
// ones an allowlist held when it ran.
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

// credentialAllowlists are the allowlists CredentialRules adds to gitleaks' own, each a shape
// gitleaks' rule generic-api-key matches after a keyword (token, key) and an assignment, and that
// no secret has: the rule reads the word before the assignment as a key's name and what follows
// as its secret. Each reads the rule's whole match (regexTarget "match"), not the secret it found,
// and allows a match that is the shape and nothing around it: so any other secret, on the same
// line as such a shape or not, is matched as before. Each is a global allowlist, so it holds for
// every rule, and every rule stays. Each call makes new ones, since Validate writes into them.
//
//   - A Dispatch document token, `sha256:` and 64 lowercase hexadecimal digits, the token a
//     document's version, text and blocks carry, which a rebuilt case's captured Dispatch text
//     holds wherever it read a document. The rule matches it after the word token ("token
//     sha256:<64 digits>"), reading `sha256` as the end of the key's name and the colon as its
//     assignment, so the secret it finds is the 64 digits alone. The match must end in `sha256:`,
//     exactly 64 lowercase hexadecimal digits, at most one period and at most the one character
//     the rule ends a secret on, which leaves the secret those 64 digits after `sha256:` and
//     nothing else, or those digits and the period of a sentence they end, which the rule reads
//     as part of the secret.
//   - A personal token's id in a Dispatch act, the JSON member `"token_id":"<uuid>"`
//     (model.ActorAct's TokenID, packages/envoy/internal/dispatch/model/model.go): the id of the
//     token an actor acted under, not the token. The match must be, from its start, the member's
//     name and the canonical lowercase UUID with nothing else around them, in one of two forms:
//     the member as JSON writes it, its colon and the UUID in quotes; or the member as the
//     rebuild stage's scan feeds it (credential-scans.ts scanString), each quoted part of a string
//     on a line of its own, so the name, a line of its colon alone (white space around it) and a
//     line of the UUID alone. So the UUID as the value of any other name (a share link's
//     `?token=<uuid>`, `my_token_id`) is matched as before.
//   - An SSH key's fingerprint after the word key, `key SHA256:` and the 43 base64 characters of
//     a public key's hash, as `ssh-keygen -l` and GitHub write one. The match must be the word key,
//     white space, `SHA256:` and exactly 43 base64 characters, from its start, at most one period
//     (a sentence it ends) and at most the one character the rule ends a secret on.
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
//
// It scans the text in fragments (credentialFragments) of at most credentialFragmentBytes, each
// after the first starting at least credentialOverlapBytes before the end of the one before it: the
// engine places each match it finds by a walk over every newline of the fragment
// (gitleaks' detect.location), so a match costs the fragment's lines, and over a whole text of
// many mebibytes and many matches that walk is the scan's time. A match the overlap holds is found
// in two fragments and reported once.
func (r *RuleSet) Credentials(ctx context.Context, text string) ([]CredentialFinding, error) {
	return r.credentials(ctx, text, credentialFragmentBytes, credentialOverlapBytes)
}

// The bounds of the fragments Credentials scans a text in. A fragment holds at most 256 KiB, but
// for one line longer than that, which is a fragment of its own. The overlap of two fragments
// holds at least 32 KiB of whole lines, past the longest match of a multi-line rule of the set:
// private-key's PEM key, whose regex stops at the first `KEY-----` after its 64 characters or more,
// and which for the largest RSA key OpenSSL writes, 16384 bits, is about 12.6 KB; the curl rules,
// which span the curl line and at most 5 more; and kubernetes-secret-yaml, which spans about 300
// bytes and the white space after them.
const (
	credentialFragmentBytes = 256 << 10
	credentialOverlapBytes  = 32 << 10
)

// credentials is Credentials with the fragments' bounds given: each fragment at most bound bytes,
// and the overlap of two at least overlap bytes.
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

// textFragment is a run of whole lines of a text: the line it starts on, counted from 0, and its
// text, the newline of its last line included.
type textFragment struct {
	firstLine int
	text      string
}

// credentialFragments cuts whole into fragments of whole lines, each of at most bound bytes but
// for one line longer than that, which is one fragment alone. Each fragment after the first starts
// at the latest line whose start leaves at least overlap bytes of the fragment before it in both,
// or at the second line of the fragment before it where that one holds fewer; so a match of at
// most overlap bytes that starts in one fragment and ends past it is whole in the next. Where the
// line after a fragment does not fit in a fragment from there, the next fragment starts at the
// first line from which that line fits, or at that line itself where none does, and so holds less
// of the fragment before it: a fragment from there would end where the one before ends, and hold
// only lines that one holds, so it would find nothing that one does not, and the fragments after
// it would scan the lines before the long line again from each line of the overlap in turn. So
// each fragment ends past the one before it. A text of at most bound bytes is one fragment, the
// whole text.
func credentialFragments(whole *recordText, bound, overlap int) []textFragment {
	lines := len(whole.newlines) + 1
	// past is the offset past line k, its newline included.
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

// CheckCredentials is the check of text, a write of what, by gitleaks' default rule set and the rule
// of Dispatch's agent token, with the allowlists of a Dispatch document token, a personal token's
// id and an SSH key's fingerprint (CredentialRules):
// no shared check, no private-name rule, no visibility read and no read of any environment.
// `legion leak-check credentials` runs it over a text that may stay inside the company but must
// hold no secret, such as a rebuilt case a build bucket holds for its runs.
//
// It answers nil where no rule matches; a *Refusal by byCredentialRules whose report is one line
// for each finding, "line <n>: <rule id>", to maxLinesShown lines and one more that counts the rest
// (shownReport), then "rules: <id>,<id>", the id of every rule that matched, each once and in
// order, however many findings there are; never the text that matched or the line it stands on,
// since a caller may keep the report where the text must not go; and a *SetupFailure where the
// rules did not compile or the scan did not finish.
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
