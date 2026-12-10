# Webhook intake processor

`envoy-intake-processor` processes each delivery the receiver stored, to its end.
It runs apart from the session listener and from the receiver.
It pulls `envoy-intake-github` and `envoy-intake-slack` apart, so a GitHub backlog never delays a Slack event.
It maps each delivery with the listener's own mappers and publishes each envelope under the listener's publication id.
It records each CI observation into the CI fold it hosts on `envoy_ci_state`, whose summary loop publishes the settlements.
It publishes each GitHub delivery's CI-lane observation, or keeps a pending copy of it.
It holds a delivery whose envelope NATS refuses for good in `envoy_intake_held`, and reclaims the bodies no delivery names.
`--help` prints its settings without connecting to NATS.

## Settings

The processor reads only these twenty rows.
A malformed value stops startup and names the setting, with no fallback.
Secrets, credentials and URLs are not printed.

|Setting|Default|Rule|
|---|---|---|
|`ENVOY_INTAKE_HOOK_LIST`|Required|Readable hook list file, one JSON object `{"hooks": [...]}` (`internal/intake/hooks`); the key `hooks.json` of the ConfigMap `envoy-intake-processor-hooks`.|
|`ENVOY_INTAKE_FAULT_REPOSITORIES`|None|Comma-separated `<owner>/<name>`; blank names none. The repositories the fault point may be armed for.|
|`ENVOY_INTAKE_ADMIN_LISTEN`|`127.0.0.1:9091`|Loopback host (`127.0.0.1`, `::1` or `localhost`) and decimal port, from 1 to 65535.|
|`ENVOY_INTAKE_METRICS_LISTEN`|`:9090`|Metrics and health HTTP host and decimal port, from 1 to 65535.|
|`NATS_URLS`|Required|Comma-separated NATS server URLs. The processor explicitly authorizes access to these operator-configured servers.|
|`NATS_NKEY_SEED`|Unset|Valid user nkey seed.|
|`NATS_NKEY_SEED_FILE`|Unset|Readable file holding a user nkey seed; wins over the direct seed.|
|`NATS_SERVICE_TOKEN_FILE`|Unset|Readable nonblank service token, presented to the NATS auth callout as the processor's identity.|
|`NATS_SERVICE_GOOGLE_AUDIENCE`|Unset|Nonblank audience for the Google service identity token.|
|`ENVOY_VERDICT_APP_ID`|Required|The verdict App's id, as the listener names it: a whole number above 0 with no leading zero.|
|`ENVOY_GITHUB_MENTION_TRIGGER`|`@legion`|The mention trigger, as the listener names it; trimmed, and blank is the default.|
|`ENVOY_GITHUB_REPOSITORY_RENAMES`|None|Comma-separated `<former owner>/<name>=<current owner>/<name>`, as the listener reads it.|
|`ENVOY_CI_VERIFY`|`off`|`on` or `off`: whether a settlement waits for Dispatch's read of its head, as the listener names it.|
|`AGENT_SECRETS_URL`|Required|Absolute `http` or `https` URL of the secrets broker the processor asks its grants of.|
|`AGENT_SECRETS_MACHINE_IDENTITY`|Required|An identity the Cipher client proves, with the rows it needs.|
|`AGENT_SECRETS_MACHINE_TOKEN_FILE`|Unset|Nonblank path of the pod's service account token; the `kubernetes` identity needs it.|
|`AGENT_SECRETS_MACHINE_AUDIENCE`|Unset|Nonblank audience; the `metadata` identity needs it.|
|`ENVOY_INTAKE_GITHUB_READ_PROFILE`|Required|Nonblank name of the Cipher profile entry the processor asks its GitHub read grants of.|
|`DISPATCH_URL`|Required|Absolute `http` or `https` URL of Dispatch, whose covered-repositories route the processor reads.|
|`ENVOY_MERGE_WINDOW_APP_ID`|None|The App that posts the merge window's `merge-window` runs, as the listener reads it: trimmed, blank is none, else a whole number above 0 with no leading zero.|

