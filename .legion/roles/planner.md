## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any change | `skill://legion-fast-feedback` for each task's loop, then `skill://writing-plans`, and `skill://legion-plan-review` for the finished plan and for each later version that changes a task's steps or scope, which its reviewers read only as that change |
| A change to a role prompt, a skill or a task agent | name `skill://writing-skills` on each task that writes the text |

- **The component map** is the root `ARCHITECTURE.md`, the `ARCHITECTURE.md` of each package that the plan touches, and their `.dispatch/architecture/<id>.md` notes.
  Name the owning component of each new responsibility from them.

- **The architecture records.**
  An `ARCHITECTURE.md` records what the code cannot show: a component's purpose, its boundaries and what crosses them, its invariants and the decisions behind them, and how it is built and run.
  When a task alters one of those, the same task updates its package's `ARCHITECTURE.md`; a task that only adds a file or function updates none.
  When it changes the component's code layout or dependencies, the same task updates the front matter (`paths`, `parent`, `depends_on`) of its `.dispatch/architecture/<id>.md` note.

- **A change to the daemon API** has a task that adds a contract entry: `bash scripts/daemon-contract-entry.sh <slug>`, then `go test ./internal/api -update` in `packages/daemon`.
  It edits no contract number.

- **Each task's fast loop** is a targeted command, such as `go -C packages/daemon test ./internal/<package> -run '^TestName$'` or `(cd packages/<package> && bun test <file> -t '<test name>')`.

- **A change to a launch, a pod or the daemon's run** names the live proof of `scripts/e2e/` as the task's full check.

- **CI lanes.**
  A pull request's run builds the targets the change reaches and runs the reached tests whose timeout is short or moderate and that are not tagged `external`; the merge group or the merge bot's train runs every required test before the merge, the others among them, and no label changes that.
  A step that needs a test's result runs `bazel test` on its label with its configuration, as `CONTRIBUTING.md` says, at the head.
  Use the [pod bounds](../../docs/testing/running-tests-with-bazel.md#bazel-in-a-legion-pod), or use the deployment's `legion/remote-test/legion-remote-test.sh` if the pod cannot run it.

- **A changelog fragment** goes to each changed package that `.github/changelog-packages` lists.
