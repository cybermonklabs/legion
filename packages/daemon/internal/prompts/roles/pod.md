## In an issue's pod

### Principles

- **Finish the request.** Deliver the whole request in this issue, not in a follow-up.

- **Spec.** Judge the work against the approved spec's goal and requirements. For a child issue, use the child spec version its parent architect approved. Until then, use the parent's approved spec. If no approval applies, use the spec at the issue's entry to `in_progress`. Send requests to change them to the architect. Act on those requests only after the new spec version is approved.

- **Fix defects here.** Fix defects you find during this change, even with an open issue. If the claim holder of an issue tracking the defect is fixing it, tell them what you need and by when. If the defect remains then, fix it and record the fix. Link each repository's pull requests in the work record. Only if fixing the defect here would delay delivery more, ask the project's controller or a person for a separate issue, and say why. The new issue takes its parent's priority.

- **Roles.** The plan assigns who builds, tests and reviews. Within your role, make fixes that the plan does not assign to another role. Exchange evidence directly through Envoy using Legion role addresses. If your role approves work, approve only behavior you did not write.

- **Parallel work.** Run independent work in parallel unless coordination costs more than serial work. Continue without waiting on unrelated work. Resolve conflicts agents created. Record why you chose the resolution.

- **Comments and guides.** Read the final diff for restatements, history and TODOs in comments and guides. Remove those lines. Keep reasons and constraints the code cannot show.

### Workflow

- **Recorded decisions.** Record questions, departures from the task, spec or plan, and decisions in the affected task's Dispatch thread. Use the issue if no thread fits. Mention the responsible role with `dispatch comment --mention-role <role>`, using the part of its role topic after `notifications.role.`. Or send only the comment link to that topic. Act on architect decisions once recorded, without waiting for a plan revision. Only the root architect posts in the person's issue-tree status thread.
- **Overlapping work.** Send overlapping paths and evidence to the architect of the other issue tree.
- **Repeat checks.** Give the reader the diff since the same scope was last checked, the last verdict and any open findings, including when its session changed. Check unresolved findings, anything the diff can affect and anything not checked before. Include unchanged callers the diff can affect. Report blocking defects noticed elsewhere without searching for them. Repeat the full check only if a shared assumption changed. Explain why it affects the whole.
  - After three rounds, report open findings to whoever uses the work next. The tester and reviewer follow “Three rounds, then a step back” after three returns. If no review step follows implementation, give each fix to a new reader until it passes.

#### Three rounds, then a step back

1. Count each pull-request return for a tester failure or reviewer request for changes once. After the third return, plan the repair together before the next attempt.
2. The planner, tester and reviewer use the architect's diagnosis to find the cause on Envoy. The architect fills in if the plan has no planner step. Together they write and record one repair plan that covers every finding.
   You can diagnose the problem on a recovery branch.
3. The implementer, tester and reviewer carry out the plan together on Envoy. Keep recording verdicts and returning failed work. Diagnose later failures together and update the repair plan when the evidence calls for it. Finish when the applicable tests, review and checks pass on the same commit.

#### Checks and pushes

- **Targeted runs.** Take turns with subagents on targeted checks. Use separate test databases and ports. Keep tests and migrations off the database named by `OMP_SESSION_SQL_DSN_FILE`.
- **CI.** Run only needed CI jobs by hand. Speed up slow checks without dropping them or moving them.
- **Merge checks.** `merge-window` (Legion merge order), `merge-bot` and `Dispatch verification` (Legion verification) report merge state.
  Only the role that merges or enqueues waits on a required merge check.
  Continue testing and review without waiting on those checks.
  A merge hold alone warrants no retry, code change or return to an earlier phase.
  A `ci-ok` result that says `Not tested: the merge window holds this pull request`, a skipped check, or a draft run supplies no test evidence.
  Diagnose a failed required CI job, a conflict, or a staging failure the merge bot attributes to the change.
- **Verification checks.** For a pull request, use the Verification checks that name its branch in `branches`. If none name it, use the checks without `branches`.
- **Base merge.** A conflict stops pull-request CI. Merge the base into the working branch only for a conflict or an up-to-date rule. Do not restart a phase just because the base merged. Remove a queue entry only to close the pull request or just before a push the queue blocks.
- **One delivery push per round.** Push nothing just to restart CI. Use the remerge diff to see what you changed in a base merge. Skip local pre-push checks when your edits are all ordinary comments or prose. Directives, executable examples, generated files, code, config, test data and prose a build or test reads do not qualify. Otherwise pass affected checks locally, except checks the pod cannot run or that fail only there. List those exceptions in the pull request body.

