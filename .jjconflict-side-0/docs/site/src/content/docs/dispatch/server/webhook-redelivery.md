---
title: Webhook redelivery
---
## Webhook redelivery

GitHub does not redeliver a webhook delivery that failed.
When NATS is configured and the App's private key (`DISPATCH_APP_PEM_B64`) is present, Dispatch redelivers them itself, following GitHub's documented approach.
GitHub's endpoints that list an App webhook's deliveries and redeliver one accept only an App JWT, which is why Dispatch runs this.
The webhook the App delivers to is the Envoy listener's `/webhook/github`.
A redelivery carries the original `X-GitHub-Delivery`, and the listener publishes GitHub envelopes under a JetStream MsgId of it.
So redelivering a delivery that did reach the stream adds nothing to the stream.

Dispatch's redelivery sweep stops asking for a failed delivery 72 hours after the first failed attempt it saw for it, since GitHub keeps a delivery 72 hours, or when GitHub answers the redelivery request 404 (it no longer has the delivery).
Redelivery requests go a second apart, as GitHub asks of a large number of POSTs.

The operator command runs the same sweep over a chosen window.
It does not move the running sweep's cursor.
`--dry-run` lists every failed delivery and what the sweep would do with it, and requests and writes nothing of its own but the open of the redelivery bucket below;
a rate limit GitHub answers its listing with is recorded for every process, as any process's is:

```bash
envoy-dispatch redeliver-webhooks --since 72h --dry-run   # list what would be redelivered
envoy-dispatch redeliver-webhooks --since 72h             # redeliver under the sweep's rules
```

It reads the same App credentials and NATS configuration as the server, and opens the database `DATABASE_URL` names for the rate limits every process shares;
it migrates nothing, so it runs against a database the server of its release has already migrated.
Run the command with the server's `ENVOY_NATS_REPLICAS`, the copies each of them opens the redelivery bucket at: no open lowers a bucket's copies, so a bucket the command raises above that value stays there, and a bucket it creates below that value stays below until the server's sweep opens it.
Run inside the Dispatch container it reaches that deployment's NATS with `ENVOY_ALLOW_REMOTE_NATS=1 envoy-dispatch redeliver-webhooks …`.
It connects with the NATS credential its environment names: the service token `NATS_SERVICE_TOKEN_FILE` names, a token minted for the audience `NATS_SERVICE_GOOGLE_AUDIENCE` names, or the nkey user `NATS_NKEY_SEED_FILE` (or `NATS_NKEY_SEED`) names.
It never uses `envoy.natsSeed`, whether that holds a seed or a `!` command, so a run against a NATS that requires a credential needs one of these set.

