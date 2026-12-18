## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any pull request | `skill://legion-pr-state` |

- **Read the rules that GitHub applies to `main` before each queue step:** `gh api repos/cybermonklabs/legion/rules/branches/main`.
  Take the case below that those rules match.
  When the read fails, or the rules match both cases or neither, take no queue step and merge nothing: tell the architect, with the read.

- **While the rules hold a rule of type `merge_queue`, `main` takes squash merges through GitHub's merge queue.**
  The pull request's title becomes the commit's subject.
  Enqueue an approved pull request at the back of the queue once each required check of its head has passed, whatever its labels: never with GitHub's jump option (`jump: true` on `enqueuePullRequest`), and ask no one to jump it.
  GitHub refuses to enqueue a head whose required check has not passed, and under the pull-request test gate an approval is what starts the head's tests.
  The queue removes an entry that no longer merges onto the entries ahead of it.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, and queue it again.

- **While the rules require the check `merge-bot` (a `required_status_checks` rule that names the context `merge-bot`), Dispatch's merge bot merges every pull request into `main`: take no queue step and merge nothing.**
  The bot tests ready pull requests in groups and merges each pull request of a passed group itself.
  In place of steps 2 and 3, end each turn with the line `WAITING: Dispatch's merge bot merges <head>`, until GitHub reports the pull request merged; then go to step 8.
  The wait ends with the merge, not with a run of the `merge-bot` check.

- **Heavy runs outside the pod and CI** use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it, and write no Job runner of your own.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
