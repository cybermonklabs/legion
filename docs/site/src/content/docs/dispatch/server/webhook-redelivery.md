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
If no attempt is `OK`, the next request becomes due after nine tenths of an interval that doubles from 2 minutes up to 60 minutes.
The interval doubles up to 12 hours while the listener's last answer is a 422, because the listener then refuses the delivery's content and a repeat seldom helps.
Near the end of its 72 hours a delivery becomes due sooner, unless it is a CI result (`check_run`, `check_suite` or `workflow_job`) whose last answer was not a 422.

A sweep asks for due deliveries in this order:

1. Every event that is not a CI result, because nothing else brings back what such an event changes.

2. The CI results.

3. Every delivery whose last answer was a 422, whatever its event.

In each group, a delivery that no sweep has asked for comes before one that a sweep has.
Among equals, the oldest comes first.
CI results that no sweep has asked for are the exception: those with 24 hours or less left come first, the oldest first, and then the others, the newest first, so that a backlog does not hold back the result of a job that just ended.

One pass sends at most 300 requests.
If a request is still due then, the next pass starts at once, and otherwise after about two minutes.
When a pass finds its NATS connection down, it waits for the next one, for at most two minutes in all, and then goes on.
A pass that gives up keeps what it has done, and the next pass takes up the rest.
The line `webhook redelivery sweep` that ends a pass gives the number of due and expired deliveries of each group, in `due_events`, `due_ci_results`, `due_answered_422` and the three `expired_` attributes beside them.
Its `open_answered_422` is the number of open deliveries whose last answer was a 422 at `open_answered_422_at`, when the same process last read every record.

Two lines at ERROR warn of deliveries that do not come back.
After either one, follow [An outage nobody planned](/legion/dispatch/server/ci-lane/#an-outage-nobody-planned).

- `webhook redelivery cannot bring every delivery back in time`: the pass left due deliveries unsent, and some of them will be lost.
  `open` is the number of open deliveries that the pass knew and did not ask for, and `time_needed` is the time that they take.
  At least `lost_at_least` of them reach the end of their 72 hours before their turn, the first at `first_loss_at`.
  A backlog that is only slow writes no such line.
  A pass reads at most 10,000 failures, so in a long outage the numbers grow from pass to pass.

- `webhook redelivery has not finished a pass`: when this pass started, the last finished one had ended at least 2 hours before, at `last_finished_at`.
  Each further pass writes the line again until one finishes.
  A pass is finished when it has judged what it leaves unsent, also when it sent only a part, so a pass with `complete=false` can be a finished one.
  A pass that ends in an error or in its listing is not finished.
  Where no time of a finished pass can be read, the line has `first_pass_at` instead, the start of the process's first pass, and the 2 hours count from there.

For the first line, one delivery takes as long as in the newest pass that sent all the requests it may: the time of that whole pass, its listing and pauses included, divided by its requests.
Before the first such pass of a process it is 1.6 seconds.
After a pass that stopped at a limit of GitHub, or at the share of the App's budget that the sweep leaves to other calls, the time counts from the end of that limit, and at the earliest from one minute after the pass.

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

Run the command with the listener's webhook redelivery settings, its webhook listener NATS credentials, and `ENVOY_NATS_REPLICAS`.
Set `NATS_URLS` to choose the NATS servers, or leave it unset to read `envoy.natsUrls` from `${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json`.
`ENVOY_WEBHOOK_REDELIVERY_HOOK` selects the hook whose records the command reads and, during a live sweep, updates.
An unset hook selects the App's default hook.

```bash
envoy-listener redeliver-webhooks --since 72h --dry-run   # preview what would be redelivered
envoy-listener redeliver-webhooks --since 72h             # request redeliveries under the sweep's rules
```

The manual sweep keeps its listing progress separate from the listener's automatic sweep.
It lists attempts in the requested window and considers the selected hook's open records, including records from before the window.
Dispatch checks the App's rate holds before the command sends GitHub requests, including in a dry run.
`complete=false` means work remains.
Run it again after `rate_limited_until` when the summary gives one, or after the `until` in the budget warning when `budget_stop=true`.

To work through a backlog from the automatic sweep's saved position, run:

```bash
envoy-listener redeliver-webhooks --continuous
```

The command takes the hook's sweep lease and keeps it between passes.
It shares the automatic sweep's cursor and rate holds.
It exits successfully after a complete pass that leaves no request claim running.

A dry run sends no redelivery requests and writes no sweep records.
Each page it lists uses one request from the App's GitHub REST budget.
It can persist a rate-limit hold from the listing.
It also opens the redelivery bucket, which can create it or raise its replica count to `ENVOY_NATS_REPLICAS`.
Opening the bucket never lowers its replica count.
