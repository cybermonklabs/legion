package main

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

var _ = declareSettingGroup(settingGroup{
	Order: 110,
	Settings: []setting{
		{Name: "DISPATCH_ANSWERER", Required: "no",
			Description: "Where Dispatch's server generates text: `azure` (a chat deployment of an Azure AI Foundry resource, configured by the `DISPATCH_AZURE_CHAT_*` settings and the shared Azure sign-in) or `endpoint` (any OpenAI-shaped chat completions service, configured by the `DISPATCH_CHAT_*` settings). Unset, no model is configured and the server starts and says so; each group is refused by the place that does not read it."},
		{Name: "DISPATCH_AZURE_CHAT_ENDPOINT", Required: "when `DISPATCH_ANSWERER` is `azure`",
			Description: "The base URL `/chat/completions` is appended to, such as `https://<resource>.services.ai.azure.com/models`: an absolute https URL with a host and no query or fragment. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
		{Name: "DISPATCH_AZURE_CHAT_DEPLOYMENT", Required: "when `DISPATCH_ANSWERER` is `azure`",
			Description: "Name of the chat deployment the endpoint serves, sent as each request's model."},
		{Name: "DISPATCH_AZURE_CHAT_API_VERSION", Required: "no",
			Description: "The `api-version` query value each request carries, such as `2024-05-01-preview`; unset, a request sends no `api-version`, which is what the Azure OpenAI endpoint takes."},
		{Name: "DISPATCH_AZURE_CHAT_SCOPE", Default: "`" + embed.DefaultEntraScope + "`, the scope the embedder asks for", Required: "no",
			Description: "The token scope the federated sign-in asks for. It is configuration because one Azure AI Foundry resource serves two inference families: the models inference endpoint (`https://<resource>.services.ai.azure.com/models`, an `api-version`, scope `https://cognitiveservices.azure.com/.default`) and the Azure OpenAI endpoint (`https://<resource>.services.ai.azure.com/openai/v1`, no `api-version`, scope `https://ai.azure.com/.default`), and which of the two a deployment serves is named by that deployment rather than here."},
		{Name: "DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE", Required: "when `DISPATCH_ANSWERER` is `azure`",
			Description: "The chat deployment's single quota Q, a required positive integer of tokens a minute. Q governs the exact chat key (kind, endpoint host and deployment), ahead of `DISPATCH_MODEL_DEPLOYMENT_QUOTAS`. A conflicting entry warns once at boot: remove that entry or set it to Q. An available agent receives Q and paces itself at floor(3Q/4). All server callers of that key share floor(Q/4) through modelpace. If that quarter is not more than the largest least charge L on the key, boot warns once and starts no agent. The server then keeps all of Q. Set Q to at least 4·(L+1) to enable the agent. The capability route reports the reason. Q itself must exceed each caller's least charge, including the answerer's " + strconv.Itoa(answererLeastCharge) + " tokens, or boot refuses. Each answerer HTTP attempt reserves its prompt estimate at four characters a token, including rules and tool schemas. Actual usage past those draws becomes shared debt. Other deployment keys keep their own quota. See the README's One pacer per deployment section."},
		{Name: "DISPATCH_CHAT_ENDPOINT", Required: "when `DISPATCH_ANSWERER` is `endpoint`",
			Description: "The base URL `/chat/completions` is appended to: an absolute https URL with a host and no query or fragment, or an http one whose host is cluster-local (localhost, a loopback address, or a name ending `.svc` or `.cluster.local`), such as a model gateway's Service in the cluster; an http URL on any other host is refused, naming the setting. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
		{Name: "DISPATCH_CHAT_TOKEN_FILE", Required: "when `DISPATCH_ANSWERER` is `endpoint`",
			Description: "Path of the file holding the bearer token every call to that endpoint presents, re-read on each call, as `DISPATCH_AZURE_FEDERATED_TOKEN_FILE` is, so a rotation needs no restart. It names a file rather than being the `_FILE` form of a value: there is no `DISPATCH_CHAT_TOKEN`."},
		{Name: "DISPATCH_CHAT_MODEL", Required: "when `DISPATCH_ANSWERER` is `endpoint`",
			Description: "The model each request names."},
		{Name: "DISPATCH_CHAT_TOKENS_PER_MINUTE", Required: "no",
			Description: "The endpoint chat model's single quota Q, a positive integer of tokens a minute. With a valid Q, its precedence, mismatch warning, 75%/25% split, per-attempt charging and usage debt are those of `DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE`. Missing or invalid, boot warns once and starts no agent. Set it to the chat model's tokens a minute to enable the agent. The short answer remains available: its rate is a `DISPATCH_MODEL_DEPLOYMENT_QUOTAS` entry, else the largest caller ceiling on its exact key, else unlimited. If Q fits each server caller but its quarter does not, boot warns and starts no agent, and the server keeps all of Q. The capability route reports why the agent is unavailable."},
		{Name: "DISPATCH_GOING_RUN_WINDOW", Default: "`" + contracts.GoingRunWindow.String() + "`, the time four model calls of a background run may take", Required: "no",
			Description: "How long one short answer of the command bar may take from the POST that asked it: the window each run's record keeps as `going_requests.ends_at`, whose end ends a run with `ANSWER_DID_NOT_ARRIVE` where a model call waits on its reply, and with `SERVER_BUSY` where none does (the run waits for a model-call slot or on the pacer, a read the model asked for runs out of time, or the window is spent before the run's next model call), and by which a reader or the maintenance sweep ends a run whose server died, with `SERVER_RESTARTED`. A run whose call the model's capacity cannot fit into the time left - the pacer cannot, or the model service answered a 429 that agentloop did not or could not wait out - ends `SERVER_BUSY` as well, before the window's end. A positive Go duration of at most the default, such as `3s`; one that does not parse, is at or below zero, or is above the default refuses startup, naming the setting, since the answer's model calls stop at the default whatever the record's window says. The default is a window no card a person waits on meets; a test sets it short, so that a run whose model never replies ends within seconds."},
		{Name: "DISPATCH_AGENT_SOCKET", Required: "no",
			Description: "The Unix socket `envoy-dispatch agent`, the command bar's agent process, calls its server at. The server sets it for that process, which it starts itself with an environment of the chat model's settings and this one, and nothing else sets it: the server never reads it, and `envoy-dispatch agent` refuses to start without it."},
		{Name: "DISPATCH_AGENT_SLOTS", Default: "8", Required: "no",
			Description: "How many runs `envoy-dispatch agent` works at once: the server sets it for that process from the agent's slots, and nothing else sets it; the server never reads it."},
		{Name: "SSL_CERT_FILE", Default: "the system's certificate authorities", Required: "no",
			Description: "File of the certificate authorities Go's TLS trusts in place of the system's, which Go reads for itself and the server hands on to its agent process (`envoy-dispatch agent`), so the agent trusts the chat model's endpoint as the server does: for a harness whose model service has a certificate of its own."},
		{Name: "DISPATCH_DECISION_MODEL", Required: "no",
			Description: "The System One model the command bar's one decision call is put to before it answers: which action the words ask for, whether they point at the page's item, and chart or prose. It must be a model the committed measurement holds (`packages/envoy/going/decision_models.json`, which the bake-off `cmd/going-bakeoff` writes, and which marks the model its rule chose); a name the record does not hold is no decision model, and the server starts, logs one line saying why and decides nothing, as it does unset or with no endpoint. It is not required beside the endpoint and the token file: with those two and no model, the server starts and decides nothing. The boot line of a measured model names it, the endpoint's host and whether the record chose it."},
		{Name: "DISPATCH_DECISION_MODEL_ENDPOINT", Required: "when `DISPATCH_DECISION_MODEL_TOKEN_FILE` is set",
			Description: "The base URL of the System One decision API, which `/v1/systemone` is appended to: an absolute https URL with a host and no query or fragment. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone; any other value that is no such URL is refused too, printed only as the URL rule prints a URL. Set together with `DISPATCH_DECISION_MODEL_TOKEN_FILE` or not at all: boot refuses one without the other, naming the one missing."},
		{Name: "DISPATCH_DECISION_MODEL_TOKEN_FILE", Required: "when `DISPATCH_DECISION_MODEL_ENDPOINT` is set",
			Description: "Path of the file holding the bearer token every decision call presents, read on each call and never at boot, so a rotation needs no restart. A file that is absent or empty at a call makes that call fail as the decision model that cannot be reached, with no request made, which the capability route reports, and never refuses boot. It names a file rather than being the `_FILE` form of a value: there is no `DISPATCH_DECISION_MODEL_TOKEN`."},
	},
})
