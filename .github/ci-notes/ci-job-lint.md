# Notes for the lint job's steps

The derivations and the history of `.github/workflows/ci-job-lint.yaml` and of the checks its steps run.
Each `# why:` line that points into this file names the section below that holds the derivation or the record its rule rests on.
A value's own arithmetic stays beside the value.
The workflow's other `# why:` lines name `.github/ci-notes/ci.md`.
The harness pool itself, its wait and its record, is `.github/ci-notes/ci.md#the-harness-pool`.

## Which steps run in the pool, and in which group

lint queues up to five commands through the harness pool: its three mise groups, the release-notices build and the citation check's test.
Checkout, the `ci-filters` download, Bun's frozen install, the comparison base, the Dispatch module mode and the base's .gitattributes blob finish before any of them starts.
On a pull request the comparison base is the merge commit's first parent; on a merge group it is main's commit under the group.
The base and mode steps can fetch with a depth, so they finish before the pool starts and cannot contend with another depth fetch for .git/shallow.

ci-lint runs `mise run --continue-on-error --report-file "$RUNNER_TEMP/mise-report/ci-lint.json" ci:lint` on every lint run, queued right after setup-go and the install-mise action and before the `go-notices` restore.
Its tasks load no Go package and write no path that the restore extracts (`~/go/pkg/mod`, `~/.cache/go-build` and `~/.cache/legion`), so they need not wait for it.
Of Go, check:gofmt runs only `go env GOROOT`, to find gofmt, and check:image-trigger-paths and check:ts-filters read the changes job's filters through `CI_FILTERS_FILE`, so gen:ci-filters runs no go command.
The restore runs only when the `go_notices` filter matched or `changes` did not succeed.
Every later command that can write its paths is queued after it, since no Go command may write the module cache while the restore extracts into it.
After the restore, go-release-notices is queued under the same filter, and ci-citations-test, the citation check's harness, on every lint run.
Then, on every lint run, a plain step lists natsfloor's modules (`go -C packages/envoy list -deps ./natsversion/cmd/natsfloor`) with the job's module proxy, and ci-lint-after-restore runs `mise run --continue-on-error --report-file "$RUNNER_TEMP/mise-report/ci-lint-after-restore.json" ci:lint-after-restore`: check:nats-image and check:ci-citations, which build or run Go.
Where the restore is skipped, that step fetches natsfloor's modules alone, so a change that is not Go downloads no other module.
Last, under the `go_notices` filter, a plain step lists the modules of check:golangci-boundaries and of each legion target's `./cmd/legion`, and ci-lint-go runs `mise run --continue-on-error --report-file "$RUNNER_TEMP/mise-report/ci-lint-go.json" ci:lint-go`: check:golangci-boundaries and check:legion-release-paths.
setup-go, install-mise, the restore, both module steps and the three mise commands use `!cancelled()`, so an earlier failure does not hide the tasks' results.
The pool wait judges every queued command before the uploads.
The `mise-report-lint` artifact, kept on every run, holds each group's task report beside its `.commit` and `.base` files: ci-lint's and ci-lint-after-restore's on every run, and ci-lint-go's when that group ran.
It replaces the worker-tar and NATS-image checks' Bun event records.

## Why each moved check runs in the lint job, and in which group

