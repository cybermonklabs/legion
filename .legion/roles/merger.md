## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any pull request | `skill://legion-pr-state` |

- **`main` takes squash merges through GitHub's merge queue.**
  The pull request's title becomes the commit's subject.

- **Put a pull request labelled `priority` in the merge queue as soon as it is approved, ahead of any other pull request waiting to enter; the queue merges entries in the order they entered.**
  The `targets` step "Check this pull request against every queued priority pull request" fails a pull request that would conflict with a queued priority pull request: wait for it to merge.
  Read that step's log and the `targets` and `ci-ok` results; there is no separate conflict check run.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict.

- **Heavy runs outside the pod and CI** use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it, and write no Job runner of your own.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
