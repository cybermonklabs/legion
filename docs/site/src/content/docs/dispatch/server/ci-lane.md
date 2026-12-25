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

- The CI lane: the NATS subjects `notifications.github.<owner>.<repo>.ci.…`, on which each listener replica that takes GitHub's webhooks publishes a copy of each CI delivery (check runs, check suites, workflow runs, workflow jobs and commit statuses).

- The copies: those published deliveries.
  A listener replica publishes them only where its setting `ENVOY_GITHUB_CI_COPIES` is on.

- The CI intake: the part of the Dispatch server that reads the lane and alone writes the CI record.

- The CI record: the tables in Dispatch's database (`DATABASE_URL`) that hold each head's CI.
  A head is a commit a pull request points to; it reads whole when the record can show all of its CI.

- Legacy serving: Dispatch uses the listener's CI record for check-state settling and the merge window, and lists GitHub check runs for the results routes.
  It keeps both legacy polling loops where NATS and a GitHub App key are configured.
  This remains the default until `ci-lane serve`.

- A control: an activation or a suspension.
  The intake writes each control it applies to the table `ci_lane_controls`, and keeps each message it cannot apply, with its reason and error text, in the table `ci_event_parked` (it parks the message).

## Activations and suspensions

An activation (INFRA-7179 spec v25) is the moment from which every listener replica that takes GitHub's webhooks publishes the copies, and the CI intake reads them.
You record it with `ci-lane activate` once that holds.
Until the first activation is recorded, the CI record reads no head whole (gap `lane_not_active`).
After each activation, a stored fact that the record cannot prove was made after the activation reads `before_activation`, and its head is held as a whole (`head_before_activation`) until a full backfill run made after the activation covers it (INFRA-7179 spec v26; [CI backfill](/legion/dispatch/server/ci-backfill/) says which times prove it).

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
ci-lane: <state>
```

The state is `not active` where no control is recorded, `active since generation <N>` where the latest control is an activation, and `suspended at generation <N>` where it is a suspension.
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

3. It publishes the control under the message id `lane-control:<N>:<id>`.

4. It waits, for up to `--wait` (2 minutes when not given), for the intake's verdict, which it reads from `ci_lane_controls` and `ci_event_parked`.
   Generation `<N>` recorded with this request's digest exits 0.
   A parked copy of this message exits 3, with the intake's reason and error text.
   Generation `<N>` recorded with another digest exits 3.
   A wait that ends with none of these exits 3: the control may still apply, so run `ci-lane status`, and then the same command again.

The command prints one line, on standard output where it exits 0 and on standard error otherwise:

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

The command accepts a record with at least one receiver, each with a name, a platform, at least one endpoint and at least one replica, each endpoint the id of one of its replicas, and each replica's id given once, copying and not terminating.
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
   `ENVOY_GITHUB_CI_COPIES=on: each CI delivery is also published whole on GitHub's lane, …` where it is `on`, and `ENVOY_GITHUB_CI_COPIES unset: no CI delivery is published whole on GitHub's lane` where it is unset or empty.
   Only `on` copies: an unset or empty value, or any other value, is `"copies": false`, even where the endpoints, the Service's selector, the pod UIDs and the image all agree with the replicas that copy.
   For example, a ready pod whose start line reads `ENVOY_GITHUB_CI_COPIES unset: …` goes in the record as `{"id": "<replica-2>", "copies": false, "terminating": false}`, and `ci-lane activate` refuses the record, with exit 2 and `receiver <receiver> replica <replica-2> does not copy CI deliveries`, until that pod copies.

Record the activation only where every replica of every path publishes the copies and none is terminating.
Record it also only once every listener replica that stores copies, and every Dispatch process, runs a release that stores each receipt before its copy, and after that roll has finished: a lane gap clears only under an activation newer than that release's migration, more than 5 minutes before the gap's copies ([CI repair](/legion/dispatch/server/ci-repair/), "What a covered range proves").
Dispatch also checks the writers itself: such a release marks every receipt it stores `receipt_first`, and a receipt without that mark stored from 5 minutes before the activation on keeps every gap under that activation marked, until a new activation after the last such writer has gone.
Gaps clear only once Dispatch's ledger of committed receipts reaches back past the receipt stream's first retained receipt: create the `dispatch-ci-receipts` durable again from the topology after the Dispatch roll, or wait out the receipt stream's 72-hour retention.
`ci-lane serve` refuses an activation under which no gap can clear, and a ledger that does not reach back so ([Recovery](#recovery), step 6).
Before rolling either the listener or Dispatch back past that release, and before replacing `ENVOY_CI_COPIES` or `ENVOY_CI_RECEIPTS`, follow [A planned shutdown of the copies](#a-planned-shutdown-of-the-copies) in order: switch to legacy, suspend, then drain.
After a stream replacement, follow [Recovery](#recovery), whose activation is the one the replacement's gaps clear under.

## A planned shutdown of the copies

Before anything turns the copies off, such as a listener rollback or a roll back of `ENVOY_GITHUB_CI_COPIES`, and before a roll back of Dispatch past the release that stores each receipt before its copy or the replacement of `ENVOY_CI_COPIES` or `ENVOY_CI_RECEIPTS`:

1. Run `envoy-dispatch ci-lane legacy` to restore the old results and merge readers and the CI reconcile and verify loops.
   This changes serving only; copies still arrive and the intake still stores them.

2. Run `ci-lane suspend --generation <N> --id <id>`, and wait for it to exit 0.

3. Drain: turn the copies off, and check that every listener pod that started with copies on has exited, so no publish of it is still in flight.

4. Only then roll the listener or Dispatch back, or replace the stream.

## Recovery

When the copies are to carry every delivery again:

1. Check that every replica of every receiver path publishes the copies, as steps 1 to 4 of [The evidence record](#the-evidence-record) say.

2. Write your evidence record from those reads.

3. Run `ci-lane activate --generation <N> --id <id> --evidence <file>`, and wait for it to exit 0.
   Run it more than 5 minutes after Dispatch's migration to the release that stores receipts before copies: an activation published earlier exits 0 but never lets a covered loss range clear a lane gap.
   If you activated earlier, suspend the lane and activate it again.

4. Run a full [CI backfill](/legion/dispatch/server/ci-backfill/), not `--statuses-only`, more than 10 minutes after the activation.
   Heads with older facts stay held (`head_before_activation`) until a full run covers them.
   Run it again until its last line shows `0 heads still not whole` and `0 open heads still held`, with a nonempty scope.

5. Verify every Dispatch replica runs the release that supports `ci-lane serve`.
   Verify every webhook receiver runs the listener's suite-completeness guard, `listener-ci-repairs` is bound and has folded applicable backfill answers, and every serving listener has `ENVOY_CI_VERIFY` off.
   Keep verification on until the guarded listener is deployed:
   the verify loop cannot answer after the switch, and an unguarded listener can announce an incomplete head.

6. Run `envoy-dispatch ci-lane serve --generation <N>` for the activation the full backfill covered.
   This switches the results endpoints, check-state settling, merge decisions and the dashboard's GitHub proxy to the stored evidence, and stops both legacy CI polling loops without deploying a release.
   The proxy answers a head's check runs and workflow runs from it where the record reads the head whole, and reads GitHub for any other head.
   A new activation does not inherit the switch.
   Run `envoy-dispatch ci-lane legacy` to reverse the switch without stopping copies.

   `serve` reaches NATS as `activate` does, and switches only once a lane gap under the activation can clear.
   It exits 2, names the reason and switches nothing where one of these holds; a database or a broker it cannot reach exits 1.

   - generation `<N>` is not the latest control, or has no completed full backfill: read `ci-lane status`, and run the full backfill of the latest activation;

   - the activation was not published more than 5 minutes after Dispatch's migration to the release that stores receipts before copies: suspend the lane and activate it again;

   - a receipt without the `receipt_first` mark was stored from 5 minutes before the activation on: find the listener that stores copies before their receipts and roll it forward, then suspend the lane and activate it again more than 5 minutes after it has gone, and run the full backfill again;

   - the receipt intake holds no position on `ENVOY_CI_RECEIPTS` and `dispatch-ci-receipts`, has not started its ledger of committed receipts, or has not applied every receipt either read of the stream holds, or the durable has not acknowledged them: wait for the intake, and read the [CI intake](/legion/dispatch/server/ci-intake/)'s metrics where it does not catch up;

   - `ENVOY_CI_RECEIPTS` retains no receipt, which proves no coverage of anything: wait until a copy's receipt is stored and the intake applies it, then run `serve` again;

   - `ENVOY_CI_RECEIPTS` holds a receipt the intake parked and never applied (`ci_event_parked`): an acknowledged receipt nobody applied covers nothing. A row of reason `no_handler` is replayed by an intake of a release that handles its kind, so deploy that release; read an `undecodable` or `poison` row's error, fix what it names, and have the intake apply it;

   - `dispatch-ci-receipts` is not the durable the topology declares (every receipt, explicit acknowledgements, no delivery limit, no headers-only delivery, no push subject), or its acknowledgement floor passed a receipt the intake never committed, which a purge of the stream, its retention or a re-created durable also leaves: create the durable again from the topology;

   - the ledger of committed receipts starts at or after the first receipt `ENVOY_CI_RECEIPTS` retains: create `dispatch-ci-receipts` again from the topology, or wait out the stream's 72-hour retention.

## An outage nobody planned

No existing alert detects copies that are off.
A listener replica whose copies are off logs, at its start, `ENVOY_GITHUB_CI_COPIES unset: no CI delivery is published whole on GitHub's lane` (`packages/envoy/cmd/listener/main.go`).
From the first delivery such a replica takes until a suspension applies, the record can read a head whole while it lacks some of the head's CI, since it cannot know that the lane missed deliveries.
When you find such a replica, run `ci-lane suspend --generation <N> --id <id>` at once, and then follow [Recovery](#recovery).
