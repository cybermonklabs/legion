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
    Find conflicts with `git merge-tree --write-tree --name-only <older-head> <newest-main>`, using the newest `main` included in the new head.
    Outside the files that command names as conflicts, require the new head to match its result except for the changes below.
    Find the base with `git merge-base <older-head> <newest-main>`.
    Check if the older head contains the exact pull request head that later landed on that `main` as a squash.
    Verify this with `git merge-base --is-ancestor <other-pull-request-head> <older-head>`.
    In that case, run `git merge-tree --write-tree <original-main> <other-pull-request-head>`.
    Use the `main` commit on which the older head was built as `<original-main>`.
    If the command succeeds without conflicts, use its tree as the base.
    Otherwise keep the plain merge base.
    List the files that differ from the base on each side with `git diff --name-only <base> <side>`.
    Sort both lists and use `comm -12` to find files that both sides changed.
    Omit files outside the conflict list if their contents match on both sides.
    Treat every file in the trial merge's conflict list as changed by both sides, including for point 11b's package list.
    Require the whole build of the current selection to pass at the new head.
    Run each selected small test reached by a file that both sides changed.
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

    - **11b. Approval before tests finish.**
      You can approve before the other required tests finish at the new head if a case below applies.
      Point 11b takes precedence over the general requirement for a pass for every test that `ci` would run.
      It also takes precedence over the requirement below for every rerun test to pass at the new head.
      The three-overtaking and Go comment cases also take precedence over both build pass requirements above.
      Apply every other merge condition.

      - A run is complete when every label in its selection has a qualifying pass.
        Count passes from older heads if they qualify under this section's rules.
        Count an overtaking when one commit on `main` makes a new head necessary after a run became complete.
        The commit must cause a conflict, a compile failure, or a vet failure in the merge.
        Count each `main` commit only once.

      - Verify that the new head contains only a plain merge of `main` and the changes the rule above permits.

      - Use one of these cases.

        - **After an overtaking.**
          Verify that `main` overtook at least one complete run of this pull request.

        - **After three overtakings.**
          Verify that `main` overtook complete runs of this pull request at least three times.
          Those overtakings can follow different complete runs.
          Find each target, such as an image or web build, that contains a non-Go file the pull request changes.
          Require these targets to build at the new head.

        - **Conflicts only in Go comments.**
          Require a complete earlier run of this pull request.
          This case needs no overtaking.
          Verify that the plain trial merge reports at least one conflict.
          Require each conflict to be a content conflict in a Go file.
          Reject modify/delete, rename/delete and rename/rename conflicts.
          Require the new head to match the plain trial merge outside the conflict files.
          Compute a trial tree with `git merge-tree --write-tree -X ours <older-head> <newest-main>`.
          Compute another with `git merge-tree --write-tree -X theirs <older-head> <newest-main>`.
          Compare each conflicted Go file across both trial trees and the new head after removing ordinary comments.
          Treat compiler-read comments as code.
          Keep `//go:` lines, `// +build` lines and the text before `import "C"` in the comparison.
          Require all three versions to match.

      - Require one vet of the merge to pass at the new head under the build tag sets that `ci` uses.
        Use the selected `go_vet` test targets of each changed Go module.
        For Envoy, use `//packages/envoy:code_rules_vet` and `//packages/envoy:go_vet_darwin`.
        In the three-overtaking case, require both Envoy targets together with `//packages/envoy:go_vet_linux`.
        In that case, also require the `go_vet` targets of each other changed Go module.

      - Find each Go package in which both sides changed a file.
        Compare both sides to the base from the merge rule above.
        Count files of any type.
        The two sides can change different paths in the package.
        Use only the package's small tests in `ci`'s selection at the new head.
        If the package has no small tests, use all its `medium` tests.
        Require these tests in every case.
        In the overtaking cases, require them to pass at the new head.

      - If the pull request changes access or stored data, identify the checks that cover those changes.
        Require those checks to pass at the new head.

      - If the pull request migrates the Dispatch store, require `//packages/envoy/internal/dispatch/store:store_test` to pass at the new head.
        Require every `store_test_shard_<n>` target in that package to pass at the new head.
        The `store_test` target runs only shard 1.
        If the pull request migrates another database, require its own migration tests to pass at the new head.
        For the cipher store, use `//packages/envoy/internal/cipher/store:store_test` and `//packages/envoy/internal/cipher/store:store_migrations_test`.

      - Verify that each other required test has started at the new head.
        If the whole build may run beside the merge, verify that it has started at the new head.
        Block approval for a compile, type or test error at the new head.
        After a build failure, approve only if the sole error was in infrastructure.
        For each target that did not build, verify that another `--sh` run at the new head built its whole package.
        A `ci` run that has started at the new head counts as a start for the tests it selects.
        Apply the failure and timeout rules below to each started test, wherever it ran.
        Use that test run's log to verify any timeout.
        Name the unfinished tests and any unfinished whole build in your approval.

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

- **Changelog fragments.** A change adds the fragments that `CONTRIBUTING.md` asks for and edits no `CHANGELOG.md`.
