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
| `ENVOY_INTAKE_LISTEN` | `:8080` | Public HTTP host and decimal port, from 1 to 65535. |
| `ENVOY_INTAKE_METRICS_LISTEN` | `:9090` | Metrics and health HTTP host and decimal port, from 1 to 65535. |
| `ENVOY_INTAKE_BODY_BUDGET` | `67108864` | Positive decimal integer bytes; no malformed-value fallback. |

Use one NATS credential mechanism: a seed (direct or file), a service token file, or a Google audience.
With none, the connection carries no credential; this is useful only for a local test server.
Use the receiver's least-privilege grant in production.
Its reply inbox prefix is separate from every session's and the processor's.
The receiver uses the pure NATS dial path, not the notification bus client's stream discovery.

## Routes and storage

- `POST /webhook/github`: raw HMAC-SHA256 verification, then durable storage; at most 25 MiB and seven seconds from the request's first byte.
- `POST /webhook/slack`: Slack v0 verification with a timestamp within five minutes, then durable storage; at most 1 MiB and two seconds.
- A verified Slack `url_verification` request returns its JSON challenge and stores nothing. The answer histogram counts it, but the delivery counter does not call it stored.
- Another method on either route gets 405 with `Allow: POST`; a bad or absent signature gets 401; an oversized body gets 413.
- A full or failed store, an expired read/store bound, or exhausted body room gets 503. No room also sets `Retry-After: 1`.

Bodies are charged while buffered, including during store calls.
The receiver reserves up to 2 MiB (one eighth of a smaller configured budget) for Slack inside the total bound.
GitHub cannot consume that room.
The session listener still uses the shared body-budget package with its existing single-over-limit-reader policy.
The receiver's partitions instead enforce their hard shares, including buffer growth.

The provisioning process must create `ENVOY_INTAKE_DELIVERIES`, `envoy_intake_bodies` and the two processor durables before startup.
Production topology provisioning creates them with the settings declared in `internal/intake/stores.Declared(3)`.
For proof and load-harness clusters, run the provisioning driver from `packages/envoy` with a separate provisioning credential:

```sh
go run ./internal/intake/stores/testdata/provision -url nats://127.0.0.1:4222 -creds provision.seed -copies 3
```

The receiver checks their settings, logs and counts differences, and refuses an absent store or durable.
It creates no stream, bucket or consumer.
Bodies at or below 512 KiB are inline; larger bodies are objects acknowledged in full before the delivery is published.
2xx follows the stream's acknowledgement, including a duplicate acknowledgement.

A delivery's subject and message id contain the route and a fixed-length token of its raw sender id.
The unmodified sender id is length-framed in message content, never a NATS header, subject or object name.
Each large body's object also contains its digest and a fresh attempt id.
The sender token is exactly 32 lowercase hex bytes and the digest is 64 lowercase hex bytes.
The attempt is one subject token of 1 to 22 bytes.
The receipt's subject is at most 86 bytes, its object name at most 127, and the object's metadata subject at most 197.
Both encoder and decoder reject invalid parts by name.
GitHub's hook ID and `X-GitHub-Hook-Installation-Target-Type` remain separate fields in the stored receipt.

A definitive stream refusal or duplicate acknowledgement deletes only that attempt's object.
A timeout retains it because the stream may have stored the delivery without returning its acknowledgement.
The processor owns later processing and orphan reclamation; the receiver never deletes an earlier attempt's object.

## Observations

The metrics port serves:

- `GET /metrics` in Prometheus text format.
- `GET /healthz`: 200 while starting, healthy or degraded; its body is `listenerwire.Health`.
- `GET /readyz`: 503 while starting or degraded, 200 when healthy.

A starting health body names NATS, intake stores or processor durables as the dependency it waits for.
A lost NATS connection degrades readiness.
From the first stop signal, the required `accepting` gate fails even while requests continue to be served.
There are no admin routes.

| Metric | Labels |
| --- | --- |
| `envoy_intake_deliveries_total` | `route`, `hook`, `outcome` (`stored`, `duplicate`, `refused`) |
| `envoy_intake_refusals_total` | `route`, `hook`, `reason` (`full_store`, `store_timeout`, `store_error`, `no_room`, `bad_signature`, `too_large`, `method`) |
| `envoy_intake_answer_seconds` | `route` |
| `envoy_intake_store_differences_total` | `store`, `setting` |

All logs are JSON through `slog`, including dependency logs bridged from the standard logger.
Each refusal writes `intake refused` with `sender_id`, `route`, `hook`, `reason` and `time`.
Each stored or duplicate GitHub delivery writes `intake stored` with `sender_id`, `outcome`, `time`, `X-GitHub-Hook-ID` and `X-GitHub-Hook-Installation-Target-Type` exactly as received.
The metric/stored-delivery hook label is the bare `X-GitHub-Hook-ID`, never an App id or a target-type prefix.
An unverified request uses only `unverified`, not its supplied hook headers.
A Slack sender id is available only after a successful signature check and JSON decode.
Each run writes `intake receiver started`, `intake receiver heartbeat` every five seconds, and `intake receiver stopped` after a successful drain.
A store-setting difference writes `intake store setting differs` at ERROR.
A failed attempt-object cleanup writes `intake object cleanup failed`; the processor's reclaim can remove the orphan.

## Shutdown

The program registers its signal context before boot.
The first SIGINT or SIGTERM degrades readiness immediately and leaves public HTTP open for five seconds.
Then HTTP shutdown stops taking connections and drains requests without canceling their seven-second storage bound.
NATS drains after HTTP, and the metrics listener closes last.
The whole drain is bounded by thirteen seconds through `serviceboot.Run`.
A successful drain exits zero; a deadline or drain error exits nonzero without another wait.
A second signal during boot or drain restores the operating system's immediate termination behavior.
Give the deployment at least eighteen seconds of termination grace.
