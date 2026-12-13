## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any pull request | `skill://legion-pr-state` |

- **`main` takes squash merges through GitHub's merge queue.**
  The pull request's title becomes the commit's subject.

  For `main`, make the current head ready: its review approves that head, `ci-ok` and its required checks other than `merge-bot` pass, and issue acceptance and applicable before-merge checks pass.
  Dispatch's merge bot groups, tests and enters ready pull requests; wait for GitHub to report the merge.
  Do not enter, remove or re-enter a queue entry, or send `STACKED` or `READY` merge-train notices (INFRA-7964).

- **A pull request labelled `priority` merges first.**
  The `priority-conflicts` check fails another pull request that would conflict with it: wait for it to merge.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict.

- **Heavy runs outside the pod and CI** use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it, and write no Job runner of your own.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
