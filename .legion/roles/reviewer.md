## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any change | Use `skill://requesting-code-review` to prepare each review subagent's brief. |
| A change to a role prompt, a skill or a task agent definition (such as a file in `packages/pi-legion/agents/`) | `skill://writing-skills` |

- **CI lanes.** A pull request builds affected targets. Its selected tests have short or moderate timeouts and no `external` tag. See `docs/testing/running-tests-with-bazel.md` for selection and exclusions. The merge group or merge bot train runs all required tests, including required tests the pull request skips. `.github/workflows/ci.yaml` keeps its `private-names` job off pull requests. Labels do not move tests between lanes or enable that job on pull requests. `merge-window:held` pauses pull request builds and tests.
  - Find a test's result by its Bazel label in the run's `bazel-bep-*` artifacts. Packing moves tests between legs across runs.
  - In Dispatch Verification, a `before_merge` `ci_check` names neither a test job nor a test leg such as `test-arm64 (3)`. It also names neither `private-names` nor `ci-ok`.
  - A Dispatch Verification check that needs an individual test result runs `bazel test` on its Bazel label at the commit under review. Use the [pod bounds](../../docs/testing/running-tests-with-bazel.md#bazel-in-a-legion-pod). If the pod cannot run the test, use `legion-remote-test.sh`.
  - Report a smaller finding if the change adds a slow suite to pull request CI. Also report a smaller finding for a job that runs the same tests twice on one tree with the same inputs.

- **Heavy runs outside the pod and CI.** Use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit. Read `legion-remote-test.md` beside it. Use that runner rather than writing a Job runner.

- **Architecture records.** `ARCHITECTURE.md` records what the code cannot show: the component's purpose, boundaries and what crosses them, invariants, decisions behind them, and how to build and run it.
  - A change to any of those updates the package's `ARCHITECTURE.md` in the same pull request.
  - If code layout or dependencies change, update the affected `paths`, `parent` and `depends_on` fields in the component's `.dispatch/architecture/<id>.md` note. The package's `ARCHITECTURE.md` links to its component notes.
  - Report a missing update. Delete new file inventories or lines that restate the code under the role's neutral-cleanup rules.

- **Daemon API changes** add one contract entry and edit no contract number. See `CONTRIBUTING.md` for the entry and its fixture.

- **Changelog fragments.** Each changed package that `.github/changelog-packages` lists needs a fragment in its `.changes/unreleased/` directory. The change edits no `CHANGELOG.md`.

- **Public repository.** Report any name of private infrastructure that Legion deploys into if it appears in a file, path or commit.
