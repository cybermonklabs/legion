# The model gateway's answers, captured for the model stand-in

These captures document response shapes for the model stand-in (`modelfake.Fake`).
In a Go test, start the stand-in with `modelfake.Start` and use `Fake.Script` to add a matching `modelfake.Rule` for each ordinary turn you send.
Use `Fake.BaseURL` for a provider client, or send the recorded JSON to the matching provider route on `Fake.URL()`.

- Messages uses `/anthropic/v1/messages`.

- Responses uses `/openai/v1/responses`.

- Chat Completions uses `/gateway/v1/chat/completions`.

A `GET` of any path but a provider's `/v1/models` answers 404 and needs no rule: Oh My Pi makes such reads to tell what serves a custom endpoint.

If you set a provider key in `modelfake.Options.Keys`, give the test client that key.
Use a synthetic test key and keep the VM identity token for recapture against the real gateway.
Check the stand-in response's HTTP status, `Content-Type` and shape.
For streams, check the order of events and their `event:` lines. Count consecutive Anthropic deltas of one kind once and all other events individually. Chat Completions has no event name: classify each chunk by its usage, its finish or the members of its delta.
For each event or complete response, compare JSON key paths and types. Compare the values of `type`, `object`, `role`, `status`, `stop_reason` and `finish_reason`. In arrays, check the order of element types, counting each consecutive run of the same type once.
Other values, such as IDs, text and times, are not part of the comparison.

## Recapturing the responses

Run `capture.sh` on a Google Compute Engine VM that can reach your gateway.
Use a VM whose attached service account the gateway authorizes for the fixture requests.
Before capture, make sure Bash, `curl`, `jq`, GNU `sed` and `base64`, `dirname`, `mktemp`, `cp` and `cmp` are available.
The script checks its redaction tools before making requests.
Get both values from your gateway configuration or its operator.

- Set `gateway_https_url` to the HTTPS base URL that the VM uses to reach the gateway, without a trailing slash or an added `/v1`.

- Find the exact audience the gateway expects in Google VM identity tokens.
  This can differ from the URL.

Before encoding, verify that the configured audience differs from the probe's fixed audience `https://api.anthropic.com`.
If they are equal, this script cannot capture the intended audience rejection.

The script inserts `AUDIENCE` directly into the metadata URL's `audience` query parameter.
Set `gateway_identity_token_audience` to that audience if it is safe to use directly in the query.
Otherwise, percent-encode the audience value so the metadata server receives the exact configured audience.
For example, encode a literal `+` as `%2B` and a literal `&` as `%26`.

The metadata request bypasses proxies.
The gateway request uses HTTPS with curl's certificate and hostname checks, and the script clears TLS key logging.

The script overwrites responses and `manifest.tsv` beside its own copy.
It can save HTTP error bodies and still exit successfully.
A wrong regular audience can return HTTP 401 for both ordinary requests and the probe with the fixed audience `https://api.anthropic.com`.

Start in the checkout's `captured` directory with the checked-in `manifest.tsv` intact.
Run the capture in a new temporary directory and compare the entire generated manifest with the checked-in one.

```sh
(
  set -eu
  source_dir="$PWD"
  capture_dir="$(mktemp -d)"
  cp -R "$source_dir/capture.sh" "$source_dir/requests" "$capture_dir/"
  printf 'Capture directory: %s\n' "$capture_dir"
  cd "$capture_dir"
  GATEWAY="$gateway_https_url" AUDIENCE="$gateway_identity_token_audience" ./capture.sh
  cmp "$source_dir/manifest.tsv" manifest.tsv
)
```

The comparison requires every row to match, including the response filename, status, `Content-Type` and request path.
The ten ordinary requests must return HTTP 200, the forced tool choice must return HTTP 400 and the wrong-audience probe must return HTTP 401.
If the command fails or the manifest has a missing, extra or different row, keep the checked-in fixtures and discard the new captures.

Before sending each gateway request, the script requires HTTP 200 from the metadata lookup and a complete body with three nonempty base64url segments separated by dots.
This checks the lookup and the form of the bearer value.
The gateway is responsible for checking the token's signature, audience and expiry.
Keep tracing off and use the script's error to identify a failed lookup or a malformed body.
Require the staged `anthropic-error-401.json` to give the recorded rejection reason in `error.message`, `Authentication Error, Validation fails: Audience doesn't match`.
Discard a generic 401 or a result whose rejection reason you cannot verify.

