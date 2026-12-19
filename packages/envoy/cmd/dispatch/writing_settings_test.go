package main

import (
	"errors"
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const (
	rewriteDefineModel = "DISPATCH_REWRITE_DEFINE_MODEL_"
	// gatewayEndpoint is the model gateway as a pod reaches it, over plain HTTP to a cluster
	// Service.
	gatewayEndpoint = "http://model-gateway.model-gateway.svc.cluster.local:4000"
)

// rewriteDefineGroup is Rewrite and Define's model group of a resolved boot.
func rewriteDefineGroup(w writingSettings) modelGroup { return w.RewriteDefineModel }

// standInGroup is a model group under prefix as a dispatchd-test process sets it beside the
// stand-in model (DISPATCH_TEST_MODEL_URL): its kind, its deployment and its ceiling. The
// production build refuses the stand-in setting, so only a test of dispatchd-test, in process or
// started as a process, resolves it.
func standInGroup(prefix, kind string, overrides map[string]string) map[string]string {
	return withOverrides(map[string]string{
		"DISPATCH_TEST_MODEL_URL":    "http://127.0.0.1:9040",
		prefix + "KIND":              kind,
		prefix + "DEPLOYMENT":        "stand-in-" + strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(prefix, "DISPATCH_"), "_MODEL_")),
		prefix + "TOKENS_PER_MINUTE": "1000000",
	}, overrides)
}

// azureGroup is a whole azure model group under prefix, with the shared Azure sign-in beside it,
// which the group reads with no azure embedder or answerer.
func azureGroup(prefix string, overrides map[string]string) map[string]string {
	return withOverrides(withOverrides(map[string]string{
		prefix + "KIND":              "azure",
		prefix + "ENDPOINT":          "https://models.example/models",
		prefix + "DEPLOYMENT":        "grok-4.7",
		prefix + "TOKENS_PER_MINUTE": "60000",
	}, azureFederated), overrides)
}

// anthropicGroup is a whole anthropic model group under prefix, at a gateway over plain HTTP.
func anthropicGroup(prefix string, overrides map[string]string) map[string]string {
	return withOverrides(map[string]string{
		prefix + "KIND":              "anthropic",
		prefix + "ENDPOINT":          gatewayEndpoint,
		prefix + "DEPLOYMENT":        "claude-haiku-4-5-20251001",
		prefix + "KEY_FILE":          "/var/run/model-gateway-key/key",
		prefix + "TOKENS_PER_MINUTE": "40000",
	}, overrides)
}

