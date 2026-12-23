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
	gatewayEndpoint    = "http://model-gateway.model-gateway.svc.cluster.local:4000"
)

func rewriteDefineGroup(w writingSettings) modelGroup { return w.RewriteDefineModel }

func azureGroup(prefix string, overrides map[string]string) map[string]string {
	return withOverrides(withOverrides(map[string]string{
		prefix + "KIND":              "azure",
		prefix + "ENDPOINT":          "https://models.example/models",
		prefix + "DEPLOYMENT":        "grok-4.7",
		prefix + "TOKENS_PER_MINUTE": "60000",
	}, azureFederated), overrides)
}

func anthropicGroup(prefix string, overrides map[string]string) map[string]string {
	return withOverrides(map[string]string{
		prefix + "KIND":              "anthropic",
		prefix + "ENDPOINT":          gatewayEndpoint,
		prefix + "DEPLOYMENT":        "claude-haiku-4-5-20251001",
		prefix + "KEY_FILE":          "/var/run/model-gateway-key/key",
		prefix + "TOKENS_PER_MINUTE": "40000",
	}, overrides)
}

func standInGroup(prefix, kind string, overrides map[string]string) map[string]string {
	return withOverrides(map[string]string{
		"DISPATCH_TEST_HOOKS":        "1",
		"DISPATCH_TEST_MODEL_URL":    "http://127.0.0.1:9040",
		prefix + "KIND":              kind,
		prefix + "DEPLOYMENT":        "stand-in-" + strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(prefix, "DISPATCH_"), "_MODEL_")),
		prefix + "TOKENS_PER_MINUTE": "1000000",
	}, overrides)
}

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

func TestAModelGroupSetInPartRefusesBootNamingTheMissingSetting(t *testing.T) {
	const prefix = rewriteDefineModel
	for _, field := range []string{"KIND", "ENDPOINT", "DEPLOYMENT", "TOKENS_PER_MINUTE"} {
		refusedWith(t, azureGroup(prefix, map[string]string{prefix + field: ""}), prefix+field+" missing")
		refusedWith(t, anthropicGroup(prefix, map[string]string{prefix + field: " "}), prefix+field+" missing")
	}
	refusedWith(t, anthropicGroup(prefix, map[string]string{prefix + "KEY_FILE": ""}), prefix+"KEY_FILE missing")
}

