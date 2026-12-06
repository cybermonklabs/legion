## In cybermonklabs/legion

- **The guides of this repository.**
  `AGENTS.md` lists the guides and the packages that have their own `AGENTS.md`.
  `CONTRIBUTING.md` holds the pull request process: the title, the CI labels, changelog fragments, the daemon API's contract entries and `bun.lock` after a merge.
  `README.md` has the commands that build and test each package.

- **Your own checks before the push.**
  Run the targeted tests of each package that the change touches, as `README.md` and that package's `AGENTS.md` give them.
  Once this repository has a pre-push command, run its targeted checks before each push.
  Write and change tests as `docs/testing.md` says.
  Prove a change to a launch, a pod or the daemon's run with a live proof of `scripts/e2e/`.
  Its `README.md` says how each proof runs, and which ones run only on a hosted runner.
  Finish each fix batch completely before pushing it.

- **Pull request records.**
  Preserve explicit `Replaces #N` records on replacing pull requests, `Superseded by #N` on replaced ones, and `Control:` records on control pull requests.

- **CI lanes.**
  A pull request runs the fast checks.
  The merge queue runs the jobs that its generator selects, fast checks included.
  It runs them on the tree that the change lands as, which differs from the head.
  A slow suite runs on a pull request only under its `lane:<output>` label.
  `CONTRIBUTING.md`, "Pull requests and merging", and `.github/ci-notes/ci.md`, "Which lane a job runs in: the pull request or the merge queue", say which suite runs where.
  Add a `lane:<output>` label only for a need that the pull request's body names, as `CONTRIBUTING.md` says.

- **No test of a prompt's words.**
  No test compares the words of a role prompt, a skill or a task agent.
  The size test of `packages/daemon/internal/prompts` reads sizes only.
  A change that grows a composed role text raises its ceiling there, in the same change.

- **A test that fails only in the pod.**
  The pod runs on gVisor.
  `docs/testing.md` names the differences that this repository's tests meet there, such as `/proc/locks`, `SigIgn` and a file held open for writing.

- **A base merge across a structural move** follows `tools/moves/README.md`, "Carry a branch across the moves".

- **The architecture records.**
  When a component's responsibilities or dependencies change, update its package's `ARCHITECTURE.md` and `.dispatch/architecture/<id>.md` note.
  Make both updates in the same pull request.
