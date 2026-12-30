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

Each delivery reconcile pass scans at most 128 candidate receipt rows and has a budget of 100 GitHub requests, including credentials and REST redirects.
GraphQL redirects spend from the budget when the repair has a live rate reading for the request. Without a reading, the hops share the original query's slot.
It sends object requests one at a time under the existing reconcile lease.
The durable cursor resumes unfinished work; it stays open for late receipts during the coverage window.

Dispatch stops sending a repair request when any live reading for its installation and resource is at 60% of its limit, including repair requests whose charges are still pending.
The rate sampler and the responses Dispatch already receives supply these readings.
When Dispatch has no live reading for that resource, the pass limit and GitHub's refusal holds govern the request.
A sent repair request whose answer does not show a charge can spend one place under the ceiling for at least an hour.

The repository's App authorizes the read.
Check runs, suites and workflow jobs are read by object ID; workflow runs by ID and attempt; commit statuses by repository, commit and context.
A commit status is read with one GraphQL query that asks for its own cost (`rateLimit` `cost`), so its receipt is priced in points from its own answer, not from the change in the installation's observed total, which another caller's queries move too.
Duplicate receipts do not repeat a read that may have reached GitHub.
Denied, rate-limited or unusable answers leave the receipt unread.
A receipt stays for as long as nothing covers it.
Once its own message is applied, the next delivery reconcile pass deletes it, with three exceptions.
A receipt whose message is still held in part stays until the rest is applied.
A receipt whose object a repair has read stays until it is 72 hours old, so that a later receipt of the object does not repeat the read.
A receipt whose message was applied more than 4 days ago stays until it is 72 hours old too, because Dispatch could forget that message before the stream stops sending the receipt again.
The receipt of a copy on `ENVOY_CI_COPIES` is covered only by a matching answer or by its own delivery, applied by the CI intake; a full backfill does not cover it.

A read GitHub refuses with a rate limit reaches the repair as that limit and not as GitHub's answer, so the repair publishes nothing for it.
Such a refusal is any 429, with or without rate-limit headers, a 403 whose headers or body name the limit, or a status query answered 200 whose errors entries name the limit or whose headers ask for a wait while it holds no status.
A 403 or 429 counts whether its body arrived whole or was cut off, once what names the limit has arrived, even inside a string GitHub cut off, and a cut-off answer at any other status counts once a whole top-level message or a whole type or message of an errors entry names the limit.
A body is cut off when GitHub ends the transfer before its declared length, or when the JSON object it starts does not parse to its end, so a cut-off 200 whose only sign of a limit is a wait header holds nothing.
Every refusal is judged on the decoded text of its body when the body is JSON, up to where GitHub cut it off inside a string, and on its bytes otherwise.
Wording in a body that is not JSON names a limit only at a 403 or 429.
The error of a cut-off 403 or 429 says how many bytes of its body arrived, and no reader takes those bytes for GitHub's whole refusal.
The client records a hold that later requests under the same limit check before they go out.
The hold lasts the refusal's `Retry-After`, else the time to its `X-RateLimit-Reset` when no request is left, else a minute.
A secondary limit that a query sent with an installation token meets also holds the App's queries for that wait, and strikes the installation: the installation's requests are held for at least a minute, even when `Retry-After` names less.
Each further strike within an hour of the last doubles that minute, up to 64 minutes, and a strike never shortens a hold already recorded.
A status query GitHub answers with its data while asking for a wait before the next query, as it answers the query that spends the last point, is read, and the wait holds the next query.

The down file of migration `20261223055212_ci_stub_rows` serves only a rollback of Dispatch below its [rollback floor](/legion/dispatch/server/processes/), which is not supported.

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
