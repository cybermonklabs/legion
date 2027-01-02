package main

import "github.com/cybermonklabs/legion/dispatch/internal/embed"

var _ = declareSettingGroup(settingGroup{
	Order: 116,
	Settings: []setting{
		{Name: "DISPATCH_ASK_COMPARE_MODEL_KIND", Required: "when another `DISPATCH_ASK_COMPARE_MODEL_*` setting is set; with none of them set no question is compared",
			Description: "The kind of the ask comparison's model group. Before `dispatch ask` creates a question, that model says which of the questions that a person already answered settle it, and the command refuses a likely repeat. `azure` is a chat deployment of an Azure AI Foundry resource, reached with the shared Azure sign-in; `anthropic` is an Anthropic Messages service such as the operator's model gateway, reached with the key `DISPATCH_ASK_COMPARE_MODEL_KEY_FILE` names. Any other value refuses startup. With none of the group's settings set, each question is created without a comparison, and its record gives the reason `off`. The group is set whole or not at all: a group set in part refuses startup, naming each setting it is missing."},
		{Name: "DISPATCH_ASK_COMPARE_MODEL_ENDPOINT", Required: "when another `DISPATCH_ASK_COMPARE_MODEL_*` setting is set",
			Description: "The base URL the kind's route is appended to, with no query or fragment: for `azure`, `/chat/completions`, to an absolute https URL with a host; for `anthropic`, `/v1/messages`, to an absolute https URL with a host, or an http one to a host inside the cluster (localhost, a loopback address, or a Service name ending `.svc` or `.cluster.local`), since each call carries the group's key; http to any other host refuses startup."},
		{Name: "DISPATCH_ASK_COMPARE_MODEL_DEPLOYMENT", Required: "when another `DISPATCH_ASK_COMPARE_MODEL_*` setting is set",
			Description: "The name of the `azure` chat deployment, or the id of the `anthropic` model, which each comparison names as its model. How often a refusal is right was measured for `claude-opus-5-5`; another model needs a new measurement first. A comparison sends no field for effort or thinking, so the model thinks as it does by default."},
		{Name: "DISPATCH_ASK_COMPARE_MODEL_API_VERSION", Required: "no",
			Description: "The `api-version` query value each `azure` request of a comparison carries; unset, a request sends none. Refused with `anthropic`."},
		{Name: "DISPATCH_ASK_COMPARE_MODEL_SCOPE", Default: "`" + embed.DefaultEntraScope + "`, the scope the embedder asks for", Required: "no",
			Description: "The token scope the federated sign-in of an `azure` group asks for. Refused with `anthropic`."},
		{Name: "DISPATCH_ASK_COMPARE_MODEL_KEY_FILE", Required: "when `DISPATCH_ASK_COMPARE_MODEL_KIND` is `anthropic`",
			Description: "Path of the file holding the key every `anthropic` call of a comparison presents, read on each call, so a rotation needs no restart. It names a file rather than being the `_FILE` form of a value. Refused with `azure`, which signs in with the shared Azure sign-in."},
		{Name: "DISPATCH_ASK_COMPARE_MODEL_TOKENS_PER_MINUTE", Required: "when another `DISPATCH_ASK_COMPARE_MODEL_*` setting is set", Integer: positiveInteger,
			Description: "The comparisons' ceiling on their share of their deployment's quota, a positive integer of tokens a minute. Each call reserves its whole reply bound, " + askCompareReplyBound + " tokens, and its prompt's estimated tokens, at four characters a token, before it is sent, and gives back what it did not use, by the provider's own count, when it ends. A ceiling not more than the least a comparison is charged, " + askCompareLeastCharge + " tokens, could serve no call and refuses startup, as does a quota `DISPATCH_MODEL_DEPLOYMENT_QUOTAS` names for the group's deployment. Set well more: a comparison with 20 earlier questions reserves about 18,000 tokens, and one that the quota cannot serve within its time is not made, for the reason `time`."},
	},
})
