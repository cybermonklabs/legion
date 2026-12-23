---
title: "Envoy: webhook redelivery"
description: How the Envoy listener that receives the GitHub App's webhook asks GitHub to redeliver each delivery that failed, its settings, and the rules each sweep follows.
sidebar:
  label: Envoy webhook redelivery
  order: 9
---

GitHub does not redeliver a webhook delivery that failed.
The [Envoy listener](/legion/dispatch/envoy/) that receives the GitHub App's webhook on `/webhook/github` redelivers them itself when `ENVOY_WEBHOOK_REDELIVERY=on`, following GitHub's documented approach.
At startup and after each [jittered wait between sweeps](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/redeliver/sweep.go), longer than nine tenths of two minutes and at most two minutes, the sweep lists the App webhook's failed attempts (`GET /app/hook/deliveries?status=failure`, status codes 400 to 599) and asks GitHub to redeliver each delivery among them (`POST /app/hook/deliveries/{id}/attempts`).
GitHub judges a delivery by its GUID: one with an `OK` attempt is delivered, whatever its failures, and the `OK` attempt a failed delivery can have is a redelivery's answer.
So each request GitHub accepted, or whose answer was lost, leaves its delivery awaiting that answer (a request GitHub refused with a status sent nothing), and the next sweep reads GitHub's `OK` attempts (`status=success`) logged since the last read began, less 30 seconds, and closes each delivery whose `OK` answer it finds; a failed answer is in the listing of failed attempts.
A read settles that no `OK` answer came only for a request claimed 30 seconds or more before the read began: the answer to a later one, such as another listener's request made while this sweep reads, may not be in GitHub's log yet, so the sweep leaves that delivery to the sweep after.
A read that finds no answer before the next request is due marks the delivery's record `unanswered` and moves its index entry to the next request's time, and no sweep reads for it until then.
When that request is due, a sweep reads the `OK` attempts back to the request itself, less 30 seconds, before it asks again: GitHub can list an `OK` answer late, below newer attempts, where the read after the request did not reach it.
That read-back starts at GitHub's newest page as the first sweep at or after the due time finds it, so no page a read passed before the request fell due counts; a request that falls due while another read-back is unfinished waits for that one to end and is read back by the next.
A delivery is not asked for again while its read-back is unfinished: after a gap in the sweeps the listing of `OK` attempts reads back over the gap, and what the 600-page cap leaves unread is kept under the bucket key `answers`, with the read-back's start and bound; each sweep reads every stretch still owed, then its newest `OK` attempts down to the last read's start less 30 seconds, so a cap that cuts every sweep short still reads on to the end of what is owed.
With no request awaiting a read, a sweep reads no `OK` attempt, so a sweep nearly always sends one listing request, whatever the webhook's traffic.
GitHub documents no status code for an attempt that got no HTTP answer, which neither listing returns, so the sweep never redelivers one; in the seven days before 2026-12-21T03:33Z every failed attempt Dispatch's sweep redelivered (4,619) had a status code of 500, 502, 503 or 504.
An `OK` redelivery a person asked GitHub for, of a failure no sweep has decided yet, is not seen either, and the sweep asks for that delivery too.
Both endpoints accept only an App JWT, so the listener signs each of these calls with the App's private key, and makes no other call with it.
A redelivery carries the original `X-GitHub-Delivery`, and the listener publishes GitHub envelopes under a JetStream MsgId of it.
So redelivering a delivery that did reach the stream adds nothing to the stream.

## Settings

Set these on the one listener the App's webhook reaches. Leave `ENVOY_WEBHOOK_REDELIVERY` unset on every other listener, an edge listener or a host's among them.

