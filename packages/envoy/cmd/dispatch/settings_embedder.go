package main

var _ = declareSettingGroup(settingGroup{
	Order: 100,
	Settings: []setting{
		{Name: "DISPATCH_EMBEDDER", Default: "`bedrock`", Required: "no",
			Description: "Where meaning search reaches Cohere Embed v4: `bedrock` (AWS Bedrock, on the AWS SDK's own region and credentials; with no region, search is keyword-only) or `azure` (Azure AI Foundry, configured by the `DISPATCH_AZURE_EMBED_*` settings, each of which `bedrock` refuses, and by the shared Azure sign-in, which `DISPATCH_ANSWERER=azure` reads too)." +
				" Different processes can use different embedder settings during a release. Only processes configured " +
				"for the active embedder identity run the embedding queue. If the model service or Entra does not " +
				"answer, Dispatch still starts. Search returns keyword results and marks the fallback. The embedding " +
				"queue retries."},
		{Name: "DISPATCH_AZURE_EMBED_ENDPOINT", Required: "when `DISPATCH_EMBEDDER` is `azure`",
			Description: "The base URL the embeddings route is appended to, such as `https://<resource>.services.ai.azure.com/models`: an absolute https URL with a host and no query or fragment. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
		{Name: "DISPATCH_AZURE_EMBED_DEPLOYMENT", Default: "`embed-v-4-0`", Required: "no",
			Description: "Name of the Cohere Embed v4 deployment the endpoint serves, sent as each request's model." +
				" Use a new deployment name when changing the Azure model. Stored vectors identify the deployment, " +
				"not the model it serves."},
		{Name: "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", Required: "when `DISPATCH_EMBEDDER` is `azure`",
			Description: "The deployment's tokens-per-minute quota, a positive integer; background embedding takes two thirds of it, leaving the rest to search queries."},
		{Name: "DISPATCH_AZURE_EMBED_KEY", File: true, Required: "when `DISPATCH_EMBEDDER` is `azure` and the keyless sign-in is unset",
			Description: "The deployment's API key, the key form of credential; refused alongside the keyless sign-in (`DISPATCH_AZURE_TENANT_ID`, `DISPATCH_AZURE_CLIENT_ID`, `DISPATCH_AZURE_FEDERATED_TOKEN_FILE`)."},
		{Name: "DISPATCH_AZURE_TENANT_ID", Required: "when `DISPATCH_EMBEDDER` or `DISPATCH_ANSWERER` is `azure`, except with `DISPATCH_AZURE_EMBED_KEY` set for the embedder alone, and when `DISPATCH_REWRITE_DEFINE_MODEL_KIND` or `DISPATCH_WORD_RECORDS_MODEL_KIND` is `azure` or `DISPATCH_TEST_MODELS` names an `azure` model, with `DISPATCH_TEST_MODEL_URL` unset",
			Description: "Microsoft Entra tenant of the identity Dispatch signs in to Azure as, the keyless form of credential: it, `DISPATCH_AZURE_CLIENT_ID` and `DISPATCH_AZURE_FEDERATED_TOKEN_FILE` are set together or not at all. Its readers share the three: the embedder and the answerer, each when it is `azure`, Rewrite and Define's and the records model groups when their kind is `azure`, and a test process's `azure` test models (`DISPATCH_TEST_MODELS`). A deployment that embeds on Bedrock and answers on Azure sets them for the answerer, and one with neither on Azure sets them for an `azure` model group; with no reader of them set, they are refused."},
		{Name: "DISPATCH_AZURE_CLIENT_ID", Required: "when `DISPATCH_EMBEDDER` or `DISPATCH_ANSWERER` is `azure`, except with `DISPATCH_AZURE_EMBED_KEY` set for the embedder alone, and when `DISPATCH_REWRITE_DEFINE_MODEL_KIND` or `DISPATCH_WORD_RECORDS_MODEL_KIND` is `azure` or `DISPATCH_TEST_MODELS` names an `azure` model, with `DISPATCH_TEST_MODEL_URL` unset",
			Description: "Client ID of that identity, whose federated credential trusts the token `DISPATCH_AZURE_FEDERATED_TOKEN_FILE` holds."},
		{Name: "DISPATCH_AZURE_FEDERATED_TOKEN_FILE", Required: "when `DISPATCH_EMBEDDER` or `DISPATCH_ANSWERER` is `azure`, except with `DISPATCH_AZURE_EMBED_KEY` set for the embedder alone, and when `DISPATCH_REWRITE_DEFINE_MODEL_KIND` or `DISPATCH_WORD_RECORDS_MODEL_KIND` is `azure` or `DISPATCH_TEST_MODELS` names an `azure` model, with `DISPATCH_TEST_MODEL_URL` unset",
			Description: "Path of the federated token (a Kubernetes projected service-account token) Dispatch exchanges with Entra for an Azure access token; re-read on every exchange, since the token rotates."},
	},
})
