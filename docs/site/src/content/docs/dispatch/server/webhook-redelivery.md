---
title: Webhook redelivery
---
## Webhook redelivery

GitHub does not redeliver a webhook delivery that failed.
When NATS is configured and the App's private key (`DISPATCH_APP_PEM_B64`) is present, Dispatch redelivers them itself, following GitHub's documented approach.
At startup and after each [jittered wait between sweeps](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/redeliver/sweep.go), longer than nine tenths of two minutes and at most two minutes, the sweep lists the App webhook's attempts (`GET /app/hook/deliveries`) and judges each delivery by its GUID, as GitHub's own redelivery script does:
a GUID with an `OK` attempt is delivered, whatever its failures, and it asks GitHub to redeliver each other GUID with an attempt whose status is not `OK` (`POST /app/hook/deliveries/{id}/attempts`).
Both endpoints accept only an App JWT, which is why Dispatch runs this.
The webhook the App delivers to is the Envoy listener's `/webhook/github`.
A redelivery carries the original `X-GitHub-Delivery`, and the listener publishes GitHub envelopes under a JetStream MsgId of it.
So redelivering a delivery that did reach the stream adds nothing to the stream.
`DISPATCH_TEST_REDELIVERY_INTERVAL` replaces the sweep's two minutes for an end-to-end test, and a deployment never sets it.

