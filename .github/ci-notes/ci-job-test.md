# Notes for the test and tooling-checks jobs' steps

The derivations and the history of `.github/workflows/ci-job-test.yaml`, which points into this
file. Each `# why:` line of that workflow names the section below that holds the text that stood
there. A value's own arithmetic stays beside the value.

## The steps of the test and tooling-checks jobs of ci.yaml, in a file of their own

The steps of `.github/workflows/ci.yaml#test` and `.github/workflows/ci.yaml#tooling-checks` jobs, in a file of their own.
ci.yaml's job of each id calls this file and passes its own id as `job`, and the job of this
file named for it runs while the other is skipped. Each caller keeps `needs: changes` and the
whole `if:` that decides whether its job runs, so the `if:` here only picks which of the two
that is. The two share a file because ci.yaml already calls as many reusable workflows as
.github/scripts/check-workflow-files.sh allows it
(.github/ci-notes/ci.md#two-jobs-that-call-one-file).

The split is for the filters. Each job's filter names this file beside ci.yaml, so a change to
these steps selects these two jobs alone, where a change to ci.yaml selects every job.

The two are the halves of what was one job, and no step of either reads the event or a label:
each step runs wherever its job runs, but those gated on their own filter below.
tooling-checks builds and checks this repository's own tooling: the Claude Code plugin build and
its build-input list, the changelog fold, the guides' layout, and the lint and typecheck of the
script directories that are no workspace. Those are build, lint and typecheck checks, which run
on a pull request whatever their time. test runs the tests: the `*.test.sh` harness of each
script under .github/scripts (and of scripts/daemon-contract-order.sh and scripts/red-at-base.sh),
the Bun suites of scripts/ and the live proofs' libraries. Its `test` output is held back on a
pull request without the label lane:test, so it runs in the merge queue
(.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue).

The daemon's Go tests, which the test job used to carry, are
.github/workflows/ci-job-daemon-go.yaml's; the session message-wait suite, the one step here
that needed a database, is .github/workflows/ci-job-sessions-script.yaml's, and no step of
either job needs one now; and check-private-names-port.test.sh, the one harness here that built
a binary of this head - so the only one whose reads were a whole Go closure on the test filter -
is .github/workflows/ci-job-private-names-port.yaml's.

Each harness step of the test job, and tooling-checks' guides step, runs behind a filter of its
own, which names that harness and the script it tests: so a change to one script runs one
harness instead of all of them. A step of a called workflow cannot read
`needs.changes.outputs.<name>` - inside a reusable workflow the only context carrying a caller's
value is `inputs` - so each calling job of ci.yaml hands this file one input,
`matched-filters`: the paths filter's own list of the filters that matched, or `all` on a run
that selects every job and on one whose filters fell open. Each gated step reads its own filter
out of it,
`inputs.matched-filters == 'all' || contains(inputs.matched-filters, '"<filter>"')`, the quotes
matching one whole name of the list, and `.github/scripts/check-ci-filters.sh` resolves that
through the caller's `with:` and holds the step to that shape (its rule 23). A gate added here
costs ci.yaml nothing (.github/ci-notes/ci.md#one-list-for-the-test-jobs-step-gates).

ci.yaml keeps both jobs running when `changes` did not succeed, "so this buys signal", and the
list is empty then. So each gated step reads `changes-result` too and runs whenever `changes`
failed, which is what the job did before the gates were written; lint spells the same term for
its own two steps. A gated step added here takes all three terms.

Each job's last step reports ci-ok for its caller: on a merge-group run the job's own result
decides, it posts the failing ci-ok at once (.github/actions/ci-ok-report), as every job of
ci.yaml ends. `ci-ok-changes` carries `.github/workflows/ci.yaml#toJSON(needs.changes)` for it.

## The workflow's GOPROXY

A `|` between proxy entries makes a go command fall through to the next source after ANY error,
where a `,` falls through only after a 404 or a 410 (Go's module reference, "GOPROXY protocol").
proxy.golang.org reset a download mid-stream and turned a Go lane red on a module whose hash
go.sum already holds (sjawhar/legion#2512); with `|direct` the command fetches the same bytes
straight from the source and checks them against go.sum, so this is a second path, not a weaker
check.

## The test job's timeout-minutes

No step here carries a -timeout of its own any more: the two go test steps that did, and
the Stage 1 proof beside them, are .github/workflows/ci-job-daemon-go.yaml's now. What is
left is the Bun install, the shell-script harnesses and a handful of Bun suites, the Claude
Code plugin build and the lint and typecheck steps having gone to tooling-checks below -
less than the 325 s of setup dispatch://INFRA-1052 measured before the plain Go step
started, less the tool installs that went with those steps. Thirty minutes is about six
times that, which leaves a slow runner room and still fails a hung harness inside the hour.

## The test job's step that uses ./.github/actions/install-changie

release-push.test.sh renders its fold-notes cases with the real changie; where changie is
absent, as on a developer's machine, those cases print a SKIP line and count nothing.

## Test the wait for a spent API budget and the retry ladder (a stand-in GitHub)

The three harnesses that stay steps of their own, run before the pool below queues any.
gh-read.test.sh's last case reads this job's own Runner.Worker among its parents, which a
pooled harness, whose parent is the pool's recorder, does not have; it and
dispatch-browser-run-reads.test.sh judge waits of a few seconds against the real clock
(gh-read.test.sh's 10 s window and 5 s after a reset, the run reads' 15-21 s sleep for a
reset 20 s ahead), which pooled harnesses on every core beside them could push past; and
harness-pool.test.sh tests the pool itself, so its verdict does not go through the pool,
and the pool is tested before the job relies on it.
gh-read.sh's wait for a spent API budget, with the real gh against a local stand-in
GitHub; its last case reads this job's own Runner.Worker, which only a runner has.

## Test the browser lane's run reads

The merge job's two reads of its own run, driven under a stand-in gh: the attempt route
the jobs read takes, the retry ladder's attempts and the waits between them, and the two
refusal messages are checked here rather than on a runner against GitHub. Its negative
control traces the drive with strace, which this job's ubuntu-24.04-arm image carries; the
harness refuses by name on an image without it.

## Test release scripts

The script harnesses from here on, each a bash script of fakes that mostly waits on its
fakes' answers, polls and deadlines rather than computing: as one step after another they
were 366 s of this job's 638 s median (n=416 green pull-request jobs, 2026-11-22, when the
job held the plugin build, lints and typechecks tooling-checks holds now) while the
runner's other cores idled. Each step keeps its name and its gate and hands its harness
to .github/scripts/harness-pool.sh, which queues it and returns; the harnesses run beside
each other, no more at once than the runner has cores, and beside the Bun steps after
them, and "Wait for the script harnesses and judge them",
the job's last step but the record upload and the ci-ok report, is their verdict and
prints each one's log. A
harness that needs an earlier step is queued after it: release-push.test.sh after
install-changie, disk_watch.test.sh after the user-namespace sysctl, check-ci-filters.test.sh,
ci-router-carry.test.sh, go-cache-working-set.test.sh, testcontainers_links.test.sh,
go-legs.test.sh, check-go-work-sum.test.sh, go-cpu.test.sh and red-at-base.test.sh after
setup-go.

## Test the harness case time reader

The reader of the record the pool keeps of when each harness line was written
(.github/actions/harness-times-upload uploads it): its cases build fixture records of
their own and read no artifact and no network.

## Test the Go CPU record's reader

Beside the reader above, and like it needing no Go: the reader of the envoy-go jobs'
spread and its factors runs on bash, Python and jq, over fixtures captured from real runs
and served by a stand-in gh, and reads no network.

## Test the tool fetch helper

The tool scripts, in the order they depend on each other: the fetch helper every
install goes through, the filler that puts the bytes in the copy that helper reads, the
gate that holds every row to its pin, and the rig that drives that helper against a
fault in the tool-fallback job.

## Test the e2e proof selector

The proof selector e2e.yaml's select job runs, over fixture trees and over this
repository's own .github/e2e-scripts.json and scripts/e2e/.

## Test the worker-image dispatch (a stand-in gh)

The dispatch e2e.yaml's head-worker-image job makes of worker-image.yaml, and its wait for
that run, against a stand-in gh that answers with GitHub's captured answers.

## Test the build-tag test lister

The lister the build-tag steps take their `-run` from, over fixture packages and over
this repository's own tagged test files.

## Test the edited-migrations check's choice of base (fixture git remotes; no GitHub)

The base envoy-go-build's edited-migrations check compares a run's tree with, per event,
over fixture remotes cloned one commit deep as actions/checkout leaves a run's tree, and
whole as a developer's clone is.

## Test the fetch that gives a depth to a shallow checkout alone (fixture git remotes; no GitHub)

The fetch edited-migrations-base.sh and ci-filters-generate.sh take a commit through: a depth
in a shallow checkout, none in a whole clone, which a depth would make shallow.

## Test the browser lane's blob attempt selection

The attempt selection dispatch-browser.yaml's merge job runs over the legs' blob
artifacts. A run holds every attempt's artifacts, so the newest of each leg has to be
chosen or a re-run is judged on the attempt it replaced; these are the assertions that
hold that, and they belong here beside ci-ok's, which choose an attempt the same way.

## Test the browser lane's second read of its binaries (a stand-in GitHub)

The second read of the binaries artifact the shard and alone jobs make when
actions/download-artifact's first did not complete, against a stand-in GitHub whose blob
stalls partway, serves bytes off the artifact's digest, or is not there.

## Test the browser lane's reading of its rows

Reading one of dispatch-browser.yaml's merge job, run through that job's own call over
fixture blob directories and a stand-in for its jobs read: what it says of the legs for
each way its download and selection steps can end, a download that never ran among them,
which it once reported as legs that sent no blob (run 44754426131, attempt 1).

## Test the browser lane's memory and CPU sampler

The memory and CPU sampler dispatch-browser.yaml's two browser steps run, over fixture
sample files: its two readings are pure functions of those files, so the numbers and the
notice titles are held here, where no browser and no runner are needed.

## Test the browser lane's shard record

What a shard leg of dispatch-browser.yaml keeps after its run, over fixture run
directories: each stack's server logs and its Postgres log, which holds every reset's own
lines, copied whole into the record, and the slowest resets printed.

## Allow unprivileged user namespaces (the machine watch's test)

The machine watch's test runs as the first process of its own unprivileged user, mount and
PID namespaces, so no sampler it starts outlives it, and its falling-least case watches a
tmpfs it mounts in a further namespace, so that no other writer moves the free space it
reads; both fail rather than skip under GITHUB_ACTIONS. Ubuntu 24.04 restricts unprivileged
user namespaces with an AppArmor sysctl, so the job turns it off on its throwaway runner,
as daemon-go does (`|| true`: a runner image without the key restricts nothing), and the
unshare after it is the verdict that the restriction is gone.

## Test the architecture-check action's go-path mode

main's #4929 added it as a step of its own after the pool was written; it reads nothing
outside its own mktemp directory and the go stand-ins it puts on PATH there, so it is
queued like the other harnesses.

## Test the search-measure helpers

scripts/search-measure's helpers: the password a DSN carries reaches psql in PGPASSWORD
alone, in no argument (pg_test); the harvest and the load write and load, a row at a
time, what reading every answer and every file at once did (stream_test); and the
runner and analyzer report each search mode (measure_test); and the set reader validates
and counts frozen sets and checks second-judge agreement (quality_set_test); the query
runner saves its requests and ranks (quality_run_test); the scorer checks measures,
intervals, paired differences and exclusions (quality_score_test); and the judge fills
prompts, grades missing pairs and saves judgments (quality_judge_test). The outcome tests
check the production command, baseline comparisons and date exclusions (quality_outcome_test).
The gate tests check both modes, thresholds, rank losses and record history (quality_gate_test).
The candidate tests check reading search records, filtering, row shape and uploading part (c) candidates (quality_candidates_test).
Stand-ins answer for psql, Dispatch and the model gateway, so the tests need no Postgres or external network.

## The test job's step that uses actions/setup-go

Go, but no Actions cache: the go-daemon entry holds what compiling packages/daemon
leaves behind, and it went to .github/workflows/ci-job-daemon-go.yaml with the steps
that compiled it. What runs go here is the held-port build of the envoy listener below,
the CI-filter check's go list over a scratch module, the legion release path check's over
a scratch pair of modules, the build-cache prune's builds of a scratch module, the
testcontainers link check's go list over fixture modules, the Go legs harness's go list over
a scratch module, the go.work.sum check's downloads of the root workspace and of
packages/envoy's, its harness's downloads over fixture workspaces from a file proxy, the
build-tag lister and the go test runs of the red-at-base harness's scratch repository,
none of which
that entry is filled for. The daemon's go.mod is still the one Go pin of this repository's
three modules that a job without one of its own reads.

## Test the red-at-base tool (a scratch repository)

After setup-go: its scratch repository runs go test, and bun test, at a base commit.

## Fetch the filters the changes job selected this run's jobs by

The filters this run's changes job computed, which no file of the repository holds: one
case of the check below holds them to what this repository's Bun jobs compile and read, and
the router outputs' harness reads the filter names from them, both reading the run's own
file rather than computing them a second time. Before those two harnesses are queued: each
takes the file's path in its step's env, and reads the file when the pool starts it.

## Test the CI filter check

After setup-go: its fixtures run go list over a scratch module.

## Test that two jobs added to the router merge cleanly, and the carry

After setup-go: two jobs added to a copy of the router beside two different jobs merge with
no conflict, and ci-router-carry carries a branch made over the old layout (its header says
how); its last case runs check-ci-filters.sh over a copy of the whole tree, which runs go
list.

## Test the build cache prune of the cache fills

After setup-go: its first cases build a scratch module with the real go, the one that
marks the cache entries a build uses, which the script under test reads. A pooled harness
takes the PATH of the step that queued it, and the cases set a GOCACHE, GOPATH and module
of their own under their mktemp directory, so the harnesses beside it share none of them.

## Test the testcontainers link check

After setup-go: the ci-filters job's check that no command and no self-starting test
binary links testcontainers-go, over fixture modules whose stand-in for it is a local
replace, so it downloads nothing.

## Test the Go legs' package lists

After setup-go: its fixtures run the real go list over a scratch module with no
requirement, which reads no module cache and no network.

## Test the go.work.sum check over fixture workspaces and a file proxy

After setup-go: the harness runs the real Go over scratch workspaces, each with its own
module cache and requirements served by a file proxy, so nothing comes from the network.

## Test the Go CPU record's wrapper and runner

After setup-go: its W12 case runs the real go test, go run, go vet and go list through the
wrapper over a scratch module, with a build cache, module cache and GOFLAGS of its own.

## Test the TypeScript filter check

Beside the check above, and needing no Go and no Bun of its own: its fixtures list each
program with a stand-in bunx.

## Test the go test step expansion

Beside the two checks above, and needing no Go either: every case is text, read by the
line and step readers of .github/scripts/go-test-step-expansion.py (the step reader over
every go test step of ci.yaml and the workflows its jobs call, so a step it would refuse
fails here), the hash of a script .github/scripts/audited_scripts.py's AUDITED_SCRIPTS
pins, or check-ci-filters.sh's TAG_RUNS reading of each step that is such a script, which
must be the expansion tool's. The script's own run compiles the three Go modules it covers
and is run by hand rather than by any job.

## Test the legion release path check and the legion build it asks

After setup-go too: the check's fixtures run go list over a scratch pair of modules, and
the build's build and list a scratch legion for two targets. One step and one filter for
both, each queued as a harness of its own: the check runs the build script's modes in every
fixture, so the one filter selects both.

## Test the router outputs' label terms

The label terms of ci.yaml's changes outputs, evaluated from ci.yaml itself: the lane
labels and a label that names nothing, full-ci among them. After the fetch above: the filter names are the
computed filters'.

## Check that every checksum a download in the root or the envoy workspace needs is committed

After setup-go, which installs the Go packages/daemon/go.mod pins; go.work and
packages/envoy/go.work pin the same version, so the check switches no toolchain in either
workspace. After the harnesses above are queued, so they run beside its downloads rather
than after them.

## Test the live proofs' libraries (the proof human's check, the model gateway key command, the held-port helper)

After setup-go, since held-port.test.ts builds the real envoy-listener and hands it a held
socket; and after the harnesses above are queued, so they run beside it rather than
after it (check-ci-filters.test.sh alone took 100 s in run 45107561644's test job).
nats-image.test.ts and worker-tar.test.ts are left out: lint runs both on every run,
whether or not the test job runs.
The root package.json's test:e2e-lib holds the run, so CI and every local or pod runner use
one command (bun run hands it the --path-ignore-patterns after the script's own words):
--timeout bounds each row, and each beforeEach or afterEach hook, at 200 s, in place of Bun's
default of 5 s (Bun 1.4.4 reads no [test] timeout from bunfig.toml). It is a hang guard only:
each row's verdict is its own assertions. Measured with 8 busy loops on the two CPUs the whole
directory ran on (2026-11-20, main d36289cb84), the slowest row that passed took 98.5 s and 58
rows took more than 5 s; 200 s is about twice the slowest. The rows whose shells wait set
their own bound in their file and give up 20 s inside it, so a wait that gives up still names
what it waited for. --parallel=8 runs the files in eight worker processes
rather than one after another. Most rows wait on a child process, a socket or a bound rather
than compute, so eight workers on this runner's four CPUs finish sooner than four: the step
took 50.4 s with one worker per CPU (job 137329421934) and 34.2 s with eight (job
137338546977), against a median 178 s run alone over 412 pull-request runs of 2026-11-22,
before the harnesses above ran beside it. app-logins.test.ts's rows, 32.5 s in that run, are
one file in one worker, the floor of the step at any worker count.

## Wait for the script harnesses and judge them

The verdict on the script harnesses the steps above queued: it waits for the last of them,
prints each one's log in a group of its own with its wall and CPU seconds, and fails naming
each harness that failed (.github/scripts/harness-pool.sh). Every harness step has a gate
of its own, so a change that reaches none of them queues none, and --allow-none passes
that run; a run that queued any is judged on all of them. It runs after a failed step too,
so a harness queued before the failure is still judged and its log shown. `!cancelled()`
rather than `always()`: the runner signals a running step on a cancel only when its
condition no longer holds, and the wait answers that signal by naming each harness still
running with its log so far; `exec`, so the signal reaches the wait itself.

## Name the script harnesses a cancelled job left

A job cancelled, or past its timeout, before the step above began: name each harness it
queued as it is, with its log so far, rather than lose them with the job.

## Upload the harness case times

When each of those harnesses ran each of its cases: the pool stamps every line of every
harness's log with the time it was written, and this keeps that record for 90 days, the
repository's default (.github/actions/harness-times-upload,
docs/testing/when-each-shell-harness-ran-its-cases.md). GitHub
stamps a job's log by the line and the wait above prints each harness's log at the end,
so the job's own log says only when the wait printed it. `always()`, so a cancelled or
timed-out job keeps what was stamped before it ended. `continue-on-error`, since nothing the
pool records may change what a test run decides: a failed upload is a red mark on this step
alone, the job and its ci-ok report keep the harnesses' verdict, and the reader reports the
lost record as UNKNOWN.

## The tooling-checks job's timeout-minutes

The steps the test job ran before the split, less its tests: the same Bun install, and the
builds, lints and typechecks that ran beside the harnesses. No run has measured them apart
yet, so the limit stays the one they ran under there.

## Build, check and pack the Claude Code plugin as the release does

The very command release.yaml's claude_envoy_build runs, so a pull request whose source
that job would refuse fails this job, and with it the required ci-ok, instead of merging
and then failing every release. What it builds and checks:
packages/claude-envoy/scripts/verify-build.sh.

## Check the Claude Code plugin's build input list covers what the build reads

release.yaml's $CLAUDE_ENVOY_VERSION_ARGS covers scripts/build-inputs.txt, so a build input
missing from it is one no release bumps a version for.

## The tooling-checks job's step that uses ./.github/actions/install-changie

The step below renders this checkout's own fragments with changie.

## Check every changelog fragment renders

Nothing renders a changelog fragment between the merge and the release that first ships
it, so a fragment changie refuses would fail that release's build job, and every run
after it, until a fix merges. This renders every fragment of every listed package here
instead, inside a required check. It runs in this job rather than beside fold-orphans in
lint because this job installs changie.

## Check the guides' semantic line breaks

The guides' own layout, in this job because it installs Bun's dependencies, which the
test's Markdown parser needs (`scripts/semantic-line-breaks.guides.test.ts#mdast-util-from-markdown`). The
step has a filter of its own, guide_layout, naming the repository guides, every
docs/testing/*.md rule and every docs/rollbacks/*.md file, the README among them, that the
test reads, and the checker it spawns, so a run that changed none of them skips this step.
No other step of this job reads one of those Markdown files; the typecheck below compiles
the checker and its tests.

## Typecheck the semantic line-break scripts

scripts/tsconfig.guide-layout.json, the project the quality report reads too, includes the
checker and its tests.

## Typecheck the Dispatch census script

scripts/dispatch is no workspace; the root package pins its TypeScript and Bun types.

## Typecheck the GitHub App registration script

scripts/github-apps is no workspace either; the root package pins its TypeScript and Bun types.

## Typecheck the session message-wait script

scripts/sessions is no workspace either; the root package pins its TypeScript and Bun types.
The suite itself is .github/workflows/ci-job-sessions-script.yaml's: it creates a
session-store database of its own and refuses without one.

## Typecheck the approval-eval statistics

scripts/approval-eval is no workspace either; the root package pins its TypeScript and Bun types.

## Typecheck the e2e scripts and their tests

scripts/e2e/lib is no workspace either. Its tsconfig.json takes every TypeScript file under
the directory (`**/*.ts`): the read tools and the step models comparator, and every other
script, fixture and test there. It takes the TypeScript drivers beside it in scripts/e2e
too (`../*.ts`), which the live proofs run and no other program compiles. The answers of
the plan ratings read and the step records read are typed to the contract. The root
package pins their TypeScript and Bun types. The tests themselves run in the test job's
bun test of scripts/e2e/lib.
