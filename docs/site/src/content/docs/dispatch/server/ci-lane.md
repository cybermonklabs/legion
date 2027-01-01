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
   Heads with older facts stay held (`head_before_activation`) until a full run covers them.
   Run it again until it exits 0 and its last line shows `0 heads still not whole`, `0 open heads still held`, `0 status contexts the list did not reach` and `0 heads whose status list stopped`, with a nonempty scope.
   A head with facts from before the activation whose status list passes 10 pages is cut on every run, so the lane cannot serve while a run lists it: until its pull request closes, or, for the last head of a merged one, 30 days after the merge.
   A lost earlier attempt of a run, or a receipt that the repair could not read, also keeps its head not whole on every run.

5. Verify every Dispatch replica runs the release that records CI settlements by delivery and can prove receipt coverage.
   Verify every webhook receiver stores the lane message and its receipt before writing the CI record, including when the record write is refused.
   Verify every receiver runs the listener's suite-completeness guard, `listener-ci-repairs` is bound and has folded applicable backfill answers, and every serving listener has `ENVOY_CI_VERIFY` off.
   Keep verification on until the guarded listener is deployed:
   the verify loop cannot answer after the switch, and an unguarded listener can announce an incomplete head.

6. Run `envoy-dispatch ci-lane serve --generation <N>` for the activation the full backfill covered.
   The first serve in a deployment runs only once both proofs of [Before the first serve](#before-the-first-serve) have passed.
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

## Before the first serve

A CI copy expires 12 hours after the hub stores it (`ENVOY_CI_COPIES`, `MaxAge`), whether or not Dispatch has read it, and `ci-lane serve` stops the legacy polling loops.
So before the first serve in a deployment, and before any release that deletes those loops, both of these proofs pass, each recorded with its run where the deployment tracks the switch.
The checks below on an applied copy, a repair and a whole head do not count a `merge_group` delivery, or a pull request's `enqueued` or `dequeued`: Dispatch refuses the copy (reason `subject`), and the repair never reads it.

1. Peak load fits the CI streams as they are deployed.
   On a hub built as production's is, with the same stream limits and duplicate windows, prefill 12 hours of CI copies at the busiest hour's mix of kinds, `workflow_job` included, and 72 hours of the other streams' traffic.
   Then publish a 30-minute surge at ten times the busiest hour.
   Send each CI delivery of the prefill and the surge to the listener as GitHub would, and write each one to a ledger kept apart from the hub and Dispatch.
   Dispatch's CI readers, the consumers `dispatch-ci` and `dispatch-ci-receipts`, read throughout as they are deployed, and each disconnects and reconnects at least once during the surge.
   It passes when all of these hold:

   - the hub refuses no publish, each stream keeps at least 10% of its byte limit free at the end of the surge, each copy expires 12 hours after it was stored, and no server's storage reaches its limit;

   - the ledger is not empty, each delivery in it has exactly one stored copy, at least two receipts (for each attempt GitHub makes, the listener stores one before the copy and, once the hub acknowledges the copy, one marked `copy_accepted` that names the copy's sequence) and Dispatch's committed effect (its `ci_<kind>` row in `applied_deliveries` with no row for it in `ci_event_held`), and each copy, receipt and `ci_` applied record of the run belongs to a delivery in the ledger;

   - Dispatch applies each copy before the copy expires, and after the surge both readers catch up, with no message left undelivered or unacknowledged on either consumer, before any copy of the surge is 12 hours old;

   - no head reads whole while the ledger holds a delivery for it that Dispatch has not applied.
     Read one head of the run in the same way, at the same moments, on the release and on the control build below: first the head must read whole; then Dispatch holds the apply of one update for it, and the head is read while that update is held; then that update, the head's only held one, applies, and the head is read again.
     On the release, the head must read incomplete while the update is held, and whole again once it applies.
     To show this check can fail, a control run makes the same reads on a build that ignores the hold when it judges the head, so Dispatch serves the head whole while the update is held, and this check must fail on that run;

   - through the prefill, the surge and the catch-up, each server's nats-server resident memory stays at most 70% of its container's memory limit with its Go heap below its `GOMEMLIMIT`, the hub's memory bound for steady load;

   - in that time no container is killed for memory, no server restarts, and no container's memory-pressure counters rise (`high`, `max`, `oom` and `oom_kill` in its cgroup's `memory.events`).

   Record each stream's stored bytes, each server's storage high-water mark, each server's peak resident memory and Go heap beside their limits in each of the prefill, the surge and the catch-up, each container's file-backed memory (`file` in its cgroup's `memory.stat`) and, apart from it, its file pages on the kernel's reclaim lists (`active_file` and `inactive_file`), an estimate of its reclaimable page cache, the publishes accepted and refused, the ledger's count beside the copies, receipts and applied records, the readers' lag, and the expiry.

2. An outage longer than 12 hours is repaired with one GitHub read for each object it missed.
   While CI deliveries arrive, keep Dispatch's CI reader from reading for more than 12 hours and well under the 72 hours that `ENVOY_CI_RECEIPTS` keeps each delivery's receipt, so the hub expires copies that Dispatch never read while their receipts remain, then let it read again.
   Wherever it runs, the run uses the release builds of the listener and `envoy-dispatch`, the deployed stream topology, and the deployed NATS grants.
   The measured `envoy-dispatch` uses a database of its own, never production's, so production's first `serve` still waits for both proofs.
   It also uses a NATS broker of its own, with production's streams, accounts and grants: Recovery's `ci-lane activate` publishes to the notification stream its NATS configuration names, so the test activation and the backfill must never reach production's broker.
   Before the outage, on that database, record an activation and run a full CI backfill, as steps 1 to 4 of [Recovery](#recovery) say.
   Then show that the checks below can fail, with NATS and the App key set: `GET /healthz` must read a state other than `off` in `github.ci_reconcile.state`, and the `dispatch: request` log line of one `GET /api/v2/issues/<key>/checks`, for an issue whose check names a CI check on a head under test, must hold no `ci_heads_whole` field.
   Then run `envoy-dispatch ci-lane serve --generation <N>` on that database, which must print `ci-lane: serving stored CI evidence from activation <N>`, and restart the measured process.
   From then on, `DeriveCIResults` reads `ci_lane_serving` on each results read and takes the event-backed reader where it reads true (`packages/envoy/internal/dispatch/api/core/results_ci.go`), and `runLegacyCIPolling` reads the same view and starts neither the reconcile loop nor the verify loop (`packages/envoy/cmd/dispatch/startup_ci_polling.go`).
   Check in the measured process, at least a minute after each of its starts and at the end of each run, that:

   - `select serving from ci_lane_serving` on its `DATABASE_URL` reads `t`;

   - `GET /healthz` reads `off` in `github.ci_reconcile.state`, the entry that covers both loops, and the log since that start holds no `dispatch: read CI serving mode` or `dispatch: open legacy CI polling` line: at a start, either error leaves that state `off` before any loop runs, but a later `dispatch: read CI serving mode` error only retries, and a loop already running stays on; any other state, or a `github` of `null`, fails;

   - one `GET /api/v2/issues/<key>/checks`, for an issue whose check names a CI check on a head under test, writes a `dispatch: request` log line that holds `ci_heads_whole`, `ci_heads_not_whole`, `ci_heads_unknown` and `ci_heads_failed`, the counts that only the event-backed reader writes (`accesslog.NoteCIHeads`), never the legacy results reader, which lists the head's check runs on GitHub instead.
     The `envoy_dispatch_github_requests_total` sample with `caller="results"` on `GET /metrics` cannot show which reader served: it also counts the results routes' reads of a repository and of its default branch, which both readers make, and it leaves out each `304` answer;

   - `GET /metrics` shows no `envoy_dispatch_github_requests_total` sample above 0 with `caller="ci_reconcile"` or `caller="ci_verify"`.
     That counter counts each request of the caller, a transport error included, but not a `304` answer or a `GET /rate_limit` read, so the count of each request as it leaves Dispatch (below) still covers those;

   Also check, without stopping production's CI reader, that the live path works with the deployed identities: a production delivery's receipt reaches production Dispatch through `dispatch-ci-receipts`, and each GitHub App installation the drain test (below) replays can read an object; read both streams' `MaxAge` from the live hub.
   Dispatch finds a missed object from its receipt; past the receipts' 72 hours it reads nothing and reports the window incomplete.
   Take the missed objects from GitHub's deliveries, from the oldest copy Dispatch had not applied when the outage began to the end of the outage, not from a list the test supplies, and in the normal run check that each one's copy expired while its receipt survived.
   Those deliveries, the backlog at the outage's start included, are the run's ledger, kept apart from the hub and Dispatch.
   Count Dispatch's GitHub requests by object twice: for the caller `ci_repair` alone, so no other caller's reads enter it, and from the requests themselves, as they leave Dispatch or as a fake GitHub receives them, whatever caller each names; in that second count, any CI request other than one read of an owed object, such as a listing, a rollup or a check-suite query, fails read once.
   It passes when each of these named checks holds:

   - gap: the CI intake records the gap over the copies that expired before Dispatch applied them, and over no copy that Dispatch applied;

   - state: each missed object's state in the record came from a repair answer committed after the outage and matches GitHub's;

   - missing object: for each delivery in the ledger, Dispatch committed its copy's effect (an `applied_deliveries` row with no `ci_event_held` row) or committed a repair answer that settles each of that delivery's receipts; a GitHub read whose answer did not commit settles nothing;

   - whole: no head reads whole while the ledger holds a delivery for it that is neither applied nor settled by a repair answer;

   - window: no window inside the receipts' 72 hours is reported incomplete;

   - read once: in both counts, each object with a delivery whose copy expired unapplied is read exactly once, even where Dispatch applied an older delivery of it, and an object with no such delivery is read not at all; the one exception is the crash of the third run below: an object whose repair read went out before Dispatch was killed and before the broker stored its answer is read exactly twice;

   - restart: both counts hold after a restart of Dispatch and its next repair pass.

   Where the gap's receipt coverage cannot be proved, each commit status stored before it keeps reading `status_before_lane_gap` until a full `ci-backfill` reads it or a later message of its context arrives, never through `--statuses-only`, since the hold can be the only sign of a lost check run, and an unanswered receipt keeps its window incomplete.
   For a gap with proved receipt coverage, check that the release under proof lifts the hold by its own receipt rules.
   The backfill's reads count under `ci_backfill`, not `ci_repair`; take both counts before it runs.

No backfill reads a merge group's head: one that `status_before_lane_gap` holds stays held until each of those statuses is delivered again, or until 30 days after its `merge_group` run was first stored.

Proof 2's run includes four controls, each a run that first checks its fault was set up, then must fail its named check, whatever other checks fail with it, and not on a setup error:
a second read of a missed object must fail read once;
the repair turned off must fail missing object;
one receipt held back from `ENVOY_CI_RECEIPTS`, its delivery in the ledger and its copy expired, must fail missing object or window;
and one delivery the listener drops whole, the last update of a head whose earlier deliveries Dispatch applied, its delivery in the ledger, whose setup check is that neither its copy nor its receipt was stored and that Dispatch serves that head whole: it must fail missing object and whole.
The run also reproduces four faults; each such run first checks that its fault was set up, and on a build that does not handle the fault, it must fail that fault's check:
the stream information from the hub's leader shows a copy gone while the copy consumer's replica still delivers it and Dispatch applies it, which must fail gap;
the copy consumer's replica loses a copy that the leader's stream information still shows, which must fail gap;
for an object absent from Dispatch's record before the scenario and named by exactly one delivery in the ledger, Dispatch fetches that delivery's copy, its apply fails and rolls back, Dispatch applies a later copy of a different object, the first copy expires before Dispatch can fetch it again, and the consumer rebinds, which must fail missing object;
and one delivery is redelivered across a replacement of `ENVOY_CI_COPIES`, so it has a receipt row in each incarnation of the copy stream, and both copies expire unapplied: one repair read that settles one row and leaves the other owed must fail missing object.
Repeat the four scenarios on the release build under proof, where every check must pass; there the gap of the second records exactly the lost copy, and the repair reads its object once, and in the fourth one read settles both receipt rows.

More runs of the release build under proof check what Dispatch does when it cannot repair, or repairs across a crash.
In the first, the receipts of known missed objects age out before Dispatch reads again: their window must read incomplete, and neither count may show a read of those objects.
In the second, the outage is longer than the drain test's: 48 hours, starting with the reader 1 hour behind, so 37 hours of copies have expired and the oldest receipt has about 23 hours left when Dispatch resumes.
Its setup check is that at least one receipt present when Dispatch resumes expires during the drain before Dispatch repairs its object; that receipt must make its window read incomplete and name that object, and no head that object belongs to may read whole.
In the third, Dispatch is killed after a repair's GitHub read went out and before its answer reached the broker, and the run checks that the request was sent and no answer was stored.
The release under proof must claim the object before the read goes out, and must release a claim that has held the object for 30 minutes with no stored answer, so a crash never leaves an object unread for good.
Until 30 minutes after the claim, Dispatch, restarted, does not read that object again, its receipt stays unanswered, and its window reads incomplete.
The first repair pass after that reads the object once more, Dispatch applies the answer and settles the receipt, and the window reads whole.
The object gets exactly two GitHub reads in both counts: a third read, or a second read sooner than 30 minutes after the claim, fails.
A release whose claim never lapses leaves the object unread and its window incomplete, and fails this run.
In the fourth, Dispatch is killed right after the broker stored a repair's answer, before Dispatch does anything more for that repair, and the run holds that stored answer unapplied through the first repair pass that starts more than 30 minutes after the claim, then lets it apply.
After the restart, Dispatch applies the stored answer and settles the receipt, and the object gets one GitHub read in all: a second read fails, as does a run that applies the answer before that pass.

Proof 2 also passes only when a drain test shows that the repair applies the missed objects of the outage this gate covers before their receipts expire.
That outage lasts 24 hours, from Dispatch's last read of the copies to the start of its first repair pass after it, Dispatch's restart included, and starts with the oldest copy Dispatch has not read stored 1 hour before it.
It loses 13 hours of copies, and a receipt's 72 hours count from when it was stored, so the earliest missed object has about 47 hours left when Dispatch resumes.
A longer outage, or a reader further behind, is outside the drain test's pass bar; the second run above checks what Dispatch does then.
The drain test runs the repair code itself, not a model of its budget, on a pinned workload that matches the repair's budget model: about 110,000 distinct missed objects across the 13 hours of lost copies, 96,275 for one GitHub App installation and 13,725 for the other, as the CI objects Dispatch recorded in the busiest 13 hours of 18 December split.
Each installation's objects are stored evenly over those 13 hours, with their repeated receipts and each receipt's own storage time, so each object has its own deadline.
It runs with the deployed repair limits, the pass interval and pass deadline production uses, the cost of scanning the receipts, and the other callers spending each installation's GitHub budget at the busiest hour's rate.
It passes when each object's repair is applied before its own receipt expires.
The run records, at each repair request, the installation's `used` in that request's window, as the newest GitHub answer's `X-RateLimit-Used` header names it, and the repair's own requests that no answer has counted yet.
It fails if a repair request leaves while those two add up to 60% or more of the window's limit (9,000 of the REST core limit of 15,000), or if any window's total at its reset, every caller's requests in it, reaches 70% of its limit (10,500 of 15,000).
Both bars are this proof's own: they hold whatever send guard the release's code sets.
Apply both bars to the GraphQL window too, in points against its own limit, never mixed with REST requests.
The repair reads a commit status's named context in one GraphQL request, so the workload includes commit statuses.
Take each GraphQL repair query's cost from that query's own answer, so the release's commit-status query must ask for `rateLimit { cost }`: a release whose query does not ask for it leaves the cost unknown, and the drain is unknown.
Do not take that cost from `envoy_dispatch_github_graphql_points_total`, which counts changes in the installation's observed total and can charge one caller's points to another.
A control run whose repair sends a GraphQL query while the GraphQL window's `used` plus the repair's outstanding points is 60% or more of its limit must fail the 60% bar.
The same test with a limit of 100 reads a pass for all installations together must fail, and name an object still owed at its receipt's deadline.
Record that test's outage, lag, object count for each installation, limits, pass interval, drain time (from the start of the first repair pass to the last repair applied), the least time any receipt had left when its repair was applied, the most `used` plus the repair's uncounted requests at any repair request, and each window's total at its reset, for the REST core window in requests and for the GraphQL window in points.

An off-production end-to-end test of proof 2's outage, which runs a hub, the listener and `envoy-dispatch` against a fake GitHub with both streams' ages shortened, tests the repair before proof 2 runs.
After that test passes, ask the deployment's owner whether it meets proof 2.

## Writers of the copy lane

Three writers change the copy lane's evidence: the [CI intake](/legion/dispatch/server/ci-intake/)'s gap checks, `envoy-dispatch ci-purge`, and the [CI repair](/legion/dispatch/server/ci-repair/) of each delivery reconcile pass.
Each takes the lane's lock and records its writer generation in `ci_lane_writers` before it reads a copy or writes the lane.
The table holds one row for the copy lane, `lane` `dispatch-ci-copies`, with the `generation`, the `writer` (`intake`, `purge` or `repair`), the time it took the lane (`taken_at`), and for the intake the hold it runs under (`hold_name` `delivery-intake-dispatch-ci-copies`, `holder`).
This release is generation 2, the first that writes durable proofs of loss (the copy durable's delivery proofs, [CI repair](/legion/dispatch/server/ci-repair/), "What proves a loss"), and each later release that changes what a writer of the lane means writes a higher one.
A writer refuses to write while the row names a later generation whose intake hold is still live:
the intake gives up its bind and tries again, the repair pass ends with an error, and `ci-purge` exits 1 before it inspects, naming the later release.
Otherwise a writer records its own generation, a lower one included, so a writer of a later release that finds a lower generation knows that an earlier release wrote the lane since its own last write.
A writer that finds a lower generation than its own treats the copy position's stored publish time as unknown until its next apply.
It also puts a fence start in place of the position's saved delivery: the position's fetched copy (its applied copy, where that is later), at consumer sequence -1 and with no publish time.
No delivery follows a fence start, so the first delivery after it proves nothing.
Where that delivery jumps past the fence start, the copies between, which the earlier release may have lost, are held as an unattributed jump and then recorded unproved ([CI repair](/legion/dispatch/server/ci-repair/), "What proves a loss").
Their publish bound is unknown: the row's `gap_from` is the stream epoch's creation time, and its loss range starts unknown (`publish_bound_unknown`).
Like any unattributed jump, it adds to `envoy_dispatch_ci_intake_gap_unproved_total` and logs the jump's ERROR line ([CI intake](/legion/dispatch/server/ci-intake/)).
The deliveries after that first one can identify a loss candidate for the broker to confirm.
An image from before migration `20261230053321` records no generation, and a write of its own to the copy position's publish time leaves that time unknown until the next apply.

Hand the lane from one release to the next with no writer of the earlier release running, in both directions:
stop the earlier image's CI intake, its delivery reconcile, and every `ci-purge` run from it, before the first process of the new image takes the CI duty.
This needs writer quiescence, not a Dispatch outage: processes that do not run the CI intake or the delivery reconcile can stay up.
Before you start the new writers, check that no process of the earlier image holds the intake's hold (`duty_holds` row `delivery-intake-dispatch-ci-copies`) or runs the delivery reconcile, and that no `ci-purge` of it runs.
At each forward handoff the gap rows already counted are the baseline of the copies counter: this release counts only the copies no counted row named before.
The first writer of this release puts the fence start in place when it finds an earlier generation or no generation.
The intake checks for confirmed losses starting at the second delivery after the handoff.

### Rolling back a writer

An image from before migration `20261230053321` writes no generation, merges and extends gap rows in place, and counts rows under the removed metric `envoy_dispatch_ci_intake_gap_messages_total`.
It is a supported writing rollback target only until a writer of generation 2 or later has used the database.
Those writers record durable proofs of loss (`ci_event_gaps.durable_proved`), and the earlier image can extend a proved row with copies no proof names.
Afterward, roll the writers back only to an image of generation 1 or later, which reads those rows.
No down migration clears `durable_proved` or drops the columns of migration `20261230053829`.
While an image from before migration `20261230053321` writes, a merged row keeps the earlier `gap_from` and the later `gap_to`, a promoted age finding reads as the copy at its anchor, and a position it binds or moves reads its publish time as unknown.
Such an image can also merge an unmeasured finding into an open `consumer_recreated` row of a later release.
The later release can then release the row when receipt coverage contains its widened span.

An image of generation 1 ignores the saved delivery and the held spans of jumps, and records a lost prefix from the stream's first sequence and an age finding on the copy lane again.
Its repair waits for the applied watermark before reading a proved range's receipts.
Both versions wait for the stream's first sequence to pass the range ([CI repair](/legion/dispatch/server/ci-repair/), "How it reads").
It and this release read the hold from the same rows with the same functions.
Migration `20261230053829` changes no gap-table column or lane function.
After a writing rollback, run a full `ci-backfill` (not `--statuses-only`) of the open heads once this release writes the lane again.
Hand the lane back with the same writer quiescence before the roll forward; the first writer of this release to take the lane again puts the fence start in place.

## An outage nobody planned

No existing alert detects copies that are off.
A listener replica whose copies are off logs, at its start, `ENVOY_GITHUB_CI_COPIES unset: no copy of a CI delivery is published on GitHub's lane` (`packages/envoy/cmd/listener/main.go`).
From the first delivery such a replica takes until a suspension applies, the record can read a head whole while it lacks some of the head's CI, since it cannot know that the lane missed deliveries.
When you find such a replica, run `ci-lane suspend --generation <N> --id <id>` at once, set `ENVOY_CI_VERIFY=on` again on every serving listener if the lane was serving, and then follow [Recovery](#recovery).
