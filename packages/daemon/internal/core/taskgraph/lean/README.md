# Task graph Lean copy

This Lake project holds a copy of `Decide` in `internal/core/taskgraph/decide.go` and proofs of what it promises.
`Decide` takes one issue with its task slots and gives the actions for one pass: launch or release a slot, select the default tasks, or request the close.
`entries/step-taskgraph.json` names the comparison with Go, the theorems and the planted faults.

- `Cores/TaskGraph/Decide.lean` is the copy, with each Go field in the Go order.

- `Cores/TaskGraph/Props.lean` states the properties, and `Cores/TaskGraph/Proofs.lean` proves that the copy holds them.

- `Cores/TaskGraph/Faults/` holds the planted faults.
  Each is a plausible wrong edit of `Decide`, with an issue that breaks one theorem.

- `Cores/TaskGraph/Link.lean` is the export that the Go tests in `../leancopy` call.

## What the theorems say

- `actionsNameSlots`: each action is a default selection, a close request, or the launch or release of one of the issue's slots with that slot's attempt.

- `oneActionEach`: one pass gives a slot at most one action, and selects or closes at most once.
  So one pass never launches a task twice.

- `launchOnlyWhenDue`: a slot whose work is over never launches.
  A slot that launches is ready, or is ready to launch and held by the issue's own team run.

- `neverAnotherTeams`: a slot that another team run holds is neither launched nor released.

- `launchNeedsTheIssue`: a stopped issue launches nothing.
  An open issue launches only while it is runnable and admitted.
  A closed issue, which the daemon never calls runnable, launches only a retro or a slot marked to continue after the close, and only while its own team run holds the slot.
  So it starts nothing on a slot that it keeps only for the agent of an open retro.

- `releaseOnlyWhenEnded`: a slot is released only when its work is over: it is cancelled or releasing, its issue is stopped, or its issue is closed.
  A closed issue keeps a retro, a slot marked to continue, and the slot whose agent works an open retro.

- `closeOnlyWhenSettled`: a close request needs a runnable issue with a selected plan.
  It also needs one finished task and no unfinished one, or the caller's word that the plan cancelled every task.

- `slotActsOrWaits`: unless the issue selects its default tasks, each slot is launched, is released, or waits for a reason in `SlotWaits`, which names the fields that hold it.

- `silenceHasReasons`: a pass gives no action exactly when the default selection, each slot and the close each wait for such a reason.
  So `Decide` passes over no work in silence.

The theorems about one slot assume that no two slots share a key, since the daemon finds an action's slot by its key.

## What they leave out

- How the daemon builds the issue from Dispatch's snapshot and its own tables, and what it does with each action.
  A wrong `Ready`, `Admitted` or `AllTasksCancelled` gives a wrong decision that these theorems allow.

- What happens over several passes.
  No theorem says that a reason to wait ends, or that two passes do not launch the same attempt.

- Which tasks are ready, which Dispatch decides, and `DefaultGraph`, the other function of the package.

## Run it

From the repository root:

```sh
bazel test //packages/daemon/internal/core/taskgraph/lean:step_taskgraph_test
```

The test builds each module, checks that each theorem rests only on Lean's three standard axioms, and compares `Decide` with the copy.
The comparison covers each slot over the values that `Decide` tells apart, pairs of slots, up to two selected tasks, 100,000 drawn issues with up to five of each, and the checked-in fuzz corpus.
It also plants two changes in the Go side and requires a difference for each.
A change of `Decide`, or of a field that it reads, fails the test until the copy and its proofs follow.

The Bazel rules, the runner and the Go link are those of the [agent-session copy](../../agentsession/lean/README.md).
After changing a Lean module's imports or the entry, regenerate `modules.bzl` from `packages/daemon`:

```sh
go run ./internal/core/agentsession/lean/leancores generate
```

To fuzz the comparison, run `bazel run //packages/daemon/internal/core/taskgraph/lean:step_taskgraph_fuzz_compare`, for the time in `LEANCOMPARE_FUZZTIME`.

With the pinned Lean toolchain, `lake build` here checks the proofs alone.
