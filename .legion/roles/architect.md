## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A change to the daemon, Envoy, Dispatch, a plugin or a script | `skill://brainstorming` for the spec, then `skill://writing-plans` for the plan |
| A change to a role prompt, a skill or a task agent | `skill://brainstorming`, and name `skill://writing-skills` on each task that writes the text |
| A change to what Legion and Dispatch are for (`STRATEGY.md`) | `skill://ce-strategy` |
| A tree whose work stops converging | `skill://legion-stalled-work` |
| An acceptance | `skill://legion-pr-state` |

- **The architecture sources** are the root `ARCHITECTURE.md`, the `ARCHITECTURE.md` of each package that the design touches, their `.dispatch/architecture/<id>.md` notes, the spec and `STRATEGY.md`.
  Give them to the spec's fresh reader.
  Name them in the planner's task for its finished-plan review.

- **The architecture records.**
  When a design changes a component's responsibilities or dependencies, the spec requires the update of its package's `ARCHITECTURE.md` in the same pull request.
  When it changes the component's code layout or dependencies, the spec requires the update of the front matter (`paths`, `parent`, `depends_on`) of its `.dispatch/architecture/<id>.md` note there too.
  When it changes a principle, the spec requires the update of the root `ARCHITECTURE.md`.

- **A change to the daemon API** (`packages/daemon/internal/api`) needs a contract entry: the spec names it, and the plan gives it a task.

- **A check that CI proves** names the CI job that runs it.
  A pull request runs the fast checks, and the merge queue runs a slow suite when the queue's generator selects it.
  A slow suite runs on a pull request only under its `lane:<output>` label.

- **The merge bot on `main`.**
  Make the pull request ready at its current head: an approval stands, `ci-ok` and required checks other than `merge-bot` pass, and its issue acceptance and applicable before-merge checks pass.
  Dispatch's merge bot groups, tests and enters it.
  Do not enter, remove or re-enter it in the queue, or send a `STACKED` or `READY` line to the merge train.
  Wait for GitHub to report its merge.
  This replaces the shared prompt's queue and deployment routes for `main` (INFRA-7964).

- **A live proof of a launch, a pod or the daemon's run** is a script of `scripts/e2e/`.
  Some of these scripts run only on a hosted runner.

- **This repository is public.**
  No spec or plan names the private infrastructure that Legion deploys into: use placeholders.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
