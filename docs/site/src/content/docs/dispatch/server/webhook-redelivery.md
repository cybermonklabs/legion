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

A delivery whose newest attempt the listener answered `400` or `422` is asked for again on a slow schedule.
A `422` is a refusal for a state or a setting that can change, as a CI record past its bound or an envelope past what NATS takes.
A `400` from this listener is a refusal of a delivery that it received whole, which it refuses again on each redelivery: a CI lane delivery whose `X-GitHub-Delivery` is no GUID or whose body holds no object of its event, a delivery without GitHub's headers, a complete body that is not JSON, or an envelope that fails validation.
But a listener of an older build, or a proxy in front of the listener, answers `400` to a body that it did not receive whole, which a redelivery can get through, and GitHub records nothing that tells the two apart, so the sweep closes no delivery on a `400`.
This listener answers `408` to a body that it does not receive whole: the connection ended or reset, the body was shorter than its `Content-Length`, or the read passed its deadline.
The sweep asks for such a delivery again on the backoff below, where GitHub recorded the `408`; where GitHub's own connection broke, GitHub records no status code, and neither listing returns the attempt.
A delivery whose newest attempt was answered `400` or `422` is asked for again an hour after that attempt at the soonest; after each request the wait is an hour that doubles with each request, up to 24 hours.
A `pull_request` or a `workflow_run` near the end of its 72 hours is asked for sooner than that wait, but still no sooner than an hour after its newest `400` or `422` attempt.
A sweep sends at most 2 such requests, `400` and `422` together, and a delivery that this cap leaves waits another hour.
So these refusals cost at most 2 requests a sweep, which is at most 68 an hour at the shortest wait between sweeps.
A delivery that the listener refused with another 4xx is asked for again, because what the listener cannot take now it may take later.
If no attempt is `OK`, the next request becomes due after nine tenths of an interval that doubles from 2 minutes up to 60 minutes, or sooner for a `pull_request` or a `workflow_run` near the end of its 72 hours.
A cursor or listing progress that the bucket refuses to write, as while NATS reconnects, is kept by the process, which lists from it at its next sweep and writes the cursor again before it lists.
Before it uses a kept cursor, the process merges it with the cursor that the bucket holds, each value the later of the two, so a widened look-back that another process wrote in the meantime stays.
A kept value is dropped once the bucket holds later progress or a later cursor, since a later sweep has listed past it.
The sweep skips a delivery whose GUID the bucket cannot hold as a key, because an error there would fail every sweep for as long as GitHub lists the delivery.
A delivery that waits for its next request can have left the part of the listing that a sweep reads, so the sweep reads its own index of due deliveries too.
While it owes older pages, the server's sweeps take turns between the newest attempts and those pages, so that neither takes the whole listing budget sweep after sweep.
A page whose next link has no readable cursor is an error, so that a listing that was cut short does not pass for a whole one.
A next link that the same stretch of the listing has followed already is an error too.
The sweep stops asking for a failed delivery 72 hours after the first failed attempt it saw, or when GitHub answers the redelivery request with 404.
The redelivery bucket drops a record 72 hours after its last write, because GitHub.com no longer has the delivery by then.
Each process sends its redelivery requests a second apart, as GitHub asks of a large number of POSTs.
The sweeps of one hook send GitHub at most 450 requests in any 60 minutes, listing pages and redelivery requests together, whichever process sends them.
Without that allowance, one process could send up to 9,600 requests in one hour of sweeps that only list, or 6,300 in one hour of sweeps that also send their redelivery requests.
The bucket key `calls` holds the calls that the sweeps took in each minute of the bucket's clock, with the pages of failed attempts and of `OK` attempts among them counted apart, and the calls of a minute count until the minute after it ends, and then for 1 hour and 10 seconds more.
Before each take of calls, a sweep reads the bucket's clock from the time stamp that the stream's leader put on its write of `calls`, and moves it on by its own monotonic clock, so a process whose clock is ahead, behind or steps frees calls at the same time as every other process.
The bucket's clock is the clock of the stream's leader.
If that clock steps forward, for example when a replica whose clock is ahead becomes the leader, only calls charged before the step can free early.
A call charged to a minute counts until 1 hour, 2 minutes and 10 seconds after that minute starts by the bucket's clock, which a step of S seconds brings S seconds sooner in real time, and the call went out at most 95 seconds after its minute started.
So any 60 real minutes that start at time a hold at most 450 calls and the calls charged by the clock before the step to the minutes that start after a − 95 seconds and no later than a + S − 130 seconds.
Those calls include a take of calls written after the step from a reading of the clock before it.
That is at most S/60 minutes (rounded up), and no minute for a step of 35 seconds or less.
Calls charged by the stepped clock count in full.
A backward step frees no call early.
The GitHub client asks for a call before each request that it sends: a redirect, a retry, and a send that Go's HTTP client makes again on a new connection too.
Each call has a deadline 30 seconds after it starts, set before it asks for its call, and a call that gets its call later is not sent, so every request goes out before the minute after its charged minute ends.
The listing of failed attempts, the read-back of `OK` attempts and the redelivery requests each keep a floor of 45 calls in every 60 minutes (a tenth of the allowance), and no call of the three takes a reserve of 90 more calls (a fifth).
So whatever the others send, each of the three can take its floor while last calls have not taken it, and each takes at most 270 calls of its own in 60 minutes; the three together take at most 360.
A due delivery that GitHub keeps for at most 1 hour, 4 minutes and 10 seconds more is near its expiry: that is the time that the calls charged now can count, and the pause before the next sweep.
A delivery near its expiry is asked for before the others, oldest expiry first, and the pages of `OK` attempts read back for it and its redelivery request can take any call that the allowance has room for, the floors and the reserve included.
So no delivery that the sweeps listed expires without a redelivery request because of a floor or the reserve while the allowance has room.
A delivery near its expiry expires without a request only when its read-back needs more calls than the allowance has room for, or when more deliveries near their expiry are due together than the allowance has room for.
A failed attempt that the listing has not reached is not asked for; the listing keeps 45 pages (4,500 failed attempts) of every 60 minutes that the last calls leave room for, and last calls can take all 450.
A read-back for a delivery near its expiry does not stop at half of the sweep's page cap while the listing owes older pages.
After the listener refuses a delivery with 400 or 422, the sweep asks for it on the slow schedule only until 1 hour, 4 minutes and 10 seconds before it expires, and then on the ordinary schedule.
A listing, a read-back or the ordinary requests that reach their share log `webhook redelivery listing of failed attempts stopped at its share of the hook's hourly call allowance`, `webhook redelivery read-back of OK attempts stopped at its share of the hook's hourly call allowance` or `webhook redelivery requests stopped at their share of the hook's hourly call allowance` at INFO with `floor`, `kind_spent`, `reserve`, `allowance`, `spent` and `frees_at`.
The pass line reports the first such stop as `allowance_stop=listing`, `allowance_stop=read_back` or `allowance_stop=requests` with `complete=false`, and the sweep continues with its other calls.
A sweep that finds the allowance spent stops, logs `webhook redelivery sweep stopped at the hook's hourly call allowance` at WARN with `allowance`, `spent` and `frees_at`, reports `allowance_stop=spent` and `complete=false` on its pass line, and counts `allowance_spent` in `envoy_webhook_redelivery_sweeps_total`.
A later sweep continues from where it stopped once calls free: the listing progress, the owed pages of `OK` attempts, the due index and the cursor stay as they were.
A sweep that cannot read or write the allowance, or cannot read the bucket's clock within 5 seconds, or gets a call after its deadline, sends GitHub nothing more, logs `webhook redelivery hourly call allowance not read or written` at WARN with the error, reports `allowance_stop=unread`, and counts `allowance_unread`.
Many `allowance_unread` sweeps mean that the bucket fails; many `allowance_spent` sweeps mean that the sweeps need more calls than the allowance gives.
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
