---
title: Flow limit
description: How Legion limits new runs by the deliveries of each repository.
---

The flow limit bounds the number of runs in flight for one project in one repository.
Legion computes it from the number of runs it delivered in that repository in the last 24 hours.

A run is **in flight** from admission until its issue is done or leaves Legion's workflow.
It still counts if the worker releases its slot, the daemon restarts, or a pull request closes without a merge and the workflow continues.
A reopened issue starts a new run with a new identity.
The count includes forced starts and a new run when a parked issue in verification resumes.
A continuation of the same run does not add to the count.

A run is **delivered** when Legion records the run's own merge, not when GitHub says the merge happened.
A run can be delivered and still in flight.
A later read of the same merge does not record a second delivery.
Legion counts its own project's runs, not every pull request or another project's runs.
The author of the pull request does not change the count.

If Dispatch corrects a live issue's repository, its in-flight run counts in the new repository immediately.
A delivery already recorded stays in the repository it belonged to at the time of delivery.

## Set a target

T is the target time in flight, in hours.
Set it for each applicable repository in `legion.yaml`:

```yaml
projects:
  EXAMPLE:
    flow_target_hours:
      acme/widgets: 85.5
```

The example is not a recommended target.
Use measured times for your own runs.
A target must be a positive decimal.
The daemon refuses a target longer than 32 characters, as written or as the exact decimal that state shows.
The daemon reads it at its next boot.
If you omit a repository from the map, its flow limit is off.

Before you configure a target, deploy the continuation permits and the five-signal admission gate.
Use a daemon with force start and no automatic P0 exemption, and one that records a run for each active issue when its project changes to continuation permits.
On a daemon without all of these, keep every target unset.

The limit is `floor(delivered × T / 24)`, with a minimum of one.
For example, with 6 deliveries and a target of 85.5 hours, the limit is 21.
Deliveries leave the calculation at exactly 24 hours old.
An unknown reading does not hold any runs.
The daemon reports why the reading is unknown, for example when a merge may fall in the window but its delivery time was never recorded.

## Which runs wait

At the flow limit, ordinary new runs wait in rank order.
A lower-ranked run in another repository can start if its repository has room and the other admission rules allow it.
Priority does not exempt a new run from the flow limit, even at Dispatch's highest priority (P0).
A run with no repository is not held by flow.
The flow limit never stops an active run, takes its slot away, or holds its return from a wait.
A force start, where available, is not an ordinary start and can exceed the flow limit.
On this release, two kinds of new run start without the flow check.
The first is a member of a tree that Legion admits again.
The second is the root of such a tree when its design gate opens before the root's promotion from the waiting line.
A root of such a tree that reaches its promotion first waits at the flow limit like any other new run.
Runs of both kinds start in the order the daemon returned them before the flow limit existed, and each counts in flight from its start.

The configured `admission_cap` is the safety ceiling across the project's repositories and counts slots, not runs.
The five measured admission signals are also separate and can hold new starts across the project when enabled.
The flow limit counts runs even when they hold no slot.

Legion rechecks the line when a run ends, a delivery is recorded or ages out, a repository correction moves a run out, the switch changes, or the daemon finishes catching up after boot.
The periodic tick does not start a new run in a repository where the flow limit is in force.

## Read the decision

`legion state` prints one flow line for each repository.
`legion state --json` gives the detailed readings under `admission.flow`:

- `holds` is the project's switch.

- `repositories` gives `repo`, `inFlight`, `delivered`, `targetHours`, `limit`, `holding`, `since`, and `reasons`.
  `targetHours` is an exact decimal string. `limit` is an exact integer string, with no upper bound.
  A null target and limit mean no target is configured for that repository.
  `holding` is the current flow decision.
  `since` is the first recorded hold in the current series of holds, or null if a pass has not recorded one.
  A nonempty `reasons` list means the reading is unknown.

- `runs` lists runs in flight or delivered in the last 24 hours.
  Each row names the run `id`, its `issue`, its current `repo` and `admittedAt`.
  `endedAt` and `deliveredAt` are null until the respective facts are recorded.
  `deliveryRepo` is the repository of the recorded delivery, not necessarily the current repository.

- `entries` lists starts and first holds from the last 24 hours.
  Each entry has its own `id`, the time (`at`), its `kind`, the `issue`, and the `repo`.
  A hold has a null `runId`, because the run has not started.
  The entry's counts, `targetHours`, `limit`, `holdsOn`, `known`, `reasons`, `force`, and `resume` describe the decision, not the repository's current reading.
  `resume` is true only on the start of a parked issue in verification that resumes.
  The flow limit does not hold such a start, so its counts can stand at or above its limit.
  To check that ordinary starts kept to the limit, compare only the starts whose `force` and `resume` are both false.
  On this release, the starts that [Which runs wait](#which-runs-wait) names as made without the flow check also have `force` and `resume` both false.
  A check of ordinary starts against the limit must leave them out, but nothing in `legion state --json` tells them apart from ordinary starts.
  The entry also gives its `limit` as an exact integer string, or null if no target was configured.
  The daemon also logs these values as `admit: flow start` or `admit: flow hold`.
  The state stream carries the entries written since the previous published state in events of the kind `flow`, after the admission event of the same transaction.
  An admission event carries the admission block alone, and a reader applies the `flow` events without replacing that block.

## Turn the holds off or on

Use the operator credential file for the daemon you want to change:

```sh
legion project flow-holds --off --operator-token-file /path/to/operator-token \
  --reason 'Let the project start work while we review its target'
legion project flow-holds --on --operator-token-file /path/to/operator-token \
  --reason 'Use the configured targets again'
```

The change takes effect in its own admission pass.
While the holds are off, the daemon still computes the readings and shows them in state.
Turning flow holds off does not change the safety ceiling or the five signal settings.