The script accepts one JSON object per Responses event, on a single `data:` line, and one JSON object in the web search response.
Responses streams use LF or CRLF line endings, with a blank line after each event that has data.
The script rejects carriage returns outside CRLF line endings.
The script rejects a UTF-8 byte-order mark at the start of a line or before the JSON on a `data:` line.
Every Responses line must fit in 32 MiB with its LF or CRLF, even when the line is a comment.
If a Responses stream contains a `data: [DONE]` event, it must be the final data event.
After checking the line endings, the script recognizes surrounding whitespace on `[DONE]` as the Responses provider does and preserves those bytes.
It rejects repeated decoded JSON keys, including in nested objects and when their serialized spellings differ.
Discard a capture the script rejects even if the manifest matches.

Verify the redactions in the staged bodies even after a matching manifest.

- Parse the JSON in the Responses streams and confirm that every `safety_identifier` is either absent, `null` or the string `example-safety-identifier`.

- Decode the base64 `encrypted_content` and `encrypted_index` fields in `anthropic-web-search.json` and confirm that any UUID-shaped value is `00000000-0000-4000-8000-000000000000`.
  Check the decoded bytes privately without printing the payloads.

Discard the new captures if either redaction fails verification or cannot be checked.
Before replacing any capture, check each response body's shape and run the [staged Responses check](#checking-staged-responses-streams).

The capture script selects fields by their decoded JSON names and changes only the values it redacts.
For new Responses captures, the script replaces string `safety_identifier` values with `example-safety-identifier` (`redact_account` in `capture.sh`).
It preserves absent and `null` fields and rejects other JSON types.
The `encrypted_content` and `encrypted_index` values in `anthropic-web-search.json` are base64 payloads with opaque bytes.
For new captures, the script replaces UUIDs found in their decoded headers with `00000000-0000-4000-8000-000000000000` of the same length (`redact_blob_uuids`).
Do not compare either redacted value or replay a blob.
`manifest.tsv` holds each file's status, its `Content-Type` and the request it answered, under `requests/`.
Every other header was dropped.
No request carried a key, and no answer holds one.

## Checking staged Responses streams

Set `capture_dir` to the absolute path printed by the capture command.
Run this from the Legion repository root with the Go version and dependencies pinned in `packages/envoy/go.mod`.
Legion's Responses provider applies its startup checks to the four staged streams through a local file transport.
The check reports filenames and outcomes without printing response content.

```sh
(
  set -eu
  replay_dir="$(mktemp -d)"
  trap 'rm -f "$replay_dir/main.go" && rmdir "$replay_dir"' EXIT
  cat >"$replay_dir/main.go" <<'GO'
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"github.com/grafana/ai-sdk/provider"
	"github.com/sjawhar/envoy/agentloop/responsessdk"
)

type captureFile string

func (path captureFile) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		req.Body.Close()
	}
	body, err := os.Open(string(path))
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       body,
		Request:    req,
	}, nil
}

func check(path string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := &http.Client{Transport: captureFile(path)}
	model := (responsessdk.SDK{}).Model("https://capture.invalid/v1", "fixture-model", client)
	result, err := model.DoStream(ctx, provider.CallOptions{})
	if err != nil {
		return errors.New("could not start the Responses stream")
	}
	finished := false
	for part := range result.Stream {
		switch part.Type {
		case provider.PartError:
			return errors.New("Responses stream error")
		case provider.PartFinish:
			if part.FinishReason == nil || part.FinishReason.Unified == provider.FinishReasonError {
				return errors.New("Responses stream finished with an error")
			}
			finished = true
		}
	}
	if !finished {
		return errors.New("Responses stream ended without a finish")
	}
	return nil
}

func main() {
	log.SetFlags(0)
	for _, name := range []string{
		"responses-function-call.sse",
		"responses-reasoning-text.sse",
		"responses-incomplete.sse",
		"responses-cut-function-call.sse",
	} {
		if err := check(filepath.Join(os.Args[1], name)); err != nil {
			log.Fatalf("%s: %s", name, err)
		}
		log.Printf("%s: accepted", name)
	}
}
GO
  cd packages/envoy
  GOWORK=off go run -mod=readonly "$replay_dir/main.go" "$capture_dir"
)
```

Keep the checked-in fixtures if the command fails.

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
For a provider with a configured test key, a missing or incorrect key produces the same 401 response shape with the stand-in's own key-rejection message.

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
