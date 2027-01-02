---
title: Carry a check result to a new commit
---

Carry a pass when the earlier result still applies and the conflict worker confirms that only clean two-parent merges of the pull request's destination branch separate the source and current heads.
The worker merges each pair of parents again and checks that Git produces the same tree without a conflict.
Run the check and its negative control again after an ordinary commit, a conflict resolution or an edit made in a merge.
With `DISPATCH_FORWARD_MERGE_MANUAL_RESULTS=on`, the merge gate waits for a fresh result or recorded carry for each applicable `before_merge` check that CI does not run.
In a Legion issue, the merger decides when it made the merge; otherwise the tester decides, the reviewer when the issue has no tester, or the architect when the plan names neither.
Until then, the merge gate lists the check as failing, and the merge bot does not let the pull request through, also where the check names no branch.
While the check waits, the gate still records the carry of the producer's result to the merge commit, so the merger can launch and record its decision.
If a person merges the pull request before that decision, the carry counts for the producer's own work only.
The work of a joined delivery's inputs counts only when a read of the merge commit finds each input's passed commit in it, and a squash merge holds none of those commits.
So while a check of a joined pull request waits, merge it with a merge commit that keeps its head as a parent, not with a squash.
After a squash merge made while the check waited and no joined approval held, no later result or carry delivers the inputs' work, as the squash holds none of their commits, and the joined delivery stays held: tell the issue's architect, who owns its plan.
If the setting is switched back to `off`, a carry that the gate recorded while a check waited no longer lets the merger launch.
For a joined pull request, Dispatch reads the merge gate again at the next change of the issue or move of its base, also where the merge bot is off, so the merger can launch once the gate approves the join with the setting `off`.
While the setting is `off`, its default, the merge gate of a Legion issue still counts the pass at the commit before a merge of `main` for the merge commit when the delivery's evidence carries across that merge.
It stores no result at the merge commit.

```sh
dispatch result --issue DSP-1 --check k1 \
  --commit 1111111111111111111111111111111111111111 \
  --carried-from 2222222222222222222222222222222222222222 \
  --reason "The destination merge left the inputs to this check unchanged."
```

Use a nonblank reason of at most 300 characters on one line.
Do not send a verdict, run command, surface, observation, negative control or run counts.
Dispatch copies the run, surface and negative control from the earlier pass.

Use `--dry-run` to preview the result line without storing it.
A successful carry stores an ordinary pass under your session at the new commit.
`dispatch results --issue DSP-1` shows `carried from <earlier commit>: <reason>` as the result's observed text.

If this Dispatch does not offer the carry yet, no result is recorded.
Use a server that offers it, or run the check and record a fresh result.

## Refusals

- `CARRY_SOURCE_NOT_IN_PULL_REQUEST` means Dispatch did not observe both commits on the same open or merged pull request for the issue.

- `CARRY_RANGE_NOT_CONFIRMED` means Dispatch could not verify a range of clean destination merges for one current pull request head.
  This includes ambiguous pull requests, missing source ancestry, ordinary work, and merges with conflicts or extra edits.
  Run the check again at the current head and record a fresh result.

- `CARRY_SOURCE_HAS_NO_PASS`: The earlier commit must have a standing pass for the current check revision.
  A retracted pass, an older revision's pass, or a pass contradicted by a fail does not count.

- `NEGATIVE_CONTROL_REQUIRED`: The earlier pass must have a nonblank negative control.
  If it has none, run the check and record a fresh pass with a negative control.

- `CHECK_PROVED_BY_CI`: A check that names a continuous integration (CI) job needs a new result at the new commit.

- `CHECK_CANNOT_BE_CARRIED`: A check that reads production or another live system needs a new result.
  Results from tests that declare the check also do not carry to another commit.

- `CARRY_BY_IMPLEMENTER` means the session belongs to the agent whose accepted report delivered the work at the source head, directly or through an earlier destination merge.
  An implementer does not authorize reuse for its own merge: the tester decides, or the reviewer where there is no tester, or the merger for its merge of the base.

- `RESULT_INPUT`: Dispatch refuses a malformed carry, for example one with the same source and destination commit.

This command implements the agent-result carry in Dispatch's check-results specification, requirement R41.
