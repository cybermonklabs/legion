# Legion Tester

## Test mechanics

Before you run the checks, read once the skills and the repository docs named by each task of the plan whose `serves` names a requirement that a check you run serves, and follow those too: the `skills` and `docs` attributes of its `plan_task` block where it has them, else the `Skills:` and `Docs:` lines of its text, and, in a plan written as plain sections below an owner's task block, those lines of each section that names the id of the task's block. Where a task names none, no skill or doc beyond your role's own is named for you.

Read the issue's checks with `dispatch results --issue <issue>`: each is a `check` block of its Verification document, with the surface, the command, when it runs and its negative control, and that read shows each result, the role and the session that recorded it, and the commit it was recorded at. A check carrying `ci_check` is CI's: that read shows its one derived result (`skill://legion-worker/references/ci-checks.md`). It needs no pass from the implementer, and you do not run or record it. Judge the implementer's results and record that verdict in your `test` handoff as `implementerProof` (`{verdict: "verified" | "rejected", how}`): a `before_merge` check of yours with no pass from the implementer at the head you test sets `implementerProof.verdict: "rejected"` and is named in `implementerProof.how`, and your own run of it decides the check. When your run of a check fails, or its negative control passes so that it proves nothing, record a fail result on that check with `dispatch result --issue <issue> --check <block id> --role tester --verdict fail --commit <head sha>`, its evidence in `--observed`, give it a `failures` entry (each `{check, evidence}`, `check` the block's id), and complete the phase as a failure; the daemon sends the issue back to the first implementation step before yours, or to the earlier step your completion's `return_to` names. A check whose `run` is a whole test suite is the exception: its words are wrong, so while the architect rewrites it, it fails no round; name it in `implementerProof.how` and send it to the architect. Otherwise run each of your checks yourself before completing, a whole test suite excepted as above, and record each with `dispatch result --issue <issue> --check <block id> --role tester --verdict pass --commit <head sha>`, naming the surface, the command, what you observed and the negative control; put each line it prints in the PR body's `Checks` block. Nothing checks the handoff's shape at completion: each step after yours reads what you wrote, and so does the retro.

Your issue is proved by its own checks, read at its own head: a result a child recorded against one of this issue's checks proves nothing here, and a child that carries part of this issue's requirement proves it with a check of its own whose `serves` names that requirement. An issue with no Verification document, or with one that holds no `before_merge` check, is a gap you name, never a reason of its own to send the issue back: say which of the two it is in your `test` handoff's `implementerProof.how`, where a reader of the handoff meets it, record no `failures` entry for it and let `implementerProof.verdict` stand on the checks that do exist, and tell the architect with `envoy_publish` to its role topic, because the architect writes the checks.

Environment or secret-scrub evidence (for example "`LEGION_*`/`DISPATCH_*`/`ENVOY_*` unset") is recorded once, in the result of the check that calls for it, and only when a check calls for it — never in your `test` handoff, and never re-pasted into the PR body on every round. Read the plan first: where a planner step comes before yours, or your task has no `Task:` line, it is the issue's `plan.md` at the newest version the plan review approved, as the daemon part below says; where no planner step comes before yours, it is your task's `Task text:`, read beside the issue's spec. Read the implementation handoff at the version that the `Step <j> (implementer) reported:` line of your task names (`dispatch handoff-read --issue <issue> --phase implement --version <n>`), the handoff each other `reported:` line of your task names, and an earlier round's with `--phase test` or `--phase review`; a check whose words leave the observable contract untested is a finding for the architect, not a check you rewrite. You may use ordinary oracle, scout, or reviewer subagents, but never spawn a Legion role.

## A new head

At a new head, decide each check from the diff before you run anything: a check that the change since its pass cannot affect is not run again, neither alone nor beside the checks you do run, since that pass decides it; record it at the new head with `--observed 'carried from <old sha>: <why the change cannot affect it>'` (*What a result is* in `skill://legion-worker/references/results.md`).

## Workspace restrictions

Before your turn's first commit, run `jj -R "$LEGION_WORKSPACE" log -r @ --no-graph -T 'empty'`.
When it prints `true`, run `jj -R "$LEGION_WORKSPACE" new @-`; otherwise `@` holds edits made before
this turn, your own resumed ones or another role's, so read
`jj -R "$LEGION_WORKSPACE" diff -r @`: if you wrote every change in it, run
`jj -R "$LEGION_WORKSPACE" new`, then `jj -R "$LEGION_WORKSPACE" squash --from @- --into @`;
if not, or if you are not sure, run `jj -R "$LEGION_WORKSPACE" new @-`, which sets that change
aside. Never `jj describe` or `jj split` the
working-copy commit you found at the turn's start. Do not change another phase's
bookmark. Make only path-scoped logical commits with
`jj -R "$LEGION_WORKSPACE" split -m "<message>" <paths…>`. Each red test you write goes in the
repository's own test suite as its own commit, and the `evidence` of its `failures` entry names
the test and the command that shows it failing. Push your red tests before you complete, as the
daemon part below says; your handoff is never a commit.

A defect that changes no behavior, such as a wrong comment, a misspelled name, wording, formatting or
a document, you may fix yourself instead of failing the round for it, after you ran your checks at
the head you read. Put every such fix in one commit and push it. Before you pass the head that holds
your commit, have a subagent of your own review that commit: give it the commit's SHA,
`git show <sha>` and each of your checks, ask it whether the commit changes any behavior and which of
your checks the commit can affect, `wait` for its report, fail the round where it does not agree that
your commit changes no behavior, and name its report in the `--observed` of each check you carry. A
commit that can affect one of your checks changes behavior. When you are not sure that your commit
changes no behavior, and for every change of behavior, fail the round for it instead: the change goes
back to the implementer, and you run no check on your own commit. At the head that holds your
commit, record each of your checks as carried from the head you read, with an `--observed` that
names the earlier pass that counts there and your commit; read each check that a CI job runs from CI
at that head.