func TestTheStandInModelURLNeedsTheTestHooks(t *testing.T) {
	refusedWith(t, map[string]string{"DISPATCH_TEST_MODEL_URL": "http://127.0.0.1:9040"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_MODEL_URL")
	refusedWith(t, standInGroup(rewriteDefineModel, "anthropic", map[string]string{"DISPATCH_TEST_HOOKS": ""}), "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_MODEL_URL")
	if got, want := resolveWith(t, standInGroup(rewriteDefineModel, "anthropic", nil)).Writing.RewriteDefineModel,
		(modelGroup{Kind: "anthropic", Endpoint: "http://127.0.0.1:9040", Deployment: "stand-in-rewrite_define", TokensPerMinute: 1000000, StandIn: true}); got != want {
		t.Errorf("an anthropic group beside the stand-in = %+v, want %+v", got, want)
	}
	if got, want := resolveWith(t, standInGroup(rewriteDefineModel, "azure", map[string]string{rewriteDefineModel + "API_VERSION": "2024-05-01-preview"})).Writing.RewriteDefineModel,
		(modelGroup{Kind: "azure", Endpoint: "http://127.0.0.1:9040", Deployment: "stand-in-rewrite_define", APIVersion: "2024-05-01-preview", TokensPerMinute: 1000000, StandIn: true}); got != want {
		t.Errorf("an azure group beside the stand-in = %+v, want %+v", got, want)
	}
	if got := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MODEL_URL": "http://127.0.0.1:9040"}).Writing.RewriteDefineModel; got != (modelGroup{}) {
		t.Errorf("Rewrite and Define's group = %+v, want unset: the stand-in sets no group", got)
	}
	for _, field := range []string{"ENDPOINT", "KEY_FILE", "SCOPE"} {
		refusedWith(t, standInGroup(rewriteDefineModel, "azure", map[string]string{rewriteDefineModel + field: "x"}), rewriteDefineModel+field)
	}
}

func testModelsEnv(overrides map[string]string) map[string]string {
	return withOverrides(withOverrides(map[string]string{
		"DISPATCH_TEST_HOOKS":                              "1",
		"DISPATCH_TEST_MODELS":                             " grok-4.7=azure , claude-haiku-5-5 = anthropic,",
		"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":              "https://models.example/models",
		"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE":     "60000",
		"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT":          gatewayEndpoint,
		"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE":          "/var/run/model-gateway-key/key",
		"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": "40000",
	}, azureFederated), overrides)
}

var noAzureSignIn = map[string]string{"DISPATCH_AZURE_TENANT_ID": "", "DISPATCH_AZURE_CLIENT_ID": "", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE": ""}

func refusedWithProblems(t *testing.T, overrides map[string]string, want map[string]string) {
	t.Helper()
	env := bootEnvironment(overrides)
	if _, err := resolveBootConfig(env); err == nil {
		t.Fatal("resolveBootConfig: no error, want a refusal")
	}
	_, _, found := collectConfig(env, nil)
	got := make(map[string]string)
	for _, problem := range reported(found) {
		got[problem.Name] = problem.Class
	}
	if !maps.Equal(got, want) {
		t.Errorf("configuration problems = %v, want %v", got, want)
	}
}

func TestAnAzureGroupSendsNoReasoningEffort(t *testing.T) {
	models := resolveWith(t, testModelsEnv(nil)).Writing.TestModels
	for name, want := range map[string]string{"grok-4.7": "", "claude-haiku-5-5": "off"} {
		model, err := models[name].agentloopModel()
		if err != nil {
			t.Fatal(err)
		}
		if model.Effort != want || model.ID != name {
			t.Errorf("%s calls %q at effort %q, want %q", name, model.ID, model.Effort, want)
		}
	}
}

func TestATestModelNamedWithAnEffortAsksForIt(t *testing.T) {
	models := resolveWith(t, testModelsEnv(map[string]string{
		"DISPATCH_TEST_MODELS": "Kimi-K3.1-Pro=azure,Kimi-K3.1-Pro:off=azure,claude-haiku-5-5:high=anthropic",
	})).Writing.TestModels
	plain := modelGroup{Kind: "azure", Endpoint: "https://models.example/models", Deployment: "Kimi-K3.1-Pro", Scope: embed.DefaultEntraScope,
		TokensPerMinute: 60000, TenantID: "tenant-id", ClientID: "client-id", FederatedToken: "/var/run/secrets/azure-federation/token"}
	off := plain
	off.Effort = "off"
	high := modelGroup{Kind: "anthropic", Endpoint: gatewayEndpoint, Deployment: "claude-haiku-5-5",
		KeyFile: "/var/run/model-gateway-key/key", TokensPerMinute: 40000, Effort: "high"}
	if want := map[string]modelGroup{"Kimi-K3.1-Pro": plain, "Kimi-K3.1-Pro:off": off, "claude-haiku-5-5:high": high}; !maps.Equal(models, want) {
		t.Errorf("TestModels = %+v, want %+v", models, want)
	}
	for name, want := range map[string]struct{ id, effort string }{
		"Kimi-K3.1-Pro":         {"Kimi-K3.1-Pro", ""},
		"Kimi-K3.1-Pro:off":     {"Kimi-K3.1-Pro", "off"},
		"claude-haiku-5-5:high": {"claude-haiku-5-5", "high"},
	} {
		model, err := models[name].agentloopModel()
		if err != nil {
			t.Fatal(err)
		}
		if model.ID != want.id || model.Effort != want.effort {
			t.Errorf("%s calls %q at effort %q, want %q at %q", name, model.ID, model.Effort, want.id, want.effort)
		}
	}

	for name, effort := range map[string]string{"Kimi-K3.1-Pro:max": "max", "Kimi-K3.1-Pro:": "", "Kimi-K3.1-Pro:off:low": "off:low", "Kimi-K3.1-Pro:OFF": "OFF"} {
		refusedWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS": name + "=azure,claude-haiku-5-5=anthropic"}),
			"DISPATCH_TEST_MODELS names "+name+", whose effort "+strconv.Quote(effort)+" is not one agentloop takes (expected <id> or <id>:<effort>, the effort one of off, minimal, low, medium, high)")
	}
	refusedWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS": ":off=azure,claude-haiku-5-5=anthropic"}), `DISPATCH_TEST_MODELS names ":off=azure"`)
}

func TestTheTestModels(t *testing.T) {
	models := resolveWith(t, testModelsEnv(nil)).Writing.TestModels
	want := map[string]modelGroup{
		"grok-4.7": {Kind: "azure", Endpoint: "https://models.example/models", Deployment: "grok-4.7", Scope: embed.DefaultEntraScope,
			TokensPerMinute: 60000, TenantID: "tenant-id", ClientID: "client-id", FederatedToken: "/var/run/secrets/azure-federation/token"},
		"claude-haiku-5-5": {Kind: "anthropic", Endpoint: gatewayEndpoint, Deployment: "claude-haiku-5-5",
			KeyFile: "/var/run/model-gateway-key/key", TokensPerMinute: 40000},
	}
	if !maps.Equal(models, want) {
		t.Errorf("TestModels = %+v, want %+v", models, want)
	}
	if models := resolveWith(t, nil).Writing.TestModels; models != nil {
		t.Errorf("unset: TestModels = %+v, want none", models)
	}
	refusedWithProblems(t, testModelsEnv(map[string]string{"DISPATCH_TEST_HOOKS": ""}), map[string]string{
		"DISPATCH_TEST_MODELS":                             "invalid",
		"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":              "conflict",
		"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE":     "conflict",
		"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT":          "conflict",
		"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE":          "conflict",
		"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": "conflict",
		"DISPATCH_AZURE_TENANT_ID":                         "conflict",
		"DISPATCH_AZURE_CLIENT_ID":                         "conflict",
		"DISPATCH_AZURE_FEDERATED_TOKEN_FILE":              "conflict",
	})

	standIn := resolveWith(t, map[string]string{
		"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MODEL_URL": "http://127.0.0.1:9040",
		"DISPATCH_TEST_MODELS": "grok-4.7=azure", "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "40000",
	}).Writing.TestModels
	if got, want := standIn["grok-4.7"], (modelGroup{Kind: "azure", Endpoint: "http://127.0.0.1:9040", Deployment: "grok-4.7", TokensPerMinute: 40000, StandIn: true}); got != want {
		t.Errorf("a test model beside the stand-in = %+v, want %+v", got, want)
	}
	refusedWithProblems(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODEL_URL": "http://127.0.0.1:9040"}), map[string]string{
		"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":     "conflict",
		"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT": "conflict",
		"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE": "conflict",
		"DISPATCH_AZURE_TENANT_ID":                "conflict",
		"DISPATCH_AZURE_CLIENT_ID":                "conflict",
		"DISPATCH_AZURE_FEDERATED_TOKEN_FILE":     "conflict",
	})

	refusedWithProblems(t, testModelsEnv(withOverrides(noAzureSignIn, map[string]string{"DISPATCH_TEST_MODELS": "claude-haiku-5-5=anthropic"})), map[string]string{
		"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":          "conflict",
		"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "conflict",
	})
	refusedWithProblems(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MODELS": "grok-4.7=azure"}, map[string]string{
		"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":          "required",
		"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "required",
		"DISPATCH_AZURE_TENANT_ID":                     "required",
		"DISPATCH_AZURE_CLIENT_ID":                     "required",
		"DISPATCH_AZURE_FEDERATED_TOKEN_FILE":          "required",
	})
}

