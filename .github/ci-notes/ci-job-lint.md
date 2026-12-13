# Notes for the lint job's steps

The derivations and the history of `.github/workflows/ci-job-lint.yaml` and of the checks its steps run.
Each `# why:` line that points into this file names the section below that holds the derivation or the record its rule rests on.
A value's own arithmetic stays beside the value.

## Which steps run in the pool, and in which group

The required native pool runs ShellCheck, Biome, the file-class census and gofmt.
Setup and the base fetches finish before the first command is queued.
The Go setup and conditional `go-notices` restore finish before commands that run Go.
The boundary command remains a plain step and ends before the report-only pool starts.

After the required pool ends, the three dedicated graph units prepare native facts, run their single Bazel replay target and verify HEAD and tracked state.
Each uses the same Bazel launcher and output base across preparation and native execution; no enclosing test starts another Bazel command.
The catalog supplies one combined two-minute bound for the test inventory and ten minutes for the workflow graph, including preparation and the final gate.
The image-trigger unit has no separate step bound and retains the caller's enclosing bound.
Each invocation keeps its own native evidence, preparation and verification logs and phase exits.
The native follower alone decides check verdicts, and a known failure survives an incomplete gate or later cancellation.

After the required pool ends, the configured-plan action runs `lint/lint-checks`, `lint/daemon-api-contract` and the selected `lint/go-notices` population.
Their membership comes only from `.github/ci/configurations.json`.
The lint producer's existing pull-request hold remains unchanged.
The contract check (`.github/workflows/ci-job-lint.yaml#daemon-api-contract`) keeps its event gate and prepared base.
The release checks keep the `go_notices` gate and restored Go caches.
The actions still run after an earlier required check fails, unless the workflow is cancelled.

`lint/lint-checks` expands `//:lint_checks`, including the private copied-lock check and `//:gazelle_diff`, and includes the graph-record fixture harness as an ordinary quality test.
The lock check no longer rewrites the checkout's bun.lock before other checks read it.
The Gazelle test always executes over the full checkout.
The public-name job runs `lint/private-names` separately, with public-only mode set by its target.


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

`//.github/scripts:check_azure_cli_lock` belongs to `//:lint_checks` in the admitted lint producer.
Bazel can reuse its result when the two declared inputs do not change.
The harness `.github/scripts/check-azure-cli-lock.test.sh` holds each refusal, and its target `//.github/scripts:check_azure_cli_lock_test` runs in the test job's unit.
It runs the check with every proxy and package index pointed at a closed port and with stand-ins for uv, pip, pip3, curl and wget first on `PATH`: none of them is called.

## The full-tree Gazelle check

Lint runs `//:gazelle_diff` through `//:lint_checks` on admitted non-pull-request runs.
The test compares every Go package with Gazelle's output without changing the checkout or filtering changed packages.
A difference or a failed Gazelle command fails lint and therefore ci-ok.
The fix is `bazel run //:gazelle` from the repository root, followed by committing the BUILD.bazel files it writes.
It runs after the required pool and dedicated graph units, with the existing Bazel caches.
