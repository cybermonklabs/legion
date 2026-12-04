---
title: GitHub webhook redelivery
parent: dispatch-platform
depends_on: [envoy-listener, dispatch-github, dispatch-duty]
paths: [packages/envoy/internal/dispatch/redeliver]
---
The sweep asks GitHub to redeliver the App webhook's failed deliveries, which GitHub never redelivers itself.
At start and then about every two minutes, it lists the webhook's failed attempts as the App (`dispatch-github`) under the `webhook-redelivery` lease.
Each wait is at most two minutes, drawn afresh between nine tenths and the full interval (`duty.JitteredWithin`); the lease permits one pass across processes per period of nine tenths of the interval (`duty.Exclusive`, `duty.LeasePeriod`).
It judges each delivery by its GUID and requests a redelivery of each the listener answered 5xx or GitHub could not complete.
It doubles the backoff (2, 4, 8, 16, 32, then 60 minutes), with the next request due nine tenths of its backoff after the sweep that made the previous one, until GitHub records an `OK` attempt or 72 hours have passed since the first failed attempt the sweep saw.
The cursor, each delivery's record and open index entry, and the marker that says every open record has an entry are stored in the JetStream KV bucket `envoy_webhook_redelivery`, reached through the listener's bus client (`envoy-listener`).
The index key is `pending.<YYYYMMDD>.<HH>.<MM>.<GUID>` by the minute the delivery next needs a sweep; the rate-limit backoff lives in Postgres (`github_rate_limits`, scope `redelivery`).
The running sweep reads the deliveries due in its window from the index rather than reading every record, and lists the last hour and six minutes (`maxBackoff` plus three intervals), so a delivery coming due still sees the answer to its last request.
The sweep shows a delivery's GUID, event and action, keys that hold a GUID, and bucket errors that quote those keys as `githubapp.ShownBody` handles GitHub's text: whole up to 512 runes, and beyond that the first 512 and the size.
If a GUID is outside NATS's key alphabet, holds a space or an empty token, or makes its index key exceed the write bound (`bus.KeyValue.RefusesWrite`), each sweep that lists it skips that delivery and logs `webhook redelivery left out a delivery whose GUID the bucket cannot key`.
`envoy-dispatch redeliver-webhooks` runs the same sweep over a chosen window, reading every record in the bucket rather than the index.
