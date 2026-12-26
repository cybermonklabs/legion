---
title: Dispatch topics
---
## Dispatch topics

Document events publish retained envelopes on `notifications.dispatch.document.<PROJECT>.<slug>.<type>`.
From `packages/envoy`, run `go run ./cmd/natstail -subject 'notifications.dispatch.document.>' -count 1` to print one matching envelope from the `envoy.natsUrls` configured in `envoy.json`.
`natstail` owns nothing on the bus - it neither creates nor updates `ENVOY_NOTIFICATIONS` - and refuses a NATS server that is not this machine's:
prefix the command with `ENVOY_ALLOW_REMOTE_NATS=1` where `envoy.json` names a shared server, as an agent devbox's does.
It connects as the nkey user `NATS_NKEY_SEED_FILE` (or `NATS_NKEY_SEED`) names, never `envoy.natsSeed`, so a run against a NATS that requires a user sets `NATS_NKEY_SEED_FILE` too.

A Legion run's records, `step.recorded` and `plan.recorded`, are rows of `events` that no issue owns.
The outbox publishes each record on `notifications.dispatch.record.<PROJECT>.<KEY>.<type>` for a public project, or `private.<PROJECT>.notifications.dispatch.record.<PROJECT>.<KEY>.<type>` for a private project.
It selects visibility from the stored project of the issue the payload names (`readBatchSQL`'s join in `internal/dispatch/outbox/batch_read.go`), and carries `issue_key`, `project` and `seq` 0 in the event.
A record whose issue is gone has no destination and is settled unpublished, as every row with no owner is.

