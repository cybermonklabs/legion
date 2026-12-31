---
title: CI backfill
---

`envoy-dispatch ci-backfill` reads from GitHub the CI of each head whose CI record holds no row or is not whole, and publishes what it reads for the [CI intake](/legion/dispatch/server/ci-intake/) to apply.
It reads the head and the former heads of each open pull request, and the head of each pull request merged in the last 30 days.
It lists those heads once, when it starts, and skips a head that has become whole by the time it reaches it (`ci-backfill: head whole before read`).
It writes no table of the record.
The server never runs it: run it as a Kubernetes Job, as [Starting a run](#starting-a-run) says.

Run it:

- once, at the deploy of the release that brings the CI record's repair step;

- again in full after a recorded lane gap whose loss the repair could not name, which it logs with the reason `receipt_window_incomplete` or as `dispatch ci loss recovery: unknown`, an outage of the CI lane, a rollback of the webhook listener, or a rollback of the listener's CI copies; where the [CI lane](/legion/dispatch/server/ci-lane/) asks for a new activation, run it after that activation;

- again in full after a recorded lane gap that no covered loss range holds ([CI repair](/legion/dispatch/server/ci-repair/), "What a covered range proves"), before any `--statuses-only` run;
  a status held as `status_before_lane_gap` can be the only sign that the gap lost a check run of its head, and a read of that status alone, by a statuses-only run or by the repair, clears that hold without reading the head's check runs, suites or workflow runs, so a later full run finds the head whole and skips it.
  A covered gap leaves no status marked `status_before_lane_gap`, and needs no run.

- with `--statuses-only`, to repair by hand the commit statuses that such a gap still holds.
  This is no routine step, since the repair reads those statuses by itself; it is for the heads that the repair left held, which its ERROR line `dispatch ci repair: the reads after a gap ended` counts.

With `--statuses-only`, a run reads only the status list of each open pull request's current head whose record holds a row and is not whole.
A status it reads settles a receipt of that context whose copy sequence its copy boundary reaches in the same copy stream incarnation.
The statuses-only run skips a head whose only evidence is an unanswered receipt or whose record is empty.
The full run can still read that head.
Such a head can also have check runs, suites, or workflow runs that a status read would miss.

Run one backfill at a time, and start none within 60 minutes of the previous run's last call, which its last line names (`last call`).

The command refuses to start, full or `--statuses-only`, before the CI lane's first activation, while the lane is suspended, and until the database's clock is more than 10 minutes past the latest activation's time ([CI lane](/legion/dispatch/server/ci-lane/)), so its listing includes the heads pushed within the activation's 5-minute margin.
It exits 2 and names the time after which it starts.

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
  jq -f packages/envoy/cmd/dispatch/ci-backfill-job.jq --args -- --steady-hour <owner>=<core_used> --hours <HH-HH> |
  kubectl -n <namespace> create -f -
```

`<namespace>` is Dispatch's namespace, and `<hostname>` names the app's Deployment.
What follows `--args --` is the run's own arguments, the only values to fill in:

- one `--steady-hour <owner>=<core_used>` for each installation whose heads the run reads ([The readings and the allowance](#the-readings-and-the-allowance));

- `--hours <HH-HH>`, or nothing to send in every hour ([The window](#the-window));

- `--statuses-only`, to repair by hand the commit statuses that a recorded lane gap still holds, where no covered loss range holds the gap.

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
Read those readings in Cloud Logging, over those days, with this query.
It names the message under two keys, because the lines that an older build of Dispatch wrote on those days hold it in `msg` and not in `message`:

```
(jsonPayload.message="github_rate_reading" OR jsonPayload.msg="github_rate_reading") AND jsonPayload.program="dispatch" AND jsonPayload.owner="<owner>" AND jsonPayload.before_reset=true
```

Take the largest `jsonPayload.core_used` among the lines whose `jsonPayload.core_reset` falls between the window's start and 60 minutes after its end, on any of those days; without `--hours`, the largest of all of them.
Leave out the days on which a backfill ran, and each reset within 60 minutes after a run's last call.
Count the `core_used` of the lines of this second query, which names both keys for the same reason, by the same rule:

```
(jsonPayload.message="github_rate_conflict" OR jsonPayload.msg="github_rate_conflict") AND jsonPayload.program="dispatch" AND jsonPayload.owner="<owner>" AND jsonPayload.counter="core"
```

At its start the command reads each installation's limit, the `X-RateLimit-Limit` of `GET /rate_limit`, and computes the installation's allowance: 40 % of the limit less the reading.
It refuses an installation whose allowance is zero or less, naming the reading and the limit, and reads the others.
It keeps its own calls of each installation within the allowance in any 60 minutes, at most one a second.
It waits for the reset while GitHub's remaining count is at or under 60 % of the limit.
It stops an installation whose answer carries no `X-RateLimit-Limit` or `X-RateLimit-Remaining`, with `ci-backfill: <owner>: GitHub's answer carried no X-RateLimit-<name>`.
Every request it sends carries `User-Agent: envoy-dispatch-ci-backfill`.

The run's answers go to the stream that webhooks come in on, `ENVOY_NOTIFICATIONS`, which refuses every new message at its byte limit.
So before each head and each request the run asks NATS how many bytes that stream holds, and at 55% of the limit it stops every installation, with `ci-backfill: <owner>: the stream of the answers holds <bytes> of its <limit> bytes, and a backfill stops at 55 %`.
That is below the 60% at which the repair of lost objects stops ([CI repair](/legion/dispatch/server/ci-repair/)), because nobody waits for a backfill.
The run then exits 1 and records no full backfill.
Run it again once the stream has room, which comes only as messages reach 72 hours: the next run reads the heads that are still not whole.

## The last line

Once the CI intake has applied every answer the run published, the command reads each head again and prints its last line:

```
ci-backfill: started <RFC 3339>, last call <RFC 3339 or none>, <l> heads listed, <n> heads read, <s> heads whole before read, <v> heads covered after the activation, <h> open heads still held, <m> objects published, <c> GitHub calls, <w> heads still not whole, <r> heads whose only gaps are suites running now, <k> heads GitHub holds no CI for, <u> status contexts the list did not reach, <p> heads whose status list stopped at 10 pages; window <window>; <owner>: reading <core_used>, limit <limit>, allowance <allowance>
```

`<l>` counts the heads someone can still ask about (with `--statuses-only`, the open pull requests' current heads), and `<n>` those of them whose read the run began; `<s>` counts those that it skipped because they had come to read whole since the listing.
`<c>` leaves out `GET /rate_limit`, which GitHub does not count.
A head whose only gaps are suites running now counts in `<r>` and not in `<w>`: CI that started after the run read the head is still running.
The status list is read until every context the record holds at the head has been seen, or to its end where it holds none, and at most 10 pages: `<u>` counts the held contexts it did not reach, and `<p>` the heads whose list it stopped at 10 pages.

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
  Run the backfill again while `<h>` is not 0, until a run that was neither refused nor stopped early no longer lowers it, and fails only heads that the run before failed too: a head whose status list is cut stays held on every run.
  Of each context the run publishes its newest status alone, the first status of it the list names, without the creator the list gives: the record keeps none.
  An installation that was refused or stopped is marked so after its allowance, with the number of its heads the run did not read, and the command then exits 1.