func leastCharged(t *testing.T) (least, bound int) {
	t.Helper()
	return leastChargedUnder(t, reviewer.DefaultRules), reviewer.DefaultOutputTokens
}

func leastChargedUnder(t *testing.T, rules []reviewer.RuleSet) int {
	t.Helper()
	runes, err := reviewer.LeastSystemPromptRunes(rules, reviewer.PurposeRewrite, reviewer.PurposeDefine)
	if err != nil {
		t.Fatal(err)
	}
	return modelpace.Charge(runes, reviewer.DefaultOutputTokens)
}

func TestAMinutesQuotaNoCallFitsRefusesBoot(t *testing.T) {
	const (
		quotas = "DISPATCH_MODEL_DEPLOYMENT_QUOTAS"
		why    = ": each call is charged its prompt's estimated tokens and its whole reply bound before it is sent, so a minute's quota no larger could serve no call"
	)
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
		refusedWith(t, standInGroup(prefix, "azure", map[string]string{ceiling: at}), ceiling+"="+at+" is not more than "+charged+why)
		if got := resolveWith(t, anthropicGroup(prefix, map[string]string{ceiling: over})).Writing.RewriteDefineModel.TokensPerMinute; got != least+1 {
			t.Errorf("a ceiling one over the charge: TokensPerMinute = %d, want %d", got, least+1)
		}
		fits := leastChargedUnder(t, []reviewer.RuleSet{reviewer.RulePhrases}) + 1
		if fits > least {
			t.Fatalf("a ceiling over the charge of the phrases rule set alone, %d, is over the least under the default ones, %d: no row below tells the rule sets apart", fits, least)
		}
		starts(t, "a ceiling over the charge of the phrases rule set alone", anthropicGroup(prefix, map[string]string{ceiling: strconv.Itoa(fits), "DISPATCH_REVIEWER_RULES": "phrases"}))
		refusedWith(t, anthropicGroup(prefix, map[string]string{ceiling: strconv.Itoa(fits)}), ceiling+"="+strconv.Itoa(fits)+" is not more than "+charged+why)

		const deployment = "claude-haiku-4-5-20251001"
		refusedWith(t, anthropicGroup(prefix, map[string]string{quotas: deployment + "=" + at}),
			quotas+" names "+deployment+"="+at+", not more than "+charged+", which go to that deployment ("+prefix+"DEPLOYMENT)"+why)
		got := resolveWith(t, anthropicGroup(prefix, map[string]string{quotas: deployment + "=" + over + ",grok-4.7=1"})).Writing.DeploymentQuotas
		if want := map[string]int{deployment: least + 1, "grok-4.7": 1}; !maps.Equal(got, want) {
			t.Errorf("a quota one over the charge, and one for a deployment no group names: DeploymentQuotas = %v, want %v", got, want)
		}
	})
	t.Run("the test models", func(t *testing.T) {
		for kind, model := range map[string]string{"azure": "grok-4.7", "anthropic": "claude-haiku-5-5"} {
			ceiling := "DISPATCH_TEST_MODELS_" + strings.ToUpper(kind) + "_TOKENS_PER_MINUTE"
			charged := at + ", the least the " + kind + " test models' rewrites and definitions are charged (a reply bound of " + strconv.Itoa(bound) + " tokens and the shortest system prompt of those calls)"
			refusedWith(t, testModelsEnv(map[string]string{ceiling: at}), ceiling+"="+at+" is not more than "+charged+why)
			if got := resolveWith(t, testModelsEnv(map[string]string{ceiling: over})).Writing.TestModels[model].TokensPerMinute; got != least+1 {
				t.Errorf("%s one over the charge: TokensPerMinute = %d, want %d", ceiling, got, least+1)
			}
			refusedWith(t, testModelsEnv(map[string]string{quotas: model + "=" + at}),
				quotas+" names "+model+"="+at+", not more than "+charged+", which go to that deployment (DISPATCH_TEST_MODELS)"+why)
			if got := resolveWith(t, testModelsEnv(map[string]string{quotas: model + "=" + over})).Writing.DeploymentQuotas[model]; got != least+1 {
				t.Errorf("%s's quota one over the charge: %d, want %d", model, got, least+1)
			}
		}
	})
}

