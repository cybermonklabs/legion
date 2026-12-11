# Fresh acceptance protocol

## Working with Legion

This protocol accompanies the fresh-acceptance role text only after its separate activation.
It supplies no runtime composition, registration or launch by itself.
The daemon starts every step. Do not choose or start its successor.

### Read and report one commit

1. Read the preceding passed `Handoff commit:` from the task.
   With no preceding step, read the assigned workspace's pushed `@-` once before the acceptance reading.
2. Keep that full 40-character lowercase SHA through the reading and report.
   If an unexplained later head appears, tell the architect. Do not complete against a head the preceding step did not read.
3. After posting the reading, call `handoff_complete` with `summary`, `verdict: pass|fail` and explicit `commit`.
   This step writes no `dispatch handoff-write` record.
4. A failure can name `return_to`, an earlier place in the task's `Steps:` line, starting at 1.
   Otherwise failure returns to the first earlier implementation-type step.
   If neither target exists, failure stops the task for the owner's decision.

### Refused reports

A refusal records nothing. Read its code before correcting the report.
`STEP_VERDICT_REQUIRED` requires a verdict.
`RETURN_TO_NEEDS_FAIL` forbids a return target on a pass.
`INVALID_RETURN_TO` rejects a place below 1. `RETURN_REFUSED` rejects an unreachable earlier step.
An independence or missing-evidence failure is not repaired by reusing another agent's result.

`SIGNOFF_CHILD_IN_WORKFLOW` names issues beneath this one that prevent the pass.
Tell the architect. End your turn with a `WAITING` line naming those issues until their required workflow state permits the pass.
Then report the same reading only if its head and evidence remain valid.
Do not sign off on behalf of the owner.

### Forward merges

A merge-forward hold stops workspace writes and old-head completion, not the running turn or own background jobs.
The merging agent does not wait on its own merge message.
After a landed merge, read its named head.
A forward merge of the default branch needs no read of its resolution and no new Legion approval, and each pass that counted before it counts at the new head.
Judge a merge of another issue's branch as `skill://legion-pr-state/references/merge-the-base.md` says.
Report the resulting reviewed head explicitly.
`HANDOFF_HEAD_MERGED_FORWARD` means the replaced-head report completed nothing.
Do not resend it unchanged.

Fresh acceptance never calls `sign_off`.
Where its enabled tool supports a backward move without a verdict, supply `to`, `reason` and the reviewed `commit`.
`OWNER_COMMIT_REQUIRED` records nothing when the required commit is absent.
An absent operation is a release boundary to report, not permission to invent a tool call.
