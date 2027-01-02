---
title: Carry a check result to a new commit
---

Carry a pass only when the earlier check result still applies to the new commit.
Dispatch does not compare the commits or carry a pass automatically.
When the server runs with `DISPATCH_FORWARD_MERGE_MANUAL_RESULTS=on`, this holds after a merge of `main` too: an applicable `before_merge` check that CI does not run has no result at the merge commit until someone runs it again or records a carry.
In a Legion issue, the merger decides when it made the merge.
Otherwise, the tester assigned to the submitted work decides, or its assigned reviewer if no tester covers that work.
If neither role covers work in a retained plan, use its original independent checker or the independent architect if its instructions name no checker.
In a Legion issue, the deciding role can carry a manual pass only after the conflict worker confirms that the range from that pass to the head holds only merges of the base.
A pending, unreadable or refused answer requires a fresh result.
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
  --reason "Only an unrelated guide changed."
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

- `CARRY_SOURCE_NOT_IN_PULL_REQUEST`: Both commits must be current or former heads of the same open or merged pull request for the issue.
  If Dispatch has no record of an earlier head of a merged pull request, run the check and record a new result.

- `CARRY_SOURCE_HAS_NO_PASS`: The earlier commit must have a standing pass for the current check revision.
  A retracted pass, an older revision's pass, or a pass contradicted by a fail does not count.

- `NEGATIVE_CONTROL_REQUIRED`: The earlier pass must have a nonblank negative control.
  If it has none, run the check and record a fresh pass with a negative control.

- `CHECK_PROVED_BY_CI`: A check that names a continuous integration (CI) job needs a new result at the new commit.

- `CHECK_CANNOT_BE_CARRIED`: A check that reads production or another live system needs a new result.
  Results from tests that declare the check also do not carry to another commit.

- `CARRY_BY_IMPLEMENTER`: The session that filed the accepted report delivering the earlier commit to its pull request does not carry that commit's pass.
  An implementer does not authorize reuse for its own merge: the tester decides, or the reviewer where there is no tester, or the merger for its merge of the base.

- `RESULT_INPUT`: Dispatch refuses a malformed carry, for example one with the same source and destination commit.

This command implements the agent-result carry in Dispatch's check-results specification, requirement R41.
