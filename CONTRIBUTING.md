# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges, and the title becomes the commit's subject.
  Merge through a pull request.
  `ci` is the required check for `main`.

- On a pull request, the `ci` job builds the affected targets and runs their tests in Bazel's `small` size category.
  GitHub checks the merge of the pull request and its base, and Bazel compares it with that merge commit's first parent.
  The job takes its helper scripts from that parent too, once it has found the parent in the target branch's history.
  The base that GitHub stores for the pull request can be days older, so the job does not take its helpers from there.
  The job fails if that first parent lacks a helper that the job lists, so merge a new helper before the pull request that lists it.
  The job checks out the merge in `source/`, so it refuses a pull request whose merge tracks a top-level `source`.
  GitHub reports merge conflicts and does not start this job until they are resolved.
  Bazel-diff selects the affected targets.
  It can miss package defaults such as `package(features = ...)` and source-file visibility changes, such as a narrower `exports_files` entry.
  The full suite checks these cases after each merge.
  A change to shared Bazel configuration, or configuration whose inputs cannot be determined, selects all targets.
  Tests that run outside the sandbox must also declare every input they read.
  The merge bot tests a group by pushing it to `automation/merge-bot/<staging>/<n>`; `ci` runs on that push and compares the group with the `main` commit the group is built on.
  For a push to `main`, the `select` job of `main-cache.yaml` compares the new tip with the latest successful run of that workflow in its first-parent history that has the inventory inputs.
  If none is found, it checks the inventory against the previous tip and selects all targets.
  `.github/scripts/main-cache-parts.py` divides the selection by directory, and one `main-cache` job builds and tests each part.
  The run succeeds, and so becomes the next comparison base, only when every part does.
  The `ci` job starts without a restored Bazel repository cache and uses the remote action cache when configured.
  The build service runs the full suite.
  Releases do not wait for these GitHub checks.
  Run a test yourself with `bazel test --config=ci <label>`.

- Every tracked path has a `quality-class` in `.gitattributes`.
  Lint and format checks use Bazel test targets.
  `//:gazelle_test` reads the whole tree to check that its Go build files are current.

- `bazel/slow_tests.py` checks the durations in Go and Bun test reports.
  A case over 60 seconds fails unless `bazel/slow-tests.tsv` names it.
  Add a row only when moving an existing allowance and remove its source in the same change.
  The inventory rejects increases to a target's size, timeout or deadline, or to CI's `--test_timeout`, against the comparison base.
  A new runnable test must be `small` with a `short` timeout and a deadline of at most 60 seconds.
  Run `LEGION_BASE_SHA=<commit> bash bazel/check-inventory.sh` to check the inventory against that commit.
  If committed checker files change, the base checker runs on both committed trees and new findings fail the check.

- A change worth a changelog line adds a changie fragment to each package it changes that `.github/changelog-packages` lists, and never edits a `CHANGELOG.md`:
  a release renders the fragments into its notes.

- A change to the daemon API (`packages/daemon/internal/api`, mirrored in `packages/contracts/src/legion-api.ts`) adds one contract entry and edits no contract number:
  `bash scripts/daemon-contract-entry.sh <slug>` writes `packages/daemon/internal/api/contract_<id>_<slug>.go`, whose id is the UTC second the script ran, and the change writes there the entry's text (what it does to the contract, and why) and every row it adds to a table the daemon serves from.
  Then `go test ./internal/api -update`, run in `packages/daemon`, writes the entry's fixture, `packages/contracts/fixtures/daemon-api/contracts/<id>_<slug>.json`.
  A build's contract number is 275 plus its count of entries, and an entry's number is 275 plus its place in the order in which `main` merged the entries, an order the release and worker-image builds write into `legion`.
  `legion version --contracts` prints each entry's number in the build it runs from.
  So a pull request, a document or a changelog fragment names a new entry by its id, and the contract check refuses a numbered entry added to `internal/api/version.go`.
  A merged entry and its fixture are never renamed or deleted, and a change of what an entry means, a revert among them, is a new entry.
  An entry that changes a key another entry added must follow that entry: its branch stacks on the other's branch, and where its id is the earlier of the two, the script is run again for a new id.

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
