---
title: Webhook redelivery
---
## Webhook redelivery

GitHub does not redeliver a webhook delivery that failed.
When NATS is configured and the App's private key (`DISPATCH_APP_PEM_B64`) is present, Dispatch redelivers them itself, following GitHub's documented approach.
At startup and after each [jittered wait between sweeps](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/redeliver/sweep.go), longer than nine tenths of two minutes and at most two minutes, the sweep lists the App webhook's attempts (`GET /app/hook/deliveries`) and judges each delivery by its GUID, as GitHub's own redelivery script does:
a GUID with an `OK` attempt on the page that holds its newest failed attempt, or with an `OK` redelivery that the sweep listed on an earlier page, is delivered, whatever its failures, and it asks GitHub to redeliver each other GUID with an attempt whose status is not `OK` (`POST /app/hook/deliveries/{id}/attempts`).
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
  It logs `level=ERROR msg="webhook delivery expired undelivered"` once per delivery, with `requests`, `first_delivered_at` and `reason` (`GitHub keeps a delivery 72 hours` or `GitHub no longer has the delivery`).

- A rate-limited answer stops the sweep and does not count against the delivery (`githubrate.ClassifyLimit`).
  The sweep waits at least as long as GitHub asks, using `Retry-After` in seconds or as an HTTP date, then `X-RateLimit-Reset` when no requests remain, then a default of one minute.
  The sweep also waits at least one minute of its own backoff, doubling on consecutive limits up to 64 minutes.
  Both live in `github_rate_limits` (migration `0160`), judged by the database's clock:
  GitHub's own wait under the App's scope, `app`, which [every process's App calls](/legion/dispatch/server/processes/) obey, and the doubling under the sweep's own, `redelivery`, so a limit met on redelivery requests never holds token mints and installation lookups past GitHub's wait.
  The sweep's backoff cap does not shorten GitHub's wait, even when `Retry-After` exceeds an hour.
  Each sweep reads both again right before every request it sends, so one limit stops every sweeper at its next request;
  a request already sent when another sweeper records a limit is not recalled.
  A sweep that finishes clear of a passed backoff deletes it, unless another sweep struck it meanwhile.
  It logs `level=WARN msg="webhook redelivery rate-limited by GitHub"`.
  Redelivery requests go a second apart, as GitHub asks of a large number of POSTs.

- A delivery GitHub has recorded an `OK` attempt for is never asked for again, even when a request for it was recorded as refused (an accepted request whose answer was lost).
  When the sweep had made at least one request for it, it logs `level=INFO msg="webhook delivery recovered"` once, with `requests`, the number of requests the delivery took.

- A process killed between claiming a delivery and recording GitHub's answer (a SIGKILL, an OOM kill, a lost node) leaves a claim that stands for one minute, three GitHub request timeouts.
  Until then a sweep that reads the delivery counts it `claimed_elsewhere` (`claimed-elsewhere` in the command's table, `--dry-run` included):
  the running sweep while the listing still carries its failed attempt, since the index holds an open delivery back until its claim can be void, and the operator command whether the delivery is listed or not.
  After the claim ends the delivery is asked for again (`--dry-run` reports `would-redeliver`), even once its failed attempt is older than the sweep's look-back.
  If GitHub had already taken the dead process's request, its log shows the redelivery by then:
  an `OK` attempt closes the delivery with no second request, and a failed one is redelivered like any other.
  A claim whose answer could not be written logs `level=ERROR msg="webhook redelivery outcome not recorded; the delivery is decided again once its claim expires"` with `claim_expires_at`.

- Each running sweep logs an INFO `msg="webhook redelivery sweep"` line; a running sweep that fails logs a WARN `msg="webhook redelivery sweep failed"` line with the `error` instead.
  The INFO line carries `failed_attempts` (the failed attempts listed), `deliveries` (the deliveries the sweep decided:
  the GUIDs of the listed failed attempts, less any it left out (below); those of the listed `OK` redeliveries whose record is still open; and the open deliveries the listing no longer returns that the index says are due, one whose claim was never answered included), `index_entries` (the entries the index read returned), and one count per outcome, which add up to `deliveries`.
  The operator command logs no such line: after its table it prints a summary line of its own, which carries `failed_attempts`, `deliveries` and a count for each outcome it met, but no `index_entries`, since it reads no index.
  `closed` is a delivery an earlier sweep settled (GitHub recorded it `OK`, or it expired), counted while the listing still returns a failed attempt of it.
  The running sweep lists back only to its cursor less two minutes (below), so it stops counting a settled delivery once a sweep that started more than two minutes after the delivery's newest failed attempt has completed.
  `waiting` is a delivery whose next request is not due yet:
  in the running sweep one the listing returned, one whose index entry is keyed to the sweep's own minute with its request later in that minute, since the index is keyed by the minute and brings back only the deliveries due by it, or one whose entry the sweep adopts because a build without the sweep's index rewrote its record, which the sweep indexes again before it waits, whatever minute that entry is keyed to;
  and in the operator command every open delivery it reads that is not due and not claimed, listed or not.
  `claimed_elsewhere` is a delivery another sweep is asking GitHub for.
  A delivery the sweep's cap of 300 requests left over is not counted; the next sweep takes it.

- A delivery whose GUID the sweep's bucket cannot key is left out of the sweep:
  a GUID outside the characters a NATS key may hold (letters, digits, `-`, `/`, `_`, `=` and `.`), one holding a space or an empty token, or one so long that its index entry's key passes the bucket's bound for a write (`bus.KeyValue.RefusesWrite`).
  No sweep could read or write such a delivery's record or index entry, so it would otherwise fail every sweep, or leave every sweep incomplete with its cursor held, for as long as GitHub lists it.
  Each sweep that lists it logs `level=WARN msg="webhook redelivery left out a delivery whose GUID the bucket cannot key"` with `guid` and `error` (the bucket's refusal), decides the rest, and stays complete.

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

- The running sweep lists back to its cursor less two minutes (`cursorOverlap`).
  Its cursor is the start of its last complete sweep: a sweep that fails or ends incomplete leaves the cursor where it was.
  A redelivery is a new attempt, made after the sweep that asked for it started, so the next sweep lists it, whether it succeeded or failed.
  To its listing the running sweep adds the open deliveries the listing no longer returns that its index says are due, one still owed a request and one whose claim has run out alike.
  It reads the index from two minutes before its cursor up to now, but never further back than the last three days, which it reads when it has no cursor yet.
  The operator command instead reads every record its hook keeps in the bucket, due or not: the records of the hook `DISPATCH_REDELIVERY_HOOK` names, or the App hook's when that is unset.
  It decides each delivery whose record is still open, neither delivered nor expired, even when its attempts are older than its window.
  It stops short at its cap of 300 requests, at a rate limit, or once the App has less than a fifth of its GitHub rate limit left.
  After a gap in sweeping (Dispatch down), the running sweep resumes its listing from its cursor, back to GitHub's three days.
  The sweep's look-back, `redeliver.Lookback` (the longest backoff plus three sweep intervals, an hour and six minutes), does not bound the listing:
  it is how old the index's marker may grow before a sweep reads every record again (below), and how old the cursor less two minutes may grow before the running sweep logs `level=WARN msg="webhook redelivery sweep resuming after a gap"`.
  The first sweep ever made, with no cursor, looks back 72 hours.

The cursor, one record per delivery acted on, one index entry per open delivery, keyed `pending.<YYYYMMDD>.<HH>.<MM>.<GUID>` by the minute that delivery next needs a sweep, and the marker that says when a back-fill last gave every open record an entry live in the JetStream KV bucket `envoy_webhook_redelivery`.
Its 72-hour TTL matches GitHub's horizon, and an index entry a sweeper died before deleting expires with the records.
A sweep that meets open records an older build wrote without entries gives each one an entry and then writes the marker, which holds the moment that sweep started, at or before the scan it read the records with.
Once that moment is further behind than the sweep's look-back, the next sweep reads every record again, so the whole-bucket read costs one sweep an hour at most for as long as those back-fills land:
a back-fill that leaves a record unindexed writes no marker, so the sweep after it reads every record again;
a sweep that reads a cursor an older build wrote — one carrying no mark of this build's — back-fills at once rather than waiting out that hour.
The server opens the bucket on the first sweep that finds NATS connected, not at boot, so a NATS that is down at boot skips the sweeps until it answers, each logged as failed.
A compare-and-swap claim, written before the request and replaced by GitHub's answer after it, keeps two Dispatch processes from requesting the same attempt twice, and the operator command honours the same rate limits.

The operator command runs the same sweep over a chosen window.
It does not move the running sweep's cursor.
`--dry-run` lists every failed delivery and what the sweep would do with it, and requests and writes nothing of its own but the open of the redelivery bucket below;
a rate limit GitHub answers its listing with is recorded for every process, as any process's is:

```bash
envoy-dispatch redeliver-webhooks --since 72h --dry-run   # list what would be redelivered
envoy-dispatch redeliver-webhooks --since 72h             # redeliver under the sweep's rules
```

Its table shows each delivery's GUID, event and action as `githubapp.ShownBody` shows them, as the sweep's lines do.

It reads the same App credentials and NATS configuration as the server, and opens the database `DATABASE_URL` names for the rate limits every process shares;
it migrates nothing, so it runs against a database the server of its release has already migrated.
Like the server, it neither creates nor updates `ENVOY_NOTIFICATIONS`.
It refuses a NATS server that is not the machine it runs on unless `ENVOY_ALLOW_REMOTE_NATS=1`, naming the URL by its position in the list it read: `NATS_URLS` where that is set, and otherwise `envoy.natsUrls` in `envoy.json`.
The operator command opens the redelivery bucket as the server's sweep opens it, `--dry-run` included, at the copies `ENVOY_NATS_REPLICAS` names: a whole number from 1 to 5, or 1 where it is unset or blank.
Any other value ends the command with exit 1 before it connects to NATS, and the error names the setting and the value.
Run the command with the server's value: no open lowers a bucket's copies, so a bucket the command raises above that value stays there, and a bucket it creates below that value stays below until the server's sweep opens it.
Where the NATS grant does not allow `$JS.API.STREAM.UPDATE.KV_envoy_webhook_redelivery`, a raise ends at once, and the command prints `raise KV_envoy_webhook_redelivery: ENVOY_NATS_REPLICAS=<n>: ` followed by the server's refusal, `Permissions Violation for Publish to "$JS.API.STREAM.UPDATE.KV_envoy_webhook_redelivery"`.
A raise that the server does not answer is sent again until the open's hang guard passes after 36 seconds, and the command then prints `raise KV_envoy_webhook_redelivery: the update drew no answer when the wait ended`, which names no setting.
Run inside the Dispatch container it reaches that deployment's NATS with `ENVOY_ALLOW_REMOTE_NATS=1 envoy-dispatch redeliver-webhooks …`.
It connects with the NATS credential its environment names, as `bus.Connect` reads it (`natscred.FromEnvironment`): the service token `NATS_SERVICE_TOKEN_FILE` names, a token minted for the audience `NATS_SERVICE_GOOGLE_AUDIENCE` names, or the nkey user `NATS_NKEY_SEED_FILE` (or `NATS_NKEY_SEED`) names.
A service variable set beside any other of these is an error before any dial.
It never uses `envoy.natsSeed`, whether that holds a seed or a `!` command, so a run against a NATS that requires a credential needs one of these set.

