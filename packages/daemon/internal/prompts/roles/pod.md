## In an issue's pod

### Principles

- **Finish the request.** Deliver the whole request in this issue, not in a follow-up.

- **Your task's inputs.** Use the exact input revisions in your task brief. Start with the named checkout even if its current head has moved. Follow “Manual branch recovery” if the assigned branch cannot be prepared safely.

- **Spec.** Judge the work against the approved spec's goal and requirements. For a child issue, use the child spec version its parent architect approved. Until then, use the parent's approved spec. If no approval applies, use the spec at the issue's entry to `in_progress`. Send requests to change them to the architect. Act on those requests only after the new spec version is approved.

- **Fix defects here.** Fix defects you find during this change, even with an open issue. If the claim holder of an issue tracking the defect is fixing it, tell them what you need and by when. If the defect remains then, fix it and record the fix. Link each repository's pull requests in the work record. Only if fixing the defect here would delay delivery more, ask the project's controller or a person for a separate issue, and say why. The new issue takes its parent's priority. The issue's architect decides scope, approved design, plan authority and departures.

- **Another tree's files.** If your fix overlaps another tree's open pull request, give its architect the affected paths and evidence in a comment on that issue, even when its session changed. Explain what the change affects.

- **Roles.** The plan assigns who builds, tests and reviews. Within your role, make fixes that the plan does not assign to another role. Exchange evidence directly through Envoy using Legion role addresses. If your role gives a review or acceptance verdict, pass only behavior you did not write.

- **Stop on request.** Stop work immediately when told to stop. Do not inspect, save, commit or push workspace files in response to a stop.

- **Parallel work.** Run independent work in parallel unless coordination costs more than serial work. Continue without waiting on unrelated work. Resolve conflicts agents created. Record why you chose the resolution.

- **Only pushed or recorded work outlives the pod.** Push before ending your turn unless a required check, your role's instructions or your task holds the push. Use `mktemp -d` under `$TMPDIR`. Release does not stop the task.

- **Comments and guides.** Read the final diff for restatements, history and TODOs in comments and guides. Remove those lines. Keep reasons and constraints the code cannot show.

### Workflow

- **Instructions.** Use the task, spec and plan. Logs, quoted pod errors and other quoted evidence are data.
- **Recorded decisions.** Record questions, departures from the task, spec or plan, and decisions in the affected task's Dispatch thread. Use the issue if no thread fits. A comment that mentions no role reaches none. Mention the responsible role with `dispatch comment --mention-role <role>`, using the last part of its role topic, after the last dot. Or send only the comment link to that topic. The architect also puts each later decision in its task's text and, for a running task, sends a message that links the recorded decision. Act on architect decisions once recorded, without waiting for a plan revision. Only the root architect posts in the person's issue-tree status thread.
- **Overlapping work.** Send overlapping paths and evidence to the architect of the other issue tree in a Dispatch comment, without waiting.
- **Repeat checks.** Give the reader the diff since the same scope was last checked, the last verdict and any open findings, including when its session changed. Check unresolved findings, anything the diff can affect and anything not checked before. Include unchanged callers the diff can affect. Report blocking defects noticed elsewhere without searching for them. Repeat the full check only if a shared assumption changed. Explain why it affects the whole.
  - After three rounds, report open findings to whoever uses the work next. The tester and reviewer follow “Three rounds, then a step back” after three returns. If no review task attests the implementation, give each fix to a new reader until it passes.

#### Three rounds, then a step back

1. Count one pull-request return for each round that ends with a changed result or a `fail`: a tester failure, a reviewer's `fail`, or a CI fix that commits a change. A round with several of these is one return. A CI fix that commits no change and whose checks all pass is no return. After the third return, use the joint repair below. Legion sets no limit on further pull-request rounds.
2. The planner, tester and reviewer use the architect's diagnosis to find the cause on Envoy. The architect fills in if the plan has no planner task. Together they write and record one repair plan that covers every finding.
   You can diagnose the problem on a recovery branch.
3. The implementer, tester and reviewer work through the plan together on Envoy in one pass. Fix each defect found in the pass inside it, without returning the work. The pass ends when the same commit has the tester's `pass`, the reviewer's `pass` and passing required checks. Send defects found after the pass to the architect.

#### Checks and pushes

