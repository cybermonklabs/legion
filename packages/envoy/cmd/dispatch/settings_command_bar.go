package main

var _ = declareSettingGroup(settingGroup{
	Order: 110,
	Settings: []setting{
		{Name: "DISPATCH_COMMAND_BAR_MODEL_KIND", Required: "when another `DISPATCH_COMMAND_BAR_MODEL_*` setting is set and not refused or open other than through a refused setting of the same group; with none set no model is configured",
			Description: "The kind of the command bar's model group, which the card's short answers call: `anthropic`, an Anthropic Messages service such as the operator's model gateway, reached with the key `DISPATCH_COMMAND_BAR_MODEL_KEY_FILE` names. Any other value refuses startup: the card's calls carry cache marks only on the Anthropic protocol. The card asks the model for no reasoning. With none of the group's settings set, no model is configured: the server starts and says so, the capability route answers that no model is configured, and each question's stream carries `NO_MODEL_CONFIGURED`."},
		{Name: "DISPATCH_COMMAND_BAR_MODEL_ENDPOINT", Required: "when another `DISPATCH_COMMAND_BAR_MODEL_*` setting is set and not refused or open other than through a refused setting of the same group, and `DISPATCH_TEST_MODEL_URL` has been judged unset",
			Description: "The base URL `/v1/messages` is appended to, with no query or fragment: an absolute https URL with a host, or an http one to a host inside the cluster (localhost, a loopback address, or a Service name ending `.svc` or `.cluster.local`), since the model gateway serves plain HTTP inside the cluster and each call carries the group's key; http to any other host refuses startup. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone. Refused beside `DISPATCH_TEST_MODEL_URL`, whose stand-in the card then calls."},
		{Name: "DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT", Required: "when another `DISPATCH_COMMAND_BAR_MODEL_*` setting is set and not refused or open other than through a refused setting of the same group",
			Description: "The id of the model each of the card's requests names; the capability route names it too."},
		{Name: "DISPATCH_COMMAND_BAR_MODEL_KEY_FILE", Required: "when another `DISPATCH_COMMAND_BAR_MODEL_*` setting is set and not refused or open other than through a refused setting of the same group, and `DISPATCH_TEST_MODEL_URL` has been judged unset",
			Description: "Path of the file holding the key every call of the card presents, read on each call, so a rotation needs no restart. It names a file rather than being the `_FILE` form of a value. Refused beside `DISPATCH_TEST_MODEL_URL`."},
		{Name: "DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE", Required: "when another `DISPATCH_COMMAND_BAR_MODEL_*` setting is set and not refused or open other than through a refused setting of the same group",
			Description: "The card's ceiling on its share of its deployment's quota, a positive integer of tokens a minute. Each call reserves its request's estimated tokens before it is sent, at four characters a token and with no reply bound, and gives back what it did not use, by the provider's own count, when it ends. Every call sends the card's rules and its seed's frame, so a ceiling not more than that least, " + commandBarLeastCharge + " tokens, could serve no answer and refuses startup, as does a quota `DISPATCH_MODEL_DEPLOYMENT_QUOTAS` names for the group's deployment."},
	},
})
