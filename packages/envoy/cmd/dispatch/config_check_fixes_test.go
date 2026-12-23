package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Unsetting a refused or open member must not remove a companion requirement. Accepted-value
// fixes also catch dependencies that are open rather than unconditionally refused.
func TestConfigCheckNamesOnlyWhatEveryFixOfARefusedSettingStillRefuses(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"DATABASE_URL":         "postgres://dispatch@127.0.0.1:5432/dispatch",
		"DISPATCH_AGENT_TOKEN": "agent-token",
		"XDG_CONFIG_HOME":      t.TempDir(),
	}
	if named := reported(r1ConfigCheck(base)); len(named) > 0 {
		t.Fatalf("config check refuses the base every case is read beside:\n%s", r1List(named))
	}
	groups := r1Groups(t)
	fixes := r1AcceptedValues(t, groups)
	r1CheckCoverage(t, groups, fixes)
	for _, group := range groups {
		t.Run(group.name+": whole", func(t *testing.T) {
			t.Parallel()
			env := r1Env(base, group.whole)
			if named := reported(r1ConfigCheck(env)); len(named) > 0 {
				t.Fatalf("config check refuses the group set whole, so the table's values are not ones its readers take:\n%s\nenvironment:\n%s", r1List(named), r1EnvList(env))
			}
			r1Check(t, env, fixes)
		})
	}
	r1CheckBoot(t, base, nil)
	cases := append(r1Named(t), r1Generated(groups)...)
	t.Logf("R1 table: %d groups, %d generated and named cases", len(groups), len(cases))
	for _, tc := range cases {
		env := r1Env(base, tc.env)
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			switch tc.name {
			case "the reviewer's finding 2: an anthropic kind beside a ceiling no call fits in":
				if !slices.ContainsFunc(r1ConfigCheck(env), func(problem settingProblem) bool {
					return problem.Name == "DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE" && problem.Class == "invalid"
				}) {
					t.Error("a ceiling no call fits in was not refused")
				}
			case "the reviewer's finding 3: an azure test model in a list the boot read in part":
				found := reported(r1ConfigCheck(env))
				if len(found) != 1 || found[0].Name != testModelsSetting || found[0].Class != "invalid" {
					t.Errorf("a malformed list enabled companions: %s", r1List(found))
				}
			case "the reviewer's finding 4a: an azure test model and no Azure setting":
				found := r1ConfigCheck(env)
				for _, name := range []string{"DISPATCH_AZURE_TENANT_ID", "DISPATCH_AZURE_CLIENT_ID", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE"} {
					if !slices.ContainsFunc(found, func(problem settingProblem) bool {
						return problem.Name == name && problem.Class == "required"
					}) {
						t.Errorf("the listed Azure model did not require %s", name)
					}
				}
			case "the reviewer's finding 4b: an azure group beside the stand-in and the tenant alone":
				found := r1ConfigCheck(env)
				if !slices.ContainsFunc(found, func(problem settingProblem) bool {
					return problem.Name == "DISPATCH_AZURE_TENANT_ID" && problem.Class == "conflict"
				}) {
					t.Error("the unread Azure credential was accepted")
				}
			}
			r1Check(t, env, fixes)
		})
	}
}

const r1Unset = "\x00unset"

func r1Env(parts ...map[string]string) map[string]string {
	env := map[string]string{}
	for _, part := range parts {
		for name, value := range part {
			if value == r1Unset {
				delete(env, name)
			} else {
				env[name] = value
			}
		}
	}
	return env
}

func r1ConfigCheck(env map[string]string) []settingProblem {
	_, _, found := collectConfig(envGetter(env), slices.Sorted(maps.Keys(env)))
	return found
}

func r1Check(t *testing.T, env map[string]string, accepted map[string]string) {
	t.Helper()
	found := r1ConfigCheck(env)
	named := reported(found)
	r1CheckReportOrder(t, named)
	r1CheckBoot(t, env, named)
	for _, refused := range named {
		if refused.Class == "unknown" || refused.Class == "removed" {
			continue
		}
		for _, fix := range r1Fixes(t, refused.Name, accepted) {
			fixed := r1Env(env, r1Set(fix.name, fix.value))
			after := reported(r1ConfigCheck(fixed))
			r1CheckBoot(t, fixed, after)
			still := map[string]bool{}
			for _, problem := range after {
				still[problem.Name] = true
			}
			for _, other := range named {
				if other.Name == refused.Name || still[other.Name] || r1OnlyConflictsWith(found, other.Name, fix.name) {
					continue
				}
				t.Errorf("config check names %s (%s) beside %s (%s), and names it no more where %s, a fix of %s: it names what that fix takes\nenvironment:\n%s\nconfig check names:\n%s\nunder the fix it names:\n%s",
					other.Name, other.Class, refused.Name, refused.Class, r1FixText(fix.name, fix.value), refused.Name, r1EnvList(env), r1List(named), r1List(after))
			}
			if strings.Contains(refused.Name, " or ") && fix.value != r1Unset && still[refused.Name] {
				t.Errorf("setting alternative %s leaves the combined requirement %s reported:\n%s", fix.name, refused.Name, r1List(after))
			}
		}
	}
}

func r1CheckReportOrder(t *testing.T, problems []settingProblem) {
	t.Helper()
	rank := func(problem settingProblem) int {
		switch {
		case problem.Class == "required":
			return 3
		case problem.Class == "conflict" || len(problem.bases) > 0:
			return 2
		default:
			return 1
		}
	}
	seen := map[string]bool{}
	for i, problem := range problems {
		if seen[problem.Name] {
			t.Errorf("reported names %s more than once", problem.Name)
		}
		seen[problem.Name] = true
		if i > 0 {
			prior := problems[i-1]
			if rank(prior) > rank(problem) || rank(prior) == rank(problem) && prior.Name > problem.Name {
				t.Errorf("reported order puts %s (%s) before %s (%s)", prior.Name, prior.Class, problem.Name, problem.Class)
			}
		}
	}
}

func r1CheckBoot(t *testing.T, env map[string]string, named []settingProblem) {
	t.Helper()
	var first *settingProblem
	for i := range named {
		if named[i].Class != "unknown" {
			first = &named[i]
			break
		}
	}
	_, err := resolveBootConfig(envGetter(env))
	switch {
	case first == nil && err != nil:
		t.Errorf("the serving boot refuses with %q, where config check names nothing\nenvironment:\n%s", err, r1EnvList(env))
	case first == nil:
	case first.err == nil:
		t.Errorf("config check's first problem, %s (%s), holds no error for the boot to refuse with", first.Name, first.Class)
	case err == nil:
		t.Errorf("the serving boot starts, where config check names %s (%s) first\nenvironment:\n%s\nconfig check names:\n%s", first.Name, first.Class, r1EnvList(env), r1List(named))
	case err.Error() != first.err.Error():
		t.Errorf("the serving boot refuses with %q, not with config check's first problem, %s (%s): %q\nenvironment:\n%s\nconfig check names:\n%s", err, first.Name, first.Class, first.err, r1EnvList(env), r1List(named))
	}
}

