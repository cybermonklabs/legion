# Notes for the pr-title job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `pr-title` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## The router: every check a pull request or the merge queue runs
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
plain name (ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own). check-ci-filters.sh
holds that name (ci_filter_coverage.py's DISPATCH_NAMES), and ci-router-outputs.test.sh holds the
scope step's schedule arm, with a copy of this file without it, which selects no job on a
scheduled run whose filters all say no.

## The jobs outside ci-ok's accounting
`pr-title` is another check main's ruleset requires, carried by that
job's own check run: its result is nothing the verdict waits for, it carries no report step,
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
its head (ci.md#the-commit-a-change-is-measured-against), which .github/scripts/merge-group-entries.sh
lists: the one that branch names and each entry ahead of it, which the queue lands with the group.
It writes each in the shape check-pr-text.sh wants;
the check step's .github/scripts/pr-title-check.sh runs check-pr-text.sh over each, names each
whose text fails, and fails when any fails, so a group behind an entry whose title is no
conventional commit subject fails too. pr-title.yaml runs on an
edit alone, whose payload carries the pull
request, so a pull request that is opened, reopened or pushed to gets its
pr-title from this job, and a fork's head gets one too: a job's check run costs no token
scope, where a POST needs `checks: write`, which a fork's run's read-only GITHUB_TOKEN does
not carry. `pr-title` carries `needs: changes` and
`if: ${{ !cancelled() && !github.event.pull_request.draft && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && !needs.changes.outputs.requested_jobs) }}`.
On a `workflow_dispatch` request or refusal (`requested_jobs` non-empty) and on any dispatch whose
`changes` did not succeed, `pr-title` is skipped, so a request starts no `pr-title (dispatch)`. On
a passing dispatch of `main`, a passing release comparison, and a scheduled run, its checkout and
check steps are skipped and the job runs only so GitHub evaluates its name (`pr-title (dispatch)`
or `pr-title (schedule)`), which no ruleset reads. On every non-dispatch run (pull request, merge
group, approval call), `!cancelled()` runs it even when `changes` failed or was skipped (so a
merge-group rerun attempt still reaches its refusing step), and a draft skips it. A job GitHub
skips still posts a check run, and a skipped one is a pass; GitHub does not evaluate the name of a
job it skips, so on a draft's run or a request, which skip this one, the check run carries its
`name:` expression's own text and not `pr-title`
(.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own).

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
no ci-ok-report step: its `# ci-ok: outside its accounting` job-key marker records the exemption.

## Why pr-title refuses a re-run attempt in a step of its own

A merge group is tested once: the queue builds a new group rather than re-running one, so
an attempt above the first checks a tree the queue is no longer waiting on. This job
therefore carries no `github.run_attempt == '1'` term, unlike every job of this file but
the verdict, and refuses such an attempt in a step instead. `ci-ok` carries that same step
for the same reason, and the two share the rule because they are the two jobs named for a
check main's ruleset requires: an `if:` can only take the job away, a skipped job's check
run is a passing required check, and a dead group must get a real failure rather than the
check concluded by nothing. It comes before the checkout because no step after it runs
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

