# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges through GitHub's merge queue, and the title becomes the commit's subject.

- A pull request runs the fast checks, and the merge queue runs a slow suite when Bazel (`bazel/affected.sh`, running bazel-diff) reaches one of its targets against the queue's base.
  Add a `lane:<output>` label, which runs that one slow suite on the pull request, only for a need the pull request's body names: a `ci_check` of the issue names its job, a test only that suite runs is the change's proof, or the change fixes that suite's failure that took the pull request out of the queue.
  No label runs every slow suite: before the approval of a change to `packages/envoy/internal/dispatch/store/migrations/**` or `packages/envoy/internal/pgmigrate/**`, add the `lane:<output>` label of each suite the changes job's log says the run held back, and the merge queue runs every other reached suite on the tree that lands.

- A Verification check that names `ci_target` is CI-owned just as a job check is.
  Its result comes from the target's own Bazel records, not the job's conclusion; an optional `ci_test` selects one exact reported case, and an optional `ci_config` selects one exact set of declared `--config` flags.
  The three attributes (`ci_target`, `ci_test`, `ci_config`) are readable in schema 16 and creatable from schema 17, the next release.
  To find a target's CI lane, read the job and unit patterns that `bazel/bazel-select.sh units` extracts from the workflows, and match the target against those patterns with the unit's declared configuration flags.
  Use the existing `lane:<output>` label for that job when the target needs a slow lane on a pull request, and state the reason in the pull request body.
  This mapping changes neither target selection nor cache reuse.

- The existing `dispatch-results` action reports Bazel targets to `POST /api/v1/projects/{key}/ci-targets` and selection snapshots to `POST /api/v1/projects/{key}/ci-selections`.
  Dispatch derives a target check's result from the append-only `ci_target_reports`, `ci_target_rows`, `ci_selection_reports` and `ci_selection_rows` tables, not the job's conclusion.
  Only the authenticated report POST's own router refusal, `404 NOT_FOUND` with `no route for …`, continues as `not_reported`, with a notice naming the method, actual project route and status, never the private URL.
  No route-index probe is sent; resource, authentication, proxy and lost-answer errors still fail.
  A binary rollback leaves the tables and rows in place.

- Every tracked path has a class, the attribute `quality-class` of the root `.gitattributes`: the `lint` job refuses a path with no class, and a ShellCheck error in a shell file the change adds or edits.
  The `quality-report` check lists each standard linter's new and fixed findings on the change and refuses nothing; the repository variable `QUALITY_REPORT=off` turns it off.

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

- Deploys come only from main: a fix a deployment needs merges to `main` and ships in the next release, and no long-lived integration or deployment branch is kept.