| Setting | What it is |
| --- | --- |
| `ENVOY_WEBHOOK_REDELIVERY` | `on` runs the sweep. Unset, empty or `off` runs none. Any other value refuses startup, naming the variable. |
| `ENVOY_WEBHOOK_REDELIVERY_APP_CLIENT_ID` | Required with `on`: the GitHub App's client ID, which the App's token names as its issuer. |
| `ENVOY_WEBHOOK_REDELIVERY_APP_KEY` | With `on`, this or `ENVOY_WEBHOOK_REDELIVERY_APP_KEY_FILE` is required, and both set refuses startup, naming both: the App's private key, as a PEM or as the base64 of one, read once at startup. A key that does not parse refuses startup, naming the variable and the form the value came in; no line, error or answer of the listener quotes the key. |
| `ENVOY_WEBHOOK_REDELIVERY_APP_KEY_FILE` | The path of a file holding the App's private key, in either form `ENVOY_WEBHOOK_REDELIVERY_APP_KEY` takes, such as the `private-key.pem` key of a synced Kubernetes Secret mounted read-only. The sweep reads the file again at the start of each sweep, before it reads its gate or sends GitHub anything, and no request reads it, so a read that stalls cannot hold a request past the gate's check (below); a rotated key reaches the sweep within one sweep of the file's change, with no restart, and the kubelet rewrites a mounted Secret's file within about a minute of the Secret's change. A new key logs `webhook redelivery App key changed: …` at INFO, with `key_file` and the first 8 hex digits of the SHA-256 of each key's public half in PKIX DER, `public_key_sha256` and `previous_public_key_sha256`, which `openssl pkey -in key.pem -pubout -outform DER \| sha256sum` begins with. A rewrite that holds no key, or a file that cannot be read, keeps the last key that read and logs `webhook redelivery App key file holds no key the sweep can read: …` at WARN, with `key_file` and `reason`, once for each change of the file. At startup, a file that cannot be read, or whose key does not parse, refuses startup naming the variable and the path, quoting none of the file, and a key set where the path belongs refuses it without naming the value. |
| `ENVOY_WEBHOOK_REDELIVERY_HOOK` | The hook whose state the sweep keeps: 1 to 64 letters, digits, `-` and `_`, and not a first token of the App hook's own keys (`guid`, `pending`, `cursor` and the others). Unset keeps the bucket's unprefixed keys, the App hook's, which legion-envoy's sweep uses. A listener that signs as another App than the one whose sweep ran before takes a hook of its own, so the two sweeps' records stay apart. Any other value refuses startup, naming the variable. |
| `DISPATCH_REDELIVERY_HOOK` (Dispatch's setting, not the listener's) | The hook whose gate and hold every Dispatch of this release keeps for the sweep (below). It must equal `ENVOY_WEBHOOK_REDELIVERY_HOOK`, both unset for the App hook: a Dispatch that names another hook opens that hook's gate, and the listener's sweep never sends. `envoy-dispatch redelivery-handoff` reads it too. |
| `ENVOY_WEBHOOK_REDELIVERY_GITHUB_API_BASE` | The GitHub API origin the sweep calls; default `https://api.github.com`. It must be an absolute `http` or `https` URL with a host and no user name, password, query or fragment; any other value refuses startup, naming the variable and quoting no credential. |
| `ENVOY_NATS_REPLICAS` | The listener's replica count, which also sets the copies of the sweep's bucket, `envoy_webhook_redelivery`: a sweep's open creates the bucket with that many copies, or raises a bucket that has fewer. |

Any of the five `ENVOY_WEBHOOK_REDELIVERY_*` settings set while `ENVOY_WEBHOOK_REDELIVERY` is not `on` refuses startup, naming the setting and `ENVOY_WEBHOOK_REDELIVERY=on`, so a configuration applied in part does not leave the sweep off without a word.
With the sweep on, the listener logs one INFO line as its background loops start, `ENVOY_WEBHOOK_REDELIVERY=on: the listener asks GitHub to redeliver each failed delivery of the App's webhook`, with `app_client_id`, `interval`, `hook`, `github_api_base`, `key_from` (`env` for `ENVOY_WEBHOOK_REDELIVERY_APP_KEY`, `file` for `ENVOY_WEBHOOK_REDELIVERY_APP_KEY_FILE`, with the file's path as `key_file`) and the key's `public_key_sha256`.
With it off, the line is `ENVOY_WEBHOOK_REDELIVERY unset or off: the listener asks GitHub to redeliver no failed webhook delivery`.
The listener's NATS user must hold the bucket's KV calls, its create and update among them.

## The gate

A Dispatch before the release that moved the sweep to this listener ran the same sweep itself, so the two must never run at once, in either direction of a rollout.
The listener's sweep therefore sends GitHub nothing unless a Dispatch of this release holds the gate open for it.
Each Dispatch process of this release tries every 5 seconds, once it is admitted to serve, for the lease every earlier Dispatch sweep ran under (`webhook-redelivery`, a Postgres session advisory lock); the one that gets it keeps it for its life, logs `dispatch: webhook redelivery gate: holding the earlier sweep's lease; its passes are fenced`, and sets every `duty_passes` row of that lease to 9999-12-31, so an earlier Dispatch that takes the lease later skips every sweep.
It then carries the earlier sweep's rate limits into the bucket's `hold` and writes the bucket's `gate` (`<hook>.gate` for a named hook: `until`, `last_until`, `holder` and `epoch`, the database's clock when the process took the lease) open for 29 seconds, again every 2 seconds after it has checked that it still holds the lease (`dispatch: webhook redelivery gate open`).
A holder that writes no gate for 5 renewals in a row, for example because it cannot open the bucket, gives the lease up with the fence left standing and tries again 15 seconds later, so another process can take it.
The sweep reads the hold and then the gate, from the bucket stream's leader, before every request it sends, and sends only while `until` is more than 25 seconds ahead.

