# Notes for the dispatch-references job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `dispatch-references` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## dispatch_references: The reference rows' preview (dispatch-references): the eleven spec files

The reference rows' preview (dispatch-references): the eleven spec files
the reference framework's Verification document names and the nine of the reading
list's walk, which the `references` lane of dispatch-browser.yaml runs on Chromium, and
what they test. Narrow on purpose: unlike every gate's filter, which the changes job computes
from its job's reads, it names less than its job reads (the Bun
install, the Dispatch server's whole closure, the rest of the dashboard, the e2e harness every
spec shares, ci.yaml). That job gates nothing, so a change this list misses loses
a preview and no check, and the full lane the merge queue runs through the
dispatch_browser filter, which holds every read, runs every
one of these rows. It names the reference framework, the shared field, and the one
file of each covered box of the writing list, whose change can take a box's picker
away, and no more: over the 200 newest pull-request runs of 2026-11-13, a list that
also named the six feature directories mounting the field and the shared harness
selected about half of them (about 300 runs and 6,000 runner-minutes a day), so the
lane's shard machines start for a pull request that changes the references or a box
that holds the picker, and not for every dashboard change.
For the same reason its file of .github/ci-gates, dispatch-references.py, declares it EXCLUDED
(`EXCLUDED = excluded(...)`, its patterns written by hand) rather than as a gate, so the changes
job computes neither `!` patterns nor a listed block for it, as it does for a gate's filter. It
names neither ci.yaml nor its own file either, which every gate's filter reads, for the same
reason.

## dispatch_references: The workflow that holds the lane's jobs, and the script that holds its spec files

The workflow that holds the lane's jobs, and the script that holds its spec files:
.github/scripts/dispatch-browser-shard-suite.sh, the shard job's browser step, whose
`references)` arm lists them, so a change to that arm changes what the lane runs. Beside them
are the two scripts the merge job hands its caller's id, dispatch-references for this lane:
.github/scripts/dispatch-browser-reading-rows.sh keeps the reading to that caller's jobs, and
.github/scripts/dispatch-browser-latest-blobs.sh reads that caller's uploads by its prefix, so a
change to either changes what the lane reports.

## dispatch_references: The eleven spec files, and the helpers only they share

The eleven spec files, and the helpers only they share: the reference surfaces'
own helpers, the search helpers and the writing list's walk. check-ci-filters.sh
(rule 24) fails on a spec file the `lane_files` of the `references)` arm of
.github/scripts/dispatch-browser-shard-suite.sh runs that this list misses.

## dispatch_references: The server side of references

The server side of references: the text and reference resolution, the document
model, and the API files that answer search, references, comments, replies and
which sessions Dispatch holds a record of.

## dispatch_references: No browser row compiles a Go test file

No browser row compiles a Go test file, so a change to one of the packages above
that touches only its tests starts no preview. The changes job's some-with-excludes
quantifier reads a `!` pattern per changed file.

The sections from here on are `.github/workflows/ci.yaml`'s own, the router's, in the order
their comment blocks stood in it.

## The jobs outside ci-ok's accounting
`dispatch-references` runs a slice of the browser suite on
a pull request for feedback alone: the merge queue's full lane gates every row of it already,
and a required check is the repository owner's to change, so it carries no report step and
the verdict waits for nothing of it
(.github/ci-notes/ci-job-dispatch-references.md#the-reference-rows-preview-job
says the rest).

## The reference rows' preview job

What it runs, and why it gates nothing.

The reference rows' preview: every Chromium row of the eleven spec files
the reference framework's Verification document names and the nine of the reading list's
walk, through the `references` lane of dispatch-browser.yaml - its binaries job, its dashboard
job, its shard legs and its merge job, and none of its
alone, two-process, embedder or visual jobs. The pull-request lane, the dispatch-browser-pr job,
runs only the few of those rows that carry `@pr`, so without this job a change to the
reference framework got the rest from a run by hand.

Outside ci-ok on purpose: its job key carries `# ci-ok: outside its accounting`, ci-ok does not need it, and it passes no
`ci-ok-changes`, so its merge job posts no ci-ok report. What a required check runs is the
repository owner's decision, and the `@pr` budget the pull-request lane is held to
(packages/dispatch/e2e/__tests__/pull-request-lane.test.ts) stays as it is, so this job adds
rows to no check that gates. A red here does not block a merge: it is a reading for the
author and the reviewer of the pull request. What gates these rows is the merge queue: every
merge group runs the dispatch-browser job on the full lane, which holds every one of
them, and ci-ok needs that job.

