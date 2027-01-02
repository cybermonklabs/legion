## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any change | Use `skill://legion-fast-feedback` to plan each task's fast checks, then `skill://writing-plans`. Use `skill://legion-plan-review` on the finished plan. After a pass, review again only if task steps or scope change. |
| Role prompt, skill or task agent change (such as `packages/pi-legion/agents/plan-reviewer.md`) | Name `skill://writing-skills` on each task that writes the text. |

- **Component map:** Read the root `ARCHITECTURE.md` and each affected package's `ARCHITECTURE.md`. The package guides link their `.dispatch/architecture/<id>.md` notes. Use these sources to name the component that owns each new responsibility.

- **Architecture records:** An `ARCHITECTURE.md` documents what code cannot show: purpose, boundaries and what crosses them, invariants and the decisions behind them, and how to build and run the component.
  - When a task changes any of these, use that task to update the package's `ARCHITECTURE.md`.
  - When a task changes a component's code layout or dependencies, update its `.dispatch/architecture/<id>.md` front matter (`paths`, `parent`, `depends_on`) in that task. The root `ARCHITECTURE.md`, "Component notes", says how to write `depends_on`.

- **Daemon API change:** Include a task that adds one contract entry. Give it `bash scripts/daemon-contract-entry.sh <slug>`, then `go test ./internal/api -update` in `packages/daemon`. Leave contract numbers unchanged.

- **Fast loop:** Give each task a targeted command, such as `go -C packages/daemon test ./internal/<package> -run '^TestName$'` or `(cd packages/<package> && bun test <file> -t '<test name>')`.

- **Live proof:** For launch, pod or daemon run changes, give the task a full check from `scripts/e2e/`. Use the script that exercises the changed behavior.

- **Reach of each task:** Before you settle the tasks, count the test targets that each task's files reach.
  To list the non-manual test targets that depend on a Go package's library, run:

  ```sh
  bazel query --output=label 'let t = kind(".*_test rule", rdeps(//..., kind(go_library, //packages/envoy/internal/dispatch/api:*))) in $t except attr(tags, "\bmanual\b", $t)'
  ```

  Substitute the package's label pattern for `//packages/envoy/internal/dispatch/api:*`.
  Count the labels only if the query exits successfully.
  A failed load leaves the result unknown.
  This lists graph dependencies, not what a workflow ran.
  When a shared package reaches thousands, its pull request's `ci` can run out of time before any test starts.
  Give that package a pull request of its own, so that the other tasks get a result.
  Weigh this against the extra merge runs that `skill://legion-plan-review` counts.

- **CI lanes:**
  On a pull request, `ci` runs the vets of the changed Go modules, the small, non-manual tests of each changed Bazel package and its medium, non-manual tests tagged `requires-userns` or `requires-docker`, and the tests of other packages that `.github/scripts/ci-required.py` selects.
  It runs no other test that the change reaches, so a green run does not show that those pass, whatever their size. No pull request label changes these filters.
  For a step that needs a test result, specify `bazel test` with the test's Bazel label and configuration from `CONTRIBUTING.md`. Specify the step's commit as the revision to test.
  If the pod cannot run the test, specify `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.

- **Changelog fragment:** Plan the fragments that `CONTRIBUTING.md` asks for.
