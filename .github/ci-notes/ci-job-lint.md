# Notes for the lint job's steps

The derivations and the history of `.github/workflows/ci-job-lint.yaml` and of the checks its steps run.
Each `# why:` line that points into this file names the section below that holds the derivation or the record its rule rests on.
A value's own arithmetic stays beside the value.

## Which steps run in the pool, and in which group

lint queues its six independent check commands through the harness pool, longest first,
each multi-line script an exported shell function as in envoy-go-build, in two groups.
Three are queued after checkout, Setup Bun, `bun install`, the base step, the base-commit fetch
and setup-bazel: the install gives them node_modules; on a merge group the base
step finds main's commit under the group and fetches it; the fetch step fetches each base commit
the daemon API contract check, ShellCheck and the quality report compare with that the checkout
lacks; and setup-bazel puts bazel on the PATH. The two fetch steps are the job's only fetches with a depth, and they run one after the other, so
no pooled command fetches with a depth. Three are queued after setup-go and the `go-notices` restore,
since every command that runs `go` takes the PATH and cache they leave. The daemon API contract
check and ShellCheck share one pooled command: the contract check runs only while `JOB_STATUS` is
`success`, then ShellCheck whatever the contract check did, and the command fails when either
failed.

lint-fast queues its twenty-two commands the same way, in two groups.
Twenty-one are queued after checkout, Setup Bun, `bun install` and the bun.lock check: the install
gives them node_modules, and the bun.lock check rewrites bun.lock, which
check-playwright-version.sh and the tree-wide scans read.
gofmt is queued after setup-go, since it takes the PATH setup-go leaves.
Its wait comes before "Keep the bun test reports", since the worker tar test runs in its pool.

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
Both waits come after them, before the quality-report upload and check-run post.

## Which checks run on a pull request

A job whose pull-request time at the 90th percentile exceeds 10 minutes runs in the merge group only, and a faster job runs on both (dispatch://INFRA-6469, R4).
`lint` is above that line, so `.github/ci/pull-request-held-back.json` holds it back and its own `if:` skips a pull request.
The measure: the last 200 runs of `ci.yaml` on a pull request created before 2026-12-11, when `lint` still ran on every pull request (created 2026-12-10 21:42Z to 23:59Z).
144 of them had a `lint / lint` job that a runner held, and 129 of those ended in success or failure; the other 15 were cancelled by a newer push.
Each job's time is its `completed_at` less its `started_at`.
Over those 129, by nearest rank, the median is 11.2 minutes and the 90th percentile 13.3 minutes, and 71% took more than 10.

With `lint` in the merge group only, a fault one of its checks finds fails a merge group and every pull request in it, and the group is built again.
So the checks that end in seconds and read the checkout alone run in lint-fast, which has no `if:` of its own and runs on the pull request and in the merge group.
Each check is in one of the two jobs, so a merge group runs each of them once.
Two of them failed merge groups after the hold: the tree half of `.github/scripts/check-ci-images.sh` refused a Postgres image no row named (group 71, run 49239033676), and `.github/scripts/check-ci-tools.sh` refused release URLs no row named (group 72, run 49263173890).
In the harness pool of 11 green pull-request runs of `lint` on 2026-12-10, each command lint-fast runs took at most 25 seconds: the slowest were the image build inputs check (21 s at the median, 25 s at most), the names census (17 s, 18 s), the worker tar test (14 s, 15 s) and gofmt (7 s, 22 s).

These stay in `lint`, each for a reason of its own: the daemon API contract check and ShellCheck, which compare with a base commit (41 s at the median, 310 s at most); the image trigger check, the test inventory, the Gazelle diff and the inventory cases, which load Bazel's graph (the image trigger check alone 169 s at the median); Biome over the whole tree (41 s, 104 s); the release notices and the release-path check, which read Go's module cache (the notices 261 s, 918 s); the boundary step (179 s); the quality report; and the citation check, until a change that deletes it lands.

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

The step runs in the lint-fast job, which runs on every pull request and merge group (its caller, `lint`, is in ci-ok's `always_run` class, and the job has no `if:` of its own), and no Bazel unit selects it.
On a change that touches neither file it costs two file reads.
The harness `.github/scripts/check-azure-cli-lock.test.sh` holds each refusal, and its target `//.github/scripts:check_azure_cli_lock_test` runs in the test job's unit.
It runs the check with every proxy and package index pointed at a closed port and with stand-ins for uv, pip, pip3, curl and wget first on `PATH`: none of them is called.

## The full-tree Gazelle check

Lint runs `bazel run --config=ci //:gazelle -- -mode=diff` once, over every Go package, in the merge group and the daily run; the `lint` job skips a pull request ([which checks run on a pull request](#which-checks-run-on-a-pull-request)).
It does not filter packages by the changed paths and does not write into the checkout.
A difference or a failed Gazelle command fails lint and therefore ci-ok.
The fix is `bazel run //:gazelle` from the repository root, followed by committing the BUILD.bazel files it writes.
It runs in the pool, first in the command queued after the `go-notices` restore and before the inventory cases, with the caches ci-caches.yaml fills, and before the pool's wait.
