# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges through GitHub's merge queue, and the title becomes the commit's subject.

- Every merge-group run requests every required target, including build-only targets.
  An ordinary pull-request run requests the configured targets except the sixteen held-back slow suites and the worker image's targets.
  A `lane:<suite>` label enables that suite's held-back targets; a trusted approval of a large pull request requests every held-back suite.
  No label, lane or approval adds the worker image's targets to a pull request's run; a merge group requests them.
  The remote cache decides which requested targets run, with the same flags and keys in each event.
  `.github/ci-notes/ci.md` lists the lanes, their request rules and the cache contract.

- A pull request that fails the `lint` job cannot merge.
  The job runs eight checks as native Bazel test targets, and `.github/ci/configurations.json` is the one catalog that requests them:

  - `//.github/scripts:quality_class_check`, the census, refuses a tracked path with no class, the attribute `quality-class` of the root `.gitattributes`.

  - `//.github/scripts:biome_tree_check` refuses a Biome error and a file too large for Biome to read.

  - `//.github/scripts:gofmt_check` refuses a Go file that gofmt would rewrite, in `packages/daemon`, in `tools` or among the three loose Go files `packages/pi-legion/scripts/skill-scenarios/daemon-pane.go`, `packages/pi-legion/scripts/skill-scenarios/testdata/daemon-pane_test.go` and `.github/scripts/ci_citations_code.go`.

  - `//.github/scripts:actionlint` refuses an actionlint finding in a workflow file, a ShellCheck warning in a `run:` script among them.

  - `//scripts:bun_test_semantic_line_breaks_guides` refuses a guide that breaks a layout rule of `scripts/semantic-line-breaks.ts`, such as one sentence per line.

  - `//:check_tool_pins` refuses a lint check whose tool is not the pinned one.

  - `//.github/scripts:shellcheck_check` refuses a ShellCheck error in a shell file the change adds or edits.

  - `//.github/scripts:dispatch_envoy_boundary` refuses an import, or a use of the bus client's raw NATS handles, that `packages/envoy/.golangci-boundaries.yml` denies Dispatch's server.
    Before golangci-lint runs, the target prints its package patterns.

  The `lint` configuration requests the first six.
  The `lint-base` configuration requests the last two, which read the base: on a pull request ShellCheck reads only the shell files the change adds or edits, and the boundary chooses its mode from the first parent of the checked-out commit.
  The tools' pins are rows of `.github/ci-tools.yaml`, which `ci_tool` (`bazel/tools/repositories.bzl`) reads, the JavaScript tools are in `package.json` with the frozen `bun.lock`, and Go is the SDK that `go.work` and `MODULE.bazel.lock` select.
  Before Bazel runs, the job's step `.github/scripts/ci-lint-inputs.sh` runs `lint-inputs collect`, which writes the committed files and the comparison facts that the targets read.
  `README.md`, "Development", says how to run them.

- A pull request labelled `priority` merges first: the `priority-conflicts` check fails any other pull request, and any merge group, that would conflict with one that is approved or in the merge queue.
  When it names one, wait for that pull request to merge, then merge `main` and resolve the conflict.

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

- Changing Bun, a CI image (copied or built here) or a CI tool follows the order in `.github/ci-images.yaml`'s header.

- After a merge of `main` that touched `bun.lock`, take one side whole, and commit what `bun install` writes only when it holds just the lines the change explains, `lockfileVersion` has not moved and no entry names a registry other than npm's (`README.md`, "Development").

- A package that code imports goes in the manifest of the workspace whose directory holds the importing file, and code under `scripts/` takes it from `scripts/package.json`; an inline `bun -e` that imports one runs from that workspace's directory.
  The root `package.json` lists no runtime dependency and pins `@types/bun` to one exact version: Bun's isolated install links into a workspace's `node_modules` only what its own manifest lists, and a Bun target holds of another workspace's manifest only its read fields (`docs/testing.md`, "Running tests with Bazel").

- Deploys come only from main: a fix a deployment needs merges to `main` and ships in the next release, and no long-lived integration or deployment branch is kept.
