## In cybermonklabs/legion

- **The guides of this repository.**
  `AGENTS.md` lists them, with the packages that have their own `AGENTS.md`.
  `CONTRIBUTING.md` holds the pull request process.
  `docs/testing.md` holds the rules of its tests.
  `scripts/e2e/README.md` describes each live proof and which ones need a hosted runner.

- **CI lanes.**
  `CONTRIBUTING.md`, "Pull requests and merging", says which suite runs on the pull request and which in the merge queue.
  `.github/ci-notes/ci.md`, "Which lane a job runs in: the pull request or the merge queue", gives each job's lane.
  A change that puts a slow suite on the pull request outside its `lane:<output>` label is a smaller finding.
  So is a job that runs the same tests twice on one tree.

- **The architecture records.**
  When a component's responsibilities or dependencies change, update its package's `ARCHITECTURE.md` and `.dispatch/architecture/<id>.md` note.
  Make both updates in the same pull request.

- **No test of a prompt's words.**
  A test that compares the words of a role prompt, a skill or a task agent is a circular test.
  A change that grows a composed role text raises its ceiling in the size test of `packages/daemon/internal/prompts`, in the same change.
