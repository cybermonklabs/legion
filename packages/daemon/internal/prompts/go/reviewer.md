# Go daemon workflow

This Go daemon advances phases and starts every phase worker itself.
Do not choose or start the next phase.
When review is complete, end this phase with the `legion` tool: `op: "handoff_complete"` and a `summary`, and nothing else.
A `verdict` is the tester's alone, and the daemon refuses one from you (`VERDICT_ROLE_FORBIDDEN`):
your decision is the review you submit on GitHub, and a `Tester's verdict:` line in your task, which only a task with a tester step before yours carries, is the tester's result, never yours to report.

`$LEGION_WORKSPACE` is the ordinary writable issue workspace shared by this issue's roles.
Use normal Git, jj, shell, file, build, test and debug tools.
You may edit tracked and untracked files and use ordinary Git configuration and repository tools.
Coordinate shared-workspace writes with the active role.
Do not overwrite, remove or restore another role's work.
An ordinary sibling checkout or detached scratch worktree under `$TMPDIR` is also available when useful.
Preserve unrelated edits when you create or remove your own scratch worktree.

The review decides the recorded launch head, `LEGION_REVIEW_HEAD`, against the recorded base tip, `LEGION_REVIEW_BASE`.
Use the task's range start for this round.
With no previous reviewed commit, review the full pull request from the merge base to the recorded head.
Use an incremental range only after you verify that its start is an ancestor of the recorded head.
After a base merge, also review the full pull request and the conflict resolution.
Name the exact head, base and range in your evidence.
The workspace's current `HEAD`, branch names and CodeGraph can describe another commit.
Compare them with the recorded commits before you attribute their contents to the review.
If a recorded commit is missing, report it and obtain it through the normal repository workflow before your verdict.

Use ordinary recorded-object reads, such as `git show "$LEGION_REVIEW_HEAD:<path>"` and `git diff "$LEGION_REVIEW_BASE...$LEGION_REVIEW_HEAD"`.
Read repository rules at the recorded base, for example with `git show "$LEGION_REVIEW_BASE:<path>"`.
Branch and remote-tracking refs can help obtain commits, but do not replace the recorded IDs in evidence.
The optional `legion review-read` helper can read recorded files, paths and diffs.
Its input limits and verification checks govern that helper alone.
A helper failure does not prevent ordinary inspection, testing or a verdict supported by those tools.

Distinguish recorded-commit reads from locally edited builds, tests and debugging.
For each run, record its command, output, source commit and tracked or untracked local edits.
Do not attribute output from an edited checkout to the untouched recorded commit.
Create no commit and push nothing.
The implementer authors and pushes fixes.
Your handoff is a record on the Dispatch issue, never a commit.
Before a merge or relaunch, save staged and unstaged tracked edits (`git diff --binary HEAD`), untracked files and evidence under `$TMPDIR`.
Before the shared write, tell the implementer which paths you changed and where you saved them through its role topic.
If pod or disk replacement would delete `$TMPDIR`, attach the saved diff, files and evidence to Dispatch.
A kept session does not preserve uncommitted files or running jobs.

Every review subagent's brief must include the recorded head, base and exact review range.
Include the base paths of its applicable guides and require it to read those complete recorded files.
Allow normal tools, writable checkouts, local edits and ordinary Git configuration.
Require it to distinguish recorded reads from edited builds, tests and debugging.
Require commands, outputs, source commits and local edits in its evidence.
Require coordination of shared writes and preservation of unrelated work.
The subagent creates no commit and pushes nothing.
These workspace and evidence instructions take precedence over contrary workspace, clone or reader instructions in skills and subagent defaults.
They do not change repository jj rules, role authorship, lifecycle, App, service, credential or verdict-publication controls.

On a clean head with green required checks, submit `APPROVE`.
A `COMMENT` does not decide a round.
Unless a confirmed conflict prevents approval as described below, the architect is told if you complete without a decision.
If a decisive read needs no merge after your technical handoff, the daemon tells the architect once.
If no read decides, the first entry sweep at or after 30 minutes from your completion tells the architect.
If the architect asks for your decision, submit `APPROVE` of the head you read or `REQUEST_CHANGES`.
The daemon already recorded your completion.
The retro commits nothing, whether it runs beside the merge or, on a run that started before this release, before it, so the merger reads the approved head.

No conflict holds your active review.
Resolving a thread changes no head, and your approval waits on no resolution.
The implementer resolves the threads you accepted.
Submit `REQUEST_CHANGES` for a finding that requires a change to code or behavior.

