---
title: Carry a check result to a new commit
---

Carry a pass only when the earlier check result still applies to the new commit.
Dispatch does not compare the commits for you.

```sh
dispatch result --issue DSP-1 --check k1 \
  --commit 1111111111111111111111111111111111111111 \
  --carried-from 2222222222222222222222222222222222222222 \
  --reason "Only an unrelated guide changed."
```

Give a nonblank reason of one line, no longer than `contracts.ResultCarryReasonMax`.
Send no verdict, run command, surface, observation, negative control or run counts: Dispatch refuses them on a carry.
Use `--dry-run` to preview the result line without storing it.

If this Dispatch does not offer the carry, it records no result: use a server that offers it, or run the check and record a fresh result.

## Refusals

- Where Dispatch has no record of an earlier head of the pull request, run the check and record a new result.

- Where the earlier pass names no negative control, run the check and record a new pass that names one.

- Run the check again where it reads production or another live system.

- Where the check names a continuous integration (CI) job, let that job run on the new commit: Dispatch takes the check's result from it and no carry.
