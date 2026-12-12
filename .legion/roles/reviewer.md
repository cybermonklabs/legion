## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any change | `skill://requesting-code-review` for each review subagent |
| A change to a role prompt, a skill or a task agent | `skill://writing-skills` |

- **Held jobs.**
  A pull request runs every job that its change reaches, except a job that `.github/ci/pull-request-held-back.json` holds.
  A hold stands only while an open issue makes its job fast.
  The pull request that closes that issue removes the hold.
  The merge queue runs each held job that the change reaches.
  A change that runs a held job on a pull request is a smaller finding.
  So is a job that runs the same tests twice on one tree.

- **Heavy runs outside the pod and CI** use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it, and write no Job runner of your own.

- **The architecture records.**
  A change to a component's responsibilities or dependencies updates its package's `ARCHITECTURE.md` in the same pull request.
  A change to its code layout or dependencies also updates the front matter (`paths`, `parent`, `depends_on`) of its `.dispatch/architecture/<id>.md` note.
  A missing update is a finding.

- **A change to the daemon API** adds one contract entry and edits no contract number.

- **A changelog fragment** goes to each changed package that `.github/changelog-packages` lists, and no `CHANGELOG.md` is edited.

- **No test of a prompt's words.**
  A test that compares the words of a role prompt, a skill or a task agent is a circular test.
  A change that grows a composed role text raises its ceiling in the size test of `packages/daemon/internal/prompts`, in the same change.

- **This repository is public.**
  A name of the private infrastructure that Legion deploys into, in a file, a path or a commit, is a finding.
