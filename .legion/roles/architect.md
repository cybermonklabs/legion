## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Daemon, Envoy, Dispatch, plugin or script change | `skill://brainstorming` for the spec, then `skill://writing-plans` for the plan |
| Role prompt, skill or task agent file change (`packages/pi-legion/agents/` for task agents) | Use `skill://brainstorming`. Name `skill://writing-skills` on each task that writes the text. |

- **Architecture sources:** Before designing, read the affected `.dispatch/architecture/<id>.md` notes named or linked in the root and affected components' `ARCHITECTURE.md` files.
  Give the spec, those notes, `STRATEGY.md` and the root and affected components' `ARCHITECTURE.md` files to the spec's fresh reader.
  List these sources in the planner's assignment as inputs for the planner's review of the finished plan.

- **Architecture records:** An `ARCHITECTURE.md` documents what code cannot show: purpose, boundaries and what crosses them, invariants and the decisions behind them, and how to build and run the component.
  - If the design changes any of these, require the same pull request to update the package's `ARCHITECTURE.md`. Put the requirement in the spec.
  - If the design changes a component's code layout or dependencies, require a `.dispatch/architecture/<id>.md` update in the spec.
    The same pull request updates the affected front matter fields (`paths`, `parent`, `depends_on`).
    The root `ARCHITECTURE.md`, "Component notes", says how to write `depends_on`.
  - If the design changes the repository's design principles, require an update to the root `ARCHITECTURE.md` in the spec.

- **Daemon API change** (`packages/daemon/internal/api`): Name the required contract entry by ID in the spec (`CONTRIBUTING.md`). Give it a task in the plan.

- **CI evidence:** When CI proves a check, set `ci_check` to the pull request check's name, not its run ID. Exclude `ci-ok`.
  When the CI check has `when="before_merge"`, also exclude test jobs and test legs (for example, `test-arm64 (3)`).
  - A pull request's run builds selected affected targets without the `manual` tag but runs only the `small` tests among them, so a green run is not evidence that medium or larger tests passed. No pull request label changes these filters.
  - Find a test result by Bazel label in the run's `bazel-bep-*` artifacts, not by leg.
  - For a test's own result, set `run` in the Verification check to `bazel test` on its label at the pull request head.
    Use the configuration from `CONTRIBUTING.md`. Specify execution in the issue pod.
    If the pod cannot run the test, specify `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with its full pushed commit ID and Bazel label.

- **Live proof:** Use a `scripts/e2e/` script that exercises the launch, pod or daemon behavior.
  See its requirements in `scripts/e2e/docs/`.

- **Public repository:** Use placeholders for private deployment infrastructure in specs and plans.

- **A merge of `main` into an approved pull request.** This repository dismisses no review on push, and the merge train accepts an approval of an earlier head.
  Read `reviewDecision` at the new head. If GitHub requires a fresh approval, or the earlier approval does not cover all of the pull request's own changes, use the ordinary review procedure at that head and include the resolution in that review.
  Otherwise, ask for no new approval. A clean merge needs no separate review.
  On the train route, if someone resolved a conflict by hand, ask the reviewer for a separate review of the resolution at the exact merge head: with a review task at that head, with `assign_review` where this session provides it, or with exact-head posting instructions for a `gh api` review with `commit_id`. For that separate review, authorize `COMMENT` or `REQUEST_CHANGES` in approval mode. In comment mode, authorize `COMMENT`, and have the reviewer report a defect so that you can hold the head.
  On that route, accept the head after the resolution passes and the other acceptance checks pass. Return a faulty resolution for repair.
  On the merge bot's route, give the reviewer a join by hand that changes program code in a way that its author is not sure of, for review beside the landing; have what the review finds repaired after the landing.

- **Base merge across a structural move:** Use `legion-carry` (see the README in `tools/moves/`).
