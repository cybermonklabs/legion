# Notes for the checks the lint job ran

The lint job and its workflow are gone: each of its checks is a Bazel test, which a test leg of
`.github/workflows/ci.yaml` runs wherever a change reaches it, or a step of the `targets` job of
ci.yaml where it asks Bazel about the whole graph
([whole-graph checks](ci-job-targets.md#whole-graph-checks-and-other-targets-steps)).
The quality report runs in its own job, `quality`, which `ci-ok` needs; the sections here describe checks that outlived the lint job.

## Where each check runs now

Each lint check is a Bazel test selected by the build graph.
Pull requests run every check their changes reach, except a check tagged `slow` (one measured above 600 s uncached in `.github/ci/test-times.json`); merge groups run reached checks and Bazel's cache answers unchanged inputs.
The Gazelle diff (`//:gazelle_test`), daemon API contract (`//.github/scripts:check_daemon_api_contract`), changed-file ShellCheck (`//.github/scripts:shellcheck_changed`), whole-tree Biome (`//.github/scripts:check_biome_tree`) and release notices (`//.github/scripts:go_release_notices`) run as targets.
Go formatting runs through the `gofmt` targets named in `.github/scripts/gofmt-check.sh`, which check the daemon, tools, skill-scenario and e2e-library Go files.
The test inventory is a whole-graph check in the `targets` job or a test leg.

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

`pr-title` checks the pull request's text: no draft or schedule.
A dispatch (a named job, a release comparison, the train or main) starts no `pr-title`: none of its steps checks anything there, so such a run starts only its route's jobs.
Its name keeps the dispatch's own, so no check run of a dispatch carries the plain `pr-title` whether GitHub names the skipped job or not.
A run of another label's event than `merge-window:held` starts neither `pr-title` nor `quality` ([the pull-request gate](ci-job-targets.md#the-pull-request-gate)).

On every pull request, including a draft, the `quality` job runs the quality report, and `ci-ok` needs it: the report is the ratchet the repository's linting and its size and complexity limits are held to.
The job fails when the head adds a finding its base does not have, by each tool's own comparison of the two sides, and when the report gave no result: a setup step that failed, a tool that could not read its input, ran past its deadline, ran at a version other than its pin or could not run, a path with no class, or a report its bound ended.
A finding the base already has never fails it.
On every event but a pull request the job is skipped by its own `if:`, which `ci-ok` reads as any other skip ([the verdict](ci-job-targets.md#the-selection-and-the-verdict)).

A finding is the same finding on both sides when its tool, rule, path, message and anchor match (`tools/quality/internal/diag`).
The anchor is the flagged line's text, so a line moved by the change keeps its finding and a line it edits makes the finding new.
A size or complexity finding states its measure in its message, so its tool marks it Measured and the comparison reads each run of digits in that message as one mark: "Function 'serve' is too long (85 > 60)" stays the finding it was when the change makes it 97 lines long.
Its anchor names what it is about, never the measure, so a digit that tells two names apart is never folded: golangci-lint's funlen, gocognit and cyclop findings are anchored by the function the declaration at their line names, `serve1`, or `(*B).Handle` for a method, which funlen's and cyclop's messages do not hold; Biome's cognitive-complexity and function-length findings by the function's qualified name, read with the head's TypeScript compiler (`K.run`, `obj.prop`, `register("/a")` for a callback, `onSave` for a callback of `const onSave = useCallback(...)`).
A change of a function's parameters or results therefore keeps its finding, and so does its growth; a function of another name, or another class's method of the same name, is another finding.
Two functions of a file with one qualified name, such as two callbacks of `useEffect` in one component, share their anchor, with no ordinal that a sibling added before them would move.
Such a finding is Shared, and the comparison (`diag.CompareLines`) follows its functions through the change's diff: `git diff --unified=0 --histogram` gives the base lines the change kept and where they went (`gitx.Hunks`), each kept line of a base finding's function votes for the head finding whose function holds it, and the pairs with the most votes match.
So a function keeps its findings when a sibling of its name is added before it or after it, an opener of the same text included, and when its signature changes, since the diff follows it by the lines it holds; a further flagged sibling is new.
Where the lines alone cannot tell two functions apart, the detail does: the text of the call's other arguments, such as a hook's dependency array.
A change may edit that detail, so a difference alone says nothing; what makes a head finding another function's is the two details standing for two functions of both sides (`diag.another`): the base file holds a function of the head finding's detail, and the head file holds one of the base finding's, each finding carrying the details of every function its file names by that anchor.
So a change to one callback keeps its findings however it edits its dependencies, the sibling's own among the values it may take, since nothing at the head then stands for the callback's old dependencies; while a change that fixes the `[first]` callback, which keeps its dependencies there, and makes the `[second]` one of its name too long is two fixed findings and two new ones, which the diff alone reads as one callback moved, the two bodies being the same text.
A change that exchanges two callbacks' dependencies and moves their bodies is read as that trade, since each side then holds a function of the other's detail; no rule tells it from a trade.
Where a detail does not say which function a finding is of, because another function of the anchor carries the same detail, no reading of the lines can be told from another, and the anchor's findings are counted instead (`diag.ambiguous`): it adds a new finding only where the head holds more of them than the base does, so an edit of one callback's dependencies, which a move between two callbacks of one array reads the same as, adds none, while a second flagged callback of the name still does.
A base finding none of whose function's lines the change kept, such as a function it reformatted whole, has no place, and is matched by count with the head findings no kept line reaches that are not another function's, so such a rewrite fails nothing.

A changed go.mod or go.sum reads the whole module, both sides of it, wherever the change changed what the module file says, as `go mod edit -json` prints it (`golangciModuleChanged`): its module path, its go directive, its toolchain, and its requirements, replacements, exclusions and retractions.
Only two sides that print the same JSON leave the file settled, which a comment or a change of spacing does; a reordering of requirements prints another order, and reads the whole module.
A settled file reads no package, and the plan names it, which keeps the report's guard against a tool that read nothing from failing the row.
On this box, over a comment added to packages/daemon's go.mod with golangci-lint's caches empty, the report's golangci-lint row went from 624 s, both large modules on both sides, to 14 s.
Where the module file did change, the whole module is read as before, since a dependency's new version can change any package's analysis; that read is what the go-quality cache is for, and golangci-lint salts its analysis cache with the module's own go.mod, so the head side of such a change analyses every package of that module again.

nestif's finding keeps the flagged `if` line as its anchor, and a file-length finding names no line.
A dependency-cruiser cycle is anchored by its members, starting at the least, and the comparison maps each member of a base cycle through the change's renames, so renaming a member file keeps its cycle.
A PARTIAL row, a tool that read some of the change but not all of it, with no new finding in what it read, is neutral and passes; its summary names each file the tool did not read, such as a test file behind a build tag.

### What it measured while it was advisory

The 260 completed pull-request runs of ci.yaml created 2026-12-18 02:46Z to 05:45Z left 162 reports that ran to their end; the rest were cancelled by a newer push.
Their wall time was 306 s at the median, 846 s at the 90th percentile and 855 s at most.
22 of them ran past the report's 14-minute deadline and 9 had a tool's own deadline end its row, 26 reports in all, and 5 had their whole-tree tools skipped because their job waited more than 5 minutes for a runner: 31 reports, 19%, failed for a reason that was not the change.
None reached the 15-minute bound of the pool, and no setup step failed in them or in the 9 runs cancelled before their report started.
8 more failed on the change itself: 6 heads whose Go did not type-check, a YAML file that did not parse and a test file no tsc program holds.
61 held a new finding, in 41 of the 98 pull requests.

| Tool | Selected | ran | PARTIAL | FAILED | Reports with a new finding | New findings | p50 s | p90 s | max s |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| golangci-lint | 124 | 74 | 32 | 18 | 37 | 258 | 234 | 639 | 789 |
| tsc | 70 | 43 | 2 | 25 | 15 | 1007 | 226 | 397 | 551 |
| dependency-cruiser | 70 | 47 | 0 | 23 | 1 | 2 | 25 | 27 | 29 |
| knip | 70 | 47 | 0 | 23 | 8 | 55 | 22 | 23 | 24 |
| shellcheck | 64 | 45 | 0 | 19 | 22 | 217 | 11 | 46 | 67 |
| sqruff | 29 | 16 | 0 | 13 | 2 | 320 | 3 | 4 | 6 |
| ryl | 95 | 74 | 0 | 21 | 0 | 0 | 0 | 2 | 5 |
| markdownlint | 98 | 76 | 0 | 22 | 9 | 22 | 1 | 3 | 4 |

The deadline cases were golangci-lint followed by tsc on one 4-core runner: the job that hit the deadline in run 50226337806 used 2,660 s of CPU in 845 s.
golangci-lint started each report with an empty analysis cache, and its base side analysed every package the change's packages import.
Two changes take that cost out:

- golangci-lint reads caches filled on main: go-quality, the Go build cache and golangci-lint's analysis cache that ci-caches.yaml fills with `quality warm` over main's tree ([the fill](ci-caches.md#what-the-go-quality-fill-builds)).
  The report runs go with `GOFLAGS=-trimpath`, which keeps the tree's path out of the Go build's keys, so its base and head trees, at other paths than the fill's, read what the fill wrote.
- golangci-lint runs beside the other tools rather than before them (`rows` in `tools/quality/cmd/quality/report.go`): it reads only Go, which no other tool reads.

The runner-wait skips are gone too: since INFRA-7852 a runner wait sheds no tool ([below](#the-job)).

tsc is not changed: in the sample its rows took up to 767 s, with 10 to 24 programs each checked twice on each side (tsc_identity.go), and its 6-minute deadline for each side ended the 24-program row; that case fails the report as before.

### The job

The job checks out the full pull-request merge tree, fetches HEAD's and main's history without their files ([the comparison base](ci-job-targets.md#the-comparison-base)), and resolves its base with `.github/scripts/edited-migrations-base.sh`, the same base writer `targets` uses.
It restores go-quality, installs the dependencies, builds tools/quality/cmd/quality and starts `quality report` in its own harness pool, whose wait is the job's verdict; where the change reaches the quality tools' own paths, the integration tests ([below](#the-quality-tools-own-tests)) run in the same pool beside it.
The report compares that base with a worktree of the checked-out merge head, using the head's tools and the base's configuration.
The worktree keeps the tools' installs and build outputs out of the checkout holding the report binary and scripts.
No step carries `continue-on-error`: a failed setup step fails the job and skips the report, whose wait then finds nothing queued and fails too, and the provenance and upload steps run after any failure, so the publisher posts it.
The pool keeps its 15-minute bound and the report its 14-minute deadline.

The job has a provisional 30-minute ceiling, also passed as `JOB_TIMEOUT_MINUTES`.
The known bounds: the history fetch's 2 minutes, the base writer's 1, the pool's entries side by side (the report's 15, the integration tests' 18) and the 3 minutes the report leaves for the steps after it.
The rest allows for the checkout and the report setup, whose individual steps have no existing bounds.
This ceiling is unmeasured: it is not a ten-minute-job exception or a measured timing pass.
Setup that takes longer can still narrow the report's deadline, which the report records.

Inside the report's deadline, each tool's plan and each of its two sides have a deadline of their own: 9 minutes for golangci-lint and 6 minutes for every other tool (`GolangciDeadline` and `DefaultDeadline` in `tools/quality/internal/run/env.go`).
A side that its deadline ends is a FAILED row that names the deadline and compares nothing, and the report's conclusion is then failure.
On the merge of a change to six packages of `packages/envoy/internal/dispatch` (merge tree 91cb99c1b97e), with the per-side deadline lifted and golangci-lint's cache empty, the three legs of scratch run 49746656861 measured golangci-lint's base side at 5m21s, 6m51s and 7m01s, the head side at 3m38s to 4m38s, and the whole golangci-lint row at 8m59s to 11m39s.
The longest base side times 1.15 is 8m04s, rounded up to 9 minutes.
With 9 minutes, the report over that merge, run as `pr-title` ran it then, finished in 658.0 s and 615.1 s (scratch runs 49751228376 and 49752447649), its golangci-lint row in 10m53s and 10m10s.
At 6 minutes, golangci-lint's base side failed 30 of the 113 reports that the 150 latest pull-request runs of ci.yaml (created 2026-12-16 04:59Z to 07:46Z) left.

When the report cannot read when the job started, from the job's record or its Runner.Worker process, nothing keeps it inside the job's limit, so it runs none of its whole-tree tools (golangci-lint, tsc, dependency-cruiser and knip).
Each of them that the change selects is a FAILED row that names why, "could not run: the job's start is unknown, so the time its limit leaves is too", so the conclusion is failure.
Such a row used to read "skipped" and the conclusion stayed success, so a change whose linters never ran read as clean (#9835).

How long the job waited for its runner sheds no tool. The report used to skip its whole-tree tools when that wait passed 5 minutes (`--busy-limit`), and since #9835 each skipped tool failed the report: #10129's report at `a2b322a8` failed "tsc: could not run: the job waited 7m14s for a runner, above the 5m limit" (run 50122985791), on a change it never ran tsc on.
That wait says how full the shared runner pool was when the job was queued, not anything about the change, and the job's own limit counts from its start (`--job-timeout`, from the record's `started_at`), so a long wait does not shorten the time the tools have.
The report therefore runs every selected tool whatever the wait, inside the job's limit and its own 14-minute deadline, and its conclusion is the change's (INFRA-7852).
The cost is the relief the skip gave the pool: while the pool is full, a `quality` job now holds its `ubuntu-24.04-arm` runner for up to the report's 14 minutes more. The skip fired on 3 of the 113 reports #9835 sampled.

Within one report, the TypeScript adapter reuses successful Plan-time `tsc --showConfig` discovery when Run reads the same prepared side root, compiler path and program.
Run queries configurations missing from that side's discovery; a plan that discovers no configurations leaves Run to query them all.
Base and head roots have separate discoveries, a new plan clears them, and a new report gets a new adapter.
Failed or canceled planning retains no discovery.
No type-check result or previous report is reused: both sides still run the strict checks in the original tree and its filesystem twin, with the same builds and cleanup.

The artifact `quality-report` holds report.json, the conclusion, check-summary.md and provenance.json for 30 days.
Provenance identifies the run, attempt and pull-request head, distinct from the merge head the report compares.
After CI finishes, main's quality-report-post.yaml checks that provenance and posts the `quality-report` check on a same-repository pull request's head, with the report's conclusion; no ruleset requires that check, since `ci-ok` already needs the job.
A fork gets the job summary but no published check.
No CI job needs `checks: write` for this follow-up.
The report gives `GH_TOKEN` only to its read of the job's record and removes it before starting tools, git or Docker.

### The quality tools' own tests

The report's tests that need the real tools run on CI in two places, and a missing tool fails them there rather than skipping them, under `QUALITY_REQUIRE_TOOLS=1`.
The Biome and TypeScript identity tests, named `TestBiomeReal…`, run in Bazel's `//tools/quality/internal/tools:tools_biome_test` over the workspace's install; Bazel reruns them when one of their inputs changes.
The 25 `TestIntegration…` tests, which install the tools' fixtures from their registries, run Docker images and build golangci-lint, run in the quality job, in its pool beside the report, where `.github/scripts/quality-integration.sh` finds with `git diff` that the change reaches `tools/quality`, `.biome-quality.json`, `.golangci.yml`, `bun.lock` or `tools/pinned/golangci-lint`: the TypeScript compiler's cases in one entry and the rest in another, each under an 18-minute bound and `go test -timeout 17m`, since the whole set ran past go test's default 10 minutes one after another on a development machine.
Among them, `TestIntegrationGolangciMethodsOfOneNameOnTwoTypes` runs the pinned golangci-lint over `(A).Handle` fixed and `(*B).Handle` made too long, one fixed finding and one new, and `TestIntegrationDepcruiseRenamedCycleMemberIsUnchanged` runs dependency-cruiser through the report's own comparison over a renamed member of a cycle, which stays unchanged.

### The size and complexity limits

The report's golangci-lint reads `.golangci.yml` and its Biome reads `.biome-quality.json`, each from the base.
The count is what each rule found on main 91611d77 at its limit, which the ratchet leaves until a change fixes it.
funlen's, cyclop's and nestif's limits are golangci-lint's defaults; cognitive complexity 15 is Biome's default (`biome explain noExcessiveCognitiveComplexity`), and gocognit takes the same limit so the two languages share one.
Function size and complexity are not held in test files, where a table of cases is long and every assertion is a branch: in Go a `_test.go` file; in TypeScript and JavaScript a file named `*.test.*`, `*.spec.*` or `*.e2e.*` (Playwright's tests) or under a directory named `test`, `tests`, `__tests__` or `e2e` (`.biome-quality.json`'s override).
At the limits below, tests held 76% of cyclop's findings, 78% of gocognit's, 85% of funlen's by lines, 79% of Biome's function-length ones and 41% of Biome's cognitive-complexity ones.
The 1,000-line file limit, which test files are held to as well, has no tool default: 255 Go files and 56 TypeScript and JavaScript files outside tests exceed it, against 867 and 243 at 500 lines.

| Tool | Rule | Limit | Findings on main |
| --- | --- | --- | ---: |
| golangci-lint | funlen | 60 lines or 40 statements (tests exempt) | 1,618 |
| golangci-lint | gocognit | cognitive complexity 15 (tests exempt) | 3,113 |
| golangci-lint | cyclop | cyclomatic complexity 10 (tests exempt) | 4,441 |
| golangci-lint | nestif | nested `if` complexity 5 | 645 |
| golangci-lint | revive file-length-limit | 1,000 lines | 833 |
| Biome | complexity/noExcessiveCognitiveComplexity | 15 (tests exempt) | 1,298 |
| Biome | complexity/noExcessiveLinesPerFunction | 60 lines (tests exempt) | 768 |
| Biome | complexity/noExcessiveNestedTestSuites | Biome's 5 | 0 |
| Biome | style/noExcessiveLinesPerFile | 1,000 lines | 370 |

Biome is the report's ninth tool: it reads the changed TypeScript and JavaScript files, copied into a tree of their own so no `biome.json` of the source tree is read, with the head's Biome, the one the root bun.lock pins.
Its rules are only those above: the root biome.json's rules hold every file at zero findings in the Biome tree check.
Its tests that run the real Biome and TypeScript are among [the quality tools' own tests](#the-quality-tools-own-tests).
