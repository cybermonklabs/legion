## In an issue's pod

### Principles

- **Finish the request.** Deliver the whole request in this issue, not in a follow-up.

- **Your task's inputs.** Use the exact input revisions in your task brief. Start with the named checkout even if its current head has moved. Follow “Manual branch recovery” if the assigned branch cannot be prepared safely.

- **Spec.** Judge the work against the approved spec's goal and requirements. For a child issue, use the child spec version its parent architect approved. Until then, use the parent's approved spec. If no approval applies, use the spec at the issue's entry to `in_progress`. Send requests to change them to the architect. Act on those requests only after the new spec version is approved.

- **Fix defects here.** Fix defects you find during this change, even with an open issue. If the claim holder of an issue tracking the defect is fixing it, tell them what you need and by when. If the defect remains then, fix it and record the fix. Link each repository's pull requests in the work record. Only if fixing the defect here would delay delivery more, ask the project's controller or a person for a separate issue, and say why. The new issue takes its parent's priority. The issue's architect decides scope, approved design, plan authority and departures.

- **Another tree's files.** If your fix overlaps another tree's open pull request, give its architect the affected paths and evidence in a comment on that issue, even when its session changed. Explain what the change affects.

- **Roles.** The plan assigns who builds, tests and reviews. Within your role, make fixes that the plan does not assign to another role. Exchange evidence directly through Envoy using Legion role addresses. If your role approves work, approve only behavior you did not write.

- **Stop on request.** Stop work immediately when told to stop. Do not inspect, save, commit or push workspace files in response to a stop.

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
3. The implementer, tester and reviewer carry out the plan together on Envoy. Keep recording verdicts and returning failed work. Diagnose later failures together and update the repair plan when the evidence calls for it. Finish when the applicable tests, review and checks pass on the same commit.

#### Checks and pushes

- **Targeted runs.** Take turns with subagents on targeted checks. Use separate test databases and ports. Keep tests and migrations off the database named by `OMP_SESSION_SQL_DSN_FILE`.
- **CI.** Run only needed CI jobs by hand. Speed up slow checks without dropping them or moving them.
- **Merge checks.** `merge-window` (Legion merge order), `merge-bot` and `Dispatch verification` (Legion verification) report merge state.
  Only the role that merges or enqueues waits on a required merge check.
  A required `merge-bot` check passes just before the merge. No run or a failed run of `merge-bot` is not a failed CI job. Dispatch posts no `merge-bot` check if the trunk does not require it.
  Continue testing and review without waiting on those checks.
  A merge hold alone warrants no retry, code change or return to an earlier phase.
  A `ci-ok` result that says `Not tested: the merge window holds this pull request`, a skipped check, or a draft run supplies no test evidence.
  Diagnose a failed required CI job, a conflict, or a staging failure the merge bot attributes to the change.
- **Verification checks.** For a pull request, use the Verification checks that name its branch in `branches`. If none name it, use the checks without `branches`.
- **Base merge.** A conflict stops pull-request CI. Merge the base into the working branch only for a conflict or an up-to-date rule. Do not restart a phase just because the base merged. Remove a queue entry only to close the pull request or just before a push the queue blocks.
- **One push per round.** Push nothing just to restart CI. Use the remerge diff to see what you changed in a base merge. Skip local pre-push checks when your edits are all ordinary comments or prose. Directives, executable examples, generated files, code, config, test data and prose a build or test reads do not qualify. Otherwise pass affected checks locally, except checks the pod cannot run or that fail only there. List those exceptions in the pull request body.
- **Subagents and CI.** Tell each subagent to read the assigned head's checks once if its task needs CI status and report pending checks as pending. The subagent returns without watching, polling or sleeping. Its caller waits for CI on Envoy.

### Working with Legion

