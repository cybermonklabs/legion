# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges, and the title becomes the commit's subject.
  Merge through a pull request.
  `ci` is the required check for `main`.

- On a pull request, the required `ci` job runs the changed modules' vet checks and each changed Bazel package's small, non-manual tests.
  The comparison base's `.github/scripts/ci-required.py` selects those tests and prints each label it omits because that test fails on `main`.
  It also selects the write-fence and publish-order models and their replay tests for changes to their implementation, model or configuration.
  The required job runs `//packages/envoy:edited_migrations` and `//packages/envoy:squawk_migrations` once each on every pull request, even when the changed packages already select them.
  A changed changelog entry, `.changes/unreleased/<entry>.yaml`, selects `//:changelog_fragments_test` and not its package if the comparison base's `.github/changelog-packages` names the package and the entry is a regular file before and after the change, where it exists.
  Each other changed path still selects its own package.
  A mapped package need not exist yet.
  Once it exists, the selector queries its tests on the base and the merge, even when only the implementation changed.
  Remove a label from `KNOWN_FAILURES` with its repair.

- For some large selections, `prepare-packages` divides that work among `package-part` jobs.
  The required `ci` job checks their results against its own selection of the same merge.
  To repeat a split run, rerun all jobs.
  Results from an earlier attempt cannot complete a later one.

- The separate `Full CI` workflow runs the changed packages' larger tests without the omissions of the required `ci` job.
  It does not block merging.
  After merging, `Main cache` checks the test inventory, builds the affected targets and runs their small tests without these omissions.
  Explicit timeouts already in the budget ledger still apply.
  GitHub checks the merge of the pull request and its base, and Bazel compares it with that merge commit's first parent.
  The job takes its helper scripts from that parent too, once it has found the parent in the target branch's history.
  The base that GitHub stores for the pull request can be days older, so the job does not take its helpers from there.
  The job fails if that first parent lacks a helper that the job lists, so merge a new helper before the pull request that lists it.
  The job checks out the merge in `.worktrees/source` so the base's Bazel query ignores the second checkout.
  It refuses the run if the base or the merge tracks `.worktrees`.
  GitHub reports merge conflicts and does not start this job until they are resolved.
  Bazel-diff selects the affected targets for `Main cache` and the merge bot.
  It can miss package defaults such as `package(features = ...)` and source-file visibility changes, such as a narrower `exports_files` entry.
  The full suite checks these cases after each merge.
  A change to shared Bazel configuration, or configuration whose inputs cannot be determined, selects all targets.
  Tests that run outside the sandbox must also declare every input they read.
  The merge bot tests a group by pushing it to `automation/merge-bot/<staging>/<n>`; `ci` runs on that push and compares the group with the `main` commit the group is built on.
  For a push to `main`, the `select` job of `main-cache.yaml` compares the new tip with the latest successful run of that workflow in its first-parent history that has the inventory inputs.
  If none is found, it checks the inventory against the previous tip and selects all targets.
  `.github/scripts/main-cache-parts.py` divides the selection by directory.
  The Dispatch layout suite and its shards run with `design`, `envoy-client` and `proof-editor`, apart from the other Dispatch web tests.
  The agent-session tests and `//scripts:e2e_control_runs` run together so Bazel can reuse their validation results.
  One `main-cache` job builds and tests each nonempty part.
  The run succeeds, and so becomes the next comparison base, only when every part does.
  The GitHub `ci` job builds and tests locally on its runner without restoring a Bazel repository cache.
  The build service runs the full suite.
  Releases do not wait for these GitHub checks.
  Run a named Go test yourself with [the daemon Go build Job](scripts/e2e/docs/daemon-go-job.md).
  Run a Bazel test label yourself with `"$LEGION_REMOTE_TEST" --ref <commit> --bazel <label>`, the deployment's runner that `README.md` names under "Development".

- Every tracked path has a `quality-class` in `.gitattributes`.
  Lint and format checks use Bazel test targets.
  `//:gazelle_test` reads the whole tree to check that its Go build files are current.

- New runnable Bazel tests must be `small` with an effective timeout of `short`, no deadline above 60 seconds, and at most one shard.
  The inventory check compares `bazel/test-size-exceptions.tsv` and the rule graph with their counterparts at the comparison base.
  An unchanged violation at the comparison base is a warning; an added or increased violation fails.
  Remove or lower exceptions as tests get smaller.
  An unchanged row for a removed target or a Go case that no longer runs warns instead of failing.
  A new Bazel target or Go case cannot inherit a budget from a stale row of the same name.
  When moving an exception, name the removed base row in the fifth column, `from`.
  Only one replacement may use that row.
  The replacement stays within the row's limits and the budget its runnable test had at the base.
  It refuses increases to the CI limits in `.bazelrc` and to each CI Bazel test command's effective limits.
  Without a command-line pin, `--config=ci` uses `.bazelrc` and other commands use Bazel defaults.
  Test deadlines must fit those limits.
  If committed checker files change, the comparison base's checker runs on both committed trees concurrently.
  Before the candidate's checker starts, the comparison saves new findings from the base checker.
  A new finding from either checker fails the check.
  Run `LEGION_BASE_SHA=<commit> bash bazel/check-inventory.sh` to compare with that commit and check changes to the checker.
  Run `bazel/test-inventory.sh` without a base to check the current tree without comparing exceptions.

