## In cybermonklabs/legion

- **The architecture sources** are the component notes in `.dispatch/architecture/<id>.md`, The Spec and `STRATEGY.md`. Give them to `oracle` for its review of a spec or a plan.
- **A check that CI proves.** `CONTRIBUTING.md` and `.github/ci-notes/ci.md`, "Which lane a job runs in: the pull request or the merge queue", say which job runs a suite, and in which lane. A slow suite runs on a pull request only under its `lane:<output>` label.
- **A live proof of a launch, a pod or the daemon's run** is a script of `scripts/e2e/`. `scripts/e2e/README.md` says how each runs, and which ones run only on a hosted runner.
- **A base merge across a structural move** follows `tools/moves/README.md`, "Carry a branch across the moves".
