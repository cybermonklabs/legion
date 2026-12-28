package leakguard

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zricethezav/gitleaks/v8/config"
	"github.com/zricethezav/gitleaks/v8/regexp"
)

func hashRun(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return base64.RawURLEncoding.EncodeToString(sum[:12])
}

func TestTheCredentialRulesRefuseASecretThatStartsWithTrueHoldsFalseOrEndsWithNull(t *testing.T) {
	t.Parallel()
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

func TestTheCredentialRulesRefuseACurlPasswordThatOnlyStartsWithAPlaceholder(t *testing.T) {
	t.Parallel()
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
		"$GITHUB_TOKEN:x-oauth-basic", `"${GITHUB_TOKEN}:x-oauth-basic"`, `"<token>:x-oauth-basic"`, "'<token>:x-oauth-basic'",
		"deploy:$DEPLOY_PASSWORD", `"deploy:${DEPLOY_PASSWORD}"`, "'deploy:$1'",
	} {
		if err := CheckCredentials(bound(t), "the rebuilt case", "curl -u "+form+" https://api.example/v1\n"); err != nil {
			t.Errorf("CheckCredentials of curl -u %s = %v, want it cleared", form, err)
		}
	}
	oauth := "x-oauth-basic" + hashRun("a password after the OAuth word")
	for _, form := range []string{"$DEPLOY_USER:" + oauth, `"<token>:` + oauth + `"`} {
		if err := CheckCredentials(bound(t), "the rebuilt case", "curl -u "+form+" https://api.example/v1\n"); err == nil {
			t.Errorf("CheckCredentials cleared curl -u %s…, a password that only starts with x-oauth-basic, want it refused", form[:min(len(form), 16)])
		}
	}
}

