## In cybermonklabs/legion

- **The component map** is the root `ARCHITECTURE.md`, the `ARCHITECTURE.md` of each package, and the component notes in `.dispatch/architecture/<id>.md` that they link. Name the owning component of each new responsibility from these files. A task that changes what a component holds or depends on updates that package's `ARCHITECTURE.md` and the component's note in the same pull request.
- **The guides of this repository.** `AGENTS.md` lists them, with the packages that have their own `AGENTS.md`. `docs/testing.md` holds the rules of its tests. `scripts/e2e/README.md` says how each live proof runs, and which ones run only on a hosted runner.
- **CI lanes.** A step that needs a slow suite on the pull request names its `lane:<output>` label. `CONTRIBUTING.md` and `.github/ci-notes/ci.md`, "Which lane a job runs in: the pull request or the merge queue", say which suite runs where.
