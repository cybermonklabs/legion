//go:build testhooks

package main

import (
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// The settings of Rewrite and Define that dispatchd-test alone takes: the stand-in model
// (DISPATCH_TEST_MODEL_URL) and the test models (DISPATCH_TEST_MODELS, DISPATCH_TEST_MODELS_<KIND>_*).
// The production build refuses each of them by name (TestTheProductionBuildRefusesEachTestSetting).

// standInGroup is a model group under prefix as a test process sets it beside the stand-in model:
// its kind, its deployment and its ceiling, under the test hooks.
func standInGroup(prefix, kind string, overrides map[string]string) map[string]string {
	return withOverrides(map[string]string{
		"DISPATCH_TEST_MODEL_URL":    "http://127.0.0.1:9040",
		prefix + "KIND":              kind,
		prefix + "DEPLOYMENT":        "stand-in-" + strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(prefix, "DISPATCH_"), "_MODEL_")),
		prefix + "TOKENS_PER_MINUTE": "1000000",
	}, overrides)
}

// DISPATCH_TEST_MODEL_URL sends a set group's calls to the stand-in, naming the group's
// deployment, with no credential: the group needs no endpoint, key file or sign-in, and refuses
// them. The stand-in alone sets no group.
func TestTheStandInModelURLServesModelGroupsWithoutCredentials(t *testing.T) {
	if got, want := resolveWith(t, standInGroup(rewriteDefineModel, "anthropic", nil)).Writing.RewriteDefineModel,
		(modelGroup{Kind: "anthropic", Endpoint: "http://127.0.0.1:9040", Deployment: "stand-in-rewrite_define", TokensPerMinute: 1000000, StandIn: true}); got != want {
		t.Errorf("an anthropic group beside the stand-in = %+v, want %+v", got, want)
	}
	if got, want := resolveWith(t, standInGroup(rewriteDefineModel, "azure", map[string]string{rewriteDefineModel + "API_VERSION": "2024-05-01-preview"})).Writing.RewriteDefineModel,
		(modelGroup{Kind: "azure", Endpoint: "http://127.0.0.1:9040", Deployment: "stand-in-rewrite_define", APIVersion: "2024-05-01-preview", TokensPerMinute: 1000000, StandIn: true}); got != want {
		t.Errorf("an azure group beside the stand-in = %+v, want %+v", got, want)
	}
	if got := resolveWith(t, map[string]string{"DISPATCH_TEST_MODEL_URL": "http://127.0.0.1:9040"}).Writing.RewriteDefineModel; got != (modelGroup{}) {
		t.Errorf("Rewrite and Define's group = %+v, want unset: the stand-in sets no group", got)
	}
	for _, field := range []string{"ENDPOINT", "KEY_FILE", "SCOPE"} {
		refusedWith(t, standInGroup(rewriteDefineModel, "azure", map[string]string{rewriteDefineModel + field: "x"}), rewriteDefineModel+field)
	}
}

// testModelsEnv is a test process's DISPATCH_TEST_MODELS with one model of each kind, each kind's
// settings, and the shared Azure sign-in the azure model reads.
func testModelsEnv(overrides map[string]string) map[string]string {
	return withOverrides(withOverrides(map[string]string{
		"DISPATCH_TEST_MODELS":                             " grok-4.7=azure , claude-haiku-5-5 = anthropic,",
		"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":              "https://models.example/models",
		"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE":     "60000",
		"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT":          gatewayEndpoint,
		"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE":          "/var/run/model-gateway-key/key",
		"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": "40000",
	}, azureFederated), overrides)
}

// An anthropic group asks for no thinking, and an azure group, a test model of either kind
// included, sends no reasoning effort at all, since a Foundry chat deployment refuses `none`.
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

// A test model's name may ask for a reasoning effort, `<id>:<effort>`: that model calls deployment
// <id> at that effort, of either kind, beside the same id named alone, which asks for its kind's
// own as before. An effort agentloop does not take refuses the boot, naming it, and so does a
// name with no id.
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

