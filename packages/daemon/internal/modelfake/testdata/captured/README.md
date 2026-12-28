# The model gateway's answers, captured for the model stand-in

These files hold answers of the model gateway as it gave them.
`TestEachTurnHasTheShapeOfTheGatewaysAnswer` in `../../modelfake_test.go` has one row for each file.
A row sends the capture's own request to the stand-in (`modelfake.Fake`), which answers it with its turn of the same kind, and compares the two answers.
It compares the HTTP status and the `Content-Type`; the order of the events of a stream, with their `event:` lines and the type of an Anthropic delta, consecutive deltas of one kind counted once and every other event one by one (on Chat Completions, which names no event, a chunk's kind is its usage, its finish or the members of its delta); the key paths of each event, or of a whole answer, with the JSON type each holds, the value of each `type`, `object`, `role`, `status`, `stop_reason` and `finish_reason`, and the order of the types of an array's elements, a run of one type counted once; and the stop reason.
It compares no other value: no id, text or time.
`TestAChangedShapeFailsItsRow` changes the captures twelve ways, each one event, one key, one of those values, the event lines, the order of events or blocks, or an event sent twice, and shows that the comparison fails each, naming what changed.

The implementer of INFRA-204's task `t-model-red` captured the answers on 2026-12-18, between 06:46:51Z and 06:47:17Z, with `capture.sh` beside this file; `responses-cut-function-call.sse` at 08:44:45Z, and `anthropic-tool-use-forced.json` and `responses-incomplete.sse` at 09:03:19Z and 09:03:20Z, with the same command, which `capture.sh` now also runs.
It ran on a Google VM whose service account the gateway accepts, on the tailnet, against the cluster gateway's tailnet door, as `skill://calling-the-model-gateway` says.
No key was read: each request's credential was the VM's Google identity token, fetched from the metadata server inside that request's own pipe, and never printed, written to a file or passed as an argument.

```sh
GATEWAY=<the https address of "The cluster gateway's tailnet door"> \
AUDIENCE=<the audience of a Google service account's identity token, "How a caller signs in"> \
  ./capture.sh
```

Both values are in theorem-labs/agent-infra `model-gateway/README.md`, under those section titles.
Each file holds the body of the answer exactly as the gateway sent it, but for two values.
The `safety_identifier` of each Responses answer, which names the gateway's account at OpenAI, reads `example-safety-identifier` (`redact_account` in `capture.sh`).
Each `encrypted_content` and `encrypted_index` of `anthropic-web-search.json` holds, inside its base64, a protobuf header with a UUID in plain text; nobody has said what it names, so it reads `00000000-0000-4000-8000-000000000000`, the same length, and each blob stays well formed (`redact_blob_uuids`).
The contract tests compare no value of either, and nothing replays a blob.
`manifest.tsv` holds each file's status, its `Content-Type` and the request it answered, under `requests/`.
Every other header was dropped.
No request carried a key, and no answer holds one.

## The files

`anthropic-text.sse` is a text turn of `claude-sonnet-5-5` on the Messages API, streamed (`requests/anthropic-text.json`).

`anthropic-tool-use.sse` is a call of the one tool the request offers, `read_note`, streamed (`requests/anthropic-tool-use.json`).
Its `tool_choice` is `auto`: the gateway refuses `any` and `tool` for this model, which is why agentloop's `refusesForcedToolUse` names it.

`anthropic-tool-use-forced.json` is that refusal: the request of `anthropic-tool-use.sse` with `tool_choice` `any` (`requests/anthropic-tool-use-forced.json`), answered 400 with Anthropic's `invalid_request_error` inside LiteLLM's message.
The same request answered 400 with the same message for `claude-opus-5-5`, and 200 for `claude-fable-5` and `claude-haiku-5-5`, between 09:05:55Z and 09:05:59Z; the stand-in refuses a forced choice for the two families that refused it.
On 2026-12-25 that request, not streamed and with `max_tokens` 64, answered 400 with the same message for `claude-opus-5-6` and `claude-sonnet-5-6`, so the stand-in refuses a forced choice for them too.

`anthropic-thinking.sse` is a turn with signed thinking, then text, streamed (`requests/anthropic-thinking.json`): adaptive thinking, summarized for display, at effort `max`, as agentloop's `anthropicsdk` asks for it.
At effort `high` and with `{"type":"enabled"}`, the model answered the same kind of question with text alone.

`anthropic-web-search.json` is one server web search and the text that cites it, whole, not streamed (`requests/anthropic-web-search.json`): the request the daemon's `web_search` tool sends, with the tool `web_search_20250305` and `max_uses` 1.

`anthropic-error-401.json` is the gateway's refusal of a token of another audience, `https://api.anthropic.com`, on the Messages API, with the request of `anthropic-text.sse`.
The status was 401.
The stand-in answers any other key with this body, on every API: the gateway checks the credential before it reads the request's API.

`responses-function-call.sse` is a forced call of the one function tool the request offers, by `gpt-6.1-sol` on the Responses API, streamed, with `store: false`, `include: ["reasoning.encrypted_content"]` and effort `high` (`requests/responses-function-call.json`).
The model made the call with no reasoning item before it.

`responses-reasoning-text.sse` is a reasoning item with its encrypted content, then text, streamed (`requests/responses-reasoning-text.json`).

`responses-incomplete.sse` is the end of a response cut at its output bound (`max_output_tokens` 40), streamed (`requests/responses-incomplete.json`): the low effort's reasoning spent the bound before the forced call began, so the answer is one reasoning item, then `response.incomplete` with the reason `max_output_tokens`, a `cost` in its usage and no `completed_at`.
The first take of this request, at 07:34:22Z, answered with every usage count 0 and no `cost`; two takes of the same request's kind before it, and the take committed here, carry the counts and a `cost`, as the cut call below does.

`responses-cut-function-call.sse` is a forced call that the output bound cuts inside its arguments (`max_output_tokens` 120, effort `low`), streamed (`requests/responses-cut-function-call.json`): one reasoning item, then the `function_call` item, its argument deltas, `response.function_call_arguments.done` with the arguments as cut, a JSON text that does not close, `response.output_item.done` with the item's status `incomplete`, and `response.incomplete` with the reason `max_output_tokens`, a `cost` in its usage and no `completed_at`.
So the gateway finalizes a cut call's arguments: an arguments-done event does not tell a client that a call is whole.

`chat-tool-calls.sse` is a call of the one tool the request offers, by `kimi-k3.1-pro` on Chat Completions, streamed with `stream_options.include_usage`, after its reasoning as `reasoning_content` (`requests/chat-tool-calls.json`).

`chat-text.sse` is a text turn of `gemini-4-neon` on Chat Completions, streamed with `stream_options.include_usage`, with the Gemini thought signature the gateway passes on as `provider_specific_fields.thought_signatures` (`requests/chat-text.json`).

A `computer_call` item of the Responses API has no capture, since the gateway serves no computer use.
Its members are those of `ComputerToolCall` in OpenAI's published OpenAPI document, `openapi.yaml` of openai/openai-openapi at commit `1c2902a03821b09497e07aac5182d20ab7ea1546`, which `TestAComputerCallHasTheFieldsOfOpenAIsSchema` holds it to.
