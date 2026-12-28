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
   `ENVOY_GITHUB_CI_COPIES=on: each CI delivery is also published whole on GitHub's lane, …` where it is `on`, and `ENVOY_GITHUB_CI_COPIES unset: no CI delivery is published whole on GitHub's lane` where it is unset or empty.
   Only `on` copies: an unset or empty value is `"copies": false`, even where the endpoints, the Service's selector, the pod UIDs and the image all agree with the replicas that copy.
   For example, a ready pod whose start line reads `ENVOY_GITHUB_CI_COPIES unset: …` goes in the record as `{"id": "<replica-2>", "copies": false, "terminating": false}`, and `ci-lane activate` refuses the record, with exit 2 and `receiver <receiver> replica <replica-2> does not copy CI deliveries`, until that pod copies.

Record the activation only where every replica of every path publishes the copies and none is terminating.

## A planned shutdown of the copies

Before anything turns the copies off, such as a listener rollback or a roll back of `ENVOY_GITHUB_CI_COPIES`:

1. Run `envoy-dispatch ci-lane legacy` to restore the old results and merge readers and the CI reconcile and verify loops.
   This changes serving only; copies still arrive and the intake still stores them.
   Then set `ENVOY_CI_VERIFY=on` again on every serving listener: with it off, a head can settle with no verify read.
   Do step 1 also before Dispatch goes back to a release without `ci-lane serve`.

2. Run `ci-lane suspend --generation <N> --id <id>`, and wait for it to exit 0.

3. Only then turn the copies off, or roll the listener back.

## Recovery

When the copies are to carry every delivery again:

1. Check that every replica of every receiver path publishes the copies, as steps 1 to 4 of [The evidence record](#the-evidence-record) say.

2. Write your evidence record from those reads.

3. Where `ci-lane status` still shows the lane active, run `ci-lane suspend --generation <N> --id <id>` first, because an activation follows a suspension.
   If the lane was serving, set `ENVOY_CI_VERIFY=on` again on every serving listener.
   Then run `ci-lane activate --generation <N> --id <id> --evidence <file>`, with the next generation, and wait for it to exit 0.

4. Run a full [CI backfill](/legion/dispatch/server/ci-backfill/), not `--statuses-only`, more than 10 minutes after the activation.
   Heads with older facts stay held (`head_before_activation`) until a full run covers them.
   Run it again until it exits 0 and its last line shows `0 heads still not whole`, `0 open heads still held`, `0 status contexts the list did not reach` and `0 heads whose status list stopped`, with a nonempty scope.
   A head with facts from before the activation whose status list passes 10 pages is cut on every run, so the lane cannot serve while a run lists it: until its pull request closes, or, for the last head of a merged one, 30 days after the merge.
   A lost earlier attempt of a run, or a receipt that the repair could not read, also keeps its head not whole on every run.

5. Verify every Dispatch replica runs the release that supports `ci-lane serve`.
   Verify every webhook receiver runs the listener's suite-completeness guard, `listener-ci-repairs` is bound and has folded applicable backfill answers, and every serving listener has `ENVOY_CI_VERIFY` off.
   Keep verification on until the guarded listener is deployed:
   the verify loop cannot answer after the switch, and an unguarded listener can announce an incomplete head.

6. Run `envoy-dispatch ci-lane serve --generation <N>` for the activation the full backfill covered.
   The first serve in a deployment runs only once both proofs of [Before the first serve](#before-the-first-serve) have passed.
   This switches the results endpoints, check-state settling, merge decisions and, for a head that the record reads whole, the dashboard's GitHub proxy to the stored evidence, and stops both legacy CI polling loops without deploying a release.
   A new activation does not inherit the switch.
   Run `envoy-dispatch ci-lane legacy` to reverse the switch without stopping copies, then set `ENVOY_CI_VERIFY=on` again on every serving listener.

## Before the first serve

A CI copy expires 12 hours after the hub stores it (`ENVOY_CI_COPIES`, `MaxAge`), whether or not Dispatch has read it, and `ci-lane serve` stops the legacy polling loops.
So before the first serve in a deployment, and before any release that deletes those loops, both of these proofs pass, each recorded with its run where the deployment tracks the switch:

1. Peak load fits the CI streams as they are deployed.
   On a hub built as production's is, with the same stream limits, prefill 12 hours of CI copies at the busiest hour's mix of kinds, `workflow_job` included, and 72 hours of the other streams' traffic.
   Then publish a 30-minute surge at ten times the busiest hour.
   It passes when the hub refuses no publish, each stream keeps at least 10% of its byte limit free at the end of the surge, each copy expires 12 hours after it was stored, and no server's storage or memory reaches its limit.
   Record each stream's stored bytes, each server's storage and memory high-water marks, the publishes accepted and refused, and the expiry.

2. An outage longer than 12 hours is repaired with one GitHub read for each object it missed.
   While CI deliveries arrive, keep Dispatch's CI reader from reading for more than 12 hours and well under the 72 hours that `ENVOY_CI_RECEIPTS` keeps each delivery's receipt, so the hub expires copies that Dispatch never read while their receipts remain, then let it read again.
   Dispatch finds a missed object from its receipt; past the receipts' 72 hours it reads nothing and reports the window incomplete.
   Take the missed objects from GitHub's deliveries during the outage, but not its `merge_group` deliveries or a pull request's `enqueued` and `dequeued`, which the repair never reads, and not from a list the test supplies, and check that each one's copy expired while its receipt survived.
   Count Dispatch's GitHub requests by object, for the caller `ci_repair` alone, so the legacy loops' reads stay out of the count.
   It passes when the CI intake records the gap, each missed object's state in the record matches GitHub's, each missed object is read exactly once, an object whose every copy Dispatch had read before the outage is read not at all, and the count holds after a restart of Dispatch and its next repair pass.
   The gap also leaves each commit status whose last message was published before the gap's end reading `status_before_lane_gap`, where its head is an open pull request's or has a `merge_group` run first stored in the last 30 days.
   Such a head can read whole again once each of those statuses is delivered or read again: `ci-backfill --statuses-only` reads those of open pull requests, under `ci_backfill`, not `ci_repair`, and no backfill reads a merge group's.

## An outage nobody planned

No existing alert detects copies that are off.
A listener replica whose copies are off logs, at its start, `ENVOY_GITHUB_CI_COPIES unset: no CI delivery is published whole on GitHub's lane` (`packages/envoy/cmd/listener/main.go`).
From the first delivery such a replica takes until a suspension applies, the record can read a head whole while it lacks some of the head's CI, since it cannot know that the lane missed deliveries.
When you find such a replica, run `ci-lane suspend --generation <N> --id <id>` at once, set `ENVOY_CI_VERIFY=on` again on every serving listener if the lane was serving, and then follow [Recovery](#recovery).
