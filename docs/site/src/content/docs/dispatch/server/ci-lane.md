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
  The results routes, the check-state settler and the merge bot's gate read each check CI proves from the record alone, and the merge window reads its view of a head's checks from it.
  The dashboard's GitHub proxy answers a commit's check runs and workflow runs from it where the record knows the head and reads it whole, and reads GitHub for any other head.
  No Dispatch process answers a listener's verify request, so a listener with `ENVOY_CI_VERIFY` on announces no head's checks: run every listener with it off.

- A control: an activation or a suspension.
  The intake writes each control it applies to the table `ci_lane_controls`, and keeps each message it cannot apply, with its reason and error text, in the table `ci_event_parked` (it parks the message).

## Activations and suspensions

An activation is the moment from which every listener replica that takes GitHub's webhooks publishes the copies, and the CI intake reads them.
You record it with `ci-lane activate` once that holds.
Until the first activation is recorded, the CI record reads no head whole (gap `lane_not_active`).
After each activation, no head reads whole either until a full [CI backfill](/legion/dispatch/server/ci-backfill/) run of that activation records its completion (gap `lane_not_backfilled`, which touches every name): the record may lack a delivery the lane did not carry before the activation.
After each activation, too, a stored fact that the record cannot prove was made after the activation reads `before_activation`, and its head is held as a whole (`head_before_activation`) until a full backfill run made after the activation covers it ([CI backfill](/legion/dispatch/server/ci-backfill/) says which times prove it).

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

## A planned shutdown of the copies

Before anything turns the copies off, such as a listener rollback or a roll back of `ENVOY_GITHUB_CI_COPIES`:

1. Run `ci-lane suspend --generation <N> --id <id>`, and wait for it to exit 0.

2. Only then turn the copies off, or roll the listener back.

While the lane is suspended, no head reads whole, so every check CI proves reads unread: the results routes answer it `read_failed`, and neither the merge window nor the merge bot's gate counts it as passed.

## Recovery

When the copies are to carry every delivery again:

1. Check that every replica of every receiver path publishes the copies, as steps 1 to 4 of [The evidence record](#the-evidence-record) say.

2. Write your evidence record from those reads.

3. Run `ci-lane activate --generation <N> --id <id> --evidence <file>`, and wait for it to exit 0.

4. Run a full [CI backfill](/legion/dispatch/server/ci-backfill/), not `--statuses-only`, more than 10 minutes after the activation.
   Run none while a Dispatch release rolls: start it only once every replica of Dispatch runs the same build, and run it again after a rollback of Dispatch.
   Until a full run records its completion, every check CI proves reads unread (`lane_not_backfilled`), as while the lane was suspended.
   Run it again until a run records the completion: its last line ends `full backfill of activation <N> recorded`, or `full backfill of activation <N> recorded; <x> heads of <y> repositories it could not read held` ([CI backfill](/legion/dispatch/server/ci-backfill/)).
   A full run records it though some heads stay not whole, and though it could not read some repositories, for which it exits 1; a failure of no one repository, such as the database's or a rate limit, records nothing, and so does a run that a suspension overtakes: it stops before its next hold and answer, with `not recorded: the CI lane changed under the run`.
   Each such head stays not whole on its own: a head with older facts stays held (`head_before_activation`) until a full run covers it, and so does a head whose status list a run stopped at 10 pages, a head of a repository a run could not read, and a head whose read a run began and stopped before it covered the head.
   Run the backfill again for those until it reads them whole.

## Rolling Dispatch back or forward

Before you roll Dispatch back to the release before this one:

1. Let any running `envoy-dispatch ci-backfill` Job end, then wait until the CI intake has applied every answer it published: the intake's `dispatch-ci-notifications` consumer of the `ENVOY_NOTIFICATIONS` stream holds no message it has not delivered (`num_pending` 0) and none it has delivered and not acknowledged (`num_ack_pending` 0), since a cover the intake has fetched and not yet applied counts too.
   Read both with the NATS CLI, as Dispatch's NATS user: `nats consumer info ENVOY_NOTIFICATIONS dispatch-ci-notifications --json | jq '{num_pending, num_ack_pending}'`; its text form names them `Unprocessed Messages` and `Outstanding Acks`.
   A cover still queued could otherwise be applied by the other build, which records covers its own way.

2. Suspend the CI lane (`ci-lane suspend --generation <N> --id <id>`).
   The release before ignores a hold written after a cover, so it must serve no CI from a record this release's holds and covers describe.

After the rollback, record a fresh activation (`ci-lane activate`), run the release before's full backfill for it, and only then run its `ci-lane serve`.

Before you roll forward to this release, do the same first step: let any running backfill end and wait until the consumer's `num_pending` and `num_ack_pending` are both 0, since a queued cover could be applied by the other build.

During a roll, the old and the new build's CI writers can deadlock each other, since the build before takes none of this build's locks, and Postgres then aborts one of their transactions.
Roll this release only from a release whose CI intake redelivers a message a lock conflict aborted (a deadlock, a serialization failure, a lock timeout or a statement timeout: SQLSTATE 40P01, 40001, 55P03 or 57014) rather than park it; then Postgres aborting either build's transaction loses nothing, since this release hands such a message back too.

## An outage nobody planned

No existing alert detects copies that are off.
A listener replica whose copies are off logs, at its start, `ENVOY_GITHUB_CI_COPIES unset: no CI delivery is published whole on GitHub's lane` (`packages/envoy/cmd/listener/main.go`).
From the first delivery such a replica takes until a suspension applies, the record can read a head whole while it lacks some of the head's CI, since it cannot know that the lane missed deliveries.
When you find such a replica, run `ci-lane suspend --generation <N> --id <id>` at once, and then follow [Recovery](#recovery).
