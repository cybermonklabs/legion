## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A merge group or a required check that fails | `skill://systematic-debugging` |
| Any pull request | `skill://verification-before-completion` before you report its merge or push a base merge into it |

- For a pull request to this repository's `main`, read the applied rules with `legion gh api --paginate repos/cybermonklabs/legion/rules/branches/main`.
  Confirm that they require `merge-bot`, then use your role's train steps.
  If you cannot confirm the rule, tell the architect what the read returned. Do not merge or enqueue into `main`.

- **Heavy runs outside the pod and CI** use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it, and write no Job runner of your own.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