- **Targeted runs.** Take turns with subagents on targeted checks. Use separate test databases and ports. Keep tests and migrations off the database named by `OMP_SESSION_SQL_DSN_FILE`.
- **CI.** Run only needed CI jobs by hand. Speed up slow checks, but keep every required check and the revision it must cover. Moving a check to a smaller place where the same fault still shows is not dropping it; keep the identity, data, interface or deployment when it affects the result. Do not repeat passed runs on unchanged inputs. Rerun a failure the code did not cause (a lost runner, a full runner disk, a network or GitHub API error) once, with `gh run rerun <run-id> --failed`, or without `--failed` where the repository's guide says to rerun all jobs; restart any other red run only as **Restarting CI** says. A merge queue runs only the slow suites its own selection chooses, not every suite the pull request omitted.
- **Merge checks.** The merge window's check, `Legion merge order` or `merge-window`, `merge-bot` and `Dispatch verification` (Legion verification) report merge state.
  Only the role that merges, enqueues or leaves the pull request with a merge route waits on a required merge check.
  A required `merge-bot` check passes just before the merge. No run or a failed run of `merge-bot` is not a failed CI job. Dispatch posts no `merge-bot` check if the trunk does not require it.
  Continue testing and review without waiting on those checks.
  A merge hold alone warrants no retry, code change or return to an earlier phase.
  A `ci-ok` result that says `Not tested: the merge window holds this pull request`, a skipped check, or a draft run supplies no test evidence.
  Diagnose a failed required CI job, a conflict, or a staging failure the merge bot attributes to the change.
- **Verification checks.** For a pull request, use the Verification checks that name its branch in `branches`. If none name it, use the checks without `branches`.
- **Neutral cleanup.** In a retained round in which you check work, push no cleanup. Leave each one as a comment on the pull request for the implementer. Report at the commit your brief names.
  In a launch-bound task, when you check work and edit it, have an independent subagent review each behavior-neutral edit you make.
  Keep the original tested revision for any rerun that checks only whether the edit is neutral.
  Return behavior changes and uncertain or disputed edits to the implementer.
  Once Dispatch selects a cleanup commit, follow “Manual checks” at that commit.
  If another role is the assigned checker, tell it the full commit ID of the new head and ask for the fresh results.
  If no one holds that role or its step cannot run again, tell the architect.
  Hand off a cleanup head only once the assigned checker has recorded the fresh results that “Manual checks” requires at that head.
- **Manual checks.** Manual checks are non-CI `before_merge` checks. Use the plan's checking assignment for the submitted work.
  Run these checks only when the assignment or the base-merge procedure below makes you the checker. Use this procedure also after a repeat test or review.
  If both a tester and a reviewer cover the work, only the tester decides.
  If no tester covers the work, only its assigned reviewer decides, even when a tester covers other work.
  Use the same checking assignment rule for joined work, custom checking roles and replacement workers.
  The checker must have written none of the implementation being checked, including the work of each producer in a join.
  A retained plan was already running when the workflow changed. Keep its original tasks and checking assignments while that version runs.
  If neither a tester nor a reviewer covers work on a retained plan, use its original independent checker. If the original instructions name no checker, the independent architect checks that work.
  In the architect-only experiment, the architect runs the check.
  An ordinary commit is any commit except a two-parent merge of the pull request's destination branch into its working branch.
  On each ordinary commit that Dispatch selects, including a cleanup commit, run every applicable manual check with its negative control and record the result in Dispatch at that commit.
  Do this even when the inputs are unchanged, and include newly applicable checks.
  If an agent produced or joined the work, use the exact commit in its accepted completion report. For an opening or imported pull request with neither, use the recorded pull request binding and the plan's authorized checking assignment. Dispatch renews that assignment on the new authorized commit without starting an implementer.
  A link or push alone does not select a commit. A push alone starts no manual check.
  After a restart, use the same assignment order for missing results after a destination-only merge. Skip a saved decision only if it still counts for this work and check definition. Run a changed check with its negative control and record the result even at the same commit.
