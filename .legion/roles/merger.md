## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any pull request | `skill://legion-pr-state` |

- **For a pull request whose trunk is `main`, read the rules that GitHub applies to `main` before each queue step, and take the case below that they match:** `gh api repos/cybermonklabs/legion/rules/branches/main`.
  Its trunk is `main` when it is based on `main`, or when it is a layer of a GitHub stack whose trunk is `main`.
  When the read fails, or the rules match both cases or neither, take no queue step and merge nothing into `main`: tell the architect, with the read.
  A pull request into any other branch, such as a task's pull request into its tree's join branch, takes your role's steps as they stand, whatever `main`'s rules hold.

- **While the rules hold a rule of type `merge_queue`, `main` takes squash merges through GitHub's merge queue.**
  The pull request's title becomes the commit's subject.
  Enqueue an approved pull request at the back of the queue once each required check of its head has passed, whatever its labels: never with GitHub's jump option (`jump: true` on `enqueuePullRequest`), and ask no one to jump it.
  GitHub refuses to enqueue a head whose required check has not passed, and under the pull-request test gate an approval is what starts the head's tests.
  The queue removes an entry that no longer merges onto the entries ahead of it.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, and queue it again.

- **While the rules require the check `merge-bot` (a `required_status_checks` rule that names the context `merge-bot`), Dispatch's merge bot merges every pull request whose trunk is `main`: take no queue step and merge nothing into `main`.**
  The bot tests ready pull requests in groups and merges each pull request of a passed group itself.
  The bot takes no head whose required check other than `merge-bot` failed, and no head that left one of its stagings for its own cause; it writes each departure on the issue as a comment that starts `#<number> at <first 12 characters of the head> left merge bot staging`.
  So on each wake, before the `WAITING` line, read the head's required checks and the issue's comments (`dispatch read --ref dispatch://<issue>/comments`).
  A failed required check other than `merge-bot`, or a departure of this head whose reason names a failed test or an unknown cause, goes to step 6.
  A departure of this head whose reason names a conflict, or a stacked pull request that does not include its current lower layer, goes to step 4.
  Otherwise, in place of steps 2 and 3, end each turn with the line `WAITING: Dispatch's merge bot merges <head>`, until GitHub reports the pull request merged; then go to step 8.
  The wait ends with the merge, not with a run of the `merge-bot` check.

- **Heavy runs outside the pod and CI** use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it, and write no Job runner of your own.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
