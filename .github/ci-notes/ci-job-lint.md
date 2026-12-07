# Notes for the lint job's steps

The derivations and the history of `.github/workflows/ci-job-lint.yaml` and of the checks its steps run.
Each `# why:` line that points into this file names the section below that holds the derivation or the record its rule rests on.
A value's own arithmetic stays beside the value.
The workflow's other `# why:` lines name `.github/ci-notes/ci.md`.
The harness pool itself, its wait and its record, is `.github/ci-notes/ci.md#the-harness-pool`.

## Which steps run in the pool, and in which group

lint queues the release-notices build, the citation checker's harness and one mise group.
Checkout, the `ci-filters` download, Bun's frozen install, the comparison base, the Dispatch module mode and the base's .gitattributes blob finish before those commands start.
On a pull request the comparison base is the merge commit's first parent; on a merge group it is main's commit under the group.
The base and mode steps can fetch with a depth, so they finish before the pool starts and cannot contend with another depth fetch for .git/shallow.
The Go setup and cache restore finish before module downloads or any pooled Go command writes the cache.
The boundary preparation and install-mise action prepare the tasks of the root mise.toml.
The group runs `mise run --continue-on-error --report-file "$RUNNER_TEMP/mise-report/ci-lint.json" ci:lint`.
The daemon API contract check, the release-path check and all other moved checks run inside that group.
The release-path check now runs on every lint run, not only when `go_notices` matched.
The preparations and the mise command run under `!cancelled()`, so an earlier failure does not hide the tasks' results.
The pool wait judges every queued command before uploads.
The `mise-report-lint` artifact holds the task report, `ci-lint.commit` and `ci-lint.base`; it replaces the worker-tar and NATS-image checks' Bun event records.

## Why each moved check runs in the lint group, and after which steps

The lint job runs on every change: no `changes` output gates it.
Several of its check tasks are in its group for that reason.
check:bun-version and check:playwright-version run on every change rather than only on one that touches a package.
check:kept-for-one-release runs on every change because a marker of a thing kept for one release can be added or moved in any file.
check:changelog-fold-orphans refuses a fragment of an unlisted package on every pull request.
check:dispatch-census-names runs here because a file anywhere in the repository can break its second and fourth rules.
check:ci-citations runs here because a rename anywhere in the repository can break a citation (.github/ci-notes/ci.md#a-citation-names-a-symbol-never-a-line).
check:worker-tar and check:nats-image run here, on every change, and in no other job: the test job's bun test of scripts/e2e/lib leaves both files out, and the test job's filter does not select the worker image's tar sources.
check:ts-filters runs here because the ci-filters job has neither Bun nor node_modules, and because no `changes` output gates this job, so a change anywhere can start it.
check:image-build-inputs runs here because the image builds run only when a change reaches their inputs (the worker image's in a merge group alone) and after the merge.
check:legion-release-paths runs here, in a job that holds no credential, and never in the release workflow.

Some tasks need what earlier steps of the job prepare.
check:ts-filters needs the frozen Bun install for its node_modules, and check:image-build-inputs needs it so that each build resolves its packages.
check:dispatch-census-names parses imports with the workspace's typescript, so it needs the install too.
check:ci-citations reads each cited TypeScript and JavaScript file through the typescript package under node_modules, and each cited Go file through go run, so it needs the install and the Go setup.
check:nats-image builds natsversion's natsfloor and check:legion-release-paths runs go list -deps, so both need the Go setup and the module download.
The module download runs after the go-notices restore.
When the release-path check once ran before that restore, it filled the module cache, and tar refused to unpack the entry over each module file it had downloaded (Go makes them read-only), so the restore failed.
check:daemon-api-contract compares with the base the comparison-base step fetched before the pool started, so the check fetches no commit in the pool.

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
