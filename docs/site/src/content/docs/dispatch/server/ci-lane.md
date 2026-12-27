---
title: CI lane controls
---

Run `envoy-dispatch ci-lane` in a running Dispatch pod, so it uses that deployment's database and NATS settings:

```sh
kubectl -n <namespace> exec -i <dispatch-pod> -c <app-container> -- envoy-dispatch ci-lane status
```

## Activations and suspensions

Record an activation only after every listener replica that takes the App's webhooks publishes CI copies and the CI intake reads them.
Record it when the copies are first enabled, and after each interval that could lose deliveries without leaving evidence in the stream:

- copies were off, including during a listener rollback;

- Dispatch ran a build without the CI intake;

- the lane was down, unless webhook redelivery reports every failed delivery from that interval as delivered.

Record a suspension before copies go off.
Use [A planned shutdown of the copies](#a-planned-shutdown-of-the-copies), not a hand-written stream-gap row: the stream loses nothing when a listener publishes no copies.

## status

Run `envoy-dispatch ci-lane status` before choosing a generation.
Use the latest recorded generation plus one, or 1 for the first control, and a fresh id such as `activate-<date>`.

## suspend and activate

```sh
envoy-dispatch ci-lane suspend --generation <N> --id <id> [--wait 2m]
envoy-dispatch ci-lane activate --generation <N> --id <id> --evidence <file> [--wait 2m]
```

Use [The evidence record](#the-evidence-record) for activation.
Keep that file unchanged when repeating the same command: the digest includes the evidence, not just its id.
Require exit 0 before acting on a suspension or activation.
An exit code of 3 does not always mean that the control was refused: it may still apply.
Where its output says to run `ci-lane status` and then the command again, do that rather than record another control.

## The evidence record

The evidence is the operator's attestation of every path by which the GitHub App's webhooks reach a listener and each replica serving that path.
The command checks its shape, not its truth or completeness.
Write it as JSON and supply `--evidence <file>`, or `--evidence -` for standard input:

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

Gather it from these reads:

1. Start from the App's deployed webhook URL, on its settings page or in `GET /app/hook/config` signed with the App's JWT.
   Do not assume it is Dispatch's host: separate listener Deployments and more than one platform can receive webhooks.

2. Follow the URL through DNS and each load balancer, ingress or gateway to every listener Service serving it.
   Give each receiver path an entry with its name and platform.

3. For each Service, read its replicas and terminating endpoints, for example with `kubectl -n <listener-namespace> get endpointslices -l kubernetes.io/service-name=<listener-service> -o json`.
   Use `targetRef.name` for each replica id and `conditions.terminating` for its terminating state.
   Include every ready or terminating endpoint in `replicas` and every endpoint receiving requests in `endpoints`.

4. Read that pod's own `ENVOY_GITHUB_CI_COPIES` value from the line that the listener logs at its start: `ENVOY_GITHUB_CI_COPIES=on: …` where the pod copies, and `ENVOY_GITHUB_CI_COPIES unset: …` where it does not.
   Matching endpoints, selectors, pod UIDs or images do not prove the setting.
   Write a pod that does not copy as `"copies": false`: `ci-lane activate` then refuses the record until that pod copies.

Record the activation only after every serving replica copies and none is terminating.
To copy commit statuses too, set `ENVOY_MERGE_WINDOW_APP_ID` on the listener and point that App's webhook at it: the listener copies no `status` delivery of another App's webhook.

## A planned shutdown of the copies

Before a listener rollback or any other action that turns copies off:

1. Run `envoy-dispatch ci-lane legacy` to restore legacy readers and polling.
   Do this first, because the record of a suspended lane reads no head whole.
   Copying and intake go on.

2. Run `ci-lane suspend --generation <N> --id <id>` and require exit 0.

3. Turn copies off only after the suspension applies.

## Recovery

When copies can carry every delivery again:

1. Check every replica of every receiver path and write [The evidence record](#the-evidence-record).

2. Run `ci-lane activate --generation <N> --id <id> --evidence <file>` and require exit 0.

3. Run a full [CI backfill](/legion/dispatch/server/ci-backfill/), not `--statuses-only`, more than 10 minutes after the activation.
   With the copies off, no check run or workflow copy reached Dispatch either.
   Run it again until it exits 0 and its last line meets [the conditions for the switch](/legion/dispatch/server/ci-backfill/#the-last-line).

4. Verify that every Dispatch replica supports `ci-lane serve`.
   Verify that every webhook receiver has the suite-completeness guard and that `listener-ci-repairs` is bound and has folded applicable backfill answers.
   Keep `ENVOY_CI_VERIFY` on until the guarded listener is deployed, then turn it off on every serving listener before the switch: the verify loop cannot answer after the switch, and an unguarded listener can announce an incomplete head.

5. Run `envoy-dispatch ci-lane serve --generation <N>` for the activation covered by the full backfill.
   Before the first serve, complete both proofs below.
   Repeat recovery after a new activation; it does not inherit the previous activation's serving selection.
   To reverse the switch without stopping copies, run `envoy-dispatch ci-lane legacy`.

## Before the first serve

A CI copy expires 12 hours after the hub stores it, whether or not Dispatch has read it, and the legacy polling loops stop at `ci-lane serve`.
So before the first serve in a deployment, and before any release that deletes those loops, both of these proofs pass, each recorded with its run where the deployment tracks the switch:

1. Peak load fits the deployed CI streams.
   On a hub built as production's is, with the same stream limits, prefill 12 hours of CI copies at the busiest hour's mix of kinds, `workflow_job` included, and 72 hours of the other streams' traffic.
   Then publish a 30-minute surge at ten times the busiest hour.
   It passes when the hub refuses no publish, each stream keeps at least 10% of its byte limit free at the end of the surge, each copy expires 12 hours after it was stored, and no server's storage or memory reaches its limit.
   Record each stream's stored bytes, each server's storage and memory high-water marks, the publishes accepted and refused, and the expiry.

2. An outage longer than 12 hours is repaired with one GitHub read for each object it missed.
   While CI deliveries arrive, keep Dispatch's CI intake from reading for more than 12 hours and well under the 72 hours that `ENVOY_CI_RECEIPTS` keeps each delivery's receipt, then let it read again.
   Take the missed objects from GitHub's deliveries during the outage, not from a list the test supplies, and check that each one's copy expired while its receipt survived.
   Count Dispatch's GitHub requests by object, for the caller `ci_repair` alone, so the legacy loops' reads stay out of the count.
   It passes when the CI intake records the gap, each missed object's state in the record matches GitHub's, each missed object is read exactly once, an object whose copy Dispatch had read before the outage is not read, and the count holds after a restart of Dispatch and its next repair pass.
   The gap also holds each commit status stored before it, so run `ci-backfill --statuses-only` before you expect an open head to read whole; those reads count under `ci_backfill`.

## An outage nobody planned

The stream loses nothing while a listener's copies are off, so no gap row and no gap alarm shows it.
From the first delivery received with copies off until a suspension applies, the record can appear whole while missing CI.
On finding such a replica, run `ci-lane suspend --generation <N> --id <id>` at once, then follow [Recovery](#recovery).
