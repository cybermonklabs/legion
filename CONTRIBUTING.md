# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges through GitHub's merge queue, and the title becomes the commit's subject.

- A pull request runs graph-reached work admitted by the measured policy in `.github/ci/pull-request-held-back.json`, including fast siblings of held producers.
  `bazel-shards plan` reads target membership only from `.github/ci/configurations.json`.
  Merge groups, scheduled runs and every ordinary `workflow_dispatch` run of `ci.yaml` on a branch, the merge train's group runs among them, request the full eligible configured population; labels do not override placement.

- Start no `ci.yaml` run by hand on a branch to get the jobs a pull request holds back, or to test a head again (`gh workflow run`, `gh run rerun` of a run that passed, an empty commit): the merge group runs those jobs on the tree that lands, and the pull request's own run tests its head.
  To check a held-back job's targets before then, run that job's own commands for what the change reaches, within the pod's limits: for a Bazel job, `bazel test` with the flags of its row in `.github/ci/configurations.json`; for `lint / lint`, the commands under `README.md` "Development" and the `.github/scripts/check-*.sh` steps the change reaches.
  The quality-class census and changed-file ShellCheck have no standalone local command: their inline commands and base selection are in `.github/workflows/ci-job-lint.yaml` (`lint / lint-fast` and `lint / lint`, respectively).
  Re-run only the failed jobs of a run that failed outside the repository, such as a lost runner or a failed download.

- A measurement that no pull-request run gives runs only the jobs it measures: a lane's own workflow (`gh workflow run dispatch-browser-nightly.yaml --ref <branch>`), a scratch branch whose `ci.yaml` runs only those jobs, deleted after, or a re-run of those jobs alone (`gh run rerun <run-id> --job <job-id>`).
  A `two-builds-previous` or `formal-models-deep` dispatch runs its one job alone: `release-envoy-listener.yaml` starts the two-build one at each release tag, and one started by hand is such a measurement, never a pull request head's result for a held-back job.

- Push to a draft pull request while you iterate, since `ci.yaml` runs no suite on a draft: each push to a ready pull request cancels its running CI and starts a new run.
  Mark it ready once, when the task says; a Legion implementer marks it ready before handoff, so the tester and reviewer have the ready run's CI.
  A draft's `ci-ok` fails by design; the run that marking it ready starts decides.

- Every tracked path has a class, the attribute `quality-class` of the root `.gitattributes`: `lint / lint-fast` refuses an unclassified path on the pull request and in the merge group.
  On both, `lint / lint-fast` checks the whole tree with Biome, Bun's lock and manifests, image inputs and triggers, the Bazel test inventory, ignored directories, the worker image's tar scripts, the Dispatch web names and editor imports, tool and action pins, plugin names, release markers and credentials, changelog fragments, file classes and Go formatting; its [workflow](.github/workflows/ci-job-lint.yaml) lists each check.
  It also refuses a comment line that the change adds to a Go, TypeScript or JavaScript file outside the `test-data` and `history` classes when it cites a Dispatch issue or a pull request of this repository (`scripts/check-comment-citations.ts`).
  A pull request skips `lint / lint`, which runs the whole-tree Gazelle check, release notices and paths, the Dispatch boundary check and the remaining inventory cases in merge groups and on the daily run; in merge groups it also checks the daemon API contract and changed shell files.
  `lint / lint-fast` runs that Gazelle check on every pull request too.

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
