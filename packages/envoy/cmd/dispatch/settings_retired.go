package main

import "log/slog"

var retiredSettings = []struct{ Name, Replacement string }{
	{"ENVOY_STREAM_MAX_BYTES", "the stream's byte limit is the listener's setting"},
	{"DISPATCH_MERGE_BOT_CI", "the merge bot starts CI by pushing its staging branch, and no setting chooses another way"},
	{"DISPATCH_ANSWERER", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_AZURE_CHAT_API_VERSION", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_AZURE_CHAT_DEPLOYMENT", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_AZURE_CHAT_ENDPOINT", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_AZURE_CHAT_SCOPE", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_CHAT_ENDPOINT", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_CHAT_MODEL", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_CHAT_TOKEN_FILE", commandBarModelReplacesTheAnswerer},
	{"DISPATCH_REVIEWER_APP_ID", "the verdict App is DISPATCH_VERDICT_APP_ID alone"},
}

const commandBarModelReplacesTheAnswerer = "the command bar's card calls its own model group: the DISPATCH_COMMAND_BAR_MODEL_* settings"

func warnRetiredSettings(env settingValues) {
	for _, retired := range retiredSettings {
		if _, set := env.lookup(retired.Name); set {
			slog.Warn(retired.Name + " is no longer read by Dispatch: " + retired.Replacement)
		}
	}
}
