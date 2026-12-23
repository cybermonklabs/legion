## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any change | Use `skill://legion-fast-feedback` to plan each task's fast checks, then `skill://writing-plans`. Use `skill://legion-plan-review` on the finished plan and on versions that add, remove or change task steps or scope. Once a reviewer passes a version, have them read only the plan changes since their pass. |
| Role prompt, skill or task agent change (such as `packages/pi-legion/agents/plan-reviewer.md`) | Name `skill://writing-skills` on each task that writes the text. |

- **Component map:** Read the root `ARCHITECTURE.md` and each affected package's `ARCHITECTURE.md`. The package guides link their `.dispatch/architecture/<id>.md` notes. Use these sources to name the component that owns each new responsibility.

- **Architecture records:** An `ARCHITECTURE.md` documents what code cannot show: purpose, boundaries and what crosses them, invariants and the decisions behind them, and how to build and run the component.
  - When a task changes any of these, use that task to update the package's `ARCHITECTURE.md`. Adding a file or function does not by itself require an update.
  - When a task changes a component's code layout or dependencies, update its `.dispatch/architecture/<id>.md` front matter (`paths`, `parent`, `depends_on`) in that task.

- **Daemon API change:** Include a task that adds one contract entry. Give it `bash scripts/daemon-contract-entry.sh <slug>`, then `go test ./internal/api -update` in `packages/daemon`. Leave contract numbers unchanged.

- **Fast loop:** Give each task a targeted command, such as `go -C packages/daemon test ./internal/<package> -run '^TestName$'` or `(cd packages/<package> && bun test <file> -t '<test name>')`.

- **Live proof:** For launch, pod or daemon run changes, give the task a full check from `scripts/e2e/`. Use the script that exercises the changed behavior.

- **CI lanes:** Pull request CI builds affected targets from the Bazel graph, as `CONTRIBUTING.md` describes. It selects affected tests with short or moderate timeouts and without the `external` tag. The merge group or merge bot's train runs every required test before merging. Pull request labels do not change which tests each lane selects.
  For a step that needs a test result, specify `bazel test` with the test's Bazel label and configuration from `CONTRIBUTING.md`. Specify the step's commit as the revision to test.
  Give the step the [pod bounds](../../docs/testing/running-tests-with-bazel.md#bazel-in-a-legion-pod). If the test cannot run in the pod's environment, specify the deployment repository's `legion/remote-test/legion-remote-test.sh` instead.

- **Changelog fragment:** Plan one for each changed package that `.github/changelog-packages` lists.
