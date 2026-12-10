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

The processor reads only these twenty-one rows.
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
|`AGENT_SECRETS_MACHINE_IDENTITY`|Required|An identity the Cipher client proves, with the rows it needs: the processor's identity at the broker's token exchange, which it trades for its Dispatch credential.|
|`AGENT_SECRETS_MACHINE_TOKEN_FILE`|Unset|Nonblank path of the pod's projected token for the broker's exchange audience (`BROKER_EXCHANGE_K8S_AUDIENCE`), which the `kubernetes` identity trades; that identity needs it.|
|`AGENT_SECRETS_MACHINE_AUDIENCE`|Unset|Nonblank audience; the `metadata` identity needs it.|
|`ENVOY_INTAKE_GITHUB_READ_PROFILE`|Required|Nonblank name of the Cipher profile entry the processor asks its GitHub read grants of.|
|`DISPATCH_URL`|Required|Absolute `http` or `https` URL of Dispatch, whose covered-repositories route the processor reads.|
|`ENVOY_MERGE_WINDOW_APP_ID`|None|The App that posts the merge window's `merge-window` runs, as the listener reads it: trimmed, blank is none, else a whole number above 0 with no leading zero.|
|`AGENT_SECRETS_POD_TOKEN_FILE`|Required|Readable file holding the pod's nonblank projected token for the broker's pod audience (`BROKER_K8S_OIDC_AUDIENCE`), which the processor enrolls and renews its enrollment with. A missing, unreadable or blank file stops startup, naming the setting and never the file's contents.|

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

## Hooks and the sweep