// noAzureSignIn unsets the shared Azure sign-in, for a configuration with no azure model, so
// the refusal of a sign-in no one reads does not come first.
var noAzureSignIn = map[string]string{"DISPATCH_AZURE_TENANT_ID": "", "DISPATCH_AZURE_CLIENT_ID": "", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE": ""}

// A whole group of either kind parses into the group the server's model clients are built from.
func TestAWholeModelGroupParses(t *testing.T) {
	if got, want := resolveWith(t, azureGroup(rewriteDefineModel, nil)).Writing.RewriteDefineModel, (modelGroup{
		Kind: "azure", Endpoint: "https://models.example/models", Deployment: "grok-4.7",
		Scope: embed.DefaultEntraScope, TokensPerMinute: 60000,
		TenantID: "tenant-id", ClientID: "client-id", FederatedToken: "/var/run/secrets/azure-federation/token",
	}); got != want {
		t.Errorf("azure group = %+v, want %+v", got, want)
	}
	if got, want := resolveWith(t, anthropicGroup(rewriteDefineModel, nil)).Writing.RewriteDefineModel, (modelGroup{
		Kind: "anthropic", Endpoint: gatewayEndpoint, Deployment: "claude-haiku-4-5-20251001",
		KeyFile: "/var/run/model-gateway-key/key", TokensPerMinute: 40000,
	}); got != want {
		t.Errorf("anthropic group = %+v, want %+v", got, want)
	}
}

// A group set in part refuses the boot, naming each setting it is missing: its kind, its endpoint,
// its deployment and its ceiling, and an anthropic group's key file.
func TestAModelGroupSetInPartRefusesBootNamingTheMissingSetting(t *testing.T) {
	const prefix = rewriteDefineModel
	for _, field := range []string{"KIND", "ENDPOINT", "DEPLOYMENT", "TOKENS_PER_MINUTE"} {
		refusedWith(t, azureGroup(prefix, map[string]string{prefix + field: ""}), prefix+field+" missing")
		refusedWith(t, anthropicGroup(prefix, map[string]string{prefix + field: " "}), prefix+field+" missing")
	}
	refusedWith(t, anthropicGroup(prefix, map[string]string{prefix + "KEY_FILE": ""}), prefix+"KEY_FILE missing")
	// One setting alone names every one the group still needs.
	refusedWith(t, map[string]string{prefix + "DEPLOYMENT": "grok-4.7"},
		prefix+"DEPLOYMENT set, but "+prefix+"KIND, "+prefix+"ENDPOINT, "+prefix+"TOKENS_PER_MINUTE missing")
}

// leastCharged is the least a call of Rewrite and Define's group is charged under the default rule
// sets, as the boot weighs it: the pacer's charge (modelpace.Charge) of the shortest system prompt
// of the rewrites and the definitions, with their reply bound. A test model, which a request names
// in place of that group, sends the same calls, so it is charged the same least.
func leastCharged(t *testing.T) (least, bound int) {
	t.Helper()
	runes, err := reviewer.LeastSystemPromptRunes(reviewer.DefaultRules, reviewer.PurposeRewrite, reviewer.PurposeDefine)
	if err != nil {
		t.Fatal(err)
	}
	return modelpace.Charge(runes, reviewer.DefaultOutputTokens), reviewer.DefaultOutputTokens
}

// Each call is charged its prompt's estimated tokens and its whole reply bound before it is sent,
// and no call's prompt is shorter than the shortest system prompt of the calls the group sends, so
// a minute's quota not more than that charge could serve no call. Rewrite and Define's ceiling at
// that charge refuses the boot, naming the setting, its value, the group's calls, the charge and
// the bound, and a ceiling one token more starts. The rule sets of DISPATCH_REVIEWER_RULES set the
// shortest prompt, so a ceiling that fits the phrases rule set alone is refused under the default
// ones. So it is with the quota DISPATCH_MODEL_DEPLOYMENT_QUOTAS names for the group's deployment,
// and a quota for a deployment no group names is not judged by this rule. A group on the
// answerer's deployment (the same kind, endpoint host and deployment) is paced at the answerer's
// quota where no quota names that deployment, so that quota is held to it too; an answerer on
// another endpoint host, of another deployment or beside a group of another kind is another
// limiter and is not judged. A group beside the stand-in model and the test models, dispatchd-test's
// alone, are held the same (TestATestModelsMinutesQuotaNoCallFitsRefusesBoot).
func TestAMinutesQuotaNoCallFitsRefusesBoot(t *testing.T) {
	const (
		quotas        = "DISPATCH_MODEL_DEPLOYMENT_QUOTAS"
		answererQuota = "DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE"
		why           = ": each call is charged its prompt's estimated tokens and its whole reply bound before it is sent, so a minute's quota no larger could serve no call"
	)
	// starts fails the test where the boot refuses env.
	starts := func(t *testing.T, what string, env map[string]string) {
		t.Helper()
		if _, err := resolveBootConfig(bootEnvironment(env)); err != nil {
			t.Errorf("%s: the boot is refused: %v", what, err)
		}
	}
	least, bound := leastCharged(t)
	at, over := strconv.Itoa(least), strconv.Itoa(least+1)
	t.Run("Rewrite and Define's group", func(t *testing.T) {
		const prefix = rewriteDefineModel
		if least <= bound {
			t.Fatalf("the least charge %d is not more than the reply bound %d: the system prompt adds nothing", least, bound)
		}
		ceiling := prefix + "TOKENS_PER_MINUTE"
		charged := at + ", the least Rewrite and Define's rewrites and definitions are charged (a reply bound of " + strconv.Itoa(bound) + " tokens and the shortest system prompt of those calls)"
		refusedWith(t, anthropicGroup(prefix, map[string]string{ceiling: at}), ceiling+"="+at+" is not more than "+charged+why)
		if got := resolveWith(t, anthropicGroup(prefix, map[string]string{ceiling: over})).Writing.RewriteDefineModel.TokensPerMinute; got != least+1 {
			t.Errorf("a ceiling one over the charge: TokensPerMinute = %d, want %d", got, least+1)
		}
		runes, err := reviewer.LeastSystemPromptRunes([]reviewer.RuleSet{reviewer.RulePhrases}, reviewer.PurposeRewrite, reviewer.PurposeDefine)
		if err != nil {
			t.Fatal(err)
		}
		fits := modelpace.Charge(runes, bound) + 1
		if fits > least {
			t.Fatalf("a ceiling over the charge of the phrases rule set alone, %d, is over the least under the default ones, %d: no row below tells the rule sets apart", fits, least)
		}
		starts(t, "a ceiling over the charge of the phrases rule set alone", anthropicGroup(prefix, map[string]string{ceiling: strconv.Itoa(fits), "DISPATCH_REVIEWER_RULES": "phrases"}))
		refusedWith(t, anthropicGroup(prefix, map[string]string{ceiling: strconv.Itoa(fits)}), ceiling+"="+strconv.Itoa(fits)+" is not more than "+charged+why)

		// anthropicGroup's deployment is claude-haiku-4-5-20251001, and grok-4.7 is no group's.
		const deployment = "claude-haiku-4-5-20251001"
		refusedWith(t, anthropicGroup(prefix, map[string]string{quotas: deployment + "=" + at}),
			quotas+" names "+deployment+"="+at+", not more than "+charged+", which go to that deployment ("+prefix+"DEPLOYMENT)"+why)
		got := resolveWith(t, anthropicGroup(prefix, map[string]string{quotas: deployment + "=" + over + ",grok-4.7=1"})).Writing.DeploymentQuotas
		if want := map[string]int{deployment: least + 1, "grok-4.7": 1}; !maps.Equal(got, want) {
			t.Errorf("a quota one over the charge, and one for a deployment no group names: DeploymentQuotas = %v, want %v", got, want)
		}

		// The answerer's deployment is chat-deployment at chat.example (azureChatEnvironment).
		// An azure group that names it at that host shares the answerer's limiter, whatever the
		// path of its endpoint.
		onAnswerer := func(quota string, overrides map[string]string) map[string]string {
			return azureChatEnvironment(withOverrides(azureGroup(prefix, map[string]string{
				answererQuota: quota, prefix + "ENDPOINT": "https://chat.example/openai/v1", prefix + "DEPLOYMENT": "chat-deployment",
			}), overrides))
		}
		refusedWith(t, onAnswerer(at, nil), answererQuota+"="+at+" is not more than "+charged+
			", which go to the answerer's deployment ("+prefix+"DEPLOYMENT) and are paced at its quota, since "+quotas+" names none for it"+why)
		starts(t, "the answerer's quota one over the charge", onAnswerer(over, nil))
		starts(t, "a group on another endpoint host", onAnswerer(at, map[string]string{prefix + "ENDPOINT": "https://models.example/models"}))
		starts(t, "a group of another deployment", onAnswerer(at, map[string]string{prefix + "DEPLOYMENT": "grok-4.7"}))
		starts(t, "a quota that names the answerer's deployment", onAnswerer(at, map[string]string{quotas: "chat-deployment=" + over}))
		starts(t, "a group of another kind", azureChatEnvironment(anthropicGroup(prefix, map[string]string{
			answererQuota: at, prefix + "ENDPOINT": "https://chat.example", prefix + "DEPLOYMENT": "chat-deployment",
		})))
	})
}

// The boot refuses the answerer's quota exactly where the pacer would refuse a group's call for
// good. Each row is Rewrite and Define's group beside an answerer whose quota is the least the
// group's calls are charged. The boot is asked first. Then the answerer and the group join a pacer
// as main joins them (newAnswerer, modelGroup.pace), and the group is charged a call of the
// shortest system prompt of the rewrites and definitions and a user message of one token, as it
// charges every call (modelpace.Caller.Reserve): the pacer refuses it for good in the rows the
// boot refuses, and serves it in the others. The boot models how the pacer picks a deployment's
// rate and what it charges, and this holds the two together.
func TestTheBootRefusesTheAnswerersQuotaWhereThePacerRefusesTheCall(t *testing.T) {
	least, bound := leastCharged(t)
	runes, err := reviewer.LeastSystemPromptRunes(reviewer.DefaultRules, reviewer.PurposeRewrite, reviewer.PurposeDefine)
	if err != nil {
		t.Fatal(err)
	}
	at, over := strconv.Itoa(least), strconv.Itoa(least+1)
	for name, row := range map[string]struct {
		overrides map[string]string
		refused   bool
	}{
		"a group on the answerer's deployment":         {nil, true},
		"a group on another endpoint host":             {map[string]string{rewriteDefineModel + "ENDPOINT": "https://models.example/models"}, false},
		"a group of another deployment":                {map[string]string{rewriteDefineModel + "DEPLOYMENT": "grok-4.7"}, false},
		"a quota that names the answerer's deployment": {map[string]string{"DISPATCH_MODEL_DEPLOYMENT_QUOTAS": "chat-deployment=" + over}, false},
	} {
		t.Run(name, func(t *testing.T) {
			env := func(answererQuota string) map[string]string {
				return azureChatEnvironment(withOverrides(azureGroup(rewriteDefineModel, map[string]string{
					"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": answererQuota,
					rewriteDefineModel + "ENDPOINT":         "https://chat.example/openai/v1",
					rewriteDefineModel + "DEPLOYMENT":       "chat-deployment",
				}), row.overrides))
			}
			if _, err := resolveBootConfig(bootEnvironment(env(at))); (err != nil) != row.refused {
				t.Errorf("the boot: %v, want refused %t", err, row.refused)
			}
			// The settings resolve with the answerer's quota over the charge, and it is lowered
			// to it after.
			boot := resolveWith(t, env(over))
			boot.Answerer.TokensPerMinute = least
			pacer := modelpace.New(modelpace.Config{Quotas: boot.Writing.DeploymentQuotas})
			if _, err := newAnswerer(boot.Answerer, pacer); err != nil {
				t.Fatalf("newAnswerer: %v", err)
			}
			pace, err := boot.Writing.RewriteDefineModel.pace(pacer)
			if err != nil {
				t.Fatal(err)
			}
			var want error
			if row.refused {
				want = modelpace.ErrPastDeadline
			}
			if _, err := pace.Reserve(t.Context(), runes+modelpace.CharsPerToken, bound); !errors.Is(err, want) {
				t.Errorf("the pacer, charged the shortest call: %v, want %v", err, want)
			}
		})
	}
}

// An answerer's call is charged its request's estimated tokens before it is sent and no reply bound,
// and every call sends the rules' system message and the search tool (going.LeastCallChars), so a
// quota that paces the answerer and is not more than that charge could serve no call, and every
// question would end on the pacer's refusal. The boot refuses it, naming the setting, its value and
// that charge: the quota DISPATCH_MODEL_DEPLOYMENT_QUOTAS names for the answerer's deployment, the
// azure form's DISPATCH_AZURE_CHAT_DEPLOYMENT and the endpoint form's DISPATCH_CHAT_MODEL, and the
// azure form's own DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE, the ceiling on its share whatever quota
// paces the deployment. A quota one token more starts.
func TestAQuotaNoAnswererCallFitsRefusesBoot(t *testing.T) {
	const why = ": each call is charged its prompt's estimated tokens and its whole reply bound before it is sent, so a minute's quota no larger could serve no call"
	least := modelpace.Charge(going.LeastCallChars(), 0)
	at, over := strconv.Itoa(least), strconv.Itoa(least+1)
	charged := at + ", the least the answerer's calls are charged (its system prompt and its search tool, and no reply bound)"
	for _, row := range []struct {
		place, deployment, setting string
		env                        func(map[string]string) map[string]string
	}{
		{"azure", "chat-deployment", "DISPATCH_AZURE_CHAT_DEPLOYMENT", azureChatEnvironment},
		{"endpoint", "chat-model", "DISPATCH_CHAT_MODEL", endpointChatEnvironment},
	} {
		t.Run(row.place, func(t *testing.T) {
			refusedWith(t, row.env(map[string]string{"DISPATCH_MODEL_DEPLOYMENT_QUOTAS": row.deployment + "=" + at}),
				"DISPATCH_MODEL_DEPLOYMENT_QUOTAS names "+row.deployment+"="+at+", not more than "+charged+", which go to that deployment ("+row.setting+")"+why)
			if got := resolveWith(t, row.env(map[string]string{"DISPATCH_MODEL_DEPLOYMENT_QUOTAS": row.deployment + "=" + over})).Writing.DeploymentQuotas[row.deployment]; got != least+1 {
				t.Errorf("the answerer's deployment's quota one over the charge: %d, want %d", got, least+1)
			}
		})
	}
	refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": at}),
		"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE="+at+" is not more than "+charged+why)
	if got := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": over})).Answerer.TokensPerMinute; got != least+1 {
		t.Errorf("the answerer's quota one over the charge: %d, want %d", got, least+1)
	}
}