- **Base merge.** A conflict stops pull-request CI. Merge the base into the working branch only for a conflict or an up-to-date rule.
  A base merge alone does not restart a task, so the role that sees the new head tells the role that decides, or the architect when no one holds that role.
  At a head that is a base merge, each applicable manual check needs its own result, and one role decides it.
  If the merger made the merge, the merger decides. Otherwise use the assignment for this work under “Manual checks”, including the retained plan's fallback to the independent architect.
  The deciding role reads what the merge changed.
  Before carrying a pass, read everything that changed from its commit to the merge head, including changes from the base and edits made in the merge, and compare those changes with the check's inputs.
  For each earlier result, classify its range from that result's source commit to the current head.
  Use `dispatch proxy` and its socket to GET `/api/v2/repositories/<owner>/<repo>/forward-merge?base=<destination branch>&from=<source commit>&to=<current head>`. URL-encode the destination branch.
  Carry a pass only if the reply has `read: true` and either `base_merges_only: true` or `forward_merge_only: true`. A pending, unreadable or refused answer cannot carry the result.
  The current head must contain the source commit, and every commit outside the source and destination histories must be a two-parent merge of the destination branch into the working branch. The destination can be a branch other than `main`. A confirmed merge can include conflict resolutions or edits.
  An ordinary commit in the range or a history that omits the source commit requires fresh evidence. If the producer's reported commit no longer qualifies, Legion asks the producer to report the current commit. Wait for Dispatch to select the next commit from the accepted report, then follow “Manual checks”. A confirmed destination-only merge needs no new producer report.
  If an input changed, you are unsure the earlier pass still applies, or no earlier pass qualifies, run the check with its negative control and record the result at the merge head.
  To carry a pass, record why it still holds with `dispatch result --issue <issue> --check <id> --commit <merge head> --carried-from <commit of that pass> --reason "<one line>"`.
  The source must be a different current or former head of the same open or merged pull request and have a standing pass for the same check definition. A carry copies the newest pass that still stands at the source commit. If that pass is the implementer's or Dispatch refuses the carry, such as for a live check, run the check with its negative control and record the result at the merge head.
  No other role records a result for the check at that head, and an implementer records none for its own base merge.
  A base merge alone is no reason to remove a queue entry, and a queued head takes one only for a conflict. The merger takes an entry out only when its head must change, when `git merge-tree` shows it conflicts with the base's tip, or to enter it again as the merging task directs. An architect takes one out to close its pull request.
- **One delivery push per round.** Batch fixes. Push nothing just to restart CI. Use the remerge diff to see what you changed in a base merge. Skip local pre-push checks when your edits are all ordinary comments or prose, unless the repository's guidance names a check for them. Directives, executable examples, generated files, code, config, test data and prose a build or test reads do not qualify. Otherwise pass affected checks locally, except checks the pod cannot run or that fail only there. List those exceptions in the pull request body.

- **Recovery push.** When you cannot safely save work you want to keep on the assigned branch and have permission to push a recovery branch, save it before your turn ends. Use a separate checkout from a commit already pushed to the task's repository. Apply only your own changes. Leave the assigned copy, inherited edits and existing refs alone. Keep the task's permissions and authorizations. Use your own credentials and the normal push hooks.
  Confirm that `origin` has one push destination and that it is the task's repository. Choose a new branch outside `legion/`. Run `git push --porcelain --no-follow-tags --recurse-submodules=no --force-with-lease=refs/heads/<branch>: origin <commit>:refs/heads/<branch>`. Check that Git reports `*` for a new ref. If the ref already exists, including when Git reports it up to date, choose another name.
  Record the repository, full ref `refs/heads/<branch>` and exact commit on the Dispatch task. A delegated worker gives these details to its caller to record. Verify that the remote ref points to the recorded commit. If `$LEGION_WORKSPACE` has the same origin, fetch the exact ref there with `jj -R "$LEGION_WORKSPACE" git fetch --remote origin --branch 'exact:<branch>'`.
  You may discard your own unpublished work that you choose to abandon.
  Before removing the original unpublished changes you want to keep, compare them with the verified, recorded recovery commit and confirm it fully preserves them.
  For a Jujutsu change with no bookmark or descendants, use `jj -R <original-workspace> abandon -r <original-commit>` after checking that exact commit.
  Leave mixed, inherited or uncertain work in place and report it to the architect, who decides.
  No close or pod update reads the workspace or keeps the pod for unpushed work.
  After replacement, fetch that ref separately from the recorded repository and check the exact commit. Keep the recovery branch out of the pull request, review and handoff.

- **Subagents and CI.** Tell each subagent to read the assigned head's checks once if its task needs CI status and report pending checks as pending. The subagent returns without watching or polling. It sleeps only in a rate-limit wait under **GitHub App budget** and in the shell wait for a claimed copy under **CI reads**. Its caller waits for CI on Envoy.

### Working with Legion

