# Notes for the checks the lint job ran

The lint job and its workflow are gone: each of its checks is a Bazel test, which a test leg of
`.github/workflows/ci.yaml` runs wherever a change reaches it, or a step of the `targets` job of
ci.yaml where it asks Bazel about the whole graph
([whole-graph checks](ci-job-targets.md#whole-graph-checks-and-other-targets-steps)).
The quality report runs in `pr-title`; the sections here describe checks that outlived the lint job.

## Where each check runs now

Each lint check is a Bazel test selected by the build graph.
Pull requests run every check their changes reach, except a check tagged `slow` (one measured above 600 s uncached in `.github/ci/test-times.json`); merge groups run reached checks and Bazel's cache answers unchanged inputs.
The Gazelle diff (`//:gazelle_test`), daemon API contract (`//.github/scripts:check_daemon_api_contract`), changed-file ShellCheck (`//.github/scripts:shellcheck_changed`), whole-tree Biome (`//.github/scripts:check_biome_tree`) and release notices (`//.github/scripts:go_release_notices`) run as targets.
Go formatting runs through the `gofmt` targets named in `.github/scripts/gofmt-check.sh`, which check the daemon, tools, skill-scenario and e2e-library Go files.
go vet's analyzers and the code rules of `packages/envoy/internal/lint` run as rules_go's nogo, in the build of each package of the envoy module and of envoy-infra ([the vet](#the-vet)).
The test inventory is a whole-graph check in the `targets` job or a test leg.

## The vet

The code rules under `packages/envoy/internal/lint` are `go/analysis` analyzers, and `packages/envoy/cmd/code-rules` is the multichecker of all of them, for a local `go vet -vettool`.
In Bazel they run with go vet's own analyzers (`VET_SUITE` in `bazel/go/vet.bzl`, the suite the Go SDK's `cmd/vet` runs) as rules_go's nogo, `//packages/envoy/internal/lint:nogo`, which `MODULE.bazel`'s `go_sdk.nogo` names for the packages under `packages/envoy` (the envoy module and envoy-infra; the code rules judge no file of envoy-infra).
rules_go runs it on each package, its test variants among them, as one action beside the package's compile (`RunNogo`), and a validation action fails the build on a finding: `<file>:<line>:<column>: <message> (<analyzer>)`, where a code rule's message starts with its analyzer's name.
Each package's action is keyed by the package's sources, the files its build constraints leave out among them, and the export data and facts of the packages it imports, so Bazel reuses it until one of those changes: a change re-vets only the packages it reaches, and a file no Go package compiles (a document, a migration a package embeds) re-vets none.
`patches/rules_go-nogo.patch` builds rules_go 0.65.0's nogo against the golang.org/x/tools that go.work selects, whose facts decoder takes a function to find a package, and gives each analyzer `pass.IgnoredFiles` and `pass.ReadFile`, as go vet does, which some code rules read.

Every build of a package vets it, so a test's build vets the test's package and every package under it.
The go_vet tests make sure each package is vetted under each tag set CI vets, in a run that selects them, even one no other test builds: each builds a module's `go_vet_targets` (every go_test of the module, and each package's library or main binary, which `bazel/tree-aggregates.sh` writes) under its tags and no other, and fails to build on a finding.
`//packages/envoy:go_vet_linux` builds them with no tag, and `go_vet_tag_set_1` and `go_vet_tag_set_2` under the two sets `.github/scripts/go_build_tags.py . linux <arch>` prints (`go_vet_tag_sets_test` holds the BUILD file's sets to what the script prints, on amd64 and arm64, from the module's Go files alone, `:go_all_tree`).
`go_vet_cipher_no_<kind>` builds `go_vet_cipher_targets`, the cipher commands and the packages under `internal/cipher` and `internal/cipherclient` (a `VET_SUBSETS` line of `bazel/tree-aggregates.sh`), under each kind's tag, and `go_vet_moto_cipher` and `go_vet_modellive_agentloop` build cmd/cipher and agentloop and their tests under their one tag; each vets every package those import too. `//packages/envoy/infra:go_vet_live` builds envoy-infra under `natslive,pulumilive`.
Three of them build the whole envoy module, each in a configuration of its own, which Bazel analyses within the server's 1 GiB heap (`.bazelrc`).
A test runs nothing itself, so it reruns only when its own attributes change; the vet work is the packages' nogo actions, which the build runs or Bazel's cache serves.
The analyzers' own tests are the `go_test` targets of the packages under `internal/lint`, of the kind `go_analysis_test`, which Gazelle writes there and which run analysistest with the declared go.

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

The check is the Bazel test `//.github/scripts:check_azure_cli_lock`, whose data is the two files, in the sandbox, so a test leg runs it again only when one of them changes.
The harness `.github/scripts/check-azure-cli-lock.test.sh` holds each refusal, and its target is `//.github/scripts:check_azure_cli_lock_test`.
It runs the check with every proxy and package index pointed at a closed port and with stand-ins for uv, pip, pip3, curl and wget first on `PATH`: none of them is called.

## The full-tree Gazelle check

The Bazel test `//:gazelle_test` runs Gazelle in diff mode over every Go package of the tree, which it holds as its data, so a test leg runs it on every change.
It does not filter packages by the changed paths and does not write into the checkout.
A difference or a failed Gazelle command fails the test and therefore ci-ok.
The fix is `bazel run //:gazelle` from the repository root, followed by committing the BUILD.bazel files it writes.

## The quality report

`pr-title` checks the pull request's text, then runs its quality report.
The text check keeps its own admission: no draft or schedule.
The report runs on every pull request, a draft too, after the text check whatever its result, and nothing it does decides the job's result.
A dispatch (a named job, a release comparison, the train or main) starts no `pr-title`: none of its steps checks anything there, so such a run starts only its route's jobs.
Its name keeps the dispatch's own, so no check run of a dispatch carries the plain `pr-title` whether GitHub names the skipped job or not.

On every pull request, including a draft, `pr-title` runs the quality report independently of `targets`.
The text check still runs first, only on a ready pull request or a merge group, never on a draft, dispatch or schedule.
Its failure does not suppress the report: every report step uses `!cancelled()` and `continue-on-error`, so a report or setup failure cannot fail an otherwise valid title check.
Cancellation still stops the report's wait; non-pull-request runs do no report work.

The job checks out the full pull-request merge tree, fetches HEAD's and main's history without their files ([the comparison base](ci-job-targets.md#the-comparison-base)), and resolves its base with `.github/scripts/edited-migrations-base.sh`, the same base writer `targets` uses.
A failed fetch loses the report alone on a pull request, since the base writer then refuses the shallow checkout; on a merge group it fails the job before the text check reads the group's range.
It restores the native `go-envoy` cache filled by `ci-caches.yaml`, installs the dependencies, builds tools/quality/cmd/quality and starts `quality report` in its own harness pool.
The report compares that base with a worktree of the checked-out merge head, using the head's tools and the base's configuration.
The worktree keeps the tools' installs and build outputs out of the checkout holding the report binary and scripts.
All eight tools and the base/head original/twin comparisons are unchanged.
The pool retains its 15-minute bound and the report its 14-minute deadline; its wait, provenance and upload stay together in `pr-title`.
The repository variable `QUALITY_REPORT=off` disables the build and report; deleting it enables them.

The job has a provisional 35-minute ceiling, also passed as `JOB_TIMEOUT_MINUTES`.
The known bounds total 30 minutes: the old title/checkout allowance of 10, the base writer's 3, the report's 14-minute deadline and the 3 minutes the report leaves for the steps after it.
The other 5 minutes allow for report setup, whose individual steps have no existing bounds.
This ceiling is unmeasured: it is not a ten-minute-job exception or a measured timing pass.
Setup that takes longer can still narrow the report's deadline, which the report records; the resulting job and graph still need their required timing measurements.

Inside the report's deadline, each tool's plan and each of its two sides have a deadline of their own: 9 minutes for golangci-lint and 6 minutes for every other tool (`GolangciDeadline` and `DefaultDeadline` in `tools/quality/internal/run/env.go`).
A side that its deadline ends is a FAILED row that names the deadline and compares nothing, and the report's conclusion is then failure.
golangci-lint's base side runs first: it builds golangci-lint, and analyses every package the change's packages import while golangci-lint's own cache is empty.
On the merge of a change to six packages of `packages/envoy/internal/dispatch` (merge tree 91cb99c1b97e), with the per-side deadline lifted, the three legs of scratch run 49746656861 measured that base side at 5m21s, 6m51s and 7m01s, the head side at 3m38s to 4m38s, and the whole golangci-lint row at 8m59s to 11m39s.
The longest base side times 1.15 is 8m04s, rounded up to 9 minutes.
With 9 minutes, the report over that merge, run as `pr-title` runs it, finished in 658.0 s and 615.1 s (scratch runs 49751228376 and 49752447649), its golangci-lint row in 10m53s and 10m10s.
At 6 minutes, golangci-lint's base side failed 30 of the 113 reports that the 150 latest pull-request runs of ci.yaml (created 2026-12-16 04:59Z to 07:46Z) left.
The tools still run one after another under the report's 14 minutes: the longest row times 1.15, 13m24s, fits, but a change that selects both golangci-lint and tsc can now reach the report's deadline in tsc, which then fails tsc and each selected tool after it, each a FAILED row.
Of the 40 reports in that sample that selected both, 8 had golangci-lint stop at 6 minutes and tsc then complete: those are the reports where the report's deadline can now end tsc instead.

When the report cannot read when the job started, from the job's record or its Runner.Worker process, nothing keeps it inside the job's limit, so it runs none of its whole-tree tools (golangci-lint, tsc, dependency-cruiser and knip).
Each of them that the change selects is a FAILED row that names why, "could not run: the job's start is unknown, so the time its limit leaves is too", so the conclusion is failure.
Such a row used to read "skipped" and the conclusion stayed success, so a change whose linters never ran read as clean (#9835).

How long the job waited for its runner sheds no tool. The report used to skip its whole-tree tools when that wait passed 5 minutes (`--busy-limit`), and since #9835 each skipped tool failed the report: #10129's report at `a2b322a8` failed "tsc: could not run: the job waited 7m14s for a runner, above the 5m limit" (run 50122985791), on a change it never ran tsc on.
That wait says how full the shared runner pool was when the job was queued, not anything about the change, and the job's own limit counts from its start (`--job-timeout`, from the record's `started_at`), so a long wait does not shorten the time the tools have.
The report therefore runs every selected tool whatever the wait, inside the job's limit and its own 14-minute deadline, and its conclusion is the change's (INFRA-7852).
The cost is the relief the skip gave the pool: while the pool is full, a `pr-title` job now holds its `ubuntu-24.04-arm` runner for up to the report's 14 minutes more. The skip fired on 3 of the 113 reports #9835 sampled.

Within one report, the TypeScript adapter reuses successful Plan-time `tsc --showConfig` discovery when Run reads the same prepared side root, compiler path and program.
Run queries configurations missing from that side's discovery; a plan that discovers no configurations leaves Run to query them all.
Base and head roots have separate discoveries, a new plan clears them, and a new report gets a new adapter.
Failed or canceled planning retains no discovery.
No type-check result or previous report is reused: both sides still run the strict checks in the original tree and its filesystem twin, with the same builds and cleanup.

The artifact `quality-report` holds report.json, the conclusion, check-summary.md and provenance.json for 30 days.
Provenance identifies the run, attempt and pull-request head, distinct from the merge head the report compares.
After CI finishes, main's quality-report-post.yaml checks that provenance and posts the nonrequired `quality-report` check on a same-repository pull request's head.
A fork gets the job summary but no published check.
No CI job needs `checks: write` for this follow-up.
The report gives `GH_TOKEN` only to its read of the job's record and removes it before starting tools, git or Docker.
