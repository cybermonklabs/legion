# Notes for the checks the lint job ran

The lint job and its workflow are gone: each of its checks is a Bazel test, which a test leg of
`.github/workflows/ci.yaml` runs wherever the run's selection holds it, or a step of the `targets` job of
ci.yaml where it asks Bazel about the whole graph
([whole-graph checks](ci-job-targets.md#whole-graph-checks-and-other-targets-steps)).
The quality report runs in `pr-title`; the sections here describe checks that outlived the lint job.

## Where each check runs now

Each lint check is a Bazel test selected by the build graph.
On a pull request the legs run the reached checks that are sandboxed and whose timeout is short or moderate, and `pr-title` runs Biome and ShellCheck itself ([lint that decides](#lint-that-decides)); a merge group requests every check, and Bazel's cache answers each one whose inputs did not change.
The Gazelle diff (`//:gazelle_test`), daemon API contract (`//.github/scripts:check_daemon_api_contract`), changed-file ShellCheck (`//.github/scripts:shellcheck_changed`), whole-tree Biome (`//.github/scripts:check_biome_tree`), the TypeScript tests' sleep rule (`//.github/scripts:check_biome_sleeps`) and release notices (`//.github/scripts:go_release_notices`) run as targets.
Go formatting runs through the `gofmt` targets named in `.github/scripts/gofmt-check.sh`, which check the daemon, tools, skill-scenario and e2e-library Go files.
The code rules of `packages/envoy/internal/lint` run as `//packages/envoy:code_rules_vet` ([the code-rule vet](#the-code-rule-vet)), and the sleep rule of every Go module's tests as `//.github/scripts:check_test_sleeps` ([the sleep rule of the Go tests](#the-sleep-rule-of-the-go-tests)).
The test inventory is a whole-graph check in the `targets` job or a test leg.

## Lint that decides

On a pull request that is not a draft, lint decides `ci-ok` in two places.
`pr-title` runs two steps after its text check, and each fails the job, and so `ci-ok`: "Check the whole tree with Biome" (`.github/scripts/check-biome-tree.sh`, the Biome that `bun.lock` pins over the whole tree) and "Check the changed shell files with ShellCheck" (`.github/scripts/shellcheck-changed.sh` through `.github/scripts/with-legion-base.sh`, over each shell file the change adds or edits since `base.txt`'s commit, at error severity).
A draft's `pr-title` runs neither.
Their Bazel targets, `//.github/scripts:check_biome_tree` and `//.github/scripts:shellcheck_changed`, are `external`, and the second has a long timeout, so a pull request's legs leave them out ([the pull-request selection](ci-job-targets.md#the-pull-request-selection)) and the merge group or the train runs them.

The legs run each lint target the change reaches that is sandboxed and whose timeout is short or moderate, as they run any reached test: `//:gazelle_test`, the `gofmt` targets, the tree checks of `_TREE_CHECKS` in `.github/scripts/families/tree_checks.bzl` such as `//.github/scripts:quality_class_census`, `//.github/scripts:check_azure_cli_lock`, and the analyzers' own `go_analysis_test` targets.
The lint targets that are `external` or whose timeout is long run in the merge group or the train alone: `//.github/scripts:check_daemon_api_contract` (external), `//packages/envoy:code_rules_vet`, `//.github/scripts:go_release_notices` and `//.github/scripts:dispatch_boundary` (each with a long timeout).

golangci-lint's full rule set and knip run in no CI job and decide nothing until main passes them, since a check of either would fail every pull request: measured on 2026-12-20 from the base commits of main's quality reports, knip found 789 issues at main, and golangci-lint 4,169 findings in the 132 packages those changes touched.
The quality report decides nothing ([the quality report](#the-quality-report)), and the repository variable `QUALITY_REPORT` is `off`, so `pr-title` builds and runs no report.

## The sleep rule of the TypeScript tests

`//.github/scripts:check_biome_sleeps` runs `.github/scripts/check-biome-sleeps.sh`: Biome's plugin `.github/biome/no-test-sleep.grit` alone (`biome lint . --only=plugin`) over the whole tree, then the policy check `.github/scripts/check-biome-sleeps.ts`.
The whole-tree Biome check runs every other rule and skips the plugin (`--skip=plugin`), so neither target pays for the other's rules.
The target is sized medium and tagged `cpu:4`, since the plugin over every test file in scope takes several CPU-minutes.

The plugin reports a real-clock sleep written in a test file, with its file and line.
It reads each tracked `*.test.ts`, `*.test.tsx` and `*.e2e.ts` file outside `packages/dispatch/e2e` and `packages/dispatch/web/src`; the check requires nothing of those two paths.
The forms are calls of `Bun.sleep`, `Bun.sleepSync`, `realTime` from `@legion/test-fixtures/fake-clock` and `waitForTimeout`, and promises that only wait for `setTimeout`: a `new Promise` whose executor only gives its resolver to `setTimeout`, a resolver of `Promise.withResolvers()` given to `setTimeout`, or a call of the `setTimeout` of `node:timers/promises`.
It reports such a call written directly or through one binding the file makes of the function, of `Bun` or of its module, and the comments above the patterns of `.github/biome/no-test-sleep.grit` list each binding form.
It follows no value through a function argument, a return value, an object property or a second alias.
It reads the test file alone, so a sleep inside a helper of another module, such as `span` and `quiet` of `@legion/test-fixtures/wait`, is not reported where a test calls it.
An override of each configuration whose files it reads names the plugin: the root `biome.json`, `packages/claude-envoy/biome.json`, which extends nothing, and `packages/test-fixtures/biome.json`, whose inherited globs match from its own directory.
So the root's plugin override leaves out `packages/dispatch/e2e/**` and `packages/dispatch/web/src/**`, which the rule does not read, and `packages/claude-envoy/**` and `packages/test-fixtures/**`, whose own configurations run it.

A test file that keeps a reported sleep has an entry in `.github/biome/bun-sleep-allowlist.json`, and the plugin override of its configuration leaves it out with one `!` entry.
Biome refuses a comment in `biome.json`, so the reason is in the list, and the check holds the list and the `!` entries equal.
An entry gives a category and a reason of at least eight words.
The category is `outside-process-or-server` or `timing-as-subject`, except for the entries the fixed boundary sets.
The boundary is fixed in `.github/scripts/check-biome-sleeps.ts`: no run reads it from the list, a scan or a commit, and no flag turns it off.
It holds the 26 paths of `SEED`; `ADDED`, each path added after the seed with the one category its entry takes; and `PENDING`, each path whose sleeps an open pull request converts, whose entry takes `converted-by-pull-request` and a reason that names that pull request.
That pull request removes its own entries, in the list and in `PENDING`, in the change that converts them.
So a test file outside the boundary, a new or a renamed one too, converts its sleeps rather than joining the list.

The list is compared with the list at `BIOME_SLEEP_BASE`, which `.github/scripts/with-legion-base.sh` sets from `LEGION_BASE_SHA`, the base CI gives the target.
A key the list at the base does not hold is refused, so a path that left the list cannot come back.
Where the base holds no list, as the base of the first list does, and where no base is set (`CI_COMPARISON_KIND=none`, or a local run), the boundary alone is the limit, and the run says it proves no shrink-only result.

The policy check exits 2 when it cannot read the policy: the plugin or the list is missing, the list is not JSON, a tracked `biome.json` or `biome.jsonc` is not valid, TypeScript cannot load, the base is not a commit of the checkout or its list is not JSON, or Biome's output cannot be parsed.
The wrapper also exits 2 when Biome fails, prints no summary line, or checked no file.
Each of these exits 1, naming the file:

- Biome reports a sleep in a test file the list does not name;
- an entry is out of order, names no tracked test file in scope, lies outside the boundary, has the wrong category, or has no reason of eight words, or a pending entry's reason does not name its pull request;
- the plugin does not report its canary under a configuration whose overrides name it, or no canary can go under that configuration;
- Biome does not read a test file in scope: a verbose lint run must list each one under `Files processed:`, so a `files.includes` force-ignore, a `.gitignore` line or a linter turned off fails by the file's name;
- no plugin override of a test file's configuration includes it, or the linter is off for it;
- a plugin override leaves out a directory, a glob or a force-ignore, other than the root's four scope paths, or the root's override does not leave out one of them;
- a `!` entry names a path the list does not hold, or sits in another configuration than the one that holds its file, or a listed file has other than one `!` entry;
- a comment suppresses the rule: a `biome-ignore`, `biome-ignore-all` or `biome-ignore-start` that names `lint`, `lint/plugin` or `lint/plugin/no-test-sleep` among its categories, read with TypeScript's parser so that a string holds none;
- a listed file in which the plugin, alone in a configuration of its own, reports no sleep any more;
- a key of the list that the list at the base does not hold.

The canary is there because Biome 2.5.15's clean run does not show that the plugin ran: it can skip a configured plugin without a diagnostic (fixed in 2.6.7), and it reports a plugin that fails to run as info and exits 0 (fixed in 2.6.5).
So each run writes, under each configuration whose overrides name the plugin, a canary test file with one `Bun.sleep` call, at a path that configuration holds, includes and lints, and removes it before the next check.
A run stopped by a signal can leave one behind, named `check-biome-sleeps-canary-<id>.test.ts`: the next run reports its sleep, and deleting it ends that report.
A clean run's last line is `check-biome-sleeps: sleep policy clean:`, with the count of test files in scope and of those listed, and what the list was compared with.

## The code-rule vet

The code rules under `packages/envoy/internal/lint` are `go/analysis` analyzers, except the sleep rule of the Go tests ([below](#the-sleep-rule-of-the-go-tests)), and `packages/envoy/cmd/code-rules` is the multichecker of all of them.
`//packages/envoy:code_rules_vet`, a test-arm64 target, builds that command and runs `go vet -vettool` with it over every package of the module, with `GOOS=linux`, once for each tag set that `.github/scripts/go_build_tags.py . linux <arch>` prints, so it reads every file that linux builds under some tags (`go_code_rules_vet` in `bazel/go/defs.bzl`).
Its log starts with `code-rules help`, which names every analyzer, and names each tag set before its vet; a finding is a line `<file>:<line>:<column>: <analyzer>: <detail>`, and it fails the target once every set is vetted.
The target reads the tag sets from the script at run time, so a new tag needs no edit of a BUILD file.
It holds every file of the module, the script and `.github/scripts/go-vet-tool.sh` in its data (`//packages/envoy:tree`, `//.github/scripts:go_build_tags.py`, `//.github/scripts:go-vet-tool.sh`), so a change to any of them reaches it, and Bazel reuses its result only for an unchanged tree.
The analyzers' own tests are the `go_test` targets of the packages under `internal/lint`, of the kind `go_analysis_test`, which Gazelle writes there and which run analysistest with the declared go.

The vet starts from an empty Go build cache, the one the declared go keeps under the test's own `TEST_TMPDIR` (`bazel/tools/with-tools.sh`), and it must.
go vet keys a package's vet result on the package's compile, which hashes only the files the build compiles, with the vet tool, its flags and the facts of the packages it imports.
Some analyzers also read the files the build leaves out (`pass.IgnoredFiles`), so a cache that held an earlier tree's results could pass a new finding in such a file.
The tag sets share that one cache within the run, and `code-rules` runs through `go-vet-tool.sh`, as the darwin vet does, which keeps the multichecker's `-tags` flag out of each package's vet key (that script says why), so a package that two sets build alike is compiled and vetted once.

The target is tagged `exclusive`: its go vet compiles several of the module's packages at once, the dispatch API's among them, as the darwin vet does, whose compiles held 11.5 GB at once in a test-x86_64 leg (`packages/envoy/BUILD.bazel`, `go_vet_darwin`).
So Bazel runs it alone, after the leg's other tests.

## The sleep rule of the Go tests

`packages/envoy/internal/lint/testsleep` holds the rule that a Go test takes no new real-clock sleep: a call of `time.Sleep` or envoy's `testwait.Pause`, either one taken as a value, or a statement that only receives from `time.After` or `time.Tick` (an expression statement, or an assignment or declaration of blanks alone), outside a function literal passed to `synctest.Test` or `testwait.Bubble`.
It reads every `_test.go` file of the modules of `go.work` (`packages/daemon`, `packages/envoy`, `packages/envoy/infra`, `tools`, and the root module once `go.work` names it) and the Dispatch server's test helper files (under `packages/envoy/internal/dispatch`, `packages/envoy/cmd/dispatch` and `dispatch`), each by its syntax alone, whatever its build constraint, so it compiles nothing and needs no tag set.
It is no analyzer of `cmd/code-rules`: a typed vet of the four modules took 448 s from an empty build cache on four cores, and the same matcher over the same files' syntax reported the same 859 sleeps at the same lines.

`//.github/scripts:check_test_sleeps`, a test-arm64 target, runs `.github/scripts/check-test-sleeps.sh` through `with-legion-base.sh`, with the `sleeplist` command Bazel built.
It fails naming the module when `go.work` drops one of the four modules the rule was widened to, or when a module root of `go.work` gave the rule no test file to read or is missing from the target's data.
A sleep that stays is a line of `packages/envoy/internal/lint/testsleep/sleeps.txt`, `<path> <count> <category> <reason>`; a finding is a line `<file>:<line>[:<column>]: testsleep: <detail>`.
The target refuses each sleep past its file's allowance, each allowance above the file's sleeps (a change that converts a sleep lowers or deletes its line), and, against the list at `LEGION_BASE_SHA`, a file the base does not list or an allowance above the base's.
The rule follows the structural moves of `tools/moves/registry` (`tools/moves/README.md`), in the order `main`'s first-parent history applies them, which `sleeplist` reads with git: a file a map put where it is from a file the rule reads is read wherever the map put it, back through every map and whatever its new directory is named, so a moved helper stays a helper.
Against the base, the target composes the relation from the base to `HEAD` per file: the maps the base did not hold, replayed in order on the paths each step has, and the renames git reports (`git diff -M`).
Each file the rule read at the base is counted wherever the relation puts it, and the target fails at each such place the head does not read (under `testdata`, a directory go ignores, a module of its own or none, or a neutral name a git rename alone gave a helper, since a git rename leaves no map in the tree for later changes to follow).
A line keyed by a file's old path counts for the paths the head's maps moved it to, until a change writes the new path into the list; a file git alone renamed must have its lines in `sleeps.txt` and `seed.txt` renamed in the same change, and a file that only takes a listed file's name elsewhere is a new file.
A split puts every file under its destinations in the shared file's group, and makes each of them read where the shared file was.
A move group is the files the rule read at the base that a map since the base or git's rename moved, or that the head holds nowhere, with every path the relation takes them to, joined where they share a path; `sleeplist` reads their sleeps at the base with git.
A change in which a move group holds fewer real-clock sleeps at the head than at the base, while a new file that no file of the base reaches and that the rule does not read holds one, fails at that file, which names the group and the sleeps it lost and asks to record the move (a map in `tools/moves/registry`, or a rename git detects) or to split the change.
The cost is known: a change that converts a sleep in a moved file and adds unrelated new non-test code that sleeps fails too, and goes in as two changes.
So a map's pull request, which holds only the map and the trees `legion-carry apply` makes, needs no edit to the list or the rule: the rule's modules come from `go.work`, its server tree includes `dispatch` from the start, a helper stays a helper where a map moves it, and the target's data are the whole tree.
The categories are `outside-process-or-server` and `timing-as-subject`, the two reasons a sleep may stay for, and two that end: `convertible`, a sleep that waits on something the test can wait for instead, whose reason begins with the issue that carries its conversion (`<carrier>: <what it waits on>: <what to wait for>`) and which leaves only as that sleep is converted, and `pending`, a sleep whose reason is not yet written.
A `pending` or `convertible` line is allowed only for a file of `seed.txt`, the census at the widening, at most its count there; against the base, a file's `pending` count never rises, a `convertible` sleep comes only from a `pending` one, and a `convertible` sleep leaves only as it is converted, never to a reason.
The list's first expansion, against a base that holds #6934's list and no seed, also bounds the seed by the census of the base's tree: each file `seed.txt` names holds sleeps at the base, at least as many as its seed count.
With the no-base fact `CI_COMPARISON_KIND=none` the target judges the list against the seed alone, which proves no shrink-only result; it exits 2 for a base that holds no list, a base that holds #6934's list and a seed, and an unreadable base list, seed, file or rename.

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
The repository variable `QUALITY_REPORT=off` disables the build and report, and `pr-title` then uploads no `quality-report` artifact, so quality-report-post.yaml posts no check; deleting the variable enables them.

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
