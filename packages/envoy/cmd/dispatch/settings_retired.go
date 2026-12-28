package main

import (
	"fmt"
	"log/slog"
)

func (s removedSetting) isSet(env settingValues) bool { return env.get(s.Name) != "" }

type removedSetting struct{ Name, Replacement string }

var removedSettings = []removedSetting{
	{"DISPATCH_ALLOWED_LOGINS", "people sign in; DISPATCH_SIGNIN_GROUP or DISPATCH_SIGNIN_DOMAIN names who may"},
	{"DISPATCH_APP_CLIENT_SECRET", "nobody signs in through the GitHub App; its JWT needs only DISPATCH_APP_CLIENT_ID and DISPATCH_APP_PEM_B64"},
	{"COHERE_API_KEY", "meaning search (LEGION-549) calls Cohere Embed v4 through AWS Bedrock (the AWS SDK's default credential chain) or Azure AI Foundry (the DISPATCH_AZURE_EMBED_* settings and the shared Azure sign-in), chosen by DISPATCH_EMBEDDER, never with a Cohere API key"},
	{"DISPATCH_AGENT_SECRETS_TOKEN", noSharedBrokerBearer},
	{"DISPATCH_AGENT_SECRETS_TOKEN_FILE", noSharedBrokerBearer},
	{"DISPATCH_ASSET_STORE_BUCKET", "every server process now keeps its build's dashboard assets in Dispatch's database"},
	{"DISPATCH_REPO_PROJECTS", "a project's default repository: `PUT /api/v1/projects/{key}/default-repository`, or Settings → Projects"},
	{"DISPATCH_DEFAULT_PROJECT", "an import names its project in the create's `project`"},
	{"DISPATCH_TEST_TASK_PROGRESS_MAINTENANCE", "the task progress reconciliation runs when its owed table's notification wakes it, so there is no tick to shorten; a test waits on its worker's owed round instead"},
	{"DISPATCH_PARENT_STATUS_RULE", "the parent-status rule holds in the projects that DISPATCH_PARENT_STATUS_RULE_PROJECTS lists, separated by commas"},
}

const noSharedBrokerBearer = "the secrets broker takes Dispatch's own projected Kubernetes service-account token, not a shared bearer: name the file holding it in DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE and list that account in the broker's BROKER_API_ACCOUNTS"

func refuseRemovedSettings(env settingValues) error {
	for _, removed := range removedSettings {
		if removed.isSet(env) {
			return fmt.Errorf("%s is no longer read and must be unset: %s", removed.Name, removed.Replacement)
		}
	}
	return nil
}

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
