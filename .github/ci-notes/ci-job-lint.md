# Notes for the lint job's steps

The derivations and the history of `.github/workflows/ci-job-lint.yaml` and of the checks its steps run.
Each `# why:` line that points into this file names the section below that holds the derivation or the record its rule rests on.
A value's own arithmetic stays beside the value.
The workflow's other `# why:` lines name `.github/ci-notes/ci.md`.
The harness pool itself, its wait and its record, is .github/ci-notes/ci.md#the-harness-pool.

## Which steps run in the pool, and in which group

lint queues its twenty-nine independent check commands through the harness pool, longest first,
each multi-line script an exported shell function as in envoy-go-build, in two groups.
Twenty-four are queued after checkout, Setup Bun, `bun install`, the bun.lock check, the base step,
the base-commit fetch and setup-bazel: the install gives them node_modules; the bun.lock check rewrites
bun.lock, which check-playwright-version.sh and the tree-wide scans read; on a merge group the base
step finds main's commit under the group and fetches it; the fetch step fetches each base commit
the daemon API contract check, ShellCheck and the quality report compare with that the checkout
lacks; and setup-bazel puts bazel on the PATH. The two fetch steps are the job's only fetches with a depth, and they run one after the other, so
no pooled command fetches with a depth. Five are queued after setup-go, the `go-notices` restore
and the two retried Go module downloads (.github/ci-budgets.md#the-retries-note), since every command
that runs `go` takes the PATH and cache they leave. The daemon API contract
check and ShellCheck share one pooled command: the contract check runs only while `JOB_STATUS` is
`success`, then ShellCheck whatever the contract check did, and the command fails when either
failed.

The steps that ask Bazel about the tree are two of those commands, and each runs its checks one
after another.
The image trigger check and `bazel/test-inventory.sh` run no go command, so their command is queued
in the first group: the graph's first load, most of the image trigger check's time, runs while
setup-go and the `go-notices` restore run.
The Gazelle diff and the inventory cases of `.github/scripts/ci-bazel-jobs.test.sh` are the second
command, queued after the restore: the Go name lists case runs go through
`.github/scripts/go_build_tags.py`, which can fetch a toolchain into the module cache the restore
extracts into.
One Bazel server runs one command at a time, and a second command waits for the first, so a
bound that started before such a wait would count it.
So the first command holds `$RUNNER_TEMP/bazel-server.lock` (`flock`) while it runs, and the second
takes that lock before its first Bazel command; each check's bound (2 minutes for the test
inventory, 4 for the Gazelle diff, 10 for the inventory cases) is a `timeout` from that check's own
start, and the second command has no bound of its own, so the wait for the lock is bounded by the
job's.
The first command is queued second of the first group and starts at once, long before the second
is queued, so it takes the lock first.
Each command fails when any of its checks failed, and runs the checks after a failed one.
The second command is named by the inventory harness's path, as the pool's harness commands are,
so its record reads as that harness's verdict (`.github/scripts/go_cpu_record.py#POOL_GROUP`).
As plain steps after the boundary step, the four ran after every other step: on 40 pull-request
runs they took 3.4 minutes at the median, the image trigger check 198 seconds of it, while the
pool had already ended its last command.

