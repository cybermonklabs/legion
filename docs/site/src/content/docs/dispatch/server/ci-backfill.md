---
title: CI backfill
---

`envoy-dispatch ci-backfill` reads the CI of commits from GitHub, and publishes what it reads for the [CI intake](/legion/dispatch/server/ci-intake/) to apply.
It reads each head that no backfill has covered since the latest activation of the [CI lane](/legion/dispatch/server/ci-lane/), and each covered head whose CI record is not whole.
So it also reads an uncovered head whose record reads whole: if a new check suite starts on an old commit, the record can hold that suite alone, and nothing in it tells of the older results.
It reads the head and the former heads of each open pull request, the head of each pull request merged in the last 30 days, and the newest merged commit of each open issue in each repository, however old that commit is.
It lists those heads once, when it starts, and skips a head that needs no read any more by the time it reaches it (`ci-backfill: head whole before read`).
It reads first the heads of the open pull requests and the merged commits that open issues need, and [permits `ci-lane serve`](#the-order-and-when-a-run-is-complete) once it has read them.
It writes no table of the record.
With [`--compare`](#comparing-the-record-with-github) it reads nothing into the record, and names each place where the record differs from GitHub.
The server never runs it: run it as a Kubernetes Job, as [Starting a run](#starting-a-run) says.

Run it:

- once, at the deploy of the release that brings the CI record's repair step;

- again in full after a recorded lane gap whose loss the repair could not name, which it logs with the reason `receipt_window_incomplete` or as `dispatch ci loss recovery: unknown`, an outage of the CI lane, a rollback of the webhook listener, or a rollback of the listener's CI copies; where the [CI lane](/legion/dispatch/server/ci-lane/) asks for a new activation, run it after that activation;

- with `--statuses-only`, to repair by hand after a recorded lane gap whose loss the repair could name.
  This is no routine step, since the repair reads those statuses by itself ([CI repair](/legion/dispatch/server/ci-repair/)); it is for the heads that the repair left held, which its ERROR line `dispatch ci repair: the reads after a gap ended` counts.
  The run reads only the status list of each open pull request's current head whose record holds a row and is not whole.
  A head whose record holds no row is left to the full run:
  a gap may have lost every event of it, and its statuses alone would make it read whole with its check runs, suites and workflow runs never read.

- with `--needed` once an hour after `ci-lane serve`, and once with `--needed=all`, as [The commits that issues need](#the-commits-that-issues-need) says.

One backfill runs at a time.
Each form but `--compare` holds a lock in the database for as long as it runs.
A second one reads nothing, prints `ci-backfill: another backfill runs, so this run reads nothing` and exits 2, or 0 with `--needed`, whose next hour does its work.
The lock ends with the process, so a run that dies does not hold up the next one.
A run that is started again goes on where the last one stopped, because it does not read a covered, whole head again.
It does read each head that is new since then, once.
So where a commit cannot wait for a full run that still reads old heads, stop that run, read the commit with [`--head`](#reading-one-commit), and start the full run again.

The command refuses to start, in each form but `--compare`, before the CI lane's first activation, while the lane is suspended, and until the database's clock is more than 10 minutes past the latest activation's time ([CI lane](/legion/dispatch/server/ci-lane/)), so its listing includes the heads pushed within the activation's 5-minute margin.
It exits 2 then, and names the time after which it starts.
As long as Dispatch does not answer from its record, `--needed` reads nothing and exits 0 instead.

## The order, and when a run is complete

The run reads the installations of the GitHub App side by side, each at its own [pace](#the-pace).
One that waits for its limit does not stop the other.
In each installation a full run reads in this order, in each group from new to old:

1. the heads of the open pull requests;

2. for each open issue, the newest commit that it merged in each repository, which is the one that the issue's checks read: a pull request that the issue only links counts too;

3. the heads of the other merged pull requests;

4. the former heads of the open pull requests.

Once the first two groups are read in every installation, the run waits until the CI intake has applied the answers.
Then it records the full backfill of the activation, which [`ci-lane serve`](/legion/dispatch/server/ci-lane/) asks for, and prints:

```
ci-backfill: complete: every head of an open pull request is read, and the newest merged commit of each open issue in each repository, so `ci-lane serve --generation <N>` is permitted; the run goes on with the other heads
ci-backfill: open heads: <n> read, <m> not whole, <r> with a suite running now
ci-backfill: needed by open issues: <n> merged commits, <m> not whole, <r> with a suite running now
ci-backfill: head still not whole: <owner/name> <sha>: <reason> (needed by <KEY>, <KEY>)
```

`<m>` counts the commits that the record does not hold whole although the run read them.
A check there reads unread after the switch, so the last line names each of them, why it is not whole, and the open issues that need it.
To read one such commit again, or one that no group holds, use [`--head`](#reading-one-commit).

An installation goes on with its other groups without waiting for that, and nothing that happens there takes the record back.
Until the run has reached a commit of the third group, a check there reads unread, which holds back only an issue that is opened again or that links the pull request later.
An unread commit never counts as passed.

A read that failed, or an installation that the run stopped, in the first two groups prevents the record: the run prints `ci-backfill: not complete: <n> heads of open pull requests were not read, <k> merged commits that open issues need were not read, so this run records no full backfill`, and goes on.
Run it again.

These do not prevent it, and the run names each commit:

- GitHub answers 404 for the repository or the commit, or 422 with `No commit found for SHA` for the commit (`ci-backfill: GitHub answers not found: <owner/name> <sha>: …`); any other 422 is a read that failed;

- the head is still not whole after the read (`ci-backfill: head still not whole: <owner/name> <sha>: <reason>`), also where GitHub answers 404;

- the head has more than 10 pages of statuses (`ci-backfill: head's status list stopped at 10 pages: <owner/name> <sha>`).

With `--statuses-only`, `--needed` or `--head` the run records no full backfill.

GitHub's list of a commit's workflow runs gives only the newest attempt of a run that was started again.
So the run also reads each earlier attempt of such a run, and which check runs the newest attempt holds.
Without them a check that failed and then passed would stay unread.

## Reading one commit

`envoy-dispatch ci-backfill --head <owner/name>@<sha>` reads one commit as a full run does, however old it is, and whether or not a pull request or an issue needs it.
It takes the whole commit id, which has 40 digits, or 64 in a SHA-256 repository, and no other flag, and it permits nothing.
Use it after the switch where an issue cannot close because a check reads unread: at a commit that the full run named as not whole, and at a commit that no run listed, such as the merged commit of an issue that was closed during the backfill and is opened again.
A commit that is whole and that a backfill has covered since the activation is not read again.
What GitHub no longer holds, such as a commit in a deleted repository, this cannot repair either: the check then needs a result that a person or an agent records.

## The commits that issues need

An issue can come to need a commit that merged before the record began, for example when somebody links an old pull request to it or opens it again.
The record holds nothing of that commit, so its checks read unread and the issue cannot close.
No event comes for it, and the repair of lost objects starts only from an object that the record holds.

`envoy-dispatch ci-backfill --needed` reads these commits as a full run does, at the same [pace](#the-pace).
It takes the newest commit that each open issue merged in each repository.
Of those that no backfill has covered since the latest activation it reads a commit in three cases:

- the record holds nothing of it;

- its pull request merged before the activation;

- the record holds facts of it from before the activation, as where an earlier run stopped at it.

It reads no head of an open pull request, and no other commit that merged after the activation, because events and the [repair](/legion/dispatch/server/ci-repair/) finish those.

Run it once an hour.
Until Dispatch answers from its record (`ci-lane serve`) it reads nothing, says so and exits 0.
It exits 1 if it could not read a commit, and the next run reads that commit again.
A commit that GitHub does not hold, or holds no CI for, is no failure; the run names it each time, with the issues that need it:

```
ci-backfill: head still not whole: <owner/name> <sha>: GitHub answers not found (needed by <KEY>)
ci-backfill: GitHub holds no CI for: <owner/name> <sha> (needed by <KEY>)
```

`envoy-dispatch ci-backfill --needed=all` also reads the commits of the closed issues whose Verification document has a check that CI proves (`ci_check`), after those of the open issues.
It reads each of these commits that no backfill has covered since the activation, also one that merged after it.
A closed issue's page reads its results from the same record, and a full run leaves out a commit that merged more than 30 days ago.
Run it once for an activation, before `ci-lane serve` or right after it: it does not wait for `ci-lane serve`.

`--needed` takes no other flag, and `--needed=all` takes only `--pause-at`, `--resume-below` and `--no-event-store`.

## Starting a run

[`ci-backfill-job.jq`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/ci-backfill-job.jq) writes the Job from the Deployment of Dispatch's app, so the run reaches the database, NATS and GitHub as the app does:

- the pod runs as the app's service account, with the app's pod security context;

- the app's Cloud SQL Auth Proxy, the init container `cloud-sql-proxy`, runs beside the command and stops when the command ends;

- the command runs on the app's image, with each setting it reads that the app's container sets, such as `DATABASE_URL`, `NATS_URLS`, `ENVOY_ALLOW_REMOTE_NATS`, the NATS credential's file, `DISPATCH_APP_CLIENT_ID` and `DISPATCH_APP_PEM_B64`, each set as the app sets it: a value from a Secret stays a reference to that Secret, so the Job holds no secret;

- the pod mounts the app's volume of the NATS credential, the projected token or the seed, where the app mounts it.
  If the app sets `ENVOY_MESSAGE_ID_KEY_FILE`, it also mounts that file's volume at the app's path.

The Job takes nothing else of the app.
Its `backoffLimit: 0` and `restartPolicy: Never` keep Kubernetes from starting it again.

Run the commands below from a checkout of the release that is deployed, with a login that may read the Deployment, create Jobs and read their logs in Dispatch's namespace.
Where a deployment gives that only through a cluster-admin entitlement, take the entitlement first, as the deployment's own runbook says; the one-off pod needs the same login.

```sh
kubectl -n <namespace> get deployment <hostname> -o json |
  jq -f packages/envoy/cmd/dispatch/ci-backfill-job.jq --args -- --hours <HH-HH> |
  kubectl -n <namespace> create -f -
```

`<namespace>` is Dispatch's namespace, and `<hostname>` names the app's Deployment.
What follows `--args --` is the run's own arguments, the only values to fill in:

- `--hours <HH-HH>`, or nothing to send in every hour ([The window](#the-window));

- `--statuses-only`, to repair by hand after a recorded lane gap whose loss the repair could name;

- `--needed` or `--needed=all` alone, to read [the commits that issues need](#the-commits-that-issues-need);

- `--head <owner/name>@<sha>` alone, to [read one commit](#reading-one-commit);

- `--compare` alone, to [compare the record with GitHub](#comparing-the-record-with-github).

`kubectl create` prints the Job's name, `job.batch/dispatch-ci-backfill-<suffix>`.
Read the run's output, its last line among it, with `kubectl -n <namespace> logs job/dispatch-ci-backfill-<suffix> -c ci-backfill`.

The Job reaches NATS where the app reaches it in the cluster (`natsInCluster`) and the hub's NetworkPolicy admits Dispatch's namespace.
Where the app's container sets `ENVOY_NATS_SOCKS5_PROXY`, the Job cannot reach NATS: the front door's NetworkPolicy admits the proxy's port from the app's and the listener's pods alone.

## The window

`--hours HH-HH` limits the run to those UTC hours of each day, from the first up to the second: `00-06` sends from 00:00 to 05:59, and `22-04` wraps past midnight.
Outside the window the run sends no request, and it goes on when the window next opens.
Without `--hours` it sends in every hour.
Choose the hours in which the installations' own use is lowest, because the run waits once they have used their share.

## The pace

The run sends at most one request a second for each installation.
It waits for an installation's reset while the installation has used a share of its limit in the running hour, whoever used it:

- 50 % or more, before a request for the head of an open pull request or for a merged commit that an open issue needs;

- 40 % or more, before a request for any other head.

Neither share is higher, because Dispatch's own repair of lost objects stops at 55 % of the same limit ([CI repair](/legion/dispatch/server/ci-repair/)).
It reads GitHub's count from every answer (`X-RateLimit-Limit`, `X-RateLimit-Remaining` and `X-RateLimit-Reset`).
It stops an installation whose answer carries no `X-RateLimit-Limit` or `X-RateLimit-Remaining`, with `ci-backfill: <owner>: GitHub's answer carried no X-RateLimit-<name>`.
Every request it sends carries `User-Agent: envoy-dispatch-ci-backfill`.

The run's answers go to the stream that webhooks come in on, `ENVOY_NOTIFICATIONS`, which refuses every new message at its byte limit.
So before each head and each request the run asks NATS how many bytes that stream holds, and at 55% of the limit it stops every installation, with `ci-backfill: <owner>: the stream of the answers holds <bytes> of its <limit> bytes, and a backfill stops at 55 %`.
That is below the 60% at which the repair of lost objects stops ([CI repair](/legion/dispatch/server/ci-repair/)), because nobody waits for a backfill.
The run then exits 1, and records no full backfill if heads of the first two groups are left.
Run it again once the stream has room, which comes only as messages reach 72 hours: the next run reads the heads that this one did not cover.

The event store reads the same stream with the consumer `clickhouse-notifications`, and a long run can send more than it takes.
So a full run, `--needed=all` and `--statuses-only` pause while the event store is behind:

- The run pauses when the event store has not acknowledged 300 messages, those that still wait for it included, or when the oldest of them may be 30 seconds old.
  The run asks before each request and before each single message, and counts the messages that it has sent since its last reading, so its own messages never make the 300.

- It starts, and goes on, once there are under 150 and the oldest is under 15 seconds old.

- It also pauses while the state cannot be read, a missing consumer included, and stops the installation once that has lasted 10 minutes without a break.
  A reading that takes a second or more counts as one that failed.

- While the stream has not acknowledged a message, no other message goes out, in any installation, and each of up to three repeats needs room too.
  After the fourth attempt the run stops that installation, and counts the message as waiting until the run ends, because the stream can still store it.

The run knows only the highest age that the oldest message can have: it is the time since the run last read a stream whose last message the event store has acknowledged by now.
So a run that finds unacknowledged messages when it starts pauses for a moment.

A paused run starts no request to GitHub and publishes nothing, in any installation, and reads the state about once a second.
A page that had its turn just before the pause is still asked for, at most one in each installation, with the requests for its token, and its answer waits.
It keeps what it has read from GitHub and publishes it when it goes on.
The hub delivers a message to the event store again and again until the event store acknowledges it, so one message that it can never store keeps a run paused until somebody stops the run.
Only a message that the stream has not acknowledged can still come in during a pause, and the run has counted it.
The flags `--pause-at N` and `--resume-below N` set the two numbers of messages, 300 and 150 where they are not given, and no flag sets the two ages.
`--resume-below` takes 10 or more, because a paused run also counts its own next message and each message that an installation gave up, and `--pause-at` must be greater than it.
The run names its limits in its first line, and then writes one line when it pauses and one when it goes on:

```
ci-backfill: this run pauses at 300 messages that the event store has not acknowledged, or when the oldest may be 30s old, and goes on below 150 and 15s
ci-backfill: paused: the event store has not acknowledged <n> messages, the oldest at most <duration> old
ci-backfill: goes on: the event store has not acknowledged <n> messages, the oldest at most <duration> old
```

`--needed` and `--head` read few commits and do not pause.
Where nothing reads `clickhouse-notifications`, give `--no-event-store` to the forms that pause.
The listener makes that consumer by itself, so it can exist without a reader, and then the run would never go on.

## The last line

Once the CI intake has applied the answers, the command looks in the record whether each head that it read is whole now.
At the end it prints its last line:

```
ci-backfill: started <RFC 3339>, last call <RFC 3339 or none>, <l> heads listed, <n> heads read, <s> heads whole before read, <v> heads covered after the activation, <h> open heads still held, <m> objects published, <c> GitHub calls, <w> heads still not whole, <r> heads whose only gaps are suites running now, <k> heads GitHub holds no CI for, <u> status contexts the list did not reach, <p> heads whose status list stopped at 10 pages; window <window>; <owner>: limit <limit>; <owner>: limit <limit>
```

`<l>` counts the heads someone can still ask about (with `--statuses-only`, the open pull requests' current heads; with `--needed`, the merged commits that issues need), and `<n>` those of them whose read the run began; `<s>` counts those that it skipped because they needed no read any more by then.
A head whose only gaps are suites running now counts in `<r>` and not in `<w>`: CI that started after the run read the head is still running.
A full run reads the status list to its end, and `--statuses-only` until it has seen every context the record holds at the head, or to its end where the record holds none, both at most 10 pages: `<u>` counts the held contexts it did not reach, and `<p>` the heads whose list it stopped at 10 pages.

After an activation of the CI lane, the record holds what it cannot prove was made after the activation.
A stored fact counts as made after only when GitHub's time for it is more than 5 minutes past the activation's time:
a status's `created_at`, a check run's suite's `created_at` (never the run's `started_at`, which its App sets), a suite's `created_at`, and a workflow run or job's own attempt's `run_started_at`;
a fact with no such time counts as before.

- A name or context whose newest stored fact was made before reads `before_activation` until a newer fact of it made after arrives, or a full run covers its head.

- The head of such a fact, or of a status a newer one replaced, is held as a whole (`head_before_activation`, which touches every name) until a full run made after the activation covers it:
  the run reads the head's check runs, suites and workflow runs, and its status list to the list's end (no next page;
  a last page of exactly 100 statuses with no next page is the end) within 10 pages, whatever contexts the record holds, and then publishes one `lane_start_cover` answer, after every other answer of the head, naming each of them.
  The CI intake records the cover once each of those answers is applied.
  A list cut at 10 pages, a failed page or a failed read publishes no cover, and the head stays held; `--statuses-only` covers none.
  `<v>` counts the heads covered.

- `<h>` counts the open pull requests' current heads still held after the run, those the run did not list among them, such as a head whose pull request reached Dispatch after the run listed its heads.
  An exit code of 0 does not mean that the record is complete.
  Run the backfill again while `<h>` is not 0, until a run that was not stopped early no longer lowers it, and fails only heads that the run before failed too: a head whose status list is cut stays held on every run.
  Of each context the run publishes its newest status alone, the first status of it the list names, without the creator the list gives: the record keeps none.
  An installation that was stopped is marked so after its limit, with the number of its heads the run did not read.
  The command exits 1 if an installation was stopped or a read failed, also where it has recorded the full backfill before that.

## Comparing the record with GitHub

`envoy-dispatch ci-backfill --compare` shows, before Dispatch answers from its own record, where that record differs from GitHub.
It writes nothing to the database or to GitHub.
It connects to NATS as the server does: its App calls hold for each App limit that the listener's [webhook redelivery](/legion/dispatch/server/webhook-redelivery/) sweep still owes Dispatch, as Dispatch's own App calls do.
It records and clears no such limit; its one write to NATS is the redelivery bucket's probe of the NATS server's clock, which a carry makes to measure a limit's age.
Before its first App call it waits, at most 12 seconds, until its watch of the redelivery hold has read the hold once, or has found no bucket or no connection.
If the watch has not read the hold by then, its App calls go out one at a time until it has.
It also runs where NATS is not configured or does not connect, as it did before it connected to NATS.
It then prints `ci-backfill: <error>; the comparison's App calls go out one at a time, with no watch of the webhook redelivery hold`, and compares against the database and GitHub.
Its App calls then go out one at a time, and the first one that GitHub refuses holds the rest.
The limit of that: an App limit that the listener's sweep still owes Dispatch does not hold these App calls.
So a run can send Dispatch's App one request that GitHub refuses, and the App calls that GitHub answers, which the limit would have held.
It takes no other flag, needs no activation, and starts as a Job as [Starting a run](#starting-a-run) says.

It takes the head of every open pull request, whole or not, in every repository that Dispatch stores one of.
It asks GitHub for the check runs, the commit statuses and the first 100 check suites of each head with GraphQL, 20 heads to a query, and reads every further page of a head with more than 100 check runs and statuses.
Of GitHub's GraphQL time it uses at most 10 seconds a minute, and it waits once for a rate limit that it meets.

It compares the newest check run of each suite and name, by its id, status and conclusion, and the newest status of each context, by its state.
So a rerun that the record lacks is a difference, also where it ended as the run before it.
A result that only one side has is a difference too.
So is a result that the record does not know for certain: the line then names the gap, such as `unresolved` or `suite_short`, or `unread` for a head of which the record holds no check.
A suite that is still running at GitHub too is no difference, also where it has no check run yet, such as that of a workflow that waits for an approval.

GitHub's list (`statusCheckRollup`) leaves out every check of a workflow run that was started by hand (`workflow_dispatch`), and the record keeps them.
So a check of such a run that only the record has is no difference.
It is one where GitHub has completed the suite and the record still has the check as not completed.
A gap of such a check is a difference too, and the check then also counts as not compared.
The run prints how many it did not compare at a head:

```
ci-backfill: not compared: <owner/name> #<number> <sha>: <m> checks of runs started by hand
```

The run reads each head that differs once more a minute later, from both sides, because its event can still be on the way, and prints only what differs then:

```
ci-backfill: difference: <owner/name> #<number> <sha> check "<name>" of suite <id>: GitHub run <id> <status>/<conclusion>, record run <id> <status>/<conclusion>
ci-backfill: difference: <owner/name> #<number> <sha> status "<context>": GitHub <state>, record nothing
ci-backfill: head not read: <owner/name> #<number> <sha>: <why>
```

A head is not read if GitHub does not answer for it.
The same holds if GitHub's list is not whole: it holds more or fewer results than GitHub counts for the head, or one of them twice.
CI that goes on can change the list between two pages, so the run reads such a head once more from its first page before it says so:

```
ci-backfill: head not read: <owner/name> #<number> <sha>: GitHub's list is not whole: <n> results listed, <m> counted
```

Then it prints what the delivery receipts say was lost since the latest activation, at any commit, each with its age:

- every receipt without a result that is over 10 minutes old (`ci-backfill: receipt without a result: …`); younger ones are normal while events arrive, and are only counted;

- every open gap of the CI lane (`ci-backfill: open gap: …`);

- whether the reader of the receipts, `dispatch-ci-receipts`, has been behind for over 10 minutes (`ci-backfill: dispatch-ci-receipts has not read every receipt for <time>`).
  It is behind if it stands still, if it reads receipts that are that old, or if one receipt holds it up.
  A reader that keeps up is not behind, also where new receipts come so often that it is never at rest.

The last line counts the heads:

```
ci-backfill: compared: <n> heads read, <e> heads equal, <r> of them with a suite running now, <d> heads different, <u> heads GitHub did not answer, <m> checks of runs started by hand not compared, <c> GitHub calls
```

A head that was not read is named, counts among the heads that GitHub did not answer, and never counts as equal.
The command exits 1 if a head differs or was not read, or if it named a loss.

Some differences are right and stay.
The record calls a head with no check run at GitHub `unread`, because it cannot know that none was lost.
It keeps a check run that GitHub has deleted, and names it `gone`.
