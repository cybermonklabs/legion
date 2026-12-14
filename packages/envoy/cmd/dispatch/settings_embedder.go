package main

var _ = declareSettingGroup(settingGroup{
	Order: 100,
	Settings: []setting{
		{Name: "DISPATCH_EMBEDDER", Default: "`bedrock`", Required: "no",
			Description: "Where meaning search's current embedder reaches its model: `bedrock` (AWS Bedrock, which serves Cohere Embed v4, on the AWS SDK's own region and credentials, and with no region search is keyword-only) or `azure` (Azure AI Foundry, which serves the model of the deployment that `DISPATCH_AZURE_EMBED_DEPLOYMENT` names, configured by the `DISPATCH_AZURE_EMBED_*` settings and by the shared Azure sign-in, which `DISPATCH_ANSWERER=azure` reads too). `bedrock` refuses each `DISPATCH_AZURE_EMBED_*` setting, except `DISPATCH_AZURE_EMBED_KEY` beside `DISPATCH_NEXT_EMBEDDER=azure`. Search reads the current embedder's vectors until it moves to the vectors of a next embedder (`DISPATCH_NEXT_EMBEDDER`). The size of the current embedder's vectors, the text that it embeds and its floor are `DISPATCH_EMBED_SIZE`, `DISPATCH_EMBED_TEXT_VERSION` and `DISPATCH_EMBED_FLOOR`." +
				" Different processes can use different embedder settings during a release. Each process fills the " +
				"vector sets of its own embedders, and a set is dropped only when no live process names it. In the " +
				"`embeddings` table, only processes configured for the active embedder identity run the embedding " +
				"queue. If the model service or Entra does not answer, Dispatch still starts. Search returns keyword " +
				"results and marks the fallback. The embedding queue retries."},
		{Name: "DISPATCH_AZURE_EMBED_ENDPOINT", Required: "when `DISPATCH_EMBEDDER` is `azure`",
			Description: "The base URL the embeddings route is appended to, such as `https://<resource>.services.ai.azure.com/models`: an absolute https URL with a host and no query or fragment. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
		{Name: "DISPATCH_AZURE_EMBED_DEPLOYMENT", Default: "`embed-v-4-0`", Required: "no",
			Description: "Name of the deployment the endpoint serves, sent as the model of each passage's request, and of each query's unless `DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT` is set; the vectors' identity names it." +
				" Use a new deployment name when changing the Azure model. Stored vectors identify the deployment, " +
				"not the model it serves."},
		{Name: "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", Required: "when `DISPATCH_EMBEDDER` is `azure`",
			Description: "The deployment's tokens-per-minute quota, a positive integer; background embedding takes two thirds of it, leaving the rest to search queries."},
		{Name: "DISPATCH_AZURE_EMBED_KEY", File: true, Required: "when `DISPATCH_EMBEDDER` or `DISPATCH_NEXT_EMBEDDER` is `azure` and the keyless sign-in is unset",
			Description: "The deployment's API key, the key form of credential, which a next Azure embedder signs in with too; refused alongside the keyless sign-in (`DISPATCH_AZURE_TENANT_ID`, `DISPATCH_AZURE_CLIENT_ID`, `DISPATCH_AZURE_FEDERATED_TOKEN_FILE`)."},
		{Name: "DISPATCH_AZURE_TENANT_ID", Required: "when `DISPATCH_EMBEDDER`, `DISPATCH_NEXT_EMBEDDER` or `DISPATCH_ANSWERER` is `azure`, except with `DISPATCH_AZURE_EMBED_KEY` set for the embedders alone, and when `DISPATCH_REWRITE_DEFINE_MODEL_KIND` is `azure` or `DISPATCH_TEST_MODELS` names an `azure` model, with `DISPATCH_TEST_MODEL_URL` unset",
			Description: "Microsoft Entra tenant of the identity Dispatch signs in to Azure as, the keyless form of credential: it, `DISPATCH_AZURE_CLIENT_ID` and `DISPATCH_AZURE_FEDERATED_TOKEN_FILE` are set together or not at all. Its readers share the three: the current embedder, the next embedder and the answerer, each when it is `azure`, Rewrite and Define's model group when its kind is `azure`, and a test process's `azure` test models (`DISPATCH_TEST_MODELS`). A deployment that embeds on Bedrock and answers on Azure sets them for the answerer, and one with none of those three on Azure sets them for an `azure` model group; with no reader of them set, they are refused."},
		{Name: "DISPATCH_AZURE_CLIENT_ID", Required: "when `DISPATCH_EMBEDDER`, `DISPATCH_NEXT_EMBEDDER` or `DISPATCH_ANSWERER` is `azure`, except with `DISPATCH_AZURE_EMBED_KEY` set for the embedders alone, and when `DISPATCH_REWRITE_DEFINE_MODEL_KIND` is `azure` or `DISPATCH_TEST_MODELS` names an `azure` model, with `DISPATCH_TEST_MODEL_URL` unset",
			Description: "Client ID of that identity, whose federated credential trusts the token `DISPATCH_AZURE_FEDERATED_TOKEN_FILE` holds."},
		{Name: "DISPATCH_AZURE_FEDERATED_TOKEN_FILE", Required: "when `DISPATCH_EMBEDDER`, `DISPATCH_NEXT_EMBEDDER` or `DISPATCH_ANSWERER` is `azure`, except with `DISPATCH_AZURE_EMBED_KEY` set for the embedders alone, and when `DISPATCH_REWRITE_DEFINE_MODEL_KIND` is `azure` or `DISPATCH_TEST_MODELS` names an `azure` model, with `DISPATCH_TEST_MODEL_URL` unset",
			Description: "Path of the federated token (a Kubernetes projected service-account token) Dispatch exchanges with Entra for an Azure access token; re-read on every exchange, since the token rotates."},
		{Name: "DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT", Default: "the deployment, `DISPATCH_AZURE_EMBED_DEPLOYMENT`", Required: "no",
			Description: "Name of a deployment of the same endpoint that embeds each search query, while each passage goes to `DISPATCH_AZURE_EMBED_DEPLOYMENT`. The vectors' identity stays the passage deployment's, so it names only a model that shares the passage model's space, as Cohere Embed v5 Fast shares Embed v5 Pro's."},
		{Name: "DISPATCH_EMBED_SIZE", Default: "`1536`", Required: "no",
			Description: "The size of the current embedder's vectors, an integer from 1 to 2000, which each request asks its model for. With `DISPATCH_EMBEDDER=bedrock`, its default, only 256, 512, 1024 and 1536 are taken, the sizes Cohere Embed v4 answers; any other size there refuses startup, naming them. With `DISPATCH_EMBEDDER=azure`, only the deployment knows the sizes its model answers, so startup takes any size from 1 to 2000, and an answer of another size than the one asked for fails the embedding. Any other size than 1536, or `DISPATCH_EMBED_TEXT_VERSION=2`, keeps its vectors in a vector set of their own rather than in the `embeddings` table, which the server fills in the background: meaning search finds only what it has embedded, and the coverage report answers `503 SEARCH_COVERAGE_NOT_FILLED` until the set holds a row for every item and every index of it stands."},
		{Name: "DISPATCH_EMBED_TEXT_VERSION", Default: "`1`, the text of earlier releases", Required: "no",
			Description: "The text the current embedder embeds: `1`, each passage under its document's name and nearest heading and an issue's title and whole spec, or `2`, each passage under its owner's key and title (or its document's name) and an issue's key, title and the start of its spec. Any other value is refused."},
		{Name: "DISPATCH_EMBED_FLOOR", Default: "`0.25`", Required: "no",
			Description: "The lowest cosine similarity, a number from 0 to 1, that a meaning row of the current embedder's vectors must reach for search and the related-item check to rank it; fitted for each model and text."},
		{Name: "DISPATCH_NEXT_EMBEDDER", Required: "no",
			Description: "A next embedder beside the current one: `azure` (Azure AI Foundry, configured by the `DISPATCH_NEXT_*` settings and signed in to with the current embedder's Azure sign-in, `DISPATCH_AZURE_EMBED_KEY` or the keyless sign-in). While it is set, every write is embedded by both, the next embedder's vectors fill in the background, and search and the related-item check read the current embedder's, which the coverage report counts, until the next embedder's vectors cover every item and their indexes stand; then search moves to them by itself. Unset, there is no next embedder and every other `DISPATCH_NEXT_*` setting is refused."},
		{Name: "DISPATCH_NEXT_AZURE_EMBED_ENDPOINT", Required: "when `DISPATCH_NEXT_EMBEDDER` is `azure`",
			Description: "The next embedder's base URL, as `DISPATCH_AZURE_EMBED_ENDPOINT` is the current one's: an absolute https URL with a host and no query or fragment. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
		{Name: "DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT", Required: "when `DISPATCH_NEXT_EMBEDDER` is `azure`",
			Description: "Name of the next embedder's deployment, sent as the model of each passage's request, and of each query's unless `DISPATCH_NEXT_AZURE_EMBED_QUERY_DEPLOYMENT` is set; the next vectors' identity names it."},
		{Name: "DISPATCH_NEXT_AZURE_EMBED_QUERY_DEPLOYMENT", Default: "the deployment, `DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT`", Required: "no",
			Description: "Name of a deployment of the next embedder's endpoint that embeds each search query once search reads the next embedder's vectors, as `DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT` does for the current one."},
		{Name: "DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE", Required: "when `DISPATCH_NEXT_EMBEDDER` is set",
			Description: "The next embedder's deployment's tokens-per-minute quota, a positive integer; background embedding of the next embedder's vectors takes two thirds of it."},
		{Name: "DISPATCH_NEXT_EMBED_SIZE", Default: "`1536`", Required: "no",
			Description: "The size of the next embedder's vectors, an integer from 1 to 2000, which each request asks its model for. Only the deployment knows the sizes its model answers, so startup takes any size from 1 to 2000, and an answer of another size than the one asked for fails the embedding."},
		{Name: "DISPATCH_NEXT_EMBED_TEXT_VERSION", Default: "`1`, the text of earlier releases", Required: "no",
			Description: "The text the next embedder embeds, `1` or `2`, as `DISPATCH_EMBED_TEXT_VERSION` names them. Any other value is refused."},
		{Name: "DISPATCH_NEXT_EMBED_FLOOR", Default: "`0.25`", Required: "no",
			Description: "The lowest cosine similarity, a number from 0 to 1, that a meaning row of the next embedder's vectors must reach to be ranked once search moves to them, as `DISPATCH_EMBED_FLOOR` is the current one's."},
	},
})
