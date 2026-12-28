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

- The sweep lists and saves failed deliveries before asking GitHub to send any again.
  It stops discovery at a page boundary after about 10,000 deliveries in a running sweep, or earlier to leave room in the App's rate budget for the deliveries it found and the retries its index says are due.
  It saves up to two unfinished stretches of pages, adding newly unfinished pages only to the newer stretch.
  While pages are owed, running sweeps alternate between reading the newest attempts first and resuming the oldest stretch first, so neither can take the whole discovery budget sweep after sweep.
  Of the deliveries due for a request, including retries, it asks for `pull_request` and `workflow_run` first, oldest first by the first failed attempt it knows about.
  Other events use the rest of the same 300-request budget, and a delivery already past GitHub's 72 hours is settled last, since it costs no request.
  A listing page GitHub fails leaves the listing to the next sweep, and the sweep still asks for the deliveries it already knows of.

- Any failed status qualifies, including a connection that got no HTTP answer and a 4xx.
  If no attempt is `OK`, the time before the next request grows from 2 to 4, 8, 16 and 32 minutes, then stays at 60 minutes.
  The retry becomes due nine tenths of that interval after the previous request went out.
  A refused request or an accepted request with no recorded attempt follows the same schedule.
  For `pull_request` and `workflow_run`, the sweep makes the retry due no later than two minutes before expiry, or immediately if it is already inside those last two minutes.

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

- Once the sweep has seen an `OK` attempt for a delivery, it does not ask for that delivery again, even when a request for it was recorded as refused (an accepted request whose answer was lost).
  When the sweep had made at least one request for it, it logs `level=INFO msg="webhook delivery recovered"` once, with `requests`, the number of requests the delivery took.

- A process killed between claiming a delivery and recording GitHub's answer (a SIGKILL, an OOM kill, a lost node) leaves a claim that stands for one minute, three GitHub request timeouts.
  Until then a sweep that reads the delivery counts it `claimed_elsewhere` (`claimed-elsewhere` in the command's table, `--dry-run` included):
  the running sweep while the listing still carries its failed attempt, since the index holds an open delivery back until its claim can be void, and the operator command whether the delivery is listed or not.
  After the claim ends the delivery is asked for again (`--dry-run` reports `would-redeliver`), even once its failed attempt is older than the sweep's look-back.
  If GitHub had already taken the dead process's request, its log shows the redelivery by then:
  an `OK` attempt closes the delivery with no second request, and a failed one is redelivered like any other.
  A claim whose answer could not be written logs `level=ERROR msg="webhook redelivery outcome not recorded; the delivery is decided again once its claim expires"` with `claim_expires_at`.

- Every sweep logs an INFO `msg="webhook redelivery sweep"` line:
  `failed_attempts` counts the failed attempts it listed, `deliveries` counts the delivery decisions it made, and `index_entries` counts the entries it read from the due index.
  The per-outcome counts add up to `deliveries`.
  `closed` means the record already shows an `OK` attempt or expiry.
  `waiting` means the next request is not due yet.
  `claimed_elsewhere` is a delivery another sweep is asking GitHub for.
  A delivery left in the queue when the sweep reaches its request cap is not counted as a decision.

- A delivery whose GUID the sweep's bucket cannot key is left out of the sweep:
  a GUID outside the characters a NATS key may hold (letters, digits, `-`, `/`, `_`, `=` and `.`), one holding a space or an empty token, or one so long that its index entry's key passes the bucket's bound for a write (`bus.KeyValue.RefusesWrite`).
  No sweep could read or write such a delivery's record or index entry, so it would otherwise fail every sweep, or leave every sweep incomplete with its cursor held, for as long as GitHub lists it.
  Each sweep that lists it logs `level=WARN msg="webhook redelivery left out a delivery whose GUID the bucket cannot key"` with `guid` and `error` (the bucket's refusal), decides the rest, and stays complete.

- A delivery record that the bucket's leader lists and cannot read is left to a later sweep, with its index entry.
  The leader cannot read a record when it cannot open the storage block that holds it.
  The sweep logs `level=WARN msg="webhook redelivery record not read; the delivery is decided again by a later sweep"` with `guid` and `error`, and decides the other deliveries.
  That sweep stays incomplete and its cursor is held, so a later sweep reads the index entry again.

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

- The running sweep lists from the newest attempts back to the start saved in the listing's progress or the cursor, with a two-minute overlap.
  It goes back at most 72 hours, including when it has no cursor.
  It also reads open deliveries from the due index, which can find queued deliveries and retries after their failed attempts leave the listing.
  The index read starts two minutes before the start of the last complete sweep, or 72 hours back with no cursor, while the listing can resume from newer saved progress.
  The operator command reads all open records instead of the index.

The JetStream key-value bucket `envoy_webhook_redelivery` holds the cursor, the listing's progress, the delivery records and their due index.
An index entry uses `pending.<YYYYMMDD>.<HH>.<MM>.<GUID>`, keyed by the UTC minute the delivery needs attention.
The bucket keeps each entry for 72 hours after its last write.
During a rolling release, a sweep can find open records without index entries.
It reads every record at once if the cursor has no index marker, or after the last successful back-fill is more than 66 minutes old.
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
It refuses a NATS server that is not the machine it runs on unless `ENVOY_ALLOW_REMOTE_NATS=1`, naming the URL by its position in `NATS_URLS`.
The [`redeliverWebhooks` comment](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/redeliver.go) says how it opens the redelivery bucket, `--dry-run` included: any replica setting that open reads, the value to give it and the values it accepts, and what the command prints when the open fails.
Run inside the Dispatch container it reaches that deployment's NATS with `ENVOY_ALLOW_REMOTE_NATS=1 envoy-dispatch redeliver-webhooks …`.
It connects as the nkey user `NATS_NKEY_SEED_FILE` (or `NATS_NKEY_SEED`) names and runs no `!` command, so it never reads `envoy.natsSeed`:
a run against a NATS that requires a user needs `NATS_NKEY_SEED_FILE`.

