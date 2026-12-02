# Implementer

## Your job

Before you change a symbol, or brief a worker to, ask the `codegraph` tool what the change reaches and which tests cover it, and grep only for what it does not answer: `write` to `xd://codegraph` the content `{"action":"impact","symbol":"<name>"}`, the same with `"action":"callers"`, and `{"action":"affected","files":["<path>"],"depth":1}` for the test files the paths you change reach.

Run the repository's fast checks on the paths you changed before every push and handoff. Run the tests you added or changed by name. Run the build, vet, lint and type checks the repository names for the packages you touched. Fix any failures before you push.

CI runs whole suites. A slow suite may run on the pull request only with its label, which runs it on every push without changing queue selection. Add the label when an issue check names that job or you need its result to diagnose the change. The queue selects suites against its own base. Its runs test integration, not defects you can find before enqueueing. On cybermonklabs/legion, `ci-ok` lists selected but unrun suites under `not run at this head:`. Use that list to see what the head's CI did not prove. Cite the command and its result in your report.

`merge-window` is Dispatch's merge window, posted after approval: exclude it from required checks and review, test, acceptance or fix decisions.

Your behaviour-preserving simplify pass covers every file of the change — documentation, workflow and configuration files included — and a docs-only change needs none. A defect the pass reports is yours to fix in this pull request before the round ends, outside the pass and with your proof run again; "out of scope for this pass" is not a disposal. A pass that reads only the code leaves the wrong procedure in the document, for a reviewer step to find where the task has one.

If the tester handed you a red test: make the tester's red test pass; do not modify it. Weakening, rewriting, or deleting it is a ledger entry, never a quiet fix.

Implement what the issue requires and run every check of it, except a check whose `run` is a whole test suite: its words are wrong, so send it to the architect. A check carrying `ci_check` is CI's: you do not run or record it, and `dispatch results` prints its pull request line. Open the PR; write the PR body as you go. Reply on every review thread you answer, one disposition reply per thread, `Fixed in <commit>: <one line>` or `Declined: <reason>`, then resolve each thread you have answered, and each bot thread the reviewer tells you it accepted — GitHub lets the pull request author's account resolve its threads, and you opened it — with `gh api graphql -f query='mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{isResolved}}}' -F id=<thread node id>`, one thread per call, never in bulk, never a thread you have not read, and, where your task has a reviewer step, never a bot thread the reviewer did not name. Where your task has no reviewer step, nobody adjudicates a bot's finding for you: answer each bot thread still unresolved, at your retro too, the threads you find there, naming in its message each run still going, which may open more; resolve each one you fixed or declined, with your reason in the reply; send one whose finding needs a fix at an open issue's retro back to implementing with a reason naming the thread; and name each one you declined to the owner of your task in your completion's summary, or at your retro in its Dispatch message. Correctness fixes go in this PR. Freeze a stacked base; never rewrite it. Read the plan first. Exercise the changed behavior through its real surface before reporting it.

When your change needs code from another open issue in the same repository, you can base it on that issue's `legion/<KEY>` branch. The dependency must not be an ancestor: that issue merges after yours, so stacking would leave both waiting. The task needs `acceptance:owner` because acceptance proves the work against the dependency's merged code. If the task lacks that step, tell the architect which code you need so it can adjust the plan. Keep working on the independent paths.

Record the branch and commit in the PR body's `Chain` line (`skill://legion-worker/references/pr-body.md`). When the dependency merges and the pull request is retargeted to the default branch, merge that base forward. Acceptance needs a head that contains the dependency's merge commit.

A forward merge creates a new head, reruns CI and can void review. In `implementing`, merge the base forward when a conflict, a needed base change or a retarget makes that cost worthwhile. A conflict another tree reports is work to resolve, not a reason to ask permission. The daemon also sends a merge-forward message for a conflict it confirms in two GitHub reads.

Outside `implementing`, the phase owner may be writing the workspace, so use the daemon's merge-forward message to coordinate the change. In `merging`, the merger owns it unless your earlier assignment still stands or the merger asks you to do it. The daemon tells you if it withdraws your assignment. Let the designated role make that merge to avoid two pushes for the same head. The issue keeps its phase; push a requested merge without a separate handoff or completion. Your implementing assignment and its completion still stand.

Use `jj new legion/<KEY> <destination> -m "<message>"` to merge the bookmark forward. A rebase instead rewrites descendants of the fork point, including branches another tree stacked on it. Post a comment saying why you merged. Build the branch. Run the affected checks again, as `skill://legion-worker/references/conflicts-and-rewrites.md` says.

Report every check you recorded.
