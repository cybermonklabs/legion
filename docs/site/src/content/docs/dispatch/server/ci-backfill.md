---
title: CI backfill
---

`envoy-dispatch ci-backfill` reads from GitHub the CI of each head whose CI record holds no row or is not whole, and publishes what it reads for the [CI intake](/legion/dispatch/server/ci-intake/) to apply.
It reads the head and the former heads of each open pull request, and the head of each pull request merged in the last 30 days.
It lists those heads once, when it starts, and skips a head that has become whole by the time it reaches it (`ci-backfill: head whole before read`).
Of the record it writes only two facts of the CI lane, the hold of a head it did not read whole (one whose read it began and has not covered, one whose status list it stopped at 10 pages, or one of a repository it could not read) and the completion of a full run ([The last line](#the-last-line)), and it keeps nothing else between runs.
The server never runs it: run it as a Kubernetes Job, as [Starting a run](#starting-a-run) says.

Run it:

- once, at the deploy of the release that brings the CI record's repair step;

- again in full after a recorded lane gap whose loss the repair could not name, which it logs with the reason `receipt_window_incomplete` or as `dispatch ci loss recovery: unknown`, an outage of the CI lane, a rollback of the webhook listener, or a rollback of the listener's CI copies; where the [CI lane](/legion/dispatch/server/ci-lane/) asks for a new activation, run it after that activation;

- with `--statuses-only` after a recorded lane gap whose loss the repair could name:
  it then reads only the status list of each open pull request's current head whose record holds a row and is not whole.
  A head whose record holds no row is left to the full run:
  a gap may have lost every event of it, and its statuses alone would make it read whole with its check runs, suites and workflow runs never read.

Run one backfill at a time, and start none within 60 minutes of the previous run's last call, which its last line names (`last call`).
Run none while a Dispatch release rolls: start a run only once every replica of Dispatch runs the same build, and run it again after a rollback of Dispatch.
Before Dispatch rolls back to the release before this one, or forward to this one, let any running backfill end and the CI intake apply its answers (its `dispatch-ci-notifications` consumer's `num_pending` and `num_ack_pending` both 0), since a cover still queued could be applied by the other build; before a rollback, suspend the CI lane too, since the release before ignores a hold written after a cover, and after it record a fresh activation and run the release before's full backfill for it before its `ci-lane serve` ([CI lane](/legion/dispatch/server/ci-lane/#rolling-dispatch-back-or-forward)).

The command refuses to start, full or `--statuses-only`, before the CI lane's first activation, while the lane is suspended, and until the database's clock is more than 10 minutes past the latest activation's time ([CI lane](/legion/dispatch/server/ci-lane/)), so its listing includes the heads pushed within the activation's 5-minute margin.
It exits 2 and names the time after which it starts.

## Starting a run

[`ci-backfill-job.jq`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/ci-backfill-job.jq) writes the Job from the Deployment of Dispatch's app, so the run reaches the database, NATS and GitHub as the app does:

- the pod runs as the app's service account, with the app's pod security context;

- the app's Cloud SQL Auth Proxy, the init container `cloud-sql-proxy`, runs beside the command and stops when the command ends;

- the command runs on the app's image, with each setting it reads that the app's container sets, such as `DATABASE_URL`, `NATS_URLS`, `ENVOY_ALLOW_REMOTE_NATS`, the NATS credential's file, `DISPATCH_APP_CLIENT_ID` and `DISPATCH_APP_PEM_B64`, each set as the app sets it: a value from a Secret stays a reference to that Secret, so the Job holds no secret;

- the pod mounts the app's volume of the NATS credential, the projected token or the seed, where the app mounts it.

The Job takes nothing else of the app.
Its `backoffLimit: 0` and `restartPolicy: Never` keep Kubernetes from starting it again.

Run the commands below from a checkout of the release that is deployed, with a login that may read the Deployment, create Jobs and read their logs in Dispatch's namespace.
Where a deployment gives that only through a cluster-admin entitlement, take the entitlement first, as the deployment's own runbook says; the one-off pod of the infra README's [The pods](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md#the-pods) needs the same login.

```sh
kubectl -n <namespace> get deployment <hostname> -o json |
  jq -f packages/envoy/cmd/dispatch/ci-backfill-job.jq --args -- --steady-hour <owner>=<core_used> --hours <HH-HH> |
  kubectl -n <namespace> create -f -
```

`<namespace>` is Dispatch's namespace, and `<hostname>` names the app's Deployment.
What follows `--args --` is the run's own arguments, the only values to fill in:

- one `--steady-hour <owner>=<core_used>` for each installation whose heads the run reads ([The readings and the allowance](#the-readings-and-the-allowance));

- `--hours <HH-HH>`, or nothing to send in every hour ([The window](#the-window));

- `--statuses-only` after a recorded lane gap whose loss the repair could name.

`kubectl create` prints the Job's name, `job.batch/dispatch-ci-backfill-<suffix>`.
Read the run's output, its last line among it, with `kubectl -n <namespace> logs job/dispatch-ci-backfill-<suffix> -c ci-backfill`.

The Job reaches NATS where the app reaches it in the cluster (`natsInCluster`) and the hub's NetworkPolicy admits Dispatch's namespace.
Where the app's container sets `ENVOY_NATS_SOCKS5_PROXY`, the Job cannot reach NATS: the front door's NetworkPolicy admits the proxy's port from the app's and the listener's pods alone.

## The window

`--hours HH-HH` limits the run to those UTC hours of each day, from the first up to the second: `00-06` sends from 00:00 to 05:59, and `22-04` wraps past midnight.
Outside the window the run sends no request, and it goes on when the window next opens.
Without `--hours` it sends in every hour.
Choose the hours in which the installations' own steady use is lowest, so the reading below is small and the share left to the backfill large.

## The readings and the allowance

`--steady-hour <owner>=<core_used>` is required once for each installation whose heads the run reads.
Its value is the largest `core_used` of the installation's last rate reading before each reset, among those whose reset falls between the window's start and 60 minutes after its end, on any of the 7 latest days on which no backfill ran.
Read those readings in Cloud Logging, over those days, with this query:

```
jsonPayload.msg="github_rate_reading" AND jsonPayload.program="dispatch" AND jsonPayload.owner="<owner>" AND jsonPayload.before_reset=true
```

Take the largest `jsonPayload.core_used` among the lines whose `jsonPayload.core_reset` falls between the window's start and 60 minutes after its end, on any of those days; without `--hours`, the largest of all of them.
Leave out the days on which a backfill ran, and each reset within 60 minutes after a run's last call.
Count the `core_used` of the lines of this second query too, by the same rule:

```
jsonPayload.msg="github_rate_conflict" AND jsonPayload.program="dispatch" AND jsonPayload.owner="<owner>" AND jsonPayload.counter="core"
```

At its start the command reads each installation's limit, the `X-RateLimit-Limit` of `GET /rate_limit`, and computes the installation's allowance: 40 % of the limit less the reading.
It reads the limit with the installation's token, which it mints through the first of the installation's repositories, in the order it lists their heads, whose installation lookup and mint succeed; a repository whose lookup or mint fails, as for one the App lost, it says so and tries the next.
It stops the installation where no repository's mint succeeds, where a mint meets GitHub's rate limit, or where `GET /rate_limit` fails.
It refuses an installation whose allowance is zero or less, naming the reading and the limit, and reads the others.
It keeps its own calls of each installation within the allowance in any 60 minutes, at most one a second.
It waits for the reset while GitHub's remaining count is at or under 60 % of the limit.
It stops an installation whose answer carries no `X-RateLimit-Limit` or `X-RateLimit-Remaining`, with `ci-backfill: <owner>: GitHub's answer carried no X-RateLimit-<name>`.
Every request it sends carries `User-Agent: envoy-dispatch-ci-backfill`.

## The last line

Once the CI intake has applied every answer the run published, the command reads each head again and prints its last line:

```
ci-backfill: started <RFC 3339>, last call <RFC 3339 or none>, <l> heads listed, <n> heads read, <s> heads whole before read, <v> heads covered after the activation, <j> covers the CI intake did not record, <h> open heads still held, <m> objects published, <c> GitHub calls, <w> heads still not whole, <r> heads whose only gaps are suites running now, <k> heads GitHub holds no CI for, <u> status contexts the list did not reach, <p> heads whose status list stopped at 10 pages; window <window>; <owner>: reading <core_used>, limit <limit>, allowance <allowance>; full backfill of activation <N> recorded
```

`<l>` counts the heads someone can still ask about (with `--statuses-only`, the open pull requests' current heads), and `<n>` those of them whose read the run began; `<s>` counts those that it skipped because they had come to read whole since the listing.
`<c>` leaves out `GET /rate_limit`, which GitHub does not count.
A head whose only gaps are suites running now counts in `<r>` and not in `<w>`: CI that started after the run read the head is still running.
A full run reads each head's status list to its end, and `--statuses-only` until every context the record holds at the head has been seen, or to its end where it holds none; either reads at most 10 pages: `<u>` counts the held contexts a `--statuses-only` read did not reach, and `<p>` the heads whose list the run stopped at 10 pages.
The record may lack a context past the 10th page, so the run, full or `--statuses-only`, holds each head counted in `<p>` as a whole (`head_before_activation`, a gap of its statuses and not of its check runs) until a later full run reads its list to the end within 10 pages and covers it.
`--statuses-only` writes that hold before it publishes any status of the cut list, so a run that stops between the two leaves the head held; a full run has held the head since before its first answer.

After an activation of the CI lane, the record holds what it cannot prove was made after the activation.
A stored fact counts as made after only when GitHub's time for it is more than 5 minutes past the activation's time:
a status's `created_at`, a check run's suite's `created_at` (never the run's `started_at`, which its App sets), a suite's `created_at`, and a workflow run or job's own attempt's `run_started_at`;
a fact with no such time counts as before.

- A name or context whose newest stored fact was made before reads `before_activation` until a newer fact of it made after arrives, or a full run covers its head.

- The head of such a fact, or of a status a newer one replaced, is held as a whole (`head_before_activation`, which touches every name) until a full run made after the activation covers it.

- A full run reads every head it reads whole, whatever the record holds of it: the head's check runs, suites and workflow runs, and its status list to the list's end (no next page;
  a last page of exactly 100 statuses with no next page is the end) within 10 pages, whatever contexts the record holds, and then publishes one `lane_start_cover` answer, after every other answer of the head, naming each of them.
  It covers a head held before the read, and any other head where GitHub answers an object of it.
  Before it publishes the first answer of a head, the run holds the head as a whole (`head_before_activation`, a gap of its statuses alone where that first answer is a status), whether or not the record held a row of it, and the head's cover ends that hold:
  a run that stops before the cover, at a rate limit, at the end of its own context or with its Job killed, leaves the head held, so the next full run reads it again, its status list among it, and does not take it as whole by the check runs and suites the stopped run published, even where they fill the head's only gap.
  So a head a full run began to read counts as whole for a later run's completion only once a run has read its status list.
  The CI intake records the cover once each of those answers is applied, and only while the activation the cover names is the lane's latest control.
  A cover ends only the holds of its head written before it: each hold the run writes carries the notification stream's position when the run began, and a cover ends the holds whose position comes before its own message's.
  So a hold a later run writes, such as a `--statuses-only` run's hold of a list it stopped at 10 pages, holds the head again though an earlier full run covered it, until a later full run reads the head whole and covers it again.
  A list cut at 10 pages, a failed page or a failed read publishes no cover, and the head stays held; where the run then holds the head for what the read left unread, it does so once the CI intake has applied the run's answers, and that hold takes the place of the read's holds.
  A head's hold of its checks and its hold of its statuses alone stand side by side, each until a cover: the read that holds the head before its first answer takes every hold of the head as its own, so a read that stops before it has read the check lists of a head held by its statuses alone leaves the head held by its checks too, and a read that reads every check list of a head held by its checks and cuts its status list leaves it held by its statuses alone.
  `--statuses-only` covers none, and holds no head before it reads it.
  `<v>` counts the heads whose cover the CI intake recorded for the run's activation (`ci_lane_covers`, its row naming the run's own cover message, not an earlier run's cover of the head), read once the intake has applied every answer the run published, and `<j>` the covers it did not record: a cover that names an answer the intake parked, which it records nothing of, and a cover past the hub's max payload, which the run does not publish, since a cover published without its body covers nothing.
  The head of each cover counted in `<j>` stays held, and the run exits 1.

- `<h>` counts the open pull requests' current heads still held after the run, those the run did not list among them, such as a head whose pull request reached Dispatch after the run listed its heads.
  An exit code of 0 does not mean that the record is complete.
  Run the backfill again while `<h>` is not 0, until a run that was neither refused nor stopped early no longer lowers it, and fails only heads that the run before failed too: a head whose status list is cut stays held on every run.
  Of each context the run publishes its newest status alone, the first status of it the list names, without the creator the list gives: the record keeps none.
  An installation that was refused or stopped is marked so after its allowance, with the number of its heads the run did not read, and the command then exits 1.

A full run that listed at least one head records the completion of the latest activation's full backfill (`backfill_completed_at` of its row in `ci_lane_controls`) whatever `<w>`, `<h>`, `<u>`, `<p>` and `<j>` count, and though it could not read some repositories:
a head the run left not whole keeps its own gaps, and a head it held stays held, each on its own.
A repository it could not read is one whose installation it refused or stopped, or one where a read of a head failed at GitHub: the lookup of the repository's installation or the mint of its token, the list of its check runs, suites or workflow runs, or its status list, answered with an error or not answered.
The full run holds each head it could not read as a whole (`head_before_activation`, a gap of its check runs, or of its statuses alone where only its status list failed) until a later full run reads the head whole and covers it, unless the record read the head whole, or known with no gap but suites running now: for a head whose read failed, as the record read it before the run published anything of it, since the answers the run did publish before the failure leave the rest unread; for a head of an installation it refused or stopped, of which it published nothing, as the record reads it once the CI intake has applied the run's answers.
The command exits 1 either way.
A failure of no one repository records nothing, adds no hold of what it left unread, and the command exits 1: a read or write of the database, the notification stream or the publish of an answer, GitHub's rate limit (an answer that names one, at a head's read, at a mint or at `GET /rate_limit`, or a limit recorded before the request), or the end of the run's own context.
A head whose read such a failure ended after the run published an answer of it stays held by the hold the run put on it before that answer.
It records the completion only while the activation it began on is still the lane's latest control and Dispatch's CI intake reads the notification stream that activation came on; otherwise it exits 1.
Before each answer it publishes, its cover among them, and in each hold it writes, the run reads the lane's latest control again: where a suspension, or a suspension and a later activation, has followed the activation the run began on, the run writes no hold, publishes nothing more, reads no other head, holds none it could not read, records nothing, and exits 1.
Each answer the run publishes names that activation, and the CI intake acknowledges and applies nothing of an answer whose activation is no longer the lane's latest control when it reaches it, so an answer the run published after the change, before it read the change, applies nothing either.
The run, full or `--statuses-only`, reads the lane's latest control once more after the CI intake has applied its answers, and ends the same way where it changed, since the intake may have dropped the last of them.
`--statuses-only` records nothing, and holds no head whose read failed.
The last line ends `full backfill of activation <N> recorded` where the run recorded it and held no head it could not read, `full backfill of activation <N> recorded; <x> heads of <y> repositories it could not read held` where it recorded it and held `<x>` heads it could not read, of `<y>` repositories, and otherwise `full backfill of activation <N> not recorded:` and why: `the CI lane changed under the run`, `a --statuses-only run records none`, `a read or write failed for a cause beyond one repository`, `the run listed no head`, or the error of the record.
The command exits 0 where it could read every repository it listed a head of, `<j>` is 0, the CI lane did not change under it, and no failure beyond one repository stopped it, whatever `<w>`, `<h>`, `<u>` and `<p>` count: a status list stopped at 10 pages holds its head and leaves the exit code 0.
It exits 1 where it could not read a repository (its installation refused or stopped among them), where the CI intake did not record a cover it published (`<j>`), where the CI lane changed under it, and where a failure beyond one repository stopped it; it exits 2 where it refuses to start.
Until a run records it, every head reads `lane_not_backfilled`, which touches every name ([CI lane](/legion/dispatch/server/ci-lane/)); the run leaves that gap out when it judges a head whole.
The first record for an activation marks owed the check states of every issue that holds an open pull request, so the settler reads each head's record again, makes the merge window's stored view of every head no longer current, and wakes the merge window.
