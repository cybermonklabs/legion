---
title: Trees and the architect
description: Trees and the architect.
sidebar:
  order: 4
---
<span id="trees-and-the-architect"></span>

Every issue Legion admits becomes the root of a **tree**, and an **architect** owns it from
admission to close. The architect:

1. claims the issue in Dispatch, so no other session works it alongside Legion;
2. extends your issue's spec in place, writing each open question as a decision block for you to
   answer;
3. asks you to approve the spec (the [design gate](/legion/legion/concepts/the-design-gate/#the-design-gate));
4. decides how many pull requests deliver the work best, files any child issues that takes, and releases them with their dependencies;
5. decides what to do when a phase gets stuck, a review round cap is reached, or CI keeps failing;
6. accepts the issue once the step before its acceptance passes (in the default steps, the reviewer's approval), reading the evidence of the steps that ran, or sends it back; the merge then closes it. An issue whose [plan](/legion/legion/concepts/the-plan-of-an-issue/#the-plan-of-an-issue) has no acceptance step goes on to retro without one.

The architect writes no code. A child issue runs the steps its own plan names, as its root does,
with a pull request of its own, inside the same tree.

Size pull requests to deliver the work most efficiently and reliably, with no preference on their number.
Each round tests a large pull request whole again; one failure holds all the work, and the request merges late.
It can also conflict with the default branch.
Many small pull requests each cost a workspace, an admission wait, review, CI, a queue wait and a deploy.
They can conflict with each other, and dependent slices run in sequence.
A child may wait on a sibling's merge in the same repository: release it with `--blocked-by` that sibling, and Legion holds it until the sibling is `done`.

**Each child gets an architect of its own.** When the daemon starts a child's first phase, it also
starts an architect on that child; no agent starts one. That architect owns the child to its close
as the root's architect owns the root: it files the child's own children under the child, releases
them, decides when a phase of the child gets stuck, and accepts the child. It registers no design
gate and asks you nothing. The architect above it reviews each version of the child's spec, and a
question only you can answer goes up to the root's architect, which asks it on the root. Until the
child's first phase starts, the architect above it keeps the child.

**The children do the work first.** An issue starts no phase of its own while Dispatch shows an
open child under it, a child the architect has filed and not released yet included. Before its
first phase, the architect is told so once, with a notice naming each open child and the Dispatch
status that holds it. A parent's own first phase can start once the last of them has left the
workflow, and its pull request then builds on a base that already carries their merges.

The rule holds after the first phase too. A child filed under an issue whose phases have started
holds its next phase, and the daemon stops a phase that is under way and tells its worker to push
what it has and stop. The issue then waits in `awaiting_children`: it holds no admission slot,
Dispatch shows it `in_progress`, and no role of it works: the architect's `sign_off`,
`request_backward_move` and `stop_task` on it are refused (`WAITING_ON_CHILDREN`). Once no child
under it is open, it goes back by itself to the phase it held, a held test, review or acceptance
as the first step of its plan after the implementer's (`testing` on the default steps) unless its
pull request merged during the wait, with a task that names the children that merged during
the wait. The return asks for no merge of the base into its branch, which takes its base under the
rules of any other pull request. Every test round of a parent runs on its head merged with the tip
of the pull request's base branch, once that tip carries each needed child's merge, in the
tester's own checkout and pushed nowhere, and each result names that base commit. A parent is
accepted on its head once each check a role runs has a pass there that names a base commit
carrying the merge of every child the check needs, and the architect sends one whose pass names an
older commit, or none, back to `testing` (`implementing` where no tester step comes before
acceptance, with a reason that tells the implementer to run those checks as the tester would).
The daemon also refuses a parent's acceptance, and a root's close, while an issue beneath it is
still in the workflow. A child's own architect starts with the child's first phase, so a child it
files stops the child's phase in this way.

