# Notes for the dispatch-browser job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `dispatch-browser` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## dispatch_browser: The browser suite (dispatch-browser), which .github/workflows/dispatch-browser.yaml

The browser suite (dispatch-browser), which .github/workflows/dispatch-browser.yaml
holds: the shards, the three `-alone` projects, the two-process job, the
fake-embedder job, the visual review and the merge job. Every entry is something a
browser row reads: the dashboard and its contracts, the Dispatch server its harness
builds, and the two workflow files that hold the steps. The retired `dispatch` job's
filter also held three fixture sets whose only readers are the dashboard's and the
proof editor's unit tests, and they are not here: dispatch-ui's filter names all
three, and with the dispatch-browser-pr selection expression ungated on a pull request they would
start the lane's shard machines and the merge job for a fixture-only change. The
dispatch_browser gate (browser_gate in .github/scripts/ci_job_reads.py) declares this
suite's reads, and the changes job computes this filter from them. Both gates start
with browser_gate. The full gate also keeps packages/envoy/internal/cipher/store/**.

## dispatch_browser: dispatch_ui's set, which the SPA and the e2e helpers load,

dispatch_ui's set, which the SPA and the e2e helpers load, with the bundle of the
dispatch command its rows spawn through `packages/dispatch/e2e/dispatch-cli.ts#dispatchEntry` and `packages/dispatch/e2e/dispatch-cli.ts#runDispatch`, dispatch_two_builds_go's
set (ci_ts_programs.py, LISTED, says why). Its jobs' contracts build
(`build:dispatch`) compiles nothing outside the first.

## dispatch_browser: The memory and CPU sampler the shard and alone jobs'

The memory and CPU sampler the shard and alone jobs' browser steps start and read
back, the reading of the lanes' PostgreSQL those two jobs run before the suite,
the script the merge job runs to take each leg's newest attempt, and the script
that makes the merge job's two reads of its own run, which reads this run's own
attempt's jobs and says a refused blob download was a refused read. Beside them,
the twelve scripts that hold the bodies of the shard, the alone, the visual and the
merge jobs' steps: the shard job's wait for the file store it starts, its
browser step and the record of what that run left behind, the alone job's
browser step and its own record step, whose text differs from the shard job's
because no file store runs on that machine, the visual job's run against the
baselines, and the merge job's merge of the legs' blob reports, its four
readings - the rows, the flake rate, the leg exits and the row durations - and
the verdict that fails the job on a red leg or a failed row. The Playwright
install both jobs ran stood here too, with the pinned apt list it installed, the
key their apt archive cache was read under and the check that the list had not
fallen behind Playwright: those two jobs run in the image this repository builds
now, which carries the browsers and their host packages, so all four files are
gone (dispatch://INFRA-1443).

## dispatch_browser: The file store's one-collection rule, which the shard job's wait script and its check step run

The file store's one-collection rule: .github/scripts/dispatch-browser-wait-for-store.sh,
which the shard job's step "Wait for the S3-compatible server" runs, runs its prepare and its
check, and the step "Check that no write grew the file store" after the browser step runs its
check again. internal/tests3 embeds the same file for the Go tests' server, which envoy_go's
'packages/envoy/**' already selects.

## dispatch_browser: The container image the shard and alone jobs run in and

The container image the shard and alone jobs run in and everything that decides
which bytes it is: the row that pins its digest, the Dockerfile it is built from
and the workflow that builds it. A change to any of them changes what those jobs
run inside, so they run (dispatch://INFRA-1443). The row is named as the whole
file because a paths filter matches files and not rows, so any row change
re-runs the browser jobs; that is correct and cheap. The two-process and merge
jobs are on this same filter and run in no container, so an image change runs
them too, which costs a five-minute Chromium job and keeps one list rather than
two.

## dispatch_browser: The one markdown fixture table: the browser row each

The one markdown fixture table: the browser row each of the seven parity families
whose shapes the corpus holds keeps reads it through `packages/dispatch/web/src/__tests__/pmdoc-fixtures.ts#pmdocFixtures` and `packages/dispatch/web/src/__tests__/pmdoc-fixtures.ts#TABLE_PATH`
in `web/src/__tests__`: pmdocFixtures parses the file whose path is the new URL of TABLE_PATH. This
entry declares that read explicitly and selects nothing on its own: the
`*dispatch_server` anchor this filter takes already matches it through its
own 'packages/envoy/internal/dispatch/pmdoc/**', as it does the block schema
`packages/dispatch/e2e/engine-reading.ts#blockSchema` reads. Measured with ci_filter_coverage.changes_filters
and workflow_paths.PathsFilter under both quantifiers: this filter covers the
table with the entry and without it, where dispatch-ui's own entry for this same
path covers it only with, that filter naming no anchor that reaches the table.
Those three are named rather than cited by line: a citation into this file moves
with every comment added above it, and one entry's line number took four values in
two rounds that way.

## dispatch_browser: The list of the texts an upload refuses for the text alone,

The list of the texts an upload refuses for the text alone, which
`packages/dispatch/e2e/artifact-dry-run.e2e.ts#rows` reads, from the new URL
`packages/dispatch/e2e/artifact-dry-run.e2e.ts#textRefusalsFile` holds: that
spec runs each row of the list in each combination it runs, so a change to the
list changes the spec's rows. This entry alone selects the list for this job:
the `*dispatch_server` anchor this filter takes holds
'packages/envoy/internal/dispatch/api/*', which matches the files of that
directory and none of its testdata/ directory, and no other pattern of this
filter matches the list. Measured with ci_filter_coverage.changes_filters and
workflow_paths.PathsFilter under some-with-excludes, the quantifier the changes
job reads this file under: this filter covers the list with the entry and not
without it.

## dispatch_browser: What stood here was the file store's own image declaration

What stood here was the file store's own image declaration and the
pull-test-images action: no job of this suite pulls an image or runs a docker
command now, since a job inside a container can do neither. The shard job starts
the `weed` binary its own image carries instead, so neither file reaches it.
The real secrets broker e2e/broker-approval.e2e.ts approves a request on, the dev
OIDC issuer it trusts, and the seeding step that logs its service in and enrols its
pods: the packages `go list -deps ./cmd/cipherd ./cmd/dev-oidc-issuer
./internal/cipher/ciphertest/requestseed` lists in packages/envoy beyond the
Dispatch server's, which e2e/run-broker.sh builds in one `go build`.

