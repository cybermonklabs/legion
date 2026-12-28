# Webhook intake receiver

`envoy-intake-receiver` checks GitHub and Slack webhook signatures and stores deliveries before answering.
It runs independently of the session listener and the private processor.
It has no GitHub client, CI store, hook inventory or administrative API.
`--help` prints its settings without connecting to NATS.

## Settings

The receiver reads only these twelve rows.
Malformed values stop startup and name the setting.
Secrets and credential values are not printed.
The environment may contain platform variables, but not another program's settings, GitHub credentials or a private-name term list.
On Cloud Run, `PORT` sets the public port (and must agree with an explicit `ENVOY_INTAKE_LISTEN`).
`K_SERVICE`, `K_CONFIGURATION` and `K_REVISION` are allowed but not read; none of these platform variables is passed to the NATS credential lookup.

| Setting | Default | Rule |
| --- | --- | --- |
| `ENVOY_GITHUB_WEBHOOK_SECRET` | Required unless its file is set | Nonblank GitHub webhook secret. |
| `ENVOY_GITHUB_WEBHOOK_SECRET_FILE` | Unset | Readable file holding the secret; authoritative over the direct value, even when the pointer or file is invalid. |
| `ENVOY_SLACK_SIGNING_SECRET` | Required unless its file is set | Nonblank Slack signing secret. |
| `ENVOY_SLACK_SIGNING_SECRET_FILE` | Unset | Readable file holding the secret; authoritative over the direct value. |
| `NATS_URLS` | Required | Comma-separated NATS server URLs. This service explicitly authorizes access to these operator-configured servers; it reads no listener remote-reach or proxy setting. |
| `NATS_NKEY_SEED` | Unset | Valid user nkey seed. |
| `NATS_NKEY_SEED_FILE` | Unset | Readable file holding a user nkey seed; wins over the direct seed. |
| `NATS_SERVICE_TOKEN_FILE` | Unset | Readable nonblank service token, presented to the NATS auth callout as the receiver identity. |
| `NATS_SERVICE_GOOGLE_AUDIENCE` | Unset | Nonblank audience for the Google service identity token. |
| `ENVOY_INTAKE_LISTEN` | `:$PORT` on Cloud Run, otherwise `:8080` | Public HTTP host and decimal port, from 1 to 65535. |
| `ENVOY_INTAKE_METRICS_LISTEN` | `:9090` | Metrics and health HTTP host and decimal port, from 1 to 65535. |
| `ENVOY_INTAKE_BODY_BUDGET` | `67108864` | Positive decimal integer bytes; no malformed-value fallback. |

Use one NATS credential mechanism: a seed (direct or file), a service token file, or a Google audience.
With none, the connection carries no credential; this is useful only for a local test server.
Use the receiver's least-privilege grant in production.
Its reply inbox prefix is separate from every session's and the processor's.
The receiver uses the pure NATS dial path, not the notification bus client's stream discovery.
Under a layout step, connect through the auth service, with a service token file or a Google audience: it places the receiver in its own account, `INTAKE`, the only account from which its deliveries and bodies reach their stores.
A seed's static user renders into `CLIENTS`, where neither family crosses, so the receiver's publishes from there are not stored.

## Routes and storage

The public listener accepts HTTP/1.1 and cleartext HTTP/2 (h2c, with prior knowledge) on the same port.
The route deadline starts at the first byte for HTTP/1 and at dispatch of the decoded request header block for HTTP/2, separately for each stream.

- `POST /webhook/github`: raw HMAC-SHA256 verification, then durable storage; at most 25 MiB and seven seconds.
- `POST /webhook/slack`: Slack v0 verification with a timestamp within five minutes, then durable storage; at most 1 MiB and two seconds.
- A verified Slack `url_verification` request returns its JSON challenge and stores nothing. The answer histogram counts it, but the delivery counter does not call it stored.
- Every other signed Slack JSON object is stored, including `app_rate_limited` and objects without a supplied `event_id`.
- Signed malformed JSON and top-level null, arrays, strings, numbers or booleans get 400 `bad_request` and store nothing.
- Another method on either route gets 405 with `Allow: POST`; a bad or absent signature gets 401; an oversized body gets 413.
- A full or failed store, an expired read/store bound, or exhausted body room gets 503. No room also sets `Retry-After: 1`.
- The configured HTTP/1 limit is 48 KiB (49,152 bytes) for the request line and headers. Go returns 431 `headers_too_large` before routing when its effective limit is exceeded or it reads more than 500 header values.
  For HTTP/1, net/http reads up to 8 KiB past that bound (4,096 bytes of its own slop, and up to 4,096 bytes it reads ahead on a kept-alive connection).
  HTTP/2 limits the decoded header list. The receipt adds under 1 KiB of headers to the request fields it copies, so those fields, including a status receipt's App ID, fit within NATS's 65,535-byte header block.
  GitHub's and Slack's own request heads take under 1 KiB.
