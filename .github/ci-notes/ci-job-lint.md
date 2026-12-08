# Notes for the lint job's steps

The derivations and the history of `.github/workflows/ci-job-lint.yaml` and of the checks its steps run.
Each `# why:` line that points into this file names the section below that holds the derivation or the record its rule rests on.
A value's own arithmetic stays beside the value.
The workflow's other `# why:` lines name `.github/ci-notes/ci.md`.
The harness pool itself, its wait and its record, is `.github/ci-notes/ci.md#the-harness-pool`.

## Which steps run in the pool, and in which group

lint queues its thirty independent check commands through the harness pool, longest first, each
multi-line script an exported shell function as in envoy-go-build, in two groups. Twenty-five are
queued after checkout, the `ci-filters` download, Setup Bun, `bun install`, the bun.lock check, the
base step and the base-commit fetch: the install gives them node_modules; the bun.lock check rewrites
bun.lock, which check-playwright-version.sh and the tree-wide scans read; on a merge group the base
step finds main's commit under the group and fetches it; and the fetch step fetches each base commit
the daemon API contract check, ShellCheck and the quality report compare with that the checkout
lacks. Those two steps are the job's only fetches with a depth, and they run one after the other, so
no pooled command fetches with a depth. Five are queued after setup-go, the `go-notices` restore
and the two retried Go module downloads (.github/ci-budgets.md#the-retries-note), since every command
that runs `go` takes the PATH and cache they leave. The daemon API contract
check and ShellCheck share one pooled command: the contract check runs only while `JOB_STATUS` is
`success`, then ShellCheck whatever the contract check did, and the command fails when either
failed. The citation check's test and check share one command (`&&`, so the check runs only when its
test passes). The quality report's build, the boundary step and the report's worktree step stay
plain steps after those five are queued, and the report runs in a second pool of its own
(`$RUNNER_TEMP/harness-pool/quality`, `--minutes 15`) with its own `continue-on-error` wait after
the job pool's wait, so it overlaps the required checks without entering their verdict. Both waits
come before the quality-report upload and check-run post, and before "Keep the bun test reports".
On a pull request, the listing of its changed Go packages and the Bazel setup are plain steps after
the report is queued, and the Gazelle check runs after the job pool's wait
(#the-gazelle-check-of-a-pull-requests-go-packages).

<a id="the-notices-step-whose-script-the-gate-does-not-read"></a>

## The notices step and the go-licenses install its script retries

`Check every Go release archive's third-party notices can be written and the cross-built commands
compile` runs `.github/scripts/go-release-notices.sh`, which runs `scripts/go-third-party-notices.sh`
for every release target in three modules. That script installs go-licenses through
`.github/scripts/ci-retry.sh` at the 180 s module bound, 5 x (180 + 5) + 150 = 1075 s, and only where its
`$tool` is not already executable. The tool's directory is named by the go-licenses version and
the host's Go version, and the three modules name one Go, 1.27.3, so every call after the first
finds that build and fetches nothing, and the step waits for one ladder.
The budget is derived by hand: the ladders beside the
step's measured duration, 132 s at most over its 28 runs in the 40 successful ci.yaml runs created
from 2026-11-21T07:52Z to 08:57Z (job 136791133115 of run 44885569301).

The script also runs `.github/scripts/release-push.sh legion-targets` (main's #5206) for the list
of legion targets its first loop builds, so the step carries that script's whole arithmetic, as
.github/ci-budgets.md#the-budgets-note prices a step whose `run:` reaches a script: charge a
fetch for each of `leak_guard`'s seven syntactic call sites, 7 x (5 x (60 + 5) + 150) = 3325 s,
as every other step that runs release-push.sh carries it
(.github/ci-notes/release.md#the-release-jobs-budgets). This is a budget charge, not seven observed fetches.
132 + 1075 + 3325 = 4532 s -> 76 min is the step's own retry arithmetic; inside `lint`'s
30-minute `main` limit (`.github/ci-budgets.md#the-budgets-note`), the step takes its floor, above
the 7 minutes that fit: its 7-day maximum of 721 s (job 145092780015) plus the 188.9 s ladder of a
Go module download -> 16 minutes.
Main's #7133 queues the step's script in the harness pool, so those 16 minutes are the pool
entry's own bound, `start --minutes 16`, which bounds the script from its own start as a step's
`timeout-minutes` bounded the step; the step only queues it and carries no limit of its own.

## The version-path check and its two runs of release-push.sh

The step after the notices step, `Check the legion release's version paths cover every package
the binary links`, runs `.github/scripts/check-legion-release-paths.sh`, which runs
`release-push.sh` twice (`legion-targets` and `version-paths`), giving retry arithmetic of
2 x 3325 = 6650 s -> 111 min. Inside `lint`'s 30-minute `main` limit, it is cut to the most that
fits (5 minutes), the pool entry's own bound, `start --minutes 5`, since main's #7133 queues it in
the harness pool as it does the notices step; gh-read.sh's waits in it stay within the job's limit.

## Why the quality report reads a worktree of HEAD

The quality report's tools write the tree they read: on a change that reaches the dashboard's
composite TypeScript programs, tsc's adapter (`tools/quality/internal/tools/tsc.go#tscBuild`) cleans
and builds `packages/dispatch/.tsbuild/`, and `tools/quality/internal/tools/jsenv.go#PrepareJS` runs
`bun install --frozen-lockfile` and builds packages/contracts. In the job's checkout, which
`tools/quality/cmd/quality/report.go#headTree` takes for the head side when HEAD is the head, as on
a pull request, those writes would race the pooled required checks that read the checkout:
`check-ts-filters` lists `packages/dispatch/.tsbuild/` when it exists. So the plain step
`quality-head` makes a worktree of HEAD under `$RUNNER_TEMP/quality-head` before the report is
queued, and the report reads it through `--repo`. The report takes the worktree for the head, since
its HEAD is the head, and reads its base, the head's first parent, from the object store the two
trees share. The step writes the worktree and `.git/worktrees/quality-head`, which no pooled command
reads. The cost is the worktree's checkout of the tree, in that step, and, when tsc,
dependency-cruiser or Knip run, an install into the worktree, in the report's pool. An order that
held the report behind `check-ts-filters` would cover only the readers named today, and
`.github/scripts/harness-pool.sh` holds no entry behind another.

## Why the boundary step ends before the quality report starts

The boundary step, "Dispatch reaches Envoy through public packages", installs golangci-lint with
`GOBIN="$RUNNER_TEMP/quality-cache/golangci-lint-<version>" go install`, which writes the binary into
that directory, and runs it. The quality report runs golangci-lint from the same directory
(`tools/quality/internal/run/env.go#DefaultCache`), and where no binary is there it builds one in a
staging directory, deletes the directory and renames the staging directory onto it
(`tools/quality/internal/tools/golangci.go#golangciInstall`). So a report that started during the
step's install could delete or replace the binary the step then runs, or run one the install had
not finished writing. Each golangci-lint run also takes a lock, `golangci-lint.lock` in the
temporary directory, and a second run that cannot take it within 5 seconds fails with "parallel
golangci-lint is running" (`acquireFileLock` in golangci-lint v2.15.0's `pkg/commands/run.go`):
neither the step nor the report passes `--allow-parallel-runners`. Run at once, the two could fail
the required step. So the step is a plain step after every pooled command is queued and before the
worktree and report steps, as the report's build is: it runs while the pool works, it ends before
the report starts, and the report finds the binary it left and builds none. The pool holds no entry
behind another (`.github/scripts/harness-pool.sh`), so a pooled step could not be held ahead of the
report. The cost falls on a pull request, where the report runs: the report starts later by the
step's time, 63 to 86 seconds in main's merge-group runs 47610493585, 47610495976 and 47607816069.
A merge group runs no report, and there the step only overlaps the pool.

## Why every buildx step skips the builder's teardown

`.github/scripts/check-action-pins.sh` holds every `docker/setup-buildx-action` step of the repository to `cleanup: false` under `with:`.
With the default, `cleanup: true`, the action's Post step removes the builder it made (`docker buildx rm`) once every other step of the job has run.
Every job of this repository runs on a GitHub-hosted runner, which GitHub discards when the job ends, so that teardown spends time on a machine GitHub deletes.
With `cleanup: false` the builder goes with the runner.
The worker image's build measured the teardown at 57 s ([its section](ci-job-worker-image.md#why-the-builder-skips-its-teardown)).
The check holds every buildx step, so a new image build does not bring the teardown back.

The action reads the input with `core.getBooleanInput('cleanup')` ([its source at the pinned commit](https://github.com/docker/setup-buildx-action/blob/f87e5991a6d7451dcb8d9637bfbc97413f497069/src/context.ts)).
The check uses YAML 1.2 boolean literals.
The Actions runner's [YAML reader](https://github.com/actions/runner/blob/59540b3eb0fc69115cf94026fb3e68786b49af02/src/Sdk/DTPipelines/Pipelines/ObjectTemplating/YamlObjectReader.cs) also resolves plain scalars with that schema.
`getBooleanInput` accepts the strings `false`, `False` and `FALSE`, with surrounding whitespace trimmed.
The check accepts those quoted strings and their plain YAML 1.2 boolean forms.
It refuses missing `cleanup`, which takes the action's default `true`, and all other values.
In particular, `no` and `off` must not become accepted false values through PyYAML's YAML 1.1 resolver.

A refusal in a workflow names the job.
A step anchored in one job (`&name`) runs again in each job that aliases it (`*name`), so the check reads it once in each.
`.github/workflows/release-envoy-listener.yaml` runs its one builder step so, in the Envoy image's job and again in the merge-window image's job.

## Why the Azure CLI lock check reads two files on every change

`.github/scripts/check-azure-cli-lock.sh` holds `packages/daemon/docker/azure-cli/requirements.txt`, the lock the worker image installs azure-cli from, to `packages/daemon/docker/azure-cli/requirements.in` beside it.
The lock must pin each requirement at the version requirements.in names, and its header must record the compile command that requirements.in's comment gives.
The image installs the lock with `--require-hashes`, which proves that the image installs what the lock names, not that the lock matches requirements.in.
A pin raised in requirements.in with no new lock would still build the old azure-cli, and the hash check alone does not detect that mismatch.

The check compares the pins and the compile command that the two files already hold, as text, and reads no other file.
It resolves nothing from PyPI and starts no uv, pip or other program.
The check refuses the ways the two files drift apart: a pin edited in one file and not in the other, a requirement the lock does not pin, and a lock written by another compile command.
It does not resolve the lock's transitive dependencies again, as the compile command would.
Whether the lock is still what the compile command would write today is settled when a bump runs the command again.

The two commands are compared with each run of whitespace read as one space.
uv indents the command it records in the lock's header with spaces of its own (`#    uv pip compile`), and requirements.in's comment indents it with others.

The step runs in the lint job, which runs on every change (ci-ok's `always_run` class), so the check runs on every pull request and merge group and needs no path filter.
On a change that touches neither file it costs two file reads.
`.github/scripts/check-azure-cli-lock.test.sh`, in the test job, holds each refusal, and runs the check with every proxy and package index pointed at a closed port and with stand-ins for uv, pip, pip3, curl and wget first on `PATH`: none of them is called.

## The Gazelle check of a pull request's Go packages

`.github/scripts/gazelle-changed-packages.sh` runs `bazel run --config=ci //:gazelle` on the checkout, in write mode, and fails when the BUILD.bazel of a Go package the pull request changes is not the one Gazelle writes.
The fix it prints is the one command: run `bazel run //:gazelle` from the repository root and commit the BUILD.bazel files it writes.

The packages are the directories of the `.go` files that `git diff --no-renames --name-only HEAD^1 HEAD` lists, each one that still exists in the checkout.
`--no-renames` names both sides of a move, so a file moved out of a package checks the package it left as well as the one it joined.
The root `BUILD.bazel` holds `gazelle:exclude` paths and globs, and they are applied to the changed files before the listing or setup.
Each value and its descendant form use Git's `:(exclude,glob)` pathspecs: `**` matches zero or more directories, and an excluded directory's contents stay excluded.
This leaves Go fixtures under `testdata`, sources under `node_modules`, and `tools/` and `packages/envoy/infra/`, which use their own Go workspaces, outside the check.
HEAD is the merge commit GitHub builds the run on and HEAD^1 the base branch's commit under it, so the diff is the pull request's own change, and main's commits since the branch's base are no part of it.
The step "Fetch the base commits the daemon API contract check, ShellCheck and the quality report read" fetches HEAD^1 one commit deep without blobs, and the diff compares trees alone, so the check fetches nothing.
The checkout grafts HEAD's parents away, so the script reads them off `git cat-file commit HEAD`, as `.github/scripts/check-daemon-api-contract.sh#merge_ref_parent` does, and refuses a HEAD with fewer than two parents.

After Gazelle, `git status --porcelain --untracked-files=all` over each of those packages' BUILD.bazel files lists both ways a change can lack Gazelle's output: a BUILD.bazel Gazelle edited, and one it wrote for a new package that has none.
The check prints the diff and each new file whole.
Gazelle writes the whole tree, and the check reads only those files, so a package on main that is already stale fails no pull request that leaves it alone.
Staleness that two pull requests make only together, each passing on its own, is written by the next pull request that touches the package.
Write mode and `git status`, not `-mode=diff`: at gazelle v0.54.0, `-mode=diff` exits 1 both when it finds a difference and on any failure (`cmd/gazelle/main.go`), so a Gazelle that failed would read as a difference, where here Gazelle's own failure fails the step as a failure.

It runs on a pull request alone, never in a merge group: it is the pull request's own change it holds, and a merge group's HEAD is no merge ref of one pull request.
It is a plain step, in neither pool and with no `continue-on-error`, so its exit status fails lint, and with it ci-ok.
Gazelle writes into the checkout, which the pooled checks read (Biome's whole-tree check and the tree-wide scans among them), so the step runs after the job pool's wait, and before the quality report's, so it overlaps the report's end; the report reads its own worktree.

The listing, `gazelle-changed-packages.sh --list`, is a plain step after the quality report is queued, and so is `.github/actions/setup-bazel`, which runs only where the listing names a package: a pull request that changes no covered `.go` file runs no Bazel and restores no Bazel cache.
The setup comes after every step that runs `go`, since it writes `$GITHUB_ENV` and `$GITHUB_PATH`, and runs while the pool works, so its fetches and restores add nothing to the job's time but where they outlast the pool.
If setup fails, the job stays failed and the Gazelle check does not run; when setup is skipped because no covered Go package changed, the check still prints that fact.
It restores the two caches `.github/workflows/ci-caches.yaml`'s bazel job fills on main (.github/ci-notes/ci-caches.md#the-bazel-caches-lint-restores), so Gazelle runs from a build Bazel already holds: 6 to 11 s, where Gazelle's build from an empty cache took 195 s.
The step's 10 minutes are about three times that cold build.

`.github/scripts/gazelle-changed-packages.test.sh`, in the test job, holds each verdict over fixture merge commits checked out as lint's checkout is, with a stand-in Bazel: a prepared change passes, a Go file added without its rule and a new package without its BUILD.bazel fail, a stale package the change leaves alone passes, a Gazelle that fails fails the check, a change with no covered `.go` file runs no Bazel, and a HEAD with one parent is refused.
Excluded-file additions, deletions and moves run with a failing Bazel stand-in, so invoking Bazel would fail the case; mixed edits and moves across the exclusion boundary keep only the covered side.