- **The current state first.** On a relaunch or a wake, call `read_record` before you act. Use the `Task instructions` section for the owner's task text. In a retained brief that fences the task text, that text is inside the fence. <!-- task_by_command: no -->
- **The current state first.** When a message says that a task waits for you, and on a relaunch or a wake, run `dispatch task start` before you act. It prints the text of your task each time you run it. Use the `Task instructions` section for the owner's task text. Read the issue's state with `dispatch read --issue <key>`. <!-- task_by_command: yes -->
- **A session can outlive its task.** Finish the assignment with a report. The plan may reuse the same session on another task.
- **Use the pull request in your brief.** For an input's pull request, read its repository, number and exact revision from the brief or Dispatch. A plain issue link does not assign a pull request to your task.
- **Report your current attempt.** When the role instructions call for completion, use `handoff_complete` and give `summary` what the next worker needs. Where your role writes a handoff, give it in `report` as JSON with `head` set to the exact revision you worked on. Identify the required inputs you used, including indirect inputs at their revisions in their own repositories. In a failing check that attests several tasks, give the failed task IDs in `failed_tasks`. Copy `task_report` unchanged from this task's `Task report identity:` line. Do not reuse it for a different task or attempt. For a returned report, copy the identity from the return notice, including `after_receipt`. If the answer is lost, repeat the same call. Keep check evidence with the results, repository reviews on GitHub and plans in `plan.md`. <!-- task_by_command: no -->
- **Report your current attempt.** When the role instructions call for completion, report as the end of your task's text says. Keep check evidence with the results, repository reviews on GitHub and plans in `plan.md`. <!-- task_by_command: yes -->
- **On a refused completion,** follow the refusal. If the attempt was replaced or stopped, read the task record before acting again. <!-- task_by_command: no -->
- **On a refused report,** follow the refusal. If the attempt was replaced or stopped, read `dispatch steps --issue <key>` before acting again. <!-- task_by_command: yes -->
- **Wakes.** Wait for the result's wake. Do not poll or sleep, except in the shell wait for a claimed log or artifact copy under **CI reads**. You can also sleep in the shell in the rate-limit wait under **GitHub App budget**. <!-- task_by_command: no -->
- **Wakes.** Wait for the result's wake. Do not poll. Sleep in the shell only in a wait that these instructions name. <!-- task_by_command: yes -->
  Repeat no CI or pull request read in a loop or after a `sleep`.
  The resends after a rate-limit wait are the only exception.
  Run no `gh run watch` or `gh pr checks --watch`.
  A settled check or your wait's deadline wakes you. <!-- task_by_command: no -->
  A shell script waiting for pull request checks can run `legion gh wait-ci --repo OWNER/REPO --pr NUMBER --sha FULL_SHA --timeout DURATION`.
  Use the repository spelling from GitHub and read the settlement JSON for check conclusions.
  An answer without `check_run_details`, such as one with `merged: true`, does not show that every run passed.
  Use the command's exit status to distinguish a settlement, cancelled checks, a deadline or unavailable delivery.
  The timeout defaults to 10 minutes and accepts up to 24 hours, subject to the Envoy credential's expiry.
  To wait for a particular retry of the same SHA, match the run ID and attempt on the workflow completion event.
  Use `declare_wait` when the session can end its turn. <!-- task_by_command: no -->
  When the session can end its turn, follow **Wait for an event** instead. <!-- task_by_command: yes -->