The processor refuses to start on a hook list that names a kind of hook it has no sweep for, which at this head is every kind but an App's webhook, or more than one App, naming the extra entry (`sweep.Plan`).
It looks up each stored GitHub delivery's `X-GitHub-Hook-ID`, which the receiver stores with the delivery, on the list.
A delivery whose hook is not on the list writes `intake delivery from an unlisted hook` at ERROR, with `hook`, `delivery` (the sender's id) and `event`, and counts once in `envoy_intake_unlisted_hook_deliveries_total{hook}`; it is processed as any other.

Once the hand-over lets it (`internal/intake/handover`: the stopped marker in `envoy_webhook_redelivery`, then the record `handover.taken` in `envoy_intake_state`), the processor runs the sweep of its App's webhook (`internal/intake/sweep`).
The sweep calls GitHub only through the transport the processor is given, Cipher's proxy under the App's profile entry, and only `GET /app/hook/deliveries` and `POST /app/hook/deliveries/<id>/attempts`.
A processor given no such transport sweeps no hook, and writes `intake sweep: no GitHub transport, so no hook of the hook list is swept` at WARN as it starts.
One process at a time runs the sweep, under the lease `lease.sweep.app.<webhook id>` of `envoy_intake_state`, with a one-minute term.
A pass every two minutes lists the App's deliveries and asks GitHub again for each failed one that is due, until GitHub records an OK attempt for it or three days have passed since its first failed attempt.
The next request for a delivery is due nine tenths of 2, 4, 8, 16 and 32 minutes after the one before, then of 60 minutes each time; every answer but a 202 and a rate limit is a refusal, asked again on the same schedule.
The processor sends at most one sweep request a second, counting listing GETs and redelivery POSTs together.
With at most ten requests a second from the reads and two from the reconcile, all three callers together send at most thirteen, including at the start of a sweep.
The sweep keeps its records, their index and its cursor in `envoy_webhook_redelivery` in the format Dispatch's sweep keeps them, written through the processor's marked handle, and writes no Dispatch table.
A 429, a 403 that names a rate limit, a Retry-After, or an answer that leaves no request before `X-RateLimit-Reset` holds `backoff.app` of `envoy_intake_state`, `{"until": <time>}`, which every caller of the App's token reads before it calls GitHub.

Each pass under the lease writes one `intake sweep pass` line at INFO with these fields:

|Field|Value|
|---|---|
|`hook`|The App's webhook id.|
|`started_at`|When the pass started, RFC 3339 with nanoseconds.|
|`since`|How far back the listing read; absent for a pass with no cursor, which reads every page GitHub keeps.|
|`listed`|The failed attempts the listing returned.|
|`asked`|Each delivery asked for again: `id` (the attempt's), `guid` (the sender's id) and `next_attempt_at`, the time its record said it was due, absent for its first request.|
|`refused`|Each redelivery request refused: `id`, `guid`, GitHub's `status` and, for a refusal of Cipher's proxy, its `code` (`APP_TOKEN_REFUSED` at this head).|
|`left`|Each delivery left for a later pass: `id`, `guid` and `due_at`, that pass's due time.|
|`gave_up`|How many deliveries the pass gave up.|
|`complete`|Whether the pass decided every delivery owed; only a complete pass moves the cursor.|
|`wait_until`|Present when a rate limit or `backoff.app` held the pass: when the sweep may call GitHub again.|
|`error`|Present when the pass failed.|

Each delivery given up at three days writes one `intake gave up` line at ERROR, with `hook`, `sender_id`, `delivered_at` (its first failed attempt), `delivery_id`, `event`, `action`, `requests` and `reason`.
Each refused redelivery request writes `intake sweep redelivery refused` at ERROR, with `hook`, `sender_id`, `delivery_id`, `status`, `code`, `next_attempt_at` and GitHub's `message` or the call's `error`.
A rate limit writes `intake sweep rate-limited by GitHub` at WARN, with `method`, `path`, `status`, `until` and `message`.

## Observations

The metrics port serves:

- `GET /metrics` in Prometheus text format.
- `GET /healthz`: 200 while starting, healthy or degraded; its body is `listenerwire.Health`.
- `GET /readyz`: 503 while starting or degraded, 200 when healthy.

A starting health body names NATS and the stores and durables the processor waits for.
A lost NATS connection degrades readiness with the required gate `nats` failing.
From the first stop signal, the required `accepting` gate fails.
The admin port listens on loopback alone, with no Service publishing it.
See [Admin requests](#admin-requests) for access and the three requests.

|Metric|Labels|
|---|---|
|`envoy_intake_processed_total`|`route`, `outcome` (`processed`, `malformed`, `held`, `body_absent`)|
|`envoy_intake_held_deliveries`|`route`, `reason`|
|`envoy_intake_held_retry_lag_seconds`|`route`|
|`envoy_intake_late_copies_total`|`hook`|
|`envoy_intake_unlisted_hook_deliveries_total`|`hook`|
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

## Admin requests

Reach the processor's pod without a GitHub credential of your own:

```sh
kubectl -n envoy port-forward pod/<processor-pod> 9091:9091
```

The default address inside the pod is `127.0.0.1:9091`.
`ENVOY_INTAKE_ADMIN_LISTEN` accepts only a loopback address.
The port closes at shutdown before the processor drains.

- `GET http://127.0.0.1:9091/admin/held` returns every held record as a JSON array.
  Each record has `delivery` (including `Route` and `SenderID`), `reason`, `tries` and `next_try`.
  It uses the processor's complete leader-answered listing, with no consumer, and never lists the reclaim fence.
- `GET http://127.0.0.1:9091/admin/hooks/<webhook-id>/deliveries?per_page=100&cursor=<cursor>` requests one page through Cipher under that listed hook's profile entry, using the processor's own pod enrollment.
  Omit `cursor` for the first page.
  The status, body bytes (including `repository_id`) and `Link` header are GitHub's unchanged answer.
  Follow the next link's `cursor` and `per_page` through this same admin route.
  An unlisted webhook id gets 404; an unavailable grant gets 503.
  The processor never follows a redirect or fetches a second page for this request.
- `POST http://127.0.0.1:9091/admin/fault`, with JSON `{"repository":"<owner>/<repo>","sha":"<full-head-sha>"}`, arms one planted crash.
  Success is 204; a refused target is 403.
  The repository must be on `ENVOY_INTAKE_FAULT_REPOSITORIES`, and must not be named by a readable `envoy_private_projects` entry.
  Until that bucket has a deployed writer, its provisional values may be repository arrays or objects with a `repositories` array.
  Repository matching is case-insensitive.
  An absent or inaccessible bucket names no private project; the explicit allow-list is still required.
  No setting arms the fault, and every process starts unarmed.
  The next successful settlement publication of that repository and SHA exits with code 3 before its mark.
  Another repository or SHA neither fires nor disarms it.

Cipher enrollment and renewal run independently of receipt processing.
The enrollment and each renewal present the token `AGENT_SECRETS_POD_TOKEN_FILE` names, read again before each, as the kubelet rewrites it in place.
The Dispatch credential trades the other token, the one `AGENT_SECRETS_MACHINE_TOKEN_FILE` names: the broker refuses one token at both audiences.
Until enrollment and the App grant are served, the hook listing answers 503.
The enrollment key stays in memory, not on disk.
A container restart in the same pod creates a new key; the broker can refuse it with `ALREADY_ENROLLED` until the old enrollment's lease expires.
Held-record listing and stored-delivery processing remain available during that wait.

## Shutdown

The program registers its signal context before boot.
The first SIGINT or SIGTERM degrades readiness at once.
The processor then stops pulling from its three durables, processes each delivery and pending copy in hand to its acknowledgement, stops its summary loop and the fold's watch, gives up its leases, and drains NATS.
A delivery it has not acknowledged by the limit comes back after its durable's thirty-second wait.
The whole drain is bounded by thirty seconds (`processor.DrainLimit`) through `serviceboot.Run`.
A successful drain exits zero; a deadline or drain error exits nonzero without another wait.
A second signal during boot or drain restores the operating system's immediate termination behavior.
Give the deployment at least thirty-five seconds of termination grace.
