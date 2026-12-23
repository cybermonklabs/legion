package main

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// retiredAnswererSettings are the answerer's settings, each with a value a deployment that still
// sets it holds.
var retiredAnswererSettings = map[string]string{
	"DISPATCH_ANSWERER":                     "azure",
	"DISPATCH_AZURE_CHAT_API_VERSION":       "2024-05-01-preview",
	"DISPATCH_AZURE_CHAT_DEPLOYMENT":        "grok-4.7",
	"DISPATCH_AZURE_CHAT_ENDPOINT":          "https://models.example/models",
	"DISPATCH_AZURE_CHAT_SCOPE":             "https://cognitiveservices.azure.com/.default",
	"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": "1000000",
	"DISPATCH_CHAT_ENDPOINT":                "https://chat.example/v1",
	"DISPATCH_CHAT_MODEL":                   "claude-opus-5-5",
	"DISPATCH_CHAT_TOKEN_FILE":              "/var/run/chat/token",
}

var _ = declareSettingReaderCases(func() map[string]func(t *testing.T) {
	cases := map[string]func(t *testing.T){}
	for name, value := range retiredAnswererSettings {
		cases[name] = retiredAnswererSetting(name, value)
	}
	return cases
}())

// retiredAnswererSetting is one of the answerer's settings as the boot reads it: unset, nothing is
// logged; set to value, one warning names it and the command bar's model group that replaces it,
// and the boot goes on with no command bar model configured.
func retiredAnswererSetting(name, value string) func(t *testing.T) {
	return func(t *testing.T) {
		log := &logtest.Recorder{}
		logtest.SetDefault(t, log)
		resolveWith(t, nil)
		for _, record := range log.Records() {
			if strings.Contains(record.Message, name) {
				t.Fatalf("an unset retired setting logged %v", record)
			}
		}
		before := len(log.Records())
		boot := resolveWith(t, map[string]string{name: value})
		var got []slog.Record
		for _, record := range log.Records()[before:] {
			if strings.Contains(record.Message, name) {
				got = append(got, record)
			}
		}
		want := name + " is no longer read by Dispatch: the command bar's card calls its own model group: the DISPATCH_COMMAND_BAR_MODEL_* settings"
		if len(got) != 1 || got[0].Level != slog.LevelWarn || got[0].Message != want {
			t.Errorf("boot logged %v, want one warning: %s", got, want)
		}
		if boot.Writing.CommandBarModel != (modelGroup{}) {
			t.Errorf("%s configured the command bar's group %+v, want none", name, boot.Writing.CommandBarModel)
		}
	}
}

// A deployment that still sets the answerer's settings passes config check: each is retired, so
// none is named, and no value is printed.
func TestConfigCheckTakesTheAnswerersRetiredSettings(t *testing.T) {
	t.Parallel()
	out, errOut := requireConfigCheck(t, retiredAnswererSettings, 0, "OK")
	for name, value := range retiredAnswererSettings {
		if strings.Contains(out+errOut, name) {
			t.Errorf("config check named %s", name)
		}
		if strings.Contains(out+errOut, value) {
			t.Errorf("config check printed %s's value", name)
		}
	}
}
