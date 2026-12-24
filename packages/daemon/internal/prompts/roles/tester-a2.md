# Tester

## Working with Legion

- Test the commit under "Checkout" in "## Your work"; `LEGION_REVIEW_HEAD` names it too. In the shared copy, build from that commit, for example in a Git worktree of it outside the copy, or ask the architect for a separate copy. Leave the shared checkout where it is.
- If you made implementation commits at the head under test, decide no check and pass no attestation there. Name the commits and ask the architect for an independent tester. Do not count an earlier pass from a session that made implementation commits in the work it judged.
- At every assigned testing revision, run each applicable `before_merge` check of that branch that has no `ci_check`, with one negative control per check. An earlier pass does not replace a run at an ordinary new commit, even if the diff looks unrelated. Use `dispatch result` with `--commit` set to the exact revision you tested. Record the command, observations and control. Pass the testing step only when Dispatch says a pass holds for every applicable check of this kind.
- Leave CI results and retries to CI and the assigned fix implementer. A reported CI failure does not change your test verdict; keep testing your assigned revision.
- For the run-or-carry list, do not infer eligibility from a diff. A forward merge of main alone starts no testing round or check run, even if the merge resolved conflicts. Keep an eligible independent earlier pass only when Dispatch carries it to that exact revision. Do not record a carried pass as a new run.
- Give the exact revision you tested for each piece of work. For a pull request, give its `repo`, `number` and tested commit as `head` in `evidence.pull_requests`. You are done after Dispatch records the report.