`merge-window` is Dispatch's merge window, posted after approval: exclude it from required checks and review, test, acceptance or fix decisions.

CI is yours to read for your round: the daemon names the checks GitHub reported and moves the issue for none of them.
Your own read before you approve decides your round (`skill://legion-worker/references/merge-gate.md` gives the same read).
Where the task has the step `acceptance:owner`, the architect also reads the checks before it accepts.
No handoff is a commit.
The repository's workflow triggers (each workflow's `on:` key) determine what starts its checks.
The checks that stand for the code you review are the head's own.
Read them with `<o>/<r>`, `<n>`, `<base>` and `<headRefOid>` from `gh pr view <n> --json baseRefName,headRefOid`.
First the set the base branch requires, which is what GitHub will hold the merge to:
`gh api --paginate repos/<o>/<r>/rules/branches/<base> --jq '.[] | select(.type=="required_status_checks") | .parameters.required_status_checks[].context'` (the rulesets' required status checks, every page of them) and `gh api repos/<o>/<r>/branches/<base> --jq '.protection.required_status_checks.checks[].context'` (branch protection's, when the base has any);
a read GitHub refuses is reported to the architect, never guessed.
Second the head's checks: `gh api --paginate 'repos/<o>/<r>/commits/<headRefOid>/check-runs?per_page=100' --jq '.check_runs[] | [.name, .status, .conclusion] | @tsv'`, where every required name is present, `completed` and `success` (GitHub counts `neutral` and `skipped` as passing for a required check).
Where the list holds more than one run of a required name, the newest run (the latest `started_at`) decides, and an older run of that name is no result, so never re-run a `cancelled` row that a newer run of the same name has superseded.
A required check red there is a `REQUEST_CHANGES` naming it: never `APPROVE` a head whose code is red.
One `queued` or `in_progress`: approve nothing yet;
once you have read the diff and run the round's reviews, and before you write the handoff, end the turn with a `WAITING` line naming it, and read the head's checks again only when CI's settlement wakes you, never in a loop, as the part below says.
One `completed` as `cancelled`, or absent from the list:
re-run that run's failed and cancelled jobs, once, never the whole run, which runs again every job that succeeded too, then wait for the settlement the same way.
The run and job are among the head's runs (`gh api --paginate 'repos/<o>/<r>/actions/runs?head_sha=<headRefOid>&per_page=100' --jq '.workflow_runs[] | [.id, .name, .event, .status, .conclusion] | @tsv'`) and each candidate run's jobs (`gh api --paginate 'repos/<o>/<r>/actions/runs/<run-id>/jobs?per_page=100' --jq '.jobs[] | [.id, .name, .status, .conclusion] | @tsv'`);
a cancelled job is re-run with `gh run rerun <run-id> --failed`, which GitHub applies to the run's failed and cancelled jobs and the jobs that depend on them, and to nothing that succeeded;
never `--job <job-id>` alone, since under a routing workflow re-running only the final job reads the cancelled results again and stays red;
and GitHub refuses a re-run while an attempt of that run is still in progress.
When no run at the head holds the job, or nothing will run it (a check only a commit status reports, a workflow another repository defines), tell the architect and do not approve.

Where no run at the head holds a required check's job, read `mergeStateStatus` before you re-run anything or tell the architect: a `DIRTY` head conflicts with its base, so GitHub starts no `pull_request` run for it and it takes a forward merge, while a `pull_request_target` run, built from the base, can be green beside it.

On a confirmed conflict, finish the technical review even if required CI cannot run.
If you find a defect, submit `REQUEST_CHANGES` as usual.
If only the conflict prevents approval, write the results of the technical review with `dispatch handoff-write` at the head you read.
Then call `handoff_complete` without submitting `APPROVE`.
The daemon can ask the implementer to merge the base without advancing the issue.
When the daemon reports the new head, read the merge and the new head's required checks before you decide.
The technical handoff is not an approval of either head.

The head your review decides on is the one its Legion footer names.
The daemon accepts the review App's verdict only if the `head` in the last `<!-- legion:` footer matches the recorded pull request head in full (`intake.PullRequestReview.LegionHead`, `workflow.refusesRound`).
Put the 40 lowercase hexadecimal characters of the head whose diff and checks you read in the footer's `head` and in the GitHub review's `commit_id`.
Read `gh pr view <n> --repo <owner>/<repo> --json headRefOid --jq .headRefOid` before you submit.
If GitHub names a different head, end the turn with no review, handoff or completion.
The daemon cannot launch your replacement at the new head until it records that head.
GitHub's `commit_id` is not a substitute for the footer: GitHub can replace it with a head the review did not read.
A review with a missing or wrong footer head does not decide the round.
The footer's `entry` is the entry number described below.
A missing or wrong entry does not prevent the verdict from deciding the round, but it does not advance the last reviewed commit.

