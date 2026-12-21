---
title: CI repair
---

Dispatch's CI repair reads from GitHub the one CI object that a later event proves the record owes, and publishes GitHub's answer on the CI lane, where the [CI intake](/legion/dispatch/server/ci-intake/) applies it.
It runs in each pass of the delivery reconcile, before the pass reads the delivery settings, so it runs where no delivery is configured.
It writes none of the record: the view `ci_repair_needs` works out what is owed from the record's rows each pass, and the step keeps no queue, timer or row of its own. Its one write is the check-state mark (`check_states_owed`) of each pull request whose head or former head a need gave up at, since a give-up changes what that head reads (the `repair_gave_up` gap) and no message writes it.

## What it reads

Each row of `ci_repair_needs` is one object a need owes, with the time the need began (its origin):

1. a check run still open after its suite's current completion, or its suite's newest workflow-run attempt, was stored completed;
2. a GitHub Actions suite a held run names that the record lacks or holds open, once its newest attempt's workflow run is stored completed;
3. a completed suite short of its newest attempt's runs: one `filter=latest` listing of its runs, 100 to a page;
4. a run the record holds unresolved;
5. a run, suite or status context stored from a marker: for a status, one GraphQL query of the context's newest status at the commit;
6. a completed workflow job whose check run the record lacks or holds open;
7. an attempt missing below a workflow run's newest stored attempt;
8. a completed GitHub Actions suite with no workflow run: the run its runs' URL names;
9. at a head with no delivery for 10 minutes, one open object: a run, an attempt or a suite the record lacks;
10. a suite's newest attempt held open while the suite's current completion is that attempt's.

Needs 1 to 8 are of the heads someone can still ask about: the head and former heads of each open pull request, and the head of each pull request merged in the last 30 days.
Need 9 is of the open pull requests' heads, the merged ones' final heads, and the merge-group and default-branch push heads of the last 30 days, never a former head of an open pull request; need 10 of any head.

## When it reads

A need never read is due at its origin plus a grace of 2 minutes (need 6 after a completed job, needs 1 to 3, 7, 8 and 10 after the proof), at once for needs 4 and 5, and for need 9 at the object's own last delivery plus 12 minutes.
After a read, the need is due again at the read plus the larger of 10 minutes and the time from its origin to the read, at most 6 hours.
24 hours after its origin, with a read since, the need gives up: no more reads, the record's reader names the object's `repair_gave_up` gap, and the step's first pass after the give-up owes the check states of each pull request whose head or former head that is, so their settles read it.
A completion's proof time is its newest delivery or newest read that held the object, 200 with a whole body (`ok_read_at`); a failed read moves only the read time the next wait counts from, so it never moves an origin back.

A pass reads only needs due by the intake's cutoff: the oldest message the intake has not committed, or now when it holds none.
It reads nothing while `dispatch-ci` holds messages and the intake has committed nothing for 2 minutes.
A pass reads each object once, under its earliest due need, and at most one need-9 object a head, an object that can hold the listener's settlement (GitHub Actions' or of no App) first.
It spends at most 100 GitHub requests, one an object and one a listing page, never-read needs first; the GitHub client counts every request it sends, a token mint and a redirect included, and refuses each past the budget, so a read it cuts waits for the next pass.

Every request carries `User-Agent: envoy-dispatch-ci-repair`, and Dispatch's rate counter counts each under the caller kind `ci_repair`.

## Metrics and logs

- `envoy_dispatch_ci_repair_answers_total{need, result}`: each repair answer the intake applied, `changed`, `nothing_new` or `failed`; a listing counts `listed` for each run and its result once, on its last message.
- `envoy_dispatch_ci_repair_gave_up_objects{can_hold, head_open}`: the objects whose need gave up.
- `dispatch ci repair: gave up`, once an object at a head, with its need and origin; `dispatch ci repair: pass`, each pass, with its cutoff, due count, reads and requests. A process finds a new give-up against the give-ups its previous successful pass found, so a need first read more than a day after its origin, which gives up the moment it is read, is logged too. The set is the process's own: when the reconcile lease moves to another Dispatch process, or the process restarts, its first pass logs and owes the give-ups of the last 24 hours again, a duplicate line and mark and nothing more.

The test build (`testhooks`) shortens every wait to `DISPATCH_TEST_CI_OVERDUE_AFTER` where it is set; the production build has no such setting.

## Rollback

A repair answer with no body about an object the record lacks leaves a stub row.
A build before the repair reads a stub as a whole row and refuses its nulls, so before the image moves back past the release that brings the repair, delete the stub rows:

```sql
delete from ci_check_runs where stub;
delete from ci_check_suites where stub;
delete from ci_workflow_runs where stub;
```

A stub holds only read facts, so the repair reads those objects again after a roll forward.
The migration's down file restores the schema; it stops at its first statement while a stub row remains.
