# The model gateway's answers, captured for the model stand-in

These captures document response shapes for the model stand-in (`modelfake.Fake`).
To compare a stand-in response, send the recorded request and check the HTTP status, `Content-Type` and response shape.
For streams, check the order of events and their `event:` lines. Count consecutive Anthropic deltas of one kind once and all other events individually. Chat Completions has no event name: classify each chunk by its usage, its finish or the members of its delta.
For each event or complete response, compare JSON key paths and types. Compare the values of `type`, `object`, `role`, `status`, `stop_reason` and `finish_reason`. In arrays, check the order of element types, counting each consecutive run of the same type once.
Other values, such as IDs, text and times, are not part of the comparison.

## Recapturing the responses

Run `capture.sh` on a Google Compute Engine VM that can reach your gateway.
Use a VM whose attached service account the gateway authorizes for the fixture requests.
Get both values from your gateway configuration or its operator:

- Set `gateway_https_url` to the HTTPS base URL that the VM uses to reach the gateway, without a trailing slash or an added `/v1`.
- Set `gateway_identity_token_audience` to the exact audience the gateway expects in Google VM identity tokens. This can differ from the URL.

The script overwrites the saved responses and `manifest.tsv`.
Before running it, confirm that your gateway rejects a Google VM identity token with the fixed audience `https://api.anthropic.com`.
The probe sends that token to the Messages API and must receive HTTP 401.

From this directory, run:

```sh
GATEWAY="$gateway_https_url" \
AUDIENCE="$gateway_identity_token_audience" \
  ./capture.sh
```

Check that the `anthropic-error-401.json` row in `manifest.tsv` records status `401`. Do not use the new captures if it does not.

The script fetches a fresh identity token from the VM's metadata server for each request.
It sends the token as a bearer credential without printing it, saving it or passing it as a process argument. It does not use an API key.

Each file holds the body of the answer exactly as the gateway sent it, but for two values.
The `safety_identifier` of each Responses answer, which names the gateway's account at OpenAI, reads `example-safety-identifier` (`redact_account` in `capture.sh`).
Each `encrypted_content` and `encrypted_index` of `anthropic-web-search.json` holds, inside its base64, a protobuf header with a UUID in plain text; nobody has said what it names, so it reads `00000000-0000-4000-8000-000000000000`, the same length, and each blob stays well formed (`redact_blob_uuids`).
Do not compare either redacted value or replay a blob.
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
Its members are those of `ComputerToolCall` in OpenAI's published `openapi.yaml` at commit `1c2902a03821b09497e07aac5182d20ab7ea1546` of openai/openai-openapi.
