# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges through GitHub's merge queue, and the title becomes the commit's subject.

- A pull request runs the fast checks, and the merge queue runs a slow suite when Bazel (`bazel/affected.sh`, running bazel-diff) reaches one of its targets against the queue's base.
  Add a `lane:<output>` label, which runs that one slow suite on the pull request, only for a need the pull request's body names: a `ci_check` of the issue names its job, a test only that suite runs is the change's proof, or the change fixes that suite's failure that took the pull request out of the queue.
  No label runs every slow suite: before the approval of a change to `packages/envoy/internal/dispatch/store/migrations/**` or `packages/envoy/internal/pgmigrate/**`, add the `lane:<output>` label of each suite the changes job's log says the run held back, and the merge queue runs every other reached suite on the tree that lands.
  `.github/ci-notes/ci.md` says when to take a lane label off.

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

- Deploys come only from main: a fix a deployment needs merges to `main` and ships in the next release, and no long-lived integration or deployment branch is kept.

## Checking a commit before its push

Check each commit before you push it, so that each check runs once on each pushed commit.

### In a Legion pod

- A push to a repository on the deployment's trusted list checks each pushed commit automatically.
  The push step runs the full applicable Bazel quality-check selection on each commit that the push sends.
  In a pod, do not run that selection or `bazel/prepush.sh` by hand.

- A failed check refuses the push and names the commit and the check.

- An incomplete run lets the push continue, and CI's run of the same check targets gives the result.
  A missing base or a setup failure can leave the run incomplete.
  A timeout without a confirmed check failure also leaves the run incomplete.
  A confirmed check failure still refuses the push if later work is incomplete.
  Do not run the check by hand after an incomplete run either.

- Give each push command a shell deadline of at least 300 seconds.
  That is the step's bound of 240 seconds, plus 60 seconds for the leak check and the transfer.

### Outside a Legion pod

- Before each push, run `bazel/prepush.sh <commit> <default-branch-ref>` once on each commit that the push sends.
  For example, run `bazel/prepush.sh HEAD origin/main`.
  Run it by hand or through a jj alias, because jj runs no Git hooks.

- The script checks the named commit in a private detached Git worktree.
  It selects the checks as CI does, with `bazel/affected.sh` and `bazel/bazel-select.sh`.
  It never merges the default branch into the commit.
  It does not read uncommitted edits.
  Commit the change before you run it.
  Its header says what it prints and what each exit status means.

### Host tools

The checks in this section use these host tools.
Each version is the one the worker image runs, and CI installs Bazel, Bun and Go from the same pins.

- Bazel 8.9.0 (`.bazelversion`), started through bazelisk 1.31.0 (`.github/ci-tools.yaml`).
  `.github/ci-tools.yaml` also pins the verified Bazel asset, and `bazel/prepush.sh` installs both into its own cache.

- Bun 1.4.4 (`.bun-version`, also pinned in `.github/ci-tools.yaml`).

- Go 1.27.3 (`go.work` and each module's `go.mod`).

- Git 2.47.3.

- jq 1.7.

- Bash 5.2.37, and `timeout` from GNU coreutils 9.7.

- Python 3.13.5 with PyYAML 6.0.2, for `bazel/bazel-select.sh`, `bazel/sh/job-steps.sh` and the Python check scripts.

- curl 8.14.1, for a run of `bazel/prepush.sh` whose cache does not yet hold the pinned bazelisk and Bazel.

### Checks that run in CI alone

The local check does not run these fast checks, for the reason given with each.

- `pr-title` reads the pull request's title, body, branch name, commits, comments and reviews from GitHub with `GH_TOKEN`.

- `priority-conflicts` reads the approved and queued `priority` pull requests from GitHub with `GH_TOKEN`.

- The term-list scan of `.github/workflows/private-names.yaml` reads the deployment's private-name term list from a secret.
  No local check action receives that secret.
  The public-only private-name rules run locally.

- In `envoy-go-build`, the count steps after the `architecture-check` and `spec-check` composite actions read GitHub Actions step outputs.
  The same job uploads the OpenAPI check's receipt as a GitHub Actions artifact.
  The repository checks under these steps run locally as Bazel targets.

- In `envoy-go-build`, `squawk-migrations` runs a pinned Docker image, and the local check runs no Docker.

- `changelog-fragments` only warns.
  It reads the fragments that GitHub's pull-request merge adds, and the live `legion/*` branches on `origin`.

- `ci-ok`, `cancel-started` and `bazel-disk-superseded` manage the GitHub Actions run and its caches, and report the run's verdict.

### Tests that cover the change

In and outside a pod, run the tests that cover the change once on the commit before you push it.
Wait for each result, and fix each failure.
Use the tools' own commands:

- Compile each Go package that holds a changed file, with its test files: run `go vet <packages>` on those packages.

- Run each Go test that covers the change from its package's module: `go test -count=1 -v -run '^<name>$' <package>`.

- Run each Bun test that covers the change: `bun test <file>`.

Each named test must run and pass.
A compile failure, a failing assertion, a skip, a pattern that runs no test (`no tests to run`) and an unfinished test are never a pass.

- When no test covers the change, say so in the pull request's body, and claim no test coverage.

- A test that needs PostgreSQL uses the server of `LEGION_TEST_PG_DSN`.

- A test that needs a service that the machine lacks runs in CI.
  An example is each of the four `pg_stat_statements` tests of `envoy-go-race-impossible`.
  Name the test and the missing service in the pull request's body.
  Approval of that head waits for CI's pass of that test.

- Before a push, do not run a CI job's full suite, a whole module's tests, a whole Postgres-backed package or a browser suite.
  Do not start a second database server, and do not use Docker.

- The shared Bazel selection marks each relevant behavior target as `CI/builds work`, which CI and the builds run.
  The automatic push step runs no behavior suite.

## Pushing fixes, retries and the merge queue

- CI runs the suites once on each pushed head.

- Push a complete batch of fixes together, not one fix at a time.

- Never run a failed check again to get a pass.
  Run a CI job again only for an infrastructure failure that its log shows.
  A test that failed and passed on the same code is flaky: report it to its owner as a defect.

- Take a pull request out of the merge queue, or enter the same head again, only for a fault of that entry.
  Examples of such a fault are a head that must change, a head with a merge conflict, and a closed design gate.
  A reorder of the queue is not such a fault.
  The controller's move of a P0 pull request to the front of the queue stays allowed.

## Reviewing a pull request outside Legion

A session that reviews a pull request outside Legion follows these rules.

- Review the whole change in the first round.

- In a later round, each finding names the earlier fix, or the changed caller, dependency or requirement, that introduced or exposed it.
  Otherwise, give the concrete fact that explains why the earlier round missed it.
  An admission alone is not an explanation.

- End each review with the `legion` footer.
  The footer names the full 40-character SHA of the head commit that the review read.
  It adds `verdict`, which is `pass` or `changes`, and `started_at`:
  `<!-- legion: {"phase":"review","head":"<40-character head SHA>","verdict":"pass","started_at":"<UTC time>"} -->`.
  Read `started_at` from a clock when the review starts, for example with `date -u +%Y-%m-%dT%H:%M:%SZ`.
  GitHub's review state is not a verdict.

## Replacing a pull request, and control pull requests

- When your pull request replaces another, write `Replaces #N` in the new pull request's body.
  Write `Superseded by #N` in the comment that closes the old pull request.
  In each, `N` is the number of the other pull request.

- A control pull request is one that is not meant to merge.
  When you open one, write `Control: <purpose>` in its first body.
