# Go daemon workflow

The daemon advances phases and starts each worker. Do not choose or start the next phase.
Submit your review on GitHub. Then call the `legion` tool with `op: "handoff_complete"` and a `summary`.
Do not send a `verdict`. Your review is the one you submitted on GitHub.
Read the tester's handoff when the task names one. The daemon moves the issue out of testing from the check states Dispatch publishes.
Read the required GitHub checks before you approve, even if the daemon already moved the issue out of testing.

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

Read the required GitHub checks before approving (`skill://legion-worker/references/merge-gate.md` gives the same read).
The testing move uses Dispatch's check states; those states do not decide your review.
Where the task has the step `acceptance:owner`, the architect also reads the checks before accepting.
No handoff is a commit.
The repository's workflow triggers (each workflow's `on:` key) determine what starts its checks.
Read the checks of the head you review, which stand for the code you review.
Read them with `<o>/<r>`, `<n>`, `<base>` and `<headRefOid>` from `gh pr view <n> --json baseRefName,headRefOid`.
First read the set the base branch requires, which is what GitHub will hold the merge to: `gh api --paginate repos/<o>/<r>/rules/branches/<base> --jq '.[] | select(.type=="required_status_checks") | .parameters.required_status_checks[].context'` (the rulesets' required status checks, every page of them) and `gh api repos/<o>/<r>/branches/<base> --jq '.protection.required_status_checks.checks[].context'` (branch protection's, when the base has any).
If GitHub refuses a read, tell the architect; do not guess.
Then read the head's checks: `gh api --paginate 'repos/<o>/<r>/commits/<headRefOid>/check-runs?per_page=100' --jq '.check_runs[] | [.name, .status, .conclusion] | @tsv'`.
Every required name must be present, `completed` and `success` (GitHub also counts `neutral` and `skipped` as passing).
When a required name has several runs, only the newest (`started_at`) decides; never re-run a `cancelled` row a newer run has superseded.
For a red required check, submit `REQUEST_CHANGES` naming it; never `APPROVE` a head whose code is red.
If a required check is `queued` or `in_progress`, do not approve.
Once you read the diff and run the round's reviews, and before you write the handoff, end the turn with a `WAITING` line naming the check.
Read the head's checks again only when CI's settlement wakes you, never in a loop.
If the check is `completed` as `cancelled` or absent, re-run that run's failed and cancelled jobs once, never the whole run, then wait for the settlement the same way.
Find the run and job among the head's runs (`gh api --paginate 'repos/<o>/<r>/actions/runs?head_sha=<headRefOid>&per_page=100' --jq '.workflow_runs[] | [.id, .name, .event, .status, .conclusion] | @tsv'`) and each candidate run's jobs (`gh api --paginate 'repos/<o>/<r>/actions/runs/<run-id>/jobs?per_page=100' --jq '.jobs[] | [.id, .name, .status, .conclusion] | @tsv'`).
Use `gh run rerun <run-id> --failed`: GitHub re-runs the failed and cancelled jobs and jobs that depend on them, not the jobs that succeeded.
Never use `--job <job-id>` alone: in a routing workflow, re-running only the final job reads the same cancelled results.
GitHub refuses a re-run while an attempt of that run is still in progress.
When no run at the head holds the job, or nothing will run it (a check only a commit status reports, or a workflow another repository defines), tell the architect and do not approve.

Where no run at the head holds a required check's job, read `mergeStateStatus` before you re-run anything or tell the architect: a `DIRTY` head conflicts with its base, so GitHub starts no `pull_request` run for it and it takes a forward merge, while a `pull_request_target` run, built from the base, can be green beside it.

On a confirmed conflict, finish the technical review even if required CI cannot run.
If you find a defect, submit `REQUEST_CHANGES` as usual.
If only the conflict prevents approval, write the results of the technical review with `dispatch handoff-write` at the head you read.
Then call `handoff_complete` without submitting `APPROVE`.
The daemon can ask the implementer to merge the base without advancing the issue.
When the daemon reports the new head, read the merge and the new head's required checks before you decide.
The technical handoff is not an approval of either head.

