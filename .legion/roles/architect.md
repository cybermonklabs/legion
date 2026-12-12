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
  A pull request runs every job that its change reaches, except a job that `.github/ci/pull-request-held-back.json` holds.
  A hold stands only while an open issue makes its job fast.
  The pull request that closes that issue removes the hold.
  The merge queue runs each held job that the change reaches.
  Name a held job in a `ci_check` only when its proof is needed before the queue.

- **A live proof of a launch, a pod or the daemon's run** is a script of `scripts/e2e/`.
  Some of these scripts run only on a hosted runner.

- **This repository is public.**
  No spec or plan names the private infrastructure that Legion deploys into: use placeholders.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
