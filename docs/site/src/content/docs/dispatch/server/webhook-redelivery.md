---
title: Webhook redelivery
---
## Webhook redelivery

GitHub does not redeliver a failed webhook delivery by itself.
Its endpoints that list an App webhook's deliveries and redeliver one accept only the App's JWT, so Dispatch runs the redelivery sweep where it has NATS and the App's private key.
The App delivers to the Envoy listener's `/webhook/github`.
A redelivery carries the original `X-GitHub-Delivery`, and the listener makes the JetStream message id of the delivery's envelope from it.
So redelivering a delivery adds no second copy of an envelope that reached `ENVOY_NOTIFICATIONS` within the stream's duplicate window, but for a CI reference or receipt whose webhook secret has changed since.
For each CI delivery attempt, the listener stores a receipt before publishing the copy and records the exact sequence after the broker acknowledges it.
Neither receipt uses `Nats-Msg-Id`, and Dispatch keeps the copy's accepted position across redeliveries.
See [CI repair](/legion/dispatch/server/ci-repair/) for the evidence a repair needs.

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
While it owes older pages, the server's sweeps take turns between the newest attempts and those pages, so that neither takes the whole listing budget sweep after sweep.
A page whose next link has no readable cursor is an error, so that a listing that was cut short does not pass for a whole one.
Dispatch's redelivery sweep stops asking for a failed delivery 72 hours after the first failed attempt it saw for it, since GitHub.com keeps a delivery 72 hours (GitHub Enterprise Server keeps one 7 days), or when GitHub answers the redelivery request 404 (it no longer has the delivery).
The redelivery bucket drops a record 72 hours after its last write, because GitHub.com no longer has the delivery by then.
Each process sends its redelivery requests a second apart, as GitHub asks of a large number of POSTs.
Rate-limited answers set a wait of the sweep's own, under a scope of its own in `github_rate_limits`, so that token mints and installation lookups wait only as long as GitHub asked.
Both waits end by the database's clock, so that processes whose own clocks differ agree on when a wait ends.

Use the operator command to ask for the failed deliveries of a window that you choose.
One run asks for a limited number: `complete=false` in its summary line means that it did not finish.
Run it again after `rate_limited_until` where the line gives one, or after the `until` of the budget warning where it says `budget_stop=true`.
The summary line goes to standard output, and the budget warning, as each line that the run logs, to standard error.
A dry run starts over each time.
A run with `--since` reads its window from the newest attempt before the older part that it owes: if it stops on the App's budget each time, give a `--since` that reaches back only to the last run's start.
It also considers each delivery whose record is still open, even one from before the window:

```bash
envoy-dispatch redeliver-webhooks --since 72h --dry-run   # list what would be redelivered
envoy-dispatch redeliver-webhooks --since 72h             # redeliver under the sweep's rules
```

To work through a backlog with a process of its own, run the server's own passes until one is complete:

```bash
envoy-dispatch redeliver-webhooks --continuous
```

It takes no other flag, keeps its state where the server's sweep does, and goes on where that sweep stopped.
It holds the sweep's lease from its first pass to its last, so no server sweeps meanwhile, and while a server holds the lease it tries again every five seconds.
Before each request to GitHub it checks that it still holds the lease, and after a loss it asks for nothing until it has the lease again.
It writes the same line for each pass as the server does, exits 0 after the first complete pass that leaves no claim running, and exits 1 when it is stopped or its NATS connection is closed for good; the next run or the server's sweep then goes on.

A dry run asks for no redelivery, but it is not read-only.
It opens the redelivery bucket, which can create the bucket or raise its copies, and it records a rate limit that GitHub answers its listing with.
Where the command's credentials name no App ID (`DISPATCH_APP_ID` where `DISPATCH_APP_CLIENT_ID` is set, else `app.json`), that limit also holds the server's own App calls.
With `--continuous` it always does, as the limits of the server's sweep do.

Run the command with the server's App credentials, NATS settings, `DATABASE_URL` and, where the server sets them, `DISPATCH_REDELIVERY_HOOK` and `DISPATCH_GITHUB_API_BASE`: without its hook, the command leaves the server's records out and works on, and closes, those of an App whose sweep has no hook.
It migrates nothing, so its release must have migrated that database first.
Give it the server's `ENVOY_NATS_REPLICAS`, because opening the bucket never lowers its copies: a bucket that the command raises above that value stays there, and one that it creates below that value stays below until a sweep or a run with that value opens it.
In the Dispatch container, run it with `ENVOY_ALLOW_REMOTE_NATS=1`, because it otherwise refuses a NATS server on another machine.
It never uses `envoy.natsSeed`, so a run against a NATS that requires a credential needs `NATS_SERVICE_TOKEN_FILE`, `NATS_SERVICE_GOOGLE_AUDIENCE`, `NATS_NKEY_SEED_FILE` or `NATS_NKEY_SEED`, or a credential in its server URL.