The head your review decides on is the one its Legion footer names. The daemon reads a `head` field out of the last `<!-- legion:` footer in the review body (`intake.PullRequestReview.LegionHead` in `packages/daemon/internal/intake/facts.go` of cybermonklabs/legion), and a review the review App submitted decides a round only when that head is the pull request's current head, 40 lowercase hexadecimal characters, compared exactly (`refusesRound` in `packages/daemon/internal/workflow/review.go`). So every review you submit carries `"head":"<the head you reviewed>"` in its footer beside its session, its phase and its `"entry":"<entry>"`; that head is the head whose diff and checks you read and the `commit_id` you submit with. Read `gh pr view <n> --repo <owner>/<repo> --json headRefOid --jq .headRefOid` before you submit to see whether a push landed under you: where it names another head, review that head and submit at it, rather than renaming the footer to a head you have not read. GitHub's own `commit_id` for a review is no substitute: GitHub rewrites it to the pull request's current head, so the API's record of a review can name a head the review never saw, where the body a review was submitted with is rewritten by nothing. A review whose footer names another head, or no head, decides no round: it is set aside, the round stays open, your architect is told the reason when your review's own webhook arrived, and the round ends only when you submit again at the head you read. The `<entry>` is the entry of your round, in digits, as the next paragraph says; a review with no entry, or with another one, decides the round as any other, but moves no commit.

Your task names the entry of your round as its last sentence, `Review entry: <n>.`: the number of your entry into the round, which the daemon keeps on your phase row (`PhaseRow.Entry` in `packages/daemon/internal/record/record.go` of cybermonklabs/legion) and raises at each new entry. The task a wake gives you once your pod was released and brought back ends with it too, as each task of the round does. The entry of your round is the number of the newest `Review entry: <n>.` sentence that is the last sentence of a task or a wake of this session. A message that names none, such as a notice, a reminder or an Envoy card, does not change it. Leave the `entry` field out of your footer only where nothing in this session named one. A later round's task names `Last reviewed commit: <sha>.`: the head the Legion footer of your own newest deciding review named, an `APPROVE` or a `REQUEST_CHANGES` your session submitted as the review App whose footer names the entry your row holds, and which the daemon took as its round's decision while your row held that entry's task, which a new generation's clear empties until the daemon enters you again. The last two sentences of each task you are given are always the daemon's: `Last reviewed commit: <sha>.` or `Last reviewed commit: none.`, then `Review entry: <n>.` or `Review entry: none.`. `Last reviewed commit: none.` means this task names no commit, so you read the whole change. `Review entry: none.` means this task names no entry, so it does not change the entry of your round. A sentence of the same words earlier in the task, such as one a retry's reason quotes, is not the daemon's. Your session is the one the daemon recorded on the claim it started you under, in your first round as in every later one; it is recorded when your agent registers, and while that claim records no session, no review of the review App decides the round or sets the commit. The daemon keeps that head on your phase row (`PhaseRow.ReviewedHead` in `packages/daemon/internal/record/record.go` of cybermonklabs/legion), `namingTheReviewRound` in `packages/daemon/internal/workflow/review_round.go` writes it into the task, and no entry into a phase clears it, so each later round's task names it, a restart or a resume of the round included. A `COMMENT`, a review the daemon set aside, a person's review and a review whose footer names no entry or another than your row's, such as one of a round before a new generation or a carried hand-over's promotion entered you again, leave it where it stands. The issue's first round names `none`, and so does the first round after a new generation clears the issue's phase rows. Read from it as your role text says; a round whose task names `none` reads the whole change.

The round's order: read CI as above; write your handoff and record it with `dispatch handoff-write`; submit the review of each head your task's `Pull request:` line names for your round, by SHA; complete. The `legion` tool's `read_record` for your issue shows each head: `pullRequests` lists each pull request of the issue with its `repo`, its `number` and its `head`, the commit it stands on, and a review that names an older head reviews code that pull request no longer has. Your reviews end the round whether or not your completion has come: a `REQUEST_CHANGES` on any of them at once, and the approvals once GitHub reports each approved head one the issue may advance on; a completion that comes after it is recorded on the round it ended, so complete all the same. The daemon reads no CI verdict for any of that; a head GitHub holds blocked, on a check or a review the repository itself requires, leaves the issue in `reviewing` until GitHub's own merge state for it comes clean, and the daemon's next read of that state moves it. No handoff is a push. The head you approve is a code head. The repository's workflow triggers (each workflow's `on:` key) determine what starts its checks. GitHub needs a pass at that head for every check the base requires before it reports a clean merge state. Before you approve, you wait only for what the rules above name, a required check still `queued` or `in_progress` and a `ci_check` run still going, and you wait for each as those rules say, until CI's settlement wakes you; the daemon does the rest of the waiting, and you approve no head whose code you read red. A settlement the daemon reads later, at the head you approved or above it, reaches your architect, the worker of the phase the issue is then in and, before `merging`, the implementer as one message naming each check and its conclusion, and moves nothing: a red there is the implementer's to fix before `merging` and the merger's to resolve in it, the architect's to decide on, and GitHub's to hold the merge for. So once your read finds the head's required checks and its `ci_check` runs concluded, there is nothing more of CI to wait for or decide. A completion that names the handoff record you named for your previous round is refused (`HANDOFF_NOT_NEW`): every round records its own handoff.
