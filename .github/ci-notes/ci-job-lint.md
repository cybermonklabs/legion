# Notes for the lint job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)
[Source context for “The envoy-infra module, its own workspace and its live tests” copied from ci.md](ci.md#the-envoy-infra-module-its-own-workspace-and-its-live-tests)
[Source context for “A cache restore comes before every step that can write a path it names” copied from ci.md](ci.md#a-cache-restore-comes-before-every-step-that-can-write-a-path-it-names)

The derivations and the history of the `lint` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## What the go-notices fill builds

go-notices is filled in a job of its own on ubuntu-24.04-arm, the runner of lint, whose notices step
the family belongs to. It keys on packages/daemon/go.mod's Go, which lint installs, though that step
also builds the envoy and infra modules' commands, and on the runner's architecture before the OS,
as lint's restore does: the entry holds the go-licenses that step runs, and an `<os>-<arch>` key
would start with the `go-notices-<os>-` prefix of a run of a workflow file older than the
architecture in the key, which then restores this arm64 program on x86_64.

The job runs the very script lint's notices step runs, .github/scripts/go-release-notices.sh: the
same loops over .github/go-release-targets.json, .github/agent-secrets-client-targets.json and
.github/envoy-infra-targets.json, with the same GOOS, GOARCH and CGO_ENABLED per target, so the
modules it downloads, the go-licenses it builds under ~/.cache/legion and the objects it leaves are
the ones lint restores. go-licenses sits there in a directory that names this runner's OS and CPU
(scripts/go-third-party-notices.sh), so a lint on another CPU that restores this entry finds no
go-licenses at its own path and builds one rather than run this one. One script and not a copy of
those loops, because a copy stops warming a target the day lint gains one, and nothing fails: lint
just builds those objects cold on every run.

## go_notices: lint's notices step: the Go packages it loads for every

lint's notices step: the Go packages it loads for every release target (`legion`,
the listener, the agent-secrets binaries and client, every envoy-infra command), the
workspaces they build in, the target lists, the script holding the loops and the
notices script it runs per target. Every Go and module file of the repository is in
it because scripts/go-third-party-notices.sh reads each target's `go list -deps`: a
new import changes the notices with no module file changed.
The same filter gates lint's release path check, which runs after that step's module-cache
restore: it asks `go list -deps` of each legion target as the notices step does, and reads
release.yaml, release-push.sh and release-build-legion.sh besides, which the filter names for it
(.github/ci-notes/release.md, "The Go legion's version arguments and the command that prints its
envoy packages").

## go_notices: The step loads each release target's packages and writes

The step loads each release target's packages and writes their notices; it runs no
test, and no package directory it loads under packages/envoy/internal holds a
Markdown file. The 230 that ride in today are the pmdoc parser's corpus
(internal/dispatch/pmdoc/testdata), which only the jobs that run pmdoc's tests
read, so a guide or a corpus case written under packages/envoy/internal starts no
notices build (dispatch://INFRA-1413's A2).

## The router: every check a pull request or the merge queue runs
go-notices puts the architecture before the OS in its key and the other families put it after:
its entry holds go-licenses, a program lint's notices step runs, and a run of a workflow file
older than the architecture in the key restores by go-notices-<os>-, which an <os>-<arch> key
starts with (ci-job-lint.yaml's restore step says what that did). 

## A citation names a symbol, never a line

A line number names whatever line a later edit moves there, and nothing reads a citation of a
file the citing change does not touch, so a line-number citation in the CI's own files drifted
with the next merge that edited the cited file (dispatch://INFRA-4017), and so did the line
numbers that the //ci: lines of the test files under packages/ cited. A citation under .github,
or in a //ci: line outside it, is therefore one exact token on one line: a backtick, the path of
a tracked file from the repository root as git ls-files prints it, a hash, a name, a backtick, as
in `.github/workflows/ci.yaml#browser_image`. Several names are several tokens, each with its
path.

.github/scripts/ci_citations.py reads every tracked text file under .github, and each //ci: line
of every tracked text file outside it, as plain text, and claims this much and no more:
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

Outside .github a //ci: line alone is read: a line whose text, after any whitespace, starts with
the five characters //ci:, the test that the parser of .github/scripts/ci_filter_sources.py puts
to each line of a Go file before it reads the rest as what a test reads
(`.github/scripts/ci_filter_sources.py#DIRECTIVE`). So every line that parser reads is read here,
and such a line in any other text file is read too, so that a guide's example is held as well.
Each such line is read alone, as that parser reads it: no rule reads across its end into the next
line, and a problem names the line it is on. Any other line outside .github, among them a //ci:
that does not start its line, as in a string or after code, is not read, held or refused. The
check runs in the lint job, which every pull request and merge group runs, since a rename can be
in any file of the repository, after the job's setup-go and its bun install, which its scanners
need, and its test, .github/scripts/ci-citations.test.sh, runs just before it. The TypeScript
scanner's bun run resolves typescript from this repository, where the scanner stands: in CI from
the node_modules that the lint job's bun install --frozen-lockfile fills from bun.lock. A local
run with no node_modules does not fail on that: Bun installs typescript itself into its own
cache, at the version the root package.json and bun.lock give.

## Why the lint job holds each of its scopes

The ci-ok-report step is the whole of this job's GitHub writing but one: it posts a failing ci-ok
with `checks: write` and names the run's jobs in it with `actions: read`. The quality report is
the one: its post step uses `checks: write` for the `quality-report` check run, and its report
step reads this job's own record with `actions: read`, for the queue wait its busy limit tests
(.github/ci-notes/ci-job-lint.md#the-quality-report-in-the-lint-job). `contents: read` is the checkout's.
The daemon API contract check reads no pull request: it, or on a merge group the job's step "Find
main's commit under this merge group", fetches its base from origin with git,
with no token. The pull request's text is the `pr-title` job's, which declares the scopes its own
routes read.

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

The lint job's step "Check every tracked path has a quality class" refuses a path with no class
value and names it: `git ls-files ':(attr:!quality-class)' ':(attr:-quality-class)'
':(attr:quality-class)'` lists each path whose attribute is unspecified, unset (a line
`x -quality-class`) or set with no value (a bare `quality-class`). The ShellCheck gate below reads
the `shell` class, and a shell file with no class is one it would never read. The step also
refuses a tracked .gitattributes outside the root: one could move files into or out of `shell`
where the gate's sweep trigger, which watches the root file alone, cannot see it. A value the
table does not hold passes that step, since the path has a value, and fails the quality report's
check instead (`tools/quality/internal/census/census.go#Check` counts it, `set` and `unset`
among them, as unknown). To add a class, add its line to .gitattributes and its row to
classes.go: the census package's tests TestRootGitattributesUsesOnlyKnownClassesAndEveryClass
and TestRootGitattributesSetsEveryClassByValue hold the two to each other.

The lint job's step "Check every shell file the change adds or edits with ShellCheck at error
severity" runs ShellCheck 0.11.0, the one the actionlint image of .github/ci-images.yaml carries,
with `--norc --severity=error` over the `shell`-class files that a pull request or a merge group
adds or changes: `git diff --no-renames --diff-filter=d` from the base commit to the
checked-out commit, through the pathspec `:(attr:quality-class=shell)`. The step is written
inline, with Git, that image and, on a merge group, edited-migrations-base.sh, so it adds no
script, no harness and no gate file. When the
change edits .gitattributes or .github/workflows/ci-job-lint.yaml, it reads every `shell`-class
file instead, because a reclassified file or a new ShellCheck then reaches files the diff does not
list. `--norc` and no `-x` make the result for each file depend on that file alone, so once main
holds no error, the changed files are the whole set that can hold a new one. On a pull request the
base is `pull_request.base.sha`, which can be older than the merge ref's first parent: that only
adds files to the set, never removes one. On a merge group it is main's commit under the group,
which the job's step "Find main's commit under this merge group" found with
edited-migrations-base.sh for the daemon API contract check too, so both checks measure the group
from one commit and the group checks the files of every entry ahead of it
(ci.md#the-commit-a-change-is-measured-against); where an earlier failure skipped that step, this step
finds the commit itself. `!cancelled()` lets the step report beside a failed
census step or any earlier failed step. When the `shell` class lists no tracked file, the step
prints UNKNOWN and fails: an edit of .gitattributes that leaves the class empty passes the census
step, since every path still has a value, and would leave this step nothing to read and a pass. A
typo in one pattern that leaves the class non-empty is the quality report's to show, as an unknown
class value. A dispatched run of main skips the step, as it skips the daemon API contract step of
the same job (`.github/workflows/ci-job-lint.yaml#check-daemon-api-contract.sh`): the change has
merged, and no base is there to compare with.

Each container runs one ShellCheck process per file, with `--` before the file's name, and 1 CPU.
One ShellCheck process holds the memory of every file it read, so a process over many files grows
past what the runner holds and is killed with no finding printed. A process per file holds only
that file, but the largest shell files still need more than a share of the runner: each of the
two largest takes gigabytes alone, one of them more than 4 GiB. So a file of 400 KiB or more runs
alone, one after another, capped at the runner's available memory less 1 GiB (4 GiB at least),
and every other file runs 32 to a container, capped at 4 GiB with no swap, as many at once as the
available memory holds in 4 GiB parts, at least one and no more than the CPUs. The caps keep one
file that grows past them from taking the runner's memory: the kernel kills that file's
ShellCheck alone, and the loop prints an error naming the file and the status. A file with a
finding prints it in gcc form, and its status 1 needs no other line. A container that ends
non-zero makes xargs exit 123, as does a `docker run` that cannot start its container (status
125); xargs exits 125 when a run is killed and 127 when it cannot start docker at all; each fails
the step. With no changed `shell` file, xargs runs nothing and the step exits 0.

## The quality report in the lint job

The last steps of the lint job build tools/quality/cmd/quality and run `quality report`: for each
of eight standard linters (golangci-lint, tsc, dependency-cruiser, Knip, ShellCheck, sqruff, ryl
and markdownlint), the findings the change adds, removes and keeps, read on the merge commit's
first parent (the base) and on the merge commit (the head), with the head's tool versions and the
base's configuration files. A tool runs only when the change touches a file of a class it reads
(tools/quality/internal/census/classes.go), so with no such file the report installs nothing.
The job summary holds the table and the findings, the artifact `quality-report` holds
report.json for 30 days, and a step posts the check run `quality-report` on the pull request's
head.

The steps run in the lint job, which every pull-request run already starts, and not in a job of
their own: a job of its own would add one runner allocation and one queue wait to every non-draft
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

Rule 4 of .github/scripts/check-ci-filters.sh needs a Run of a gate on the lint job to claim the
build's go command, and no gate file is added for it, since no new Python file is: the Run is in
.github/ci-gates/lint.go_notices.py, one of the job's two gates. So a change to the quality
command's own closure also runs the notices step and the release-path check. The report sheds the four tools that read a whole tree (golangci-lint, tsc, dependency-cruiser and
Knip) when the lint job waited more than 5 minutes for its runner, which it reads from its own
job's record, and says so in their rows. The repository variable `QUALITY_REPORT=off` (Settings,
Secrets and variables, Actions, Variables) turns the build and the report off at once, without a
commit; deleting the variable turns them on again.

## Dispatch reaches Envoy through public packages

The lint job's step "Dispatch reaches Envoy through public packages" runs golangci-lint from
packages/envoy over `./internal/dispatch/...` and `./cmd/dispatch/...`, Dispatch's server (the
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

It is a step of the lint job, not a job of its own. A lint check runs on every pull request and in
every merge group whatever its job's time
(.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue), and the lint
job already runs on both with Go set up, so the step adds no job, no runner allocation and no queue
wait, and repeats no checkout or setup.

It runs under the notices step's condition: when the go_notices filter matched, which it does for
every Go and module file of the repository, or when `changes` did not succeed. A change with no Go
file cannot add an import. It runs after the go-notices restore, since its go commands write the
module cache that restore names
(.github/ci-notes/ci.md#a-cache-restore-comes-before-every-step-that-can-write-a-path-it-names),
and so reads the modules that entry holds, those the release builds of this same module use among
them, rather than downloading them. The entry holds no golangci-lint: ci-caches.yaml's notices job,
which fills it, neither installs nor runs golangci-lint, so each run builds it.

The step reads golangci-lint's version from `tools/quality/internal/tools/golangci.go#GolangciVersion`,
the pin the quality report installs, so the repository keeps one pin, and fails with an `::error`
on that file when it finds no such line. `go install` of a package at a version builds it with the
Go setup-go installed, in module mode outside the workspace, so it reads no file of this
repository. It installs into `$RUNNER_TEMP/quality-cache/golangci-lint-<version>`, the directory
the quality report later in the same job runs that version from, under its cache
(`tools/quality/internal/run/env.go#DefaultCache`), and the report installs it only where no
binary is there (`tools/quality/internal/tools/golangci.go#golangciInstall`), so a pull-request
run builds golangci-lint once.

Rule 4 of .github/scripts/check-ci-filters.sh needs a Run of a gate on the job to claim each go
command a step starts. The version read, the install and the run are outside the simple form, so
`.github/ci-gates/lint.go_notices.py#GATE` pins the step whole, to
`.github/ci-gates/lint.go_notices.py#BOUNDARY_SCRIPT`, with one Run that stands for what golangci-lint
loads: a build (mode `build`) of those two patterns in packages/envoy, which loads their packages
without their tests and runs nothing, as golangci-lint loads them with `run.tests` false. The gate
reads the configuration and the pin file too, so a change to either selects the step. The cost of
the shared filter: it now also selects every file that sits beside the Go files of the packages
Dispatch's server builds from and every file they embed (cmd/dispatch/README.md among them), so a
change to one of those, or to the configuration, also runs the notices step and the release-path
check.

## Why every Biome step prints every warning and error
Lint's whole-tree check runs .github/scripts/check-biome-tree.sh, which passes
`--max-diagnostics=none` and no `--error-on-warnings`. Biome does not read a file of its
`files.maxSize` or more and says so in one diagnostic, a warning from Biome 2.4.12 (an info
before), while it exits 0; the script fails naming each such file from that diagnostic, whatever
its severity mark. `--files-max-size` would not stand in for it: it does not change the limit of a
nested biome.json that sets none (packages/claude-envoy's), which stays at Biome's default of
1 MiB. With the mark read as one exact letter, the pinned Biome's `!` made the script blind to
every skipped file: .github/scripts/check-biome-tree.test.sh's size cases are what failed.

## The envoy-infra module, its own workspace and its live tests
The per-target compile runs in the lint job's notices step.

## A cache restore comes before every step that can write a path it names
The step that broke this was a test: lint's "Check every NATS server a
script starts or installs is one the floor takes" runs `bun test scripts/e2e/lib/nats-image.test.ts`,
and that file runs `go build ./natsversion/cmd/natsfloor` when it loads.

Lint's job 138186405808 (run 45317043698, a dispatch of
72001eaa368, with the restore after that test) logged 1,139 such lines, 744 of them as `##[error]`
lines, over the five modules the test's build had extracted: github.com/klauspost/compress@v1.20.1
471, golang.org/x/crypto@v0.58.0 388, github.com/nats-io/nats.go@v1.55.0 241, nkeys@v0.4.16 30 and
nuid@v1.0.1 9. The rest of the entry did land, so the notices step after it was not cold: 92 s
there, against 102 s on a clean restore with the restore first (job 138246432797, run
45335461923) and 105 s for the same script in ci-caches.yaml's notices job (job 138205905737).
What the order cost was a restore that read as a miss, a log of errors that were no fault, and the
earlier build, which compiled with no cache at all: the floor test took 12.02 s in the first job and
8.02 s in the second. 
