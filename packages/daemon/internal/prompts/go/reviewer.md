## The daemon and the reviewer

End review with the `legion` tool: `op: "handoff_complete"` and a `summary`, and nothing else. A `verdict` is the tester's alone (`VERDICT_ROLE_FORBIDDEN`). A `Tester's verdict:` line in your task is the tester's result.

Your review decides the round. A `REQUEST_CHANGES` ends it at once. An `APPROVE` ends it once GitHub reports the approved head as one the issue can advance on. A `COMMENT` decides nothing. When you complete with no deciding review, the architect is told and asks you for your decision: submit it then, because your completion already stands. Each round records its own handoff (`HANDOFF_NOT_NEW`).

### CI at the head

Read `<o>/<r>`, `<n>`, `<base>` and `<headRefOid>` from `gh pr view <n> --json baseRefName,headRefOid`.

1. Read the checks that the base requires: `gh api --paginate repos/<o>/<r>/rules/branches/<base> --jq '.[] | select(.type=="required_status_checks") | .parameters.required_status_checks[].context'` and `gh api repos/<o>/<r>/branches/<base> --jq '.protection.required_status_checks.checks[].context'`. Report a read that GitHub refuses to the architect.
2. Read the head's checks: `gh api repos/<o>/<r>/commits/<headRefOid>/check-runs --paginate --jq '.check_runs[] | [.name, .status, .conclusion] | @tsv'`. Each required name must be `completed` with `success`, `neutral` or `skipped`. The newest run of a name decides.
   - Red: request changes, naming it. Never approve a head whose code is red.
   - `queued` or `in_progress`: wait.
   - `cancelled`, or missing: re-run the failed and cancelled jobs of that run once, with `gh run rerun <run-id> --failed`, then wait. Never re-run a whole run, or one job alone. Find the run with `gh api 'repos/<o>/<r>/actions/runs?head_sha=<headRefOid>&per_page=100'`.
   - Nothing will run it (a commit status only, or a workflow of another repository): tell the architect, and do not approve.
3. Before you re-run anything for a missing job, read `mergeStateStatus`. GitHub starts no `pull_request` run for a `DIRTY` head, which conflicts with its base.

Once the head's required checks and its `ci_check` runs have concluded, there is nothing more of CI to wait for. A later settlement goes to the architect and the phase holder, and moves nothing.

### A conflicting head

A confirmed conflict does not hold your review. Finish the technical review, and request changes for a defect as usual. When only the conflict stops the approval, write your handoff at the head you read, and call `handoff_complete` without an `APPROVE`. The daemon can then ask the implementer to merge the base. When it reports the new head, read the merge and the new head's checks before you decide. A technical handoff approves neither head.

### The round's commit and entry

The daemon keeps the head that your newest deciding review named, where that review's footer named the entry your phase row holds. It names that head as `Last reviewed commit:` in each later round. A `COMMENT`, a review it set aside, a person's review and a review with another entry leave the commit where it stands. The first round, and the first round after a new generation, name `none`. A review of the review App decides a round only from the session recorded on your claim.
