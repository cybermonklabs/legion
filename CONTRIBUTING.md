# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges through GitHub's merge queue, and the title becomes the commit's subject.

- A pull request runs the fast checks, and the merge queue runs a slow suite when the queue's own generator selects it against the queue's base.
  No `lane:` label runs a slow suite on a pull request, and a `workflow_dispatch` run off `main` accepts one job id in `job` (`every-job` is removed).
  Request a held-back slow suite on a pull request only when a check names it, when a test only that suite runs is the change's proof, when the change fixes that suite's failure that took the pull request out of the queue, or before the approval of a change to `packages/envoy/internal/dispatch/store/migrations/**` or `packages/envoy/internal/pgmigrate/**` (request each suite that `changes`' log says the run held back).
  First check whether a pass already stands at that head (`gh api "repos/cybermonklabs/legion/commits/<sha>/check-runs?check_name=<job>%20%2F%20<job>"`).
  Then check whether a request of that job at that head is still running, since its job has no check run until `changes` ends (`gh run list --repo cybermonklabs/legion --workflow ci.yaml --event workflow_dispatch --commit <sha> --json status,displayTitle --jq '.[] | select(.status != "completed" and (.displayTitle | contains("job=<job> ")))'`), and do not request again while one runs.
  If no pass stands and no request runs, request the job at the exact head with `gh workflow run ci.yaml --repo cybermonklabs/legion --ref <branch> -f job=<job> -f pull-request=<n> -f head-sha=<sha> -f issue=<KEY> -f check=<check id>`.
  A request on a branch whose `ci.yaml` does not declare `job` is refused by GitHub with no run, so merge `main` first.
  For a whole-tree reading of every job, read the daily scheduled run on `main`.
  `.github/ci-notes/ci.md` gives the full request rules.

- Every tracked path has a class, the attribute `quality-class` of the root `.gitattributes`: the `lint` job refuses a path with no class, and a ShellCheck error in a shell file the change adds or edits.
  The `quality-report` check lists each standard linter's new and fixed findings on the change and refuses nothing; the repository variable `QUALITY_REPORT=off` turns it off.
  `.github/ci-notes/ci-job-lint.md` says how both work.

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
