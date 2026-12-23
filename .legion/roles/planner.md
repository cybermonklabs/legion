## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any change | Use `skill://legion-fast-feedback` for each task's fast loop, then `skill://writing-plans`. Use `skill://legion-plan-review` on the finished plan and each later version that changes a task's steps or scope. Have reviewers read only the change in each later version. |
| Role prompt, skill or task agent change | Name `skill://writing-skills` on each task that writes the text. |

- **Component map:** Use the root `ARCHITECTURE.md`, each affected package's `ARCHITECTURE.md` and their `.dispatch/architecture/<id>.md` notes to name the component that owns each new responsibility.

- **Architecture records:** An `ARCHITECTURE.md` documents what code cannot show: purpose, boundaries and what crosses them, invariants and the decisions behind them, and how to build and run the component.
  - When a task changes any of these, use that task to update the package's `ARCHITECTURE.md`. A task that only adds a file or function needs no update.
  - When a task changes code layout or dependencies, use that task to update the `.dispatch/architecture/<id>.md` note's front matter (`paths`, `parent`, `depends_on`).

- **Daemon API change:** Plan a task to add the contract entry. Give it `bash scripts/daemon-contract-entry.sh <slug>`, then `go test ./internal/api -update` in `packages/daemon`. Leave contract numbers unchanged.

- **Fast loop:** Give each task a targeted command, such as `go -C packages/daemon test ./internal/<package> -run '^TestName$'` or `(cd packages/<package> && bun test <file> -t '<test name>')`.

- **Live proof:** For a change to a launch, a pod or the daemon's run, name the live proof from `scripts/e2e/` as the task's full check.

- **CI lanes:** Pull request CI builds the targets the change reaches. It runs reached tests with short or moderate timeouts that lack the `external` tag. The merge group or merge bot's train runs every required test before merging. No label changes this split.
  For a step that needs a test result, run `bazel test` on its label at the head. Use its configuration from `CONTRIBUTING.md`.
  Use the [pod bounds](../../docs/testing/running-tests-with-bazel.md#bazel-in-a-legion-pod). If the pod cannot run the test, use the deployment's `legion/remote-test/legion-remote-test.sh`.

- **Changelog fragment:** Plan one for each changed package that `.github/changelog-packages` lists.
