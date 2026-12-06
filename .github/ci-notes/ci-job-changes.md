[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

# Notes for the changes job's steps

The derivations of the `changes` job of `.github/workflows/ci-job-ci-filters.yaml` that a `# why:` line of that job names.
`.github/workflows/ci.yaml` calls it as `changes`.
The rest of the router's notes are in `.github/ci-notes/ci.md`.
A value's own arithmetic stays beside the value.

## The changes job's timeout, below the sum of its steps' own

`changes` sets `timeout-minutes: 40` (and `JOB_TIMEOUT_MINUTES: 40` for `gh-read.sh`'s wait, held
equal by `check-workflow-files.sh`), the ceiling it has on `main`. The ceiling bounds the job, not
the sum of its steps' own timeouts, which is higher on some events. The steps' own timeouts: 9 for
`generate` (`ci-filters-generate.sh` stops this tree's run at 300 s and kills it 15 s later, and
bounds the base's fetch at 65 s and its install at 125 s, so it ends within 505 s); 5 for `scope`
(`.github/scripts/ci-scope.sh`, with `STEP_TIMEOUT_MINUTES: 5` for `gh-read.sh`); 3 each for the
two cache restores, the checkout, the Go install, Bun's setup and install, the merge base, the
upload and the paths filter; and 1 each for `ref`, `schedule` and the statement of what decided
each slow suite. The steps that can run on each event sum to:

- a pull request, an approval's call and a merge group, which run every step: 44 (a merge group
  runs the merge base too, since it measures its change from main's commit under it,
  .github/ci-notes/ci.md#the-commit-a-change-is-measured-against);
- the release comparison, which skips the paths filter and the statement: 40;
- a scheduled run and a dispatch of `main`, which skip the merge base, the second cache restore
  and the paths filter: 35;
- a request and a refusal, which also skip the statement: 34.

`.github/scripts/ci_router_outputs.py --step-limits` prints these steps for an event, each with its
limit, and their sum, and `.github/scripts/ci-router-outputs.test.sh` holds which steps each event
runs.

The job's own time is far below its ceiling. On 20 successful `changes` jobs of recent runs, the
job took a median of 47 s and at most 89 s; its slowest step, the filter computation, took at most
63 s, and `scope` took at most 7 s on a request. A step that reaches its own timeout fails the job
at once; the ceiling stops only a job whose steps each stay within their own limits and together
run past 40 minutes, as in a sustained outage.

## How the dispatch inputs reach the scope step

`ci.yaml` passes `job: changes` to select this job of the shared file.
That selector is not the dispatch's `job`, which names the work the dispatch requests.
The caller therefore passes the dispatch's value as `dispatch-job`, and the scope step reads `inputs.dispatch-job` for `JOB`.
The other five dispatch inputs keep their names:

| Scope variable | Input read in ci.yaml | The caller's with | Input read in the called job |
| --- | --- | --- | --- |
| `JOB` | `${{ inputs.job }}` | `dispatch-job: ${{ inputs.job }}` | `${{ inputs.dispatch-job }}` |
| `PULL_REQUEST` | `${{ inputs.pull-request }}` | `pull-request: ${{ inputs.pull-request }}` | `${{ inputs.pull-request }}` |
| `HEAD_SHA` | `${{ inputs.head-sha }}` | `head-sha: ${{ inputs.head-sha }}` | `${{ inputs.head-sha }}` |
| `ISSUE` | `${{ inputs.issue }}` | `issue: ${{ inputs.issue }}` | `${{ inputs.issue }}` |
| `CHECK` | `${{ inputs.check }}` | `check: ${{ inputs.check }}` | `${{ inputs.check }}` |
| `TWO_BUILDS_PREVIOUS` | `${{ inputs.two-builds-previous }}` | `two-builds-previous: ${{ inputs.two-builds-previous }}` | `${{ inputs.two-builds-previous }}` |

Each `with:` expression is evaluated in `ci.yaml`'s context, and the called job reads the `workflow_call` inputs it receives.
Only the scope step's `JOB` read changes its input name.
No step of `changes` reads `migration-base` or `round-trips`, so neither is passed to this file.

## The permissions come from the caller

The `changes` caller in `ci.yaml` grants `contents: read`, `actions: read`, `checks: write` and `pull-requests: read`.
The called `changes` job declares no `permissions:` and runs with that caller's grant.
Keeping the grant on the caller also leaves the other caller, `ci-filters`, with its own three scopes: `contents: read`, `actions: read` and `checks: write`.

## The outputs that ci.yaml reads

Each output of the called `changes` job has an output of the same name under `on.workflow_call.outputs`, whose value is exactly `${{ jobs.changes.outputs.<name> }}`.
`ci.yaml` still reads them as `needs.changes.outputs.<name>`.

To add a job's router output, add its expression under `jobs.changes.outputs` in `.github/workflows/ci-job-ci-filters.yaml#changes` and a same-name pass-through under that file's `on.workflow_call.outputs`.
Put both entries beside the same neighboring job's output, preserving the corresponding order in the two mappings.

`.github/scripts/workflow_paths.py#router` follows the `changes` caller's local `uses:` and returns the host path, its `changes` job and those outputs.
It refuses a workflow output that maps to anything but the job output of the same name, or a job output with no workflow output.
Rule 19 of `.github/scripts/check-ci-filters.sh` reports those refusals, so a dropped or swapped output cannot pass the check.

The reusable-workflow probe, [run 47589088690](https://github.com/cybermonklabs/legion/actions/runs/47589088690), measured the call beside plain jobs.
Both delivered `set=yes` written before a later failure or timeout, and their results were `failure` and `cancelled`, respectively.
A re-run of the failed jobs kept the successful call's outputs, as it kept the successful plain job's.
The call included each declared but empty or unwritten output with value `""`, where the plain job omitted those keys.
The call's skipped second job did not skip its three dependents.

## The names in the Jobs API

The same probe listed `called-ok / one` as successful and `called-ok / two` as skipped: the API names each called job as `<caller> / <called job>`, including the unselected half of a call.
With this file's job ids and no job `name:`, the router's nested name is `changes / changes`, and the unselected halves are `changes / ci-filters` and `ci-filters / changes`.
A caller skipped by `ci.yaml`'s own `if:` has only its caller name, `changes`, rather than a nested job name, as the skipped `tooling-checks` caller in [run 47581036144](https://github.com/cybermonklabs/legion/actions/runs/47581036144) did.
`large-pr-lanes.yaml` calls `ci.yaml` as `approval`, adding that prefix to the router's name: `approval / changes / changes`.

The `mine` function in `.github/scripts/ci-ok-report.sh` accepts a job name equal to the caller's id or starting with that id followed by ` / `.
`.github/scripts/runner-shutdown.sh` uses the same test for this run's check runs.
Both therefore include the nested names without matching the called job's id alone.
The report script takes `changes`' result and outputs from the caller's `toJSON(needs.changes)`, not from its Jobs API name.

`.github/scripts/runner-shutdown.sh#runner_shutdown_kills` reads annotations for each matching check run until a failure that is not a runner shutdown ends the loop.
A lookup for a failed `changes` or `ci-filters` caller can therefore add one annotations GET for its skipped half.
That read is conditional: an ordinary failure can stop the loop before it reaches the skipped half.

## What a change to the host file selects

`.github/scripts/ci_job_reads.py#CI_SELF` names both `ci.yaml` and the file that holds `changes`' steps.
It takes the latter path from `workflow_paths.router`, not a second literal path.
The gates that use `CI_SELF` therefore read the router's steps beside their callers' conditions, and the three image gates kept by hand name both files too.

A change to `ci-job-ci-filters.yaml` matches every filter that a change to `ci.yaml` alone matches.
That is not every filter: `dispatch_references`, kept by hand in `.github/ci-gates/dispatch-references.py`, names neither file.
Path filters cannot distinguish the two jobs' lines, so an edit of only the `ci-filters` job also matches those filters.
The outputs' slow-suite holds and the callers' event conditions still apply; matching the same filters does not make every job run on every event.

The push paths in `.github/workflows/docs-pages.yaml#paths` name the host file beside `ci.yaml`, so a push to `main` that changes either selects the docs publish.
`.github/scripts/ci_filter_coverage.py#check_push_workflows` holds those paths equal to the generated docs filter.

## Where changes differs from the other jobs of a shared file

The shape in [Two jobs that call one file](ci.md#two-jobs-that-call-one-file) describes jobs that each end with ci-ok-report and each have a filter of their own.
`changes` does neither.
It computes the outputs other jobs' conditions read; its caller is selected by the event and draft conditions in `ci.yaml`, not an output of its own.
It has no filter of its own.

It also has no ci-ok-report step.
`.github/scripts/ci_filter_coverage.py#check_ci_ok` passes over `changes` by job id before checking for a report step or a `ci-ok-changes` input.
That is separate from its earlier checks of the router's `ref_is_main` output and `ref` step, which still read the called job.
The `ci-filters` half still reports under its own id and gets `toJSON(needs.changes)` from its caller.

## The two entries the changes job restores

.github/workflows/ci-caches-changes.yaml fills, on every push to main and on ubuntu-24.04-arm, the
runner of ci.yaml's changes job, the two entries that job restores. Rule 11 of check-ci-filters.sh
reads its saves as it reads ci-caches.yaml's (CACHE_WORKFLOWS in ci_filter_coverage.py), and holds
each save's key and path to ci.yaml's restore.

It is a workflow of its own, one run per commit in a concurrency group of its own, because
ci-caches.yaml runs one at a time and a newer push replaces its waiting run. There an entry keyed
on one commit would land only after the whole run of the push before it, a median of 7.4 min (p90
13.9) over main's 100 runs from 2026-11-25 12:00 UTC, and never for a replaced run, 12 of the 71
push runs of that window. Replayed over the 147 pull-request changes jobs of 2026-11-26 03:31-05:30
UTC, with an entry landing a fixed time after its commit's push, the job's base commit had its
entry when the job started in 135 of 147 runs, and in 79 of the 85 that generate a base tree, at 43
s, and in 133 and 78 at 97 s. Those are the two fills of demo run 45781883565: attempt 1 (job
139779073246) saved the entry 42.6 s after its run was created, its runner picked up in 4 s; attempt
2 (job 139786420141) saved it 39 s after its runner started, which it waited 58 s for. The replay
takes the delay from the push as a whole and models no pickup apart from it. 12 of the misses are
bases no push to main made, such as a stacked branch's. With the fill queued behind
ci-caches.yaml's runs instead, the same replay gives 131 and 78 at 43 s, and 130 and 77 at 97 s.

changes-git-<os>-<arch>-<commit> is the `.git` of a one-commit checkout of the pushed commit. The
changes job restores it before its checkout, by the key without the commit, which GitHub matches
as a prefix and answers with the newest entry; actions/checkout finds a repository of the same URL
there and fetches only what the run's commit adds to main's objects. The checkout's fetch was 13.0
s for 91 MB (18,368 objects at 15.45 MiB/s, run 45766372051, job fetch), most of the job's 15 s
checkout, and the restore of the 96 MB entry took 0.8 s, the fetch after it 1.0 s and the checkout
1.3 s (the same run, job restore). The fill keeps the commit under refs/ci-cache/main as well:
the fetch offers the server the refs it holds as the commits it has, never a detached HEAD, and
actions/checkout removes a remote branch that conflicts with the ref it checks out, so an entry
saved from a detached checkout was fetched whole again (13 s in demo run 45781883565's first
attempt), and one with a ref of that name in 0.3 s (its second attempt, job 139787204657).
changes-git is saved under the key form of the refilled families, the readers' key and the commit,
though its fill restores nothing to build on. A restore that misses, or an entry the checkout
cannot use, leaves the checkout to fetch everything, as it did before.

ci-filters-<os>-<arch>-<commit> is the filters the pushed commit's own `check-ci-filters.sh
generate` writes, with a file naming the commit. When a change touches a file the filters are
computed with, .github/scripts/ci-filters-generate.sh generates the base tree's filters with the
base tree's own engine, about 18 s on the runner, and a pull request measured against main runs
that in more than half of its runs (85 of 149 between 03:31 and 05:30 UTC on 2026-11-26). The
changes job restores the entry of its base commit, and the generation reads it in place of
generating the base tree, but only when its commit file names that base: the same command over
the same tree on the same runner, run with the base's own Go and Bun, so the file is the one the
generation would write. A merge group's base is main's commit under the group, which a push to
main left (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against), so its entry is there
once that push's fill has saved it; for a base whose entry no fill has saved, or GitHub has
dropped, the generation generates the base tree itself. The fill looks the exact key up first and
computes nothing when the entry is there, as the lookups of ci-caches.yaml do. The lookup's key is
the changes job's restore key word for word, its `steps.base.outputs.sha` this commit, which the
fill's step of that id names, so rule 11 holds the two to one text. An entry is about 20 KB, and
GitHub drops each after seven days unread, so they are not deleted.

## Which changes-git entry stays

ci-caches-changes.yaml's superseded job runs cache-superseded.sh's commit mode, as
refill-superseded does: it deletes this ref's changes-git entries created before the one its fill
saved, and none created after it. That workflow's runs of two commits can overlap, and a later
commit's fill can save first; then the earlier commit's job, which saved last, deletes the later
commit's entry. So the entry that stays is the one saved last, whichever commit it is. That is the
one the changes job's restore picks, as it takes the newest entry by prefix, and the checkout fetches
what that entry lacks, so a run that stays on an earlier commit's objects costs it only a larger
fetch. ci-caches.yaml's fills run one at a time, so there no entry is newer than the kept one and
the same mode deletes every other.

## Why changes and ci-filters share one file
The `changes` job passes each of its outputs through `on.workflow_call.outputs` under the same name, so `ci.yaml` still reads `needs.changes.outputs`.
[The router's output note](ci-job-changes.md#the-outputs-that-ciyaml-reads) describes that mapping and the reader that checks it.

## The changes job computes its filters when it runs

No file of the repository holds a filter. The changes job checks out the tree the run tests (a
pull request's merge with its base, a merge group's head), installs Go and the Bun workspace, and
runs `.github/scripts/ci-filters-generate.sh`, which runs `.github/scripts/check-ci-filters.sh
generate` and writes every filter into the runner's temporary directory; its one
dorny/paths-filter step reads that path (an expression with no colon, which the action reads as
the path of a file, `isPathInput` in its src/main.ts, and opens with `fs.readFileSync` from the
workspace). The job uploads the filters as computed (`ci-filters.computed.yaml`) as the run's
`ci-filters` artifact: the lint job holds them to the tsc programs and the image builds
(check-ts-filters.sh, check-image-trigger-paths.sh), and the test job's filter-check and
router-outputs harnesses read them. A script run by hand computes them with
`.github/scripts/check-ci-filters.sh generate <file>`. Each output of the job but ref_is_main
reads its one paths-filter step, and rule 19 of .github/scripts/check-ci-filters.sh refuses an
output naming a filter no gate declares. On pull_request
dorny/paths-filter reads the file list from the API, a rename read as the delete of the old name
and the add of the new one; on a merge group it diffs, with git, main's commit under the group to
the group's head_sha (ci.md#the-commit-a-change-is-measured-against). A dispatched run
computes the file too: a dispatch of a branch diffs its commit with its merge base with main
(.github/ci-notes/ci-job-changes.md#what-the-filter-step-diffs-on-a-dispatched-run), and a run that selects
every job filters nothing.

A change to the computation itself - the engine or the shared read table under .github/scripts,
the two scripts that run them, or a file they read such as package.json (the generate mode lists
them) - can make many filters select less while no filter selects the change: a read dropped from
a helper every Bun gate shares narrows two dozen filters, and the committed file used to show that
drop because every filter named the file. So when the run's base commit is known (the commit the
change lands onto: a merge group's merge base with main, the first parent of a pull request's merge commit, a
dispatched branch's merge base with main, ci.md#the-commit-a-change-is-measured-against, which the
generation step hands the script as `CI_FILTERS_BASE`) and the change touches one of those files,
the script computes the base tree's filters too, with the base tree's own engine, and each filter whose
patterns differ is `'**'` in what the paths-filter step reads: every job whose selection the change
could have moved runs. Each such filter is printed in the step's log and summary with the patterns
only one side has. A base tree whose filters cannot be computed makes every filter `'**'`, as a
failed computation does (below). A
change that touches none of those files is not compared, and costs no second computation. When
the base is a commit a push to main left, the job restores the filters that push's own generation
computed (`CI_FILTERS_BASE_COMPUTED`), and the script reads them in place of generating the base
tree again (.github/ci-notes/ci-job-changes.md#the-two-entries-the-changes-job-restores).

When the computation fails for any reason - a step before it that failed (the Go install, Bun's setup
and the install each run with `continue-on-error`), a go command that cannot run, a gate file or a `//ci:` line that cannot be
read, a run past five minutes - the script writes instead a file in which every filter the changes
job hands on is `'**'`, its first line `# FAIL-OPEN:` with the reason, and exits 0: every job
runs, as on a dispatch of main, and the paths filter's verdicts and the outputs stay one shape. The file's
names are the filters the changes job's outputs hand on, so it holds no filter a step reads out of
the list of matched filters (ci.md#one-list-for-the-test-jobs-step-gates); the script also writes
`every_filter=true` to its step's outputs, which makes that list `all`, so every such step runs
too. The run is
red all the same: the lint job's two readers of the filters refuse a fail-open file, whatever the
cause. The ci-filters job, which every filter then selects, fails as well when the cause is the
engine's own (a go command, a gate file, a `//ci:` line), but not when it is the Bun install or the
TypeScript listing, which only the changes job runs. The lane term still holds the slow
suites back on a pull request that carries no `lane:<output>` label, as it does when their
filters match; the merge group runs them.

The job keeps no Go cache: its key was exact, so each pull request's first run and every merge
group missed it, and each miss saved 895 MB. It installs Go from go.dev's archive with
.github/scripts/go-install-archive.sh rather than actions/setup-go, which spent 4.1 s of its 7 s
copying the unpacked toolchain into the runner's tool cache, which no later job on that runner
reads (the script's header). Its checkout starts from main's objects, which a push to main leaves
in the cache (.github/ci-notes/ci-job-changes.md#the-two-entries-the-changes-job-restores), and fetches
only what the run's commit adds to them. The generation starts its TypeScript listings
(`.github/scripts/ci_ts_listing.py#start`) before it loads the read table, and each run's
`go list -deps` as the table declares the run (`.github/scripts/ci_filter_coverage.py#start_early`),
both on threads at nice 10 (`.github/scripts/ci_filter_coverage.py#background_priority`), so they
run beside the load, which is one interpreter thread, rather than after it; the `go env GOROOT` of
`.github/scripts/ci_filter_coverage.py#toolchain`, once per module directory, runs on the table's
thread during the load, and the generation's other go commands run when the walk asks them. It
lists the programs with tsgo, TypeScript's native compiler, pinned in the root package.json
(`.github/scripts/ci_ts_listing.py#COMPILER`); the lint job's check-ts-filters.sh lists them again
with tsc, the typecheck's own compiler, and holds every listed block to what tsc lists, so a file
tsgo resolves differently fails that pull request's lint job by name. A bump of the pinned tsgo
that changes a listing fails the same way, on the pull request that bumps it. The listing runs
`bunx --no-install` (`.github/scripts/ci_ts_listing.py#BUNX`), so a checkout whose node_modules
lacks the pin lists with a tsgo on PATH where there is one, and otherwise fails the listing,
naming the cause; either way it fetches no package.

On a 4-processor runner the generation spends about 7 s in the table's thread, 14 s of
processor time in go list and, with tsc, 11 s listing the dashboard's and the proof editor's
programs. Each piece alone gained nothing (3 runs each, run 45885103288 and earlier, every
output the same): the go list commands begun during the load slowed the load from 4.3 to 7.3 s
until their threads were lowered to nice 10, which left the step at 13.8 s against 14.3 s; tsgo
without the early listings left it at 13.8 to 14.7 s, the listings then waiting for the load as
before. Together the listing's processor time falls from 11 s to under 4 s, and the go list
commands take what the load leaves. On main's a36aa52d, whose table loads in about 7.5 s, the
step took 17.5 to 18.0 s with tsc and no early listings, and 14.3 to 15.5 s with both, five runs
of each in one window, every output the same (run 46108073231).

Why computed. The filters were one file every job's filter was in, and every pull request that
added a read, a test file or a package a job compiles edited it, most of them at the same lines:
of 433 open pull requests counted when this changed, 215 edited that file or the read table, and
most forward merges of main into one conflicted. Yet the lists it held were the read sets this
repository's check already computed: rules 1, 9 and 17 of the check held the file equal to them.
The hand-kept facts the sets are computed from are each in a file of their owner now: one file of
`.github/ci-gates` per gate, and a `//ci:` line beside each read a test makes outside its
package (.github/scripts/ci_filter_sources.py). Two pull requests that each add a read of a
different test, or a gate of a different job, edit different files.

## Why the filters were one file, and the steps they stood in

History: what the filters file was before the changes job computed its filters. The path the
step hands the action is still a plain scalar for the reason below, and the environment-variable
cap it records is why no filter goes back into a workflow's own text.

Every path filter `.github/workflows/ci.yaml#changes` job selects jobs by, in one file.

That job's one dorny/paths-filter step hands .github/ci-filters.yaml's path over as its `filters` input, and
the action reads the file off the disk against GITHUB_WORKSPACE. It takes the input as a path
only when the text holds no newline and no colon (the action's `isPathInput`), so the value
there stays a plain scalar: a block scalar or a quoted path with a colon in it would be read as
inline YAML and the step would fail. On a pull request that job checks out .github/ci-filters.yaml and no
other, paths-filter reading the changed-file list from the API and the filters from the
tree; on a merge group it has the whole clone, which the git diff of base_sha..head_sha needs.

Why the data is a file and not the workflow's own text. Actions hands a step's input to the
action as one environment variable, INPUT_FILTERS, and Linux caps one such string at 131,072
bytes (MAX_ARG_STRLEN). The whole block in one step came to 137,498 bytes once rule 17's
generated `!` patterns were written into it, and the job then failed to start at all ("An
error occurred trying to start process ... Argument list too long", dispatch://INFRA-1413).
The filters were declared in three steps for that, each string its own YAML document, and a
rule of .github/scripts/check-ci-filters.sh refused a string that came near the cap again.
That rule is retired now that the steps are one: the path handed over is about thirty bytes,
and no such cap reaches a path. One document also means one set of anchors, so a group the steps' filters
shared is written once here, where each was written out again in every step that named it - a
YAML anchor reaches no further than the string it is in.

The text below is what the changes job's steps carried until the filters became one file, kept
as it stood, so its present tense describes that layout. The exceptions are the lines that
pointed at a comment this change removed, or at a line number that moved, which now name what
they meant. A line that names the second or the third step's comment keeps its words: that
comment is the paragraph of this block that begins "The second of the three filter strings" or
"The third of the filter strings".

The second of the three filter strings. Actions hands a step's input to the action as one
environment variable, and Linux caps one of those at MAX_ARG_STRLEN, 131,072 bytes: the
whole block in one step came to 137,498 bytes once the generated `!` patterns were
written into it, and the job could not start at all ("An error occurred trying to start
process ... Argument list too long", dispatch://INFRA-1413). So the filters are declared
in more than one step, each string its own YAML document; the third step's comment says
why there are three. Which filter is in which step is
grouping, not meaning: the split keeps every filter that shares a group with another in
the step that holds the group, so only the seven cheapest groups are written twice, and
rule 18 of .github/scripts/check-ci-filters.sh refuses a string that comes near the cap
again. dispatch_browser and envoy_infra_go moved here from the first step when main's
own test files grew that string past the margin: they share the Dispatch server with
three filters that stayed, which is the seventh group, and the first step's remaining
filters are the ones whose generated blocks grow with every test file packages/daemon
gains. contracts went the other way in the same pass, to leave the two strings the same
distance from the margin: it carries no generated block, so the bytes it moves are bytes
that stay put. Each output above names the step its filter is in, which rule 19 of that
check holds it to.

The third of the filter strings, for the reason the second's comment gives: the second
came within rule 18's margin again once envoy_go_race carried a generated block of its
own, when search_text_test.go's read narrowed from packages/envoy/** to the Markdown it
opens, and the first had no room for a filter either (dispatch://INFRA-1413). The three
race lane filters are here, and so is envoy_client, which the first step had no room for
once main's new test files grew its generated blocks, and so is private_names_port, whose
generated block names every migration test of the daemon's store and grows with each one
main adds, and so are envoy_go and its fast half (envoy_go_checks then, envoy_go_build now), which the second step had
no room for once envoy_go's filter took the two contract paths the API's window tests read,
which its step runs plain, beside main's own growth of that string. They share no group with
a filter of the other steps but ci_router, go_workspace, bun_install and legion_command,
which this string writes again. Seven more filters moved here when main's growth and the
spec-check filters took the second string to 98,525 bytes, past the margin:
broker_multiprocess, airlock_lean, envoy_smoke, worker_image, ci_filters, tool_fallback and
ci_images, which need no group but ci_router and go_workspace. With them and envoy_go's two
filters here, each of the three strings has 25,000 bytes or more of room to rule 18's margin
again.

filter_verdicts above is one object over the three steps, the shape .github/scripts/ci-ok.jq
reads. A GitHub expression can build no object from three, so jq merges them here. A
name more than one step holds is a group written out again, which
.github/scripts/check-ci-filters.sh holds to the same patterns in each, so its verdict
is the same in each; rule 19 of that check refuses a filter an output of this job names
in two steps.

Each output names the step its filter is declared in. There are three of them because
Actions hands a step's input to the action as one environment variable and Linux caps
one of those at 131,072 bytes (the comments above the second and third steps say what
that cost here); rule 19 of .github/scripts/check-ci-filters.sh refuses an output naming
a step that does not declare its filter, so an output and its step cannot drift.

The groups the filters below share. Each is the first step's list pattern for
pattern, written again because a YAML anchor reaches no further than the string it
is in and each step's is a string of its own; each one's own list in .github/ci-filters.yaml says
what the group is. Rule 18 of .github/scripts/check-ci-filters.sh refuses a pair
that drifts apart. The group dispatch-memory, dispatch-multiprocess and
dispatch-two-builds share moved here whole instead, since no filter of the first
step names it.

The Dispatch server, this step's copy of the first step's group: dispatch_browser
builds it for the browser suite and envoy_infra_go for the permissions live test,
and both filters are in this step, while daemon_go_tests, plugin_pack and docs name
the group in the first one.

The groups the filters below share: the first step's list pattern for pattern,
written again because a YAML anchor reaches no further than the string it is in.

## The router: every check a pull request or the merge queue runs
The first job, `changes`, reads the changed paths and uses one dorny/paths-filter filter per job to select the jobs that read them.

## What a dispatched run of a branch selects, and when to ask for every job
The changes job's step "Read whether this run selects every job" decides it, and writes
every_job=true on a workflow_dispatch run whose ref step read exactly refs/heads/main, whose
`every-job` input is true, or whose ref is no branch: a tag's checkout can hold a tag named main,
which paths-filter would read as its base and diff the commit with itself, so a tag dispatch
keeps every job as before. It never does so on a dispatch that names `two-builds-previous`, which
selects the two-build job alone (ci-job-dispatch-two-builds.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone).
It writes every_job=true on every scheduled run too, by an arm of its own
(ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip), and on no other event.
On every other run it writes every_job empty, which an expression
reads as false; it never writes `false`, a non-empty string an expression reads as true. Every
output opens with `steps.scope.outputs.every_job && 'true' ||`, and the filter step runs on `${{
!steps.scope.outputs.every_job && !steps.scope.outputs.two_builds_alone }}`. Rule 19 of .github/scripts/check-ci-filters.sh refuses a
changes job without the step and an output that does not open with that term, so main's older
`github.event_name == 'workflow_dispatch' && 'true' ||` term, which a merge can carry back, fails
the check rather than selecting every job on every dispatch of a branch.
.github/scripts/ci-router-outputs.test.sh evaluates ci.yaml's own steps and outputs
(.github/scripts/ci_router_outputs.py) and holds them to this: a dispatch of main, with every
filter saying no, selects every job; a dispatch of a branch selects for each filter exactly what
a merge group with the same verdict selects, and every job when every filter says yes; a tag
dispatch, `every-job` and a scheduled run select every job.

The changes job's step "Find the commit this run's change is measured against"
runs on such a dispatch, on a pull request and on a merge group
(ci.md#the-commit-a-change-is-measured-against), and on no run that selects every job. It runs
.github/scripts/edited-migrations-base.sh, which finds the same commit for envoy-go-build's
migration check: it fetches main into refs/remotes/origin/main and both histories deep enough that
no newer common commit hides past the fetch, and prints the merge base, or fails the step when
the two histories share none. The filter generation is handed that commit as `CI_FILTERS_BASE`, as
a pull request's and a merge group's base are, so a branch whose diff changes how the filters are
computed is held against the merge base's own filters, and each filter it moves selects every path
(.github/ci-notes/ci-job-changes.md#the-changes-job-computes-its-filters-when-it-runs). Handed none, a dispatch
of a branch would be the one run selected by the branch's own engine alone: a read dropped from a
helper every Bun gate shares would skip those jobs in the very dispatch meant to test the drop.
The step stays off a dispatch of main, where the script exits 2 for want of a migration-base.
The step must come before the generation step: the runner evaluates a step's `env:` when that
step starts, so a generation step that ran first would read `steps.base.outputs.sha` unwritten and
be handed no base. ci-router-outputs.test.sh holds the base the generation is handed on each
event, reading the generation's `env:` where the step starts (.github/scripts/ci_router_outputs.py
evaluates each step there; its `--group-base` is a merge group event's own base_sha, apart from
the base step's commit), and these copies of ci.yaml fail it: one whose generation step reads
no `steps.base.outputs.sha`, one whose generation step reads the merge group event's own
`base_sha` first, one whose generation step reads the pull request event's own `base.sha` first,
one whose filter step takes no base on a merge group, one whose base step runs on no pull
request, on no approval's run or on no merge group, one whose base step runs on a dispatch of
main, and one whose base step comes after the generation step.

## The changes job says what decided each slow suite

dorny/paths-filter's own log prints `Filter <name> = true` for each filter whose paths matched,
and for a slow suite on a pull request without its label that line says the opposite of what the
run does: the suite's output is false and the suite does not run on this head. The step "Say what
decided each slow suite on this run" (`.github/scripts/lane-verdicts.py`) prints, for each output
`.github/scripts/ci_router_outputs.py#held_back` lists, what decided it: whether its paths matched, the label the
pull request carries, whether the suite runs on this run, and, for one held back, that the merge
queue runs the suites its own generator selects against its own base, which may be fewer than
this head's selection. Whether a line says its suite runs is the output's own expression,
evaluated by ci_router_outputs.py's evaluator over what the step is handed, and the reason beside
it is a fact the step is handed too: that the run selects every job, that the filters file dorny
read was widened to every path, that the paths matched, or the label carried. Whether a filter was
widened is read from that file's first line, which must be, as a whole line, one of the four
ci-filters-generate.sh writes: the fail-open line, the every-filter FORCED line, the FORCED line
naming the filters that differ from the base tree's, or the computed filters' own header (the
first line of ci_filter_coverage's GENERATED_HEAD, nothing widened). The script imports that
header only when the first line is none of the other three, since the fail-open file is what the
generator writes when the engine fails, and on that run the engine may not import. A file that
cannot be read, a first line in no such form, or a computed header that cannot be checked
because ci_filter_coverage does not import, is an `::error::`, and each line that would say its
paths matched says instead that whether its filter was widened is UNKNOWN.
ci-router-outputs.test.sh hands the script the env ci.yaml's step evaluates to on pull requests
with and without a label, a merge group, and dispatches of main and of a branch. It checks that
the step's FILTERS_FILE is the file the paths-filter step reads, feeds the script files the real
ci-filters-generate.sh wrote (this run's computed filters, its fail-open file, and what it writes
for a base it cannot read and for a base whose filters differ), and holds each suite's line to
its output. The step writes no notice, since ci-ok's notice names the suites a run held back; it
writes one `::error::` for an output it cannot evaluate, for a line that would contradict the
output, and for a filters file whose widening it cannot read. A failure of the step is its own red
mark and fails no job (`continue-on-error`): it only reads.

## What the filter step diffs on a dispatched run

On a dispatched run of a branch the step gets `base: main` and `ref: <the run's commit>`, and
paths-filter diffs `main...<commit>`: it reads main as refs/remotes/origin/main, which the merge
base step fetched with enough of both histories for git to find their merge base, so it fetches
nothing more (with no merge base in reach it fetches main and the commit 100 commits deep and
deepens both until git finds one), and lists what the commit changed since it
(dorny/paths-filter v4.0.3, src/git.ts getLocalRef and getChangesSinceMergeBase). The filter step
and the filter generation thus measure the branch from one commit
(.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job).
The commit, not the branch name, so a push to the branch after the dispatch does not change what
this run selects. On a pull request both inputs are empty, which paths-filter reads as unset: a
pull request's files come from the API. On a merge group `base` is the base step's commit, main's
commit under the group, and `ref` is empty, which paths-filter reads as the event's head_sha, so it
diffs the two with git (src/main.ts getChangedFiles and getChangedFilesFromGit); an empty `base`
would read the event's base_sha, the head of the group ahead
(ci.md#the-commit-a-change-is-measured-against). On a run that selects every job the step is
skipped, since the outputs take 'true' without it, and a run of main has no merge base to diff
with but its own tip.

