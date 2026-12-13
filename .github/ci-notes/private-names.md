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
from a GitHub Environment that admits main alone. The jobs a pull request's own
workflow files run that check private names (ci-job-lint.yaml's private-names job,
docs-site.yaml's build job, ci-job-claude-envoy.yaml's claude-envoy job, and both pr-title jobs)
run the check public-only (PRIVATE_NAME_PUBLIC_ONLY=yes): the rules the script spells, on every
event, with no list.

This workflow is where the list meets a pull request. GitHub takes its file, and every file it
runs, from main: the trigger is `pull_request_target`, and both scripts come from main's commit.
The pull request's head is checked out beside them and read as data alone.

## Why pull_request_target, and these types

`pull_request_target` runs the workflow file of the default branch whatever the pull request
changes, with `GITHUB_REF` the default branch (GitHub's changelog of 2025-11-07, "Actions
pull_request_target and environment branch protections changes"). So a pull request that edits
this file runs main's copy of it, and the private-names Environment, which admits main alone,
admits the run.

The types are the ones on which the head or the text can change: `opened`, `synchronize`,
`reopened`, `ready_for_review` (ci.yaml's four) and `edited` (pr-title.yaml's one). A draft is
checked too: the run is seconds long. `branches: [main]` keeps it to pull requests into main.

The repository's Actions policy must allow this `pull_request_target` workflow.
The merge bot requires a successful `private-names` check on each pull request's exact head.

## What a newer event cancels

No run of this workflow cancels a run of it that is in progress: the merge bot reads the
`private-names` check on the head, and a cancelled check is no pass. A run here is seconds
long, so letting two finish costs a runner for those seconds. A run that has not started is
GitHub's to drop: of the runs waiting on the group's running one it keeps the newest pending and
cancels the one before it, which costs nothing here, since the newer run checks the head its own
event names and the text as it now is. The one event family carries the pull request, so its
number is the whole key.

## Why the job has a check name of its own, and skips a fork's pull request

The separate `private-names` check prevents a public-only `pr-title` check from standing in for the secret-list scan.
Rule 9 of `.github/scripts/check-workflow-files.sh` refuses other jobs that can carry that name, subject to workflow review.
The independent ci.yaml job checks public rules on the merge-group tree's first attempt and on the daily schedule.
A staging dispatch runs the public scan as `private-names (dispatch)`, and `ci-ok (dispatch)` requires it to pass.

A fork's pull request is skipped, by the same-event id pair
(docs/solutions/github/a-same-event-id-pair-answers-is-this-a-fork-and-needs-a-partner-clause-pr2734.md):
actions/checkout refuses a fork's head under `pull_request_target`, and the job's verdict would let
a fork's author probe the list one guess at a time. The name is an expression whose condition is
the job's `if:`, so a skipped run posts the expression's text, not `private-names`.
The merge bot therefore cannot admit the fork's head until it has a successful trusted check.

## What is checked when

The head's files and the pull request's title, body, branch name, commit messages, issue comments,
reviews and review comments are checked at each of the types above. An issue comment, review or
review comment posted after the last of those events is not checked against the list before the
merge: `pull_request_target` does not run on a comment or a review, and ci.yaml's merge-group
pr-title is public-only. Such text is public from the moment it is posted, and the squash merge
takes the title alone, so the merge publishes nothing it adds.

## Where the list comes from

The private-names Environment holds PRIVATE_NAME_TERMS, and its branch policy admits main alone,
so no workflow file but main's can read it. `deployment: false` reads the Environment's secrets
and creates no deployment, so a pull request's timeline shows none. An Environment a job names
that does not exist yet GitHub creates on first use, with no branch policy and no secret, and the
job then reads the repository secret of the same name while one exists. So the Environments,
their policies and their secrets come first, and the repository secrets are deleted last, once
main's runs read the Environment copies.

## The four steps, and why the head's files are only read

1. main's commit at trusted/ (the event's `GITHUB_SHA`), whose two scripts run;
2. the head at candidate/, with no credential left in its git config;
3. trusted/'s check-private-names.sh over candidate/ (PRIVATE_NAME_SCAN_ROOT), which lists the
   head's files with git and reads them with grep;
4. trusted/'s check-pr-text.sh over the pull request's text, which it reads through GitHub's API
   and a bare clone of its own, and runs trusted/'s check-private-names.sh over.

No step runs a file of candidate/, installs a dependency or uses an action but actions/checkout.
