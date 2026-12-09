# Notes for the private-name workflow

The derivations of `.github/workflows/private-names.yaml`, which points into this file. Each
`# why:` line of that workflow names the section below that holds the derivation its trigger,
its concurrency, its job or its steps rest on. In the text below, "this workflow" and "here"
refer to that file.

## What this workflow checks, and why only it holds the list

A pull request's head and its text (title, body, branch name, commit messages, issue comments, reviews
and review comments) name no private deployment repository, company, internal host, tailnet
host, term of the deployment's own list or issue key of its projects
(.github/scripts/check-private-names.sh's six rules, and check-pr-text.sh over the text).

The term list, PRIVATE_NAME_TERMS, is a secret, and a pull request could print any secret a job
it can change reads. On `pull_request`, `pull_request_review` and `merge_group` GitHub runs the
pull request's own workflow files, and a push or a dispatched run of any branch runs that
branch's, so no job a pull request can change holds a secret, and every other job reads one only
from a GitHub Environment that admits main alone. The checks a pull request's own workflow
files run that check private names run the check public-only (PRIVATE_NAME_PUBLIC_ONLY=yes): the
rules the script spells, on every event, with no list. They are the lint configuration's
`//.github/scripts:check_private_names_public` and `//packages/claude-envoy:check_private_names_public`,
`//packages/claude-envoy:pack` over the packed plugin's tarball, `//docs/site:build` over the
built site, ci.yaml's private-names job, docs-site.yaml's build job, and both pr-title jobs.

This workflow is where the list meets a pull request. GitHub takes its file, and every file it
runs, from main: the trigger is `pull_request_target`, and both scripts come from main's commit.
The pull request's head is checked out beside them and read as data alone. Its two jobs, the
scan job `private-names` and the edit job `pr-title`, take the events between them (the section
on which job an event selects).

## Why pull_request_target, and these types

`pull_request_target` runs the workflow file of the default branch whatever the pull request
changes, with `GITHUB_REF` the default branch (GitHub's changelog of 2025-11-07, "Actions
pull_request_target and environment branch protections changes"). So a pull request that edits
this file runs main's copy of it, and the private-names Environment, which admits main alone,
admits the run.

The types are the ones on which the head or the text can change: `opened`, `synchronize`,
`reopened`, `ready_for_review` (ci.yaml's four) and `edited`. A draft is checked too: the run is
seconds long. `branches: [main]` keeps it to pull requests into main. pr-title.yaml takes
`edited` only for a pull request into another base (its `branches-ignore: [main]`), so each edit
of the title or the body runs check-pr-text.sh once: here for a pull request into main, there
for a stacked one. A stacked pull request's `pull_request` run takes pr-title.yaml from its
merge commit, so a base cut before that filter runs the old copy, and this workflow never runs
for it.

From 2026-12-02 GitHub blocks `pull_request_target` in a public repository unless an Actions
event policy allows it (GitHub's changelog of 2026-11-02, "pull_request_target blocked by default
December 2"). A repository policy that targets this file alone and allows that one event lets it
run. Without one, each run fails at its start with an annotation, no job runs, and the head gets
no check run from it. That stops a merge only once main's ruleset requires `private-names` (the
section on the job's check name); until then a run that does not start, for that or any other
reason (a disabled workflow, a changed policy), lets the pull request merge unchecked. An edit
whose run does not start is not checked either: the head keeps the `pr-title` of its last push
or checked edit, and the merge group's `pr-title` still checks the text at queue entry.

## What the run's name records

The Actions API gives no run's event payload, so the run's name records it:
`PR #<number> <action>:`, then ` title`, ` body` and ` base` for each field the event's `changes`
holds, and ` nothing` for an `edited` event that holds none; any other event names no field. A
later reading tells an edit of the title or the body from a change of the base, and from an edit
that changed nothing, by that name, as it does by pr-title.yaml's, which has the same form.

## What a newer event cancels

No run of this workflow cancels a run of it that is in progress: its jobs report `private-names`
and `pr-title`, which main's ruleset requires or is to require, and a cancelled check run of a
required name is no pass (pr-title.yaml's concurrency comment holds the measurement). A run here
is seconds long, so letting two finish costs a runner for those seconds. A run that has not
started is GitHub's to drop: of the runs waiting on a group's running one it keeps the newest
pending and cancels the one before it. The one event family carries the pull request, so its
number keys the group.

The group is selected by the edit first: `private-names-<number>-text` for an edit of the title
or the body, a combined edit of the title or the body and the base among them, whose run owes
`pr-title`; `private-names-<number>-scan` where the scan job would run (any type but `edited`,
and a change of the base); and `private-names-<number>-none` for any other edit, whose jobs skip.
So a pending run that owes `pr-title` is replaced only by a newer text run, which reads the text
as it then is, and never by a scan or a skipped run, which posts no `pr-title`: in one group, a
change of the base into main queued behind a title edit's run could replace it, scan the new text
and post no `pr-title`, and the head would keep its earlier `pr-title`. A newer scan replaces a
pending one at no cost, since it checks the head its own event names and the text as it now is.

## Which job an event selects

`SAME` below is the same-event id pair,
`github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id`, and `TEXT` is
`(github.event.changes.title || github.event.changes.body)`, always with its parentheses: beside
an `&&` without them, a title-only edit's job name would be the `changes.title` object. The
workflow writes each in full.

- The scan job, `private-names`, runs where
  `SAME && !TEXT && (github.event.action != 'edited' || github.event.changes.base)`: at each of the
  four types that can bring a new head, and at a change of the base into main, for a pull request
  of this repository. A change of the base into main runs the scans once, under `private-names`,
  and posts no `pr-title`, so the head keeps the `pr-title` it had.
- The edit job, `pr-title`, runs where `TEXT`: at each edit of the title or the body, a fork's
  among them, and at a combined edit of the title or the body and the base, which selects this
  job alone. It checks the text after the edit and reports the required `pr-title`.
- Any other edit, of nothing or of a fork's base alone, runs neither job, and neither does a
  fork's event of the four types.

So the list's verdict at an edit of the title or the body of a pull request of this repository
into main is reported under `pr-title`, which main's ruleset requires. The edit job scans the
head's files with the current list too, so no older scan stands in for it. A private name in the
edited title or body, or in a file of the head, then fails `pr-title` and holds the pull request
out of the queue, where under `private-names` it blocks nothing until the ruleset requires that
name.

## Why the job has a check name of its own, and skips a fork's pull request

The scan job's check run is named `private-names`, and rule 9 of
.github/scripts/check-workflow-files.sh refuses every other job that can carry that name, plainly
or as a literal of its name expression, but ci.yaml's merge-group job (a job of a workflow that
runs only when another calls it posts its check under the caller job's name, so it carries none),
and that check fails a pull request's ci-ok. Rule 9 holds each job's name to its own `if:`, so
the scan job's `private-names` and the edit job's `pr-title` stand side by side, each posted only
where its own job runs. The rule holds in a pull request that leaves rule 9 as main has it: a
pull request runs its own copy of the rule, and a name built another way (a `format()` call, a
matrix value) is not read, so the review of a pull request's workflow files holds back a hostile
one.
ci.yaml's job of that name runs on a merge group's first attempt, and on the daily run as
`private-names (schedule)`, and on every other run GitHub skips it and its check run carries its
name expression's text
(.github/ci-notes/ci.md#the-private-names-job-on-a-merge-group). So once main's ruleset requires
`private-names`, a term the scan job finds holds the pull request out of the merge queue, and so
does a run that never starts, since the required check is then missing rather than passed by
another workflow's row. Under the name `pr-title`, which ci.yaml's and pr-title.yaml's
public-only jobs also report, a run that never started would leave only their passing rows
(docs/solutions/github/a-head-is-green-by-the-newest-run-of-each-check-name-workflow-and-event-INFRA-256.md).
The edit job reports `pr-title` all the same: the text after an edit is what that check judges,
and nothing else checks it before the next push. Until the ruleset requires `private-names`, a
failed scan here is a red check that blocks nothing. On a merge group ci.yaml reports
`private-names`, public-only, over a tree whose pull request this workflow has checked.

The same rule holds back every open pull request whose head saw none of this workflow's events
since it merged: such a head has no `private-names` row, and a required check with no row never
passes. .github/scripts/private-names-sweep.sh, run with --dry-run before the ruleset requires the
name and without it right after, lists the open pull requests into main whose ready,
same-repository head carries no `private-names` check run and that are not in the merge queue,
which a change of base would take them out of, and changes each one's base, alone, to a branch
it makes at main's tip and back to main. The return into main runs the scan job, and neither
change runs ci.yaml. The change away runs pr-title.yaml on the merge into that branch, whose job
skips a change of the base alone and posts no `pr-title`; but while that run is queued or running,
the repair helper would defer at it and never reach an older row behind it. So the sweep runs the
edit job's repair helper on the head first, after its read just before the change away (the
section on why the edit job holds `actions: write`), for an old failed or cancelled row with a
newer text edit. It passes over a pull request on a branch a Legion daemon tracks until it is
approved: an issue's own, `legion/<KEY>`, or a task's, `legion/<KEY>.<slug>` at the first give of
its slug and `legion/<KEY>.<slug>.<give>` at a later one. A new check run on such a head wakes or
messages that issue's Legion roles, and such a pull request takes the check at the push that
answers its review. An approved one is moved all the same: main keeps an approval across
pushes (`dismiss_stale_reviews_on_push` is false), and nothing else would start the check on its
head before the merge. A tracked pull request approved after the sweep with no push since this
workflow merged takes the check from a second run of the sweep, so the sweep is run again until
its `--dry-run` would move none. Its header says what it reads, how it restores a base and when
it stops.

The scan job skips a fork's pull request, by the same-event id pair
(docs/solutions/github/a-same-event-id-pair-answers-is-this-a-fork-and-needs-a-partner-clause-pr2734.md):
actions/checkout refuses a fork's head under `pull_request_target`, and its verdict would let a
fork's author probe the list one guess at a time. Its name is an expression whose condition is
its `if:`, so a skipped run posts the expression's text, not `private-names`, and a fork's head
carries no `private-names` check from this workflow. The edit job runs at a fork's edit, but of
its checks, only the public-only text step, with no list and no checkout of the head (the next
section). Once the ruleset requires the name, a fork's pull request therefore waits out of the
queue until its branch is taken into this repository, unless a job of its own workflow files
carries the name: rule 9 refuses that in its ci-ok while the pull request leaves the rule as main
has it, and the review of its workflow files holds back one that does not. Until the ruleset
requires the name, a fork's change gets the public rules alone before it merges (its own
pull-request jobs, the edit job here at an edit of its title or body, and the merge group's), and
no term of the list is checked against it.

## The edit job, and a fork's public-only path

1. main's commit at trusted/, for every head;
2. where `SAME`, the head at candidate/, with no credential left in its git config;
3. where `SAME`, trusted/'s check-private-names.sh over candidate/, with the list;
4. where `!cancelled() && SAME`, trusted/'s check-pr-text.sh with the list;
5. where `!cancelled() && !(SAME)`, trusted/'s check-pr-text.sh public-only
   (PRIVATE_NAME_PUBLIC_ONLY=yes), with no secret;
6. where not cancelled, Go from actions/setup-go, pinned to a commit, at the version
   trusted/tools/go.mod names, with no cache and no token;
7. where not cancelled and Go was set up, the repair helper, `go run ./ci/cmd/pr-title-repair`
   in trusted/tools, with `--apply` (the next section).

Steps 4 and 5 hold complementary conditions, so exactly one of them runs check-pr-text.sh for
any event, and `!cancelled()` keeps a failed scan in step 3 from stopping the text read and its
result. A fork's edit gets the public-only check and a `pr-title` result, as pr-title.yaml gave
it: its path checks out nothing of its head, and no step it runs names the list, since a verdict
over the list would let its author probe it (the section above). The list stands only in the
`env:` of steps 3 and 4, never in the job's `env:`. Every script runs from trusted/, never from
candidate/, and the helper builds from main's tools module and its pinned, checksummed modules
(tools/go.mod, tools/go.sum).

Steps 6 and 7 carry `continue-on-error: true`, and no other step does, and each stops at 3
minutes (`timeout-minutes: 3`). Each checkout (steps 1 and 2) and the candidate scan (step 3)
stops at 2 minutes. The text step (step 4 or 5, only one of which runs) stops at 7 minutes;
`STEP_TIMEOUT_MINUTES: 7` bounds gh-read.sh's wait within that step, with its 30-second margin.
The job's 21-minute limit, mirrored by `JOB_TIMEOUT_MINUTES: 21`, is
2 + 2 + 2 + 7 + 3 + 3 = 19 minutes of serial step limits, plus 2 minutes for setup and post
steps. Even when every preceding step uses its full limit, steps 6 and 7 keep their full 6
minutes before the job's limit. So a failure to set up Go, to build the helper or of the helper
itself, a hang stopped at its step's limit among them, leaves the job's conclusion, and so
`pr-title`, to the text check rather than letting the job's limit cancel a text that passed.
Such a failure shows as an annotation on the job, and an old row it did not repair is left to
pr-title-repair.yaml or to the next edit. An error or budget outcome of the helper is no such
failure: step 7 stays green and shows the outcome as a warning annotation.

## Why the edit job holds `actions: write`

GitHub keeps the newest row of each check name, workflow and event, and a failed or cancelled
newest row of one blocks the merge beside a passing row of another
(docs/solutions/github/a-head-is-green-by-the-newest-run-of-each-check-name-workflow-and-event-INFRA-256.md).
pr-title.yaml no longer runs at an edit of a pull request into main, so a head whose newest
pr-title.yaml row failed or was cancelled would keep that row until its next push, even after
its text is corrected: at the merge that gave this workflow its edit job, and later for a
stacked pull request retargeted to main, whose change of base posts no `pr-title`. So the repair
step re-runs that head's newest pr-title.yaml run where its newest row failed or was cancelled
and its last attempt started before this edit. check-pr-text.sh reads the title and the body
from GitHub's API when it runs, not from the event's payload, so the re-run judges the text as it
stands and clears that row. A failure is re-run only where its attempt and job both started in
an earlier second than this edit. Such a re-run is no second run of the check: the edit's own run
is the one that counts.

A re-run needs `actions: write`, which only the repair step uses; the scan job stays read-only.
That is a bounded exception to skill://developing-ci's rule against re-runs: one short
`pr-title` job, only for a head whose newest pr-title.yaml row failed or was cancelled before a
newer text edit.

## The completion handler, pr-title-repair.yaml

The repair step re-runs only a completed attempt: an old pr-title.yaml attempt that is still
pending or running when the edit job ends cannot be re-run then, and the helper records it as
deferred. .github/workflows/pr-title-repair.yaml handles such an attempt when it completes. Its
trigger is `workflow_run` of `PR Title`, pr-title.yaml's name, with `types: [completed]`. Its one
job runs only where that run's conclusion is `failure` or `cancelled`, so a run that passed or
skipped takes no runner. The job holds `actions: write` for the re-run, beside the
`contents: read` and `pull-requests: read` its helper reads with, and the workflow's default is
no scope at all.

The job checks out main's commit, the event's `GITHUB_SHA`, at trusted/ with no credential left
behind, and runs main's helper, `go run ./ci/cmd/pr-title-repair completion repair` in
trusted/tools, with the completed run's id alone, which reaches the command through `env:`. The
helper reads the run, its pull request and head, and the live title and body history, and
selects as the repair step does: it re-runs the head's newest pr-title.yaml run only where its
newest attempt failed or was cancelled and that attempt and its job both started in an earlier
second than the newest title or body edit. It refuses a changed head, and a run that maps to no
open pull request or to more than one. An `error` outcome, a read or the re-run that GitHub
refused or that could not be sent, or a `budget` one, where the next request would cross the
helper's floor of calls, fails the run with a warning annotation on the helper's step; every
other outcome passes it. The job checks out no file of a head, reads no stored secret, puts no
`${{ }}` event text in shell source and posts no `pr-title`. The handler's runs are no text-check
runs: the re-run it requests is the old run's own attempt, which clears that row, and the edit's
own run is the one that counts. The handler is the same bounded exception to
skill://developing-ci's rule against re-runs as the repair step, and rule 20 of
.github/scripts/check-workflow-files.sh holds its file to its trigger, condition, permissions and
steps, though it names no stored secret
(`.github/scripts/ci_workflow_rules.py#check_private_name_workflows`).

## The merge-time cutover

At the merge that gives this workflow its edit job, an open pull request can already hold a
failed or cancelled newest pr-title.yaml row that no edit job will repair until its next text
edit. Once every pr-title.yaml run that started before the merge has completed, the merger runs
the helper's `cutover run` twice, from main's tools module. The first run, with `--merged-at`,
lists every open pull request whatever its base, freezes the selection into a file and re-runs
nothing. It exits 1 while that selection is incomplete, and the second run refuses such a file.
The second run, with `--inventory` and `--apply`, re-runs only the frozen list, and reads each
pull request again first, so a second apply makes no second request for a row. It re-runs a
cancelled newest row once even with no newer text edit, since a cancelled run gave no verdict on
the text, and a failed one only after a newer text edit, as every other repair does.

## What is checked when

The head's files and the pull request's title, body, branch name, commit messages, issue comments,
reviews and review comments are checked at each of the types above, for a pull request of this
repository: under `private-names` at the four types and at a change of the base into main, and
under `pr-title` at an edit of the title or the body. An issue comment, review or review comment
posted after the last of those events is not checked against the list before the merge:
`pull_request_target` does not run on a comment or a review, and ci.yaml's merge-group pr-title
is public-only. Such text is public from the moment it is posted, and the squash merge takes the
title alone, so the merge publishes nothing it adds.

## Where the list comes from

The private-names Environment holds PRIVATE_NAME_TERMS, and its branch policy admits main alone,
so no workflow file but main's can read it. Both jobs name it. `deployment: false` reads the
Environment's secrets and creates no deployment, so a pull request's timeline shows none. An
Environment a job names that does not exist yet GitHub creates on first use, with no branch
policy and no secret, and the job then reads the repository secret of the same name while one
exists. So the Environments, their policies and their secrets come first, and the repository
secrets are deleted last, once main's runs read the Environment copies.

## The four steps, and why the head's files are only read

The scan job's four steps, which the edit job's first four repeat for a head of this repository:

1. main's commit at trusted/ (the event's `GITHUB_SHA`), whose two scripts run;
2. the head at candidate/, with no credential left in its git config;
3. trusted/'s check-private-names.sh over candidate/ (PRIVATE_NAME_SCAN_ROOT), which lists the
   head's files with git and reads them with grep;
4. trusted/'s check-pr-text.sh over the pull request's text, which it reads through GitHub's API
   and a bare clone of its own, and runs trusted/'s check-private-names.sh over.

No step of the scan job runs a file of candidate/, installs a dependency or uses an action but
actions/checkout; the edit job adds only actions/setup-go and trusted/tools' repair helper, built
from main's tools module, never from candidate/. Rule 20 of .github/scripts/check-workflow-files.sh
holds both jobs to that shape, step by step, each by its id and whether or not it names the list
(`.github/scripts/ci_workflow_rules.py#check_private_name_workflows`), so a change that would run
the head's code, read the list in another job of this workflow, outside the steps that read it or
on a fork's path, or add a job, a step or a scope, is refused before it can merge.