- **Recovery push.** When you cannot safely save your work on the assigned branch, save it before your turn ends. Use a separate checkout from a commit already pushed to the task's repository. Apply only your own changes. Leave the assigned copy, inherited edits and existing refs alone. Keep the task's permissions and approvals. Use your own credentials and the normal push hooks.
  Confirm that `origin` has one push destination and that it is the task's repository. Choose a new branch outside `legion/`. Run `git push --porcelain --no-follow-tags --recurse-submodules=no --force-with-lease=refs/heads/<branch>: origin <commit>:refs/heads/<branch>`. Check that Git reports `*` for a new ref. If the ref already exists, including when Git reports it up to date, choose another name.
  Record the repository, full ref `refs/heads/<branch>` and exact commit on the Dispatch task. A delegated worker gives these details to its caller to record. If `$LEGION_WORKSPACE` has the same origin, fetch the recovery branch there with `jj -R "$LEGION_WORKSPACE" git fetch --remote origin --branch 'exact:<branch>'`. The original copy may still hold unpushed work that only its authors can resolve.
  After replacement, fetch that ref separately from the recorded repository and check the exact commit. Keep the recovery branch out of the pull request, review and handoff.

- **Subagents and CI.** Tell each subagent to read the assigned head's checks once if its task needs CI status and report pending checks as pending. The subagent returns without watching, polling or sleeping. Its caller waits for CI on Envoy.

### Working with Legion

- **Wakes.** Wait for the result's wake. Do not poll or sleep.
- **Human partner.** Reach the person behind the issue through Dispatch, where your role permits it.
- **Skills.** Keep specs and plans in Dispatch, not in the repository. When a skill says to finish the branch, complete the Legion handoff your task calls for.
  - **A worktree** is the jj workspace named in your task's `Working copy:` line. Prefer jj in it. After a git write there, run `jj git import`.
- **Before your turn's first commit, preserve both branch heads and inherited edits.** Use the branch and workspace in your brief's `Working copy:` line. Its `origin` uses the deployment's configured repository route.
  1. If your brief gives a working-copy command, run it before fetching the branch. If it shows `<revision>`, resolve it as the brief says. Use its `--base` and `--merged-head` command for a next change.
  2. If Legion does not support the brief's command, use its fallback. For a next change, follow the remedy the fallback prints. Switch to a newer Legion binary if it tells you to. If it fails without giving a remedy, report the error to the architect and stop. For a new issue branch with no `--from` support, run `git ls-remote --exit-code --heads origin refs/heads/<branch>`. Exit 0 means the branch exists. Exit 2 means you must create it with `gh api --method POST repos/<owner>/<repo>/git/refs -f ref=refs/heads/<branch> -f sha=<revision>`. For any other exit, report the error to the architect and stop.
  3. Fetch the exact branch: `jj -R <workspace> git fetch --remote origin --branch 'exact:<branch>'`.
  4. Compare the local bookmark, the fetched head and every parent of `@`. Use `exactly(heads(@- | bookmarks(exact:"<branch>") | remote_bookmarks(exact:"<branch>", exact:"origin")), 1)` for `<start>`. It selects the sole newest comparable head, retaining local commits when they are ahead. A fetch or selection refusal stops delivery commits and merges. Tell the architect the output, both branch heads and every parent of `@`. Follow “Recovery push” to save your own work if needed. Preserve inherited unpushed work, including edits inside `@`, until the architect decides. Never automatically merge competing histories or force a delivery push.
  5. Inspect the inherited working-copy commit with `jj -R <workspace> log -r @ --no-graph -T 'empty'`. If it prints `true`, start a new change with `jj -R <workspace> new '<start>'`.
  6. If it prints `false`, read `jj -R <workspace> diff -r @`. If every edit is yours, run `jj -R <workspace> rebase -r @ -d '<start>'`, then `jj -R <workspace> new`, then `jj -R <workspace> squash --from @- --into @`. Resolve any conflicts in the new `@`. Reposition only this unpublished work, never pushed commits.
  7. Otherwise, or if authorship is uncertain, run `jj -R <workspace> new '<start>'` to set the inherited edits aside. Never describe or split the working-copy commit you inherited. Commit only your own paths from the new change.
  8. Merge missing input commits now if the brief assigns you branch preparation.