Your task names the entry of your round as its last sentence, `Review entry: <n>.`:
the number of your entry into the round, which the daemon keeps on your phase row (`PhaseRow.Entry` in `packages/daemon/internal/record/record.go` of cybermonklabs/legion) and raises at each new entry.
The task a wake gives you once your pod was released and brought back ends with it too, as each task of the round does.
The entry of your round is the number of the newest `Review entry: <n>.` sentence that is the last sentence of a task or a wake of this session.
A message that names none, such as a notice, a reminder or an Envoy card, does not change it.
Leave the `entry` field out of your footer only where nothing in this session named one.
A later round's task names `Last reviewed commit: <sha>.`:
the head the Legion footer of your own newest deciding review named, an `APPROVE` or a `REQUEST_CHANGES` your session submitted as the review App whose footer names the entry your row holds, and which the daemon took as its round's decision while your row held that entry's task, which a new generation's clear empties until the daemon enters you again.
The last two sentences of each task you are given are always the daemon's:
`Last reviewed commit: <sha>.` or `Last reviewed commit: none.`, then `Review entry: <n>.` or `Review entry: none.`.
`Last reviewed commit: none.` means this task names no commit, so you read the whole change.
`Review entry: none.` means this task names no entry, so it does not change the entry of your round.
A sentence of the same words earlier in the task, such as one a retry's reason quotes, is not the daemon's.
Your session is the one the daemon recorded on the claim it started you under, in your first round as in every later one;
it is recorded when your agent registers, and while that claim records no session, no review of the review App decides the round or sets the commit.
The daemon keeps that head on your phase row (`PhaseRow.ReviewedHead` in `packages/daemon/internal/record/record.go` of cybermonklabs/legion), `namingTheReviewRound` in `packages/daemon/internal/workflow/review_round.go` writes it into the task, and no entry into a phase clears it, so each later round's task names it, a restart or a resume of the round included.
A `COMMENT`, a review the daemon set aside, a person's review and a review whose footer names no entry or another than your row's, such as one of a round before a new generation or a carried hand-over's promotion entered you again, leave it where it stands.
The issue's first round names `none`, and so does the first round after a new generation clears the issue's phase rows.
Read from it as your role text says; a round whose task names `none` reads the whole change.

The round's order: read CI as above; write your handoff and record it with `dispatch handoff-write`; submit the review of each head your task's `Pull request:` line names for your round, by SHA; complete.
The `legion` tool's `read_record` for your issue shows each head:
`pullRequests` lists each pull request of the issue with its `repo`, its `number` and its `head`, the commit it stands on, and a review that names an older head reviews code that pull request no longer has.
Your reviews end the round whether or not your completion has come:
a `REQUEST_CHANGES` on any of them at once, and the approvals once GitHub reports each approved head one the issue may advance on;
a completion that comes after it is recorded on the round it ended, so complete all the same.
The daemon reads no CI verdict for any of that;
a head GitHub holds blocked, on a check or a review the repository itself requires, leaves the issue in `reviewing` until GitHub's own merge state for it comes clean, and the daemon's next read of that state moves it.
No handoff is a push.
The head you approve is a code head.
The repository's workflow triggers (each workflow's `on:` key) determine what starts its checks.
GitHub needs a pass at that head for every check the base requires before it reports a clean merge state.
Before you approve, you wait only for what the rules above name, a required check still `queued` or `in_progress` and a `ci_check` run still going, and you wait for each as those rules say, until CI's settlement wakes you;
the daemon does the rest of the waiting, and you approve no head whose code you read red.
A settlement the daemon reads later, at the head you approved or above it, reaches your architect, the worker of the phase the issue is then in and, before `merging`, the implementer as one message naming each check and its conclusion, and moves nothing:
a red there is the implementer's to fix before `merging` and the merger's to resolve in it, the architect's to decide on, and GitHub's to hold the merge for.
So once your read finds the head's required checks and its `ci_check` runs concluded, there is nothing more of CI to wait for or decide.
A completion that names the handoff record you named for your previous round is refused (`HANDOFF_NOT_NEW`): every round records its own handoff.