Before enabling listener redelivery for an App that previously used the manual
`redeliver-webhooks` command with a separate `DISPATCH_APP_ID`, stop the old
command and wait for its App-specific rate-limit hold to expire. This handoff
carries the primary App's hold and the selected hook's backoff; it cannot
identify a different App's hold from the hook name.

What stops the sweep:

- No Dispatch of this release holds the lease: none is deployed, every one was killed, or each lost its database connection.
  The sweep stops about 4 seconds after the gate's last renewal, once `until` is 25 seconds or less ahead.
- A hand-back closes the gate (below).
- `DISPATCH_REDELIVERY_HOOK` differs from the listener's `ENVOY_WEBHOOK_REDELIVERY_HOOK`: Dispatch then opens another hook's gate, and the listener's stays closed.

Each sweep the gate stops logs `webhook redelivery gate closed: …` at INFO, counts under `result="gated"` in `envoy_webhook_redelivery_sweeps_total`, and its summary line carries `gated=true` and `gated_since`, the start of the first of the sweeps it stopped in a row; once that is more than 5 minutes back the summary line is a WARN, since a rollout of Dispatch closes the gate for about half a minute at most.

At SIGTERM the Dispatch that holds the lease hands it back: it closes the gate, waits until every request the listener could have started under the gate has ended and its strike has landed or been given up (the gate's latest `until` less 25 seconds, plus the 20-second request timeout, 3 seconds for the strike and 1 second of clock offset: at most about 28 seconds after the gate's last write), carries the listener's `hold` into the GitHub rate limits the earlier sweep reads, lowers the fence to the end of that hold or to now, and only then gives the lease back (`dispatch: webhook redelivery gate: handed the earlier sweep back its lease`).
Another Dispatch of this release takes the lease within about 5 seconds and opens the gate again, so a rollout of Dispatch pauses the sweep for about half a minute; a rollout and a rollback need no order between Dispatch and the listener.

A Dispatch that is killed hands nothing back: the fence stays up, and the sweep stops about 4 seconds after the gate's last renewal.
While another Dispatch of this release runs, it takes the lease and opens the gate again on its own.
When none is left, as after a rollback to an earlier Dispatch, no sweep runs at all, neither the listener's (the gate is closed) nor the earlier Dispatch's (its passes are fenced), until `envoy-dispatch redelivery-handoff`, run from this release's image with Dispatch's `DATABASE_URL`, `DISPATCH_REDELIVERY_HOOK` and NATS settings, makes the same hand-back by hand.
The command waits `--wait` (30 seconds) for the lease and refuses, naming the session, while another one holds it; `--read` prints the lease's holder, the fence, the gate, the listener's hold and the rate limits, and changes nothing.
A hand-back that fails at SIGTERM leaves the fence up and logs at ERROR `dispatch: webhook redelivery gate: the earlier sweep's lease was not handed back; …`, naming the command.

## How a sweep decides

