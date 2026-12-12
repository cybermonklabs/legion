## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any change | `skill://legion-fast-feedback` for each task's loop, then `skill://writing-plans`, and `skill://legion-plan-review` for each version |
| A change to a role prompt, a skill or a task agent | name `skill://writing-skills` on each task that writes the text |

- **The component map** is the root `ARCHITECTURE.md`, the `ARCHITECTURE.md` of each package that the plan touches, and their `.dispatch/architecture/<id>.md` notes.
  Name the owning component of each new responsibility from them.

- **The architecture records.**
  When a task changes a component's responsibilities or dependencies, the same task updates its package's `ARCHITECTURE.md`.
  When it changes the component's code layout or dependencies, the same task updates the front matter (`paths`, `parent`, `depends_on`) of its `.dispatch/architecture/<id>.md` note.

- **A change to the daemon API** has a task that adds a contract entry: `bash scripts/daemon-contract-entry.sh <slug>`, then `go test ./internal/api -update` in `packages/daemon`.
  It edits no contract number.

- **Each task's fast loop** is a targeted command, such as `go -C packages/daemon test ./internal/<package> -run '^TestName$'` or `(cd packages/<package> && bun test <file> -t '<test name>')`.

- **A change to a launch, a pod or the daemon's run** names the live proof of `scripts/e2e/` as the task's full check.

- **Held jobs.**
  A pull request runs every job that its change reaches, except a job that `.github/ci/pull-request-held-back.json` holds.
  A hold stands only while an open issue makes its job fast.
  The pull request that closes that issue removes the hold.
  The merge queue runs each held job that the change reaches.
  A step that needs a held job's result before the queue names the run of that one job.
  Otherwise the merge queue's run of that job is the step's proof.

- **A changelog fragment** goes to each changed package that `.github/changelog-packages` lists.