So it joins the router in fewer places than the eight
.github/ci-notes/ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs names for a
new job: an EXCLUDED file in .github/ci-gates, dispatch-references.py, where a gate would be,
which holds its filter's patterns by hand, its `needs: changes` and an `if:` holding that filter's guarded scope/filter selection with the re-run term and the full-lane term below, and `# ci-ok: outside its accounting` on its job key. It has
no class of ci-ok's, no report step and no place in the ci-ok job's `needs:`,
each of which check-ci-filters.sh refuses for a job carrying the exemption marker. Its steps are
dispatch-browser.yaml's, as the dispatch-browser and dispatch-browser-pr jobs' are, rather than
a ci-job-dispatch-references.yaml of its own: they are the jobs of the one suite under another
lane, and a second copy of them would drift from the first. It passes its own id as that file's
`job`, as they do, so its checks read `dispatch-references / shard (1)` and the like, every
artifact it uploads starts with `dispatch-references-`, and its merge job reads only its own
legs when dispatch-browser-pr shares its run
(.github/ci-notes/ci.md#the-browser-suite-jobs-their-lanes-their-inputs-and-why-the-matrix-is-in-the-called-file).

Pull requests alone: the merge queue's full lane already runs these rows, so a merge group
would pay for them twice. The merge-group attempt term is the one every job of ci.yaml but
ci-ok and pr-title carries; with the pull_request term it holds nothing back, and it is there
because check-ci-filters.sh's rule 12 holds every job to it. Its dispatch_references caller selection carries no hold term either: the job is no slow suite held
back on a pull request, and the merge queue's full lane runs the same rows.
The `dispatch_references` filter selects it;
.github/ci-notes/ci-job-dispatch-references.md#dispatch_references-the-reference-rows-preview-dispatch-references-the-eleven-spec-files
says why that filter is narrower than what the job reads.

Not beside the full lane: the `if:` also holds `fromJSON(needs.changes.outputs.scope || '{}').dispatch_browser != 'true'`,
so the preview runs only on a pull request whose own run does not run the dispatch-browser job.
When pull requests could select the full lane via a label (no label turns it on now), the full
lane's `chromium` project already held every row of the `references` lane, and `ci-ok` needed it, so
the preview ran each of its rows a second time in the same run and reported the full lane's own
failures again under a check that gates nothing. Measured over every pull-request run of
ci.yaml created on 2026-11-26: the preview ran in 495 attempts for 7,213 runner-minutes, 346 of
those attempts (5,170 runner-minutes) beside the full lane. It failed 275 jobs that day, 179
shard legs and 96 merge jobs, and 267 of them were in such attempts; in each of the eleven
attempts read row by row, one per pull request, every row the preview failed also failed on the
full lane's `chromium` project. The other 8 were the only browser reading of those rows, on
#3513 and #5677, and neither was a flake: each failed on every attempt at its head. The term
reads the scope flag rather than the labels,
so the preview still runs where a label is set but the dispatch_browser filter did not select
the full lane. check-ci-filters.sh reads such a term as gating on no filter (its rule 3), so the
preview's filter stays EXCLUDED and the called file's jobs stay read under the gated callers.

No timeout-minutes: GitHub's keywords for a job that calls a reusable workflow leave it out.
Each job of dispatch-browser.yaml carries its own limit.

Its `permissions:` block is its own, for the reason the dispatch-browser job's
(.github/ci-notes/ci.md#why-the-dispatch-browser-job-declares-the-scopes-the-called-workflow-needs)
gives: a caller that declares no `permissions:` hands the called workflow the default
GITHUB_TOKEN permissions rather than ci.yaml's block. `contents: read` is every job's checkout
and `actions: read` the merge job's read of this run's jobs. No `checks: write`, which only that
job's ci-ok report needs: this call passes no `ci-ok-changes`, so the report step skips, as it
does in dispatch-browser-nightly.yaml's call, which declares these same two.

## The third lane, references

`references` runs the `chromium` project over every row of the eleven spec files the
reference framework's Verification document names and the nine of the reading list's walk,
with main's parse-count walk beside them, on the shard machines and the merge job alone,
so a pull request that changes the reference framework gets those rows from CI at its head
rather than from a run by hand. It runs only where its run does not run the full lane, whose
`chromium` project already holds every one of those rows, and it gates nothing:
.github/ci-notes/ci-job-dispatch-references.md#the-reference-rows-preview-job
says why. The lane's spec files are written in one place, the `references)` arm of
.github/scripts/dispatch-browser-shard-suite.sh, the script the shard job's browser step runs.

Its caller, ci.yaml's dispatch-references job, can share a workflow run with
dispatch-browser-pr, on a pull request that selects both, and passes its own id as `job`, as
every caller does: so its artifacts are `dispatch-references-…` beside `dispatch-browser-pr-…`,
and each merge job reads only its own caller's legs.
