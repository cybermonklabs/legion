---
title: CI repair
---

Dispatch repairs CI copies that the broker no longer retains.
It uses a retained receipt to name each missed GitHub object, and publishes GitHub's answer on the CI lane for the intake to apply.

## What proves a loss

Before advancing its committed checkpoint, the intake compares the next sequence with the first retained sequence of `ENVOY_CI_COPIES`.
A lower checkpoint proves a lost prefix only in the same stream incarnation.
A lost sequence does not on its own name a CI object.

For a lost prefix, the intake stores a durable cursor before it advances its checkpoint.
Recovery waits for the receipt intake to catch up to the retained boundary.

A retained copy or a gap in numbering alone does not authorize a read.
A stream identity change or insufficient receipt coverage leaves the record unknown; older receipts cannot authorize recovery in a replacement stream.


## How it reads

Each delivery reconcile pass scans at most 128 candidate receipt rows and sends at most 100 GitHub requests, including credentials and redirects.
It sends object requests one at a time under the existing reconcile lease.
The durable cursor resumes unfinished work; it stays open for late receipts during the coverage window.

The repository's App authorizes the read.
Check runs, suites and workflow jobs are read by object ID; workflow runs by ID and attempt; commit statuses by repository, commit and context.
A commit status is read with one GraphQL query that asks for its own cost (`rateLimit` `cost`), so its receipt is priced in points from its own answer, not from the change in the installation's observed total, which another caller's queries move too.
Duplicate receipts do not repeat a read that may have reached GitHub.
Denied, rate-limited or unusable answers leave the receipt unread.
The receipt of a copy on `ENVOY_CI_COPIES` is covered only by a matching answer or by its own delivery, applied by the CI intake; a full backfill does not cover it.

A read GitHub refuses with a rate limit reaches the repair as that limit and not as GitHub's answer, so the repair publishes nothing for it.
Such a refusal is any 429, with or without rate-limit headers, a 403 whose headers or body name the limit, or a status query answered 200 whose errors entries name the limit or whose headers ask for a wait while it holds no status.
A 403 or 429 counts whether its body arrived whole or was cut off, once what names the limit has arrived, even inside a string GitHub cut off, and a cut-off 200 counts once a whole top-level message or a whole type or message of an errors entry names the limit.
A body is cut off when GitHub ends the transfer before its declared length, or when the JSON object it starts does not parse to its end.
In an answer to the status query, a type or message counts as its value after GitHub's JSON escapes are decoded.
The error of a cut-off 403 or 429 says how many bytes of its body arrived, and no reader takes those bytes for GitHub's whole refusal.
The client records a hold that later requests under the same limit check before they go out.
The hold lasts the refusal's `Retry-After`, else the time to its `X-RateLimit-Reset` when no request is left, else a minute.
A secondary limit that a query sent with an installation token meets also holds the App's queries for that wait, and strikes the installation: the installation's requests are held for at least a minute, even when `Retry-After` names less.
Each further strike within an hour of the last doubles that minute, up to 64 minutes, and a strike never shortens a hold already recorded.
A status query GitHub answers with its data while asking for a wait before the next query, as it answers the query that spends the last point, is read, and the wait holds the next query.

## The request budget

Every request of the repair's GitHub client is counted before it is sent, a credential or a redirect's hop included.
The count is kept per key in `ci_repair_calls`, one row for each key and database minute.
An installation's key is its id; key 0 counts each request the App's own key signs, such as an installation lookup or a token mint.
An admission takes its key's lock, reads the database clock once, and sums the key's rows from 62 minutes before its own minute on, 63 rows, rows ahead of it included.
It admits the request only below the key's allowance, and adds it to its own minute's row before the request is sent.
An installation's allowance is 1,500 unless `ci_repair_allowances` holds another value, at most 2,000; key 0's allowance is 600.

The 63 rows hold every count of the writes GitHub can see in one hour.
A write may follow its count by up to 30 seconds, and one row holds up to 60 seconds of counts, so the counts of the writes in any real hour fall within 3,600 + 30 + 60 = 3,690 database seconds.
The current minute and the 62 before it span at least 3,720 seconds.
This holds while each host's clock stays within 25 seconds of true time, a premise no measurement here checks; the pass log's `u1` shows only that the database and the host agree.

The count fails closed: a request it cannot count is not sent.
That covers a database that does not answer, a key's lock not taken within 2 seconds, a commit that answers an error, a read of the recorded holds that fails, a credential that names neither the App nor an installation, and a hop to another origin than the API's.
When the database clock stands more than 5 seconds outside the host's readings around it, the admission charges the key its largest allowance and refuses.
Each admitted request dials a connection of its own, writes only within 30 seconds of its count, closes with a reset, and is never sent again.

A refusal under an installation's key stops that installation for the rest of the pass: a rate limit GitHub answered, a recorded hold, or the installation's allowance.
The pass pins its cursor before the receipt the refusal stopped, the first pin only, and goes on with the receipts of other owners.
Any other refusal stops the pass, such as the pass budget, key 0's allowance, the clock, the fence or a count that failed.
The cursor then stays at the last receipt read, so the next pass reads the refused receipt first.
A read whose request was refused before it was sent releases its claim, and a later pass reads its receipt.

## The fence

