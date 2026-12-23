---
title: Dispatch topics
---
## Dispatch topics

Document events publish retained envelopes on `notifications.dispatch.document.<PROJECT>.<slug>.<type>`.
From `packages/envoy`, run `go run ./cmd/natstail -subject 'notifications.dispatch.document.>' -count 1` to print one matching envelope from the NATS servers `NATS_URLS` lists, or, where it is unset, the `envoy.natsUrls` configured in `envoy.json`.
`natstail` owns nothing on the bus - it neither creates nor updates `ENVOY_NOTIFICATIONS` - and refuses a NATS server that is not this machine's:
prefix the command with `ENVOY_ALLOW_REMOTE_NATS=1` where those servers include a shared one, as an agent devbox's `envoy.json` does.
It connects as the NATS user its environment names, as `bus.Connect` reads it (`natscred.FromEnvironment`): an nkey user's seed or a service's platform token, each in a variable that `packages/envoy/natscred/environment.go` names.
A service variable set beside any other of those variables is an error before any dial.
It never reads `envoy.natsSeed`, so a run against a NATS that requires a user sets one of those variables too, such as `NATS_NKEY_SEED_FILE`.

A Legion run's records, `step.recorded` and `plan.recorded`, are rows of `events` that no issue owns, and the outbox publishes each once on `notifications.dispatch.record.<PROJECT>.<KEY>.<type>` (`contracts.DispatchRecordSubject`), with `issue_key` and `project` in the event and `seq` 0, by the issue the payload names (`readBatchSQL`'s join in `internal/dispatch/outbox/batch_read.go`); a record whose issue is gone has no destination and is settled unpublished, as every row with no owner is.

