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
  A listener replica publishes them only where its setting `ENVOY_GITHUB_CI_COPIES` is on, and it stays off until the release that [searches needs by changed commits](#needs-by-changed-commits).

- The CI intake: the part of the Dispatch server that reads the lane and alone writes the CI record.

- The CI record: the tables in Dispatch's database (`DATABASE_URL`) that hold each head's CI.
  A head is a commit a pull request or a merge group points to; it reads whole when the record knows of no gap in its CI.

- Legacy serving: Dispatch uses the listener's CI record for check-state settling and the merge window, and lists GitHub check runs when it reads results for an issue.
  It runs the [CI reconcile](/legion/dispatch/server/ci-reconcile/) where NATS and a GitHub App key are configured.
  This remains the default until `ci-lane serve`.

- A control: an activation or a suspension.
  The intake writes each control it applies to the table `ci_lane_controls`, and keeps each message it cannot apply, with its reason and error text, in the table `ci_event_parked` (it parks the message).

Spec-file result writes use Dispatch's recorded check runs in both serving modes.
New check runs are recorded once copies are on at every listener that receives the webhooks and Dispatch's CI intake runs.
Turn the copies on only from the release that [searches needs by changed commits](#needs-by-changed-commits) on: until then, Dispatch cannot store spec-file results of new check runs.

## Activations and suspensions

An activation is the moment from which every listener replica that takes GitHub's webhooks publishes the copies, and the CI intake reads them.
You record it with `ci-lane activate` once that holds, and not before the release that [searches needs by changed commits](#needs-by-changed-commits).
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

`envoy-dispatch ci-lane status` prints one line for each recorded control, newest first, then which evidence Dispatch answers from, and then the lane's state:

```
generation=<N> op=<activate or suspend> id="<id>" digest=<sha256> recorded_at=<RFC 3339> stream_epoch=<epoch> stream_seq=<seq>
ci-lane: serving <legacy CI evidence, or stored CI evidence from activation N>
ci-lane: <state>
```

The state is `not active` where no control is recorded, `active since generation <N>` where the latest control is an activation, and `suspended at generation <N>` where it is a suspension.
`recorded_at` is the time the intake recorded for the control, and `stream_epoch` and `stream_seq` are the position of its message on the notification stream.

## suspend and activate

```sh
envoy-dispatch ci-lane suspend --generation <N> --id <id> [--wait 2m]
envoy-dispatch ci-lane activate --generation <N> --id <id> --evidence <file> [--wait 2m]
```

Run no `activate` before the release that [searches needs by changed commits](#needs-by-changed-commits).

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

1. Run `envoy-dispatch ci-lane legacy` to restore the issue results and merge readers and the CI reconcile.
   This changes serving only, so copies still arrive and the intake still stores them.

2. Run `ci-lane suspend --generation <N> --id <id>`, and wait for it to exit 0.

3. Before a listener rollback, turn `ENVOY_CI_VERIFY` off at the listener where [the release order](/legion/dispatch/server/ci-reconcile/#release-order) asks for it.

4. Only then turn the copies off, or roll the listener back.

With copies off, a spec-file result write for an unrecorded check run returns `503 CHECK_RUN_UNREADABLE`.

## Recovery

When the copies are to carry every delivery again, and every Dispatch process runs the release that [searches needs by changed commits](#needs-by-changed-commits):

1. Where `ci-lane status` still shows the lane active, run `ci-lane suspend --generation <N> --id <id>` first, because an activation follows a suspension.

2. Check that every replica of every receiver path publishes the copies, as steps 1 to 4 of [The evidence record](#the-evidence-record) say.

3. Write your evidence record from those reads, then run `ci-lane activate --generation <N> --id <id> --evidence <file>`, with the next generation, and wait for it to exit 0.

4. Run a full [CI backfill](/legion/dispatch/server/ci-backfill/), not `--statuses-only`, more than 10 minutes after the activation.
   Heads with older facts stay held (`head_before_activation`) until a full run covers them.
   Run it again until it prints `ci-backfill: complete`, which it does once it has read the head of every open pull request and the newest merged commit of each open issue in each repository.
   It then goes on with the merged pull requests and the older heads, and you need not wait for its end.
   If it ends before that with exit code 1, start it again: nothing else reads those commits after the switch, and a check at one reads unread until then.
   A head whose status list passes 10 pages, or a receipt that the repair could not read, keeps its head not whole on every run.
   The run names such a head with the open issues that need it and is complete without it, and Dispatch permits no merge by that head's checks.
   An issue that needs such a commit does not close on its `ci_check` until the commit is whole: read what `complete` counts as not whole before you serve, and use [`ci-backfill --head`](/legion/dispatch/server/ci-backfill/#reading-one-commit) for a commit that you repair by hand.

5. Verify every Dispatch replica runs a release whose changelog says that the CI verify loop goes on after `ci-lane serve`, and that settles CI receipts by delivery and can prove receipt coverage.
   An older one stops that loop, and the listeners then hold their result events.
   Before a roll back to an older release, run `envoy-dispatch ci-lane legacy`.
   Update every webhook receiver to a listener release that [may have `ENVOY_CI_VERIFY` on](/legion/dispatch/server/ci-reconcile/#release-order), then turn it on there.
   Verify every webhook receiver stores the lane message and its receipt before writing the CI record, including when the record write is refused.
   Verify every webhook receiver runs the listener's suite-completeness guard with `ENVOY_CI_VERIFY` on, and `listener-ci-repairs` is bound and has folded applicable backfill answers.
   An unguarded listener can announce an incomplete head.

6. Run `envoy-dispatch ci-lane serve --generation <N>` for the activation the full backfill covered.
   The first serve in a deployment runs only once the comparison of [Before the first serve](#before-the-first-serve) leaves no line that is neither explained nor repaired.
   This switches issue results reads, check-state settling, merge decisions and, for a head that the record reads whole, the dashboard's GitHub proxy to the stored evidence, and stops the CI reconcile without deploying a release.
   A new activation does not inherit the switch.
   Run `envoy-dispatch ci-lane legacy` to reverse the switch without stopping copies.

   `serve` exits 2 and leaves the current mode in place for any refusal below.
   It exits 1 if it cannot reach the database or NATS.

   - Another operation holds the lane control lock or is writing the receipt intake's position (`ci_event_positions`, durable `dispatch-ci-receipts`).
     Retry after the operation finishes.

   - Generation `<N>` is not the latest activation, or it has no completed full backfill.
     Read `ci-lane status` and run the full backfill for the latest activation.

   - The activation was not published more than 5 minutes after the receipt-first migration (`20270102101100` in `schema_migrations`).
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

7. Run [`ci-backfill --needed`](/legion/dispatch/server/ci-backfill/#the-commits-that-issues-need) once an hour from then on.
   It reads a commit from before the activation that an issue comes to need later, and nothing else does.
   Run `ci-backfill --needed=all` once, for the closed issues: until then a check that CI proves there can read unread.

## Before the first serve

<a id="needs-by-changed-commits"></a>Until every Dispatch process runs a release whose changelog says that the repair searches its needs by changed commits, turn `ENVOY_GITHUB_CI_COPIES` on at no listener, and run no `ci-lane activate`, no full CI backfill and no `ci-lane serve`.
The copies alone fill the CI record, and from about 31,000 commits the repair's search ends at its limit and reads no incomplete object.
Before that release, each pass of the repair looks for needs at every commit in its scope, and a full backfill gives all of these commits rows.

`ci-lane serve` stops the CI reconcile.
Before you run it, update every listener to a release that [may have `ENVOY_CI_VERIFY` on](/legion/dispatch/server/ci-reconcile/#release-order), then turn it on where it is off.
Keep it on at these listeners through the switch and after a return to legacy: the CI verify loop, which answers the listeners' verify and read requests, runs in both serving modes.

Three limits hold while the lane serves:

- A commit gets no result event from the listener if it stopped being its pull request's head while its CI ran (the pull request was closed, or a push moved it on), became the head again, and no new check arrives there.
  A new CI run at the commit brings the event.

- A commit of which no CI message arrived at all gets no event from the listener.
  Start a new CI run at that commit, or start the work that waits for it again by hand.

- A new commit of a pull request from a fork gets no result event from the listener, because GitHub's CI messages for it name no pull request.
  A new CI run does not change that: read its checks on GitHub.
  Dispatch's own CI record still gets its results, because it goes by the commit.

Before the first serve in a deployment, once the full backfill of the activation is complete, compare the record with GitHub:

```sh
envoy-dispatch ci-backfill --compare
```

Start it as a Job ([CI backfill](/legion/dispatch/server/ci-backfill/#comparing-the-record-with-github)).
It names each result of an open pull request's head that the record holds otherwise than GitHub, each head that it could not read, and what the delivery receipts say was lost since the activation.
Explain or repair each line before you serve.

A commit status from before a recorded lane gap that no covered loss range holds ([CI repair](/legion/dispatch/server/ci-repair/), "What a covered range proves") reads `status_before_lane_gap` until something newer than the gap proves it: a newer status of its context, or, at the head of an open pull request, an answer of GitHub that holds a status of the context and whose read began after the gap.
A failed answer, an answer without the context and an older status that arrives late prove nothing.
The repair sends that read by itself ([CI repair](/legion/dispatch/server/ci-repair/)).

No repair and no backfill reads a merge group's head for that: one that `status_before_lane_gap` holds stays held until a newer status of each of those contexts is delivered, or until 30 days after its `merge_group` run was first stored.

## An outage nobody planned

Two lines of Dispatch at ERROR name this section ([Webhook redelivery](/legion/dispatch/server/webhook-redelivery/) describes them):

- `webhook redelivery cannot bring every delivery back in time`: the repeats will not bring back everything that the listener refused.
  Follow [The listener was down for too long](#the-listener-was-down-for-too-long) at once.

- `webhook redelivery has not finished a pass`: for 2 hours or longer, no pass has said whether the repeats suffice.
  The lines `webhook redelivery sweep failed` give the cause in `error`; remove it first.
  If the first line or `webhook delivery expired undelivered` comes after that, follow [The listener was down for too long](#the-listener-was-down-for-too-long).

No existing alert detects copies that are off.
A listener replica whose copies are off logs, at its start, `ENVOY_GITHUB_CI_COPIES unset: no copy of a CI delivery is published on GitHub's lane` (`packages/envoy/cmd/listener/main.go`).
From the first delivery such a replica takes until a suspension applies, the record can read a head whole while it lacks some of the head's CI, since it cannot know that the lane missed deliveries.
When you find such a replica, run `ci-lane suspend --generation <N> --id <id>` at once, and then follow [Recovery](#recovery).

### The listener was down for too long

While no listener answers, every delivery of GitHub fails, and GitHub sends none of them again by itself.
Dispatch asks GitHub to repeat them, about 2,250 an hour in production, and GitHub keeps a delivery for 72 hours.
So the length of the outage decides whether the repeats can bring everything back:

- one minute of a full outage in production's busiest hour takes about 3 hours of repeats;

- within the 72 hours, the repeats make good about 23 minutes of such an outage.

What a longer outage leaves over is lost.
The listener never took these deliveries, so there is no copy and no receipt of them, and no gap in the lane shows that they are missing.
In the line `webhook redelivery sweep`, the `due_` attributes count only the deliveries whose next try is due at that moment, so a small number there does not mean that little is left.
A pass reads at most 10,000 failures, so after a long outage the ERROR `webhook redelivery cannot bring every delivery back in time` can come hours later.
When you know that the outage was too long, do not wait for that line.

When the listener was down for longer than the repeats can make good:

1. Do not wait for the repeats to end.

2. Once every listener replica takes webhooks again and publishes the copies, follow [Recovery](#recovery) from its first step.
   It records the new activation that [Activations and suspensions](#activations-and-suspensions) asks for after such an interval, and then runs a full backfill.

A full backfill without a new activation is not enough.
It skips a commit that the record reads whole, and a commit can read whole while it lacks what the outage lost.
