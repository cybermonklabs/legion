# Notes for the pr-title job

Derivations of `.github/workflows/ci.yaml#pr-title`.
A value's own arithmetic stays beside the value.

[Source context for “The router: every check a pull request or the merge queue runs” copied from ci.md](ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs)
[Source context for “Notes for the CI router” copied from ci.md](ci.md#notes-for-the-ci-router)
[Source context for “The daily run: every job a merge group can run, at main's tip” copied from ci.md](ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip)
[Source context for “The jobs outside ci-ok's accounting” copied from ci.md](ci.md#the-jobs-outside-ci-oks-accounting)
[Source context for “Why pr-title refuses a re-run attempt in a step of its own” copied from ci.md](ci.md#why-pr-title-refuses-a-re-run-attempt-in-a-step-of-its-own)
[Source context for “Why a dispatched run off main reports under names of its own” copied from ci.md](ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own)

## The router: every check a pull request or the merge queue runs

Job: `pr-title`
Jobs started: 1
Runner: arm64
What it does: #the-pr-title-job-what-it-checks-and-why-it-posts-nothing

pr-title, another check that ruleset requires, is
the `pr-title` job at the end of this file, in the same shape and for the same reason: it runs
check-pr-text.sh on a pull request that is not a draft and on the merge queue's group, the two
events this workflow runs that carry a pull request's text, and its own check run is the report,
so it posts nothing. pr-title.yaml carries that same check when the pull request is edited, the
event this workflow does not run on, as its own job's check run too; its header says why it runs
on nothing else.

## The daily run: every job a merge group can run, at main's tip

pr-title checks nothing on a scheduled run, which carries no
pull request: find-pr-payload.sh, which reads one for a merge group alone, would hand
check-pr-text.sh the schedule's own payload, and that script would fail on it. So the job is named
`pr-title (schedule)`, which no ruleset reads: a pr-title that checks nothing never carries the
plain name (#why-a-dispatched-run-off-main-reports-under-names-of-its-own). Rule 16 of
check-workflow-files.sh (`.github/scripts/ci_workflow_rules.py#DISPATCH_NAMES`) holds that name.

## The jobs outside ci-ok's accounting

`pr-title` is another check main's ruleset requires, carried by
that job's own check run: its result is nothing the verdict waits for, it carries no report step,
and the queue reads it as a check of its own, so a verdict that needed it would only make one
required check wait for the other.

## The pr-title job: what it checks, and why it posts nothing

pr-title, another check main's ruleset requires of this router, and with `ci-ok` and
`private-names` one of the jobs of this file named for a required check. A pull request's title, body and commit
messages reach main's squash commit, the generated release notes and GitHub's pages, and its
comments and reviews are public on its page, so this job checks them, and that the title is a
conventional commit subject, at every push to a pull request that is not a draft, when a
draft is marked ready, and on the merge queue's group. It holds no secret, so it checks the
rules check-private-names.sh spells; .github/workflows/private-names.yaml checks the same text
and the head's files with the deployment's own list, and reports `private-names` on each pull
request's head (.github/ci-notes/private-names.md).

It posts nothing: pr-title is this job's own check run, which GitHub puts in this run's own
check suite, where a check run created with POST /repos/.../check-runs under GITHUB_TOKEN
joins the Actions App's first suite at that commit instead, which has left a required check
green in another workflow's suite and the merge queue refusing to enqueue
(.github/scripts/post-check-run.sh's header holds those measurements). So no step here calls
that script, and the job holds no `checks: write`.

A merge group carries no pull request, only the queue branch it runs on, so find-pr-payload.sh
reads every pull request the group lands, the squash commits from main's commit under the group to
its head (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against), which .github/scripts/merge-group-entries.sh
lists: the one that branch names and each entry ahead of it, which the queue lands with the group.
It writes each in the shape check-pr-text.sh wants;
the check step's .github/scripts/pr-title-check.sh runs check-pr-text.sh over each, names each
whose text fails, and fails when any fails, so a group behind an entry whose title is no
conventional commit subject fails too. pr-title.yaml runs on an
edit alone, whose payload carries the pull
request, so a pull request that is opened, reopened or pushed to gets its
pr-title from this job, and a fork's head gets one too: a job's check run costs no token
scope, where a POST needs `checks: write`, which a fork's run's read-only GITHUB_TOKEN does
not carry. A dispatched run and a scheduled run carry
neither a pull request nor a group and have no text to check, so there the checkout and the check
are skipped and the job does nothing: it runs on them only so that GitHub evaluates its name,
`pr-title (dispatch)` or `pr-title (schedule)`, which no ruleset reads. Its `if:` is the draft
term alone, since the job runs on every event this workflow runs on. A job GitHub skips still posts
a check run, and a skipped one is a pass; GitHub does not evaluate the name of a job it skips,
so on a draft's run, which skips this one, the check run carries its `name:` expression's own
text and not `pr-title`
(.github/ci-notes/ci-job-pr-title.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own).

## What the pr-title job's scopes are for

What the two scripts this job runs, find-pr-payload.sh and check-pr-text.sh, read through gh, and nothing else, through
GitHub's GraphQL API, whose budget is apart from the REST one the rest of CI spends: the
pull request's commits, from GitHub's comparison of its base branch with its head, and the
commits of its base branch that touch .github/issue-key-cutoff (`contents: read`; the REST
compare route reads the commits instead when that comparison is short, as it is past 1000
commits), the pull request itself, its reviews and its review comments (`pull-requests: read`,
which find-pr-payload.sh's read of each pull request a merge group lands needs too), and its
issue comments (`issues: read`). The issue-key rule's releases and diffs are REST reads, made
only once that rule is active (`contents: read`, and `pull-requests: read` for the pull request's
files). No
`checks: write`, since this job posts no check run, and no `actions: read`, since it carries
no ci-ok-report step: CI_OK_EXEMPT holds it outside ci-ok's accounting (this file's env says
why).

## Why pr-title refuses a re-run attempt in a step of its own

It comes before the checkout because no step after it runs
once it has failed.

## What the pr-title job checks out

The job reads nothing of the tree but pr-title-check.sh, the find-pr-payload.sh and
check-pr-text.sh it runs, the gh-read.sh both of those source, the check-private-names.sh that
check-pr-text.sh runs, and, on a merge group, the merge-group-entries.sh that find-pr-payload.sh
runs, with the edited-migrations-base.sh that one runs and its fetch helper, so the .github cone
is the whole checkout it needs.

## What the pr-title check step maps, and how it runs its scripts

The step maps no secret: a merge group and a pull request's own events run that pull request's
workflow files, which could print one. PRIVATE_NAME_PUBLIC_ONLY=yes runs check-private-names.sh's
rules that the script spells, on every event, and refuses a term list it is handed (that script's
header). The deployment's own list is checked on each pull request's head and text by
.github/workflows/private-names.yaml, from main's copy of both scripts, under the check name
`private-names` (.github/ci-notes/private-names.md). The step runs pr-title-check.sh by the
checkout's own path, which runs the other two from its own directory, and check-pr-text.sh runs
check-private-names.sh from its own directory.

## Why a dispatched run off main reports under names of its own

pr-title runs on every run but a draft's, and is
named `pr-title (dispatch)` on a dispatch, main's included, `pr-title (schedule)` on a scheduled
run (#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip) and pr-title on every other
run. A draft's run
skips it, leaves its name unevaluated, and its check run carries the text of the expression,
`github.event_name == 'workflow_dispatch' && … || 'pr-title'`, with the conclusion skipped:
check run 136755360755 of draft scratch run 44874260916, whose own ci-ok, 136755360774,
concluded failure (read 2026-11-21). A dispatch skipped it too until #5231 (check run
136745386648 of scratch dispatch run 44871030917, and the dispatch run of #5231's head 1bca361a),
and a check run named by an expression's literal text reads as a defect on the head, so the job's
`if:` admits workflow_dispatch and its steps check nothing there. Either way it is not named
pr-title, so a draft's head carries no pr-title from this file, and
marking the pull request ready starts the run that checks it. (pr-title.yaml, which runs on an
edit of a pull request, draft or not, still posts its own.) pr-title needs no job, so its name
can read nothing but the event, and what keeps a skipped pr-title from posting a pass named
pr-title is that its name is an expression at all. Rule 16 of check-workflow-files.sh holds the job
to that one `if:` (`.github/scripts/ci_workflow_rules.py#PR_TITLE_IF`).
