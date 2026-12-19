---
title: Dispatch topics
---
## Dispatch topics

Document events publish retained envelopes on `notifications.dispatch.document.<PROJECT>.<slug>.<type>`.
From `packages/envoy`, run `go run ./cmd/natstail -subject 'notifications.dispatch.document.>' -count 1` to print one matching envelope from the `envoy.natsUrls` configured in `envoy.json`.
`natstail` owns nothing on the bus - it neither creates nor updates `ENVOY_NOTIFICATIONS` - and refuses a NATS server that is not this machine's:
prefix the command with `ENVOY_ALLOW_REMOTE_NATS=1` where `envoy.json` names a shared server, as an agent devbox's does.
It connects as the nkey user `NATS_NKEY_SEED_FILE` (or `NATS_NKEY_SEED`) names, never `envoy.natsSeed`, so a run against a NATS that requires a user sets `NATS_NKEY_SEED_FILE` too.

### Reference-change owner marks

An issue target in an event's `references_changed` has the shape `{kind: "issue", id, issue_key?}`, with `issue_key` equal to `id` only as the owner's mark below.
A changed target that is an issue's own content (a document of the issue or a block of it, an ask of it or a part of it, a comment, a message, or a block of one) also names that issue, as a target of kind `issue`, once and after the other targets, unless the write names that issue already; a comment, a message and their blocks still name no target of their own.
Such an issue carries the owner's mark, `issue_key` equal to its own `id`: its count and its references read moved, and its own Referenced by panel (`GET /api/v1/references?to=dispatch://<key>`), which lists only the edges into the issue itself, did not, so the dashboard leaves that panel alone.
An issue the write names itself carries no mark, whether or not its content changed too, and where one part of a write names an issue directly and another only as an owner (an ask's question and its options, an issue's spec and its blockers), the event names it directly.