func TestTheBootRefusesTheCommandBarsQuotaWhereThePacerRefusesTheCall(t *testing.T) {
	least := modelpace.Charge(going.LeastCallChars(), 0)
	const deployment = "claude-haiku-4-5-20251001"
	for _, row := range []struct {
		quota   int
		refused bool
	}{{least, true}, {least + 1, false}} {
		t.Run(strconv.Itoa(row.quota), func(t *testing.T) {
			env := func(quota int) map[string]string {
				return anthropicGroup(commandBarModel, map[string]string{"DISPATCH_MODEL_DEPLOYMENT_QUOTAS": deployment + "=" + strconv.Itoa(quota)})
			}
			if _, err := resolveBootConfig(bootEnvironment(env(row.quota))); (err != nil) != row.refused {
				t.Errorf("the boot: %v, want refused %t", err, row.refused)
			}
			boot := resolveWith(t, env(least+1))
			boot.Writing.DeploymentQuotas[deployment] = row.quota
			pace, err := boot.Writing.CommandBarModel.pace(modelpace.New(modelpace.Config{Quotas: boot.Writing.DeploymentQuotas}))
			if err != nil {
				t.Fatal(err)
			}
			var want error
			if row.refused {
				want = modelpace.ErrPastDeadline
			}
			if _, err := pace.Reserve(t.Context(), going.LeastCallChars()+modelpace.CharsPerToken, 0); !errors.Is(err, want) {
				t.Errorf("the pacer, charged the least card's call: %v, want %v", err, want)
			}
		})
	}
}