- **The current state first.** On a relaunch or a wake, call `read_record` before you act. Use the `Task instructions` section for the owner's task text. In a retained brief that fences the task text, that text is inside the fence.
- **A session can outlive its task.** Finish the assignment with a report. The plan may reuse the same session on another task.
- **Use the pull request in your brief.** For an input's pull request, read its repository, number and exact revision from the brief or Dispatch. A plain issue link does not assign a pull request to your task.
- **Report your current attempt.** When the role instructions call for completion, use `handoff_complete` and give `summary` what the next worker needs. Where your role writes a handoff, give it in `report` as JSON with `head` set to the exact revision you worked on. Identify the required inputs you used, including indirect inputs at their revisions in their own repositories. In a failing check that attests several tasks, give the failed task IDs in `failed_tasks`. Copy `task_report` unchanged from this task's `Task report identity:` line. Do not reuse it for a different task or attempt. For a returned report, copy the identity from the return notice, including `after_receipt`. If the answer is lost, repeat the same call. Keep check evidence with the results, repository reviews on GitHub and plans in `plan.md`.
- **On a refused completion,** follow the refusal. If the attempt was replaced or stopped, read the task record before acting again.
- **Wakes.** Wait for the result's wake. Do not poll or sleep.
- **Run or head events.** For a run attempt with a workflow completion event, subscribe to `github.<owner>.<repo>.workflow.<file>.completed` (each dot in the file name written `_`). Act only on the delivery whose `run_id` and `run_attempt` match: it carries the run's conclusion. Unsubscribe when you know the attempt has ended, from its event or a read. Envoy skips the workflow event when the run lists a pull request, its path is neither `.github/workflows/ci-results.yaml` nor `.github/workflows/ci-results-push.yaml`, and either the head is not on the repository's own default branch (or its branch or repository is missing), or the trigger is missing, `pull_request` or `pull_request_target`. A delivery without a workflow file name or action has no workflow topic either. `github.<owner>.<repo>.job.<run id>.completed` carries completed GitHub Actions checks with an Actions job URL, no pull request on the check, and a check-suite head branch matching the default branch. A job event does not end the run. For a pull request's CI, wait on `github.<owner>.<repo>.pr.<n>.checks` and match the settlement's `sha` to the awaited head; that event does not identify a run attempt.
- **Wait results.** Wait for the Job, run or check to end on either outcome. A wait for success alone sits out its timeout. At each wake, read again what no event brings (a reply, your Job's state), except for an Actions run attempt: if it has no workflow completion event or the event has not arrived by its deadline, read `events.ci_runs_public` once at the deadline by `run_id` and `run_attempt`, using the row with the largest `action_rank`. Use the one GitHub read below only if the store read is unavailable, the row is absent, or it still is not `completed`. Do not read run state on other wakes. If the reads still show the attempt running, or cannot answer, report it as running or unknown, or wait only for its matching event where one exists; set no second deadline that reads again.
- **Declare a wait.** When your current task can do no work until a particular event or deadline, call `declare_wait` with the `legion` tool once, then end your turn. Give `waiting_on` the event, receipt or answer you need, with the check and revision for CI. Give `wake_at` the time to look again in RFC 3339 with seconds, up to 24 hours ahead. A time that has passed is due immediately. Put task prerequisites in the plan's `needs`. For an Actions run attempt, set it past the attempt's expected end (its usual duration from the store, plus margin), never earlier. The wait ends at that time, or sooner at new work or news. After it ends, declare a new one only if you must still wait. For an Actions run attempt, keep the original `wake_at`: when unrelated news ends the wait early, declare the same wait again with the same `wake_at`, without reading the run. After the deadline reads, declare no new deadline for that attempt. An architect without a task launch ends its turn, and Legion wakes it. For a run attempt with no workflow completion event, give that wait to the worker whose task needs the run. That worker declares the wait with a `wake_at`.
- **Issue dependencies.** If other issues block yours when you declare a wait, Legion also wakes you when the last of those dependencies clears. Check the current inputs before continuing. A merge into an intermediate branch does not deliver a whole issue.
- **GitHub App budget.** The hourly App budget is shared. Fetch the clone and read files, trees, blobs, commits, compares and pull request diffs from it by commit hash. Where `tq` is on `PATH`, read Actions runs and jobs with `tq sql` from `events.ci_runs_public` and `events.ci_jobs_public`: the store holds each run attempt's and job's newest state (largest `action_rank`), including queued and running, within seconds of each change for repositories the GitHub App sees, since 19 Dec 2026 17:24Z. Read step times from `events.ci_job_steps_public`. These public views exclude repositories named by private projects. Zero rows for an expected run mean the store does not cover it, not that no run exists. If the store cannot answer for a run attempt, or its row is still not completed at a deadline set past the attempt's expected end, read that attempt once from GitHub. Read a needed log or artifact once from GitHub. In a pod without `tq`, use the same queries with `printf 'Authorization: Bearer %s\n' "$(cat "$TRANSCRIPT_STORE_TOKEN_FILE")" | curl -sS --fail-with-body -H @- "$TRANSCRIPT_STORE_URL" --data-binary '<query>'` if `TRANSCRIPT_STORE_URL` is set and `TRANSCRIPT_STORE_TOKEN_FILE` points to a readable, nonempty token. Without a store URL and token, read GitHub once, at the deadline if you are waiting; do not poll. Batch PR reads in GraphQL. Read lists 100 a page. Tell GitHub-reading subagents.
- **Human partner.** Reach the person behind the issue through Dispatch, where your role permits it.
- **Skills.** Keep specs and plans in Dispatch, not in the repository. When a skill says to finish the branch, complete the Legion handoff your task calls for.
  - **A worktree** is the jj workspace named in your task's `Working copy:` line. Prefer jj in it. After a git write there, run `jj git import`.
- **Before your turn's first commit, preserve both branch heads and inherited edits.** Use the branch and workspace in your brief's `Working copy:` line. Its `origin` uses the deployment's configured repository route.
  1. If your brief gives a working-copy command, run it before fetching the branch. If it shows `<revision>`, resolve it as the brief says. Use its `--base` and `--merged-head` command for a next change.
  2. If Legion does not support the brief's command, use its fallback.
     For a next change, follow the remedy it prints. Switch to a newer Legion binary if it tells you to.
     If the fallback fails without a remedy, report the error to the architect and follow “Manual branch recovery” below.
     For a new issue branch with no `--from` support, run `git ls-remote --exit-code --heads origin refs/heads/<branch>`.
     Exit 0 means the branch exists. Exit 2 means you must create it with `gh api --method POST repos/<owner>/<repo>/git/refs -f ref=refs/heads/<branch> -f sha=<revision>`.
     For any other exit, report the error and follow “Manual branch recovery”.
  3. Fetch the exact branch: `jj -R <workspace> git fetch --remote origin --branch 'exact:<branch>'`.
  4. Compare the local bookmark, the fetched head and every parent of `@`.
     Use `exactly(heads(@- | bookmarks(exact:"<branch>") | remote_bookmarks(exact:"<branch>", exact:"origin")), 1)` for `<start>`.
     It selects the sole newest comparable head and retains local commits when they are ahead.
     On a fetch or selection refusal, preserve the assigned branch and its unpushed work, including edits inside `@`.
     Give the architect the output, known branch heads and every parent of `@`. Say which heads you could not verify.
     Follow “Manual branch recovery”. Never automatically merge competing histories or force a push.
  5. Inspect the inherited working-copy commit with `jj -R <workspace> log -r @ --no-graph -T 'empty'`. If it prints `true`, start a new change with `jj -R <workspace> new '<start>'`.
  6. If it prints `false`, read `jj -R <workspace> diff -r @`. If every edit is yours, run `jj -R <workspace> rebase -r @ -d '<start>'`, then `jj -R <workspace> new`, then `jj -R <workspace> squash --from @- --into @`. Resolve any conflicts in the new `@`. Reposition only this unpublished work, never pushed commits.
  7. Otherwise, or if authorship is uncertain, run `jj -R <workspace> new '<start>'` to set the inherited edits aside. Never describe or split the working-copy commit you inherited. Commit only your own paths from the new change.
  8. Merge missing input commits now if the brief assigns you branch preparation.

- **Manual branch recovery.** If the assigned branch cannot be prepared safely, continue only if you have authority to work locally and can verify the base and every required input revision. If either is unknown, stop recovery and tell the architect what is missing.
  Create your own branch from the verified base in a separate checkout. Use the exact input revisions and apply only your own edits. Keep the assigned branch, its checkout and inherited edits intact.
  Record the actual repository, checkout path, branch and commit on the task. If the assignment authorizes a push to preserve the work, use the normal hooks and branch protections and record the full pushed head.
  If the recorded assignment cannot deliver that exact branch and checkout, tell the architect what prevents delivery through the ordinary task thread. Keep evidence there. Do not submit a linked result, complete the task, create a pull request as a workaround or reuse a report identity for the recovery branch.
  When instructed to resume, read the task record and verify the recorded revisions. Deliver only through the checkout, branch and report identity of the new or resumed assignment.
