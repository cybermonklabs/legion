## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any change | Use `skill://requesting-code-review` to prepare each review subagent's brief. |
| A change to a role prompt, a skill or a task agent definition (such as a file in `packages/pi-legion/agents/`) | `skill://writing-skills` |

- **CI lanes.** On a pull request, `ci` runs the vets of the changed Go modules, the small, non-manual tests of each changed Bazel package, and the tests of other packages that `.github/scripts/ci-required.py` selects. It runs no other test that the change reaches, so a green run does not show that those pass, whatever their size. No pull request label changes these filters.
  `merge-window:held` pauses pull request builds and tests.
  - Find a test's result by its Bazel label in the run's `bazel-bep` artifact, or in `bazel-bep-<part>` for a package part.
  - In Dispatch Verification, a `before_merge` `ci_check` that names a job names neither a test job nor a test leg such as `test-arm64 (3)`. It also does not name `ci-ok`.
  - A Dispatch Verification `before_merge` check whose proof is a named test that `ci` runs on the pull request names `ci_check="bazel://<package>:<target>#<TestCase>"` and `negative_control`, and no `run`.
    Dispatch takes its result at each head from that head's own `ci` run.
    A medium test first goes into a small part (a `test_membership/<group>/<TestName>` file or a small `go_test_part`).
    Only a check that no test in `ci` can prove runs `bazel test` on its Bazel label at the commit under review.
    If the pod cannot run the test, use `"$LEGION_REMOTE_TEST"` as described below.
  - Report a smaller finding if the change adds a slow suite to pull request CI. Also report a smaller finding for a job that runs the same tests twice on one tree with the same inputs.

- **Pull request title.** Check that the title follows the conventional commit subject format in `CONTRIBUTING.md` and contains no GitHub Actions skip directive.

- **Approve when the merge train's four terms hold.**

  1. You have read the change and have no open finding.
  2. It has no conflict with `main`.
  3. It compiles together with today's `main`: one green run of the vets of each Go module it changes (for Envoy `//packages/envoy:go_vet_linux` and `:go_vet_darwin`), or of the type check of the web code.
  4. The tests of the packages that it changes pass at this head. A test that `main` alone breaks too does not count. A new head that only merges `main` keeps the runs of point 4 for this approval, unless program code or a test was solved by hand in that merge: then the packages of those files run again. A `deps` list in a `BUILD.bazel` file is neither. Where the pull request changes tests alone, only the tests in the files solved by hand run again, if the packages passed whole at the head before the merge, those files declare nothing that another file of the package uses, and `ci` is green at the new head. A head that keeps its runs in this way merges only with a green `ci` of its own. It keeps no result of a Dispatch Verification check.

  Do not wait for `ci`, and check no selection, no whole build and no list of older heads: all of that runs beside the merge. Whoever breaks `main` repairs it at once or takes the change back. In this repository these terms replace the CI rules of step 5, "Check evidence at this head", of the shared reviewer role: a failed, queued or running `ci` job blocks no approval and needs no declared wait.

- **Heavy runs outside the pod and CI:** Run `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.
  Use `"$LEGION_REMOTE_TEST" --help` for other modes instead of writing a Job runner.

- **Where test evidence ran:** Ask that a pull request's test evidence names where each run happened.
  Where a test is sensitive to its environment and a reading is in dispute, a run of the daemon Go build Job, `"$LEGION_REMOTE_TEST"` or `ci` settles it.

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