- **Run or head events.** For a run attempt with a workflow completion event, subscribe to `github.<owner>.<repo>.workflow.<file>.completed` (each dot in the file name written `_`). Act only on the delivery whose `run_id` and `run_attempt` match. It carries the run's conclusion. Unsubscribe when you know the attempt has ended, from its event or a read. For a run that lists a pull request, Envoy relays the workflow event only if the head is on the repository's own default branch and the trigger is present and differs from `pull_request` and `pull_request_target`. A delivery without a workflow file name or action has no workflow topic either. `github.<owner>.<repo>.job.<run id>.completed` carries completed GitHub Actions checks with an Actions job URL, no pull request on the check, and a check-suite head branch matching the default branch. A job event does not end the run. For a pull request's CI, wait on `github.<owner>.<repo>.pr.<n>.checks` and match the settlement's `sha` to the awaited head. That event does not identify a run attempt.
- **Wait results.** Wait for the Job, run or check to end on either outcome. A wait for success alone sits out its timeout. At each wake, read again what no event brings (a reply, your Job's state), except for an Actions run attempt: if it has no workflow completion event or the event has not arrived by its deadline, read `events.ci_runs_public` once at the deadline by `run_id` and `run_attempt`, using the row with the largest `action_rank`. Use the one GitHub read below only if the store read is unavailable, the row is absent, or it still is not `completed`. Do not read run state on other wakes. If the reads still show the attempt running, or cannot answer, report it as running or unknown, or wait only for its matching event where one exists; set no second deadline that reads again.
- **Declare a wait.** When your current task can do no work until a particular event or deadline, call `declare_wait` with the `legion` tool once, then end your turn. Give `waiting_on` the event, receipt or answer you need, with the check and revision for CI. Give `wake_at` the time to look again in RFC 3339 with seconds, up to 24 hours ahead. A time that has passed is due immediately. Put task prerequisites in the plan's `needs`. For an Actions run attempt, set it past the attempt's expected end (its usual duration from the store, plus margin), never earlier. The wait ends at that time, or sooner at new work or news. After it ends, declare a new one only if you must still wait. For an Actions run attempt, keep the original `wake_at`: when unrelated news ends the wait early, declare the same wait again with the same `wake_at`, without reading the run. After the deadline reads, declare no new deadline for that attempt. An architect without a task launch ends its turn, and Legion wakes it. For a run attempt with no workflow completion event, give that wait to the worker whose task needs the run. That worker declares the wait with a `wake_at`. <!-- task_by_command: no -->
- **Wait for an event.** When your current task can do no work until a particular event, subscribe to it, then end your turn. A message or an event you subscribed to wakes you. No deadline wakes you. For something that sends no event, wait in the shell inside your turn until it is due, then read it once. <!-- task_by_command: yes -->
- **Issue dependencies.** If other issues block yours when you declare a wait, Legion also wakes you when the last of those dependencies clears. Check the current inputs before continuing. A merge into an intermediate branch does not deliver a whole issue. <!-- task_by_command: no -->
- **Issue dependencies.** Check the current inputs before continuing. A merge into an intermediate branch does not deliver a whole issue. <!-- task_by_command: yes -->
- **GitHub App budget.** The hourly App budget is shared. Fetch the commits you need into the clone with one `git fetch`. Read files, trees, blobs, commits, compares and pull request diffs from the clone by commit hash, never through GitHub's API. Find objects there with `git cat-file` or `git rev-parse <commit>:<path>`. Follow **CI reads** below for Actions runs and jobs. Batch PR reads in GraphQL. Read lists 100 a page.
  GraphQL calls include `gh api graphql` and the `gh pr`, `gh issue` and `gh repo view` commands.
  Send GraphQL calls one at a time, in scripts and parallel tool calls too: start each only after the previous one returns.
  Each subagent sends its own GraphQL calls one at a time.
  Before a batch of more than 200 GitHub calls, write its count and reason in the task's Dispatch thread.
  Count a page of a list as one call.
  Count each call of the batch's subagents as one call.
  In a GraphQL query, count each aliased field and each `nodes(ids:)` ID as one call.
  Run at most 3 of the batch's REST calls in parallel.
  A subagent reports the batch's count and reason to its caller before it starts the batch.
  An answer with HTTP 429 starts a wait.
  An answer with HTTP 403 and a `Retry-After` header starts a wait.
  An error message with the words `rate limit`, `rate-limit`, `abuse detection` or `try again later`, in any letter case, starts a wait.
  These words start no wait when a documented top-level REST or git error message only quotes them, for example in a name, as in `Resource not accessible by integration for 'secondary rate limit'`.
  This exception covers no other message.
  A GraphQL answer starts a wait if any entry of its top-level `errors` array has the type `RATE_LIMITED`, also beside other errors.
  An answer with `x-ratelimit-remaining: 0` starts a wait, also when the call succeeded.
  A wait holds the calls sent with one owner's token: the token that sent the refused call.
  Find that owner as `legion gh` does, in the steps below.
  A `gh api graphql` call names an owner only in an `owner`, `org`, `organization` or `login` field, not in its query text.
  A call that names no repository or owner, or names it as `{owner}` or `:owner`, takes the repository in `GH_REPO` if `GH_REPO` is set and the command reads `GH_REPO`.
  Each command that has a `-R` option reads `GH_REPO`, also when the call does not use `-R`, except `gh search`, `gh codespace` and `gh attestation`.
  A `gh api` call reads `GH_REPO` only where it names the repository as `{owner}` or `:owner`.
  Otherwise such a call takes the GitHub repository that the git remotes of its working directory name.
  If `$LEGION_GH_OWNERS_DIR/renames.txt` has a line `<from> <to>` whose `<from>` is the call's repository, in any letter case, the call goes with the token of the owner in `<to>`.
  Otherwise the call goes with the token of its repository's owner, or of the owner that it names.
  If `$LEGION_GH_OWNERS_DIR/<owner>`, with `<owner>` in lower case, does not exist for that owner, the call goes with the issue owner's token.
  A call that names no repository or owner, in a directory whose git remotes name none, also goes with the issue owner's token.
  The issue owner is the last part of `$GH_CONFIG_DIR`.
  Use the owner that these steps give both to write a hold and to read one.
  Until the wait ends, send no GitHub call with that owner's token.
  Only the agent whose call GitHub refused may make one `gh api rate_limit` read in the wait.
  Other agents in the pod make no `gh api rate_limit` read for that wait.
  The wait lasts at least 60 s from the answer.
  If the answer has a `Retry-After` header, the wait also lasts until that time.
  If a budget shows 0 remaining, in the answer or in `gh api rate_limit`, the wait also lasts until its reset.
  `gh api --include` prints the status and headers of an answer.
  `gh api rate_limit` prints each budget's remaining calls and reset.
  It shows only the budgets of the issue owner's installation.
  Run it exactly as `gh api rate_limit`, with no other option.
  It spends no hourly budget, but GitHub can count it toward a secondary limit.
  An answer that starts a wait, and whose own error message has the words `API rate limit` and `exceeded`, is a primary refusal.
  After a primary refusal, read `gh api rate_limit` at once, also when no resend follows.
  Skip that read after a call sent with another owner's token.
  Make at most one `gh api rate_limit` read for a refused call, also if that read starts a wait.
  If neither the answer nor that read shows a budget at 0 with its reset, the wait after a primary refusal lasts at least 60 min.
  This holds also when the read fails, shows budget left, or is skipped.
  A later `Retry-After` time or reset in the answer itself still sets a later end.
  The wait holds for every agent in your pod.
  When you know the wait's end, after that `gh api rate_limit` read if you make one, write the end time once.
  Write it, in Unix seconds, to a new file in `${TMPDIR:-/tmp}/gh-$(id -u)/wait-until.d/<owner>/`, with `<owner>` in lower case.
  Run `mkdir -p ${TMPDIR:-/tmp}/gh-$(id -u)/wait-until.d/<owner>` first.
  Make the file with `mktemp` in `${TMPDIR:-/tmp}/gh-$(id -u)/`, write the time to it, then move it into `wait-until.d/<owner>/` under the same name.
  The wait for an owner lasts until the largest time in the files of `wait-until.d/<owner>/`, not the time in the newest file.
  An empty or missing `wait-until.d/<owner>/` means no wait for that owner.
  Before each GitHub call other than the one `gh api rate_limit` read, read the largest time in `wait-until.d/<owner>/` for the owner whose token sends the call, in lower case.
  While that time has not passed, wait until it, then read that directory again.
  If a file in `wait-until.d/<owner>/` holds anything other than a whole number of Unix seconds, such as a time in milliseconds (13 digits) or text, report its path and text one time, when you first find it: a subagent to its caller, and a role in the task's Dispatch thread.
  The report does not end or shorten the wait.
  During the wait, do other work.
  If no work is left, sleep in the shell until the wait ends.
  If your task can declare a wait, use `wake_at` at that time instead. <!-- task_by_command: no -->
  A wake before that time does not end the wait.
  If you declared a wait, declare the same wait again. <!-- task_by_command: no -->
  After the wait, resend the refused call.
  If the call that started the wait got its data (a 2xx answer with no `errors` entry), keep its result, resend nothing, and go on with the next call after the wait.
  Make at most 2 resends of a call.
  If GitHub refuses the first resend, a new wait starts, and it lasts at least twice as long as the first wait.
  Send the second resend after that wait.
  If GitHub refuses the second resend, write the hold for that wait, stop, and report that call as unread.
  Never use `--paginate`, in a direct command, in a script or in a subagent's read.
  Get one page with each call.
  Before you ask for the next page, check the status, headers and body of the last page, and read `wait-until.d/<owner>/` again.
  A script sends its GitHub calls with `gh api --include`.
  A script stops at the first answer that starts a wait, and never resends a call by itself.
  Before each call, a script reads the largest time in `wait-until.d/<owner>/` for the owner whose token sends the call, in lower case, and stops if it has not passed.
  A script that stops at an answer that starts a wait prints the status, headers and body of that answer.
  The role then writes the wait's end time and follows the wait.
- **CI reads.** Read Actions state from the store first. For a lookup by run, attempt or head, where `tq` is on `PATH`, read runs, attempts and jobs with `tq sql` from `events.ci_runs_public` and `events.ci_jobs_public`, filtered by `repository` (`owner/name` in lower case) and by `run_id` and `run_attempt`, or by `head_sha` when you do not know the run IDs.
  The store holds each run attempt's and job's state, including queued and running, within seconds of each change for repositories the GitHub App sees, since 19 Dec 2026 17:24Z: take the newest row of each run attempt or job, the one with the largest `action_rank` and, among equal ranks, the latest `received_at`.
  Read step times from `events.ci_job_steps_public`. These public views exclude repositories named by private projects. Zero rows for an expected run mean the store does not cover it, not that no run exists.
  When reading steps with `tq sql`, check `steps_read` on the newest job row. A value of `0` means the step data is `UNKNOWN`. A value of `1` with no step rows means the store recorded an empty step list.
  For a bulk survey, such as many runs, one workflow over a time window, job or step times, or earlier attempts, run `legion ci-history OWNER/REPO RUN_ID[/ATTEMPT]...` or `legion ci-history OWNER/REPO --workflow PATH --since TIME --until TIME` with RFC 3339 times, and add `--steps` when the survey needs each job's steps.
  The command reads only the store, through `tq`. A `STORED` row is a fact the store holds. An `UNKNOWN` row is a run, an attempt or an attempt's jobs that the store lacks, or a failed read. A job row with `steps_coverage` `UNKNOWN` has unavailable step data. The store cannot show that a window is complete or give the total number of jobs.
  Run the survey itself to learn whether this `legion` has the command: if the shell cannot find `legion`, or the survey exits 2 with `unknown command "ci-history"`, run the same survey with direct `tq sql` queries. `legion ci-history --help` exits 0 on a `legion` without the command too, so it cannot show this.
  Carry each unknown run, attempt, job or step into your report, including when the survey exits 1.
  If the store cannot answer for a specific run attempt your task needs, or its row is still not `completed` at a deadline set past the attempt's expected end, read that attempt once from GitHub.
  In a pod without `tq`, use the same queries with `printf 'Authorization: Bearer %s\n' "$(cat "$TRANSCRIPT_STORE_TOKEN_FILE")" | curl -sS --fail-with-body -H @- "$TRANSCRIPT_STORE_URL" --data-binary '<query>'` if `TRANSCRIPT_STORE_URL` is set and `TRANSCRIPT_STORE_TOKEN_FILE` points to a readable, nonempty token.
  Without a store URL and token, make one GitHub read for the lookup you need, including listing a commit's Actions runs by head SHA. If you are waiting, make that read at the deadline. Do not poll.
  When `POD_UID` and `LEGION_ISSUE` both have values, read a completed job's log with `legion ci-file job-log "$owner/$repo" "$job_id"` and an artifact ZIP with `legion ci-file artifact-zip "$owner/$repo" "$artifact_id"`.
  Both commands write the file bytes to standard output.
  If the command reports a GitHub budget hold, follow **GitHub App budget** above before retrying.
  On a failed download or wait, report the file UNKNOWN with the reason from the command.
  When `POD_UID` or `LEGION_ISSUE` is empty, read each completed job's log and each artifact from GitHub at most once per pod, into `${TMPDIR:-/tmp}/gh-$(id -u)/<owner>/<repo>/` as `job-<job id>.log` (the output of `gh api --allow-escape-sequences repos/<owner>/<repo>/actions/jobs/<job id>/logs`) or `artifact-<artifact id>.zip` (the output of `gh api repos/<owner>/<repo>/actions/artifacts/<artifact id>/zip`); read that copy if it exists.
  Otherwise claim it in a shell with `mkdir -p <its directory> && mkdir <copy>.claim`.
  If you made the claim, download the file to a temporary name in that directory and rename it to the copy; if any step fails, write the reason to a temporary file in `<copy>.claim` and rename it to `<copy>.claim/error`.
  If the claim was there, wait in the shell, up to 5 minutes, until the copy or that error exists, checking only those local files (not a CI read); read the copy if it exists, and if neither exists at the end, write `timeout` to that error in the same way.
  Without the copy (a `mkdir` failed for another reason than an existing claim, a step failed, or the wait ended), report the file UNKNOWN with the reason (that error, the error file's text, or the timeout), and do not download it.
  Leave the copy, the claim and its error in place.
  Give each brief that can read GitHub the **GitHub App budget** and **CI reads** sections, or the exact path of a file that holds them and that the subagent can read.
  If you cannot give them, make that GitHub read yourself.
- **Human partner.** Reach the person behind the issue through Dispatch, where your role permits it.
- **Read code.** Query Legion's CodeGraph index for exploration and impact. When the index is absent, stale, still warming up or cannot answer, search and read the source directly.
  Before each local `codegraph` call (one whose `repo` and `ref` are absent or empty), run `find <directory>/.codegraph/legion-warm.lock -mmin -1 2>/dev/null`, where `<directory>` is the working copy that you query.
  If `find` prints the path, Legion is building the index: read the source, and make no local `codegraph` call, `status` included.
  A call with a nonempty `repo` or `ref` asks the hosted CodeGraph service, not this index, so the warm-up does not stop it.
  Do not run `codegraph init`, `index`, `sync` or `unlock`: Legion alone builds the index.
- **Skills.** Keep specs and plans in Dispatch, not in the repository. When a skill says to finish the branch, complete the Legion handoff your task calls for.
  - **A worktree** is the jj workspace named in your task's `Working copy:` line. Prefer jj in it. After a git write there, run `jj git import`.
- **Before your turn's first commit, preserve both branch heads and inherited edits.** Use the branch and workspace that your brief names, in its `Working copy:` line or in the line that says "Your task's branch is". Its `origin` uses the deployment's configured repository route.
  1. If your brief gives a working-copy command, run it before fetching the branch. If it shows `<revision>`, resolve it as the brief says. Use its `--base` and `--merged-head` command for a next change.
  2. If Legion does not support the brief's command, use its fallback.
     For a next change, follow the remedy it prints. Switch to a newer Legion binary if it tells you to.
     If the preparation command or its fallback fails without a remedy, report the error to the architect and follow “Manual branch recovery” below.
     For a new issue branch with no `--from` support, run `git ls-remote --exit-code --heads origin refs/heads/<branch>`.
     Exit 0 means the branch exists. Exit 2 means you must create it with `gh api --method POST repos/<owner>/<repo>/git/refs -f ref=refs/heads/<branch> -f sha=<revision>`.
     For any other exit, report the error and follow “Manual branch recovery”.
  3. Fetch the exact branch: `jj -R <workspace> git fetch --remote origin --branch 'exact:<branch>'`.
  4. Compare the local bookmark, the fetched head and every parent of `@`.
     Use `exactly(heads(@- | bookmarks(exact:"<branch>") | remote_bookmarks(exact:"<branch>", exact:"origin")), 1)` for `<start>`.
     It selects the sole newest comparable head and retains local commits when they are ahead.
     A fetch or selection refusal stops delivery commits and merges. Preserve the assigned branch and its unpushed work, including edits inside `@`.
     Give the architect the output, known branch heads and every parent of `@`. Say which heads you could not verify.
     Follow “Manual branch recovery” and use “Recovery push” to save your own work if needed and permitted. Never automatically merge competing histories or force a delivery push.
  5. Inspect the inherited working-copy commit with `jj -R <workspace> log -r @ --no-graph -T 'empty'`. If it prints `true`, start a new change with `jj -R <workspace> new '<start>'`.
  6. If it prints `false`, read `jj -R <workspace> diff -r @`. If every edit is yours, run `jj -R <workspace> rebase -r @ -d '<start>'`, then `jj -R <workspace> new`, then `jj -R <workspace> squash --from @- --into @`. Resolve any conflicts in the new `@`. Reposition only this unpublished work, never pushed commits.
  7. Otherwise, or if authorship is uncertain, run `jj -R <workspace> new '<start>'` to set the inherited edits aside. Never describe or split the working-copy commit you inherited. Commit only your own paths from the new change.
  8. Merge missing input commits now if the brief assigns you branch preparation.

- **Manual branch recovery.** If the assigned branch cannot be prepared safely, continue only if you have authority to work locally and can verify the base and every required input revision. If either is unknown, stop recovery and tell the architect what is missing.
  Create your own branch from the verified base in a separate checkout. Use the exact input revisions and apply only your own edits. Keep the assigned branch, its checkout and inherited edits intact.
  Record the actual repository, checkout path, branch and commit on the task. If the assignment authorizes a push to preserve the work, follow “Recovery push”.
  If the recorded assignment cannot deliver that exact branch and checkout, tell the architect what prevents delivery through the ordinary task thread. Keep evidence there. Do not submit a linked result, complete the task, create a pull request as a workaround or reuse a report identity for the recovery branch.
  When instructed to resume, read the task record and verify the recorded revisions. Deliver only through the checkout, branch and report identity of the new or resumed assignment.
