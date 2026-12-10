# Notes for the CI reading's workflow

The derivations of `.github/workflows/ci-reading.yaml`, which points into this file.
Each `# why:` line of that workflow names the section below that holds what its trigger, its concurrency, its job or its step rests on.
The workflow runs the CI reading, `tools/ci-reading/ci-reading.py`, inside GitHub Actions under each job's own `GITHUB_TOKEN`.
The last three sections are the rules the reading's own report cites.

## When it runs

A `workflow_dispatch` carries one reading that a person or a program submits.
The `schedule`, at minute 17 of every sixth hour UTC, runs the default branch's copy of this workflow; it continues the oldest unfinished window that an earlier run registered, and registers no new window.
A push starts a reading only on the proof branch, as [the proof request](#the-proof-request) says.

## One reading at a time

Every run of the workflow is in the one concurrency group `ci-reading-${{ github.repository_id }}`, with `cancel-in-progress: false`, so a later run never cancels a reading that runs.
The group names the repository by its id, the identity whose Actions budget the reading's admission counts against.
GitHub keeps at most one run of a group pending beside the one that runs, and a later run cancels the pending one before any of its code runs.
Such a cancelled run reads nothing and writes no state, so its part stays unread until it is submitted again.
The group orders readings; it is not the rolling-hour limit, which the reader's own admission keeps across slices, windows and runs.

## The token and its scopes

The workflow grants nothing at its top level (`permissions: {}`), and each job grants its own token what its reads need, all of it read and none of it write.
Each slice grants `actions: read` for runs, jobs, logs, artifacts and the recovery of earlier runs; `pull-requests: read` for pull requests, reviews, timelines and searches; `checks: read` for check suites and check runs; and `contents: read` for the checkout.
The read job grants `contents: read` alone, for its checkout and exact-id Git fetches: it makes no API request, and the artifact actions reach this run's artifacts through the Actions runtime service, not through the token.
The prepare and slice steps get the job's `github.token` as `GH_TOKEN`, and the reader sends each GitHub request through the gh at `$RUNNER_TEMP/api-record/bin/gh`, which its `--gh` flag names.
That gh is the recorder's: `./.github/actions/api-record`, which each job starts right after its checkout, records each request in the job's own log.
Before any request, the prepare and slice steps refuse a `--gh` that is not that gh or not executable, a recorder that is not ready, and a step with no `GH_TOKEN`; the reader never reads the token itself, gh does.
The reader also writes its own requests into the report, as `own-requests.jsonl`.
A reading outside Actions, under another identity, is a diagnostic that names that identity, and passes no check.
No step receives a repository or organization secret.
The checks before upload, the recorder action's check-upload mode, hand the reader the same job token as `GH_TOKEN`; they make no request.

The reader admits each request before it sends it, across slices, windows and runs: at most 1,000 core requests and 1,000 GraphQL points in every rolling 3,600 seconds, a GraphQL query reserving its point bound before the send.
Each resource also pauses at 80% of the limit its newest current-window rate headers show, and is probed when those headers are missing or stale; each probe is one request of its own that spends no primary unit.
A query whose cost passes its bound, and a refusal of the recorder, end the slice.

## Inputs and the run report

A dispatch carries a part of the execution file (`execution`, with its `part_digest`), the inputs of a reading with no part (`start` with `merges` or `end`, `logs` and `extra_pr`), or both.
Each input reaches the reader as its flag only when it is not empty, so a schedule passes none and a push passes the proof request alone.
The reader refuses, before any API request, an input that is not well formed and a part whose `part_digest` is not its digest, and exits 2.
The run name holds the `part_digest` input and the item IDs of `execution`, as the dispatch gave them.
A scheduled or pushed run is named by its event, `ci-reading schedule` or `ci-reading push`, since its part is known only once the reader has read it.
A run that received a part writes `reading-run-report.json`, its record of each item it read; a run with no part writes none.
Parts and run reports have exact member sets and closed field grammars: digests, opaque item and class IDs, numeric run IDs and attempts, UTC timestamps, integer counts, selectors and enums.
Extra members and out-of-grammar values are refused, rather than scanning these documents for issue-key shapes.
GitHub-origin values in retained answers, report parts and exports are not rewritten: job names, branches and commit messages remain the public source's bytes, with their own digests.
The selector class ID is an opaque lower-case name, `[a-z][a-z0-9-]{0,31}`.
Its `events` are each a section of [GitHub's "Events that trigger workflows"](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows), as the reader's `WORKFLOW_EVENTS` lists them with the date it was read, not arbitrary text; the page's `pull_request_comment` section points to `issue_comment` and names no event of its own.
Its `workflow_paths` is null for all workflows, or an array of paths under `.github/workflows/`, each a single filename of letters, digits, dots, underscores and hyphens ending in `.yml` or `.yaml`.

## The proof request

A push to the branch `legion/ci-reading-proof` that changes `.github/ci-reading-proof-request.json` starts a reading of that file, and a push that leaves it alone starts none, so the pushes of the other proofs to that branch start no reading.
The file is on that branch only.
Its keys are a dispatch's, `execution`, `part_digest`, `start`, `merges`, `end`, `logs` and `extra_pr`, each optional, and `slice_seconds`, a whole number from 1 to 19,800 that ends each slice's API work sooner than its call deadline.
The reader refuses any other key.
The prepare and read steps pass the file as `--proof-request`, which the reader takes only on a push and never beside a dispatch input.

## The eight slices

`slice-1` to `slice-8` run one after another: each needs the one before, and runs only while that one's `more` output is `true`, which the reader writes only where work is pending, no slice failed, and the slice is not the eighth.
Each has `timeout-minutes: 350`, within the six hours GitHub gives a job on its hosted runners.
Its first step names a call deadline 330 minutes after the job's start, which the prepare and slice steps pass as `--call-deadline`, and the 20 minutes left close the state and upload it.
Each slice checks out the whole history (`fetch-depth: 0`): the reader reads commits, comparisons, changed files and workflow files from the checkout (`--repo-dir`), and sends no API request for them.
The prepare step exits 2 for an input it refuses and 7 for a handoff it cannot read.
The slice step exits 0 when it ends its work or pauses it at its deadline or a budget, 6 for a refusal of the recorder or a GraphQL cost above its bound, 7 for a lease or state it cannot read, and 1 for any other failure.
Work a slice leaves is pending in its state, never read as done, and a listing it could not close with positive evidence stays UNKNOWN by name for a later slice, never a shorter list.

## The lease and the closed state

Before a slice reads any archive, its prepare step writes its lease, and the job uploads it as `ci-reading-lease-a<attempt>-s<slice>`: the attempts the slice may read.
When the slice step ends, whatever its outcome, the job uploads the closed state it wrote, `ci-reading-state-a<attempt>-s<slice>`: the state, each part read so far and a manifest that names each by its SHA-256.
The next slice downloads the preceding slice's state with `actions/download-artifact`, which reads this run's artifacts with no `github-token`, and the reader checks every digest before any API request.
A lease's attempts that no closed state acknowledges stay unread and UNKNOWN in the report, and a later run reads them again in place of an earlier copy, never beside it.
Both artifacts are kept 30 days, which is how long a later run can recover them.

## The read job and its artifacts

`read` needs all eight slices and runs whatever they did (`if: always()`), within `timeout-minutes: 60`.
It downloads each closed state and each lease of this attempt by its exact name, one step for each, into a fixed directory named for that artifact: `states/ci-reading-state-a<attempt>-s<k>` and `leases/ci-reading-lease-a<attempt>-s<k>` under `$RUNNER_TEMP/ci-reading`.
No step downloads by a pattern, so the number of matches never changes the layout the reader reads, and no step takes a `github-token`.
A state is downloaded only for a slice whose result is `success` or `failure`, the slices whose closed state the reading expects; a cancelled or skipped slice's state is never downloaded, so nothing in the report comes from it.
A lease is downloaded for a slice whose result is `success`, `failure` or `cancelled`, never `skipped`: a cancelled slice's lease names the attempts it may have left unread, which the report keeps UNKNOWN, and it is evidence of that uncertainty, not a source of the report's GitHub text.
Each condition holds `!cancelled()`, so a download runs after an earlier step failed too, and each step continues on error, so a missing expected state reaches the reader's own check instead of ending the job before the reader accounts for every slice.
Its checkout has the whole history (`fetch-depth: 0`) and retains no checkout credential; changed-file verification can acquire only the fixed commit ids described below, over Git from this public repository.
It makes no API request, and its recorder's close shows none.
Its step `reader` takes every slice's result (`toJSON(needs)`), checks the closed states and the leases, and writes the `ci-reading-report` tree: `index.json`, and for each window `reading.md`, `detail.json`, `execution-part.json`, `own-requests.jsonl` and `coverage.json`.
For a run that read job logs it writes the three replay exports, `api-replay/traces.json`, `api-replay/bindings.json` and `api-replay/reference.jsonl`, under `reading-run-report/`, and for a run with a part it writes `reading-run-report.json` beside them, last.
The step first sets its output `wrote` to `false`, and sets it to `true` only once each export it declared and the run report exist; a renderer that fails leaves it `false`.
It exits 7 when a closed state or a declared export is missing or cannot be read, and the job fails with it.
The upload of `reading-run-report` runs only after a `reader` that succeeded and wrote, so a bundle from a failed or partial step is never accepted; the upload of `ci-reading-report` runs after a `reader` that succeeded.
A run with no part that read no logs has no `reading-run-report`.
Both artifacts are kept 30 days.

## Held credentials stay out of artifacts

The step right before each lease, closed-state, run-report or report upload is the recorder action, `./.github/actions/api-record`, with `mode: check-upload`.
Its `upload-path` and `artifact-name` are the upload's own `path` and `name`, written the same way, trailing `/` included.
That step opens no recorder: it runs the reader's `--check-upload PATH --artifact-name NAME` once, as [the recorder's notes](api-record.md#the-check-before-an-upload) describe, and fails when the reader refuses.
An empty path or name, or an upload directory that does not exist, fails the step before the reader starts.
The reader checks that the artifact name and every non-hidden member path match the delivered templates in `tools/ci-reading/diagnostic-templates.json`, then compares the packed bytes and every uncompressed gzip or ZIP member against the exact values of `GH_TOKEN`, `GITHUB_TOKEN`, `ACTIONS_RUNTIME_TOKEN` and `ACTIONS_ID_TOKEN_REQUEST_TOKEN` where present.
It also compares `base64("x-access-token:" + value)` for each non-empty `GH_TOKEN` and `GITHUB_TOKEN`, the form `actions/checkout` derives from the job token, and derives no form from the runtime or OIDC token.
`GH_TOKEN` is this job's `github.token`, the action's `github-token` input; the runtime token, and an OIDC request token where a job has one, come from the step's own environment.
The workflow gives these steps no other secret and grants no new permission.
A symbolic link is refused wherever it is: the upload directory itself, with or without its trailing `/`, before any member name is read, and any link below it.
An artifact with an unlisted name or containing a held value is refused without printing or retaining that value, and the step's log holds one fixed line.
Each upload's `if:` requires its check's `outcome` to be `success`, beside `always()` where the upload has it, so a failed, skipped or missing check publishes nothing.
The closed-state check runs even after a failed slice, but its upload cannot run after a failed check; a slice that wrote no state directory shows a failed check rather than an empty upload.
The byte scan crosses file-read boundaries, covers retained GitHub source members with no exemption, and never filters public GitHub text by a token shape, project name or issue-key pattern.
It scans the same directory as the upload, excluding hidden files and directories as the upload's default `include-hidden-files: false` does.
A future step that receives another credential needs an approved interface of its own before any upload, never an undeclared environment input.

## Rendered reports hold only writer lines

Each line of a window's `reading.md` and of a merge part's `markdown` must match exactly one line template of the functions that render it.
`tools/ci-reading/diagnostic_templates.py` reads those templates from the reader's source, each slot typed, and `tools/ci-reading/diagnostic-templates.json` delivers them as `line_templates` beside the field and member templates.
A line that matches no template fails, and so does a line that the templates of two different writer lines both match.
A slot that holds GitHub text must equal a value at the path its writer read it from: a merge part binds to its own closed state's `gh-cache/` answers and parts, and a `reading.md` binds to its own report members and to the GitHub-text fields of the closed-state parts of its own run attempt.
Five slots have rules of their own.
A slice job id is one of `slice-1` to `slice-8` or `read`, and equals the job of the identity of the state the report renders.
A removal reason is Python's `str.lower()` of a `reason` in a retained timeline answer of the same state.
A suite family is `name.split(" / ", 1)[0].strip()` of a retained job name.
A changed-file list binds to exactly one removal row of the same state, with the line's `#n` equal to that row's pull request.
The reader recomputes the writer's `h = head_at(hist, group.created)` and its target: the retained PR head when it merged before the window ended, otherwise `head_at(hist, end)`.
For a PR merged when read, the retained `mergedAt`, its `MergedEvent` merge commit and the retained head fix the range: the base is the merge commit's first parent, the head is the retained head, and `rev-list --reverse --topo-order --parents base..head` supplies the last 100 commits.
The PR's own files are the diff from `merge-base(base, head)` to head.
The reader uses the writer's `pushed_files`, `commit_files`, `test_touched` and rendering, including rename handling, unquoted NUL-delimited paths, pagination, caps, order and the sorted `touched[:3]` join.
A changed-then-reverted file remains in the per-commit list; endpoints outside the last 100 commits or out of order use the writer's three-dot fallback, its first 300 names and its own-file filter.
The complete rendered list must match byte for byte; a file's membership in a diff, an all-pairs union or a branch-pair set does not bind it.
An open PR has no retained resolved base and head under the current state shape, so its changed-file slot stays unbound and fails.
A missing retained deciding-job failure log also leaves the slot unbound; a log that only `ArchiveSource.lines` read in memory is not an additional source.
Only the check in `read`, `actions_prepare` while loading a previous slice, recovery of an earlier checkpoint and an independent validator in its own clone may acquire these objects.
They first check the run id, attempt, source revision, part digests and every part's field rules.
They accept only the derived 40-character lower-case hex commit ids, verify `origin` names `cybermonklabs/legion`, and run `git fetch --no-tags --quiet origin <id>` in the writer's isolated Git environment.
Each fetch logs its id and result as one plain line; an object still missing leaves the slot unbound and fails.
There is no ref, pull-ref or branch fallback, no REST or GraphQL charge for a Git fetch, and no Git fetch by the pod's day-file reading or by the slice's pre-close line check.
The shared validator accepts a caller-supplied `changed_files(state, merge_part, retained_answers, members, line)` computation after those checks; the reader supplies `changed_file_computation(repo_dir, fetch=False, log=say)`, and the independent oracle's own implementation remains outside this hook.
The merge block that a `reading.md` embeds must be byte for byte the `markdown` of the merge part its bound state names, once that part has passed its own field and line checks.
The slice step checks its merge part before the part enters the closed state, since that state uploads even when the slice fails; a refused part fails the slice and stays out of the state.
The reader checks a merge part's lines again wherever it reads a closed state, and the report step checks each `reading.md` before it writes it; a refusal fails the step, so the report does not upload.
The report step binds `reading.md` to the state of each slice whose job ended `success` or `failure`, as `toJSON(needs)` reports it, read only from that slice's fixed path `ci-reading-state-a<attempt>-s<slice>` under its states directory; a `cancelled` or `skipped` slice supplies no source, even when its state is on disk.
Each bound state must name this run, attempt and source revision, match every part digest it records, and pass every part's field rules.
An expected slice whose state is missing or does not verify fails the check, and the step's log names the artifact and path it read for each slice.
The binding and these checks are in `tools/ci-reading/diagnostic_templates.py`, so an independent validator runs the same code without the reader; it brings its own listing of the run's artifacts and the slice outcomes.
A slot that no source of its artifact can hold is listed in the table's `unbound_slots`, and every line that holds one fails; changed-file slots instead use the exact computation above and fail when it has no authorized source.
`--check-upload` takes only the path and the artifact name: it checks member names and held credential bytes, not rendering lines.
The check proves the format of each line, not that a rendering agrees with its data.
It reads the files on the runner before the upload step runs, and says nothing about the bytes the upload action streams.

## How CI tests the reader

The test job (`.github/workflows/ci-job-test.yaml`) runs the reader's own `--self-test` through the harness `tools/ci-reading/ci-reading.test.sh`, and its unittest module `test_reader_inventory` from `tools/ci-reading` with `python3 -m unittest`.
`tools/ci-reading/BUILD.bazel` holds the same two as Bazel targets, each with the files of that directory as its data.
The self-test needs git on the PATH for a repository it makes in a directory of its own; neither test reads GitHub, a network or a file outside `tools/ci-reading`.
No private baseline and no citation map is an input of either: a comparison of the reader with its earlier private outputs runs outside this repository.

## The same-records comparison

G26 has two cases over one fixed recorded GitHub world.
Case A gives the item the interval from merge M0 to the second merge after M0, and gives the check an effect time after M1 with `merges=2`, so the check ends one merge later.
Its union-only span is the prefix from M0 to that effect time.
Case B preserves the item window at 01:00–03:00 inside the check window at 00:00–03:30 and requires an empty union-only difference.
The union invocation receives the execution part; the window-only invocation does not.
Both invocations of each case read one predeclared cassette keyed by method, the full URL including its query, and the SHA-256 of the GraphQL body.
Occurrence `k` of an identity consumes recorded answer `k`, including its body and headers.
The fixture supplies the clock and the cache files' write and read times, without changing the production renderer or its counters for the fixture.
An absent occurrence, a reused answer, or an unused answer outside the independently derived union-only difference fails.
Common requests form an order-free multiset, and each run separately refuses duplicate attempt metadata, jobs pages, archives and logs unless a recorded answer requires the retry.
Only the portion of the item window outside the check window can justify union-only acquisitions, their required retries and their required rate probes.
The union lists the check with the same slices as the reference and lists only the outside part as item slices.
It applies the item's selector independently to those raw records and the overlap's records.
The merge reading consumes the prepared check listing rather than issuing another overlapping repository run listing.
An unclosed listing stays UNKNOWN and supplies no records.
The item's merge census reuses only a positively exhausted covering PR search with every returned PR's retained details, and queries only the outside portion when it can reuse the overlap.

Schema and table version 4 add per-slot comparison marks and list all six actual `ci-reading-report` member templates with their classes.
Literal bytes, unmarked slots, unlisted JSON paths and read times are record-derived.
An own-activity mark names the journal count it must equal; an own-rate-state mark names the answer-header field it must equal.
An identity mark requires recomputation from that run's inputs and bytes, and every byte covered by an identity digest is compared separately.
The comparison names every member and its rule, rejects an unlisted member and keeps a report-content member present on only one side as a failure.
It does not filter output, normalize a scalar or treat execution inputs and window bounds as identities.

Every actual member of both reports is retained.
The union's execution text, item, read mode, bounds, acquisition slices and index context must equal its own inputs and closed-state rendering exactly.
That check also covers the item's own analysis, which is not compared with a window-only reference.
The validator builds a check-window view from the union's own closed state, with no reference answer or byte as an input.
It removes the item context, keeps exactly the check's lists and attempts, recomputes the window and part identities, and renders the view through `render_window` and the same index writers as `actions_report`.
The view's five content members compare with the reference field by field or slot by slot under the marks.
`own-requests.jsonl` keeps every occurrence and compares common request records by complete identity, with exactly the independently derived union-only difference.
A field outside both the exact item-context check and the view comparison fails.
The fixture's cassette is not a production retained-answer replay.
The closed-state `gh-cache` retains successful bodies by internal SHA-1 keys, without complete request identities, response headers or occurrence histories.
`own-requests.jsonl` strips queries and retains no bodies or headers, and `actions_get` has no response cache.
Logs and `.err` files belong to closed-state artifacts, not `ci-reading-report`.
Those surfaces cannot supply every response occurrence and recorded cache time needed to replay the real union through the window-only reading and rendering path.
The production proof remains pending until an approved contract names a sufficient retained surface.
This work adds no public member, `api-replay/*` member, capture `raw/` member or state field.

## Replacement runs

A merge-queue job that a cancellation took out has a replacement only in a `workflow_dispatch` run of `ci.yaml` on the same `gh-readonly-queue/` branch at the same head, whose run name names `replaces-run` as the cancelled job's run and `job` as the job's `ci.yaml` id, its caller's id or `changes`.
The reading maps each replacement by those two names, and prints the time from the job's end to the replacement's creation.
No workflow of this repository names a run so today, so the reading counts each such cancellation as one with no replacement.

## Entry fault controls

A removal of a merge-queue entry is the entry's own fault in two cases.
In the first, a later push changes the failing test's own file or a file the failure names; a push into the test's package or spec directory alone does not count.
In the second, the test fails again at the head, and no other pull request fails with the same signature.
A failure at a head that merged as it was, or whose test passed later at that head, stays flaky.
The reading prints its controls, deciding jobs whose named failing test was right to fail on the entry's own change, and marks each that it does not read as the entry's own fault with `DOES NOT HOLD`.

## Controller page bounds

The reading's controller reads every page of each listing it counts: the runs at a head 100 a page, newest first; the jobs of a run 100 a page; and each required check by its name, 100 a page.
The bound counts a fixed number of pages for each listing of one head.
A listing longer than its bound is still read whole, and its excess is a finding, never a shorter count.
A run search that returns GitHub's limit of 1,000 adds slices by creation time, each a page or more, and their pages are counted above the bound.