The fence is the one row of `ci_repair_open`.
It ships closed, and a closed fence admits nothing, so a build of this release sends no repair request until an operator opens it.
`envoy-dispatch ci-repair open` opens it, and the meter admits requests 62 minutes after the open.
The open refuses, and says why, while the database clock disagrees with the host's, while the registry of server processes holds no live row, or while a live row runs a build that does not count its requests.
`envoy-dispatch ci-repair close` closes the fence at once.

The meter admits a request only while it sees this process's own live row in the registry, and while that row's last heartbeat succeeded.
A process registers before it serves only with `DISPATCH_MIGRATE_STEP` on; with it off, the process registers after it starts to serve, and its meter admits nothing until then.
Each process adds its build to `ci_repair_open.builds` in the transaction that registers it.
An admission that sees a live row of a build not in that list closes the fence, so an image rolled back past this release stops the repair at the next request.

### Cutting over

1. Roll the release out to every process.
2. Run `envoy-dispatch ci-repair open`; it refuses while any live process runs an older build.
3. Until 62 minutes after the open, each pass logs `pass_stop=closed`.
4. After that, watch each pass's `pass_stop`, `u1` and `p_owner`, and each key's budget line.
5. To stop the repair, run `envoy-dispatch ci-repair close`.

### Raising an installation's allowance

An installation's allowance F may be raised, to 2,000 at most, only when its census busiest hour L satisfies L + F + 600 ≤ 10,500.
For F = 2,000 that means L ≤ 7,900.
The census of 28 December 2026, 20:00 UTC, read L for the two installations that the repair reads:

| Installation | L, clock hour | L, rolling hour |
|---|---|---|
| 171974194 | 3,177 | 3,295 |
| 177587497 | 4,283 | 4,602 |

An operator raises it with one statement, which names the reason:

```sql
insert into ci_repair_allowances (installation_id, calls, set_at, reason)
values (<installation>, 2000, now(), '<census and its hour>')
on conflict (installation_id) do update set calls = excluded.calls, set_at = excluded.set_at, reason = excluded.reason;
```

## Logs and metrics

- `dispatch ci loss recovery: unknown`: the reason Dispatch cannot prove recovery coverage.

- A proven prefix with incomplete receipt coverage uses the existing `dispatch-ci-intake-gap` ERROR alarm, with reason `receipt_window_incomplete`.
  The durable cursor records that outcome before Dispatch emits the alarm.

- `dispatch ci loss recovery: scan`: the proven range and the receipt rows scanned and processed in the pass.
  An empty scan is not proof that every sequence held a recoverable receipt.

- `dispatch ci loss recovery: receipt remains unread`: a candidate could not produce a usable answer.
  After a request for a lost object may have reached GitHub, the repair does not ask again for that loss, whatever GitHub answered.
  So after `dispatch ci loss recovery: receipt remains unread`, expect a new read only where the request was never sent.

- `envoy_dispatch_ci_repair_answers_total{need, result}`: the answers applied by the CI intake.
  Receipt recovery uses need `11` and the `envoy-dispatch-ci-repair` user agent.

- `dispatch ci loss recovery: pass`: one line each pass.
  It names the pass's `duration_s`, `requests`, `mean_request_ms`, `p95_request_ms`, the receipts `scanned`, and `pass_stop`, the reason that stopped the pass, empty where none did.
  `fence` and `open_since` give the fence as the pass found it, and `scan_path` is `prefix` on the dedicated copy stream, `legacy` otherwise.
  `app_calls_pass`, `app_calls_rolling` and `app_mints_pass` count key 0.
  `u1` is `ok`, or `charged` where a clock check charged a key, with `clock_offset_ms_max`.
  `p_mint=inferred` marks the premise that a token mint is billed to the App alone, and `p_owner` is `violated` where one installation served more than one owner (`owners_per_installation_max`).

- `dispatch ci loss recovery: budget`: one line each key a pass used, with `installation` (`app` for key 0, `pass` for the pass's own refusals).
  It gives the key's `allowance` and its `set_at`, `calls_pass`, `calls_rolling`, `refusals` by reason, `held_read_failed`, `hold_record_failed`, `ambiguous_commits`, `lock_wait_ms_max`, `write_wait_ms_max`, `reused_connections`, `redirect_hops`, and the process's `release` and `host`.

- `dispatch ci loss recovery: stopped`: one line each stop, with its `scope` (`installation` or `pass`), `installation`, `owner`, `reason` and `wait_s`.
  It names the receipt's `repo` and `raw_seq`, the cursor's `pinned_at`, and `claim`: `none`, `released` or `kept`.

- `envoy_dispatch_ci_repair_calls_total{installation}`, `envoy_dispatch_ci_repair_refusals_total{installation, reason}`, `envoy_dispatch_ci_repair_stops_total{scope, reason}` and `envoy_dispatch_ci_repair_pass_seconds`.

## Rolling back past the stub rows

Before you move Dispatch's image back past migration `20261223055212`, stop every process of this build, then delete the rows whose `stub` is true from `ci_check_runs`, `ci_check_suites` and `ci_workflow_runs`.
An older build cannot read a stub's nulls, so it parks each later delivery of that object.
A stub holds only the facts of a read, so the deletion loses no CI result.
