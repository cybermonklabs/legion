# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges through GitHub's merge queue, and the title becomes the commit's subject.

- A pull request runs graph-reached work admitted by the measured policy in `.github/ci/pull-request-held-back.json`, including fast siblings of held producers.
  `bazel-shards plan` reads target membership only from `.github/ci/configurations.json`.
  Merge groups, scheduled runs, a dispatch of `main` and the owner's merge train request the full eligible configured population.
  The train is a `force-march/` dispatch of `ci.yaml` that `sjawhar` or `sjawhar-agent[bot]` starts, together with each re-run of it that one of them starts.
  The ref and actor comparisons ignore case.
  The train needs no `job` and runs as a merge-group run whatever its inputs: it compares with the `main` commit beneath its branch whatever `migration-base` it names, and ignores its job, release-comparison, deep-model and round-trip inputs.
  Labels do not override placement.
  Specialized two-build and deep-model dispatches retain their explicit scope.

- A manual run of `ci.yaml` off `main` names one job: `gh workflow run ci.yaml --repo cybermonklabs/legion --ref <branch> -f job=<id>`.
  Use the job id from `ci.yaml`.
  The run starts that job and its prerequisites, with no unrelated jobs.
  A `force-march/` dispatch that any other account starts is a manual run like any other branch's, and so is a re-run of it.
  A re-run of the owner's train that any other account starts is refused, whether it re-runs the whole run, its failed jobs or one job: its `ci-ok` fails and names the refusal, and no work job starts.
  If an owner's partial re-run retains another account's refusal or a skipped selected job, it still fails.
  Its log identifies the recorded refusal or the skipped job; an owner's re-run of all jobs computes the train plan again.
  For the full browser lane, use `-f job=dispatch-browser`.
  A branch dispatch of `dispatch-browser-nightly.yaml` runs `re-record` but skips the full browser lane.

- Every tracked path has a class, the attribute `quality-class` of the root `.gitattributes`: `lint / lint` refuses an unclassified path in the merge group and the daily run.
  In the merge group it also refuses a ShellCheck error in a shell file the change adds or edits.
  A pull request skips this job and has no `quality-report` check.

- A pull request labelled `priority` merges first: the `priority-conflicts` check fails any other pull request, and any merge group, that would conflict with one that is approved or in the merge queue.
  When it names one, wait for that pull request to merge.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, and resolve it.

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
