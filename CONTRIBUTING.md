# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges through GitHub's merge queue, and the title becomes the commit's subject.

- Every merge-group run requests every required target, including build-only targets.
  An ordinary pull-request push requests the configured targets but those of the held-back sources (the sixteen slow suites and the embedder preview `dispatch-browser-pr`) and the worker image's.
  No label changes that: a `lane:` or `full-ci` label selects nothing on a push, and `large-pr` is size metadata.
  A trusted approval of a large pull request still requests every held-back suite once, at the approved head, and that run is needed work.
  No label or approval adds the worker image's targets to a pull request's own run; a merge group requests them, and so does a request that names their source job, `worker-image`.
  Request a held-back suite at a pull request's head only when a check names it, when a test only that suite runs is the change's proof, or when the change fixes that suite's failure that took the pull request out of the queue.
  Before the approval of a change to `packages/envoy/internal/dispatch/store/migrations/**` or `packages/envoy/internal/pgmigrate/**`, request at the head under test each suite that the `changes` job's log says the run held back.
  First read whether a pass of that job stands at the head, by the check runs of its requested entries, `shard (request_<job>_…)`, `browser (request_<job>_…)` and `lint (request_<job>_…)`, then whether a request of it at that head still runs, and request it only when neither does.
  The request is `gh workflow run ci.yaml --repo cybermonklabs/legion --ref <branch> -f job=<job> -f pull-request=<n> -f head-sha=<sha> -f issue=<KEY> -f check=<check id>`, and GitHub refuses it with no run on a branch whose `ci.yaml` does not declare `job`, so merge `main` into such a branch first.
  The remote cache decides which requested targets run, with the same flags and keys in each event.
  `.github/ci-notes/ci.md` lists the held-back suites and gives the commands of each read, the request rules and the cache contract.

- Every tracked path has a class, the attribute `quality-class` of the root `.gitattributes`: the `lint` job refuses a path with no class, and a ShellCheck error in a shell file the change adds or edits.
  The `quality-report` check lists each standard linter's new and fixed findings on the change and refuses nothing; the repository variable `QUALITY_REPORT=off` turns it off.
  `.github/ci-notes/ci.md` says how both work.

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
