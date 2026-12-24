## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any change | `skill://requesting-code-review` for each review subagent |
| A change to a role prompt, a skill or a task agent | `skill://writing-skills` |

- **CI lanes.**
  A pull request's run builds the targets the change reaches and runs the reached tests whose timeout is short or moderate and that are not tagged `external`; the merge group or the merge bot's train runs every required test before the merge, the others among them, `.github/workflows/ci.yaml` keeps `private-names` off pull requests, and no label changes that.
  A test's result is found by its Bazel label in the run's `bazel-bep-*` artifacts, never by a leg: packing moves a test between legs from run to run.
  A `before_merge` `ci_check` names no test job or leg, `private-names`, or `ci-ok`: for a test result, run `bazel test` on its label at the head or use `"$LEGION_REMOTE_TEST"` when the pod cannot run it.
  A change that puts a slow suite on the pull request is a smaller finding.
  So is a job that runs the same tests twice on one tree.

- **Heavy runs outside the pod and CI:** Run `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.
  Use `"$LEGION_REMOTE_TEST" --help` for other modes instead of writing a Job runner.

- **The architecture records.**
  An `ARCHITECTURE.md` records what the code cannot show: a component's purpose, its boundaries and what crosses them, its invariants and the decisions behind them, and how it is built and run.
  A change to one of those updates its package's `ARCHITECTURE.md` in the same pull request, and a change to the code layout or dependencies also updates the front matter (`paths`, `parent`, `depends_on`) of its `.dispatch/architecture/<id>.md` note.
  The root `ARCHITECTURE.md`, "Component notes", says how to write `depends_on`.
  A missing update is a finding, and so is a line that lists a file or restates what code does.

- **A change to the daemon API** adds one contract entry and edits no contract number.

- **A changelog fragment** goes to each changed package that `.github/changelog-packages` lists, and no `CHANGELOG.md` is edited.

- **No test of a prompt's words.**
  A test that compares the words of a role prompt, a skill or a task agent is a circular test.

- **This repository is public.**
  A name of the private infrastructure that Legion deploys into, in a file, a path or a commit, is a finding.
