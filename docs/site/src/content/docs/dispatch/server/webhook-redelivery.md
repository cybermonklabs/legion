---
title: Webhook redelivery
---
## Webhook redelivery

GitHub does not redeliver a failed webhook delivery by itself.
The Envoy listener runs the sweep after the Dispatch handoff.
The listener uses the App's private key for the GitHub endpoints that list and redeliver App webhook deliveries.
Set `ENVOY_WEBHOOK_REDELIVERY_HOOK` on the listener and `DISPATCH_REDELIVERY_HOOK` on Dispatch to the same value so the sweep can read its gate.
Use `envoy-dispatch redelivery-handoff --read` to inspect the lease, fence, gate and rate-limit holds without changing state.

The App delivers to the Envoy listener's `/webhook/github`.
A redelivery carries the original `X-GitHub-Delivery`, which the listener uses for the JetStream message ID.
JetStream suppresses another copy of an envelope that reached `ENVOY_NOTIFICATIONS` within the stream's duplicate window.
CI references and receipts also use the webhook secret in their message IDs, so a secret change can produce a distinct message.

A delivery that the listener refused with a 4xx is asked for again too, because what the listener cannot take now it may take later.
If no attempt is `OK`, the next request becomes due after nine tenths of an interval that doubles from 2 minutes up to 60 minutes, or sooner for a `pull_request` or a `workflow_run` near the end of its 72 hours.
The sweep skips a delivery whose GUID the bucket cannot hold as a key, because an error there would fail every sweep for as long as GitHub lists the delivery.
A delivery that waits for its next request can have left the part of the listing that a sweep reads, so the sweep reads its own index of due deliveries too.
While it owes older pages, the server's sweeps take turns between the newest attempts and those pages, so that neither takes the whole listing budget sweep after sweep.
A page whose next link has no readable cursor is an error, so that a listing that was cut short does not pass for a whole one.
The sweep stops asking for a failed delivery 72 hours after the first failed attempt it saw, or when GitHub answers the redelivery request with 404.
The redelivery bucket drops a record 72 hours after its last write, because GitHub.com no longer has the delivery by then.
Each process sends its redelivery requests a second apart, as GitHub asks of a large number of POSTs.
A rate limit stops the listener's sweep and records a hold in the JetStream key-value bucket `envoy_webhook_redelivery`.
Dispatch carries the hold between that bucket and `github_rate_limits` so that the sweep continues to honor it after a handoff or rollback.

### Manual sweeps on older Dispatch images

On an older Dispatch image that provides `redeliver-webhooks`, use the command to ask for the failed deliveries of a window you choose.
One run asks for a limited number: `complete=false` in its summary line means that it did not finish.
Run it again after `rate_limited_until` where the line gives one, or after the `until` of the budget warning where it says `budget_stop=true`.
A dry run starts over each time.
A run with `--since` reads its window from the newest attempt before the older part that it owes: if it stops on the App's budget each time, give a `--since` that reaches back only to the last run's start.
It also considers each delivery whose record is still open, even one from before the window:

```bash
envoy-dispatch redeliver-webhooks --since 72h --dry-run   # list what would be redelivered
envoy-dispatch redeliver-webhooks --since 72h             # redeliver under the sweep's rules
```

A dry run asks for no redelivery, but it is not read-only.
It opens the redelivery bucket, which can create the bucket or raise its copies, and it records a rate limit that GitHub answers its listing with.
Where the command's credentials name no App ID (`DISPATCH_APP_ID` where `DISPATCH_APP_CLIENT_ID` is set, else `app.json`), that limit also holds the server's own App calls.

Run the command with the server's App credentials, NATS settings, `DATABASE_URL` and, where the server sets them, `DISPATCH_REDELIVERY_HOOK` and `DISPATCH_GITHUB_API_BASE`: without its hook, the command leaves the server's records out and works on, and closes, those of an App whose sweep has no hook.
It migrates nothing, so its release must have migrated that database first.
Give it the server's `ENVOY_NATS_REPLICAS`, because opening the bucket never lowers its copies: a bucket that the command raises above that value stays there, and one that it creates below that value stays below until a sweep or a run with that value opens it.
In the Dispatch container, run it with `ENVOY_ALLOW_REMOTE_NATS=1`, because it otherwise refuses a NATS server on another machine.
It never uses `envoy.natsSeed`, so a run against a NATS that requires a credential needs `NATS_SERVICE_TOKEN_FILE`, `NATS_SERVICE_GOOGLE_AUDIENCE`, `NATS_NKEY_SEED_FILE` or `NATS_NKEY_SEED`, or a credential in its server URL.
