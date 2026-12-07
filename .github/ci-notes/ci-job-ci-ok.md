# Notes for the ci-ok job

Derivations of `.github/workflows/ci.yaml#ci-ok`.
A value's own arithmetic stays beside the value.

[Source context for “The router: every check a pull request or the merge queue runs” copied from ci.md](ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs)
[Source context for “The daily run: every job a merge group can run, at main's tip” copied from ci.md](ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip)
[Source context for “The commit a change is measured against” copied from ci.md](ci.md#the-commit-a-change-is-measured-against)
[Source context for “The jobs outside ci-ok's accounting” copied from ci.md](ci.md#the-jobs-outside-ci-oks-accounting)
[Source context for “Notes for the CI router” copied from ci.md](ci.md#notes-for-the-ci-router)
[Source context for “The verdict, one of the checks main's ruleset requires of this router” copied from ci.md](ci.md#the-verdict-one-of-the-checks-mains-ruleset-requires-of-this-router)
[Source context for “Why a dispatched run off main reports under names of its own” copied from ci.md](ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own)

## The router: every check a pull request or the merge queue runs

Job: `ci-ok`
Jobs started: 1
Runner: arm64
What it does: the verdict (#the-verdict-one-of-the-checks-mains-ruleset-requires-of-this-router)

`ci-ok` fails when a job it holds to success did not succeed: `changes` and every job of `ci.yaml` but the ones outside its accounting (.github/ci-notes/ci.md#the-jobs-that-run-on-every-change).

## The daily run: every job a merge group can run, at main's tip

Its verdict, on main's tip. The changes job's ref step reads refs/heads/main on a scheduled run,
so ref_is_main is true, the ci-ok job is named `ci-ok`, and its step "Set every other ci-ok on this
head to this job's conclusion" runs, exactly as on the bypass check's dispatch of main
(#why-every-other-ci-ok-on-this-head-is-set-to-this-jobs-conclusion): the verdict stands on main's
tip, which is no pull request's head.

## The commit a change is measured against

The ci-ok job's hold and ci-ok's report read the event's `base_sha` for the queue's mechanics:
the hold waits until the queue's branch is at the group's parent, and the report
(.github/actions/ci-ok-report) names that parent and the queue's branch.

## The jobs outside ci-ok's accounting

`ci-ok` is the verdict: it reports nothing to itself,
and the jobs it judges are its `needs:`, which check-workflow-files.sh rule 16 holds to every job
of this file but the exempt jobs.

## The verdict, one of the checks main's ruleset requires of this router

The verdict, one of the checks main's ruleset requires of this router. It needs every
job of this file but the jobs outside its accounting
(.github/ci-notes/ci.md#the-jobs-outside-ci-oks-accounting), runs under `always()` so that a failed,
skipped or cancelled job still reaches a verdict, and fails when .github/scripts/ci-ok.sh's
verdict over `toJSON(needs)` is failure. ci-ok is therefore this job's own check run, which
GitHub puts in this run's own check suite, where a check run created with POST
/repos/.../check-runs under GITHUB_TOKEN joins the Actions App's first suite at that commit
instead, which is another workflow's as often as not (.github/scripts/post-check-run.sh's header
holds that measurement).

A job of its own waits for a runner, and that wait is the cost of this shape: it is created
with the run but starts only once the last of its needs has ended, when the pool is busiest
with the next wave; the "Runners" paragraph of
.github/ci-notes/ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs holds the
readings of that wait. This job runs on ubuntu-24.04-arm because it needs nothing of an x86_64 machine, and
that pool queues apart from the x86_64 one and is idle by the time the last need ends: on the
run the "Runners" paragraph of .github/ci-notes/ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs measures, it started 14 s after it was created. The shape
is kept because a late verdict is right while one in another workflow's
suite blocks the head until a person re-runs it. What this job cannot do, and the
ci-ok-report step every other job ends with still does, is post the failing ci-ok of a
merge-group run one job's result has already decided: this job waits for every job of the
run, and a group that can no longer merge should leave the queue at the first failure rather
than at the last job's end. What this job does do, when its verdict fails on a merge-group run,
is hold that failure until the group is the front of the queue: a failing ci-ok on a group
behind the front makes the queue build on the failed entry, and decides nothing sooner (the
"Hold a failing verdict until this group is the front of the queue" step says why).

This job's `if:` is `always()` and nothing else. On a draft every job it needs skips, and the
advisory `changelog-fragments` job runs independently of the verdict.
Every job but `pr-title` and this one is skipped on a re-run attempt of a merge-group run by
`github.run_attempt == '1'`
(.github/ci-notes/ci-job-ci-ok.md#why-a-re-run-attempt-of-a-merge-group-run-is-refused-in-a-step says
why); this
job carries neither. A job an `if:` holds back is skipped, and a skipped job's check run is a
passing required check, so either term would leave the head a ci-ok nothing judged: a merge
group would merge on it, and a draft would carry it as a pass. An `if:` can only take the job
away, while what both cases must get is a verdict, so the job runs on both and a step of it
concludes the failure: the two refusal steps, "Refuse a draft pull request" and "Refuse a re-run attempt of a merge-group run", one for a draft pull request and one for an
attempt above the first.

On a draft, the required test jobs skip. The draft-refusal step fails so the draft does not
carry a passing ci-ok. Marking the pull request ready for review starts a run of every job and
a verdict over it.

`checks: write` and `actions: read`: the verdict step reads this run's check runs and their
annotations, to tell a job a runner shutdown killed from one the change broke (ci-ok.sh's
call of runner_shutdown_kills, runner-shutdown.sh), which `checks: read` covers and the
`checks: write` here carries, and
the reconcile step reads this head's ci-ok check runs and PATCHes them with that scope.
`actions: read` is the hold step's one read of this run's creation time. The checkout needs no
`contents: read`, as `cancel-started`'s does not — this repository is public, and GitHub serves
a public repository's git data to any valid token — and the hold step's `git ls-remote` of the
queue's refs needs no token at all.

## The job reads nothing of the tree but ci-ok.sh, ci-ok-classes.sh and the scripts they source

The job reads nothing of the tree but ci-ok.sh, ci-ok-classes.sh, ci-ok-classes.jq,
ci-ok-hold.sh, ci-ok-reconcile.sh, ci.yaml (whose jobs' `if:`s the always-run list is read off),
and the gh-read.sh and runner-shutdown.sh they source, so the .github cone is the whole checkout
it needs.

## Why a draft pull request is refused in a step

A draft pull request skips the jobs `ci-ok` judges, through the draft term in `changes` or in
each job's own condition. The advisory `changelog-fragments` job still runs, but `ci-ok` does not
judge it. The refusal is a step and not a term of this job's
`if:`, as .github/ci-notes/ci-job-ci-ok.md#the-verdict-one-of-the-checks-mains-ruleset-requires-of-this-router
says: the `if:` would skip the job, and a skipped
job's check run is a passing required check, so the draft would carry a green ci-ok
nothing judged.

It comes before the merge-group refusal, the order a change meets the two cases in, and
the order decides nothing anyway: no run meets both. A merge_group event carries no
`github.event.pull_request`, so this term is false on the queue's runs, and a draft
cannot be queued.

## Why a re-run attempt of a merge-group run is refused in a step

A merge group is tested once: the queue builds a new group rather than re-running one, so
an attempt above the first judges a tree the queue is no longer waiting on, and the
verdict over it is failure whatever the jobs of the run did. Every other job of the file
is held back on such an attempt by a term of its own `if:`, so what this job would read
there is a run of skips; this step refuses it before the verdict step reads them.

The refusal is a step and not a term of this job's `if:` because a job an `if:` holds
back is skipped, and a skipped job's check run is a passing required check: the group
would read a ci-ok nothing judged and merge on it. An `if:` can only take the job away,
and what a dead group must get is a verdict, so the job runs and a step of it fails.
It comes after the checkout because the reconciliation step, "Set every other ci-ok on this head to this job's conclusion", runs under `always()`
and reads ci-ok-reconcile.sh out of the tree.

## NEEDS is `toJSON(needs)`: `changes`' result and outputs with every other job's result

NEEDS is `toJSON(needs)`: `changes`' result and outputs with every other job's result,
which is the shape ci-ok.sh takes. A failure here fails the job, and the job's check run
is the verdict. GH_TOKEN and HEAD_SHA are what that script asks GitHub with: a job of
this run that ended `failure` is read against the check runs on this head, where the
runner's shutdown annotation tells a job the platform killed from one the change broke
(runner-shutdown.sh). That read is this job's `checks: write`, which carries the
`checks: read` it needs; the reconcile step, "Set every other ci-ok on this head to this job's conclusion", reads the same route with the same
token. GITHUB_REPOSITORY and GITHUB_RUN_ID, the rest of what it reads, are Actions' own.

## Why a failing verdict of a group behind the front waits for the front

On attempt 1 of a merge-group run whose verdict step failed, this step, right after the
verdict, keeps the job open until the group is the front of the queue: until the queue's
branch is at `github.event.merge_group.base_sha`, the group's parent commit. The job's own check
run is the ci-ok the queue reads, and it stays in progress while the step waits, so the queue
still counts the group as building. A failing ci-ok on a group behind the front decides nothing
sooner — the queue takes a failed entry out only once every group in front of it has ended —
and makes the queue build the next entry at once, on top of the failed one, a group the rebuild
then throws away. .github/scripts/ci-ok-hold.sh's header holds the measurement and says when the
step stops sooner: once the queue no longer holds the group (its gh-readonly-queue branch is
gone or moved), on a read GitHub refuses, which prefers the failing verdict as every refusal of
the ci-ok steps does, and when the group is CI_OK_HOLD_AGE_SECONDS, 170 minutes, old, counted
from its run's creation, so the job concludes inside the queue's own 180-minute check timeout.
It reads both refs with `git ls-remote` every 30 seconds, which spends none of the
installation's REST API budget; its one REST read, the run's creation time, waits for no
budget reset.

The step's env carries that reasoning in two numbers, and this is where they are derived.
`CI_OK_HOLD_AGE_SECONDS` is 10,200 seconds, 170 minutes from the run's creation. The
merge_queue rule of main assumes a check failed 180 minutes into the group. The last pause, the
last read's ladder and the job's end fit in the 10 minutes left. `CI_OK_HOLD_RUN_SECONDS` is
3,330 seconds, the longest merge-group run of 2026-11-22, 55.5 minutes (run 44966798236). It is
taken off the age when the run's creation cannot be read and the hold counts from its own start.

It keys on the verdict step's own outcome (`steps.verdict.outcome`), not on `failure()`, so a
passing verdict never waits whatever a later step does; `!cancelled()` lets it run after that
failed step. The refusal of a re-run attempt is the verdict of a tree the queue no longer waits
on, so the step skips any attempt above the first. The reconcile step after it is skipped in
exactly the case it runs, so it is the job's last step there and the job's check run concludes
the moment it ends; that reconcile would only set a posted ci-ok of this head to failure, which
every ci-ok a report step posts already is. Its own timeout-minutes, 175, lets a run created
moments before it hold for nearly the whole age, 170 minutes, and for its last pause and read, whose
ladder is 30 s, then three attempts and their pauses, two minutes; the verdict and reconcile steps
carry 10 each, the whole job's limit before this step, so their wait for a spent API budget is
as long as it was.

## Why every other ci-ok on this head is set to this job's conclusion

A ci-ok the ci-ok-report step posted stays on the head as it was: no re-run updates a
check run a job created with POST, and it can sit in another workflow's check suite, so a
run that failed and was re-run green would stay blocked by it. This step sets every ci-ok
check run on the head but this job's own to what this job concluded, so one verdict stands
at the end of every attempt (ci-ok-reconcile.sh says what it passes over and why a refusal
only warns). `job.status` is this job's conclusion, and `always()` is what runs the step
after the verdict, the "Judge every job of this run" step, failed. On a dispatch of any ref but
exactly refs/heads/main the step is skipped: that run's verdict is not the head's ci-ok, so it
sets no ci-ok of the head either (.github/ci-notes/ci.md#why-a-dispatched-run-off-main-reports-under-names-of-its-own says why). On a merge group's first attempt
whose verdict failed it is skipped too: the hold step ends that job, and every ci-ok posted on
that head is failure already.

## Why a dispatched run off main reports under names of its own

So on such a run the `ci-ok` job is named `ci-ok (dispatch)`, and the reconcile step, "Set every
other ci-ok on this head to this job's conclusion", is skipped, since every ci-ok that step could
set is the pull request's or the queue's. GitHub evaluates a job's name only when the job runs.
ci-ok runs on every event, so it is `ci-ok` on every run but a dispatch off main, and GitHub
evaluates its name when the job is queued, after its needs: on scratch run 44872165102 the queued
check run 136750697832 was already named ci-ok.