func TestTheCredentialRulesRefuseACurlPasswordThatOnlyStartsLikeAVariable(t *testing.T) {
	t.Parallel()
	defaults, rules := defaultRulesAlone(t), credentialRules(t)
	password := "$3cr3t" + hashRun("a curl password that starts like a variable")
	for _, form := range []string{"admin:" + password, "'admin:" + password + "'", `"admin:$31415926535"`} {
		t.Run(form[:min(len(form), 10)], func(t *testing.T) {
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
	for _, form := range []string{"deploy:$1", `"deploy:$1"`, "'deploy:$1'", "deploy:${12}", `"deploy:${12}"`, "'deploy:${12}'"} {
		if err := CheckCredentials(bound(t), "the rebuilt case", "curl -u"+" "+form+" https://api.example/v1\n"); err != nil {
			t.Errorf("CheckCredentials of curl -u %s = %v, want it cleared", form, err)
		}
	}
}

func TestTheCredentialRulesRefuseACurlPairThatOnlyStartsWithPlaceholders(t *testing.T) {
	t.Parallel()
	defaults, rules := defaultRulesAlone(t), credentialRules(t)
	secret := hashRun("a secret after a placeholder pair")
	for _, tc := range []struct {
		whole, start string
	}{
		{"<user>:<password>", "<user>:<pw>"},
		{"<deploy:password>", "<deploy:pw>"},
		{"deploy:[password]", "deploy:[password]"},
		{"$(cat /run/user):$(cat /run/pass)", "$(cat /run/user):$(cat /run/pass)"},
		{"{{user}}:{{password}}", "{{user}}:{{password}}"},
	} {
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

func TestTheCredentialRulesRefuseATokenAsTheCurlUser(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256([]byte("a token as the curl user"))
	for _, user := range []string{hex.EncodeToString(sum[:20]), "ghp_" + hex.EncodeToString(sum[:18])} {
		for _, form := range []string{user + ":x", user + ":changeme", user + ":$PASS", `"` + user + `:[password]"`} {
			if err := CheckCredentials(bound(t), "the rebuilt case", "curl -u"+" "+form+" https://api.example/v1\n"); err == nil {
				t.Errorf("CheckCredentials cleared curl -u %s…, want a token as the user refused", form[:12])
			}
		}
	}
	for _, form := range []string{
		"deploy:x", "deadbeef:changeme", "ci-bot:$PASS", `"deploy:[password]"`,
		`":$PAT"`, `":${AZURE_DEVOPS_PAT}"`, `":[token]"`,
	} {
		if err := CheckCredentials(bound(t), "the rebuilt case", "curl -u"+" "+form+" https://api.example/v1\n"); err != nil {
			t.Errorf("CheckCredentials of curl -u %s = %v, want it cleared", form, err)
		}
	}
}

func TestTheCredentialRulesReadASingleQuotedDollarAsALiteral(t *testing.T) {
	t.Parallel()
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

func TestTheCredentialRulesAnchorEveryCopyOfARegex(t *testing.T) {
	t.Parallel()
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

func TestTheCredentialRulesKeepGitleaksGlobalStopwords(t *testing.T) {
	t.Parallel()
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

func TestTheCredentialRulesFailWhereTheReleaseHoldsNoAllowlistTheyAnchor(t *testing.T) {
	t.Parallel()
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

func TestTheCredentialRulesPinTheReleaseAllowlistRegexes(t *testing.T) {
	t.Parallel()
	if err := pinReleaseAllowlists(defaultRulesAlone(t).detector.Config); err != nil {
		t.Fatalf("pinning the linked release's allowlists = %v, want them as pinned", err)
	}
	extra := func(source string) *config.Allowlist {
		return &config.Allowlist{Regexes: []*regexp.Regexp{regexp.MustCompile(source)}}
	}
	for _, tc := range []struct {
		name, regex string
		change      func(cfg *config.Config)
	}{
		{"a curl-auth-user regex added", `[^:]+:hunter`, func(cfg *config.Config) {
			rule := cfg.Rules["curl-auth-user"]
			rule.Allowlists = append(slices.Clone(rule.Allowlists), extra(`[^:]+:hunter`))
			cfg.Rules["curl-auth-user"] = rule
		}},
		{"a global regex added", `^hunter`, func(cfg *config.Config) {
			cfg.Allowlists = append(slices.Clone(cfg.Allowlists), extra(`^hunter`))
		}},
		{"a global regex held twice", releaseGlobalRegexes[1], func(cfg *config.Config) {
			cfg.Allowlists = append(slices.Clone(cfg.Allowlists), extra(releaseGlobalRegexes[1]))
		}},
		{"a curl-auth-user regex dropped", curlPlaceholderPassword, func(cfg *config.Config) {
			rule := cfg.Rules["curl-auth-user"]
			rule.Allowlists = nil
			cfg.Rules["curl-auth-user"] = rule
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := defaultRulesAlone(t).detector.Config
			tc.change(&cfg)
			err := pinReleaseAllowlists(cfg)
			if err == nil {
				t.Fatalf("pinning a release with %s answered no error", tc.name)
			}
			if !strings.Contains(err.Error(), strconv.Quote(tc.regex)) {
				t.Errorf("pinning a release with %s = %v, want the error to name %q", tc.name, err, tc.regex)
			}
		})
	}
}

func TestTheCredentialRulesPinEveryRulesAllowlists(t *testing.T) {
	t.Parallel()
	if err := pinReleaseAllowlists(defaultRulesAlone(t).detector.Config); err != nil {
		t.Fatalf("pinning the linked release's allowlists = %v, want them as pinned", err)
	}
	rebuilt := func(allowlist *config.Allowlist, regexes []*regexp.Regexp, stopWords []string) *config.Allowlist {
		return &config.Allowlist{
			Description:    allowlist.Description,
			MatchCondition: allowlist.MatchCondition,
			Commits:        allowlist.Commits,
			Paths:          allowlist.Paths,
			RegexTarget:    allowlist.RegexTarget,
			Regexes:        regexes,
			StopWords:      stopWords,
		}
	}
	changeRule := func(cfg *config.Config, id string, change func([]*config.Allowlist) []*config.Allowlist) {
		rule := cfg.Rules[id]
		rule.Allowlists = change(slices.Clone(rule.Allowlists))
		cfg.Rules[id] = rule
	}
	ruleWithNone := ""
	for _, id := range slices.Sorted(maps.Keys(defaultRulesAlone(t).detector.Config.Rules)) {
		if len(defaultRulesAlone(t).detector.Config.Rules[id].Allowlists) == 0 {
			ruleWithNone = id
			break
		}
	}
	for _, tc := range []struct {
		name, id string
		change   func(cfg *config.Config)
	}{
		{"a regex added to generic-api-key", "generic-api-key", func(cfg *config.Config) {
			changeRule(cfg, "generic-api-key", func(allowlists []*config.Allowlist) []*config.Allowlist {
				return append(allowlists, &config.Allowlist{Regexes: []*regexp.Regexp{regexp.MustCompile(`hunter`)}})
			})
		}},
		{"a stopword added to generic-api-key", "generic-api-key", func(cfg *config.Config) {
			changeRule(cfg, "generic-api-key", func(allowlists []*config.Allowlist) []*config.Allowlist {
				at := slices.IndexFunc(allowlists, func(allowlist *config.Allowlist) bool { return len(allowlist.StopWords) > 0 })
				allowlists[at] = rebuilt(allowlists[at], allowlists[at].Regexes, append(slices.Clone(allowlists[at].StopWords), "hunter"))
				return allowlists
			})
		}},
		{"an allowlist given to " + ruleWithNone, ruleWithNone, func(cfg *config.Config) {
			changeRule(cfg, ruleWithNone, func(allowlists []*config.Allowlist) []*config.Allowlist {
				return append(allowlists, &config.Allowlist{StopWords: []string{"hunter"}})
			})
		}},
		{"a stopword added to the global allowlist", "", func(cfg *config.Config) {
			cfg.Allowlists = slices.Clone(cfg.Allowlists)
			cfg.Allowlists[0] = rebuilt(cfg.Allowlists[0], cfg.Allowlists[0].Regexes, append(slices.Clone(cfg.Allowlists[0].StopWords), "hunter"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := defaultRulesAlone(t).detector.Config
			tc.change(&cfg)
			err := pinReleaseAllowlists(cfg)
			if err == nil {
				t.Fatalf("pinning a release with %s answered no error", tc.name)
			}
			names, held := "rule "+tc.id, allowlistDigest(cfg.Rules[tc.id].Allowlists)
			if tc.id == "" {
				names, held = "the global allowlists", allowlistDigest(cfg.Allowlists)
			}
			if !strings.Contains(err.Error(), names) {
				t.Errorf("pinning a release with %s = %v, want the error to name %s", tc.name, err, names)
			}
			if !strings.Contains(err.Error(), held) {
				t.Errorf("pinning a release with %s = %v, want the error to name the digest the release holds, %s", tc.name, err, held)
			}
			if pinned, ok := releaseAllowlistDigests[tc.id]; ok && !strings.Contains(err.Error(), pinned) {
				t.Errorf("pinning a release with %s = %v, want the error to name the pinned digest, %s", tc.name, err, pinned)
			}
		})
	}
	reordered := defaultRulesAlone(t).detector.Config
	changeRule(&reordered, "curl-auth-user", func(allowlists []*config.Allowlist) []*config.Allowlist {
		slices.Reverse(allowlists)
		for i, allowlist := range allowlists {
			regexes := slices.Clone(allowlist.Regexes)
			slices.Reverse(regexes)
			allowlists[i] = rebuilt(allowlist, regexes, allowlist.StopWords)
		}
		return allowlists
	})
	if err := pinReleaseAllowlists(reordered); err != nil {
		t.Errorf("pinning a release with curl-auth-user's allowlists and regexes reordered = %v, want no change", err)
	}
}

func TestTheCredentialRulesFailWhereAnUnanchoredRegexLetsACanaryPass(t *testing.T) {
	t.Parallel()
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
