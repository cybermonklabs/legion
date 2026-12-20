## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A merge group or a required check that fails | `skill://systematic-debugging` |

- **`main` takes squash merges through GitHub's merge queue.**
  The pull request's title becomes the commit's subject.

- **Enqueue a pull request labelled `priority` once it is approved and its head's required `ci-ok` check has passed, without GitHub's jump option (`jump: true` on `enqueuePullRequest`).**
  GitHub refuses to enqueue a head whose required check has not passed, and under the pull-request test gate an approval is what starts the head's tests.
  Then ask the owner's proxy, the agent that acts for the repository's owner, to jump it: `envoy_publish` the pull request's URL and head on the topic `notifications.role._.owner-proxy`.
  The message is a request, not a jump: the proxy decides by its own rule.
  When the publish answers that no live session holds the role, leave the pull request enqueued without the jump and do nothing more.
  Only the proxy jumps a pull request, and only for P0 work, for an outage, or within a minute after a rebuild (a group ahead fails or its entry leaves, when the groups behind restart anyway), because each jump cancels and rebuilds every merge group behind it.
  The queue removes an entry that no longer merges onto the entries ahead of it.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, and queue it again.

- **Heavy runs outside the pod and CI** use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it, and write no Job runner of your own.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
