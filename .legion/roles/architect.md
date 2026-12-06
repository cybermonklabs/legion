## In cybermonklabs/legion

- **The architecture sources** are the root `ARCHITECTURE.md`, each affected package's `ARCHITECTURE.md`, their `.dispatch/architecture/<id>.md` notes, The Spec and `STRATEGY.md`.
  Give these sources to the fresh reader of a spec and to `plan-reviewer` for a plan.
  When a design changes architecture or a principle, require the affected `ARCHITECTURE.md` update in the spec.

- **The architecture records.**
  When a component's responsibilities or dependencies change, update its package's `ARCHITECTURE.md` and `.dispatch/architecture/<id>.md` note.
  Make both updates in the same pull request.

- **The guides of this repository.**
  `AGENTS.md` lists the guides and the packages that have their own `AGENTS.md`.
  `CONTRIBUTING.md` holds the pull request process.
  `docs/testing.md` holds the rules of its tests.

- **A check that CI proves.**
  `CONTRIBUTING.md` says which job runs a suite, and in which lane.
  `.github/ci-notes/ci.md`, "Which lane a job runs in: the pull request or the merge queue", gives each job's lane.
  A slow suite runs on a pull request only under its `lane:<output>` label.

- **A live proof of a launch, a pod or the daemon's run** is a script of `scripts/e2e/`.
  `scripts/e2e/README.md` says how each runs, and which ones run only on a hosted runner.

- **A base merge across a structural move** follows `tools/moves/README.md`, "Carry a branch across the moves".