Use one NATS credential mechanism: a seed (direct or file), a service token file, or a Google audience.
With none, the connection carries no credential; this is useful only for a local test server.
The processor's reply inbox prefix is its own, apart from every session's and the receiver's.
With `ENVOY_MERGE_WINDOW_APP_ID` set, the fold marks that App's new `merge-window` runs as the merge window's own, as the listener does (`cistore.WithMergeWindowApp`).
Unset, it marks no run.

## Stores

The provisioning process makes every store before startup: `ENVOY_INTAKE_DELIVERIES` with its durables `envoy-intake-github` and `envoy-intake-slack`, `envoy_intake_bodies`, `envoy_intake_held`, `ENVOY_INTAKE_CI_PENDING` with its durable `envoy-intake-ci-pending`, `envoy_intake_ci_pending_bodies`, `envoy_intake_state`, `envoy_webhook_redelivery` and `envoy_ci_state`.
The processor checks their settings, logs and counts each difference, and refuses to start, naming it, while a store or a durable is absent.
It creates no stream, bucket or durable consumer.
Its only consumers are the ephemeral ordered ones of a key-value watch and of either body store's listing.

## Observations

The metrics port serves:

- `GET /metrics` in Prometheus text format.
- `GET /healthz`: 200 while starting, healthy or degraded; its body is `listenerwire.Health`.
- `GET /readyz`: 503 while starting or degraded, 200 when healthy.

A starting health body names NATS and the stores and durables the processor waits for.
A lost NATS connection degrades readiness with the required gate `nats` failing.
From the first stop signal, the required `accepting` gate fails.
The admin port (`ENVOY_INTAKE_ADMIN_LISTEN`) is read and checked here; its server is the admin task's.

|Metric|Labels|
|---|---|
|`envoy_intake_processed_total`|`route`, `outcome` (`processed`, `malformed`, `held`, `body_absent`)|
|`envoy_intake_held_deliveries`|`route`, `reason`|
|`envoy_intake_held_retry_lag_seconds`|`route`|
|`envoy_intake_late_copies_total`|`hook`|
|`envoy_intake_store_full_refusals_total`|`store`|
|`envoy_intake_ci_gaps_total`|`hook`, `reason`|
|`envoy_intake_ci_published_total`|`kind`|
|`envoy_intake_ci_pending_copies`|none|
|`envoy_intake_store_differences_total`|`store`, `setting`|
|`envoy_ci_legacy_records_held`|none; the listener's name|

All logs are JSON through `slog`, including dependency logs bridged from the standard logger.
Each run writes `intake processor started` once its metrics port listens, `intake processor ready` once it runs, and `intake processor stopped` after a successful drain.
A refused or failed publish writes the listener's words (`github publish refused`, `github publish failed`, `github ci record refused`, `github ci suite record refused`, `slack publish refused`, `slack publish failed`) at ERROR the first time for a delivery and at WARN after.
A body that does not decode writes `intake delivery malformed`; a full store writes `intake store full` once; a held backlog past a minute writes `held retry late`.
A refused setting writes `processor settings refused`, a failed start `processor start failed`, and a drain past its limit `processor stop failed`.

## Shutdown

The program registers its signal context before boot.
The first SIGINT or SIGTERM degrades readiness at once.
The processor then stops pulling from its three durables, processes each delivery and pending copy in hand to its acknowledgement, stops its summary loop and the fold's watch, gives up its leases, and drains NATS.
A delivery it has not acknowledged by the limit comes back after its durable's thirty-second wait.
The whole drain is bounded by thirty seconds (`processor.DrainLimit`) through `serviceboot.Run`.
A successful drain exits zero; a deadline or drain error exits nonzero without another wait.
A second signal during boot or drain restores the operating system's immediate termination behavior.
Give the deployment at least thirty-five seconds of termination grace.
