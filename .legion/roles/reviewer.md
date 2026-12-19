## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any change | `skill://requesting-code-review` for each review subagent |
| A change to a role prompt, a skill or a task agent | `skill://writing-skills` |

- **CI lanes.**
  A pull request's run starts no test, and `.github/workflows/ci.yaml` keeps `private-names` off pull requests; the merge group or the merge bot's train runs every test that the change reaches before the merge, and no label changes that.
  A test's result is found by its Bazel label in the run's `bazel-bep-*` artifacts, never by a leg: packing moves a test between legs from run to run.
  So a `before_merge` `ci_check` names no test job or leg, such as `test-arm64 (3)`, nor `private-names` or `ci-ok`: a check that needs a test's result runs `bazel test` on its label at the head, in the pod or, where the pod cannot run it, through `legion-remote-test.sh`.
  A change that makes a pull request's run start a test is a finding.
  A job that runs the same tests twice on one tree is a smaller finding.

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

- **This repository is public.**
  A name of the private infrastructure that Legion deploys into, in a file, a path or a commit, is a finding.
