## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any change | `skill://requesting-code-review` for each review subagent |
| A change to a role prompt, a skill or a task agent | `skill://writing-skills` |

- **CI lanes.**
  `.github/ci/pull-request-held-back.json` lists the held-back jobs, and `.github/workflows/ci.yaml` also keeps `worker-image` and `private-names` off pull requests; no label changes that.
  A `before_merge` `ci_check` names none of the jobs or legs it lists, nor `worker-image` or `private-names`.
  A change that puts a slow suite on the pull request is a smaller finding.
  So is a job that runs the same tests twice on one tree.

- **Heavy runs outside the pod and CI** use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it, and write no Job runner of your own.

- **The architecture records.**
  An `ARCHITECTURE.md` records what the code cannot show: a component's purpose, its boundaries and what crosses them, its invariants and the decisions behind them, and how it is built and run.
  A change to one of those updates its package's `ARCHITECTURE.md` in the same pull request, and a change to the code layout or dependencies also updates the front matter (`paths`, `parent`, `depends_on`) of its `.dispatch/architecture/<id>.md` note.
  A missing update is a finding, and so is a line that lists a file or restates what code does.

- **A change to the daemon API** adds one contract entry and edits no contract number.

- **A changelog fragment** goes to each changed package that `.github/changelog-packages` lists, and no `CHANGELOG.md` is edited.

- **No test of a prompt's words.**
  A test that compares the words of a role prompt, a skill or a task agent is a circular test.
  A change that grows a composed role text raises its ceiling in the size test of `packages/daemon/internal/prompts`, in the same change.

- **This repository is public.**
  A name of the private infrastructure that Legion deploys into, in a file, a path or a commit, is a finding.