The steps after the commands that run go are queued are plain steps, and they run while the pool works.
The boundary step, the quality report's build and the report's worktree step come next, and the
report runs in a second pool of its own (`$RUNNER_TEMP/harness-pool/quality`, `--minutes 15`) with
its own `continue-on-error` wait after the job pool's wait, so it overlaps the required checks
without entering their verdict.
Both waits come after them, before the quality-report upload and check-run post, and before
"Keep the bun test reports".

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
the 7 minutes that fit: its 7-day maximum of 1095.1 s (job 150503871441, the lint job of run
48932021712, on `main`'s tree after #7574) plus the 188.9 s ladder of a Go module download ->
22 minutes.
Main's #7133 queues the step's script in the harness pool, so those 22 minutes are the pool
entry's own bound, `start --minutes 22`, which bounds the script from its own start as a step's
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
a pull request, those writes would race the pooled required checks and the Bazel steps that read
the checkout: the Bazel graph's `glob(["**"])` of each package's `all_files` reads every file under
`packages/dispatch`, `packages/dispatch/.tsbuild/` among them once it exists. So the plain step
`quality-head` makes a worktree of HEAD under `$RUNNER_TEMP/quality-head` before the report is
queued, and the report reads it through `--repo`. The report takes the worktree for the head, since
its HEAD is the head, and reads its base, the head's first parent, from the object store the two
trees share. The step writes the worktree and `.git/worktrees/quality-head`, which no pooled command
reads. The cost is the worktree's checkout of the tree, in that step, and, when tsc,
dependency-cruiser or Knip run, an install into the worktree, in the report's pool.
When tsc runs, it also copies each prepared side, including installed dependencies, into a sibling
twin (`tools/quality/internal/tools/tsc_identity.go#tscSnapshot`).
An order that held the report behind the Bazel steps would cover only the readers named today,
and `.github/scripts/harness-pool.sh` holds no entry behind another.

## Why the boundary step ends before the quality report starts

The boundary step, "Dispatch reaches Envoy through public packages", and the quality report share the compatible cache key `golangci-lint-<version>-<goversion>` under `$RUNNER_TEMP/quality-cache`, so the report finds the binary the step left and builds none (`tools/quality/internal/run/env.go#DefaultCache` and `tools/quality/internal/tools/golangci.go#golangciInstall`).
A version-only directory, or one for another Go version, would not be reused.
The [boundary check's note](ci.md#dispatch-reaches-envoy-through-public-packages) describes the atomic install and Go settings.

Atomic installation prevents a partial binary: both installers rename a staging directory into place only after the build succeeds.
If the two ran at once, either could still replace that directory before the other starts its binary, and golangci-lint does not allow concurrent runs without `--allow-parallel-runners`.
Each run takes `golangci-lint.lock` in the temporary directory.
A second run fails after 5 seconds with "parallel golangci-lint is running" (`acquireFileLock` in golangci-lint v2.15.0's `pkg/commands/run.go`).
Neither the boundary step nor the quality report passes `--allow-parallel-runners`, so concurrent runs could fail the required step.
The boundary step is a plain step after every pooled command is queued and before the worktree and report steps, as the report's build is: it runs while the pool works and ends before the report starts, running `prove` and then the lint.
The pool holds no entry behind another (`.github/scripts/harness-pool.sh`), so a pooled step cannot enforce this order.

On a pull request, the report starts later by the boundary step's duration.
The step took 63 to 86 seconds in main's merge-group runs 47610493585, 47610495976 and 47607816069.
Those timings measure the boundary step only, not the quality report.
A merge group runs no report, so there the boundary step only overlaps the pool.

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

The step runs in the lint job, which runs on every change (ci-ok's `always_run` class), so the check runs on every pull request and merge group, and no Bazel unit selects it.
On a change that touches neither file it costs two file reads.
The harness `.github/scripts/check-azure-cli-lock.test.sh` holds each refusal, and its target `//.github/scripts:check_azure_cli_lock_test` runs in the test job's unit.
It runs the check with every proxy and package index pointed at a closed port and with stand-ins for uv, pip, pip3, curl and wget first on `PATH`: none of them is called.

## The full-tree Gazelle check

Lint runs `bazel run --config=ci //:gazelle -- -mode=diff` once, over every Go package, on both pull requests and merge groups.
It does not filter packages by the changed paths and does not write into the checkout.
A difference or a failed Gazelle command fails lint and therefore ci-ok.
The fix is `bazel run //:gazelle` from the repository root, followed by committing the BUILD.bazel files it writes.
It runs in the pool, first in the command queued after the `go-notices` restore and before the inventory cases, with the caches ci-caches.yaml fills, and before the pool's wait.

## The bound of the inventory cases

The pooled command that runs the Gazelle diff then runs the inventory cases of `.github/scripts/ci-bazel-jobs.test.sh` under `timeout 10m`, from their own start.
Six of the cases took 202 s in a pod of two shared CPUs (17, 14, 2, 26, 35 and 108 s), once each case asks Bazel a few whole-graph queries in place of one a pattern, a job, a unit or an input.
The other two took 38 s (every-test-target-in-a-unit) and 27 s (step-directories-declared) in the same pod, and ignored-directories-untracked reads git ls-files and REPO.bazel alone, in under 1 s.
10 minutes leaves a cold runner's first load of the graph its room: the image trigger check took 113 s of such a load, cold.
