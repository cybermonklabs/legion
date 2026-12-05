## In cybermonklabs/legion

- **The component map** is `.dispatch/architecture/<id>.md`, one note for each component. Name the owning component of each new responsibility from these notes. A task that adds a dependency also adds it to its component's note.
- **The guides of this repository.** `AGENTS.md` lists them, with the packages that have their own `AGENTS.md`. `docs/testing.md` holds the rules of its tests. `scripts/e2e/README.md` says how each live proof runs, and which ones run only on a hosted runner.
- **CI lanes.** A step that needs a slow suite on the pull request names its `lane:<output>` label. `CONTRIBUTING.md` and `.github/ci-notes/ci.md`, "Which lane a job runs in: the pull request or the merge queue", say which suite runs where.