- Go's other HTTP/1 responses before a route runs count as `malformed`: 400 for a malformed request line or header, 417 for an `Expect` other than `100-continue`, 501 for an unsupported transfer coding and 505 for an unsupported protocol version.
- A Slack `type` too long for that header block is stored without its event header.
- A delivery whose stored message, its header block and its content together, would take more than 1 MiB (1,048,576 bytes), the delivery stream's largest message, gets 503 `store_error` before any object is put.
  Only a Slack delivery reaches it: its content holds the `event_id` whole, while GitHub's delivery id is a request header within the 48 KiB bound.

Bodies are charged while buffered, including during store calls.
The receiver reserves up to 2 MiB (one eighth of a smaller configured budget) for Slack inside the total bound.
GitHub cannot consume that room.
The session listener still uses the shared body-budget package with its existing single-over-limit-reader policy.
The receiver's partitions instead enforce their hard shares, including buffer growth.

Before startup, use [`envoy-infra topology apply`](../../infra/README.md#envoy-infra-topology)
with the topology credential to create `ENVOY_INTAKE_DELIVERIES`, `envoy-intake-github`,
`envoy-intake-slack`, and the object store `envoy_intake_bodies`. Both the apply and the receiver
read the same declaration in `topology.Intake`.
For a proof or load-harness cluster, the intake-only driver can use a separate seed and a chosen
replica count. Run it from `packages/envoy`:

```sh
go run ./internal/intake/stores/testdata/provision -url nats://127.0.0.1:4222 -creds provision.seed -copies 3
```

The receiver checks their settings, logs and counts differences, and refuses an absent store or durable.
It creates no stream, bucket or consumer.
Bodies at or below 512 KiB are inline; larger bodies are objects acknowledged in full before the delivery is published.
2xx follows the stream's acknowledgement, including a duplicate acknowledgement.

A delivery's subject and message id contain its route and a fixed-length receipt token.
A supplied sender ID retains the lowercase hex of the first 16 bytes of SHA-256 of that exact ID, except for a verified GitHub `status` with target type `integration` and a canonical target App ID.
That receipt stores `X-GitHub-Hook-Installation-Target-ID` unchanged and uses `stat` followed by the first 28 lowercase hexadecimal characters of SHA-256 of the length-framed delivery ID and App ID.
A canonical App ID is a positive ASCII decimal with no leading zero and no separate digit cap. It is request metadata, not authentication data.
With the same delivery ID, two Apps get distinct receipts, and a retry from the same App shares the receipt identity even if its body changes. The outbound publication ID is unchanged.
Missing or invalid App IDs, other target types and other events keep the previous encoding. Receipts written without the App ID remain readable.
Only an exact-case top-level nonempty string `event_id` supplies a Slack sender ID.
Missing, null, non-string, empty and wrong-case values leave `SenderID` empty.
Those Slack receipts use `body` followed by the first 28 characters of the complete raw body's lowercase-hex sha256.
The three token forms are exactly 32 ASCII bytes. Their prefixes keep the new forms distinct from the ordinary hexadecimal token.
Slack's body token compares exact bytes; JSON is neither trimmed nor canonicalized.
The unmodified sender ID is length-framed in content, never in a NATS header, subject or object name.
Only Slack's validated body-token variant permits empty `0:` framing.
Each large body's object also contains its full 64-character lowercase-hex digest and a fresh attempt id.
`delivery.Delivery.Identity` validates the route, sender ID, digest and, when present, the App metadata.
Its value supplies `Subject`, `MessageID` and `ObjectName`; `ValidToken` checks the shared route-aware grammar.
The attempt is one subject token of 1 to 22 bytes.
The receipt's subject is at most 86 bytes, its object name at most 127, and the object's metadata subject at most 197.
Both encoder and decoder reject invalid parts by name.
GitHub's hook ID and `X-GitHub-Hook-Installation-Target-Type` remain separate fields in the stored receipt.

A store error is classed by whether the store can hold the write, the same way for the body put and for the publish.
A refusal nats.go makes before it sends anything (such as a message above the server's `max_payload`, or no room to buffer it while reconnecting), the stream's own refusal (a JetStream API error, a full store among them) and no stream answering the publish at all are answered `store_error`, or `full_store` for want of room, and delete only that attempt's object; so does a duplicate acknowledgement.
Any other error, a timeout, a lost or closed connection or an unreadable acknowledgement, retains the object, because the store may hold the write without having acknowledged it, and is answered `store_timeout`.
The processor owns later processing and orphan reclamation; the receiver never deletes an earlier attempt's object.

## Observations

Both the public and observation ports serve:

- `GET /healthz`: 200 while starting, healthy or degraded; its body is `listenerwire.Health`.
- `GET /readyz`: 503 while starting or degraded, 200 when healthy.

Only the observation port serves `GET /metrics` in Prometheus text format.

While NATS is unreachable at startup, the process waits for a first connection or a stop signal; Cloud Run's startup probe bounds that wait at deployment.
After the first connection it bounds the NATS flush and store checks separately before declaring readiness.
A lost NATS connection degrades readiness, and a reconnect restores it.
There are no admin routes.

| Metric | Labels |
| --- | --- |
| `envoy_intake_deliveries_total` | `route`, `hook`, `outcome` (`stored`, `duplicate`, `refused`) |
| `envoy_intake_refusals_total` | `route`, `hook`, `reason` (`full_store`, `store_timeout`, `store_error`, `no_room`, `bad_signature`, `bad_request`, `too_large`, `method`, `headers_too_large`, `malformed`) |
| `envoy_intake_answer_seconds` | `route` |
| `envoy_intake_store_differences_total` | `store`, `setting` |

All logs are JSON through `slog`, including dependency logs bridged from the standard logger.
Each refusal that the receiver counts writes `intake refused` with `sender_id`, `route`, `hook`, `reason` and `time`.
Before its signature checks, a GitHub refusal's `sender_id` holds at most the first 128 bytes of `X-GitHub-Delivery`.
Each stored or duplicate GitHub delivery writes `intake stored` with `sender_id`, `outcome`, `time`, `X-GitHub-Hook-ID`, `X-GitHub-Hook-Installation-Target-Type` and `X-GitHub-Hook-Installation-Target-ID` exactly as received.
The metric/stored-delivery hook label is the bare `X-GitHub-Hook-ID`, never an App id or a target-type prefix.
An unverified request uses only `unverified`, not its supplied hook headers.
An HTTP/1 answer net/http writes before either route runs (`headers_too_large` or `malformed`) counts with the hook `unverified` under the route its connection's first request line names, where the receiver read that line whole.
It counts under `none` for any other path, and for every later request on a kept-alive connection: the receiver reads no later request line, because the bytes read after an answer can begin anywhere in a request net/http has already buffered.
Go's native HTTP/2 400 and 431 run before the receiver handler and do not enter these application records.
For a Cloud Run deployment, read `run.googleapis.com/requests` and `run.googleapis.com/request_count` on the deployed revision and by response code.
Before traffic, match each answered refusal to the request log of the component that answers. A frontend refusal does not increment the container count. Check the independent 401 in the platform records and the application counter.
For missing-ID Slack objects and signed invalid or non-object JSON, refusal logs use the raw body's receipt token in `sender_id`.
No raw request body is logged.
Pre-body and signature failures have no validated Slack receipt identity and do not invent a token.
Each run writes `intake receiver started`, `intake receiver heartbeat` every five seconds, and `intake receiver stopped` after a successful drain.
A store-setting difference writes `intake store setting differs` at ERROR.
A failed attempt-object cleanup writes `intake object cleanup failed`; the processor's reclaim can remove the orphan.

The receiver also writes the measured event lines of `packages/envoy/eventline` to standard error, each one JSON line in Cloud Logging's form.
Each delivery whose signature checks writes one `envoy.webhook` line with its route, event (GitHub's `X-GitHub-Event`, or the Slack kind, `mention` or `message`), action, hook, result (`stored`, `duplicate`, `refused`, or `ignored` for a `url_verification`) and body size; a delivery whose signature does not check writes none.
No line holds a body, a header other than the event and the hook id, or a hook URL.
A JetStream API request of the start, or of a body object's delete, whose answer carries an error code writes `envoy.jetstream_api_error` with its API family, the code and the function that handled it.
A body object's put writes none: nats.go answers its chunk publishes and its meta read through one error, so no line could name the API answer alone.
Every line, and a mark each minute, carries the program `intake-receiver`, the host name as its replica, the run's lifetime id and start, and its number in the run's one line sequence.

## Shutdown

The program registers its signal context before boot.
The first SIGINT or SIGTERM degrades readiness immediately and begins HTTP shutdown without a waiting period.
In-flight requests keep their own storage bounds.
NATS drains after HTTP, and the metrics listener closes last.
The whole drain is bounded by eight seconds through `serviceboot.Run`.
After a signal, the event lines still queued are written until half a second before Cloud Run's kill, 10 seconds after the signal, whatever the drain came to; on a stop no signal began, such as a failed start, for at most 5 seconds from that stop's start, and a signal that arrives during it can only end the write sooner.
A successful drain exits zero; a deadline or drain error exits nonzero without waiting again for the drain.
A second signal during boot or drain restores the operating system's immediate termination behavior.
