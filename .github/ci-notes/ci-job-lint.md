# Notes for the lint job

Derivations of `.github/workflows/ci.yaml#lint` and of the targets of the pattern sets of `.github/ci/configurations.json` from lint.
A value's own arithmetic stays beside the value.

[Source context for “The shard, browser and lint jobs run the plan's entries” copied from ci.md](ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries)
[Source context for “The router: every check a pull request or the merge queue runs” copied from ci.md](ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs)
[Source context for “The census of file classes and the ShellCheck error gate” copied from ci.md](#the-census-of-file-classes-and-the-shellcheck-error-gate)
[Source context for “The quality report in the lint job” copied from ci.md](ci.md#the-quality-report-in-the-lint-job)
[Source context for “Why every Biome step prints every warning and error” copied from ci.md](ci.md#why-every-biome-step-prints-every-warning-and-error)
[Source context for “The Go module cache” copied from ci-caches.md](ci-caches.md#the-go-module-cache)
[Source context for “The Go legion's version arguments and the command that prints its envoy packages” copied from release.md](release.md#the-go-legions-version-arguments-and-the-command-that-prints-its-envoy-packages)
[Source context for “What the changes job copies, and why the order is the point” copied from ci.md](ci-job-ci-images.md#what-the-changes-job-copies-and-why-the-order-is-the-point)

## The shard, browser and lint jobs run the plan's entries

The lint job runs more steps: the `--runner-worker` case of `.github/scripts/gh-read.test.sh`, which reads the job's start off the real Runner.Worker, and a Bazel test has none among its parents, and on a pull request the quality report's steps (#the-quality-report-in-the-lint-job).

Lint keeps its 30-minute limit, including the quality report, which ends three minutes before that limit.

## What the lint job runs

The lint job's entry is the lint configurations of `.github/ci/configurations.json`, both on arm64: the configuration named `lint`, and the one named `lint-base`.
Each check that was a step of the lint job before, and the public private-name scan of the packed Claude Code plugin, is a target there, tagged manual so that a wildcard run of another configuration leaves it out, and holds as data every file it reads: the whole tree (`//:tree`) where it walks the tree or asks git for every tracked file, and then reads the checkout outside the sandbox; else the files it names, in a copy of them.
So the remote cache serves a check's result only for the files it read, and in an audit-mode run the lint job runs every check again and compares, as the shards do.

ShellCheck is the `shellcheck` rows' `ci_tool`, and the Go of the Go checks the Go SDK Bazel fetched, so no step installs either (.github/ci-notes/ci.md#where-a-jobs-tools-come-from-and-the-steps-that-became-targets).

## The router: every check a pull request or the merge queue runs

Job: `lint`
Jobs started: 1
Runner: arm64
What it does: the plan's lint entry and the Runner.Worker case

## The census of file classes and the ShellCheck error gate

The root .gitattributes gives every tracked path one value of the attribute `quality-class`: its
class. Git, not a program of this repository, decides a path's class: `git check-attr` and the
pathspec `:(attr:quality-class=NAME)` read the file, and the last line of it that matches a path
sets that path's value, so each path has exactly one. tools/quality/internal/census/classes.go
holds the table of classes: for each, the tools of the quality report that read its files, or the
reason no tool reads them.

Three fallback lines class a file by its directory: a file in a `bin/` directory or under
packages/daemon/docker/ is `shell`, and a file under packages/dispatch/e2e/ is `text`. Every line
of a file kind comes after them, so a file whose kind a line names takes that kind's class. A
file of a kind no line names, under one of those directories, keeps the fallback's class: under
packages/daemon/docker/ that is `shell`, which ShellCheck then reads. So a new kind of file there
needs its own line.

## The quality report in the lint job

The last steps of the lint job, after its targets, build tools/quality/cmd/quality and run
`quality report`: for each of eight standard linters (golangci-lint, tsc, dependency-cruiser,
Knip, ShellCheck, sqruff, ryl and markdownlint), the findings the change adds, removes and keeps,
read on the merge commit's first parent (the base) and on the merge commit (the head), with the
head's tool versions and the base's configuration files. A tool runs only when the change touches
a file of a class it reads (tools/quality/internal/census/classes.go), so with no such file the
report installs nothing. The job summary holds the table and the findings, the artifact
`quality-report` holds report.json for 30 days, and a step posts the check run `quality-report` on
the pull request's head.
These steps are the lint job's only steps that install a tool, and the only checks of the lint job
that are no target of the lint configuration: whether the report becomes one is still to be
decided.

The report's tools write the tree they read: on a change that reaches the dashboard's composite TypeScript programs, tsc's adapter (`tools/quality/internal/tools/tsc.go#tscBuild`) cleans and builds `packages/dispatch/.tsbuild/`, and `tools/quality/internal/tools/jsenv.go#PrepareJS` runs `bun install --frozen-lockfile` and builds packages/contracts.
On a pull request the report takes the job's checkout for the head side, as `tools/quality/cmd/quality/report.go#headTree` does where HEAD is the head, and the `all_files` of each package (`glob(["**"])`) holds every file under `packages/dispatch`, `.tsbuild/` among them once it exists.
So the report's steps come after the job's targets, and no target of the job reads what they write.

The steps run in the lint job, which every pull-request run already starts, and not in a job of
their own: a job of its own would add one runner allocation and one queue wait to every
push, and the shared runner pool is full at its busiest hours; it would repeat the checkout and
setup this job has already done; and it would hold the daemon's read of the head's checks open
while it ran (`packages/daemon/internal/daemon/merge_state_query.go#headChecks` waits on every
running check run).

The build and report steps run on `pull_request` alone, never on a merge group or a dispatch, so
the merge queue runs none of it. Each step carries `continue-on-error`, and the report step has
`timeout-minutes: 15` beside the report's own deadline of 14 minutes, so a finding, a tool that
cannot read its input or a hang never fails lint, and ci-ok never depends on the report. The
deadline starts with the report, so it covers the git reads, the base worktree's checkout (a
partial clone fetches each base blob then) and the queue read as well as the tools. The step
passes `--job-timeout` the job's own limit (`JOB_TIMEOUT_MINUTES`), and the report ends earlier
where that limit, counted from the job's start, leaves less than 3 minutes for the upload, the
check and the job's end; the summary names such a deadline, and with no time left each selected
tool's row is FAILED, naming the job's limit. The job's start is the `started_at` of the record
the queue read reads; when that read fails, it is the start of the step's Runner.Worker process,
read from /proc as `.github/scripts/gh-read.sh#_gh_read_deadline` reads it
(`tools/quality/internal/busy/busy.go#WorkerStart`). With neither, nothing keeps the report
inside the job's limit, so it sheds the whole-tree tools, as the busy limit below does, and says
why. The token the step passes reaches the queue read alone: the report takes `GH_TOKEN` out of
its environment before it starts a tool, git or docker. On a runner (`GITHUB_ACTIONS=true`) the
report removes none of its worktrees or files, since GitHub throws the runner away, so no cleanup
runs between the summary and the step's limit. The report's verdict is the check run
`quality-report`, posted complete through .github/scripts/post-check-run.sh, which no ruleset
requires. It is failure when a tool could not read its input, ran past its deadline or was not at
its pin (a FAILED row), or when a path has no class or one the table does not hold. A failed
check is read by Legion's daemon, which wakes the pull request's roles on "`<head>` failed
quality-report", so a role sees a tool that could not read the change as it sees any failed
check. It is neutral when a row is PARTIAL and none is FAILED: the tool ran, and the change holds
files it did not read (a TypeScript or JavaScript file in no tsc program, a Go file that the
default build tags leave out); the row keeps the counts of what it read, and the summary names
each file it did not, so the row is neither clean nor failed. GitHub and the daemon count neutral
as passed. Otherwise it is success. A new finding never fails it. The report writes the
conclusion into `conclusion` beside summary.md, and the post step posts failure when the file is
missing, as it is when the step's limit ended the report. A fork's read-only token cannot post a
check run, so the post step skips a fork's pull request; its job summary still holds the report.

The report sheds the four tools that read a whole tree (golangci-lint, tsc, dependency-cruiser and
Knip) when the lint job waited more than 5 minutes for its runner, which it reads from its own
job's record, and says so in their rows. The repository variable `QUALITY_REPORT=off` (Settings,
Secrets and variables, Actions, Variables) turns the build and the report off at once, without a
commit; deleting the variable turns them on again.

## lint/base-reading-steps

### What the lint job runs

Target: `//.github/scripts:check_daemon_api_contract`, `:shellcheck_check` (`lint-base`)
The step it was: the daemon API contract, and ShellCheck over the shell files the change adds or edits

`lint-base` holds the two checks that read the base commit and passes `--test_env=CI_BASE_SHA`, so only their keys follow the base (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against); each fetches the base from origin, one commit deep and without blobs, where the checkout lacks it.
The step that found main's commit under a merge group left with it: CI_BASE_SHA is that base now.

### The census of file classes and the ShellCheck error gate

The lint-base configuration's `//.github/scripts:shellcheck_check` runs
.github/scripts/check-shellcheck.sh with the ShellCheck of the `shellcheck` rows of
.github/ci-tools.yaml (0.11.0, a `ci_tool` the target holds), with `--norc --severity=error`
over the `shell`-class files the change adds or changes: `git diff --no-renames --diff-filter=d`
from the base commit to the checked-out commit, through the pathspec
`:(attr:quality-class=shell)`. When the change edits .gitattributes, .github/ci-tools.yaml or the
script, it reads every `shell`-class file instead, because a reclassified file or another
ShellCheck then reaches files the diff does not list. `--norc` and no `-x` make the result for
each file depend on that file alone, so once main holds no error, the changed files are the whole
set that can hold a new one. The base is CI_BASE_SHA (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against),
which the configuration passes with `--test_env=CI_BASE_SHA`, so the target's key follows the
base, and which the script fetches from origin, one commit deep and without blobs, where the
checkout lacks it; the daemon API contract check reads the same commit. When the `shell` class
lists no tracked file, the check prints UNKNOWN and fails: an edit of .gitattributes that leaves
the class empty passes the census, since every path still has a value, and would leave this check
nothing to read and a pass. A typo in one pattern that leaves the class non-empty is the quality
report's to show, as an unknown class value.

The script runs one ShellCheck process per file, with `--` before the file's name. One
ShellCheck process holds the memory of every file it read, so a process over many files grows
past what the runner holds and is killed with no finding printed. A process per file holds only
that file, but the largest shell files still need more than a share of the runner: each of the
two largest takes gigabytes alone, one of them more than 4 GiB. So a file of 400 KiB or more runs
alone, one after another, and every other file runs in groups of 32, as many groups at once as the
available memory holds in 4 GiB parts, at least one and no more than the CPUs. No cap holds a
process to its share: the Docker run that capped each one is gone with the image. A file with a
finding prints it in gcc form, and its status 1 needs no other line; any other status prints an
error naming the file and the status. With no changed `shell` file, xargs runs nothing and the
check passes.

## lint/bazel-test-steps

### What the lint job runs

Target: `//.github/scripts:ci_citations_test`, `:ci_citations_check`, `:bun_lock_check`, `:biome_tree_check`, `:image_build_inputs_check`, `//scripts/e2e/lib:bun_test_nats_image`, `:bun_test_worker_tar`
The step it was: the steps that ran `bazel test` already

### A citation names a symbol, never a line

A line number names whatever line a later edit moves there, and nothing reads a citation of a
file the citing change does not touch, so a line-number citation in the CI's own files drifts
with the next merge that edits the cited file. A citation under .github
is therefore one exact token on one line: a backtick, the path of a tracked file from the
repository root as git ls-files prints it, a hash, a name, a backtick, as in
`.github/workflows/ci.yaml#changes`. Several names are several tokens, each with its path.

.github/scripts/ci_citations.py reads every tracked text file under .github as plain text, and
claims this much and no more:
- a token whose path is no tracked file fails, and so does a token whose name its file's code
  does not hold. The code is the cited file as its language's own scanner reads it: Python's
  tokenize, the typescript package's parser for TypeScript and JavaScript (one bun run of
  .github/scripts/ci_citations_code.ts), go/scanner for Go (one go run of
  .github/scripts/ci_citations_code.go), and for shell, YAML and the other hash-comment kinds a
  pass that removes a hash comment outside quotes. So a rename fails the change that makes it
  even when a comment keeps the old name. In Python, TypeScript, JavaScript and Go an identifier
  must be one of the file's identifier tokens, so a string or a Python docstring that keeps the
  old name holds nothing either. Any other name, such as a quoted test title, must be text of
  the code whose ends run into no longer word: a letter, a digit, an underscore or a hyphen
  right beside an end that is one of those means a longer word, so setup-go is held by neither
  setup-golang nor setup-go-x;
- a code span that starts with a path word and goes on with a hash, a colon or two colons and a
  name, and is no token, fails: a citation in that span is either a token, which is held, or
  refused, never skipped. A code span is read as CommonMark pairs one, from its backticks to the
  next run of as many, over every line of its paragraph, so a span over three lines is read as
  one over two is. A token wrapped onto another line is refused rather than joined, for a token
  is one line so that a search for it finds every citation of its name, and where a wrap fell,
  at a space or inside a word, and what comment marker it added, is a guess. In a span's line
  break a comment marker is one only where a space or the line's end follows it, so a token
  wrapped just before its hash is refused too. A path word followed by a space alone is a
  command, such as `.github/scripts/release-push.sh release`, and is read as prose;
- a path word followed right away by a hash and a name, outside a token, fails: a token with its
  backticks left off, or one inside a code span that other text starts. A Markdown file's path,
  a hash and a heading's anchor, as this note's links are written, is a link and passes. Inside
  a code span that the path does not start, a colon after it is a command's or an annotation's,
  such as ::error file=ci.yaml::x, and is read as prose, as a space before a hash is;
- a line number written beside a path word fails, in each spelling its docstring lists, a line
  that wraps between the path and the number included. A spelling it does not list passes: a
  colon and a space before the number, an @ before it, "ln" or "around line" are none of them.
  The rule is the listed spellings, not every way to write a line;
- a backticked text that is no token fails only where it stands beside a path word: right after
  it (after nothing, a possessive, a comma, a colon or an opening parenthesis, on the path's line
  or wrapped onto the next), or followed by in, of or from and the path word, because either is
  the shape of a name written beside its path, which no check could hold. A citation is
  rewritten as a token, and a text that is no citation is reworded so that it does not stand
  beside the path. Any other backticked text is read as prose and is not checked, so a citation
  written further from its path, as in "ci.yaml holds, among others, the `x` output", is
  neither held nor refused. That is the stated limit of this rule, and the test shows it.

A path word is the path of a tracked file, the end of one that holds a slash or a dot, or a
capitalised file name such as CODEOWNERS. A backticked text with a hash in it that is no citation
reads as a token whose path names no file, so it is written without the backticks or reworded.
A name is chosen so that the rename of what the citation means fails it, and so is text the
cited code holds once: a word every such file holds, such as a YAML key like if: or a shell
case's command word, is no such name, and nor is text that another part of the same file holds
too, which the rename of the part the citation means leaves standing. The release command of
release-push.sh is cited by its case arm, `.github/scripts/release-push.sh#release)`: that file
holds the arm's text once, so the rename of the arm alone fails the citation, which a citation
of its usage line would not.

No file outside .github is read for its citations. The check runs in the lint job, which every
pull request and merge group runs, since a rename can be in any file of the repository, as the
lint configuration's `//.github/scripts:ci_citations_check`, beside its test,
`//.github/scripts:ci_citations_test` (.github/scripts/ci-citations.test.sh); each holds the pinned
Bun and Go its scanners need. The TypeScript scanner's bun run resolves typescript from this
repository, where the scanner stands: in CI from the node_modules of @bun_deps' install, which each
target places in the checkout (bazel/tools/defs.bzl). A local run with no
node_modules does not fail on that: Bun installs typescript itself into its own cache, at the
version the root package.json and bun.lock give.

### Why every Biome step prints every warning and error

Lint's whole-tree check runs .github/scripts/check-biome-tree.sh, which passes
`--max-diagnostics=none` and no `--error-on-warnings`. Biome does not read a file of its
`files.maxSize` or more and says so in one diagnostic, a warning from Biome 2.4.12 (an info
before), while it exits 0; the script fails naming each such file from that diagnostic, whatever
its severity mark. `--files-max-size` would not stand in for it: it does not change the limit of a
nested biome.json that sets none (packages/claude-envoy's), which stays at Biome's default of
1 MiB. With the mark read as one exact letter, the pinned Biome's `!` made the script blind to
every skipped file: .github/scripts/check-biome-tree.test.sh's size cases are what failed.

## lint/steps

### What the lint job runs

Target: `//:gazelle_diff`
The step it was: Check every Go package's BUILD.bazel is the one Gazelle writes

Target: `//bazel:test_inventory`
The step it was: Check every test file is in a Bazel test target

Target: `//.github/scripts:ci_bazel_jobs_test`
The step it was: the inventory cases against the Bazel graph (every configuration's patterns and targets, the reads of the targets that read more than they name, the tree aggregates, the lock and pin inputs, the Go name lists)

Target: `//.github/scripts:check_image_trigger_paths`
The step it was: Check image triggers cover every image input

Target: `//.github/scripts:check_bun_version`, `:check_playwright_version`, `:check_bun_workspace_manifests`, `:check_zod_version`, `:check_gh_version`, `:check_gitleaks_version`
The step it was: the Bun, Playwright, zod, gh and gitleaks version checks

Target: `//.github/scripts:check_azure_cli_lock_test`
The step it was: Check the Azure CLI lock pins requirements.in's versions and records its compile command (#why-the-azure-cli-lock-check-reads-two-files)

Target: `//.github/scripts:check_ci_images_tree`, `:check_ci_tools`, `:check_action_pins`
The step it was: the image rows, the tool rows and the action pins, every buildx step's `cleanup: false` among them (ci.md#why-every-buildx-step-skips-the-builders-teardown)

Target: `//.github/scripts:check_plugin_names`, `:check_kept_for_one_release`, `:check_fireevent_reasons`, `:check_readers_place`
The step it was: the plugin names, the things kept for one release, the fireEvent reasons and the reader's place

Target: `//.github/scripts:check_release_credentials`, `:release_push_fold_orphans`
The step it was: the release workflows' credentials and the changelog fragments' packages

Target: `//.github/scripts:gofmt_check`
The step it was: Check the Go daemon's formatting

Target: `//.github/scripts:check_legion_release_paths`, `:go_release_notices`
The step it was: the legion release's version paths, and the Go release archives' notices and cross builds

Target: `//.github/scripts:dispatch_envoy_boundary`
The step it was: Dispatch reaches Envoy through public packages

Target: `//.github/scripts:quality_class_check`
The step it was: Check every tracked path has a quality class

Target: `//.github/scripts:check_private_names_public`
The step it was: the public private-name scan, the lint job's second job before

Target: `//packages/dispatch:census_names`, `:check_editor_imports`
The step it was: the names census and the editor import rule of the Dispatch web package

`//bazel:test_inventory` and `//.github/scripts:ci_bazel_jobs_test` ask Bazel about the tree, and the Bazel that runs them holds its server until they end: each asks through `bazel/sh/nested-bazel.sh`, a second server with an output base of its own, which reads the runner's `~/.bazelrc` and setup-bazel's caches, since the targets inherit HOME, BAZELISK_HOME, BAZELISK_VERIFY_SHA256 and BUN_INSTALL_CACHE_DIR.

`//.github/scripts:check_azure_cli_lock_test` is no manual target: it is the check's harness, whose first case runs the check over the files it reads, and the arm64 configuration's `test/test` subtracts it from `//.github/scripts:all`, as it subtracts `:ci_citations_test`, so the lint job alone runs it.

### Why the Azure CLI lock check reads two files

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

The check was a step of the lint job, which ran it on every change.
Its target now is its harness's, `//.github/scripts:check_azure_cli_lock_test` (`.github/scripts/check-azure-cli-lock.test.sh`), in the `lint` configuration: the harness's first case runs the check over the two files as they stand, and its other cases hold each refusal.
The plan requests it in every run that requests the lint configuration's targets, and its inputs are the check, the harness and the two files, so the remote cache serves its result to a change that touches none of them, and a change to either file runs it again.
The harness runs the check with every proxy and package index pointed at a closed port and with stand-ins for uv, pip, pip3, curl and wget first on `PATH`: none of them is called.

### The census of file classes and the ShellCheck error gate

The lint configuration's `//.github/scripts:quality_class_check` refuses a path with no class
value and names it: `git ls-files ':(attr:!quality-class)' ':(attr:-quality-class)'
':(attr:quality-class)'` lists each path whose attribute is unspecified, unset (a line
`x -quality-class`) or set with no value (a bare `quality-class`). The [ShellCheck gate](ci-job-lint.md#the-census-of-file-classes-and-the-shellcheck-error-gate-1) reads
the `shell` class, and a shell file with no class is one it would never read. The check also
refuses a tracked .gitattributes outside the root: one could move files into or out of `shell`
where the gate's sweep trigger, which watches the root file alone, cannot see it. A value the
table does not hold passes that check, since the path has a value, and fails the quality report's
check instead (`tools/quality/internal/census/census.go#Check` counts it, `set` and `unset`
among them, as unknown). To add a class, add its line to .gitattributes and its row to
classes.go: the census package's tests TestRootGitattributesUsesOnlyKnownClassesAndEveryClass
and TestRootGitattributesSetsEveryClassByValue hold the two to each other.

### Dispatch reaches Envoy through public packages

The lint configuration's `//.github/scripts:dispatch_envoy_boundary` target runs golangci-lint
from packages/envoy over `./internal/dispatch/...` and `./cmd/dispatch/...`, Dispatch's server (the
second pattern does not reach cmd/dispatch-seed), with the configuration
`packages/envoy/.golangci-boundaries.yml`. Its depguard rule refuses an import of a package under
packages/envoy/internal that is neither Dispatch's own nor on the file's allow list, and its
forbidigo rule a use of the bus client's raw NATS handles: the methods `JS` and `Connection` and
the field `Conn` of bus.Client, which return the connection or the JetStream context, and its
methods `AddReconnectHook` and `ConfirmMarkedBy`, which hand the connection to the callback they
take. Neither reads a test file. The step has no `continue-on-error`, so a new such import or use
fails the lint job, and with it ci-ok, on the pull request and in the merge group: Dispatch
reaches Envoy only through its public packages. A file that has such an import or handle is
excluded there by its path and by a `text:` that names only the packages it imports or the
handles it uses, one rule per linter, with a comment naming the issue that removes them: a new
denied import or a new raw handle in that file still fails the step. The pull request that
removes one of them takes it out of that text, and deletes the exclusion with the last one. The
root .golangci.yml stays the quality report's, which blocks nothing
(.github/ci-notes/ci-job-lint.md#the-quality-report-in-the-lint-job), so the boundary changes none of the
report's counts.

Each rule names its own files in the configuration, not through the step's package patterns
alone: a later change can widen those patterns to more of Dispatch's packages and add rules of
its own, and a rule must keep to its files whatever the step loads. depguard's rule has a
`files` list: the files under internal/dispatch and cmd/dispatch, less `$test`. forbidigo has no
list of files, so two exclusion rules, each matching that rule's own message, set its files: one
drops its findings outside internal/dispatch/ and cmd/dispatch/ (`path-except`), the other those
in a `_test.go` file (`path`). Another forbidigo rule, with a message of its own, keeps its own
files. The configuration sets `run.tests` to false, which keeps the step from loading and
type-checking the test files while no rule reads them; a rule set that reads test files turns it
on, and these two rules leave the test files out by their own file lists either way. While the
step reads only Dispatch's server, the `path-except` rule matches no finding, and while
`run.tests` is false neither does the `path` rule, so golangci-lint warns that each is unused;
those warnings name no stale exclusion.

It is a target of the existing lint job, not a job of its own, so it adds no checkout or runner.
The plan requests it on pull requests and merge groups, and Bazel's cache decides whether it
runs. An audit-mode run runs it again, as it does the other lint targets.

The target reads golangci-lint's version from
`tools/quality/internal/tools/golangci.go#GolangciVersion`, the quality report's pin, and refuses a
missing version with an `::error` on that file.
It finds the pinned module's tree in the module cache with `go list -m`, which fetches nothing,
and runs `go mod download` only when the cache holds no tree, as
`packages/envoy/scripts/forced-order.sh` finds nats-server's. It then builds
`./cmd/golangci-lint` there with the Go SDK the target holds, `GOWORK=off` and
`GOFLAGS=-mod=readonly`, so the module's own go.mod and go.sum pin every dependency and nothing
writes to the cache. `go install <package>@<version>` would also look up the module's latest
version for a deprecation notice, and no module cache answers that under `GOPROXY=off`. The
binary goes in the test's temporary directory: a build from a module tree reports its version as
`(devel)`, so it does not go in the quality report's cache, whose binary prints the release.
The target then runs the same boundary command that lint ran before.
The target is listed among the runtime fetchers in `bazel/fetch/targets.json` and holds its
outage-drill marker.

Its data hold the `tree` and `go_tree` aggregates of packages/envoy/internal/dispatch and
packages/envoy/cmd/dispatch, which `bazel/tree-aggregates.sh` writes and checks.
The first pair holds every file under those directories, tests and fixtures included; the second
holds every Go package there and the sources of the repository packages it imports.
It also holds `//:go_work`, the boundary configuration and the file that pins golangci-lint.
The step-transitive-reads case of `.github/scripts/ci-bazel-jobs.test.sh` holds those inputs to
the target, including internal/pgmigrate and the internal/testpg/testdb helper that only the
tests import. A change to a test therefore invalidates this target too, though `run.tests: false`
keeps golangci-lint from loading it.

### What the changes job copies, and why the order is the point

The lint configuration's tree-mode image check, `//.github/scripts:check_ci_images_tree`, accepts `${{ matrix.model.postgres && '<pinned image>' || '' }}` in a workflow service.
An empty image starts no service.
The checker accepts only this matrix-flag form and checks its literal against the same pins as an unconditional image.

### The Go module cache

After the restore, `//.github/scripts:dispatch_envoy_boundary` finds the module's tree with `go list -m` and builds the tool there with Bazel's Go SDK and `GOFLAGS=-mod=readonly`, so a run with `GOPROXY=off GOSUMDB=off` resolves from the cache alone; it is not an outage exception.

### The Go legion's version arguments and the command that prints its envoy packages

ci.yaml's lint job holds the
list to what the release builds legion from (.github/scripts/check-legion-release-paths.sh) in
every run whose plan requests //.github/scripts:check_legion_release_paths, a target of the lint
configuration: it reads the step that
expands LEGION_VERSION_ARGS as GitHub Actions runs it, the paths release-push.sh parses out of it,
and the files git reads them as, so it also holds go.work, the release scripts and the target list,
which no `go list` names. The check's header says which program it asks each question of, and
what it fails on.