// An anthropic group's call carries its key, so its endpoint is http only to a host inside the
// machine or the cluster: localhost, a loopback address, or a cluster Service's name. http to any
// other host refuses the boot, naming the setting, and https to it starts. The anthropic test
// models, dispatchd-test's alone, are held the same (TestAnAnthropicTestModelCallsPlainHTTPOnlyInsideTheCluster).
func TestAnAnthropicGroupCallsPlainHTTPOnlyInsideTheCluster(t *testing.T) {
	for _, endpoint := range []string{
		gatewayEndpoint, "http://model-gateway.model-gateway.svc:4000", "http://localhost:4000", "http://127.0.0.1:4000",
		"http://[::1]:4000", "https://model-gateway.example:4000",
	} {
		resolveWith(t, anthropicGroup(rewriteDefineModel, map[string]string{rewriteDefineModel + "ENDPOINT": endpoint}))
	}
	for _, endpoint := range []string{"http://model-gateway.example:4000", "http://10.0.0.7:4000", "http://model-gateway:4000", "http://svc.example"} {
		refusedWith(t, anthropicGroup(rewriteDefineModel, map[string]string{rewriteDefineModel + "ENDPOINT": endpoint}),
			rewriteDefineModel+"ENDPOINT="+strconv.Quote(endpoint)+" is http to a host outside the cluster, which would carry Rewrite and Define's model group's key in clear text")
	}
}