- A change worth a changelog line adds a changie fragment to each package it changes that `.github/changelog-packages` lists, and never edits a `CHANGELOG.md`:
  a release renders the fragments into its notes.

- A change to the daemon API (`packages/daemon/internal/api`, mirrored in `packages/contracts/src/legion-api.ts`) adds one contract entry and edits no contract number:
  `bash scripts/daemon-contract-entry.sh <slug>` writes `packages/daemon/internal/api/contract_<id>_<slug>.go`, whose id is the UTC second the script ran, and the change writes there the entry's text (what it does to the contract, and why) and every row it adds to a table the daemon serves from.
  Then `go test ./internal/api -update`, run in `packages/daemon`, writes the entry's fixture, `packages/contracts/fixtures/daemon-api/contracts/<id>_<slug>.json`.
  Run this one command in your checkout, because [the daemon Go build Job](scripts/e2e/docs/daemon-go-job.md) cannot pass `-update` to the test and writes no file into your checkout.
  Run the tests of `./internal/api` with the Job.
  A build's contract number is 275 plus its count of entries, and an entry's number is 275 plus its place in the order in which `main` merged the entries, an order the release and worker-image builds write into `legion`.
  `legion version --contracts` prints each entry's number in the build it runs from.
  So a pull request, a document or a changelog fragment names a new entry by its id, and the contract check refuses a numbered entry added to `internal/api/version.go`.
  A merged entry and its fixture are never renamed or deleted, and a change of what an entry means, a revert among them, is a new entry.
  An entry that changes a key another entry added must follow that entry: its branch stacks on the other's branch, and where its id is the earlier of the two, the script is run again for a new id.

- Release Packages checks daemon archives, worker images, and distribution images before publication, including commit-tagged test images from manual runs.
  The check compares the selected source with the previous published `legion-v*` release and refuses an image built without that release's history.
  Among new migrations, it refuses drops or renames of tables and views, column drops or renames used by the previous build, type changes, constraints that could reject earlier writes, and statements it cannot classify.
  It reports the migration and affected object, earlier query, or unsupported statement.
  The static check reads SQL string literals and Go constant expressions it can resolve within each package.
  It refuses data writes in new migrations because replay applies the migrations before the tests seed their rows.
  It accepts only literal defaults when adding columns because evaluating an expression can change existing state.
  It refuses expression and partial indexes in new migrations because the key or predicate can reject an earlier write.
  For a new non-unique B-tree index on an existing table, replay checks the previous catalog for a byte bound on each key and included column.
  It refuses an index whose combined width can exceed PostgreSQL's B-tree limit or whose column widths the previous catalog cannot bound.
  For tables the previous daemon already has, plain hash indexes may pass because their stored keys have fixed width. Replay refuses other non-B-tree access methods on those tables.
  Whenever there are new migrations, the check runs the previous daemon's store and record tests on its original PostgreSQL schema and again on that schema after applying the candidate migrations.
  It refuses new or changed test failures and missing test results. It reports identical failures on both schemas as uncovered cases.
  Tests that use the migrated template can exercise SQL assembled at runtime or stored outside Go source. The check reports how many passing tests used that template.
  For a local comparison, run `CGO_ENABLED=1 go run ./packages/daemon/cmd/migration-rollback-check <previous-image-commit> <candidate-commit>` from the repository root.
  Set `LEGION_TEST_PG_DSN` to an isolated PostgreSQL server and add `--replay` before the commit arguments to run the database tests and check index compatibility locally.

- When changing Bun or a pinned release tool, update its version and digest together.

- To rebuild the pinned Dispatch test inputs, run **Publish Dispatch CI input archives** on `main`.
  Leave `publish` off to build and scan the archives without creating a release.
  With `publish` on, the workflow creates a single non-latest prerelease named `dispatch-ci-inputs-<commit>`.
  Set the download prefix in `bazel/dispatch_release_archives.bzl` to `https://github.com/cybermonklabs/legion/releases/download/dispatch-ci-inputs-<commit>/`, including the trailing slash.
  Use the published asset checksums, not the build artifact names.
  Bazel downloads a matching Linux input and fails the fetch if its SHA-256 checksum does not match.
  An input outside the bundle still builds from source.
  The scan checks named terms in binary and text files, including the public dependencies.
  It applies the hostname and proper-noun heuristics only to this repository's source.

- After a merge of `main` that touched `bun.lock`, take one side whole, and commit what `bun install` writes only when it holds just the lines the change explains, `lockfileVersion` has not moved and no entry names a registry other than npm's (`README.md`, "Development").

- A package that code imports goes in the manifest of the workspace whose directory holds the importing file, and code under `scripts/` takes it from `scripts/package.json`; an inline `bun -e` that imports one runs from that workspace's directory.
  The root `package.json` lists no runtime dependency and pins `@types/bun` to one exact version: Bun's isolated install links into a workspace's `node_modules` only what its own manifest lists.

- Deploys come only from main: a fix a deployment needs merges to `main` and ships in the next release, and no long-lived integration or deployment branch is kept.