func TestAnAnthropicGroupCallsPlainHTTPOnlyInsideTheCluster(t *testing.T) {
	for _, endpoint := range []string{
		gatewayEndpoint, "http://model-gateway.model-gateway.svc:4000", "http://localhost:4000", "http://127.0.0.1:4000",
		"http://[::1]:4000", "https://model-gateway.example:4000",
	} {
		resolveWith(t, anthropicGroup(rewriteDefineModel, map[string]string{rewriteDefineModel + "ENDPOINT": endpoint}))
		resolveWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT": endpoint}))
	}
	for _, endpoint := range []string{"http://model-gateway.example:4000", "http://10.0.0.7:4000", "http://model-gateway:4000", "http://svc.example"} {
		refusedWith(t, anthropicGroup(rewriteDefineModel, map[string]string{rewriteDefineModel + "ENDPOINT": endpoint}),
			rewriteDefineModel+"ENDPOINT="+strconv.Quote(endpoint)+" is http to a host outside the cluster, which would carry Rewrite and Define's model group's key in clear text")
		refusedWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT": endpoint}),
			"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT="+strconv.Quote(endpoint)+" is http to a host outside the cluster")
	}
}

func TestAnEndpointEveryKindRefusesIsRefusedWhateverTheKind(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	outside := anthropicGroup(rewriteDefineModel, map[string]string{rewriteDefineModel + "ENDPOINT": "http://outside.example"})
	refusedWithProblems(t, withOverrides(outside, map[string]string{rewriteDefineModel + "KIND": "openai"}), map[string]string{
		rewriteDefineModel + "ENDPOINT": "invalid",
		rewriteDefineModel + "KIND":     "invalid",
	})
	refusedWithProblems(t, groupWithout(outside, rewriteDefineModel+"KIND"), map[string]string{
		rewriteDefineModel + "ENDPOINT": "invalid",
		rewriteDefineModel + "KIND":     "required",
	})
	refusedWithProblems(t, anthropicGroup(rewriteDefineModel, map[string]string{rewriteDefineModel + "KIND": "openai"}), map[string]string{
		rewriteDefineModel + "KIND": "invalid",
	})
}

func TestTheCommandBarNeedsItsKeyFileWhateverItsKindSays(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	keyless := groupWithout(anthropicGroup(commandBarModel, nil), commandBarModel+"KEY_FILE")
	refusedWithProblems(t, groupWithout(keyless, commandBarModel+"KIND"), map[string]string{
		commandBarModel + "KIND":     "required",
		commandBarModel + "KEY_FILE": "required",
	})
	refusedWithProblems(t, withOverrides(keyless, map[string]string{commandBarModel + "KIND": "azure"}), map[string]string{
		commandBarModel + "KIND":     "invalid",
		commandBarModel + "KEY_FILE": "required",
	})
}