// Dependency metadata identifies one-sided conflicts. Mutual conflicts have no dependency edge:
// require an explicit pair and the same conflict filed on both sides.
func r1OnlyConflictsWith(found []settingProblem, name, fixed string) bool {
	pair := map[string][]string{
		"DISPATCH_SIGNIN_GROUP":               {"DISPATCH_SIGNIN_DOMAIN"},
		"DISPATCH_SIGNIN_DOMAIN":              {"DISPATCH_SIGNIN_GROUP"},
		"DISPATCH_AZURE_EMBED_KEY":            {"DISPATCH_AZURE_TENANT_ID", "DISPATCH_AZURE_CLIENT_ID", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE"},
		"DISPATCH_AZURE_EMBED_KEY_FILE":       {"DISPATCH_AZURE_TENANT_ID", "DISPATCH_AZURE_CLIENT_ID", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE"},
		"DISPATCH_AZURE_TENANT_ID":            {"DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_EMBED_KEY_FILE"},
		"DISPATCH_AZURE_CLIENT_ID":            {"DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_EMBED_KEY_FILE"},
		"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": {"DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_EMBED_KEY_FILE"},
	}
	conflicts := false
	for _, problem := range found {
		if problem.Name != name {
			continue
		}
		if problem.Class != "conflict" {
			return false
		}
		if len(problem.bases) == 1 && problem.bases[0] == fixed {
			conflicts = true
			continue
		}
		if (name == "DISPATCH_CANCEL_APP_PEM_B64" || name == "DISPATCH_APP_PEM_B64") && slices.Contains(problem.bases, fixed) &&
			(fixed == "DISPATCH_DEV_SIGNIN" || fixed == "DISPATCH_GITHUB_API_BASE") {
			conflicts = true
			continue
		}
		if !slices.Contains(pair[name], fixed) || problem.err == nil || !slices.ContainsFunc(found, func(other settingProblem) bool {
			return other.Name == fixed && other.Class == "conflict" && other.err != nil && other.err.Error() == problem.err.Error()
		}) {
			return false
		}
		conflicts = true
	}
	return conflicts
}

var r1Choices = map[string][]string{
	"DISPATCH_DEV_SIGNIN":                {"1"},
	"DISPATCH_DEV_EMBEDDER":              {"1"},
	"DISPATCH_TEST_HOOKS":                {"1"},
	"DISPATCH_NATS_DISABLED":             {"1"},
	"DISPATCH_IDENTITY_HEADER_TRUSTED":   {"1"},
	"DISPATCH_EMBEDDER":                  {"bedrock", "azure"},
	"DISPATCH_IDENTITY":                  {"cookie", "iap", "header:" + identity.UserHeader},
	"DISPATCH_REWRITE_DEFINE_MODEL_KIND": {"azure", "anthropic"},
	"DISPATCH_COMMAND_BAR_MODEL_KIND":    {"anthropic"},
	"DISPATCH_REVIEWER_RULES":            ruleSetNames(reviewer.AllRuleSets...),
	"DISPATCH_MERGE_BOT_MODES":           {"acme/widgets=off", "acme/widgets=print", "acme/widgets=stage", "acme/widgets=drain", "acme/widgets=land"},
	"DISPATCH_MIGRATE_STEP":              {"off", "on"},
	"DISPATCH_CLOSE_PULL_REQUESTS":       {"on"},
	"DISPATCH_ISSUE_CREATE_SCOPE":        {"off", "on"},
	"DISPATCH_SEARCH_FILL":               {"off", "on"},
	"DISPATCH_TEXT_TREE_FILL":            {"off", "on"},
	"DISPATCH_TEST_DELIVERY_COMMIT":      {"hold", "rollback"},
}

var r1URLs = map[string][2]string{
	"DISPATCH_SIGNIN_ISSUER":                  {"http://127.0.0.1:8443/pool", "https://issuer.example/pool"},
	"DISPATCH_OIDC_ISSUER":                    {"http://127.0.0.1:8443", "https://oidc.example"},
	"DISPATCH_GITHUB_API_BASE":                {"http://127.0.0.1:9022", "https://api.github.com"},
	"DISPATCH_AGENT_SECRETS_URL":              {"http://127.0.0.1:8787", "https://secrets.example"},
	"ENVOY_URL":                               {"http://127.0.0.1:9020", "https://envoy.example"},
	"DISPATCH_SERVER_URL":                     {devSignInOrigin, "https://dispatch.example"},
	"DISPATCH_MERGE_WINDOW_WORKER_URL":        {"http://127.0.0.1:8780", "http://merge-window.example:8780"},
	"DISPATCH_BROKER_URL":                     {"http://127.0.0.1:8787", "https://secrets.internal.example"},
	"DISPATCH_BROKER_PROXY_URL":               {"http://127.0.0.1:3128", "http://secrets.internal.example:3128"},
	"DISPATCH_CLICKHOUSE_URL":                 {"http://127.0.0.1:8123", "https://clickhouse.example"},
	"DISPATCH_DECISION_MODEL_ENDPOINT":        {"https://127.0.0.1:8443", "https://decide.example"},
	"DISPATCH_AZURE_EMBED_ENDPOINT":           {"https://127.0.0.1:8443/models", "https://embed.example/models"},
	"DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT":  {"https://127.0.0.1:4000", r1ModelEndpoint},
	"DISPATCH_COMMAND_BAR_MODEL_ENDPOINT":     {"https://127.0.0.1:4000", r1ModelEndpoint},
	"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":     {"https://127.0.0.1:4000", r1ModelEndpoint},
	"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT": {"https://127.0.0.1:4000", r1ModelEndpoint},
	"DISPATCH_TEST_MODEL_URL":                 {r1StandIn, "https://stand-in.example"},
	"DISPATCH_GITHUB_WEB_ORIGIN":              {"http://127.0.0.1:8080", "https://github.com"},
	"DISPATCH_GITHUB_LINK_CALLBACK_URL":       {"http://127.0.0.1:8080/auth/github/callback", "https://dispatch.example/auth/github/callback"},
	"DISPATCH_TEST_BROKER_IAM_URL":            {"http://127.0.0.1:8777", "https://iam.example"},
}

type r1Fix struct {
	name, value string
}

func r1Fixes(t *testing.T, name string, accepted map[string]string) []r1Fix {
	t.Helper()
	var fixes []r1Fix
	for _, alternative := range strings.Split(name, " or ") {
		value, ok := accepted[alternative]
		if !ok || value == "" {
			t.Fatalf("%s has no accepted-value fix in the table", alternative)
		}
		values := append([]string{r1Unset, value}, r1Choices[alternative]...)
		if urls, ok := r1URLs[alternative]; ok {
			values = append(values, urls[:]...)
		}
		for _, value := range slices.Compact(values) {
			fixes = append(fixes, r1Fix{alternative, value})
		}
	}
	return fixes
}

func r1FixText(name, fix string) string {
	if fix == r1Unset {
		return name + " is unset"
	}
	return name + "=" + fix
}

func r1List(problems []settingProblem) string {
	var lines []string
	for _, problem := range problems {
		lines = append(lines, "  "+problem.Name+": "+problem.Class)
	}
	if len(lines) == 0 {
		return "  nothing"
	}
	return strings.Join(lines, "\n")
}

func r1EnvList(env map[string]string) string {
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(env)) {
		lines = append(lines, fmt.Sprintf("  %s=%q", name, env[name]))
	}
	return strings.Join(lines, "\n")
}

type r1Refusal struct {
	by  string
	env map[string]string
}

type r1Setting struct {
	name    string
	set     map[string]string
	refused []r1Refusal
}

type r1Group struct {
	name      string
	beside    map[string]string
	whole     map[string]string
	members   []r1Setting
	governing []r1Setting
}

type r1Case struct {
	name string
	env  map[string]string
}

func r1Generated(groups []r1Group) []r1Case {
	var cases []r1Case
	for _, group := range groups {
		states := []r1Refusal{{}}
		for _, governing := range group.governing {
			absent := map[string]string{}
			if _, single := governing.set[governing.name]; single {
				absent[governing.name] = r1Unset
			} else {
				for name := range governing.set {
					absent[name] = r1Unset
				}
			}
			states = append(states,
				r1Refusal{governing.name + " absent", absent},
				r1Refusal{governing.name + " set", governing.set})
			for _, refusal := range governing.refused {
				states = append(states, r1Refusal{governing.name + " refused by " + refusal.by, refusal.env})
			}
		}
		for _, state := range states {
			name := func(what string) string {
				if state.by == "" {
					return group.name + ": " + what
				}
				return group.name + ": " + state.by + ", " + what
			}
			if state.by != "" {
				cases = append(cases, r1Case{group.name + ": " + state.by, r1Env(group.beside, state.env)})
			}
			for _, member := range group.members {
				ways := append([]r1Refusal{{"alone", member.set}}, member.refused...)
				for _, way := range ways {
					if r1Overrides(state.env, way.env) {
						continue
					}
					what := member.name + " " + way.by
					if way.by != "alone" {
						what = member.name + " refused by " + way.by
					}
					cases = append(cases, r1Case{name(what), r1Env(group.beside, state.env, way.env)})
				}
			}
		}
	}
	return cases
}

func r1Overrides(state, over map[string]string) bool {
	for name, value := range over {
		if prior, set := state[name]; set && prior != value {
			return true
		}
	}
	return false
}

const (
	r1SignInIssuer  = "https://issuer.example/pool"
	r1StandIn       = "http://127.0.0.1:9040"
	r1ModelEndpoint = "https://models.example/models"
	r1Ceiling       = "1000000"
	r1KeyFile       = "/var/run/model-gateway-key/key"
	r1TokenFile     = "/var/run/secrets/azure-federation/token"
)

var (
	r1DevSignIn = map[string]string{"DISPATCH_DEV_SIGNIN": "1", "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_SERVER_URL": devSignInOrigin}
	r1Hooks     = map[string]string{"DISPATCH_TEST_HOOKS": "1"}
	r1Header    = map[string]string{"DISPATCH_IDENTITY": "header:" + identity.UserHeader, "DISPATCH_IDENTITY_HEADER_TRUSTED": "1"}
	r1IAP       = map[string]string{"DISPATCH_IDENTITY": "iap", "DISPATCH_IAP_AUDIENCE": testIAPAudience, "DISPATCH_SIGNIN_DOMAIN": "example.com"}
	r1AzureSign = map[string]string{"DISPATCH_AZURE_TENANT_ID": "tenant-id", "DISPATCH_AZURE_CLIENT_ID": "client-id", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE": r1TokenFile}
	r1AzureEmb  = map[string]string{"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example/models", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "60000"}
	r1Repos     = map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780"}
)

func r1Set(name, value string) map[string]string { return map[string]string{name: value} }

func r1Own(name, value string) r1Refusal { return r1Refusal{"its own value", r1Set(name, value)} }

func r1SignInFences(name, value string) []r1Refusal {
	fences := []r1Refusal{
		{"dev sign-in's fence", r1Env(r1DevSignIn, r1Set(name, value))},
		{"header identity", r1Env(r1Header, r1Set(name, value))},
	}
	if name != "DISPATCH_SIGNIN_DOMAIN" {
		fences = append(fences, r1Refusal{"IAP identity", r1Env(r1IAP, r1Set(name, value))})
	}
	return fences
}

func r1ModelGroup(prefix string) map[string]string {
	return map[string]string{
		prefix + "KIND": "anthropic", prefix + "ENDPOINT": gatewayEndpoint, prefix + "DEPLOYMENT": "claude-haiku-4-5-20251001",
		prefix + "KEY_FILE": r1KeyFile, prefix + "TOKENS_PER_MINUTE": "40000",
	}
}

func r1StandInRefusal(name, value string) r1Refusal {
	return r1Refusal{"the stand-in model", r1Env(r1Hooks, r1Set("DISPATCH_TEST_MODEL_URL", r1StandIn), r1Set(name, value))}
}

var r1StandInSetting = r1Setting{
	name: "DISPATCH_TEST_MODEL_URL",
	set:  r1Env(r1Hooks, r1Set("DISPATCH_TEST_MODEL_URL", r1StandIn)),
	refused: []r1Refusal{
		{"its own value", r1Env(r1Hooks, r1Set("DISPATCH_TEST_MODEL_URL", "stand-in"))},
		{"no test hooks", map[string]string{"DISPATCH_TEST_MODEL_URL": r1StandIn, "DISPATCH_TEST_HOOKS": r1Unset}},
	},
}

func r1Groups(t *testing.T) []r1Group {
	t.Helper()
	_, pem := githubtest.Key(t)
	readerToken := writeFile(t, "projected-token", comparisonPodToken("example-reader"))
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caFile, testAuthorityPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	noCertificate := writeFile(t, "no-certificate.crt", "no certificate\n")
	const (
		issuer = "DISPATCH_SIGNIN_ISSUER"
		group  = "DISPATCH_SIGNIN_GROUP"
		domain = "DISPATCH_SIGNIN_DOMAIN"
		rd     = "DISPATCH_REWRITE_DEFINE_MODEL_"
		bar    = "DISPATCH_COMMAND_BAR_MODEL_"
		azure  = "DISPATCH_TEST_MODELS_AZURE_"
		anth   = "DISPATCH_TEST_MODELS_ANTHROPIC_"
	)
	signInMember := func(name, value string, own ...r1Refusal) r1Setting {
		return r1Setting{name, r1Set(name, value), append(own, r1SignInFences(name, value)...)}
	}
	gitHubReads := map[string]string{
		gitHubReadProfileSetting: comparisonTestProfile, gitHubReadRepositorySetting: comparisonTestRepo, gitHubReadServiceSetting: comparisonTestService,
	}
	brokerIdentity := map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://secrets.example", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": readerToken}
	broker := map[string]string{
		"DISPATCH_BROKER_URL": "https://secrets.internal.example", "DISPATCH_BROKER_PROXY_URL": "http://secrets.internal.example:3128", "DISPATCH_BROKER_CA_FILE": caFile,
	}
	cancelApp := map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": "Iv1.cancel", "DISPATCH_CANCEL_APP_ID": "4242", "DISPATCH_CANCEL_APP_PEM_B64": pem}
	azureRewriteDefine := map[string]string{rd + "KIND": "azure", rd + "ENDPOINT": r1ModelEndpoint, rd + "DEPLOYMENT": "grok-4.7", rd + "TOKENS_PER_MINUTE": "60000"}
	azureTestModels := r1Env(r1Hooks, map[string]string{testModelsSetting: "gm-1=azure", azure + "ENDPOINT": r1ModelEndpoint, azure + "TOKENS_PER_MINUTE": r1Ceiling})
	modelGroup := func(prefix string, kind r1Refusal, governing ...r1Setting) r1Group {
		return r1Group{
			beside: map[string]string{},
			whole:  r1ModelGroup(prefix),
			members: []r1Setting{
				{prefix + "KIND", r1Set(prefix+"KIND", "anthropic"), []r1Refusal{kind}},
				{prefix + "ENDPOINT", r1Set(prefix+"ENDPOINT", gatewayEndpoint), []r1Refusal{
					r1Own(prefix+"ENDPOINT", "http://models.example"), r1StandInRefusal(prefix+"ENDPOINT", gatewayEndpoint),
				}},
				{prefix + "DEPLOYMENT", r1Set(prefix+"DEPLOYMENT", "claude-haiku-4-5-20251001"), nil},
				{prefix + "TOKENS_PER_MINUTE", r1Set(prefix+"TOKENS_PER_MINUTE", "40000"), []r1Refusal{
					r1Own(prefix+"TOKENS_PER_MINUTE", "0"),
					{"the least a call is charged", r1Set(prefix+"TOKENS_PER_MINUTE", "1")},
					{"the least a call is charged under any rule sets", map[string]string{prefix + "TOKENS_PER_MINUTE": "1", "DISPATCH_REVIEWER_RULES": "no-such-rules"}},
				}},
				{prefix + "KEY_FILE", r1Set(prefix+"KEY_FILE", r1KeyFile), []r1Refusal{r1StandInRefusal(prefix+"KEY_FILE", r1KeyFile)}},
			},
			governing: governing,
		}
	}
	rewriteDefine := modelGroup(rd, r1Own(rd+"KIND", "anthropics"), r1StandInSetting, r1Setting{
		"DISPATCH_REVIEWER_RULES", r1Set("DISPATCH_REVIEWER_RULES", string(reviewer.RulePhrases)), []r1Refusal{r1Own("DISPATCH_REVIEWER_RULES", "no-such-rules")},
	})
	rewriteDefine.name = "Rewrite and Define's model group"
	rewriteDefine.members[4].refused = append(rewriteDefine.members[4].refused, r1Refusal{"an azure kind", map[string]string{rd + "KIND": "azure", rd + "KEY_FILE": r1KeyFile}})
	rewriteDefine.members = append(rewriteDefine.members,
		r1Setting{rd + "API_VERSION", r1Set(rd+"API_VERSION", "2024-10-21"), []r1Refusal{{"an anthropic kind", map[string]string{rd + "KIND": "anthropic", rd + "API_VERSION": "2024-10-21"}}}},
		r1Setting{rd + "SCOPE", r1Set(rd+"SCOPE", "api://models/.default"), []r1Refusal{
			{"an anthropic kind", map[string]string{rd + "KIND": "anthropic", rd + "SCOPE": "api://models/.default"}}, r1StandInRefusal(rd+"SCOPE", "api://models/.default"),
		}},
	)
	commandBar := modelGroup(bar, r1Own(bar+"KIND", "azure"), r1StandInSetting)
	commandBar.name = "the command bar's model group"
	testModels := func(kind, entry string, members ...r1Setting) r1Group {
		return r1Group{
			name:    "the " + kind + " test models",
			beside:  r1Hooks,
			members: members,
			governing: []r1Setting{
				{testModelsSetting, r1Set(testModelsSetting, entry), []r1Refusal{
					r1Own(testModelsSetting, entry+",planted"),
					{"no test hooks", map[string]string{testModelsSetting: entry, "DISPATCH_TEST_HOOKS": r1Unset}},
				}},
				r1StandInSetting,
			},
		}
	}
	azureModels := testModels(modelKindAzure, "gm-1=azure",
		r1Setting{azure + "ENDPOINT", r1Set(azure+"ENDPOINT", r1ModelEndpoint), []r1Refusal{
			r1Own(azure+"ENDPOINT", "http://models.example"), r1StandInRefusal(azure+"ENDPOINT", r1ModelEndpoint),
		}},
		r1Setting{azure + "TOKENS_PER_MINUTE", r1Set(azure+"TOKENS_PER_MINUTE", r1Ceiling), []r1Refusal{
			r1Own(azure+"TOKENS_PER_MINUTE", "0"), {"the least a call is charged", r1Set(azure+"TOKENS_PER_MINUTE", "1")},
		}},
		r1Setting{azure + "API_VERSION", r1Set(azure+"API_VERSION", "2024-10-21"), nil},
		r1Setting{azure + "SCOPE", r1Set(azure+"SCOPE", "api://models/.default"), []r1Refusal{r1StandInRefusal(azure+"SCOPE", "api://models/.default")}},
	)
	azureModels.whole = r1Env(azureTestModels, r1AzureSign)
	anthropicModels := testModels(modelKindAnthropic, "gm-2=anthropic",
		r1Setting{anth + "ENDPOINT", r1Set(anth+"ENDPOINT", gatewayEndpoint), []r1Refusal{
			r1Own(anth+"ENDPOINT", "http://models.example"), r1StandInRefusal(anth+"ENDPOINT", gatewayEndpoint),
		}},
		r1Setting{anth + "KEY_FILE", r1Set(anth+"KEY_FILE", r1KeyFile), []r1Refusal{r1StandInRefusal(anth+"KEY_FILE", r1KeyFile)}},
		r1Setting{anth + "TOKENS_PER_MINUTE", r1Set(anth+"TOKENS_PER_MINUTE", r1Ceiling), []r1Refusal{
			r1Own(anth+"TOKENS_PER_MINUTE", "0"), {"the least a call is charged", r1Set(anth+"TOKENS_PER_MINUTE", "1")},
		}},
	)
	anthropicModels.whole = r1Env(r1Hooks, map[string]string{
		testModelsSetting: "gm-2=anthropic", anth + "ENDPOINT": gatewayEndpoint, anth + "KEY_FILE": r1KeyFile, anth + "TOKENS_PER_MINUTE": r1Ceiling,
	})
	keylessMember := func(name, value string) r1Setting {
		return r1Setting{name, r1Set(name, value), []r1Refusal{
			{"the embedder's key beside it", r1Env(r1AzureEmb, r1Set("DISPATCH_AZURE_EMBED_KEY", "embed-key"), r1Set(name, value))},
		}}
	}
	repos := r1Setting{"DISPATCH_MERGE_WINDOW_REPOS", r1Set("DISPATCH_MERGE_WINDOW_REPOS", "acme/widgets"), []r1Refusal{
		r1Own("DISPATCH_MERGE_WINDOW_REPOS", "acme"),
		{"DISPATCH_NATS_DISABLED", map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_NATS_DISABLED": "1"}},
	}}
	modes := func(mode string) r1Setting {
		return r1Setting{"DISPATCH_MERGE_BOT_MODES", r1Set("DISPATCH_MERGE_BOT_MODES", "acme/widgets="+mode), []r1Refusal{
			r1Own("DISPATCH_MERGE_BOT_MODES", "acme/widgets="+mode+"ing"),
			{"a refused DISPATCH_MERGE_WINDOW_REPOS", map[string]string{"DISPATCH_MERGE_BOT_MODES": "acme/widgets=" + mode, "DISPATCH_MERGE_WINDOW_REPOS": "acme"}},
		}}
	}
	groups := []r1Group{
		{
			name:  "Google sign-in",
			whole: map[string]string{issuer: r1SignInIssuer, "DISPATCH_SIGNIN_CLIENT_ID": "dispatch-client", "DISPATCH_SIGNIN_CLIENT_SECRET": "client-secret-not-a-secret", group: "dispatch-members"},
			members: []r1Setting{
				signInMember(issuer, r1SignInIssuer, r1Own(issuer, r1SignInIssuer+"?tenant=1")),
				signInMember("DISPATCH_SIGNIN_CLIENT_ID", "dispatch-client"),
				signInMember("DISPATCH_SIGNIN_CLIENT_SECRET", "client-secret-not-a-secret"),
				signInMember(group, "dispatch-members",
					r1Refusal{"Google's issuer", map[string]string{issuer: googleIssuer, group: "dispatch-members"}},
					r1Refusal{"DISPATCH_SIGNIN_DOMAIN", map[string]string{group: "dispatch-members", domain: "example.com"}}),
				signInMember(domain, "example.com", r1Own(domain, "Example.com"),
					r1Refusal{"an issuer other than Google's", map[string]string{issuer: r1SignInIssuer, domain: "example.com"}}),
			},
			governing: []r1Setting{
				{"DISPATCH_IDENTITY", r1Set("DISPATCH_IDENTITY", "cookie"), []r1Refusal{r1Own("DISPATCH_IDENTITY", "bogus")}},
				{"DISPATCH_DEV_SIGNIN", r1DevSignIn, []r1Refusal{{"its own value", r1Env(r1DevSignIn, r1Set("DISPATCH_DEV_SIGNIN", "yes"))}}},
			},
		},
		{
			name:  "IAP identity",
			whole: r1IAP,
			members: []r1Setting{
				{"DISPATCH_IAP_AUDIENCE", r1Set("DISPATCH_IAP_AUDIENCE", testIAPAudience), []r1Refusal{r1Own("DISPATCH_IAP_AUDIENCE", "not-an-audience")}},
				{domain, r1Set(domain, "example.com"), []r1Refusal{r1Own(domain, "Example.com")}},
			},
			governing: []r1Setting{{"DISPATCH_IDENTITY", r1Set("DISPATCH_IDENTITY", "iap"), []r1Refusal{
				r1Own("DISPATCH_IDENTITY", "bogus"), {"dev sign-in's fence", r1Env(r1DevSignIn, r1Set("DISPATCH_IDENTITY", "iap"))},
			}}},
		},
		{
			name:    "header identity",
			whole:   r1Header,
			members: []r1Setting{{"DISPATCH_IDENTITY_HEADER_TRUSTED", r1Set("DISPATCH_IDENTITY_HEADER_TRUSTED", "1"), nil}},
			governing: []r1Setting{{"DISPATCH_IDENTITY", r1Set("DISPATCH_IDENTITY", r1Header["DISPATCH_IDENTITY"]), []r1Refusal{
				r1Own("DISPATCH_IDENTITY", "header:Authorization"), {"dev sign-in's fence", r1Env(r1DevSignIn, r1Set("DISPATCH_IDENTITY", r1Header["DISPATCH_IDENTITY"]))},
			}}},
		},
		{
			name:  "the OIDC pair",
			whole: map[string]string{"DISPATCH_OIDC_ISSUER": "https://oidc.example", "DISPATCH_OIDC_AUDIENCE": "dispatch"},
			members: []r1Setting{
				{"DISPATCH_OIDC_ISSUER", r1Set("DISPATCH_OIDC_ISSUER", "https://oidc.example"), []r1Refusal{r1Own("DISPATCH_OIDC_ISSUER", "https://oidc.example?aud=1")}},
				{"DISPATCH_OIDC_AUDIENCE", r1Set("DISPATCH_OIDC_AUDIENCE", "dispatch"), nil},
			},
		},
		{
			name:    "ClickHouse's schema user",
			whole:   map[string]string{"DISPATCH_CLICKHOUSE_URL": "http://clickhouse.example:8123", "DISPATCH_CLICKHOUSE_SCHEMA_USER": "legion_schema"},
			members: []r1Setting{{"DISPATCH_CLICKHOUSE_SCHEMA_USER", r1Set("DISPATCH_CLICKHOUSE_SCHEMA_USER", "legion_schema"), nil}},
			governing: []r1Setting{{"DISPATCH_CLICKHOUSE_URL", r1Set("DISPATCH_CLICKHOUSE_URL", "http://clickhouse.example:8123"), []r1Refusal{
				r1Own("DISPATCH_CLICKHOUSE_URL", "clickhouse.example:8123"),
			}}},
		},
		{
			name:  "the decision model",
			whole: map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": "https://decide.example", "DISPATCH_DECISION_MODEL_TOKEN_FILE": "/var/run/decision/token"},
			members: []r1Setting{
				{"DISPATCH_DECISION_MODEL_ENDPOINT", r1Set("DISPATCH_DECISION_MODEL_ENDPOINT", "https://decide.example"), []r1Refusal{r1Own("DISPATCH_DECISION_MODEL_ENDPOINT", "http://decide.example")}},
				{"DISPATCH_DECISION_MODEL_TOKEN_FILE", r1Set("DISPATCH_DECISION_MODEL_TOKEN_FILE", "/var/run/decision/token"), nil},
			},
		},
		{
			name:   "broker-backed GitHub reads",
			beside: brokerIdentity,
			whole:  r1Env(gitHubReads, brokerIdentity),
			members: []r1Setting{
				{gitHubReadProfileSetting, r1Set(gitHubReadProfileSetting, comparisonTestProfile), []r1Refusal{
					{"a primary GitHub App key", r1Env(gitHubReads, map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.primary", "DISPATCH_APP_PEM_B64": pem})},
				}},
				{gitHubReadRepositorySetting, r1Set(gitHubReadRepositorySetting, comparisonTestRepo), []r1Refusal{r1Own(gitHubReadRepositorySetting, "not-a-repository")}},
				{gitHubReadServiceSetting, r1Set(gitHubReadServiceSetting, comparisonTestService), []r1Refusal{r1Own(gitHubReadServiceSetting, "Not_A_Service")}},
			},
		},
		{
			name:   "the GitHub reads' broker",
			beside: r1Set("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", readerToken),
			whole:  r1Env(gitHubReads, brokerIdentity),
			members: []r1Setting{{"DISPATCH_AGENT_SECRETS_URL", r1Set("DISPATCH_AGENT_SECRETS_URL", "https://secrets.example"), []r1Refusal{
				r1Own("DISPATCH_AGENT_SECRETS_URL", "https://secrets.example/broker"),
				{"the reads' trust", r1Set("DISPATCH_AGENT_SECRETS_URL", "http://secrets.example")},
				{"dev sign-in's fence", r1Env(r1DevSignIn, r1Set("DISPATCH_AGENT_SECRETS_URL", "https://secrets.example"))},
			}}},
			governing: []r1Setting{{"the GitHub reads", gitHubReads, []r1Refusal{
				{"its repository's own value", r1Env(gitHubReads, r1Set(gitHubReadRepositorySetting, "not-a-repository"))},
			}}},
		},
		{
			name:    "the secrets broker's token file",
			whole:   brokerIdentity,
			members: []r1Setting{{"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", r1Set("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", readerToken), nil}},
			governing: []r1Setting{{"DISPATCH_AGENT_SECRETS_URL", r1Set("DISPATCH_AGENT_SECRETS_URL", "https://secrets.example"), []r1Refusal{
				r1Own("DISPATCH_AGENT_SECRETS_URL", "https://secrets.example/broker"),
				{"dev sign-in's fence", r1Env(r1DevSignIn, r1Set("DISPATCH_AGENT_SECRETS_URL", "https://secrets.example"))},
			}}},
		},
		{
			name:   "the merge window's approval check",
			beside: r1Set("DISPATCH_MERGE_WINDOW_WORKER_URL", r1Repos["DISPATCH_MERGE_WINDOW_WORKER_URL"]),
			whole:  r1Env(r1Repos, map[string]string{"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approval", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": "12345"}),
			members: []r1Setting{
				{"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK", r1Set("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK", "approval"), []r1Refusal{r1Own("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK", "merge-window")}},
				{"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID", r1Set("DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID", "12345"), []r1Refusal{r1Own("DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID", "0")}},
			},
			governing: []r1Setting{repos},
		},
		{
			name:  "the merge window's worker",
			whole: r1Repos,
			members: []r1Setting{{"DISPATCH_MERGE_WINDOW_WORKER_URL", r1Set("DISPATCH_MERGE_WINDOW_WORKER_URL", r1Repos["DISPATCH_MERGE_WINDOW_WORKER_URL"]), []r1Refusal{
				r1Own("DISPATCH_MERGE_WINDOW_WORKER_URL", "merge-window.example:8780"),
			}}},
			governing: []r1Setting{repos},
		},
		{
			name:      "the merge bot's group sizes",
			beside:    r1Repos,
			whole:     r1Env(r1Repos, map[string]string{"DISPATCH_MERGE_BOT_MODES": "acme/widgets=print", "DISPATCH_MERGE_BOT_GROUP_SIZES": "acme/widgets=4"}),
			members:   []r1Setting{{"DISPATCH_MERGE_BOT_GROUP_SIZES", r1Set("DISPATCH_MERGE_BOT_GROUP_SIZES", "acme/widgets=4"), []r1Refusal{r1Own("DISPATCH_MERGE_BOT_GROUP_SIZES", "acme/widgets=0")}}},
			governing: []r1Setting{modes("print")},
		},
		{
			name:   "the merge bot's broker",
			beside: r1Env(r1Repos, r1Set("DISPATCH_MERGE_BOT_GROUP_SIZES", "acme/widgets=4")),
			whole:  r1Env(r1Repos, map[string]string{"DISPATCH_MERGE_BOT_GROUP_SIZES": "acme/widgets=4", "DISPATCH_MERGE_BOT_MODES": "acme/widgets=land"}, broker),
			members: []r1Setting{
				{"DISPATCH_BROKER_URL", r1Set("DISPATCH_BROKER_URL", broker["DISPATCH_BROKER_URL"]), []r1Refusal{r1Own("DISPATCH_BROKER_URL", "http://secrets.internal.example")}},
				{"DISPATCH_BROKER_PROXY_URL", r1Set("DISPATCH_BROKER_PROXY_URL", broker["DISPATCH_BROKER_PROXY_URL"]), []r1Refusal{r1Own("DISPATCH_BROKER_PROXY_URL", "secrets.internal.example:3128")}},
				{"DISPATCH_BROKER_CA_FILE", r1Set("DISPATCH_BROKER_CA_FILE", caFile), []r1Refusal{r1Own("DISPATCH_BROKER_CA_FILE", noCertificate)}},
			},
			governing: []r1Setting{modes("land")},
		},
		{
			name:  "the merge-group cancel's App",
			whole: r1Env(cancelApp, r1Set("DISPATCH_MERGE_GROUP_CANCELS", "acme/widgets/ci.yaml")),
			members: []r1Setting{
				{"DISPATCH_CANCEL_APP_CLIENT_ID", r1Set("DISPATCH_CANCEL_APP_CLIENT_ID", "Iv1.cancel"), nil},
				{"DISPATCH_CANCEL_APP_ID", r1Set("DISPATCH_CANCEL_APP_ID", "4242"), []r1Refusal{r1Own("DISPATCH_CANCEL_APP_ID", "0")}},
				{"DISPATCH_CANCEL_APP_PEM_B64", r1Set("DISPATCH_CANCEL_APP_PEM_B64", pem), []r1Refusal{
					r1Own("DISPATCH_CANCEL_APP_PEM_B64", "not-a-key"),
					{"dev sign-in's fence", r1Env(r1DevSignIn, map[string]string{"DISPATCH_CANCEL_APP_PEM_B64": pem, "DISPATCH_GITHUB_API_BASE": "https://api.github.com"})},
				}},
			},
			governing: []r1Setting{{"DISPATCH_MERGE_GROUP_CANCELS", r1Set("DISPATCH_MERGE_GROUP_CANCELS", "acme/widgets/ci.yaml"), []r1Refusal{
				r1Own("DISPATCH_MERGE_GROUP_CANCELS", "acme/widgets"),
				{"DISPATCH_NATS_DISABLED", map[string]string{"DISPATCH_MERGE_GROUP_CANCELS": "acme/widgets/ci.yaml", "DISPATCH_NATS_DISABLED": "1"}},
			}}},
		},
		{
			name:  "the keyless Azure sign-in",
			whole: r1Env(r1AzureEmb, r1AzureSign),
			members: []r1Setting{
				keylessMember("DISPATCH_AZURE_TENANT_ID", "tenant-id"),
				keylessMember("DISPATCH_AZURE_CLIENT_ID", "client-id"),
				keylessMember("DISPATCH_AZURE_FEDERATED_TOKEN_FILE", r1TokenFile),
			},
			governing: []r1Setting{
				{"DISPATCH_EMBEDDER", r1AzureEmb, []r1Refusal{{"its own value", r1Env(r1AzureEmb, r1Set("DISPATCH_EMBEDDER", "azur"))}}},
				{rd + "KIND", azureRewriteDefine, []r1Refusal{
					{"its own value", r1Env(azureRewriteDefine, r1Set(rd+"KIND", "azur"))},
					{"the stand-in model", r1Env(azureRewriteDefine, r1Hooks, map[string]string{rd + "ENDPOINT": r1Unset, "DISPATCH_TEST_MODEL_URL": r1StandIn})},
				}},
				{testModelsSetting, azureTestModels, []r1Refusal{
					{"its own value", r1Env(azureTestModels, r1Set(testModelsSetting, "gm-1=azure,planted"))},
					{"no test hooks", r1Env(azureTestModels, r1Set("DISPATCH_TEST_HOOKS", r1Unset))},
				}},
			},
		},
		{
			name:  "the Azure embedder",
			whole: r1Env(r1AzureEmb, r1Set("DISPATCH_AZURE_EMBED_KEY", "embed-key")),
			members: []r1Setting{
				{"DISPATCH_AZURE_EMBED_ENDPOINT", r1Set("DISPATCH_AZURE_EMBED_ENDPOINT", r1AzureEmb["DISPATCH_AZURE_EMBED_ENDPOINT"]), []r1Refusal{r1Own("DISPATCH_AZURE_EMBED_ENDPOINT", "http://embed.example/models")}},
				{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", r1Set("DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", "60000"), []r1Refusal{r1Own("DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", "0")}},
				{"DISPATCH_AZURE_EMBED_KEY", r1Set("DISPATCH_AZURE_EMBED_KEY", "embed-key"), []r1Refusal{
					{"the keyless sign-in beside it", map[string]string{"DISPATCH_AZURE_EMBED_KEY": "embed-key", "DISPATCH_AZURE_TENANT_ID": "tenant-id"}},
				}},
				{"DISPATCH_AZURE_EMBED_KEY_FILE", r1Set("DISPATCH_AZURE_EMBED_KEY_FILE", writeFile(t, "embed-key", "embed-key\n")), []r1Refusal{
					r1Own("DISPATCH_AZURE_EMBED_KEY_FILE", filepath.Join(t.TempDir(), "missing-key")),
				}},
				{"DISPATCH_AZURE_EMBED_DEPLOYMENT", r1Set("DISPATCH_AZURE_EMBED_DEPLOYMENT", "embed-v-4-0"), nil},
			},
			governing: []r1Setting{{"DISPATCH_EMBEDDER", r1Set("DISPATCH_EMBEDDER", "azure"), []r1Refusal{
				r1Own("DISPATCH_EMBEDDER", "azur"),
				{"DISPATCH_DEV_EMBEDDER", r1Env(r1DevSignIn, map[string]string{"DISPATCH_DEV_EMBEDDER": "1", "DISPATCH_EMBEDDER": "azure"})},
				{"a refused DISPATCH_DEV_EMBEDDER", map[string]string{"DISPATCH_DEV_EMBEDDER": "yes", "DISPATCH_EMBEDDER": "azure"}},
			}}},
		},
		rewriteDefine,
		commandBar,
		azureModels,
		anthropicModels,
	}
	for _, mode := range []string{"stage", "drain"} {
		groups = append(groups, r1Group{
			name:      "the merge bot's broker in " + mode + " mode",
			beside:    r1Env(r1Repos, r1Set("DISPATCH_MERGE_BOT_GROUP_SIZES", "acme/widgets=4")),
			whole:     r1Env(r1Repos, map[string]string{"DISPATCH_MERGE_BOT_GROUP_SIZES": "acme/widgets=4", "DISPATCH_MERGE_BOT_MODES": "acme/widgets=" + mode}, broker),
			members:   slices.Clone(groups[12].members),
			governing: []r1Setting{modes(mode)},
		})
	}
	for i := range groups {
		group := &groups[i]
		for j := range group.members {
			setting := &group.members[j]
			if group.name == "the Azure embedder" {
				setting.refused = append(setting.refused,
					r1Refusal{"the dev embedder", r1Env(r1DevSignIn, setting.set, r1Set("DISPATCH_DEV_EMBEDDER", "1"))},
					r1Refusal{"the bedrock embedder", r1Env(setting.set, r1Set("DISPATCH_EMBEDDER", "bedrock"))})
			}
			if value := setting.set[setting.name]; value != "" {
				setting.refused = append(setting.refused, r1Refusal{"an unset value beside the other members", r1Env(group.whole, r1Set(setting.name, r1Unset))})
			}
		}
	}
	return groups
}

type r1Ungrouped struct {
	names, value, why string
}

var r1NoGroup = []r1Ungrouped{
	{"DATABASE_URL", "postgres://dispatch@127.0.0.1:5432/dispatch", "the database is required independently of any feature group"},
	{"DISPATCH_AGENT_TOKEN DISPATCH_SIGNING_KEY", "fixture-key", "independent authentication keys; neither requires a companion"},
	{"DISPATCH_INSECURE_COOKIE ENVOY_ALLOW_REMOTE_NATS DISPATCH_NATS_DISABLED", "1", "independent flags, not a both-or-neither group"},
	{"DISPATCH_NEW_ISSUE_LABEL DISPATCH_NEW_ISSUE_SESSION", "fixture", "optional defaults, each used independently"},
	{"DISPATCH_PROJECT_OWNER_FALLBACK DISPATCH_ADMINS", "reader@example.com", "independent person lists"},
	{"DISPATCH_PROJECT_REPOSITORY_READERS DISPATCH_ACCESS_ACCOUNTS", "system:serviceaccount:example:reader", "optional authorization lists; no missing companion is required"},
	{"DISPATCH_EXCLUSION_ROSTER_READERS", "ACME=example-reader", "an optional project-to-service list"},
	{"DISPATCH_SPEC_ROOTS", "ACME-1", "an optional list of root issues"},
	{"DISPATCH_PARENT_STATUS_RULE_PROJECTS DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS", "ACME", "optional project lists"},
	{"DISPATCH_ISSUE_CREATE_SCOPE DISPATCH_MIGRATE_STEP DISPATCH_CLOSE_PULL_REQUESTS", "on", "independent feature switches"},
	{"DISPATCH_PROOF_ORIGINS", "https://proof.example", "optional accepted origins"},
	{"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD DISPATCH_CLICKHOUSE_READ_PASSWORD", "fixture-password", "passwordless logins need no password"},
	{"DISPATCH_CLICKHOUSE_READ_USER", "legion_reader", "optional reader login; it does not enable the schema-user group"},
	{"DISPATCH_DECISION_MODEL", "fixture-model", "a measured model name alone does not require an endpoint"},
	{"DISPATCH_AZURE_EMBED_DEPLOYMENT", "embed-v-4-0", "optional deployment with a default"},
	{"ENVOY_URL", "http://127.0.0.1:9020", "the listener has a default URL and no required companion"},
	{"ENVOY_TOKEN ENVOY_ACCOUNT_TOKEN_FILE ENVOY_ACCOUNT_GOOGLE_AUDIENCE", "fixture", "optional alternative listener credentials, not a set-together group"},
	{"ENVOY_SESSION_LIVE_WINDOW ENVOY_SESSION_GONE_HORIZON", "1m", "independent session windows"},
	{"DISPATCH_APP_CLIENT_ID DISPATCH_APP_SLUG DISPATCH_APP_NAME", "fixture-app", "primary App metadata permits a keyless App"},
	{"DISPATCH_APP_PEM_B64", "", "the primary App key is optional and does not enable a companion group"},
	{"DISPATCH_APP_ID DISPATCH_VERDICT_APP_ID DISPATCH_REVIEWER_APP_ID", "12345", "independent App identifiers"},
	{"DISPATCH_GITHUB_API_BASE", "https://api.github.com", "a shared base URL, not a companion requirement"},
	{"DISPATCH_GITHUB_WEB_ORIGIN", "https://github.com", "an optional OAuth origin with a default"},
	{"DISPATCH_GITHUB_LINK_CALLBACK_URL", "https://dispatch.example/auth/github/callback", "missing link configuration disables linking rather than refusing boot"},
	{"DISPATCH_GITHUB_LINK_CLIENT_SECRET", "fixture-secret", "missing link configuration disables linking rather than refusing boot"},
	{"DISPATCH_REDELIVERY_HOOK", "fixture-hook", "an independent redelivery namespace"},
	{"DISPATCH_SIGNIN_WORKSPACE_DOMAINS DISPATCH_NATIVE_REMOVAL_STEP DISPATCH_PUSH_VAPID_KEY", "fixture", "legacy settings accepted without being read"},
	{"DISPATCH_LEGION_STATE_TOKEN_DIR", "/var/run/legion", "the state-token directory is consulted at request time"},
	{"DISPATCH_LEGION_STATE_TOKEN_URLS", "ACME=https://legion.example", "bindings are checked at request time and require no boot companion"},
	{"DISPATCH_WEB_DIST XDG_CONFIG_HOME", "/tmp", "independent local paths"},
	{"DISPATCH_RUM_APPLICATION_ID DISPATCH_RUM_CLIENT_TOKEN DISPATCH_RUM_ENV", "fixture", "partial RUM configuration warns and disables RUM, never requires companions"},
	{"DISPATCH_RUM_SITE", "datadoghq.com", "an unsupported or incomplete RUM setup warns rather than refusing"},
	{"DISPATCH_API_V1_END", "2027-01-01T00:00:00Z", "an independent API cutoff"},
	{"DISPATCH_DEV_SIGNIN_SHARED_KEY", "fixture-dev-key", "an optional key guarded by dev sign-in, not a group member"},
	{"DISPATCH_DEV_EMBEDDER DISPATCH_TEST_HOOKS", "1", "outside selectors and fences, not required companions"},
	{"DISPATCH_TEST_RUM_INTAKE_ORIGIN", "http://127.0.0.1:8126", "a fenced optional test override"},
	{"DISPATCH_TEST_ROOM_QUERY_DEADLINE DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE DISPATCH_TEST_INTAKE_TAKE_DEADLINE DISPATCH_TEST_ENVOY_CALL_DEADLINE", "none", "optional test deadlines gated by hooks"},
	{"DISPATCH_TEST_GOING_FROZEN_SEARCH", "", "an optional hook-gated file, with no required companion"},
	{"DISPATCH_TEST_DELIVERY_SHORT_HOLDS DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD", "1", "optional test hold schedules gated by hooks"},
	{"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD DISPATCH_TEST_STREAM_KEEP_PERIOD", "1ms", "optional positive test periods gated by hooks"},
	{"DISPATCH_TEST_MIGRATE_WAIT_ONCE", "1", "an optional test snapshot mode gated by hooks"},
	{"DISPATCH_TEST_ROSTER_UNCACHED DISPATCH_TEST_EMBEDDER_OFF DISPATCH_TEST_CREATE_STAGED DISPATCH_TEST_RECONCILE_AT_START DISPATCH_TEST_HOLD_DECISIONS_STEP DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START DISPATCH_TEST_CI_RECONCILE_AT_START DISPATCH_TEST_MERGE_BOT_FAST DISPATCH_TEST_SEARCH_INDEX_BACKGROUND", "1", "optional test flags gated by hooks"},
	{"DISPATCH_TEST_SETTLE_DELAY DISPATCH_TEST_MARK_WAIT DISPATCH_TEST_UNRECORDED_MARK_TTL DISPATCH_TEST_ROUTE_ROSTER_TTL DISPATCH_TEST_CREDENTIAL_CHECK DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW DISPATCH_TEST_DEFINE_BOUND DISPATCH_TEST_HORIZON_STALL_AFTER DISPATCH_TEST_HORIZON_WARN_EVERY DISPATCH_TEST_EDIT_NOTICE_QUIET DISPATCH_TEST_DECISIONS_STEP_INTERVAL DISPATCH_TEST_CI_RECONCILE_INTERVAL DISPATCH_TEST_REDELIVERY_INTERVAL DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL DISPATCH_TEST_HNSW_FREEZE_INTERVAL DISPATCH_TEST_PROCESS_HEARTBEAT DISPATCH_TEST_COVERAGE_FILL_TIMEOUT DISPATCH_TEST_COVERAGE_FILL_BACKOFF DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT DISPATCH_TEST_BOOT_REPAIR_RETRY DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY DISPATCH_TEST_SEARCH_INDEX_RETRY DISPATCH_TEST_HTTP_DRAIN DISPATCH_TEST_POOL_IDLE DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT DISPATCH_TEST_RATE_READING_BEFORE_RESET DISPATCH_TEST_OIDC_DISCOVERY_RETRY", "1ms", "optional positive test durations gated by hooks"},
	{"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", "20s", "an optional deadline after the statement timeout"},
	{"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD DISPATCH_TEST_COVERAGE_FILL_FAILURES", "1", "optional positive test counts gated by hooks"},
	{"DISPATCH_TEST_POOL_BUDGET", "100", "an optional test pool limit gated by hooks"},
	{"DISPATCH_TEST_DELIVERY_COMMIT", "hold", "an optional test transaction hold gated by hooks"},
	{"DISPATCH_MEANING_FILL_DUTY", "0.25", "an independent pacing share"},
	{"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", "2097152", "an independent pacing rate"},
	{"DISPATCH_MERGE_WINDOW_QUEUE_CAPS", "acme/widgets=4", "an optional repository-keyed cap, not a required companion"},
	{"DISPATCH_MERGE_BOT_STACKS", "acme/widgets", "an optional proven-stack list"},
	{"NATS_URLS", "nats://127.0.0.1:4222", "a transport URL with a default, not a set-together group"},
	{"NATS_NKEY_SEED", "", "an optional credential, mutually exclusive with other credential forms"},
	{"NATS_SERVICE_TOKEN_FILE NATS_SERVICE_GOOGLE_AUDIENCE", "fixture", "optional mutually exclusive credentials"},
	{"ENVOY_NATS_SOCKS5_PROXY", "127.0.0.1:1055", "an optional transport override"},
	{"ENVOY_NATS_REPLICAS", "1", "an independent bucket replica count"},
	{"DISPATCH_TEST_BROKER_IAM_URL", "http://127.0.0.1:8777", "an optional test override, not a required broker companion"},
	{"DISPATCH_SEARCH_FILL DISPATCH_TEXT_TREE_FILL", "on", "independent background-fill switches"},
	{"DISPATCH_SEARCH_HEDGE_AFTER", "1s", "an optional search hedge"},
	{"DISPATCH_LISTEN_HOST", "127.0.0.1", "a listener address default, not a required companion"},
	{"DISPATCH_PORT DISPATCH_PPROF_PORT", "8766", "independent listener ports"},
	{"DISPATCH_LISTEN_FD", "", "an optional inherited socket, not a companion requirement"},
	{"DISPATCH_MAX_LIVE_ROOMS DISPATCH_MAX_DOC_CONNECTIONS", "1000", "independent admission limits"},
	{"DISPATCH_SERVER_URL", "https://dispatch.example", "the canonical origin has no required companion"},
	{"DISPATCH_SERVED_ORIGINS", "https://served.example", "an optional additional origin list"},
	{"DISPATCH_FORMER_ORIGINS", "https://former.example", "an optional retired-origin list"},
	{"DISPATCH_CONVERSATION_FRAME_ORIGINS", "https://frame.example", "optional framing origins"},
	{"DISPATCH_TRUSTED_PROXY_RANGES", "192.0.2.0/24", "an optional trust-boundary list"},
	{"DISPATCH_FILE_STORE_BUCKET", "fixture-bucket", "an optional file-store selection"},
	{"DISPATCH_LARGE_FILE_STORAGE", "the file store", "independent upload guidance"},
	{"DISPATCH_MODEL_DEPLOYMENT_QUOTAS", "grok-4.7=1000000", "deployment pacing is optional and requires no model group"},
}

func r1AcceptedValues(t *testing.T, groups []r1Group) map[string]string {
	t.Helper()
	accepted := map[string]string{}
	for _, group := range groups {
		for _, setting := range append(slices.Clone(group.members), group.governing...) {
			for name, value := range setting.set {
				if value != r1Unset && accepted[name] == "" {
					accepted[name] = value
				}
			}
		}
		for name, value := range group.whole {
			if value != r1Unset && accepted[name] == "" {
				accepted[name] = value
			}
		}
	}
	for _, row := range r1NoGroup {
		for _, name := range strings.Fields(row.names) {
			if accepted[name] == "" {
				accepted[name] = row.value
			}
		}
	}
	_, accepted["DISPATCH_APP_PEM_B64"] = githubtest.Key(t)
	accepted["NATS_NKEY_SEED"], _ = testnats.User(t)
	accepted["DISPATCH_TEST_GOING_FROZEN_SEARCH"] = writeFile(t, "frozen-search.jsonl",
		`{"project":"ACME","words":"fixture","reads":[{"read_at":"2026-12-20T01:26:06Z","answer":{"results":[],"total":0,"limit":20,"offset":0,"took_ms":1}}]}`+"\n")
	accepted["DISPATCH_LISTEN_FD"], _ = listeningFD(t, "tcp4", "127.0.0.1:0")
	accepted["DISPATCH_DEV_EMBEDDER"] = "1"
	accepted["DISPATCH_AZURE_EMBED_DEPLOYMENT"] = "embed-v-4-0"
	for _, row := range settings() {
		if row.File {
			if value := accepted[row.Name]; value != "" {
				accepted[row.fileVariable()] = writeFile(t, row.Name, value+"\n")
			}
		}
	}
	return accepted
}

func r1CheckCoverage(t *testing.T, groups []r1Group, accepted map[string]string) {
	t.Helper()
	covered := map[string]bool{}
	for _, group := range groups {
		for _, member := range group.members {
			covered[member.name] = true
		}
		for _, governing := range group.governing {
			for name := range governing.set {
				covered[name] = true
			}
		}
	}
	for _, row := range r1NoGroup {
		if row.why == "" {
			t.Errorf("in-no-group entry %s has no reason", row.names)
		}
		for _, name := range strings.Fields(row.names) {
			covered[name] = true
		}
	}
	for _, row := range settings() {
		if !covered[row.Name] {
			t.Errorf("%s is neither a member, an enabler nor explicitly in no group", row.Name)
		}
		delete(covered, row.Name)
		if row.File {
			delete(covered, row.fileVariable())
		}
		if accepted[row.Name] == "" {
			t.Errorf("%s has no accepted-value fix", row.Name)
		}
	}
	for name := range covered {
		t.Errorf("coverage entry %s names no setting row", name)
	}
}

func r1Named(t *testing.T) []r1Case {
	t.Helper()
	_, pem := githubtest.Key(t)
	const rd = "DISPATCH_REWRITE_DEFINE_MODEL_"
	return []r1Case{
		{"the reviewer's finding 1: dev sign-in beside Google's issuer alone", r1Env(r1DevSignIn, r1Set("DISPATCH_SIGNIN_ISSUER", googleIssuer))},
		{"the reviewer's finding 2: an anthropic kind beside a ceiling no call fits in", map[string]string{rd + "KIND": "anthropic", rd + "TOKENS_PER_MINUTE": "1"}},
		{"the reviewer's finding 3: an azure test model in a list the boot read in part", r1Env(r1Hooks, r1Set(testModelsSetting, "gm-1=azure,planted"))},
		{"the reviewer's finding 4a: an azure test model and no Azure setting", r1Env(r1Hooks, r1Set(testModelsSetting, "gm-1=azure"))},
		{"a deployment quota beside Rewrite and Define", r1Env(r1ModelGroup(rd), r1Set("DISPATCH_MODEL_DEPLOYMENT_QUOTAS", "claude-haiku-4-5-20251001=1"))},
		{"a deployment quota beside the command bar", r1Env(r1ModelGroup("DISPATCH_COMMAND_BAR_MODEL_"), r1Set("DISPATCH_MODEL_DEPLOYMENT_QUOTAS", "claude-haiku-4-5-20251001=1"))},
		{"a deployment quota beside an Azure test model", r1Env(r1Hooks, map[string]string{
			"DISPATCH_TEST_MODELS": "gm-1=azure", "DISPATCH_MODEL_DEPLOYMENT_QUOTAS": "gm-1=1",
		})},
		{"a deployment quota beside an Anthropic test model", r1Env(r1Hooks, map[string]string{
			"DISPATCH_TEST_MODELS": "gm-2=anthropic", "DISPATCH_MODEL_DEPLOYMENT_QUOTAS": "gm-2=1",
		})},
		{"the reviewer's finding 4b: an azure group beside the stand-in and the tenant alone", r1Env(r1Hooks, map[string]string{
			"DISPATCH_TEST_MODEL_URL": r1StandIn, rd + "KIND": "azure", rd + "DEPLOYMENT": "grok-4.7", rd + "TOKENS_PER_MINUTE": "60000", "DISPATCH_AZURE_TENANT_ID": "tenant-id",
		})},
		{"the architect's case A: dev sign-in beside the issuer alone", r1Env(r1DevSignIn, r1Set("DISPATCH_SIGNIN_ISSUER", r1SignInIssuer))},
		{"the architect's case B: dev sign-in beside the cancel key alone and a remote API base", r1Env(r1DevSignIn, map[string]string{
			"DISPATCH_CANCEL_APP_PEM_B64": pem, "DISPATCH_GITHUB_API_BASE": "https://api.github.com",
		})},
		{"both App keys beside dev sign-in and a remote API base", r1Env(r1DevSignIn, map[string]string{
			"DISPATCH_APP_CLIENT_ID": "Iv1.primary", "DISPATCH_APP_PEM_B64": pem,
			"DISPATCH_CANCEL_APP_PEM_B64": pem, "DISPATCH_GITHUB_API_BASE": "https://api.github.com",
		})},
		{"the primary App key beside refused dev sign-in", r1Env(r1DevSignIn, map[string]string{
			"DISPATCH_DEV_SIGNIN": "yes", "DISPATCH_APP_CLIENT_ID": "Iv1.primary", "DISPATCH_APP_PEM_B64": pem,
			"DISPATCH_GITHUB_API_BASE": "https://api.github.com",
		})},
		{"the primary App key beside dev sign-in and a refused API base", r1Env(r1DevSignIn, map[string]string{
			"DISPATCH_APP_CLIENT_ID": "Iv1.primary", "DISPATCH_APP_PEM_B64": pem,
			"DISPATCH_GITHUB_API_BASE": "not-a-url",
		})},
		{"a refused stand-in beside only an endpoint", r1Env(r1Hooks, map[string]string{"DISPATCH_TEST_MODEL_URL": "stand-in", rd + "ENDPOINT": r1ModelEndpoint})},
		{"a refused stand-in beside only a key file", r1Env(r1Hooks, map[string]string{"DISPATCH_TEST_MODEL_URL": "stand-in", rd + "KEY_FILE": r1KeyFile})},
		{"a refused stand-in beside only a scope", r1Env(r1Hooks, map[string]string{"DISPATCH_TEST_MODEL_URL": "stand-in", rd + "SCOPE": "api://models/.default"})},
		{"a non-enabling NATS flag leaves repository requirements unchanged", map[string]string{
			"DISPATCH_NATS_DISABLED": "yes", "DISPATCH_MERGE_WINDOW_REPOS": "acme/widgets", "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approval",
		}},
		{"open propagates from refused dev sign-in through IAP identity", r1Env(r1DevSignIn, map[string]string{
			"DISPATCH_DEV_SIGNIN": "yes", "DISPATCH_IDENTITY": "iap",
		})},
		{"a refused repository list leaves the approval pair open", map[string]string{
			"DISPATCH_MERGE_WINDOW_REPOS": "acme", "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "approval",
		}},
		{"the cancel key's own refusal precedes a required App ID", map[string]string{
			"DISPATCH_CANCEL_APP_CLIENT_ID": "Iv1.cancel", "DISPATCH_CANCEL_APP_PEM_B64": "not-a-key",
		}},
		{"the three report classes precede lexical order", r1Env(r1DevSignIn, map[string]string{
			"DISPATCH_CANCEL_APP_CLIENT_ID": "Iv1.cancel", "DISPATCH_CANCEL_APP_PEM_B64": "not-a-key",
			"DISPATCH_SIGNIN_ISSUER": googleIssuer,
		})},
	}
}

// The unknown names below are rendered by envoy-infra-v16.1.0. Keeping them beside its other
// settings also catches a future removedSettings entry that would stop the older deployment.
func TestServingBootStartsBesideAnUnknownDispatchVariable(t *testing.T) {
	// Not parallel: t.Setenv exposes the unknown name to a boot control that scans process names.
	const unknown = "DISPATCH_SIGNIN_OUTSIDE"
	t.Setenv(unknown, "1")
	values := r1Infrastructure161Environment(t)
	if _, err := resolveBootConfig(envGetter(values)); err != nil {
		t.Fatalf("serving boot refuses envoy-infra-v16.1.0's environment: %v", err)
	}
	found := reported(r1ConfigCheck(values))
	if !slices.ContainsFunc(found, func(problem settingProblem) bool { return problem.Name == unknown && problem.Class == "unknown" }) {
		t.Errorf("config check does not identify the unread production variable %s:\n%s", unknown, r1List(found))
	}
}

func r1Infrastructure161Environment(t *testing.T) map[string]string {
	t.Helper()
	seed, _ := testnats.User(t)
	return map[string]string{
		"HOME":                              t.TempDir(),
		"XDG_CONFIG_HOME":                   t.TempDir(),
		"DATABASE_URL":                      "postgres://dispatch@127.0.0.1:5432/dispatch",
		"DISPATCH_AGENT_TOKEN":              "agent-token",
		"DISPATCH_SIGNING_KEY":              "fixture-signing-key",
		"DISPATCH_PUSH_VAPID_KEY":           "fixture-push-key",
		"DISPATCH_SIGNIN_CLIENT_SECRET":     "client-secret-not-a-secret",
		"DISPATCH_SIGNIN_ISSUER":            googleIssuer,
		"DISPATCH_SIGNIN_CLIENT_ID":         "example-client-id",
		"DISPATCH_SIGNIN_DOMAIN":            "example.com",
		"DISPATCH_SIGNIN_WORKSPACE_DOMAINS": "example.net,example.org",
		"DISPATCH_SIGNIN_OUTSIDE":           "1",
		"DISPATCH_OUTSIDE_ORIGIN":           "https://dispatch-outside.example.com",
		"DISPATCH_SIGNIN_PASSKEY":           "1",
		"DISPATCH_SERVER_URL":               "https://example-dispatch.example-tailnet.ts.net",
		"DISPATCH_LISTEN_HOST":              "0.0.0.0",
		"DISPATCH_NATIVE_REMOVAL_STEP":      "off",
		"NATS_URLS":                         "nats://example-hub.example-tailnet.ts.net:4222",
		"ENVOY_ALLOW_REMOTE_NATS":           "1",
		"NATS_NKEY_SEED_FILE":               writeFile(t, "nats-seed", seed),
		"ENVOY_NATS_SOCKS5_PROXY":           "example-dispatch-tailnet.dispatch.svc.cluster.local:1055",
		"ENVOY_URL":                         "http://example-dispatch-listener.dispatch.svc.cluster.local:9020",
		"ENVOY_ACCOUNT_TOKEN_FILE":          "/var/run/secrets/envoy-listener/token",
		"ENVOY_TOKEN":                       "envoy-token",
	}
}

func TestConfigCheckGeneratedRowsMatchTheBinary(t *testing.T) {
	t.Parallel()
	rows := r1Named(t)
	rows = append(rows, r1Case{"envoy-infra-v16.1.0's rendered environment", r1Infrastructure161Environment(t)})
	for _, tc := range rows {
		if !strings.Contains(tc.name, "finding 1:") && !strings.Contains(tc.name, "finding 3:") &&
			!strings.Contains(tc.name, "case B:") && !strings.Contains(tc.name, "envoy-infra-v16.1.0") {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := r1Env(map[string]string{
				"DATABASE_URL":         "postgres://dispatch@127.0.0.1:5432/dispatch",
				"DISPATCH_AGENT_TOKEN": "agent-token", "XDG_CONFIG_HOME": t.TempDir(),
			}, tc.env)
			found := reported(r1ConfigCheck(env))
			var lines []string
			for _, problem := range found {
				lines = append(lines, problem.Name+": "+problem.Class)
			}
			code, stdout, stderr := runReleaseCommand(t, env, "config", "check")
			wantCode := 0
			if len(lines) > 0 {
				wantCode = 1
			}
			if code != wantCode || strings.TrimSpace(stderr) != strings.Join(lines, "\n") {
				t.Errorf("binary exit=%d stdout=%q stderr=%q; in-process judgment exit=%d problems=%q", code, stdout, stderr, wantCode, strings.Join(lines, "\n"))
			}
		})
	}
}
