## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any pull request | `skill://legion-pr-state` |

- **`main` takes squash merges through GitHub's merge queue.**
  The pull request's title becomes the commit's subject.

- **Enqueue a pull request labelled `priority` as soon as it is approved, without GitHub's jump option (`jump: true` on `enqueuePullRequest`).**
  Then find the owner's proxy, the agent that acts for the repository's owner, with `envoy_sessions` (title `owner proxy`), and ask it with `envoy_send` to jump the pull request to the front of the queue, naming the pull request's URL and head.
  Only the proxy jumps a pull request, and only at a rebuild (within a minute after a group ahead fails or its entry leaves) or for P0 work, because each jump cancels and rebuilds every merge group behind it.
  The queue removes an entry that no longer merges onto the entries ahead of it.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, and queue it again.

- **Heavy runs outside the pod and CI** use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it, and write no Job runner of your own.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
