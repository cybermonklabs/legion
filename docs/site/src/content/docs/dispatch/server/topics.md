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
The outbox publishes each once, on `notifications.dispatch.record.<PROJECT>.<KEY>.<type>` (`contracts.DispatchRecordSubject`) for a public project and on `private.<PROJECT>.notifications.dispatch.record.<PROJECT>.<KEY>.<type>` (`contracts.PrivateSubject`) for a private one, with `issue_key` and `project` in the event and `seq` 0.
The issue the payload names gives the project and its visibility (`readBatchSQL`'s joins in `internal/dispatch/outbox/batch_read.go`); a record whose issue is gone has no destination and is settled unpublished, as every row with no owner is.

