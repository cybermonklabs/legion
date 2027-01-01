# Webhook intake receiver

`envoy-intake-receiver` checks GitHub and Slack webhook signatures and writes the verified requests to cloud queues before answering.
It runs independently of the Envoy listener.
`--help` prints its settings without opening a queue.

## Settings

The receiver requires both queue addresses and both signing secrets.
Malformed configuration stops startup and names the setting.
Secret values are omitted from errors.
Cloud Run's `PORT` sets the public port and must agree with an explicit `ENVOY_INTAKE_LISTEN`.
The environment can also contain the platform and cloud SDK settings used for credentials and transport.

| Setting | Default | Rule |
| --- | --- | --- |
| `ENVOY_GITHUB_WEBHOOK_SECRET` | Required unless its file is set | Nonblank GitHub webhook secret. |
| `ENVOY_GITHUB_WEBHOOK_SECRET_FILE` | Unset | A readable secret file. When set, it takes precedence over the direct value. |
| `ENVOY_SLACK_SIGNING_SECRET` | Required unless its file is set | Nonblank Slack signing secret. |
| `ENVOY_SLACK_SIGNING_SECRET_FILE` | Unset | A readable secret file. When set, it takes precedence over the direct value. |
| `ENVOY_INTAKE_QUEUE_CI` | Required | The queue for CI events. |
| `ENVOY_INTAKE_QUEUE_OTHER` | Required | The queue for all other events. |
| `ENVOY_INTAKE_LISTEN` | `:$PORT` when set, otherwise `:8080` | Public HTTP host and decimal port from 1 to 65535. |
| `ENVOY_INTAKE_METRICS_LISTEN` | `:9090` | Metrics and health HTTP host and decimal port from 1 to 65535. |
| `ENVOY_INTAKE_BODY_BUDGET` | `67108864` | Positive decimal integer bytes. |

Use `pubsub://<project>/<topic>` for Google Cloud Pub/Sub or the HTTPS queue URL for Amazon Simple Queue Service (SQS).
Give the receiver's cloud identity permission to publish to those two resources.
`check_run`, `check_suite`, `status`, `workflow_job`, and `workflow_run` go to the CI queue.
All other GitHub events and Slack events go to the other queue.

Set `ENVOY_INTAKE_FAILURE_LIMIT` on the listener to control its retry duration before it moves a delivery to the failed queue.
See the [listener settings](../listener/README.md#cloud-webhook-intake) for the default and allowed values.

## Routes and storage

The public port accepts HTTP/1.1 and cleartext HTTP/2 with prior knowledge.

- `POST /webhook/github` checks the HMAC-SHA256 signature over the raw body. Its request limit is 25 MiB.
- `POST /webhook/slack` checks the Slack v0 signature and a timestamp within five minutes. Its request limit is 1 MiB. A signed `url_verification` request returns its JSON challenge and stores nothing. A signed body that is malformed or isn't a JSON object gets 400.

The stored message contains the compressed raw body, selected headers, and the time the request arrived.
The queue must confirm the write before the receiver replies 2xx.
The receiver allows 6.5 seconds for GitHub and 1.5 seconds for Slack to read, verify, and store a request.
The receiver starts its clock at the first request byte it reads for HTTP/1.1, and when the request reaches the handler for HTTP/2.
Envoy's end-to-end answer limits of 8 seconds for GitHub and 2.5 seconds for Slack include transport.
It can retry a refused write, including a slow definite refusal, when the work budget leaves enough time for another attempt and answer.
A delivery without a confirmed write at the end of that work gets 503.
The compressed limits are 9,500,000 bytes for Pub/Sub and 750,000 bytes for SQS. The receiver answers 413 for an oversize delivery before sending it to the provider.
A wrong signature gets 401. When the receiver's body memory is full, it can return 503 with `Retry-After: 1`.

## Observations

Both ports serve `GET /healthz` and `GET /readyz`. Health returns 200 during startup, service and shutdown, with a `listenerwire.Health` body.
Readiness returns 200 once both queue clients have opened and 503 during startup or shutdown. Queue write errors appear in webhook refusals.
The observations port also serves `GET /metrics` in Prometheus text format.

| Metric | Labels |
| --- | --- |
| `envoy_intake_deliveries_total` | `route`, `hook`, `outcome` (`stored`, `refused`) |
| `envoy_intake_refusals_total` | `route`, `hook`, `reason` (`store_timeout`, `store_error`, `no_room`, `bad_signature`, `bad_request`, `too_large`, `method`, `headers_too_large`, `malformed`) |
| `envoy_intake_answer_seconds` | `route` |

The receiver queues an `intake refused` entry with `sender_id`, `route`, `hook`, `reason` and `time`.
A Pub/Sub refusal includes `start_id` when a publish attempt's start was recorded. It identifies the most recent recorded attempt for that request.
For GitHub, a refusal before signature verification contains at most the first 128 bytes of `X-GitHub-Delivery` in `sender_id`.
It queues `intake stored` with the sender ID, outcome and time after a confirmed store.
GitHub's entry also carries the hook ID and the hook installation target type and ID.
The hook label comes from the verified `X-GitHub-Hook-ID`. An unverified request uses `unverified`.
A signed Slack delivery without an event ID, including a signed invalid body, uses a receipt token derived from the raw body. A Slack refusal before verification has no sender ID.
The diagnostic queue can drop entries when standard error is blocked and the queue fills.
The metrics counters still record each response outcome.

An HTTP/1.1 `headers_too_large` or `malformed` refusal written by the HTTP server before it runs the handler uses the route from the connection's first request line when available. It uses `none` for unknown paths and later requests on a kept-alive connection.
Native HTTP/2 refusals before the handler appear in the platform's request metrics when the platform records them.
On Cloud Run, use `run.googleapis.com/requests` and `run.googleapis.com/request_count` to see which responses came from the frontend and which reached the container.

For Pub/Sub work queues, the receiver writes an `intake backlog count` JSON line to standard output before each publish attempt, including each retry.
It writes `store_started` before sending and `not_stored` if the answer confirms that the attempt stored no copy.
Both records carry that attempt's start time, so a late refusal corrects the minute when it began. An attempt with an unknown outcome stays counted because Pub/Sub may have stored a copy.
The line contains only `msg`, `operation`, `lane`, `producer`, and the UTC `time`.
If the `store_started` line cannot be written, the receiver stops that attempt before it calls Pub/Sub.
The receiver logs the `intake Pub/Sub publish unconfirmed` and `intake Pub/Sub count correction failed` diagnostics to standard output after the HTTP handler returns. Each includes the `start_id` of the attempt.

Each valid signature produces an `envoy.webhook` event line with the route, event, action, hook, body size and result (`stored`, `refused`, or `ignored` for Slack's challenge).
Logs and event lines are JSON and omit raw request bodies.
The event lines carry the program `intake-receiver`, replica hostname, run identity and sequence number. A mark reports that sequence each minute.
Each run logs `intake receiver started`, a heartbeat every five seconds, and `intake receiver stopped` after a successful drain.

## Shutdown

The first SIGINT or SIGTERM clears readiness and starts HTTP shutdown.
In-flight requests keep their route deadlines. The queue clients close after public HTTP drains. The observations port closes last.
`serviceboot.Run` bounds this drain to eight seconds. A second signal restores immediate termination.
Queued event lines can write until half a second before Cloud Run's kill, ten seconds after the signal. A failure that starts shutdown gets at most five seconds for event lines.
A successful drain exits zero. A deadline or drain error exits nonzero.
