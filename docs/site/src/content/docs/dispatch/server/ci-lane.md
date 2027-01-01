---
title: CI lane controls
---

`envoy-dispatch ci-lane` records the CI lane's activations and suspensions, and prints the ones recorded.
The command never writes them itself: it publishes each control on the lane control subject, `notifications.github._lane._control.ci.repair`, the [CI intake](/legion/dispatch/server/ci-intake/) alone applies it, and the command reads back what the intake did with it.
It calls neither GitHub nor Kubernetes.
It reads `DATABASE_URL`, and reaches NATS as the server does: the same settings the [CI backfill](/legion/dispatch/server/ci-backfill/) reads.
The server never runs it: run it in a running Dispatch pod, for example:

```sh
kubectl -n <namespace> exec -i <dispatch-pod> -c <app-container> -- envoy-dispatch ci-lane status
```

## Terms

- The CI lane: the subjects of the NATS stream `ENVOY_CI_COPIES`, on which each listener replica that takes GitHub's webhooks publishes a copy of each CI delivery (of commit statuses, only those that the webhook of the App in `ENVOY_MERGE_WINDOW_APP_ID` delivers).

- The copies: those published deliveries.
  A listener replica publishes them only where its setting `ENVOY_GITHUB_CI_COPIES` is on.

- The CI intake: the part of the Dispatch server that reads the lane and alone writes the CI record.

- The CI record: the tables in Dispatch's database (`DATABASE_URL`) that hold each head's CI.
  A head is a commit a pull request or a merge group points to; it reads whole when the record knows of no gap in its CI.

- Legacy serving: Dispatch uses the listener's CI record for check-state settling and the merge window, and lists GitHub check runs for the results routes.
  It keeps both legacy polling loops where NATS and a GitHub App key are configured.
  This remains the default until `ci-lane serve`.

- A control: an activation or a suspension.
  The intake writes each control it applies to the table `ci_lane_controls`, and keeps each message it cannot apply, with its reason and error text, in the table `ci_event_parked` (it parks the message).

## Activations and suspensions

An activation is the moment from which every listener replica that takes GitHub's webhooks publishes the copies, and the CI intake reads them.
You record it with `ci-lane activate` once that holds.
Until the first activation is recorded, the CI record reads no head whole (gap `lane_not_active`).
After each activation, a stored fact that the record cannot prove was made after the activation reads `before_activation`, and its head is held as a whole (`head_before_activation`) until a full backfill run made after the activation covers it ([CI backfill](/legion/dispatch/server/ci-backfill/) says which times prove it).

Record an activation when the copies are first turned on, and again at the end of each interval in which the lane did not carry every delivery:

- the copies were off, such as during a listener rollback;

- Dispatch ran a release older than the one that brings the CI intake;

- the lane was down, unless Dispatch's webhook redelivery reports every delivery that failed in that time as delivered.

Such an interval can lose deliveries with nothing in the record to mark them.
Record the activation only once no listener replica without copies still takes webhooks.

A suspension is your record, made before the copies go off, that from then on the lane may miss deliveries.
While the latest control is a suspension, the record reads no head whole (gap `lane_suspended`), until the next activation.

Each control has a generation, the latest recorded generation plus one, and 1 for the first.
The two alternate: the first control is an activation, a suspension follows an activation, and an activation follows a suspension.
Each control also has an id you choose, such as `activate-<date>`, which no other control may hold.

## status

`envoy-dispatch ci-lane status` prints one line for each recorded control, newest first, and then the lane's state:

```
generation=<N> op=<activate or suspend> id="<id>" digest=<sha256> recorded_at=<RFC 3339> stream_epoch=<epoch> stream_seq=<seq>
serving=<true or false> full_backfill_ended_at=<RFC 3339 or none> comparisons_owed=<N>
ci-lane: <state>
```

