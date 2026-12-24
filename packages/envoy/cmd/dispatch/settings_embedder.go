package main

var _ = declareSettingGroup(settingGroup{
	Order: 100,
	Settings: []setting{
		{Name: "DISPATCH_EMBEDDER", Default: "`bedrock`", Required: "no",
			Description: "Where meaning search reaches Cohere Embed v4: `bedrock` (AWS Bedrock, on the AWS SDK's own region and credentials; with no region, search is keyword-only) or `azure` (Azure AI Foundry, configured by the `DISPATCH_AZURE_EMBED_*` settings, each of which `bedrock` refuses, and by the shared Azure sign-in, which an `azure` model group reads too)." +
				" Different processes can use different embedder settings during a release. Only processes configured " +
				"for the active embedder identity run the embedding queue. If the model service or Entra does not " +
				"answer, Dispatch still starts. Search returns keyword results and marks the fallback. The embedding " +
				"queue retries. The server embeds everything it holds by itself, beginning at its start, and " +
				"`GET /api/v2/search-coverage` shows how far it has got."},
		{Name: "DISPATCH_AZURE_EMBED_ENDPOINT", Required: "when `DISPATCH_EMBEDDER` is `azure` and neither it nor `DISPATCH_DEV_EMBEDDER` is refused or open",
			Description: "The base URL the embeddings route is appended to, such as `https://<resource>.services.ai.azure.com/models`: an absolute https URL with a host and no query or fragment. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
		{Name: "DISPATCH_AZURE_EMBED_DEPLOYMENT", Default: "`embed-v-4-0`", Required: "no",
			Description: "Name of the Cohere Embed v4 deployment the endpoint serves, sent as each request's model." +
				" Use a new deployment name when changing the Azure model. Stored vectors identify the deployment, " +
				"not the model it serves."},
		{Name: "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", Required: "when `DISPATCH_EMBEDDER` is `azure` and neither it nor `DISPATCH_DEV_EMBEDDER` is refused or open",
			Description: "The deployment's tokens-per-minute quota, a positive integer; background embedding takes two thirds of it, leaving the rest to search queries."},
		{Name: "DISPATCH_AZURE_EMBED_KEY", File: true, Required: "when `DISPATCH_EMBEDDER` is `azure` and neither it nor `DISPATCH_DEV_EMBEDDER` is refused or open: one of the API key (`DISPATCH_AZURE_EMBED_KEY` or its `_FILE` form) or the whole shared keyless sign-in",
			Description: "The deployment's API key, the key form of credential; refused alongside the keyless sign-in (`DISPATCH_AZURE_TENANT_ID`, `DISPATCH_AZURE_CLIENT_ID`, `DISPATCH_AZURE_FEDERATED_TOKEN_FILE`)."},
		{Name: "DISPATCH_AZURE_TENANT_ID", Required: "when another keyless sign-in member is set and not refused or open other than through a refused setting of the same group; also, with `DISPATCH_TEST_MODEL_URL` judged unset, when accepted `DISPATCH_REWRITE_DEFINE_MODEL_KIND` is `azure` in a needed group or accepted `DISPATCH_TEST_MODELS` names an `azure` model; for an accepted Azure embedder, one of the whole keyless trio or `DISPATCH_AZURE_EMBED_KEY` (including its `_FILE` form)",
			Description: "Microsoft Entra tenant of the identity Dispatch signs in to Azure as, the keyless form of credential. Its readers share the three settings: the embedder when it is `azure`, Rewrite and Define's needed model group when its accepted kind is `azure`, and a test process whose accepted `DISPATCH_TEST_MODELS` names an `azure` model. The model readers need the sign-in only when `DISPATCH_TEST_MODEL_URL` has been judged unset. An Azure embedder takes one of its API key or the whole keyless sign-in; with none set, the missing credential is reported once. A set sign-in member that is neither refused nor open requires its missing companions, and so does one that is open or refused only because of a refused member of the sign-in. With no reader of the sign-in, its set members are refused."},
		{Name: "DISPATCH_AZURE_CLIENT_ID", Required: "when another keyless sign-in member is set and not refused or open other than through a refused setting of the same group; also, with `DISPATCH_TEST_MODEL_URL` judged unset, when accepted `DISPATCH_REWRITE_DEFINE_MODEL_KIND` is `azure` in a needed group or accepted `DISPATCH_TEST_MODELS` names an `azure` model; for an accepted Azure embedder, one of the whole keyless trio or `DISPATCH_AZURE_EMBED_KEY` (including its `_FILE` form)",
			Description: "Client ID of that identity, whose federated credential trusts the token `DISPATCH_AZURE_FEDERATED_TOKEN_FILE` holds."},
		{Name: "DISPATCH_AZURE_FEDERATED_TOKEN_FILE", Required: "when another keyless sign-in member is set and not refused or open other than through a refused setting of the same group; also, with `DISPATCH_TEST_MODEL_URL` judged unset, when accepted `DISPATCH_REWRITE_DEFINE_MODEL_KIND` is `azure` in a needed group or accepted `DISPATCH_TEST_MODELS` names an `azure` model; for an accepted Azure embedder, one of the whole keyless trio or `DISPATCH_AZURE_EMBED_KEY` (including its `_FILE` form)",
			Description: "Path of the federated token (a Kubernetes projected service-account token) Dispatch exchanges with Entra for an Azure access token; re-read on every exchange, since the token rotates."},
	},
})
