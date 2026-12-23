## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Daemon, Envoy, Dispatch, plugin or script change | `skill://brainstorming` for the spec, then `skill://writing-plans` for the plan |
| Role prompt, skill or task agent change | Use `skill://brainstorming`. Name `skill://writing-skills` on each task that writes the text. |
| Strategy change (what Legion and Dispatch are for in `STRATEGY.md`) | `skill://ce-strategy` |
| Issue tree whose work stops converging | `skill://legion-stalled-work` |

- **Architecture sources:** The spec, `STRATEGY.md`, the root `ARCHITECTURE.md`, and each affected package's `ARCHITECTURE.md` and `.dispatch/architecture/<id>.md` notes.
  Give them to the spec's fresh reader.
  Name them in the planner's task for its finished-plan review.

- **Architecture records:** An `ARCHITECTURE.md` documents what code cannot show: purpose, boundaries and what crosses them, invariants and the decisions behind them, and how to build and run the component.
  - If the design changes any of these, require the same pull request to update the package's `ARCHITECTURE.md`. Put the requirement in the spec. A new file or function alone needs no update. Keep file lists out of `ARCHITECTURE.md`.
  - If the design changes code layout or dependencies, the spec also requires a `.dispatch/architecture/<id>.md` update in that pull request. The update covers its front matter (`paths`, `parent`, `depends_on`).
  - If the design changes a principle, require the root `ARCHITECTURE.md` update in the spec.

- **Daemon API change** (`packages/daemon/internal/api`): Name the contract entry in the spec. Give it a task in the plan.

- **CI evidence:** For a check that CI proves, name a pull request check run other than `ci-ok`. In a `before_merge` `ci_check`, also exclude test jobs and legs (for example, `test-arm64 (3)`) and `private-names`.
  - Pull request CI builds the targets the change reaches. It runs reached tests with short or moderate timeouts that lack the `external` tag. The merge group or merge bot's train runs every required test before merging. No label changes this split. `.github/workflows/ci.yaml` keeps `private-names` off pull requests.
  - Find a test result by Bazel label in the run's `bazel-bep-*` artifacts, not by leg. Packing moves tests between legs.
  - For a test's own result, set the check's `run` to `bazel test` on its label at the head. Use its configuration from `CONTRIBUTING.md`. Specify the pod, or the deployment repository's `legion/remote-test/legion-remote-test.sh` if the pod cannot run it.

- **Live proof:** Use a script in `scripts/e2e/` for live proof of a launch, a pod or the daemon's run. Some scripts run only on a hosted runner.

- **Public repository:** Use placeholders for private deployment infrastructure in specs and plans. Keep its names out of both.

- **Base merge across a structural move:** Use `legion-carry` (`tools/moves/`).