The lint job runs on every change: no `changes` output gates it.
Several of its check tasks are in its groups for that reason.
check:bun-version and check:playwright-version run on every change rather than only on one that touches a package.
check:kept-for-one-release runs on every change because a marker of a thing kept for one release can be added or moved in any file.
check:changelog-fold-orphans refuses a fragment of an unlisted package on every pull request.
check:dispatch-census-names runs here because a file anywhere in the repository can break its second and fourth rules.
check:ci-citations runs here because a rename anywhere in the repository can break a citation (.github/ci-notes/ci.md#a-citation-names-a-symbol-never-a-line).
check:worker-tar and check:nats-image run here, on every change, and in no other job: the test job's bun test of scripts/e2e/lib leaves both files out, and the test job's filter does not select the worker image's tar sources.
check:ts-filters runs here because the ci-filters job has neither Bun nor node_modules, and because no `changes` output gates this job, so a change anywhere can start it.
check:image-build-inputs runs here because the image builds run only when a change reaches their inputs (the worker image's in a merge group alone) and after the merge.
Each of those runs in ci:lint or ci:lint-after-restore, on every lint run.
check:legion-release-paths runs here, in a job that holds no credential, and never in the release workflow.
It runs in ci:lint-go, under the `go_notices` filter, which names every Go and module file, the binary's package directories, release.yaml, the target list, the check and the two scripts it runs, so a change to any of its inputs runs it (`.github/ci-gates/lint.go_notices.release-paths.py#GATE`).

Some tasks need what earlier steps of the job prepare, and that decides their group.
check:ts-filters needs the frozen Bun install for its node_modules, and check:image-build-inputs needs it so that each build resolves its packages.
check:dispatch-census-names parses imports with the workspace's typescript, so it needs the install too.
No task of ci:lint needs more than the Go that setup-go leaves, the tools that install-mise installs, the install, the comparison base and the filters file, so ci:lint starts before the go-notices restore.
check:ci-citations reads each cited TypeScript and JavaScript file through the typescript package under node_modules, and each cited Go file through go run, so it needs the install and the Go setup.
Its go run is of a file outside any module that imports the standard library alone, with GOWORK=off, so it loads no module.
check:nats-image builds natsversion's natsfloor, so it needs the Go setup and natsfloor's modules, which the plain step before ci:lint-after-restore lists.
Both write Go's build cache, so ci:lint-after-restore starts after the go-notices restore, and so does the step that lists natsfloor's modules, which writes the module cache.
check:legion-release-paths runs `go list -deps ./cmd/legion` for each legion target with GOPROXY=off, so it needs the Go setup and every module those lists load.
The restored entry holds them, since ci-caches.yaml's notices job builds legion for every target, and the Go-filtered module step runs the same list for each target first, to fetch a module that a change adds.
That module step runs after the go-notices restore.
When the release-path check once ran before that restore, it filled the module cache, and tar refused to unpack the entry over each module file it had downloaded (Go makes them read-only), so the restore failed.
check:daemon-api-contract compares with the base the comparison-base step fetched before the pool started, so the check fetches no commit in the pool.

## The check tasks of the root mise.toml

The root mise.toml is the one list of the lint job's checks.
Its linter, format and policy checks are check:census, check:tool-pins, check:shellcheck, check:biome, check:gofmt, check:golangci-boundaries, check:actionlint and check:guide-line-breaks.
The lint job runs them and the moved checks above in three group tasks, each with `--continue-on-error` and `--report-file`, so every task of a group runs and each failure is named and recorded.
ci:lint holds every linter task but check:golangci-boundaries and every moved check but check:nats-image, check:ci-citations and check:legion-release-paths: the tasks that load no Go package, which run on every lint run, before the go-notices restore.
ci:lint-after-restore holds check:nats-image and check:ci-citations, which build or run Go, so they run on every lint run after that restore.
ci:lint-go holds check:golangci-boundaries and check:legion-release-paths, which run only when the `go_notices` filter matched or `changes` did not succeed.
That filter holds every input of both (`.github/ci-gates/lint.go_notices.py#GATE` and `.github/ci-gates/lint.go_notices.release-paths.py#GATE`).
The group task check:fast depends directly on every check task of every CI group, and a checkout runs it as `mise run check:fast` after the preparation in the root README.md's Development part.
No workflow step holds a copy of a task's command.

check:golangci-boundaries reports the statuses of `go run ./cmd/dispatch-modules check`, `go run ./cmd/dispatch-modules prove` and `golangci-lint` (`not run` if pattern lookup fails or is empty), then a final aggregate status of zero only if every required part succeeds.
The first two are `go run` statuses, not necessarily the compiled program's exit codes.

Locally, check:image-trigger-paths and check:ts-filters share gen:ci-filters, which writes `.cache/ci-filters/ci-filters.yaml` once per mise run when CI_FILTERS_FILE is unset or empty.
Both checks read that file through CI_FILTERS_FILE; a nonempty supplied value takes precedence, so CI keeps the changes job's artifact and gen:ci-filters generates nothing.
check:ci-filters keeps its own fresh computation because its check mode judges the filters themselves and reads no filters file.

mise.toml pins four tools once, each through mise's `aqua:` backend: golangci-lint 2.15.0, ShellCheck 0.11.0, actionlint 1.7.12 and Conftest 0.71.1.
mise.lock holds the release tarball of each, with its URL and checksum, for linux-x64, linux-arm64, macos-x64 and macos-arm64, so no tool is built from its Go module and the install needs no Go.
Go stays pinned by packages/daemon/go.mod, for gofmt, the boundary check's package loads and the Go that the other Go tasks build and list with, Bun by .bun-version, and Biome by package.json and bun.lock (.github/ci-notes/ci.md#why-biome-is-pinned).
The lint job's install-mise step, with `tools: locked`, runs each first `mise install --locked` of golangci-lint, ShellCheck, actionlint and Conftest itself, refuses on mise's `Checksum mismatch`, and on any other failure fetches the tool's row of .github/ci-tools.yaml through `ci_tools_fetch`; its `mise install --locked` of the whole lock then finds each tool in place.

No task in the graph of ci:lint, ci:lint-after-restore, ci:lint-go or check:fast installs or downloads anything, so a failed download is a failure of the preparation and never of a check.
In the lint job the preparation is the job's own steps: the install of mise and the four tools, `bun install --frozen-lockfile`, the go-notices restore, the natsfloor module step for ci:lint-after-restore and the module-dependency step for ci:lint-go, the mode that .github/scripts/dispatch-modules-mode.sh prints, and the comparison base with the blob of its .gitattributes.
All three mise steps set `MISE_TASK_CACHE=off`, so no task cache serves a stored verdict, `MISE_TASK_RUN_AUTO_INSTALL=false`, so `mise run` installs no missing tool, and `GIT_NO_LAZY_FETCH=1`, so Git fetches no missing object.
All three also set MISE_AFFECTED_BASE, the base that check:census, check:shellcheck and check:daemon-api-contract read and that each report's `.base` file records.
The ci:lint step sets CI_FILTERS_FILE, the changes job's filters, and the ci:lint-go step sets DISPATCH_MODULES_MODE, the mode of check:golangci-boundaries.
Each task whose tool can fetch runs with that fetch off: check:gofmt and check:golangci-boundaries run Go with `GOTOOLCHAIN=local`, check:golangci-boundaries with `GOPROXY=off` too, check:legion-release-paths, check:nats-image and check:ci-citations with `GOFLAGS=-trimpath`, `GOPROXY=off` and `GOTOOLCHAIN=local`, and check:guide-line-breaks runs `bun --no-install`.

A check task that declares `sources` also declares `outputs = []`.
With `sources` and no `outputs`, mise skips a task whose sources are unchanged since its last success, and so reuses an old verdict; with `outputs = []` it runs the task on every invocation.
check:gofmt, check:golangci-boundaries and check:actionlint declare `sources`, which then serve only `mise run --affected`, which selects tasks by them.
The lint job passes no `--affected`, so each of its mise commands runs every task of its group: ci:lint's and ci:lint-after-restore's on every lint run, and ci:lint-go's on every lint run that runs it.
No check task uses a `skip_if` command.

## check:tool-pins, a Conftest policy over the native TOML and YAML

check:tool-pins holds the eight rows of .github/ci-tools.yaml that are a second source of a mise tool to mise.toml and mise.lock: golangci-lint, shellcheck, actionlint and conftest for linux-x64, and their `-aarch64` rows for linux-arm64.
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
.github/scripts/check-ci-tools.sh holds each row to its own rules and reads neither mise file.
install-mise builds each tool's mise spec from the same row's `primary` and `version`, so the policy also holds what install-mise asks mise for to mise.toml's pin.

## How a later change adds a check

A later check is a task of the root mise.toml and of no other file, and it runs its tool's own command with its configuration file in the repository.
The task goes in the `depends` of check:fast and in the `depends` of the `ci:<job>` group of the CI job that runs it: for the lint job, ci:lint or ci:lint-after-restore, which run on every lint run, or ci:lint-go, which runs under the `go_notices` filter.
A task in ci:lint loads no Go package and writes no path that the go-notices restore extracts, since it starts before that restore.
A task in ci:lint-after-restore starts after the restore, which may be skipped, so the plain module step before that group lists each module the task loads.
A task in ci:lint-go adds each of its inputs to the reads of a gate of the `go_notices` filter on the lint job, as `.github/ci-gates/lint.go_notices.py#GATE` and `.github/ci-gates/lint.go_notices.release-paths.py#GATE` do for its two tasks, so that a change to any of them selects the filter and runs the task.
Its graph installs and downloads nothing: what it needs that a checkout lacks comes from a preparation step of that job, before the `mise run` command of its group, and a tool that can fetch runs with its fetch off.
Its tool is a pin in the tools table of mise.toml with mise.lock's entries for the four platforms, or a tool that the job already prepares.
A tool asset that a CI job installs is a row of .github/ci-tools.yaml with its second source, and a tool that install-mise installs from such a row is also named in install-mise's row step and in the policy of check:tool-pins, with its tool-fallback cases.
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
