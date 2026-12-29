package main

import (
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelpace"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	commandBarModel + "KIND": func(t *testing.T) {
		if got := resolveWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "KIND": " anthropic "})).Writing.CommandBarModel.Kind; got != "anthropic" {
			t.Errorf("Kind = %q, want anthropic", got)
		}
		if got := resolveWith(t, nil).Writing.CommandBarModel; got != (modelGroup{}) {
			t.Errorf("unset: %+v, want no model", got)
		}
		refusedWith(t, azureGroup(commandBarModel, nil), commandBarModel+`KIND="azure" (expected anthropic)`)
	},
	commandBarModel + "ENDPOINT": func(t *testing.T) {
		if got := resolveWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "ENDPOINT": " https://gateway.example "})).Writing.CommandBarModel.Endpoint; got != "https://gateway.example" {
			t.Errorf("Endpoint = %q, want the trimmed URL", got)
		}
		refusedWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "ENDPOINT": ""}), commandBarModel+"ENDPOINT missing")
		refusedWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "ENDPOINT": "https://gateway.example/v1?key=x"}), commandBarModel+"ENDPOINT cannot be read")
	},
	commandBarModel + "DEPLOYMENT": func(t *testing.T) {
		if got := resolveWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "DEPLOYMENT": " claude-opus-5-5 "})).Writing.CommandBarModel.Deployment; got != "claude-opus-5-5" {
			t.Errorf("Deployment = %q, want the trimmed id", got)
		}
		refusedWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "DEPLOYMENT": ""}), commandBarModel+"DEPLOYMENT missing")
	},
	commandBarModel + "KEY_FILE": func(t *testing.T) {
		if got := resolveWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "KEY_FILE": " /var/run/gateway/key "})).Writing.CommandBarModel.KeyFile; got != "/var/run/gateway/key" {
			t.Errorf("KeyFile = %q, want the trimmed path", got)
		}
		refusedWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "KEY_FILE": ""}), commandBarModel+"KEY_FILE missing")
	},
	commandBarModel + "TOKENS_PER_MINUTE": func(t *testing.T) {
		over := strconv.Itoa(modelpace.Charge(going.LeastCallChars(), 0) + 1)
		if got := resolveWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "TOKENS_PER_MINUTE": " " + over + " "})).Writing.CommandBarModel.TokensPerMinute; strconv.Itoa(got) != over {
			t.Errorf("TokensPerMinute = %d, want %s", got, over)
		}
		refusedWith(t, anthropicGroup(commandBarModel, map[string]string{commandBarModel + "TOKENS_PER_MINUTE": "many"}), commandBarModel+"TOKENS_PER_MINUTE")
	},
})
