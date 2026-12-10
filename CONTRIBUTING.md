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

## Before a push

- Check each commit before its push, so that each check runs once on each pushed commit.
  In a Legion pod, a push to a repository on the deployment's trusted list runs the push step after the leak check: it runs that commit's own `bazel/prepush.sh` once on each pushed commit, which runs the full applicable Bazel quality-check selection that CI runs for that commit (`docs/kubernetes.md`, "Worker image").
  Nobody in a pod runs that selection by hand, also not after an incomplete run of the push step.
  A FAIL refuses the push; when the run is incomplete, the push goes on, and CI's run of the same check targets gives the result.
  Give a pod push a shell deadline of at least 300 seconds: the step's bound of 240 seconds, and 60 seconds for the leak check and the transfer.

- Outside a pod, run `bazel/prepush.sh <commit> <default-branch-ref>` once on each commit before its push, by hand or through a jj alias of your own, since jj runs no git hooks: for example `bazel/prepush.sh "$(jj log --no-graph -r @- -T commit_id)" origin/main`.
  It checks the named commit in a private worktree, not your working tree or index, so commit the change first.
  Its status is 0 for a pass, 1 for a FAIL and 3 for an incomplete run.
  As each group finishes, it prints one verdict line per target and per configuration, then ends the run with `native evidence: <dir>` and `prepush: PASS`, `prepush: FAIL` or `prepush: INCOMPLETE`.
  It needs bash 4.4 or later, git 2.31 or later, Python 3.10 or later with PyYAML, `jq`, GNU coreutils (`timeout`, `mktemp`, `sha256sum`) and, for a run with an empty cache, `curl` and network access to the release assets that `.github/ci-tools.yaml` names: it installs its own bazelisk and Bazel from those rows into its cache (`PREPUSH_CACHE`, by default `~/.cache/legion-prepush`) and uses no Bazel on `PATH`.
  CI's `ubuntu-24.04` runner has bash 5.2.21, git 2.56.1, Python 3.12.3, jq 1.7.1 and curl 8.5.0; the worker image, on Debian trixie, has bash 5.2.37, git 2.47.3, Python 3.13.5 with PyYAML 6.0.2, jq 1.7.1 and curl 8.14.1.
  The push step in a pod also runs `setsid` (util-linux) and `pkill` and `ps` (procps), which the image installs.

- These checks run in CI alone, and no local run replaces them:
  the secret term-list scan of `.github/workflows/private-names.yaml` (reads the deployment's secret term list in CI's trusted environment; public private-name checks run locally);
  `pr-title` (`.github/scripts/pr-title-check.sh`, which reads the pull request's live title, body, branch, commits, comments and reviews from GitHub's GraphQL API);
  `priority-conflicts` (`.github/scripts/priority-conflicts.sh`, which reads every open approved or queued `priority` pull request from GitHub's GraphQL API);
  `check_ci_images_package` (`.github/scripts/check-ci-images.sh package`, which reads `ghcr.io/cybermonklabs/legion/ci` after CI's `changes` job mirrors new image rows; the offline `check_ci_images_tree` runs locally);
  `changelog-fragments` (`.github/scripts/check-changelog-fragments.py`, warning-only, which lists live `refs/heads/legion/*` branches on `origin` with `git ls-remote`);
  `gh-read.test.sh --runner-worker` in the `lint` job (checks live GitHub Actions `Runner.Worker` process ancestry, which no Bazel child process has);
  and `//docs/site:build` (boots Dispatch, PostgreSQL and Chromium for documentation screenshots beside its built-site scan).

- In and outside a pod, run the tests that cover the change once on the commit before its push, wait for each result and fix each failure:
  compile each Go package that holds a changed file, with its test files, with `go vet` of those packages;
  run each covering Go test with `go test -count=1 -v -run '^<name>$' <package>` from its package's module;
  and run each covering Bun test with `bun test <file>`.
  A compile failure, a failing assertion, a skip, a pattern that runs no test (`no tests to run`) and a test that did not finish are never a pass.
  A change that no test covers says so in the pull request's body and claims no test coverage.
  A test that needs PostgreSQL uses the server of `LEGION_TEST_PG_DSN`.
  A test that needs a service the machine lacks, such as the four `pg_stat_statements` tests of `envoy-go-race-impossible`, runs in CI: name it and its service in the pull request's body, and its head is approved only after CI's pass of that test.

- CI runs the suites once: before a push, run no CI job's suite, no whole module's tests, no whole Postgres-backed package and no browser suite, start no second database server and use no Docker.

- Push a complete batch of fixes, not one fix at a time.

- Never run a failed check again to get a pass.
  A job runs again only for an infrastructure failure that its log shows, and a test that failed and passed on the same code goes to its owner as a defect.

- Take a pull request out of the merge queue, or enter the same head again, only for a fault of that entry: its head must change or conflicts, its design gate closed, or the architect ends a child whose pull request must not land; once per head when GitHub holds a clean entry unmergeable with no group, or unmergeable on a merge group whose failed required check was not the entry's fault; once per head after the queue removed it for a conflict with an entry ahead of it, when the head no longer conflicts with `main`'s tip; and once per removal when the queue removed it for a failed check that was not its fault.
  The controller's move of a P0 to the front stays.
  A reorder is no such cause.

## Reviews and replaced pull requests

- A session that reviews a pull request outside Legion reviews the whole change in its first round.
  A finding in a later round names the earlier fix, or the changed caller, dependency or requirement, that introduced or exposed it; otherwise it gives the fact that explains why the earlier round missed it.
  An admission alone is no explanation.
  Each review ends with the `legion` footer, naming the full head the review read, `phase` `"review"`, its `verdict` (`"pass"` or `"changes"`), and `started_at`, read from a clock when the review starts: `<!-- legion: {"phase":"review","verdict":"pass","head":"<full commit>","started_at":"<UTC time>"} -->`.
  GitHub's review state is no verdict.

- A pull request that replaces another writes `Replaces #N` in its body, and the closing comment of the old one writes `Superseded by #N`, each naming the other's number.
  A control pull request, one that is not meant to merge, writes `Control: <purpose>` in its first body.
