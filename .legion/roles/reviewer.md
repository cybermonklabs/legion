## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Any change | Use `skill://requesting-code-review` to prepare each review subagent's brief. |
| A change to a role prompt, a skill or a task agent definition (such as a file in `packages/pi-legion/agents/`) | `skill://writing-skills` |

- **CI lanes.** A pull request's run builds selected affected targets without the `manual` tag but runs only the `small` tests among them, so a green run is not evidence that medium or larger tests passed. No pull request label changes these filters.
  See `docs/testing/running-tests-with-bazel.md` for selection and exclusions. The `private-names` job runs in a separate workflow. `merge-window:held` pauses pull request builds and tests.
  - Find a test's result by its Bazel label in the run's `bazel-bep-*` artifacts.
  - In Dispatch Verification, a `before_merge` `ci_check` names neither a test job nor a test leg such as `test-arm64 (3)`. It also names neither `private-names` nor `ci-ok`.
  - A Dispatch Verification check that needs an individual test result runs `bazel test` on its Bazel label at the commit under review. Use the [pod bounds](../../docs/testing/running-tests-with-bazel.md#bazel-in-a-legion-pod). If the pod cannot run the test, use `"$LEGION_REMOTE_TEST"` as described below.
  - Report a smaller finding if the change adds a slow suite to pull request CI. Also report a smaller finding for a job that runs the same tests twice on one tree with the same inputs.

- **Review without waiting for `ci`.**
  Verify a pass for every test that `ci` would run and every build that it selects.
  Expand each selected `test_suite` before you apply `ci`'s test filters.
  Use passes from `"$LEGION_REMOTE_TEST"` or GitHub's `ci`.
  A GitHub `test-target.yaml` result also counts for an uncached `PASSED` label if `TESTED_SHA` matches the head credited for that pass.
  Count passes at the commit under review or qualifying passes from an older head of the same pull request.
  For each reused pass, check what changed since that head and follow its link to the run record.
  Verify that `ci`'s own selection determines what ran again.

  - **After only merges of `main` and their conflict resolutions**, count qualifying older passes even if `main` changed an input.
    Find conflicts with `git merge-tree --write-tree <older-head> <newest-main>`, using the newest `main` included in the new head.
    Outside the files that command names as conflicts, require the new head to match its result except for the changes below.
    Find the base with `git merge-base <older-head> <newest-main>`.
    Use `comm -12` on the sorted results of `git diff --name-only <merge-base> <side>` for the older head and that `main`.
    Omit files with the same contents at the older head and that `main`.
    Require the whole build of the current selection to pass at the new head.
    Run each selected small test reached by a file that both sides changed to different contents.
    Find those tests with `bazel query 'kind(test, rdeps(//..., set(<files>)))'`.
    For a `BUILD.bazel` file, include every selected small, non-manual test in its package and every such test that depends on that package.
    Check a changed `.bzl` file's loads at the new head with `git grep -l`.
    If exactly one file loads it and that file is a `BUILD.bazel`, treat the `.bzl` as that `BUILD.bazel`.
    If you are unsure whether a file reaches a selected small, non-manual test, run the test.
    Run any other test that `ci` would run if it has no qualifying pass.
    For other files Bazel reads, such as `go.work.sum` or `MODULE.bazel`, run `ci`'s selector from the older head to the new head if both sides changed the file.
    Rerun every small, non-manual test in both that selection and the new head's selection.
    For a generated file outside the conflict list that differs from the trial merge, require its generator's check to pass at the new head.
    For any other difference outside the conflict list, verify it holds only what the merge needs to compile or behave correctly.
    Treat these files as changed by both sides and rerun the tests they reach.
    Require a pass at the new head for every test these merge rules require you to run again.
  - **After any other change**, verify the tested commit, flags, configuration, and platform in the linked run record.
    Count passes only from GitHub's `ci`, the build service, or a qualifying `test-target.yaml` run.
    Check that the run used the settings approved for that source and label.
    Count an older pass only if `ci`'s whole input hash for its label is the same at both heads.
    Use `ci`'s own selection step with `REGISTRY_MODE=head` from each older head you use to the new head.
    Credit a label to an older head only if it passed there and that head's comparison does not name it.
    Require a pass at the new head for each label in its selection with no credited pass from any older head.

  A test failure in `ci` blocks approval unless the test only timed out.
  For that test, use a build-service pass or a qualifying `test-target.yaml` pass at the head under review.
  A qualifying older pass also counts.
  Confirm that the test's `ci` log shows a timeout and no wrong result.

  With this evidence, `ci` does not block approval while it is queued or running.
  The same applies if these timeouts or the `Build and test` step's deadline alone prevented `ci` from passing.
  The `Build and test` deadline can cut `bep.json` before Bazel's last event.
  With the same evidence, allow a `Check for slow test cases` failure only if the deadline caused its sole error, `ends before Bazel's last event`.
  Any other failure after the deadline blocks approval, including a failure of `Check for runner out-of-memory kills`.
  Approve in the qualifying cases when all other approval requirements are met.

- **Heavy runs outside the pod and CI:** Run `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.
  Use `"$LEGION_REMOTE_TEST" --help` for other modes instead of writing a Job runner.

- **Architecture records.** `ARCHITECTURE.md` records what the code cannot show: the component's purpose, boundaries and what crosses them, invariants, decisions behind them, and how to build and run it.
  - A change to any of those updates the package's `ARCHITECTURE.md` in the same pull request.
  - If code layout or dependencies change, update the affected `paths`, `parent` and `depends_on` fields in the component's `.dispatch/architecture/<id>.md` note. The root `ARCHITECTURE.md`, "Component notes", says how to write `depends_on`.
  - Report a missing update. Delete new file inventories or lines that restate the code under the role's neutral-cleanup rules.

- **Daemon API changes** add one contract entry and edit no contract number. See `CONTRIBUTING.md` for the entry and its fixture.

- **Edits of merged migrations.** Before you accept a change to a statement or a `-- pgmigrate:` line of a merged Dispatch migration, check that the migration has not run on a deployed database, or that it failed there.
  A file that a baseline covers has run on every deployed database.
  "Migration guardrails" in the [store's README](../../packages/envoy/internal/dispatch/store/README.md#migration-guardrails) says how to see that.

- **Changelog fragments.** A change adds the fragments that `CONTRIBUTING.md` asks for and edits no `CHANGELOG.md`.
