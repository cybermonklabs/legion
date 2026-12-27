---
title: CI backfill
---

Run `envoy-dispatch ci-backfill` as a Kubernetes Job to recover CI that did not reach Dispatch's record.

- Run a full backfill after an outage of the CI lane, a rollback of the webhook listener or its CI copies, or a rollback of Dispatch past its CI intake.
  Follow [CI lane recovery](/legion/dispatch/server/ci-lane/#recovery) to record the activation first.

- After a recorded lane gap, run with `--statuses-only` to refresh the open pull requests' current status contexts.
  This form leaves out heads with no record: a gap can lose every event of a head, and statuses alone would make it read whole without its check runs, suites and workflow runs.
  Use the full run for those heads.

Run one backfill at a time, and start none within 60 minutes of the previous run's `last call`.
Each run counts its own calls alone, so another run inside that hour would spend the allowance a second time.

Start the run more than 10 minutes after the latest activation, so that it also lists the heads pushed within the activation's 5-minute margin.
The command exits 2 before then and names the time after which it starts.

## Starting a run

Run these commands from a checkout of the deployed release, with a login that can read the Deployment and create Jobs in Dispatch's namespace.
Take any cluster-admin entitlement the deployment requires first.

```sh
kubectl -n <namespace> get deployment <hostname> -o json |
  jq -f packages/envoy/cmd/dispatch/ci-backfill-job.jq --args -- --steady-hour <owner>=<core_used> --hours <HH-HH> |
  kubectl -n <namespace> create -f -
```

Use Dispatch's namespace for `<namespace>` and its app Deployment for `<hostname>`.
Supply one `--steady-hour <owner>=<core_used>` for each installation whose heads the run reads, as [The readings and the allowance](#the-readings-and-the-allowance) describes.
Add `--statuses-only` only for the status refresh after a recorded gap.

Read the Job's output, including its last line, with `kubectl -n <namespace> logs job/dispatch-ci-backfill-<suffix> -c ci-backfill`, using the name that `kubectl create` prints.
Run another Job by hand if needed: `backoffLimit: 0` and `restartPolicy: Never` prevent Kubernetes from repeating the allowance automatically.
Keep the Cloud SQL Auth Proxy an init container with `restartPolicy: Always`: Kubernetes stops such a sidecar once the backfill ends, but a proxy among the ordinary containers would keep the Job from completing.

The Job must reach NATS at an address inside the cluster, and the hub's NetworkPolicy must admit Dispatch's namespace.
Where the app's container sets `ENVOY_NATS_SOCKS5_PROXY`, the Job cannot reach NATS: the front door's NetworkPolicy admits the proxy's port from the app's and the listener's pods alone.

## The window

Choose UTC hours when the installations' steady use is lowest, so the backfill has the largest allowance.
Use `--hours HH-HH`, such as `00-06` or `22-04` across midnight, or omit it to run in every hour.

## The readings and the allowance

For each installation, read the last 7 days of Cloud Logging with this query:

```
jsonPayload.msg="github_rate_reading" AND jsonPayload.program="dispatch" AND jsonPayload.owner="<owner>" AND jsonPayload.before_reset=true
```

Take the largest `jsonPayload.core_used` among the lines whose `jsonPayload.core_reset` falls between the window's start and 60 minutes after its end, on any day.
Without `--hours`, take the largest of all of them.
Give that count as `--steady-hour <owner>=<core_used>`.
The reading keeps room for the installation's own work, since the run may spend only a fixed share of the installation's limit less that reading.
Where the command refuses an installation for its allowance, choose a quieter window and take the reading again.

## The last line

An exit code of 0 does not mean that the record is complete.
`ci-lane serve` accepts the run only where its last line shows heads listed and `0 heads still not whole`, `0 open heads still held`, `0 status contexts the list did not reach` and `0 heads whose status list stopped at 10 pages`.
Run a full backfill again while heads are still not whole or still held: a pull request can reach Dispatch after the run listed its heads.
Another run does not by itself help a head whose status list stopped at 10 pages, because it reads the same newest pages again.

Heads whose only gaps are suites running now need no new run, since CI started or went on after the run read them.