// Each listed test model is its kind's group, named as its own deployment; beside the stand-in
// model every one calls the stand-in with no credential. A kind's settings with no model of the
// kind listed are refused, and so is a listed kind with none of its settings.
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
	standIn := resolveWith(t, map[string]string{
		"DISPATCH_TEST_MODEL_URL": "http://127.0.0.1:9040",
		"DISPATCH_TEST_MODELS":    "grok-4.7=azure", "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "40000",
	}).Writing.TestModels
	if got, want := standIn["grok-4.7"], (modelGroup{Kind: "azure", Endpoint: "http://127.0.0.1:9040", Deployment: "grok-4.7", TokensPerMinute: 40000, StandIn: true}); got != want {
		t.Errorf("a test model beside the stand-in = %+v, want %+v", got, want)
	}
	refusedWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODEL_URL": "http://127.0.0.1:9040"}),
		"set beside DISPATCH_TEST_MODEL_URL")

	refusedWith(t, testModelsEnv(withOverrides(noAzureSignIn, map[string]string{"DISPATCH_TEST_MODELS": "claude-haiku-5-5=anthropic"})),
		"DISPATCH_TEST_MODELS_AZURE_ENDPOINT, DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE set, but DISPATCH_TEST_MODELS names no azure model")
	refusedWith(t, map[string]string{"DISPATCH_TEST_MODELS": "grok-4.7=azure"},
		"DISPATCH_TEST_MODELS names an azure model, but no DISPATCH_TEST_MODELS_AZURE_* setting is set")
}

// A group beside the stand-in model is paced as any other, so its ceiling is held to the least its
// calls are charged, as TestAMinutesQuotaNoCallFitsRefusesBoot holds Rewrite and Define's group.
// The test models serve Rewrite and Define's rewrites and definitions, so each kind's ceiling and
// each test model's quota are held to the charge of the shortest of those, and so is the
// answerer's quota where an azure test model names the answerer's deployment at its endpoint host.
func TestATestModelsMinutesQuotaNoCallFitsRefusesBoot(t *testing.T) {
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
	t.Run("a group beside the stand-in model", func(t *testing.T) {
		const prefix = rewriteDefineModel
		ceiling := prefix + "TOKENS_PER_MINUTE"
		charged := at + ", the least Rewrite and Define's rewrites and definitions are charged (a reply bound of " + strconv.Itoa(bound) + " tokens and the shortest system prompt of those calls)"
		refusedWith(t, standInGroup(prefix, "azure", map[string]string{ceiling: at}), ceiling+"="+at+" is not more than "+charged+why)
		starts(t, "a ceiling one over the charge beside the stand-in model", standInGroup(prefix, "azure", map[string]string{ceiling: over}))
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
		// An azure test model the answerer's deployment names, at the answerer's endpoint host.
		onAnswerer := func(quota string) map[string]string {
			return azureChatEnvironment(testModelsEnv(map[string]string{
				answererQuota: quota, "DISPATCH_TEST_MODELS": "chat-deployment=azure,claude-haiku-5-5=anthropic",
				"DISPATCH_TEST_MODELS_AZURE_ENDPOINT": "https://chat.example/models",
			}))
		}
		refusedWith(t, onAnswerer(at), answererQuota+"="+at+" is not more than "+at+", the least the azure test models' rewrites and definitions are charged (a reply bound of "+strconv.Itoa(bound)+
			" tokens and the shortest system prompt of those calls), which go to the answerer's deployment (DISPATCH_TEST_MODELS) and are paced at its quota, since "+quotas+" names none for it"+why)
		starts(t, "the answerer's quota one over the charge", onAnswerer(over))
	})
}

// An anthropic test model's call carries its key, so its endpoint is http only to a host inside
// the machine or the cluster, as TestAnAnthropicGroupCallsPlainHTTPOnlyInsideTheCluster holds
// Rewrite and Define's group: http to any other host refuses the boot, naming the setting, and
// https to it starts.
func TestAnAnthropicTestModelCallsPlainHTTPOnlyInsideTheCluster(t *testing.T) {
	for _, endpoint := range []string{
		gatewayEndpoint, "http://model-gateway.model-gateway.svc:4000", "http://localhost:4000", "http://127.0.0.1:4000",
		"http://[::1]:4000", "https://model-gateway.example:4000",
	} {
		resolveWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT": endpoint}))
	}
	for _, endpoint := range []string{"http://model-gateway.example:4000", "http://10.0.0.7:4000", "http://model-gateway:4000", "http://svc.example"} {
		refusedWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT": endpoint}),
			"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT="+strconv.Quote(endpoint)+" is http to a host outside the cluster")
	}
}