- Every failed delivery is asked for again, whatever status code its failed attempts carry:
  a 5xx, an attempt GitHub could not complete, and a 4xx alike (the listener's 401 for a signature it cannot check, 400 for a body it cannot use, 422 for a publish NATS refused), since what the listener cannot take now it may take later.
  The first request goes on the next sweep.
  While no attempt is `OK`, the next request waits a backoff of 2, 4, 8, 16 and 32 minutes after the one before, then 60 minutes each time: one, two, four, eight and sixteen two-minute intervals, then thirty.
  It is due nine tenths of that backoff after the sweep that made the request before it (`duty.LeasePeriod`), since a sweep comes more than nine tenths of two minutes after the one before: so the sweep that many intervals on makes it at the latest, and the first retry is the next sweep's.
  A redelivery request GitHub refuses (for example 422) delivers nothing and is asked again on the same schedule, as is an accepted request whose redelivery never appears in GitHub's log.

- The sweep stops asking 72 hours after the first failed attempt it saw for the delivery, since GitHub keeps a delivery 72 hours, or when GitHub answers the redelivery request 404 (it no longer has the delivery).
  It logs `"severity":"ERROR","message":"webhook delivery expired undelivered"` once per delivery, with `requests`, `first_delivered_at` and `reason` (`GitHub keeps a delivery 72 hours` or `GitHub no longer has the delivery`).

- A rate-limited answer stops the sweep and does not count against the delivery (`githubrate.ClassifyLimit`).
  The sweep waits at least as long as GitHub asks, using `Retry-After` in seconds or as an HTTP date, then `X-RateLimit-Reset` when no requests remain, then a default of one minute.
  The sweep also waits at least one minute of its own backoff, doubling on consecutive limits up to 64 minutes.
  Both live in `github_rate_limits` (migration `0160`), judged by the database's clock:
  GitHub's own wait under the App's scope, `app`, which [every process's App calls](/legion/dispatch/server/processes/) obey, and the doubling under the sweep's own, `redelivery`, so a limit met on redelivery requests never holds token mints and installation lookups past GitHub's wait.
  The sweep's backoff cap does not shorten GitHub's wait, even when `Retry-After` exceeds an hour.
  Each sweep reads both again right before every request it sends, so one limit stops every sweeper at its next request;
  a request already sent when another sweeper records a limit is not recalled.
  A sweep that finishes clear of a passed backoff deletes it, unless another sweep struck it meanwhile.
  It logs `"severity":"WARNING","message":"webhook redelivery rate-limited by GitHub"`.
  Redelivery requests go a second apart, as GitHub asks of a large number of POSTs.

- A delivery GitHub has recorded an `OK` attempt for is never asked for again, even when a request for it was recorded as refused (an accepted request whose answer was lost).
  A sweep closes it when its listing returns that `OK` attempt, whether or not its next request is due:
  a redelivery GitHub makes is an attempt newer than the cursor, so the sweep after the request lists it, and a sweep reads the record of each delivery whose `OK` redelivery it lists and closes that record when it is still open.
  When the sweep had made at least one request for it, it logs `"severity":"INFO","message":"webhook delivery recovered"` once, with `requests`, the number of requests the delivery took.

- A process killed between claiming a delivery and recording GitHub's answer (a SIGKILL, an OOM kill, a lost node) leaves a claim that stands for one minute, three GitHub request timeouts.
  Until then a sweep that reads the delivery counts it `claimed_elsewhere` (`claimed-elsewhere` in the command's table, `--dry-run` included):
  the running sweep while the listing still carries its failed attempt, since the index holds an open delivery back until its claim can be void, and the operator command whether the delivery is listed or not.
  After the claim ends the delivery is asked for again (`--dry-run` reports `would-redeliver`), even once the sweep's listing no longer reaches its failed attempt.
  If GitHub had already taken the dead process's request, its log shows the redelivery by then:
  an `OK` attempt closes the delivery with no second request, and a failed one is redelivered like any other.
  A claim whose answer could not be written logs `"severity":"ERROR","message":"webhook redelivery outcome not recorded; the delivery is decided again once its claim expires"` with `claim_expires_at`.

- Every sweep logs an INFO `"message":"webhook redelivery sweep"` line:
  `failed_attempts` (the failed attempts listed), `deliveries` (the deliveries the sweep decided:
  the GUIDs of the listed failed attempts, less any it left out (below), plus the open deliveries the listing no longer returns that the index says are due, one whose claim was never answered included, plus the open deliveries whose `OK` redelivery the listing returned), `index_entries` (the entries the index read returned, none in the operator command, which reads no index), `resumed` (whether it took up a listing an earlier sweep left unfinished, below), one count per outcome, which add up to `deliveries`, and `complete` (false when it stopped before deciding every delivery or left one to the next sweep, which leaves the cursor where it was).
  The line also carries what the sweep cost, and so does the WARNING line of a sweep that fails:
  `listing_requests` (the listing requests it sent, one for each page of up to 100 attempts), `deliveries_in_window` (the attempts of every status its listing served at or after the end of the stretch it was reading, below, each counted every time the listing served it), `app_calls` (every request its client sent GitHub, each signed with the App's JWT: its listing requests, its redelivery requests and any the client sent again), `rate_resource`, `rate_limit` and `rate_remaining` (the App's budget as the last answer named it, each only when that answer named it) and `budget_stop` (below).
  `closed` is a delivery an earlier sweep settled (GitHub recorded it `OK`, or it expired):
  the running sweep counts as `closed` only a delivery whose failed attempt its listing returns, so one that a sweep of the last few minutes settled, or one in an older stretch it takes up.
  `waiting` is a delivery whose next request is not due yet:
  in the running sweep one the listing returned, one whose index entry is keyed to the sweep's own minute with its request later in that minute, since the index is keyed by the minute and brings back only the deliveries due by it, or one whose entry the sweep adopts because a build without the sweep's index rewrote its record, which the sweep indexes again before it waits, whatever minute that entry is keyed to;
  and in the operator command every open delivery it reads that is not due and not claimed, listed or not.
  `claimed_elsewhere` is a delivery another sweep is asking GitHub for.
  A delivery the sweep's cap of 300 requests left over is not counted; the next sweep takes it.

- A delivery whose GUID the sweep's bucket cannot key is left out of the sweep:
  a GUID outside the characters a NATS key may hold (letters, digits, `-`, `/`, `_`, `=` and `.`), one holding a space or an empty token, or one so long that its index entry's key passes the bucket's bound for a write (`bus.KeyValue.RefusesWrite`).
  No sweep could read or write such a delivery's record or index entry, so it would otherwise fail every sweep, or leave every sweep incomplete with its cursor held, for as long as GitHub lists it.
  Each sweep that lists it logs `"severity":"WARNING","message":"webhook redelivery left out a delivery whose GUID the bucket cannot key"` with `guid` and `error` (the bucket's refusal), decides the rest, and stays complete.

- A delivery's GUID, event and action are GitHub's text, so every line and error of the sweep shows them, and an index entry's `key`, to a bound (`githubapp.ShownBody`):
  whole up to 512 characters, and past that the first 512 and `… (<n> bytes)`, where `<n>` is the size of the text.
  The GitHub App client (`githubapp`) shows a refusal's body in its errors as `githubapp.ShownBody` shows it, and `<n>` is the size of the body.
  A value of an answer that the client cannot decode, in a time parse error or a JSON type error, is cut alone, and `<n>` is the size of the value.
  That error still names the time layout, or the field and its Go type.
  For a valid time with text after it, the time parse error's reason quotes that text (`extra text`).
  The client cuts that reason alone too, and `<n>` is the size of the reason.
  An error for a request that GitHub did not answer, or whose answer could not be read or passed the size limit, names the request's URL as `githubapp.ShownBody` shows it, and `<n>` is the size of the URL.
  A transport error also cuts its cause, so it still names the cause after a long URL, for example `context deadline exceeded`.
  A line the cause quotes is cut with the cause's text, and `<n>` is the size of the cause's text.
  `githubapp.ShownErr` cuts whole any other error that quotes GitHub's text, such as an error of the bucket that quotes a key, and `<n>` is the size of the error's text.
  No error that `githubapp.ShownErr` answers is longer than 4,414 bytes: two texts as `githubapp.ShownBody` shows them, each at most 2,079 bytes, and 256 bytes for the error's own words.
  A time parse error, a JSON type error or a transport error whose text is still longer after the cuts above is cut whole, and `<n>` is the size of that text.
  A time value past ASCII can make such a text, since package time writes each of its bytes past ASCII as `\xNN`.
  The sweep's errors and lines therefore carry that text the same way.
  The delivery listing keeps its original path and reads each page at the cursor go-github reads from the page before's next-page `Link`; the link a sweep keeps for the next sweep is that request (`githubapp.Client.DeliveryPage`), and a kept link that names another path or origin, or no cursor, is refused before any request (`githubapp.ErrPageLink`).
  The helper refuses a next target longer than 2,048 bytes, one it cannot parse, or one outside the API origin (`githubapp.checkPageRelation`).
  These refusals show the target as `githubapp.ShownBody` shows it.
  It also refuses a next link whose cursor go-github cannot read, so the listing never ends there as if it were whole.

- The running sweep lists GitHub's attempts newest first, a page of up to 100 at a time, and decides each page's deliveries before it asks for the next, so it never holds the attempts it listed.
  It lists back to two minutes before its cursor (`cursorOverlap`), the start of the last running sweep that ended its listing whole, and stops at the first attempt older than that.
  So each attempt is listed by the sweep after it and, inside those two minutes, by the one after that, where a window of an hour and six minutes listed each attempt about 33 times.
  The first sweep ever made, with no cursor, lists the 72 hours GitHub keeps, and no running sweep lists further back than those 72 hours.
  A delivery is decided when the listing names it, not only when its index entry falls due: a redelivery GitHub makes is a new attempt, newer than the cursor, so the sweep after a request lists GitHub's answer to it, and an `OK` attempt closes the delivery then, while a failed one leaves it asked for again on its backoff.
  After its newest attempts the sweep decides the open deliveries its listing did not name that its index says are due, one still owed a request and one whose claim has run out alike, and only then reads an older stretch an earlier sweep left unfinished, so a backlog holds back no newer failure and no due retry.
  It reads the index from two minutes before its cursor up to now, and over the last three days when it has no cursor yet.
  A listing that a failure, a rate limit, the cap of 300 requests, the cap of 10,000 decisions, the App's budget floor (below) or a dead process cuts short leaves its progress in the redelivery bucket under `listing`: the start of the sweep that last read the newest attempts, and at most two stretches still owed, each a page link and the time it ends at.
  The next sweep lists the newest attempts back to two minutes before that start, then takes up the owed stretch at the first page the earlier sweep did not finish, and its pass line says `resumed=true`.
  A kept page that GitHub refuses or fails, or that the client no longer follows, is read again from the newest attempts' last page down to the same end, and the sweep logs `"severity":"WARNING","message":"webhook redelivery cannot take up the listing an earlier sweep left unfinished; it reads on from the newest attempts instead"`.
  The cursor moves only when a running sweep ends its listing whole and leaves nothing to the next sweep (`complete=true`), and that sweep deletes the progress.
  A sweep whose last answer from GitHub leaves less than a fifth of the App's budget (`X-RateLimit-Limit`) sends GitHub nothing more, says `budget_stop=true` and logs `"severity":"WARNING","message":"webhook redelivery sweep stopped short of the App's budget floor, leaving the rest to the App's other calls; the next sweep takes up where it stopped"`.
  No sweep of that hook then sends a request before GitHub's `X-RateLimit-Reset`, or for two minutes when the answer named no reset, so the App's token mints and installation lookups keep that fifth.
  That floor holds only while GitHub's answers carry `X-RateLimit-*`, and the first answer that names no budget is logged once, at INFO, for each sweeper.
  The operator command reads every record in the bucket instead of the index, so it decides every delivery whose record is still open, neither delivered nor expired, even when its attempts are older than its window.
  After a gap in sweeping (Dispatch down), a running sweep with a cursor and no unfinished listing logs `"severity":"WARNING","message":"webhook redelivery sweep resuming after a gap"` with `cursor` and `since` when two minutes before its cursor is more than an hour and six minutes ago (`redeliver.Lookback`, the longest backoff plus three sweep intervals).

The cursor, one record per delivery acted on, one index entry per open delivery, keyed `pending.<YYYYMMDD>.<HH>.<MM>.<GUID>` by the minute that delivery next needs a sweep, the marker that says when a back-fill last gave every open record an entry, and the listing progress, `listing` for the running sweep and `since` for the operator command, live in the JetStream KV bucket `envoy_webhook_redelivery`.
A sweep of a hook named by `DISPATCH_REDELIVERY_HOOK` keeps each of these keys behind the hook's name and a dot, apart from every other hook's, and with the setting unset the sweep keeps the bucket's unprefixed keys.
The bucket's 72-hour TTL matches GitHub's horizon, and an index entry a sweeper died before deleting expires with the records.
A sweep that meets open records an older build wrote without entries gives each one an entry and then writes the marker, which holds the moment that sweep started, at or before the scan it read the records with.
Once that moment is further behind than an hour and six minutes (`redeliver.Lookback`), the next sweep reads every record again, so the whole-bucket read costs one sweep an hour at most for as long as those back-fills land:
a back-fill that leaves a record unindexed writes no marker, so the sweep after it reads every record again;
a sweep that reads a cursor an older build wrote — one carrying no mark of this build's — back-fills at once rather than waiting out that hour.
The server opens the bucket on the first sweep that finds NATS connected, not at boot, so a NATS that is down at boot skips the sweeps until it answers, each logged as failed.
A compare-and-swap claim, written before the request and replaced by GitHub's answer after it, keeps two Dispatch processes from requesting the same attempt twice, and the operator command honours the same rate limits.

The operator command runs the same sweep over a chosen window, listing back to `--since`.
It moves neither the running sweep's cursor nor its progress.
One that stops at its cap keeps where it stopped under `since`, one stopped before its first page keeps its whole window there, and the next takes it up after its own window.
`--dry-run` lists every failed delivery and what the sweep would do with it, and requests and writes nothing of its own but the open of the redelivery bucket below;
a rate limit GitHub answers its listing with is recorded for every process, as any process's is:

```bash
envoy-dispatch redeliver-webhooks --since 72h --dry-run   # list what would be redelivered
envoy-dispatch redeliver-webhooks --since 72h             # redeliver under the sweep's rules
```

Its table shows each delivery's GUID, event and action as `githubapp.ShownBody` shows them, as the sweep's lines do.
Its sweep writes its log lines to stderr as JSON objects, as the server's sweep does;
its usage, its refusals, its failures, its table and its summary line are text on stdout.

It reads the same App credentials and NATS configuration as the server, and opens the database `DATABASE_URL` names for the rate limits every process shares;
it migrates nothing, so it runs against a database the server of its release has already migrated.
Like the server, it neither creates nor updates `ENVOY_NOTIFICATIONS`.
It refuses a NATS server that is not the machine it runs on unless `ENVOY_ALLOW_REMOTE_NATS=1`, naming the URL by its position in `NATS_URLS`.
The [`redeliverWebhooks` comment](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/redeliver.go) says how it opens the redelivery bucket, `--dry-run` included: any replica setting that open reads, the value to give it and the values it accepts, and what the command prints when the open fails.
Run inside the Dispatch container it reaches that deployment's NATS with `ENVOY_ALLOW_REMOTE_NATS=1 envoy-dispatch redeliver-webhooks …`.
It connects as the nkey user `NATS_NKEY_SEED_FILE` (or `NATS_NKEY_SEED`) names and runs no `!` command, so it never reads `envoy.natsSeed`:
a run against a NATS that requires a user needs `NATS_NKEY_SEED_FILE`.

