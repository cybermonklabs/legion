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
While it owes older pages, the listener's sweeps take turns between the newest attempts and those pages, so that neither takes the whole listing budget sweep after sweep.
A page whose next link has no readable cursor is an error, so that a listing that was cut short does not pass for a whole one.
The sweep stops asking for a failed delivery 72 hours after the first failed attempt it saw, or when GitHub answers the redelivery request with 404.
The redelivery bucket drops a record 72 hours after its last write, because GitHub.com no longer has the delivery by then.
Each process sends its redelivery requests a second apart, as GitHub asks of a large number of POSTs.
A rate limit stops the listener's sweep and records a hold in the JetStream key-value bucket `envoy_webhook_redelivery`.
Dispatch carries the hold between that bucket and `github_rate_limits` so that the sweep continues to honor it after a handoff or rollback.

### Manual sweeps

Run the command with the listener's webhook redelivery settings, `NATS_URLS`, NATS credentials and `ENVOY_NATS_REPLICAS`.
`ENVOY_WEBHOOK_REDELIVERY_HOOK` selects the hook whose records the command reads and, during a live sweep, updates.
An unset hook selects the App's default hook.

```bash
envoy-listener redeliver-webhooks --since 72h --dry-run   # preview what would be redelivered
envoy-listener redeliver-webhooks --since 72h             # request redeliveries under the sweep's rules
```

The command lists attempts in the requested window and considers records for the selected hook that are still open, including those from before the window.
One run asks for a limited number of redeliveries.
`complete=false` means work remains.
Run it again after `rate_limited_until` when the summary gives one, or after the `until` in the budget warning when `budget_stop=true`.
The manual sweep keeps its listing progress separate from the listener's automatic sweep.

A dry run sends no redelivery requests and writes no sweep records.
Each page it lists uses one request from the App's GitHub REST budget.
It can persist a rate-limit hold from the listing.
It also opens the redelivery bucket, which can create it or raise its replica count to `ENVOY_NATS_REPLICAS`.
Opening the bucket never lowers its replica count.
