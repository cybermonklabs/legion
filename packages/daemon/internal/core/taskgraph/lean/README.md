# Task graph Lean copy

This Lake project holds a copy of `Decide` in `internal/core/taskgraph/decide.go` and proofs of what it promises.
`Decide` takes one issue with its task slots and gives the actions for one pass: launch or release a slot, give the failed work of a slot back to its agent, select the default tasks, or request the close.
`entries/step-taskgraph.json` names the comparison with Go, the theorems and the planted faults.

- `Cores/TaskGraph/Decide.lean` is the copy, with each Go field in the Go order.

- `Cores/TaskGraph/Props.lean` states the properties, and `Cores/TaskGraph/Proofs.lean` proves that the copy holds them.

- `Cores/TaskGraph/Faults/` holds the planted faults.
  Each is a plausible wrong edit of `Decide`, with an issue that breaks one theorem.

- `Cores/TaskGraph/Link.lean` is the export that the Go tests in `../leancopy` call.

## What the theorems say

The work of a slot is over when the slot is cancelled or releasing, or its issue is stopped.
It is also over when the issue is closed, unless the slot is a retro, is marked to continue after the close, or is the one whose agent works an open retro.

The default selection is due when the issue is runnable and admitted, has no selected plan, and nothing blocks the default.

The failed work of a slot is due back when the slot has a key, the issue's own team run holds the slot, its work is not over, and the issue is runnable and admitted, or is closed and the slot is a retro or is marked to continue after the close.
The attempt of the slot must also have a current result that is not delivered, that no merger holds, and whose inputs have not changed.
The first round that names the attempt and is not superseded must have an id and give a reason: a finding against the attempt, or a failed CI check of it.
Without a failed CI check, findings are a reason only when each member of the round is settled.
With one, the findings that are there go back at once.
`Returns` and `Settled` in `Props.lean` say this in full.

- `actionsNameSlots`: each action is a default selection, a close request, or the launch, release or return of one of the issue's slots with that slot's attempt.

- `oneActionEach`: one pass gives a slot at most one action, and holds at most one default selection or close request.
  So one pass never launches a task twice.

- `launchOnlyWhenDue`: a slot whose work is over, or whose failed work is due back, never launches.
  A slot that launches is ready, or is ready to launch and held by the issue's own team run.

- `returnOnlyWhenDue`: failed work goes back only when it is due back.
  The return names the round, holds exactly the findings of that round against the attempt, and holds each failed CI check of it.

- `neverAnotherTeams`: a slot that launches is held by no team run or by the issue's own.
  A slot that is released is held by the issue's own.

- `launchNeedsTheIssue`: an issue selects its default tasks only when that selection is due.
  A stopped issue launches nothing.
  A slot launches only while its issue is runnable and admitted, or while the issue is closed, its own team run holds the slot, and the slot is a retro or is marked to continue after the close.

- `releaseOnlyWhenEnded`: a slot is released only when its work is over.

- `closeOnlyWhenSettled`: a close request needs a runnable issue with a selected plan.
  It also needs each selected task except a retro, and each merger still at work, to be finished or cancelled.
  At least one of them must be finished and not cancelled, or the caller must say that the plan cancelled every task.
  A pass that gives failed work back requests no close.

- `slotActsOrWaits`: unless the default selection is due, each slot is launched, is released, gets its failed work back, or waits for a reason in `SlotWaits`, which names the fields that hold it.

- `closeAskedOrWaits`: unless the default selection is due, the pass requests the close, whatever else it does, or the close waits for a reason in `CloseWaits`.

- `defaultSelectedAlone`: when the default selection is due, it is the one action of the pass.

- `silenceHasReasons`: a pass gives no action exactly when the default selection is not due, each slot waits for a reason in `SlotWaits`, and the close waits for one in `CloseWaits`.

The theorems `slotActsOrWaits`, `closeAskedOrWaits` and `defaultSelectedAlone` together say that `Decide` passes over no work in silence.
A slot or a close that a pass leaves out has a reason, or the default selection goes before it.

`oneActionEach`, `launchOnlyWhenDue`, `returnOnlyWhenDue`, `neverAnotherTeams`, `releaseOnlyWhenEnded` and the part of `launchNeedsTheIssue` about launches assume that no two slots share a key, since the daemon finds an action's slot by its key.

The daemon never calls a closed issue runnable, which no theorem says.
With that, a closed issue starts nothing on a slot that it keeps only for the agent of an open retro.

## What they leave out

- How the daemon builds the issue from Dispatch's snapshot and its own tables, and what it does with each action.
  A wrong `Ready`, `Admitted` or `AllTasksCancelled` gives a wrong decision that these theorems allow.

- What happens over several passes.
  No theorem says that a reason to wait ends, or that two passes do not launch the same attempt.

- Which tasks are ready, and which checks form a round, which Dispatch decides.

- The order of the findings in a return, and that each stands there once.
  The comparison with Go covers both.

- `NextStart`, which chooses how a launched task starts, and `DefaultGraph`.
  These functions of the package have no copy.

## Run it

From the repository root:

```sh
bazel test //packages/daemon/internal/core/taskgraph/lean:step_taskgraph_test
```

The test builds each module, checks that each theorem rests only on Lean's three standard axioms, and compares `Decide` with the copy.
The comparison covers each slot over the values that `Decide` tells apart, pairs of slots, up to two selected tasks, and one result that may go back over its own facts and those of a round that names it.
It also covers 200,000 drawn issues with up to five of each list and up to six attempts, and the checked-in fuzz corpus.
It plants three changes in the Go side and requires a difference for each.
A change of the fields of the issue, or of what `Decide` answers for one of these issues, fails the test until the copy and its proofs follow.
The test does not see a branch that only an issue with more than five slots, selected tasks or rounds, or more than six attempts, reaches.

The Bazel rules, the runner and the Go link are those of [every Lean copy](../../lean/README.md).
After changing a Lean module's imports or the entry, regenerate `modules.bzl` from `packages/daemon`:

```sh
go run ./internal/core/lean/leancores generate internal/core/taskgraph/lean
```

To fuzz the comparison, run `bazel run //packages/daemon/internal/core/taskgraph/lean:step_taskgraph_fuzz_compare`, for the time in `LEANCOMPARE_FUZZTIME`.

With the pinned Lean toolchain, `lake build` here checks the proofs alone.
