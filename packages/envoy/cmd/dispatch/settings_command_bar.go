package main

var _ = declareSettingGroup(settingGroup{
	Order: 110,
	Settings: []setting{
		{Name: "DISPATCH_COMMAND_BAR_MODEL_KIND", Required: "when another `DISPATCH_COMMAND_BAR_MODEL_*` setting is set; with none of them set no model is configured",
			Description: "The kind of the command bar's model group, which the card's short answers call: `anthropic`, an Anthropic Messages service such as the operator's model gateway, reached with the key `DISPATCH_COMMAND_BAR_MODEL_KEY_FILE` names. Any other value refuses startup: the card's calls carry cache marks only on the Anthropic protocol. The card asks the model for no reasoning. With none of the group's settings set, no model is configured: the server starts and says so, the capability route answers that no model is configured, and each question's stream carries `NO_MODEL_CONFIGURED`."},
		{Name: "DISPATCH_COMMAND_BAR_MODEL_ENDPOINT", Required: "when another `DISPATCH_COMMAND_BAR_MODEL_*` setting is set and `DISPATCH_TEST_MODEL_URL` is unset",
			Description: "The base URL `/v1/messages` is appended to, with no query or fragment: an absolute https URL with a host, or an http one to a host inside the cluster (localhost, a loopback address, or a Service name ending `.svc` or `.cluster.local`), since the model gateway serves plain HTTP inside the cluster and each call carries the group's key; http to any other host refuses startup. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone. Refused beside `DISPATCH_TEST_MODEL_URL`, whose stand-in the card then calls."},
		{Name: "DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT", Required: "when another `DISPATCH_COMMAND_BAR_MODEL_*` setting is set",
			Description: "The id of the model each of the card's requests names; the capability route names it too."},
		{Name: "DISPATCH_COMMAND_BAR_MODEL_KEY_FILE", Required: "when another `DISPATCH_COMMAND_BAR_MODEL_*` setting is set and `DISPATCH_TEST_MODEL_URL` is unset",
			Description: "Path of the file holding the key every call of the card presents, read on each call, so a rotation needs no restart. It names a file rather than being the `_FILE` form of a value. Refused beside `DISPATCH_TEST_MODEL_URL`."},
		{Name: "DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE", Required: "when another `DISPATCH_COMMAND_BAR_MODEL_*` setting is set",
			Description: "The card's ceiling on its share of its deployment's quota, a positive integer of tokens a minute. Each call reserves its request's estimated tokens before it is sent, at four characters a token and with no reply bound, and gives back what it did not use, by the provider's own count, when it ends. Every call sends the card's rules and its seed's frame, so a ceiling not more than that least, " + commandBarLeastCharge + " tokens, could serve no answer and refuses startup, as does a quota `DISPATCH_MODEL_DEPLOYMENT_QUOTAS` names for the group's deployment."},
		{Name: webSearchKindSetting, Required: "when another `DISPATCH_WEB_SEARCH_*` setting is set; with none of them set the command bar has no web search",
			Description: "The search service a run searches the web through. `parallel` and `ceramic` are search services, each reached at `DISPATCH_WEB_SEARCH_ENDPOINT` with the key `DISPATCH_WEB_SEARCH_KEY_FILE` names; `model` is the command bar's own model group, whose endpoint runs the search itself as the Messages API's search tool and needs no key or endpoint of its own. `ceramic` matches the words it is given, so a run's question reaches it as its keywords alone. A kind this build does not hold refuses startup, naming the kinds it holds. With none of these settings set the server starts with no web search, says so, and tells a run that asks for one that it has none."},
		{Name: webSearchEndpointSetting, Default: "the search service's own address", Required: "no",
			Description: "The base URL of the search service, an absolute http or https URL with a host and no user, query or fragment. The `parallel` kind appends `/v1/search` to it and the `ceramic` kind `/search`. The `model` kind searches at `DISPATCH_COMMAND_BAR_MODEL_ENDPOINT` and reads this setting not at all."},
		{Name: webSearchKeyFileSetting, Required: "for a kind that calls a search service of its own (`parallel`, `ceramic`)",
			Description: "Path of the file holding the key every search presents, read on each search, so a rotation needs no restart. It names a file rather than being the `_FILE` form of a value. The `model` kind presents the command bar's model group's key instead and needs none."},
	},
})