The state is `not active` where no control is recorded, `active since generation <N>` where the latest control is an activation, and `suspended at generation <N>` where it is a suspension.
The line before the state is about the newest generation, and a lane that was never activated has none: `serving` says whether it serves, and `full_backfill_ended_at` when its last full backfill ended.
`comparisons_owed` is the number of open pull requests' heads that permit no merge until the repair has compared them with GitHub after a gap in the lane ([After a gap in the lane](#after-a-gap-in-the-lane)).
`recorded_at` is the time the intake recorded for the control, and `stream_epoch` and `stream_seq` are the position of its message on the notification stream.

## suspend and activate

```sh
envoy-dispatch ci-lane suspend --generation <N> --id <id> [--wait 2m]
envoy-dispatch ci-lane activate --generation <N> --id <id> --evidence <file> [--wait 2m]
```

Each does these steps, in order:

1. It checks the shape of the control: a generation of 1 or more, an id, and for activate the evidence record ([The evidence record](#the-evidence-record)).
   It refuses a control of the wrong shape, and publishes nothing.

2. It reads `ci_lane_controls`.
   Where generation `<N>` is recorded with this request's digest, it exits 0 at once and publishes nothing, so the same command run again is safe.
   The digest is the SHA-256 of the control's JSON: its op, generation, id and evidence.
   It refuses, and publishes nothing, where generation `<N>` is recorded with another digest, where `<N>` is not the latest generation plus one, where the op does not follow the latest control, or where another control holds the id.

3. It publishes the control under the logical id `lane-control:<N>:<id>`.
   With `ENVOY_MESSAGE_ID_KEY_FILE` set, the stored `Nats-Msg-Id` is derived from that logical id with the shared key.

4. It waits, for up to `--wait` (2 minutes when not given), for the intake's verdict, which it reads from `ci_lane_controls` and `ci_event_parked`.
   Generation `<N>` recorded with this request's digest exits 0.
   A parked copy of this message exits 3, with the intake's reason and error text.
   Generation `<N>` recorded with another digest exits 3.
   A wait that ends with none of these exits 3: the control may still apply, so run `ci-lane status`, and then the same command again.

Where the command found the control applied or published it, it prints one line, on standard output where it exits 0 and on standard error otherwise:

```
ci-lane: <op> generation <N> id "<id>" digest <sha256>: <outcome>
```

| Exit | Meaning |
| --- | --- |
| 0 | The control is applied, by this run or an earlier one. |
| 1 | A failure before anything was published, such as a database or NATS that could not be reached. |
| 2 | Refused before anything was published: a usage error, a control of the wrong shape, or a control the lane does not take next. |
| 3 | Published and not applied, or not known to be applied: the stream did not acknowledge the publish, the intake parked the control, another request holds the generation, or the wait ended. |

## The evidence record

`--evidence <file>` names the evidence record of an activation, a JSON file, and `--evidence -` reads it from standard input.
The record is your attestation, from your own infrastructure and Kubernetes reads, of every path on which the GitHub App's webhooks reach a listener (a receiver path), and of each replica that serves each path.
The command checks only its shape.
It cannot check that it is true, or that it names every receiver path.

```json
{
  "observed_at": "2026-12-21T09:00:00Z",
  "receivers": [
    {
      "name": "<receiver>",
      "platform": "<platform>",
      "endpoints": ["<replica-1>", "<replica-2>"],
      "replicas": [
        {"id": "<replica-1>", "copies": true, "terminating": false},
        {"id": "<replica-2>", "copies": true, "terminating": false}
      ]
    }
  ]
}
```

- `observed_at`: when you made the reads, in RFC 3339.

- `receivers`: one entry for each receiver path.
  `name` is your name for the path, and `platform` where it runs, such as the cluster's name.
  `endpoints` are the ids of the replicas the path routes requests to, and `replicas` each replica that serves the path:
  its id, whether it publishes the copies (`ENVOY_GITHUB_CI_COPIES` on), and whether it is terminating.

The command accepts a record with its `observed_at` time and at least one receiver, each with a name, a platform, at least one endpoint and at least one replica, each endpoint the id of one of its replicas, and each replica's id given once, copying and not terminating.
It refuses a field the record does not name.

Gather the record this way:

1. Start from the App's deployed webhook URL, the URL GitHub sends the App's webhooks to:
   the App's settings page shows it, and `GET /app/hook/config`, signed with the App's JWT, answers it.
   Do not take it to be Dispatch's host or a listener of Dispatch's own deployment:
   separate listener Deployments can receive the webhooks, and there can be more than one receiver path, on more than one platform.

2. Follow the URL to each listener Service that serves it, through its DNS name and the load balancer, ingress or gateway route in front of the Service.
   Each such path is one entry of `receivers`.

3. For each path, list the replicas its Service routes to, and whether each is terminating, for example with `kubectl -n <listener-namespace> get endpointslices -l kubernetes.io/service-name=<listener-service> -o json`:
   each endpoint's `targetRef.name` is a replica's id, and `conditions.terminating` says whether it is terminating.
   Every ready or terminating endpoint is one of `replicas`, and every endpoint the Service sends requests to is one of `endpoints`.

4. For each replica, read that pod's own `ENVOY_GITHUB_CI_COPIES` value, from the line the listener logs at its start:
   `ENVOY_GITHUB_CI_COPIES=on: a copy of each CI delivery, the fields Dispatch reads, is also published on GitHub's lane, …` where it is `on`, and `ENVOY_GITHUB_CI_COPIES unset: no copy of a CI delivery is published on GitHub's lane` where it is unset or empty.
   A listener released before the copies held only those fields says `published whole` in both lines; read its value the same way.
   Only `on` copies: an unset or empty value, or any other value, is `"copies": false`, even where the endpoints, the Service's selector, the pod UIDs and the image all agree with the replicas that copy.
   For example, a ready pod whose start line reads `ENVOY_GITHUB_CI_COPIES unset: …` goes in the record as `{"id": "<replica-2>", "copies": false, "terminating": false}`, and `ci-lane activate` refuses the record, with exit 2 and `receiver <receiver> replica <replica-2> does not copy CI deliveries`, until that pod copies.

Record the activation only where every replica of every path publishes the copies and none is terminating.

## A planned shutdown of the copies

Before anything turns the copies off, such as a listener rollback or a roll back of `ENVOY_GITHUB_CI_COPIES`:

1. Run `envoy-dispatch ci-lane legacy` to restore the old results and merge readers and the CI reconcile and verify loops.
   This changes serving only; copies still arrive and the intake still stores them.
   Then set `ENVOY_CI_VERIFY=on` again on every serving listener: with it off, a head can settle with no verify read.

2. Run `ci-lane suspend --generation <N> --id <id>`, and wait for it to exit 0.

3. Only then turn the copies off, or roll the listener back.

## Recovery

When the copies are to carry every delivery again:

1. Where `ci-lane status` still shows the lane active, run `ci-lane suspend --generation <N> --id <id>` first, because an activation follows a suspension.
   If the lane was serving, set `ENVOY_CI_VERIFY=on` again on every serving listener.

2. Check that every replica of every receiver path publishes the copies, as steps 1 to 4 of [The evidence record](#the-evidence-record) say.

3. Write your evidence record from those reads, then run `ci-lane activate --generation <N> --id <id> --evidence <file>`, with the next generation, and wait for it to exit 0.

4. Run a full [CI backfill](/legion/dispatch/server/ci-backfill/), not `--statuses-only`, more than 10 minutes after the activation.
   Before this step, every Dispatch process runs the release that [searches needs by changed commits](#needs-by-changed-commits), and every listener runs the suite-completeness guard ([Before the full backfill](#before-the-full-backfill)).
   Heads with older facts stay held (`head_before_activation`) until a full run covers them.
   Run it again until it exits 0 and its last line shows `0 heads still not whole`, `0 open heads still held`, `0 status contexts the list did not reach` and `0 heads whose status list stopped`, with a nonempty scope.
   A head with facts from before the activation whose status list passes 10 pages is cut on every run, so the lane cannot serve while a run lists it: until its pull request closes, or, for the last head of a merged one, 30 days after the merge.
   A lost earlier attempt of a run, or a receipt that the repair could not read, also keeps its head not whole on every run.

5. Verify every Dispatch replica runs the release that records CI settlements by delivery and can prove receipt coverage.
   Verify every webhook receiver stores the lane message and its receipt before writing the CI record, including when the record write is refused.
   Verify every receiver still runs the listener's suite-completeness guard, `listener-ci-repairs` is bound and has folded applicable backfill answers, and every serving listener has `ENVOY_CI_VERIFY` off.
   Keep verification on until the guarded listener is deployed:
   the verify loop cannot answer after the switch, and an unguarded listener can announce an incomplete head.

6. Run `envoy-dispatch ci-lane serve --generation <N>` for the activation the full backfill covered.
   The first serve in a deployment runs only once everything in [Before the first serve](#before-the-first-serve) holds.
   This switches the results endpoints, check-state settling, merge decisions and, for a head that the record reads whole, the dashboard's GitHub proxy to the stored evidence, and stops both legacy CI polling loops without deploying a release.
   A new activation does not inherit the switch.
   Run `envoy-dispatch ci-lane legacy` to reverse the switch without stopping copies, then set `ENVOY_CI_VERIFY=on` again on every serving listener.

   `serve` exits 2 and leaves the current mode in place for any refusal below.
   It exits 1 if it cannot reach the database or NATS.

   - Another operation holds the lane control lock or is updating the record of receipts stored after their copies.
     Retry after the operation finishes.

   - Generation `<N>` is not the latest activation, or it has no completed full backfill.
     Read `ci-lane status` and run the full backfill for the latest activation.

   - The activation was not published more than 5 minutes after the receipt-first migration, or its generation is at or below the one recorded at migration.
     Suspend the lane, activate it again, and run the full backfill.

   - A listener stored a receipt without `receipt_first` during the activation or within 5 minutes before it.
     Roll that listener forward, then suspend the lane.
     Wait more than 5 minutes after the last such listener stops before you activate and run a full backfill.

   - The intake has no verified position for this stream, durable, and acknowledgement floor, or the ledger has yet to reach every receipt the stream holds.
     Wait for the new intake to catch up, and check the [CI intake](/legion/dispatch/server/ci-intake/) metrics if it does not.

   - `ENVOY_CI_RECEIPTS` retains no receipt.
     `serve` reports `UNKNOWN` until a receipt is stored and applied.

   - The intake parked a receipt during or after the current activation (`ci_event_parked`).
     Resolve the parked receipt or start a new activation and run the full backfill again.

   - `dispatch-ci-receipts` differs from the durable declared by the topology, or its acknowledgement floor passed a receipt the intake never committed.
     Recreate the durable from the topology.
     If the stream still retains a receipt that would be refused again, resolve the cause or wait for the receipt to expire before you recreate the durable.

   - The ledger starts at or after the first receipt the stream retains.
     Recreate the durable from the topology or wait until the stream's 72-hour retention advances past the start of the ledger.

## After a gap in the lane

The intake records a gap where messages left `ENVOY_CI_COPIES` before Dispatch read them.
Where retained receipts name all that was lost, the repair reads those objects and nothing else changes.

**After a gap that no receipt names, all merges of approved pull requests pause until their commits are compared with GitHub.**
That is meant: the gap can have lost a failed check that nothing else shows.
It ends by itself, after 10 to 15 minutes with a few thousand open pull requests and after up to 90 with ten times as many, and you run no command.

- `ci-lane status` prints how many commits are left (`comparisons_owed`).

- The merge window's check on such a commit says why it waits, names the end of the gap and says that no push is needed.
  While the gap is still open it names no time.
  After 24 hours without a complete answer from GitHub it says that a new commit or a full backfill of CI ends the wait.

- `ci-lane serve` refuses while the gap is open or a comparison is owed.
  Run it again once `comparisons_owed` is 0.

- The repair writes `dispatch ci repair: the reads after a gap ended` at the end.
  Where that line is an ERROR, its `heads` is the number of commits to look at first: each has its own WARN line, `dispatch ci repair: a silent commit is still held` ([CI repair](/legion/dispatch/server/ci-repair/#logs-and-metrics)).

- A gap after the latest activation can lose the message of a run from before it.
  After its comparison the check of that run reads unread (`before_activation`), and the commit is held (`head_before_activation`), until one more full [CI backfill](/legion/dispatch/server/ci-backfill/), or a push.

- After the stream `ENVOY_CI_COPIES` was made again, its sequences start at 1 and older receipts say nothing about it.
  Suspend the lane, activate it, and run a full backfill, as [Recovery](#recovery) says.

- A release before this comparison does not know of it: after a rollback of Dispatch's image the merge window no longer waits for these commits.

## Before the first serve

<a id="needs-by-changed-commits"></a>Run no full CI backfill and no `ci-lane serve` until every Dispatch process runs a release whose changelog names the migration `ci_held_heads`.
From that release on, the repair searches its needs by changed commits.
Before it, each pass of the repair looks for needs at every commit in its scope, and a full backfill gives all of these commits rows.
The look can then take longer than its time limit in every pass, and what the record lacks stays unread.
That release is also the first whose repair asks GitHub about the commits whose CI messages stopped ([CI repair](/legion/dispatch/server/ci-repair/#commits-whose-messages-stopped)), which until then only the listener's polling read again.

`ci-lane serve` stops the legacy polling loops, and a CI copy expires 12 hours after the hub stores it, whether or not Dispatch has read it.
After the switch, only the repair and the deliveries that Dispatch asks GitHub to repeat bring back an event that got lost.
So the first serve in a deployment runs only once everything in this section holds, and it needs no waiting time after that.
[The load run](#the-load-run), [the outage run](#the-outage-run) and [the readings on production](#three-readings-on-production) also pass before any release that deletes those loops.
Record each result, with its run or its log lines, where the deployment tracks the switch.

### Before the full backfill

These hold before step 4 of [Recovery](#recovery) starts:

- Every listener that takes GitHub's webhooks runs a release with cybermonklabs/legion#14251, the suite-completeness guard.
  A listener before that release does not store when the attempts of a re-run ended, so its record of such a commit can stay open.
  A listener with the guard asks for a read of each open record, also of those that an older listener wrote, and Dispatch answers after the serve, however old the record is.

- Two indexes of `ci_check_runs` are built: `ci_check_runs_head_suite_created`, without which a gap makes the merge window's query up to 37% slower and not at most 19%, and `ci_check_runs_other_apps`, without which the repair reads the whole table to learn whether an App has reported.
  A migration builds an index on a table of more than 64 MiB in the background, after Dispatch serves.
  This query answers two rows, each with `built` true:

  ```sql
  select c.relname, i.indisvalid and i.indisready and i.indislive as built
  from pg_index i join pg_class c on c.oid = i.indexrelid
  where c.relname in ('ci_check_runs_head_suite_created', 'ci_check_runs_other_apps');
  ```

  While one is missing, Dispatch writes `dispatch: building an owed index` when it starts the build and `dispatch: built an owed index` at its end.

### Releases that run in production

Every process runs a release that holds the changes of its row:

| Process | Change | Without it |
| --- | --- | --- |
| Dispatch | cybermonklabs/legion#16507 | a head can read whole while one of its receipts still waits in the stream |
| Dispatch | cybermonklabs/legion#14114 | a delivery with receipts in two streams leaves its commit status unread |
| Dispatch, then the listener | cybermonklabs/legion#13897 | a copy can get lost without a receipt that names its object |
| Dispatch | cybermonklabs/legion#15873 | overlapping gaps count a lost copy twice |
| Dispatch | cybermonklabs/legion#14165 | a gap can name a copy that Dispatch still gets, or miss one that it does not get |
| Dispatch | cybermonklabs/legion#15092 | a copy that Dispatch fetched and never applied, and that then expired, is not repaired |
| Dispatch | the CI intake writes events in batches | the intake falls behind at about 120 events a second |
| Dispatch | the ERROR `webhook redelivery cannot bring every delivery back in time`, with an alert on it that has opened an incident once | nobody learns that a long outage of the listener loses deliveries ([An outage nobody planned](#an-outage-nobody-planned)) |
| Listener | cybermonklabs/legion#14251 | see [Before the full backfill](#before-the-full-backfill) |
| Listener | it stores the lane message and its receipt before it writes the CI record | a refused write of the record loses the event |
| Daemon that reads the listener's events | cybermonklabs/legion#13801 | the daemon does not take a check's state from Dispatch, which alone publishes it after the serve |
| Merge bot | it asks GitHub again for some checks before each merge ([The merge bot](#the-merge-bot)) | it can merge on an old result |

The four changes from cybermonklabs/legion#13897 to cybermonklabs/legion#15092 roll out in the order of the table.
Where one of these changes comes after a run or a reading below and changes what that one reads, repeat it on a release that holds the change.

### The load run

Run `packages/envoy/loadtest/cievents/load.sh` without `--smoke`, on a commit that holds the changes of Dispatch and the listener above.
`packages/envoy/loadtest/cievents/README.md` has the command.
The script sends the listener signed GitHub deliveries at the rate of the busiest hour, then for 30 minutes at ten times that rate, and then stops Dispatch for an hour while deliveries go on.
It keeps its own list of what it sent.

The run passes when the script exits 0.
Then all of these held:

- the listener answered every delivery with a 2xx, so the hub refused no message;

- each delivery on the list has exactly one copy, and Dispatch applied it, or set it aside as one that it cannot apply, exactly once;

- after the 30 minutes, the reader had caught up within 10 minutes, and after the hour without Dispatch within an hour;

- in each phase at least 70% of the heads got their merge window view, and at the end every head had one.

Exit 1 is a failed check, and exit 2 means that the script could not read what a check needs: neither is a pass.

The script also writes two readings to `readings.json`, which it does not judge.
Record them with the result:

- `receipts`: the delivery IDs that were sent, compared with those in `ENVOY_CI_RECEIPTS`.
  It compares IDs because a count hides a missing receipt where another is stored twice.
  From cybermonklabs/legion#13897 on, the listener stores two receipts for each delivery, one before its copy and one after it.

- `nats_memory`: the memory of each NATS server from its `/varz`, once a minute, with the highest value of each phase.
  The three servers share one container in this run, so the values say nothing about the limit of a server in production.

### The outage run

Run the test target `//packages/envoy/cmd/dispatch:dispatch_ci_held_test` on a release that holds every change of Dispatch and the listener above.
It runs the real listener and the real Dispatch, with the lane serving, on a hub of three nodes, against a fake GitHub that counts each request.
The ages of the copies and the receipts, the pause between two passes of the repair, and the 30 minutes after which another process may take over a read are shortened; the order of the events is production's.
Before a case judges anything, it checks that each lost copy has expired and that its receipt still stands.

The run passes when these six cases pass:

1. The outage: Dispatch's reader stops until copies have expired.
   The intake records a gap over exactly the lost copies, and each commit of a lost event reads incomplete until it is repaired.

2. The repair: Dispatch asks GitHub for each lost object once, stores GitHub's result, and at the end nothing inside the receipts' 72 hours reads incomplete.

3. The restart: Dispatch restarts, asks for nothing again and still serves, and the polling loops send no request.

4. The kill: Dispatch is killed after a request left and before its answer is stored.
   It asks for that object exactly twice in all.

5. The event that waits: a commit reads whole, then incomplete while one of its events waits, then whole again.

6. Past the 72 hours: receipts that Dispatch has read expire before the repair.
   The commit stays incomplete in the merge window and on the results routes until the repair has read it.

Three controls show that these cases can fail.
With the repair turned off, case 2 must fail.
With a second read of a lost object, the count of case 2 must fail.
With a build that ignores the event that waits, case 5 must fail.

### Three readings on production

Take them shortly before the serve, without stopping any reader:

1. The age and the byte limit of both streams.
   `nats stream info` of `ENVOY_CI_COPIES` shows a maximum age of 12 hours and 1,002,000,000,000 bytes, and that of `ENVOY_CI_RECEIPTS` 72 hours and 303,000,000,000 bytes, as `packages/envoy/topology/topology.go` declares them.

2. The receipt of a real delivery in Dispatch, and then the receipt of a commit status (`kind` `status`).
   Read a message that `ENVOY_CI_RECEIPTS` stored in the last minutes (`nats stream get ENVOY_CI_RECEIPTS <sequence>`), and find its `delivery` among the App's recent deliveries on GitHub.
   Then `nats consumer info ENVOY_CI_RECEIPTS dispatch-ci-receipts` must show an acknowledgement floor at or past that sequence, and `ci_event_parked` must hold no row for it.

3. One read by each installation of the GitHub App.
   Dispatch's log line `dispatch ci repair: owed objects` names each installation's `account`, with a `read` above 0.

### Three counts of the repair

Take them while the lane is active and the release with `ci_held_heads` runs in production.
Where a count is over its limit, do not serve until its cause is found.

1. Suites of open pull requests that the old rule calls current and the new one does not: at most 400 in each installation.
   The old rule is the function `ci_suite_current` in the down file of the migration `ci_held_heads`.
   The repair sends one request for each such suite, and 400 fill ten passes.

2. The whole reads of commits, over one working day: at most 5 requests in a pass, in the mean.
   Take `whole_requests` from the log lines `dispatch ci repair: silent commits`, one for each pass.

3. The commits that are still held after their last read.
   Each has a WARNING line `dispatch ci repair: a silent commit is still held` with its `gaps`, and each must have one of these causes:

   - GitHub still calls one of its runs running, for up to 24 hours after the commit's last message;

   - so little of a new attempt or of a whole workflow arrived, without a recorded gap, that neither Dispatch nor the listener knows of it;

   - GitHub answers 404 for an owed object, or 403 without a rate limit;

   - the jobs of its re-run lasted at most one second.

### The required check of each repository

Where so little of a new attempt arrives that nobody knows of it, the commit keeps its old pass, and only GitHub's own rule stops the merge.
So take this proof for each repository in which the merge bot merges or `merge-window` is a required check:

1. The check that proves CI is among the required ones.
   `GET /repos/{owner}/{repo}/rules/branches/{branch}` lists it under the type `required_status_checks`, or `GET /repos/{owner}/{repo}/branches/{branch}` in the older protection.

2. One commit there passed CI, ran it again and failed, and GitHub then showed this check as failed.

Every other repository goes with the lane as it is: where GitHub requires no check, an old pass permits nothing that was not permitted before.

### The last 72 hours

After the serve, a delivery that the listener refused comes back only when Dispatch asks GitHub to repeat it ([Webhook redelivery](/legion/dispatch/server/webhook-redelivery/)).
When everything else in this section holds, read Dispatch's log once, back over the last 72 hours.
In them:

- at most 30 minutes lie between two lines `webhook redelivery sweep` that have `complete` true and no `rate_limited_until`;

- no line `webhook redelivered` has an `attempt` of 5 or more;

- no line `webhook delivery expired undelivered` appears.

A line with `status_code` 422 does not count for the last two: the listener refused that delivery as faulty.
Name the cause of the deliveries in `due_answered_422` beside the result.
You need no such reading where a queue in front of the listener takes the App's webhooks and stores each delivery before it answers GitHub.

### The merge bot

A `before_merge` check can take its result from a CI job that GitHub does not require.
If it names no Bazel target either, the run of the bot's merge group does not repeat it.
After the serve, the stored result of such a check can be an old pass where the event of a newer failure was lost.

- The merge bot runs a release that asks GitHub for such a check once more before each merge.

- Where the bot already merges, its first 50 merges were checked, and none was wrong.
  Where it does not merge yet, the serve does not wait for it.

- Whoever merges by hand looks at such a check on the pull request's page on GitHub, because `dispatch results` shows the stored result after the serve.

### Before a listener goes back

Before a listener goes back to a release without the suite-completeness guard, run `envoy-dispatch ci-lane legacy`.
Where that release does not publish the copies either, follow [A planned shutdown of the copies](#a-planned-shutdown-of-the-copies).

### Commit statuses from before a gap

A commit status from before a recorded gap that no covered loss range holds reads `status_before_lane_gap` until something newer than the gap proves it: a newer status of its context that GitHub created after the gap, or, at the head of an open pull request, an answer of GitHub that holds a status of the context and whose read began after the gap.
A failed answer, an answer without the context and an older status that arrives late prove nothing.
The repair sends that read by itself ([CI repair](/legion/dispatch/server/ci-repair/)).

No repair and no backfill reads a merge group's head for that: one that `status_before_lane_gap` holds stays held until a newer status of each of those contexts is delivered, or until 30 days after its `merge_group` run was first stored.

## An outage nobody planned

No existing alert detects copies that are off.
A listener replica whose copies are off logs, at its start, `ENVOY_GITHUB_CI_COPIES unset: no copy of a CI delivery is published on GitHub's lane` (`packages/envoy/cmd/listener/main.go`).
From the first delivery such a replica takes until a suspension applies, the record can read a head whole while it lacks some of the head's CI, since it cannot know that the lane missed deliveries.
When you find such a replica, run `ci-lane suspend --generation <N> --id <id>` at once, set `ENVOY_CI_VERIFY=on` again on every serving listener if the lane was serving, and then follow [Recovery](#recovery).

### The listener was down for too long

While no listener answers, every delivery of GitHub fails, and GitHub sends none of them again by itself.
Dispatch asks GitHub to repeat them ([Webhook redelivery](/legion/dispatch/server/webhook-redelivery/)), about 2,250 an hour in production, and GitHub keeps a delivery for 72 hours.
So the length of the outage decides whether the repeats can bring everything back:

- one minute of a full outage in production's busiest hour takes about 3 hours of repeats;

- within the 72 hours, the repeats make good about 23 minutes of such an outage.

What a longer outage leaves over is lost.
The listener never took these deliveries, so there is no copy and no receipt of them, and no gap in the lane shows that they are missing.
In the line `webhook redelivery sweep`, the `due_` attributes count only the deliveries whose next try is due at that moment, so a small number there does not mean that little is left.

When the listener was down for longer than the repeats can make good:

1. Do not wait for the repeats to end.

2. Once every listener replica takes webhooks again and publishes the copies, follow [Recovery](#recovery) from its first step.
   It records the new activation that [Activations and suspensions](#activations-and-suspensions) asks for after such an interval, and then runs a full backfill.

A full backfill without a new activation is not enough.
It skips a commit that the record reads whole, and a commit can read whole while it lacks what the outage lost.
