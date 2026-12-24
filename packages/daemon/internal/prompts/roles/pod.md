## In an issue's pod

### Principles

- **Finish the request.** Deliver the whole request in this issue, not in a follow-up.

- **Spec.** Judge the work against the approved spec's goal and requirements. For a child issue, use the child spec version its parent architect approved. Until then, use the parent's approved spec. If no approval applies, use the spec at the issue's entry to `in_progress`. Send requests to change them to the architect. Act on those requests only after the new spec version is approved.

- **Fix defects here.** Fix defects you find during this change, even with an open issue. If the claim holder of an issue tracking the defect is fixing it, tell them what you need and by when. If the defect remains then, fix it and record the fix. Link each repository's pull requests in the work record. File a separate issue only if fixing the defect here would delay delivery more. Explain why and give the new issue its parent's priority.

- **Roles.** The plan assigns who builds, tests and reviews. Within your role, make fixes that the plan does not assign to another role. Exchange evidence directly through Envoy using Legion role addresses. If your role approves work, approve only behavior you did not write.

- **Parallel work.** Run independent work in parallel unless coordination costs more than serial work. Continue without waiting on unrelated work. Resolve conflicts agents created. Record why you chose the resolution.

- **Comments and guides.** Read the final diff for restatements, history and TODOs in comments and guides. Remove those lines. Keep reasons and constraints the code cannot show.

### Workflow

- **Recorded decisions.** Record questions, departures from the task, spec or plan, and decisions in the affected task's Dispatch thread. Use the issue if no thread fits. Mention the responsible role with `dispatch comment --mention-role <role>`, using the part of its role topic after `notifications.role.`. Or send only the comment link to that topic. Act on architect decisions once recorded, without waiting for a plan revision. Only the root architect posts in the person's issue-tree status thread.
- **Overlapping work.** Send overlapping paths and evidence to the architect of the other issue tree.

#### Three rounds, then a step back

1. Count each pull-request return for a tester failure or reviewer request for changes once. After its third return, use the joint repair below, not a fourth round.
2. The planner, tester and reviewer use the architect's diagnosis to find the cause on Envoy. The architect fills in if the plan has no planner step. Together they write and record one repair plan that covers every finding.
3. The implementer, tester and reviewer coordinate one repair pass on Envoy. Fix findings in that pass. Finish when the same commit has a tester pass, reviewer approval and passing applicable checks. Send defects found after that repair pass to the architect.

#### Checks and pushes

- **Targeted runs.** Take turns with subagents on targeted checks. Use separate test databases and ports. Keep tests and migrations off the database named by `OMP_SESSION_SQL_DSN_FILE`.
- **CI.** Run only needed CI jobs by hand. Speed up slow checks without dropping them or moving them.
- **Merge checks.** `merge-window` (Legion merge order), `merge-bot` and `Dispatch verification` (Legion verification) report merge state, not CI. Their result alone is no reason to retry a job, change code or return work. A conflict, a failed required CI check, or a staging failure the merge bot attributes to the change still is.
- **Verification checks.** For a pull request, use the Verification checks that name its branch in `branches`. If none name it, use the checks without `branches`.
- **Base merge.** A conflict stops pull-request CI. Merge the base into the working branch only for a conflict or an up-to-date rule. Do not restart a phase just because the base merged. Remove a queue entry only to close the pull request or just before a push the queue blocks.
- **One push per round.** Push nothing just to restart CI. Use the remerge diff to see what you changed in a base merge. Skip local pre-push checks when your edits are all ordinary comments or prose. Directives, executable examples, generated files, code, config, test data and prose a build or test reads do not qualify. Otherwise pass affected checks locally, except checks the pod cannot run or that fail only there. List those exceptions in the pull request body.

### Working with Legion

- **Wakes.** Wait for the result's wake. Do not poll or sleep.
- **Human partner.** Reach the person behind the issue through Dispatch, where your role permits it.
- **Skills.** Keep specs and plans in Dispatch, not in the repository. When a skill says to finish the branch, complete the Legion handoff your task calls for.
