## In cybermonklabs/legion

- **The component map** is the root `ARCHITECTURE.md`, each affected package's `ARCHITECTURE.md`, and their `.dispatch/architecture/<id>.md` notes.
  Name the owning component of each new responsibility from these files.
  When a component's responsibilities or dependencies change, update its package's `ARCHITECTURE.md` and `.dispatch/architecture/<id>.md` note.
  Make both updates in the same pull request.

- **The guides of this repository.**
  `AGENTS.md` lists them, with the packages that have their own `AGENTS.md`.
  `docs/testing.md` holds the rules of its tests.
  `scripts/e2e/README.md` says how each live proof runs, and which ones run only on a hosted runner.

- **CI lanes.**
  A step that needs a slow suite on the pull request names its `lane:<output>` label.
  `CONTRIBUTING.md` and `.github/ci-notes/ci.md`, "Which lane a job runs in: the pull request or the merge queue", say which suite runs where.
