# Notes for the lint job's steps

The derivations and the history of `.github/workflows/ci-job-lint.yaml` and of the checks its steps run.
Each `# why:` line that points into this file names the section below that holds the derivation or the record its rule rests on.
A value's own arithmetic stays beside the value.
The workflow's other `# why:` lines name `.github/ci-notes/ci.md`.
The harness pool itself, its wait and its record, is `.github/ci-notes/ci.md#the-harness-pool`.

## Which steps run in the pool, and in which group

lint queues up to twenty-eight independent check commands through the harness pool, longest first, in three groups.
Twenty-two are queued after checkout, the ci-filters download, Setup Bun, bun install, the bun.lock check, the comparison base, the Dispatch module mode and the base's .gitattributes blob.
They are check-image-trigger-paths, daemon-api-contract, check-ts-filters, check-image-build-inputs, worker-tar-test, census-names, check-editor-imports, check-bun-version, check-playwright-version, check-bun-workspace-manifests, check-zod-version, check-gh-version, check-gitleaks-version, check-azure-cli-lock, check-ci-images-tree, check-action-pins, check-plugin-names, check-kept-for-one-release, check-fireevent-reasons, check-readers-place, check-release-credentials and changelog-fold-orphans.
The install gives them node_modules, and the bun.lock check finishes rewriting bun.lock before any pooled command reads it.
On a pull request the comparison base is the merge commit's first parent; on a merge group it is main's commit under the group.
The base and mode steps can fetch with a depth, so they finish before the pool starts and cannot contend with another depth fetch for .git/shallow.
The daemon API contract check, daemon-api-contract, is one pooled command, queued only on a pull request or a merge group and run only while `JOB_STATUS` is `success`; ShellCheck runs separately as a mise task.
One, ci-lint, is queued after setup-go and the install-mise action: it runs `mise run --continue-on-error ci:lint`, the eight check tasks of the root mise.toml that load no Go package, in one pooled command on every lint run (#the-check-tasks-of-the-root-misetoml).
It is queued before the `go-notices` restore, since neither the install nor those tasks write a path that the restore extracts: of Go, check:gofmt runs only `go env GOROOT`, to find gofmt.
Five are queued after the `go-notices` restore, since no Go command may write the module cache while the restore extracts into it: go-release-notices, check-legion-release-paths, nats-image-test, ci-citations and ci-lint-go.
The citation check's test and check share one command, ci-citations (`&&`, so the check runs only when its test passes).
ci-lint-go runs `mise run --continue-on-error ci:lint-go`, which is check:golangci-boundaries alone, after a plain step prepares that task's module dependencies.
The restore, the module step, go-release-notices, check-legion-release-paths and ci-lint-go run only when the `go_notices` filter matched or `changes` did not succeed.
setup-go, install-mise, the restore, the module step and both mise commands use `!cancelled()`, so an earlier failure does not hide the tasks' results.
The job's pool wait judges every queued command before "Keep the bun test reports".

## The check tasks of the root mise.toml

The root mise.toml is the one list of the lint job's linter and format checks.
The tasks are check:census, check:ci-tools, check:tool-pins, check:shellcheck, check:biome, check:gofmt, check:golangci-boundaries, check:actionlint and check:guide-line-breaks.
The group task ci:lint depends on eight of them, every check task but check:golangci-boundaries, and the lint job runs it on every lint run as `mise run --continue-on-error ci:lint`, which runs every task and fails naming each task that failed.
The group task ci:lint-go depends on check:golangci-boundaries alone, and the lint job runs it as `mise run --continue-on-error ci:lint-go` only when the `go_notices` filter matched or `changes` did not succeed.
That filter holds every input of the task (`.github/ci-gates/lint.go_notices.py#GATE`).
The group task check:fast depends on every check task of the file, all nine today, and a checkout runs it as `mise run check:fast` after the preparation in the root README.md's Development part.
No workflow step holds a copy of a task's command.

check:golangci-boundaries reports the `go run ./cmd/dispatch-modules` status for `check` or `check --exact`.
The status line names the mode.
It also reports `prove` and `golangci-lint`, with `not run` when pattern lookup fails or is empty.
Its final aggregate status is zero only if every required part succeeds.
The `check` and `prove` statuses are `go run` statuses, not necessarily the compiled program's exit codes.

mise.toml pins six aqua tools: golangci-lint 2.15.0, ShellCheck 0.11.0, actionlint 1.7.12, Conftest 0.71.1, ORAS 1.4.0 and jv 6.0.3.
mise.lock holds the release tarball of each, with its URL and checksum, for linux-x64, linux-arm64, macos-x64 and macos-arm64, so no tool is built from its Go module and the install needs no Go.
Go stays pinned by packages/daemon/go.mod, for gofmt and the boundary check's package loads, Bun by .bun-version, and Biome by package.json and bun.lock (.github/ci-notes/ci.md#why-biome-is-pinned).
The preparation is install-mise with a `tools` list of the tools the lint tasks run: shellcheck, actionlint, conftest and jv on every lint run, and golangci-lint too under the condition of the ci:lint-go step, `inputs.changes-result != 'success' || inputs.go_notices == 'true'`, which the list repeats.
ORAS stays pinned in mise.toml and mise.lock, and check:tool-pins and check:ci-tools read its pin and its entries, but no lint task runs it, so the lint job leaves it uninstalled.
The action installs no tool the list leaves out and runs no install of the whole lock.
The preparation runs each listed tool's first locked mise install, refuses checksum, extraction and local-write failures, and uses ci_tools_fetch for other failures.
Fallback extraction uses each archive's actual layout and MISE_LOCKED=1 mise link, so it needs no release API call or lock rewrite.

No task in the graph of ci:lint, ci:lint-go or check:fast installs or downloads anything, so a failed download is a failure of the preparation and never of a check.
The lint job prepares mise and the tools its tasks run, node_modules, the Go caches and module dependencies for ci:lint-go, the Dispatch module mode, and the comparison base with its .gitattributes blob.
Both mise steps set `MISE_TASK_CACHE=off`, so no task cache serves a stored verdict, `MISE_TASK_RUN_AUTO_INSTALL=false`, so `mise run` installs no missing tool, and `GIT_NO_LAZY_FETCH=1`, so Git fetches no missing object.
So a task starts while a pin the preparation left out, ORAS's, is uninstalled: at mise 2026.12.4, `mise run check:tool-pins` then installs, downloads and runs nothing of ORAS and prints nothing about its pin, and with the setting at its default the same command tries to download ORAS's release tarball, as the selected-preparation cases of .github/scripts/ci-tools-proof.test.sh measure.
Both also set MISE_AFFECTED_BASE, the base that check:census and check:shellcheck read, and the ci:lint-go step sets DISPATCH_MODULES_MODE, the mode of check:golangci-boundaries.
Each task whose tool can fetch runs with that fetch off: check:gofmt and check:golangci-boundaries run Go with `GOTOOLCHAIN=local`, check:golangci-boundaries with `GOPROXY=off` too, and check:guide-line-breaks runs `bun --no-install`.

A check task that declares `sources` also declares `outputs = []`.
With `sources` and no `outputs`, mise skips a task whose sources are unchanged since its last success, and so reuses an old verdict; with `outputs = []` it runs the task on every invocation.
check:gofmt, check:golangci-boundaries and check:actionlint declare `sources`, which then serve only `mise run --affected`, which selects tasks by them.
The lint job passes no `--affected`, so each of its mise commands runs every task of its group: ci:lint's eight on every lint run, and check:golangci-boundaries on every lint run that runs ci:lint-go.
No check task uses a `skip_if` command.

## check:tool-pins, a Conftest policy over the native TOML and YAML

check:tool-pins holds twelve manifest rows to mise.toml and mise.lock: golangci-lint, shellcheck, actionlint, conftest, oras and jv for linux-x64, and their -aarch64 pairs.
For each row it refuses a `version` that is not mise.toml's pin or mise.lock's version, a `digest` that is not mise.lock's checksum for that platform without its `sha256:` prefix, and a `primary` or `mirror_from` that is not mise.lock's URL for that platform.
It refuses a missing or doubled row, a pin, lock entry or platform entry that is missing or malformed, and an input that does not parse.
Each refusal names the row and its platform, and a refused comparison names both files' fields and both values.
The policy is rules/conftest/tool-pins/tool_pins.rego, with its tests beside it, and the task runs two commands:

```sh
conftest verify --policy rules/conftest/tool-pins --data .github/ci-tools.yaml
conftest test --combine --parser toml --policy rules/conftest/tool-pins --data .github/ci-tools.yaml mise.toml mise.lock
```

The first runs the policy's own tests, and the second holds the files.
`--parser toml` reads both mise files, since mise.lock is TOML too: Conftest 0.71.1 maps no parser to a `.lock` name, and `--parser` forces one parser on every input.
`--data` loads .github/ci-tools.yaml with Conftest's own YAML parser as `data.tools`, and `--combine` gives the policy both TOML files at once, which it tells apart by their paths.
The task copies no lock, reads no pin with a regular expression and reads no file through Conftest's `ignore` parser.
check:ci-tools runs the separate schema/Rego manifest gate once, over the native YAML manifest and worker Dockerfile with a checked preparation of the raw bytes of the other files it reads, and installs nothing.
install-mise builds each tool's mise spec from the same row's `primary` and `version`, so the policy also holds what install-mise asks mise for to mise.toml's pin.

## How a later change adds a check

A later check is a task of the root mise.toml and of no other file, and it runs its tool's own command with its configuration file in the repository.
The task goes in the `depends` of check:fast and in the `depends` of the `ci:<job>` group of the CI job that runs it: for the lint job, ci:lint, which runs on every lint run, or ci:lint-go, which runs under the `go_notices` filter.
A task in ci:lint loads no Go package and writes no path that the go-notices restore extracts, since it starts before that restore.
A task in ci:lint-go adds each of its inputs to the reads of `.github/ci-gates/lint.go_notices.py#GATE`, so that a change to any of them selects the filter and runs the task.
Its graph installs and downloads nothing: what it needs that a checkout lacks comes from a preparation step of that job, before the `mise run` command of its group, and a tool that can fetch runs with its fetch off.
Its tool is a pin in the tools table of mise.toml with mise.lock's entries for the four platforms, or a tool that the job already prepares.
A tool asset that a CI job installs is a row of .github/ci-tools.yaml with its second source, and a tool that install-mise installs from such a row is also named in install-mise's row step and in the policy of check:tool-pins, with its tool-fallback cases.
In the lint job, such a tool's name also joins the install-mise step's `tools` list: unconditionally for a task of ci:lint, and under the ci:lint-go step's condition for a task of ci:lint-go, since both mise commands install no tool the list leaves out.
A task with `sources` declares `outputs = []` with them.
.github/scripts/check-bun-version.sh refuses a line of mise.toml that starts with `bun `.
A second task that runs golangci-lint runs after check:golangci-boundaries, through its `depends`, or passes `--allow-parallel-runners` (.github/ci-notes/ci.md#dispatch-reaches-envoy-through-public-packages says why).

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