- Every failed delivery is asked for again, whatever status code its failed attempts carry:
  a 5xx, an attempt GitHub could not complete, and a 4xx alike (the listener's 401 for a signature it cannot check, 400 for a body it cannot use, 422 for a publish NATS refused), since what the listener cannot take now it may take later.
  The first request goes on the next sweep.
  While no attempt is `OK`, the next request waits a backoff of 2, 4, 8, 16 and 32 minutes after the one before, then 60 minutes each time: one, two, four, eight and sixteen two-minute intervals, then thirty.
  It is due nine tenths of that backoff after the claim of the request before it, since a sweep comes more than nine tenths of two minutes after the one before: so the sweep that many intervals on makes it at the latest, and the first retry is the next sweep's.
  A redelivery request GitHub refuses (for example 422) delivers nothing and is asked again on the same schedule, as is an accepted request whose redelivery never appears in GitHub's log.

- The sweep stops asking 72 hours after the first failed attempt it saw for the delivery, since GitHub keeps a delivery 72 hours, or when GitHub answers the redelivery request 404 (it no longer has the delivery).
  It logs `level=ERROR msg="webhook delivery expired undelivered"` once per delivery, with `requests`, `first_delivered_at` and `reason` (`GitHub keeps a delivery 72 hours` or `GitHub no longer has the delivery`).

- A rate-limited answer stops the sweep and does not count against the delivery (`githubrate.ClassifyLimit`).
  The sweep waits at least as long as GitHub asks, using `Retry-After` in seconds or as an HTTP date, then `X-RateLimit-Reset` when no requests remain, then a default of one minute, and at least one minute of its own, doubling on each limit met with no hour of quiet before it, up to 64 minutes.
  The wait lives in the sweep's bucket, under the key `hold` (`until`, `strikes`, `struck_at`), judged by the clock of the process that sweeps, so every sweep of the hook obeys it, whichever process runs it and after a restart.
  The sweep's backoff cap does not shorten GitHub's wait, even when `Retry-After` exceeds an hour.
  Each sweep reads the hold again right before every request it sends, so one limit stops every sweeper at its next request;
  a request already sent when another sweeper records a limit is not recalled.
  A sweep that finishes clear of a passed hold deletes it, unless another sweep struck it meanwhile.
  A sweep whose answers say the App's budget is at its floor holds every sweep the same way until GitHub resets the budget.
  It logs `level=WARN msg="webhook redelivery rate-limited by GitHub"`.
  Redelivery requests go a second apart, as GitHub asks of a large number of POSTs.

- A delivery GitHub has recorded an `OK` attempt for is never asked for again, even when a request for it was recorded as refused (an accepted request whose answer was lost).
  When the sweep had made at least one request for it, it logs `level=INFO msg="webhook delivery recovered"` once, with `requests`, the number of requests the delivery took.

- A process killed between claiming a delivery and recording GitHub's answer (a SIGKILL, an OOM kill, a lost node) leaves a claim that stands for one minute, three GitHub request timeouts.
  Until then a sweep that reads the delivery counts it `claimed_elsewhere` while the listing still carries its failed attempt, since the index holds an open delivery back until its claim can be void.
  After the claim ends the delivery is asked for again, even once its failed attempt is older than the sweep's look-back.
  If GitHub had already taken the dead process's request, its log shows the redelivery by then:
  an `OK` attempt closes the delivery with no second request, and a failed one is redelivered like any other.
  A claim whose answer could not be written logs `level=ERROR msg="webhook redelivery outcome not recorded; the delivery is decided again once its claim expires"` with `claim_expires_at`.

- Every sweep logs an INFO `msg="webhook redelivery sweep"` line, a WARN for a sweep the gate stopped once the sweeps have found it closed for more than 5 minutes ([The gate](#the-gate)):
  `failed_attempts` (the failed attempts listed), `deliveries` (the deliveries the sweep decided:
  the GUIDs of the listed failed attempts, less any it left out (below), plus the open deliveries the listing no longer returns that the index says are due, one whose claim was never answered included), `index_entries` (the entries the index read returned), and one count per outcome, which add up to `deliveries`.
  `closed` is a delivery an earlier sweep settled (GitHub recorded it `OK`, or it expired) whose failed attempt the listing still returns:
  the sweep after the one that settled it lists that attempt only while it lies within the 30 seconds below the newest attempt the sweep before judged and after that sweep's start less two minutes, or, while the look-back is widened, after that sweep's start less two minutes (below).
  `waiting` is a delivery whose next request is not due yet:
  one the listing returned, one whose index entry is keyed to the sweep's own minute with its request later in that minute, since the index is keyed by the minute and brings back only the deliveries due by it, or one whose entry the sweep adopts because a build without the sweep's index rewrote its record, which the sweep indexes again before it waits, whatever minute that entry is keyed to.
  `claimed_elsewhere` is a delivery another sweep is asking GitHub for.
  A delivery the sweep's cap of 300 requests left over is not counted; the next sweep takes it.
  One sweep also reads at most 600 pages of GitHub's listing and leaves the rest to the next, which bounds the first listing after a gap in which every delivery failed (the listener down): at 4,500 deliveries a minute six hours of it would otherwise be 16,200 requests in one sweep.
  The line also carries `widened`, `late`, `late_caught` and `max_lateness` (below).
  The listener counts the sweep's GitHub requests in `envoy_webhook_redelivery_github_requests_total`, by `call` (`list` for a page of either listing, `redeliver` for a redelivery request) and `caller` (`webhook_redelivery`, or `webhook_redelivery_late` for a delivery the look-back missed); the summary line's `answer_requests` counts the pages of `OK` attempts among its `listing_requests`.
  It counts each sweep in `envoy_webhook_redelivery_sweeps_total` by `result`: `complete` (the sweep read its whole listing), `cut_short` (a cap, a rate limit or a failed page left it unfinished, or it holds a due delivery whose index entry the next sweep's window would no longer reach, and the next sweep takes it up), `gated` (the gate stopped it, and no sweep sends anything until a Dispatch of this release holds the gate open; see [The gate](#the-gate)) or `failed` (it stopped at an error, such as NATS not connected or a key GitHub turns down).
  All four series start at 0 when the listener starts, so a `complete` series that stops rising says the sweep is no longer recovering anything, and GitHub drops a delivery nobody asks for within 72 hours.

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

- The running sweep lists from GitHub's newest failed attempt down to 30 seconds below the newest one the last complete sweep judged, by GitHub's own id and `delivered_at` (`listingLookback` in `redeliver/sweep.go`), and by time never further back than that sweep's start less two minutes.
  The 30 seconds take in an attempt GitHub logs below a newer one, such as one whose answer took up to GitHub's 10-second limit, unless an attempt GitHub lists above it already lies past the listing's end; an attempt GitHub lists above the judged one is listed whatever its time.
  A redelivery is a new attempt above every attempt the sweep that asked for it had listed, so the next sweep lists a failed answer to it, and reads an `OK` one among the `OK` attempts since the last read.
  So a sweep sends one listing request for each 100 failed attempts from GitHub's newest down to that end, and one for each 100 `OK` attempts since the last read began, less 30 seconds, however many deliveries await: nearly always one request in all, and about 35 more in the sweep after a request at 28 deliveries a second.
  A request whose answer neither listing returns, such as a redelivery that got no HTTP answer, is read for once more when its next request is due, up to 54 minutes after it, nine tenths of the longest backoff: that read-back is 382 to 2,453 pages at 700 to 4,500 deliveries a minute, and 392 to 3,484 with the `OK` attempts GitHub logs while the 600-page cap spreads it over 1 to 6 sweeps.
  The 600-page cap holds one sweep to 600 pages, and the pages it leaves are kept under `answers`, so the next sweep reads on from them and not from the newest again.
  From such a request to its next, the sweeps send about 420 listing requests for the `OK` attempts at 700 deliveries a minute and about 3,660 at 4,500, where reads that went back to the request at every sweep sent about 4,300 and 7,500.
  One such request at a time costs about 490 listing requests an hour at 700 deliveries a minute and 2,930 at 4,500; several at once cost each its own read-back while those do not overlap, and one that falls due while another is unfinished waits for it and is read back by the next.
  With their next requests spread evenly over the hour, 3 cost about 1,380 an hour at 700 deliveries a minute and 8,540 at 4,500, and 10 about 4,550 and 8,510; the cap and the 200 ms between listing requests hold one sweeper to about 9,000 an hour however many await.
  At 4,500 deliveries a minute more of them cost time instead: a read-back of 6 sweeps paced to the cap takes about 22 minutes, so from 3 awaiting at once one can be asked for again up to about 45 minutes after its next request's time, against 22 with one alone, and 3 to 6 minutes at 700 to 1,680 a minute.
  A cursor that names no judged attempt sends the sweep back to that sweep's start less two minutes by time alone.
  After a listing an earlier sweep left unfinished, the newest attempts are listed back to that sweep's start less two minutes, and at no attempt GitHub lists above the newest one that sweep judged; the rest of the unfinished listing ends at no attempt GitHub lists above the judged one either.
  While stretches an earlier sweep left unfinished wait, the newest attempts and the `OK` attempts take at most half of the 600 pages; a sweep whose newest attempts that half cuts short still moves the listing's start to its own start and keeps the pages it did not reach as a stretch of their own.
  The bucket's `listing` keeps at most four stretches, newest first, and each sweep reads each from its own page down to its own end, the oldest first, after the due deliveries below; two that start at the same page are kept as one, and past four the two oldest are kept as one, which reads again what lies between them.
  An older build reads them as one stretch, from the first one's page down past the end of each.
  To that it adds the open deliveries the listing no longer returns that its index says are due, one still owed a request and one whose claim has run out alike.
  It reads the index from two minutes before its last sweep's start up to now, and over the last three days when it has no cursor yet.
  After a gap in sweeping (the listener down, or no listener with the sweep on), the sweep resumes its listing where its cursor says, back to GitHub's three days, so a listener that takes over from another process's sweep takes up that sweep's cursor.
  The first sweep ever made, with no cursor, looks back 72 hours.

- Every sweep whose cursor names a judged attempt measures how late GitHub logs failed attempts, with no request more than it sends anyway.
  Each record keeps `seen`, GitHub's id of the newest failed attempt a sweep decided the delivery from, so a failed attempt at or below the judged attempt that no sweep decided its delivery from was logged after the listing that covered its time: it is late.
  The summary line counts those the 30 seconds caught in `late_caught`, and puts in `max_lateness` the most look-back any late attempt needed: the judged attempt's time less the oldest time the listing returned at or below it, down to that attempt, since the listing ends at the first attempt past its end and an attempt listed below that one is missed whatever its own time.
  One that needed more than 15 seconds, half the look-back, widens the look-back for a day (`widened_until` in the cursor; `level=WARN msg="webhook redelivery widened its look-back: GitHub logged a failed attempt later than the look-back allows for"` when it starts): every sweep until then lists back to that sweep's start less two minutes and logs `widened=true`.
  A late attempt a widened sweep finds past where the 30 seconds would have ended its listing is one the look-back missed: the sweep decides its delivery as any other, logs `level=WARN msg="webhook redelivery found a failed attempt the look-back missed"` with `lateness` (the look-back that would have listed it) and `outcome`, counts it in `late`, and sends any request for it under `caller="webhook_redelivery_late"`.
  A failed attempt GitHub logs more than about two minutes late lies below every listing's floor.
  A cursor a build without the measure wrote (no `measured` member), whose records hold no `seen`, and a sweep after an unfinished listing, whose undecided attempts GitHub logged on time, measure nothing.

The cursor (the start of the last complete sweep, the newest attempt it judged, its `measured` mark and until when the look-back stays widened), one record per delivery acted on, one index entry per open delivery, keyed `pending.<YYYYMMDD>.<HH>.<MM>.<GUID>` by the minute that delivery next needs a sweep, the marker that says when a back-fill last gave every open record an entry, the listing's progress and the rate-limit hold live in the JetStream KV bucket `envoy_webhook_redelivery`.
Its 72-hour TTL matches GitHub's horizon, and an index entry a sweeper died before deleting expires with the records.
A sweep that meets open records an older build wrote without entries gives each one an entry and then writes the marker, which holds the moment that sweep started, at or before the scan it read the records with.
Once that moment is further behind than the sweep's look-back, the next sweep reads every record again, so the whole-bucket read costs one sweep an hour at most for as long as those back-fills land:
a back-fill that leaves a record unindexed writes no marker, so the sweep after it reads every record again;
a sweep that reads a cursor an older build wrote — one carrying no mark of this build's — back-fills at once rather than waiting out that hour.
The sweep opens the bucket at the start of every sweep, over the listener's NATS connection at that moment, not at boot: a sweep while NATS is down is skipped and logged as failed, and a sweep after the listener replaced a closed connection opens the bucket on the new one.
A compare-and-swap claim, written before the request and replaced by GitHub's answer after it, keeps two listener pods that sweep at once, as a rollout makes for a moment, from requesting the same attempt twice.