func TestModelCeilingsKeepReviewerRuleProvenance(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	least, _ := leastCharged(t)
	_, most, err := rewriteDefineModelSpec.ruleChargeBounds()
	if err != nil {
		t.Fatal(err)
	}
	commandBarCharge, err := commandBarModelSpec.leastCharge(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("maximum least charge across all reviewer rule subsets: %d; accepted ceiling: %d; command bar fixed charge: %d; accepted ceiling: %d",
		most, most+1, commandBarCharge, commandBarCharge+1)
	const rewriteCeiling = rewriteDefineModel + "TOKENS_PER_MINUTE"
	for _, tokens := range []string{"40000", "1000000", strconv.Itoa(most + 1)} {
		t.Run("rule-independent ceiling "+tokens, func(t *testing.T) {
			env := map[string]string{
				"DISPATCH_REVIEWER_RULES":   "not-a-rule",
				rewriteDefineModel + "KIND": "anthropic",
				rewriteCeiling:              tokens,
			}
			refusedWithProblems(t, env, map[string]string{
				"DISPATCH_REVIEWER_RULES":         "invalid",
				rewriteDefineModel + "ENDPOINT":   "required",
				rewriteDefineModel + "DEPLOYMENT": "required",
				rewriteDefineModel + "KEY_FILE":   "required",
			})
			_, _, problems := collectConfigJudged(bootEnvironment(env), nil)
			if got := problems.judgments.valueStates[rewriteCeiling]; got != judgmentAccepted {
				t.Errorf("ordinary ceiling state = %v; want accepted beside refused rules", got)
			}
		})
	}
	refusedWithProblems(t, map[string]string{
		"DISPATCH_REVIEWER_RULES": "not-a-rule",
		rewriteCeiling:            strconv.Itoa(least),
	}, map[string]string{"DISPATCH_REVIEWER_RULES": "invalid"})
	for _, row := range []struct {
		kind, ceiling string
	}{
		{modelKindAzure, "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE"},
		{modelKindAnthropic, "DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE"},
	} {
		t.Run(row.ceiling, func(t *testing.T) {
			base := map[string]string{
				"DISPATCH_TEST_HOOKS":     "1",
				testModelsSetting:         "probe=" + row.kind,
				"DISPATCH_TEST_MODEL_URL": "http://127.0.0.1:9040",
				row.ceiling:               strconv.Itoa(least),
			}
			refused := withOverrides(base, map[string]string{"DISPATCH_REVIEWER_RULES": "not-a-rule"})
			refusedWithProblems(t, refused, map[string]string{"DISPATCH_REVIEWER_RULES": "invalid"})
			_, _, problems := collectConfigJudged(bootEnvironment(refused), nil)
			if got := problems.judgments.state(row.ceiling); got != judgmentOpen {
				t.Fatalf("%s state = %v; want open beside refused DISPATCH_REVIEWER_RULES", row.ceiling, got)
			}
			_, _, accepted := collectConfigJudged(bootEnvironment(withOverrides(base, map[string]string{"DISPATCH_REVIEWER_RULES": "phrases"})), nil)
			if got := accepted.judgments.state(row.ceiling); got != judgmentAccepted {
				t.Fatalf("%s state under phrases = %v; want accepted", row.ceiling, got)
			}
			refusedWithProblems(t, base, map[string]string{row.ceiling: "invalid"})
			high := withOverrides(refused, map[string]string{row.ceiling: strconv.Itoa(most + 1)})
			refusedWithProblems(t, high, map[string]string{"DISPATCH_REVIEWER_RULES": "invalid"})
			_, _, highProblems := collectConfigJudged(bootEnvironment(high), nil)
			if got := highProblems.judgments.valueStates[row.ceiling]; got != judgmentAccepted {
				t.Errorf("%s ordinary state above maximum charge = %v; want accepted", row.ceiling, got)
			}
		})
	}
	refusedWithProblems(t, map[string]string{
		"DISPATCH_REVIEWER_RULES": "not-a-rule",
		rewriteCeiling:            "1",
	}, map[string]string{"DISPATCH_REVIEWER_RULES": "invalid", rewriteCeiling: "invalid"})
	refusedWithProblems(t, map[string]string{rewriteCeiling: strconv.Itoa(least)}, map[string]string{rewriteCeiling: "invalid"})
	refusedWithProblems(t, map[string]string{
		"DISPATCH_REVIEWER_RULES": "phrases",
		rewriteCeiling:            strconv.Itoa(least),
	}, map[string]string{
		rewriteDefineModel + "KIND":       "required",
		rewriteDefineModel + "ENDPOINT":   "required",
		rewriteDefineModel + "DEPLOYMENT": "required",
	})
	for _, row := range []struct {
		quota string
		want  judgmentState
	}{
		{"1", judgmentRefused},
		{strconv.Itoa(least), judgmentOpen},
		{"40000", judgmentAccepted},
		{"1000000", judgmentAccepted},
		{strconv.Itoa(most + 1), judgmentAccepted},
	} {
		t.Run("deployment quota "+row.quota, func(t *testing.T) {
			_, _, problems := collectConfigJudged(bootEnvironment(map[string]string{
				"DISPATCH_REVIEWER_RULES":         "not-a-rule",
				rewriteDefineModel + "DEPLOYMENT": "probe",
				deploymentQuotasSetting:           "probe=" + row.quota,
			}), nil)
			if got := problems.judgments.valueStates[deploymentQuotasSetting]; got != row.want {
				t.Errorf("ordinary deployment quota state = %v; want %v", got, row.want)
			}
		})
	}
}

func TestTestModelReadersParseTheWholeList(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, list := range []string{
		"a=azure,b=anthropic,broken",
		"broken,a=azure,b=anthropic",
		"a=anthropic,b=azure,broken",
		"a=azure,b=anthropic,a=azure",
	} {
		t.Run(list, func(t *testing.T) {
			refusedWithProblems(t, map[string]string{
				"DISPATCH_TEST_HOOKS": "1",
				testModelsSetting:     list,
			}, map[string]string{testModelsSetting: "invalid"})
		})
	}
	refusedWithProblems(t, map[string]string{
		"DISPATCH_TEST_HOOKS": "1",
		testModelsSetting:     "a=azure,b=anthropic",
	}, map[string]string{
		"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":              "required",
		"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE":     "required",
		"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT":          "required",
		"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE":          "required",
		"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": "required",
		"DISPATCH_AZURE_TENANT_ID":                         "required",
		"DISPATCH_AZURE_CLIENT_ID":                         "required",
		"DISPATCH_AZURE_FEDERATED_TOKEN_FILE":              "required",
	})
	resolveWith(t, testModelsEnv(nil))
	for _, hooks := range []string{"", "1"} {
		t.Run("hooks="+hooks, func(t *testing.T) {
			env := map[string]string{
				"DISPATCH_TEST_HOOKS": hooks,
				testModelsSetting:     "a=azure",
			}
			want := map[string]string{
				"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":          "required",
				"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "required",
				"DISPATCH_AZURE_TENANT_ID":                     "required",
				"DISPATCH_AZURE_CLIENT_ID":                     "required",
				"DISPATCH_AZURE_FEDERATED_TOKEN_FILE":          "required",
			}
			if hooks == "" {
				want = map[string]string{testModelsSetting: "invalid"}
			}
			refusedWithProblems(t, env, want)
			env["DISPATCH_AZURE_TENANT_ID"] = "tenant-id"
			delete(want, "DISPATCH_AZURE_TENANT_ID")
			if hooks == "" {
				want["DISPATCH_AZURE_TENANT_ID"] = "conflict"
			}
			refusedWithProblems(t, env, want)
		})
	}
}

func TestAnAzureEmbedderReadsSignInBesideARefusedModelKind(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, row := range []struct {
		name string
		env  map[string]string
		want judgmentState
	}{
		{"keyless azure embedder", azureEmbedEnvironment(azureKeyless), judgmentAccepted},
		{"non-azure embedder", withOverrides(azureFederated, map[string]string{"DISPATCH_EMBEDDER": "bedrock"}), judgmentOpen},
		{"azure embedder with a key", azureEmbedEnvironment(azureFederated), judgmentOpen},
		{"refused embedder", withOverrides(azureFederated, map[string]string{"DISPATCH_EMBEDDER": "not-a-place"}), judgmentOpen},
		{"refused dev selector behind dev sign-in", withOverrides(azureFederated, map[string]string{"DISPATCH_EMBEDDER": "azure", "DISPATCH_DEV_SIGNIN": "1", "DISPATCH_DEV_EMBEDDER": "yes"}), judgmentOpen},
		{"refused dev selector without dev sign-in", withOverrides(azureFederated, map[string]string{"DISPATCH_EMBEDDER": "azure", "DISPATCH_DEV_EMBEDDER": "yes"}), judgmentAccepted},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := withOverrides(row.env, map[string]string{rewriteDefineModel + "KIND": "azur"})
			_, _, problems := collectConfigJudged(bootEnvironment(env), nil)
			for name := range azureFederated {
				if got := problems.judgments.valueStates[name]; got != row.want {
					t.Errorf("%s ordinary state = %v; want %v", name, got, row.want)
				}
			}
		})
	}
	for _, reader := range []struct {
		name string
		env  map[string]string
		want judgmentState
	}{
		{"no model reader", nil, judgmentRefused},
		{"azure rewrite model", azureGroup(rewriteDefineModel, noAzureSignIn), judgmentAccepted},
		{"listed azure model", testModelsEnv(noAzureSignIn), judgmentAccepted},
		{"azure rewrite model beside a refused embedder", azureGroup(rewriteDefineModel, withOverrides(noAzureSignIn, map[string]string{"DISPATCH_EMBEDDER": "not-a-place"})), judgmentAccepted},
		{"listed azure model beside a refused embedder", testModelsEnv(withOverrides(noAzureSignIn, map[string]string{"DISPATCH_EMBEDDER": "not-a-place"})), judgmentAccepted},
		{"malformed model kind", map[string]string{rewriteDefineModel + "KIND": "azur"}, judgmentOpen},
		{"malformed model list", map[string]string{"DISPATCH_TEST_HOOKS": "1", testModelsSetting: "a=azure,broken"}, judgmentOpen},
	} {
		t.Run("conflicted embed key/"+reader.name, func(t *testing.T) {
			for partial, value := range azureFederated {
				t.Run(partial+" alone", func(t *testing.T) {
					env := withOverrides(reader.env, withOverrides(noAzureSignIn, map[string]string{partial: value}))
					_, _, problems := collectConfigJudged(bootEnvironment(azureEmbedEnvironment(env)), nil)
					if reader.want == judgmentAccepted {
						if got := problems.judgments.valueStates["DISPATCH_AZURE_EMBED_KEY"]; got != judgmentRefused {
							t.Errorf("embed key ordinary state = %v; want refused beside the model's sign-in", got)
						}
					}
					if got := problems.judgments.valueStates[partial]; got != reader.want {
						t.Errorf("%s ordinary state = %v; want %v", partial, got, reader.want)
					}
				})
				t.Run("missing "+partial, func(t *testing.T) {
					env := withOverrides(withOverrides(reader.env, azureFederated), map[string]string{partial: ""})
					_, _, problems := collectConfigJudged(bootEnvironment(azureEmbedEnvironment(env)), nil)
					if reader.want == judgmentAccepted {
						if got := problems.judgments.valueStates["DISPATCH_AZURE_EMBED_KEY"]; got != judgmentRefused {
							t.Errorf("embed key ordinary state = %v; want refused beside the model's sign-in", got)
						}
					}
					for name := range azureFederated {
						want := reader.want
						if name == partial {
							want = judgmentAccepted
						}
						if got := problems.judgments.valueStates[name]; got != want {
							t.Errorf("%s ordinary state = %v; want %v", name, got, want)
						}
					}
				})
			}
		})
	}
}
