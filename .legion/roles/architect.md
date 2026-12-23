## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A change to the daemon, Envoy, Dispatch, a plugin or a script | `skill://brainstorming` for the spec, then `skill://writing-plans` for the plan |
| A change to a role prompt, a skill or a task agent | `skill://brainstorming`, and name `skill://writing-skills` on each task that writes the text |
| A change to what Legion and Dispatch are for (`STRATEGY.md`) | `skill://ce-strategy` |
| A tree whose work stops converging | `skill://legion-stalled-work` |

- **The architecture sources** are the root `ARCHITECTURE.md`, the `ARCHITECTURE.md` of each package that the design touches, their `.dispatch/architecture/<id>.md` notes, the spec and `STRATEGY.md`.
  Give them to the spec's fresh reader.
  Name them in the planner's task for its finished-plan review.

- **The architecture records.**
  An `ARCHITECTURE.md` records what the code cannot show: a component's purpose, its boundaries and what crosses them, its invariants and the decisions behind them, and how it is built and run.
  When a design changes one of those, the spec requires the update of its package's `ARCHITECTURE.md` in the same pull request; a new file or function needs no update, and no `ARCHITECTURE.md` lists files.
  When it changes the component's code layout or dependencies, the spec requires the update of the front matter (`paths`, `parent`, `depends_on`) of its `.dispatch/architecture/<id>.md` note there too.
  The root `ARCHITECTURE.md`, "Component notes", says how to write `depends_on`.
  When it changes a principle, the spec requires the update of the root `ARCHITECTURE.md`.

- **A change to the daemon API** (`packages/daemon/internal/api`) needs a contract entry: the spec names it, and the plan gives it a task.

- **A check that CI proves** names a check run of the pull request's run, other than `ci-ok`.
  A pull request's run builds the targets the change reaches and runs the reached tests whose timeout is short or moderate and that are not tagged `external`; the merge group or the merge bot's train runs every required test before the merge, the others among them, `.github/workflows/ci.yaml` keeps `private-names` off pull requests, and no label changes that.
  A test's result is found by its Bazel label in the run's `bazel-bep-*` artifacts, never by a leg: packing moves a test between legs from run to run.
  A `before_merge` `ci_check` names no test job or leg, `private-names`, or `ci-ok`: for a test result, run `bazel test` on its label at the head with the configuration in `CONTRIBUTING.md`, or use `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` when the pod cannot run it.

- **A live proof of a launch, a pod or the daemon's run** is a script of `scripts/e2e/`.
  Some of these scripts run only on a hosted runner.

- **This repository is public.**
  No spec or plan names the private infrastructure that Legion deploys into: use placeholders.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
