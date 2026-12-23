## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Daemon, Envoy, Dispatch, plugin or script change | `skill://brainstorming` for the spec, then `skill://writing-plans` for the plan |
| Role prompt, skill or task agent file change (`packages/pi-legion/agents/` for task agents) | Use `skill://brainstorming`. Name `skill://writing-skills` on each task that writes the text. |
| Strategy change (what Legion and Dispatch are for in `STRATEGY.md`) | `skill://ce-strategy` |

- **Architecture sources:** Give the spec, `STRATEGY.md` and the root `ARCHITECTURE.md` to the spec's fresh reader.
  Include each affected package's `ARCHITECTURE.md` and the `.dispatch/architecture/<id>.md` notes it lists.
  List these sources in the planner's assignment as inputs for the planner's review of the finished plan.

- **Architecture records:** An `ARCHITECTURE.md` documents what code cannot show: purpose, boundaries and what crosses them, invariants and the decisions behind them, and how to build and run the component.
  - If the design changes any of these, require the same pull request to update the package's `ARCHITECTURE.md`. Put the requirement in the spec. A new file or function alone needs no update. Keep file lists out of `ARCHITECTURE.md`.
  - If the design changes a component's code layout or dependencies, require a `.dispatch/architecture/<id>.md` update in the spec.
    The same pull request updates the affected front matter fields (`paths`, `parent`, `depends_on`).
  - If the design changes the repository's design principles, require an update to the root `ARCHITECTURE.md` in the spec.

- **Daemon API change** (`packages/daemon/internal/api`): Name the required contract entry by ID in the spec (`CONTRIBUTING.md`). Give it a task in the plan.

- **CI evidence:** When CI proves a check, set `ci_check` to the pull request check's name, not its run ID. Exclude `ci-ok`.
  When the CI check has `when="before_merge"`, also exclude test jobs, test legs (for example, `test-arm64 (3)`) and `private-names`.
  - Pull request CI builds the affected targets it selects from the Bazel graph. It runs affected tests with short or moderate timeouts and no `external` tag.
    The merge group or merge bot's train runs all required tests before merge, including those pull request CI skips.
    Pull request labels do not move jobs or tests between these runs. `.github/workflows/ci.yaml` skips its `private-names` job on pull requests.
  - Find a test result by Bazel label in the run's `bazel-bep-*` artifacts, not by leg. Packing moves tests between legs.
  - For a test's own result, set `run` in the Verification check to `bazel test` on its label at the pull request head.
    Use the configuration from `CONTRIBUTING.md`. Specify execution in the issue pod.
    If the pod cannot run the test, specify the deployment repository's `legion/remote-test/legion-remote-test.sh`.

- **Live proof:** Use a `scripts/e2e/` script that exercises the launch, pod or daemon behavior.
  See its requirements in `scripts/e2e/docs/`. Some scripts run only on a hosted runner.

- **Public repository:** Use placeholders for private deployment infrastructure in specs and plans. Keep its names out of both.

- **Base merge across a structural move:** Use `legion-carry` (see the README in `tools/moves/`).
