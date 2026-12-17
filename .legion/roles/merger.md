## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any pull request | `skill://legion-pr-state` |

- **`main` takes squash merges through GitHub's merge queue.**
  The pull request's title becomes the commit's subject.

- **Enqueue a pull request labelled `priority` as soon as it is approved and the run that approval starts has tested its head green, with GitHub's jump option (`enqueuePullRequest` with `jump: true`), which puts it at the front of the queue and rebuilds every merge group in progress; it needs the "Jump to the front of the queue" permission (`jump_merge_queue`).**
  If GitHub refuses the jump, enqueue it without the option and ask someone with that permission to move it to the front.
  The queue removes an entry that no longer merges onto the entries ahead of it.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, and queue it again.

- **Heavy runs outside the pod and CI** use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it, and write no Job runner of your own.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