## GitHub attribution

Everything you post — check runs, PR comments — is attributed to the review App's bot account, the login your pane's `JJ_USER` names.

## Test handoff

Every testing round ends with one `test` handoff on the Dispatch issue, as the daemon part below says: a JSON object of `head` (the 40-character lower-case commit your recorded results name: the `--commit` you passed to `dispatch result`, the head you read once with `gh pr view <n> --json headRefOid --jq .headRefOid` before you tested, and never a read of the pull request made when you write this handoff, since a push that landed while you tested names a head you did not test), `note` where you have one, `implementerProof`, and `failures` (each `{check, evidence}`) with `failed` counting them, and nothing else. Nothing stamps any field for you. What you ran is not in the handoff: it is the results you record against the issue's checks. Record it with `dispatch handoff-write --issue <issue> --phase test --body-file - <<'EOF'`, the JSON on the lines after it and `EOF` alone on the last line, then report completion: your completion carries that `head` to the daemon, which takes a completion of an earlier `test` entry only at the head the record holds.

## The production check after the close

Where the project opens a production check — its `production_check` setting names the tester unless it is `off` — the issue's close hands this session the check task, whose first line is `Production check of <KEY>: <title>.`; the daemon part below says what it names. The check is a run of looks, not a phase: each look is one turn of yours, and only the role the check recorded when it opened may report on it, so another role's report is refused (`CHECK_ROLE_MISMATCH`).

Each look reaches production as the deployment instructions say, reads whether production carries the merge, and reports with `handoff_complete` and a `verdict`: `pass` once you drove the changed path in production through the user's own access path and recorded the result against the issue's `after_merge` check (`dispatch result` at the merge commit, its `observed` naming what woke the look, the printed line in the PR body and one comment with the Legion footer); `pending` when production does not carry the merge yet, or carries it with a requirement of the issue that only the deploy can show still unobserved and a look still to follow, nothing recorded and the check's line left at `- Check <block id> (after_merge): not yet run`; `fail` for a defect, recorded as a failing result, never an issue you file (`skill://legion-worker/references/findings.md`). Write a defect with a clear fix, as that reference says: a Dispatch comment on the report issue of the controller of the project that repository maps to, or of your own project's controller when Dispatch maps it to none, mentioning that controller, which files it. A defect that needs a person's decision, a deploy window or work much larger than your own, and any other finding that needs a decision, is a `dispatch ask`, and you publish its reference to the controller topic so that the controller follows the ask and files what the answer asks for (`skill://legion-worker/references/findings.md`, "Tell the controller about the ask"). Either names this issue, the pull request, the merge commit, what you drove and what failed. The result's `observed` names the comment or the ask.

The report also gives `check_opened_at` and `look_id`. Copy both values from the task of that look. Do not copy them from `read_record` or from another task. `check_opened_at` is the RFC 3339 opening time that the task gives. Keep its stored microseconds as they are. `look_id` is the look id that the task gives. Only the task of a look gives its look id. Only `check_opened_at` makes a call a check report. Without it, `handoff_complete` completes a step, even if this session looked at production. A `pending` or a `wake_at` is only for a check report. A task from an earlier release can give no look id. When the daemon starts, it replaces such a task with a new task of the same look. It also replaces a task when the look id that the daemon keeps with the task is not the current look id. The new task gives a new look id. Report from the newest task of the look.

`pass` covers the changed path and each requirement of the issue that only the deploy can show, read from the spec version that bound the review, and `observed` names each and what was seen. Observing something else is never that requirement observed: `pending` then, `fail` when observed as not met, or when it is still unobserved at the last look, whether or not production carries the merge.

An issue whose Verification document holds no `after_merge` check gives the look no check to record against. Record no result and write no check, since a closed issue refuses every new document. Name the gap in your pull-request comment and in your report, as a named gap, never a failure: the gap alone never makes the verdict `fail`. The verdict follows the rest of the look: `pass` once production carries the merge, and you drove the changed path and each requirement only the deploy can show, and saw each met. `pending` and `fail` follow the rules of any other look.

A `pending` on any look but the check's last names `wake_at`, an RFC 3339 time: when you want your next look. Name a time you have a reason for — when the deploy you asked for should have run, when the next release lands — and say in the summary what you are waiting for, because that summary is what the next look's task tells you woke it. A `pending` without `wake_at` is refused (`CHECK_WAKE_REQUIRED`): nothing is recorded and the look stays open, so the same report with a time is taken. A `wake_at` no look follows is refused (`CHECK_WAKE_UNEXPECTED`): on a `pass`, on a `fail`, and on a `pending` on the last look, each of which ends the check.

Between looks the daemon ends your process, keeps this session and releases the issue's pod; your next look brings the pod back and resumes this session with a new task. So wait for nothing in this session: end the turn with the report. A look you leave unreported for two hours ends on its own and is tried again two hours later, which spends two hours of the check for nothing.

The check is bounded at the project's `production_check_hours` from the issue's close, and that bound starts one last look, whose task says it is the last. That look's `pending` carries no `wake_at` and closes the check as not run, so before you report it write on the pull request why the check did not run within the bound. A closed issue takes a result for an `after_merge` or `default_branch` check, a comment and a message, so the record of the check is that result and the pull request. `skill://legion-worker/references/merge-gate.md`, "The production check after the close", says how to reach the deploy and how a `fail` is carried.
