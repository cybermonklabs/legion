//go:build testhooks

package main

import (
	"maps"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
)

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

// If this test fails because it is brittle, delete it.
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
	refusedWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_HOOKS": ""}), "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_MODELS")

	standIn := resolveWith(t, map[string]string{
		"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MODEL_URL": "http://127.0.0.1:9040",
		"DISPATCH_TEST_MODELS": "grok-4.7=azure", "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": "40000",
	}).Writing.TestModels
	if got, want := standIn["grok-4.7"], (modelGroup{Kind: "azure", Endpoint: "http://127.0.0.1:9040", Deployment: "grok-4.7", TokensPerMinute: 40000, StandIn: true}); got != want {
		t.Errorf("a test model beside the stand-in = %+v, want %+v", got, want)
	}
	refusedWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODEL_URL": "http://127.0.0.1:9040"}),
		"set beside DISPATCH_TEST_MODEL_URL")

	refusedWith(t, testModelsEnv(withOverrides(noAzureSignIn, map[string]string{"DISPATCH_TEST_MODELS": "claude-haiku-5-5=anthropic"})),
		"DISPATCH_TEST_MODELS_AZURE_ENDPOINT, DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE set, but DISPATCH_TEST_MODELS names no azure model")
	refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MODELS": "grok-4.7=azure"},
		"DISPATCH_TEST_MODELS names an azure model, but no DISPATCH_TEST_MODELS_AZURE_* setting is set")
}
