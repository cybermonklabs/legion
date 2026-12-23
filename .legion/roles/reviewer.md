## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any change | `skill://requesting-code-review` for each review subagent |
| A change to a role prompt, a skill or a task agent | `skill://writing-skills` |

- **CI lanes.** A pull request run builds the targets the change reaches. It runs the reached tests with short or moderate timeouts and no `external` tag. The merge group or merge bot train runs every required test before merge, including the rest. `.github/workflows/ci.yaml` keeps `private-names` off pull requests regardless of labels.
  - Find a test's result by its Bazel label in the run's `bazel-bep-*` artifacts. Packing moves tests between legs across runs.
  - A `before_merge` `ci_check` names no test job or leg, such as `test-arm64 (3)`. It also names neither `private-names` nor `ci-ok`.
  - If a check needs a test's result, run `bazel test` on its label at the head with the [pod bounds](../../docs/testing/running-tests-with-bazel.md#bazel-in-a-legion-pod). Use `legion-remote-test.sh` if the pod cannot run that test.
  - Report a slow suite on the pull request or a job that runs the same tests twice on one tree as a smaller finding.

- **Heavy runs outside the pod and CI.** Use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit. Read `legion-remote-test.md` beside it. Use that runner rather than writing a Job runner.

- **Architecture records.** `ARCHITECTURE.md` records what the code cannot show: the component's purpose, boundaries and what crosses them, invariants, decisions behind them, and how to build and run it.
  - A change to any of those updates the package's `ARCHITECTURE.md` in the same pull request.
  - A change to code layout or dependencies also updates `paths`, `parent` and `depends_on` in the front matter of the package's `.dispatch/architecture/<id>.md` note.
  - Report a missing update. Delete any new line that lists a file or restates what the code does, as your role directs.

- **Daemon API changes** add one contract entry and leave contract numbers unchanged.

- **Changelog fragments.** Each changed package that `.github/changelog-packages` lists needs a fragment. The change edits no `CHANGELOG.md`.

- **No test of a prompt's words.**
  Tests that compare the words of a role prompt, a skill or a task agent are circular.

- **Public repository.** Report any name of private infrastructure that Legion deploys into if it appears in a file, path or commit.
