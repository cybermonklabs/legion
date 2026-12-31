## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any change | Use `skill://requesting-code-review` to prepare each review subagent's brief. |
| A change to a role prompt, a skill or a task agent definition (such as a file in `packages/pi-legion/agents/`) | `skill://writing-skills` |

- **CI lanes.** A pull request's run builds selected affected targets without the `manual` tag but runs only the `small` tests among them, so a green run is not evidence that medium or larger tests passed. No pull request label changes these filters.
  See `docs/testing/running-tests-with-bazel.md` for selection and exclusions. The `private-names` job runs in a separate workflow. `merge-window:held` pauses pull request builds and tests.
  - Find a test's result by its Bazel label in the run's `bazel-bep-*` artifacts.
  - In Dispatch Verification, a `before_merge` `ci_check` names neither a test job nor a test leg such as `test-arm64 (3)`. It also names neither `private-names` nor `ci-ok`.
  - A Dispatch Verification check that needs an individual test result runs `bazel test` on its Bazel label at the commit under review. Use the [pod bounds](../../docs/testing/running-tests-with-bazel.md#running-tests-with-bazel). If the pod cannot run the test, use `"$LEGION_REMOTE_TEST"` as described below.
  - Report a smaller finding if the change adds a slow suite to pull request CI. Also report a smaller finding for a job that runs the same tests twice on one tree with the same inputs.

- **Before you give an approval, check the merge train's four terms.**

  1. You have read the change and have no open finding.
  2. It has no conflict with `main`.
  3. It compiles together with today's `main`: one green run of the vets of each Go module it changes (for Envoy `//packages/envoy:go_vet_linux` and `:go_vet_darwin`), or of the type check of the web code.
  4. The tests of the packages that it changes pass at this head. A test that `main` alone breaks too does not count. A new head that only merges `main` keeps the runs of point 4 for this approval, unless program code or a test was solved by hand in that merge: then the packages of those files run again. A `deps` list in a `BUILD.bazel` file is neither. A head that keeps its runs in this way merges only with a green `ci` of its own. It keeps no result of a Dispatch Verification check.

  Do not wait for `ci`, and check no selection, no whole build and no list of older heads: all of that runs beside the merge. Whoever breaks `main` repairs it at once or takes the change back. In this repository these terms replace the CI rules of step 5, "Check evidence at this head", of the shared reviewer role: a failed, queued or running `ci` job blocks no approval and needs no declared wait.

- **A merge of `main` into an approved pull request.** For this review, use these instructions in place of step 11 of the shared reviewer role, "approve a base merge when the merger asks". This repository dismisses no review on push, so GitHub can still count an earlier approval at the new head.

  1. Read `reviewDecision` at the new head: `gh pr view <number> -R cybermonklabs/legion --json reviewDecision,headRefOid`.
  2. Read the merge with `git show --remerge-diff <merge>`. Compare the pull request's own changes with the changes that the earlier approval covered. A resolution that only combines the approved changes with the changes from `main` adds no new pull request change. This includes conflicting lines that were rewritten by hand. Treat edits beyond that combination as changes to the pull request, also edits to tests or documentation.
  3. Use the first case that applies:
     - If the merge introduces a defect, or loses required work from either parent, post `REQUEST_CHANGES`.
     - If GitHub reports `APPROVED` and the earlier approval covers all of the pull request's own changes, post one `COMMENT` review that names the merge you read. Do not post a new `APPROVE`. The standing approval covers the earlier work.
     - Otherwise, apply the ordinary approval checks at the current head and post the result.

  Post the selected event at the exact head that you read. With the `legion` tool's `submit_review`, name the pull request and that head, give a review body, and use lowercase `comment`, `request_changes` or `approve`. With authorized `gh api` posting, set `commit_id` to that head and use uppercase `COMMENT`, `REQUEST_CHANGES` or `APPROVE`. If your brief authorizes only a deciding review, ask the architect for instructions that authorize the selected event at that head. For a separate merge assignment, send the review link to the architect and the current worker. A confirmed `submit_review` completes that assignment. Call `handoff_complete` only when you complete an assigned deciding review task.

- **Heavy runs outside the pod and CI:** Run `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.
  Use `"$LEGION_REMOTE_TEST" --help` for other modes instead of writing a Job runner.

- **Where test evidence ran:** Ask that a pull request's test evidence names where each run happened.
  Where a test is sensitive to its environment and a reading is in dispute, a run of [the daemon Go build Job](../../scripts/e2e/docs/daemon-go-job.md), `"$LEGION_REMOTE_TEST"` or `ci` settles it.

- **Architecture records.** `ARCHITECTURE.md` records what the code cannot show: the component's purpose, boundaries and what crosses them, invariants, decisions behind them, and how to build and run it.
  - A change to any of those updates the package's `ARCHITECTURE.md` in the same pull request.
  - If code layout or dependencies change, update the affected `paths`, `parent` and `depends_on` fields in the component's `.dispatch/architecture/<id>.md` note. The root `ARCHITECTURE.md`, "Component notes", says how to write `depends_on`.
  - Report a missing update. Delete new file inventories or lines that restate the code under the role's neutral-cleanup rules.

- **Daemon API changes** add one contract entry and edit no contract number. See `CONTRIBUTING.md` for the entry and its fixture.

- **Edits of merged migrations.** Before you accept a change to a statement or a `-- pgmigrate:` line of a merged Dispatch migration, check that the migration has not run on a deployed database, or that it failed there.
  Where it has run on others but not in production, check that the edit keeps its first identity, that a later migration restores each such database, and that a test reaches the same end from every history.
  One that has run in production is not edited, whatever ran elsewhere.
  A file that a baseline covers has run on every deployed database.
  "Migration guardrails" in the [store's README](../../packages/envoy/internal/dispatch/store/README.md#migration-guardrails) says how to see that.

- **Changelog fragments.** A change adds the fragments that `CONTRIBUTING.md` asks for and edits no `CHANGELOG.md`.
