# Notes for the private-name workflow

The derivations of `.github/workflows/private-names.yaml`, which points into this file. Each
`# why:` line of that workflow names the section below that holds the derivation its trigger,
its concurrency, its job or its steps rest on. In the text below, "this workflow" and "here"
refer to that file.

## What this workflow checks, and why only it holds the list

A pull request's head and its text (title, body, branch name, commits, issue comments, reviews
and review comments) name no private deployment repository, company, internal host, tailnet
host, term of the deployment's own list or issue key of its projects
(.github/scripts/check-private-names.sh's six rules, and check-pr-text.sh over the text).

The term list, PRIVATE_NAME_TERMS, is a secret, and a pull request could print any secret a job
it can change reads. On `pull_request`, `pull_request_review` and `merge_group` GitHub runs the
pull request's own workflow files, and a push or a dispatched run of any branch runs that
branch's, so every such job of this repository holds no secret
(.github/scripts/check-workflow-secrets.py refuses one that names any but GITHUB_TOKEN). The jobs
that ran the check with the list there before (ci-job-lint.yaml's, docs-site.yaml's and
ci-job-claude-envoy.yaml's private-names jobs, and both pr-title jobs) now run it public-only
(PRIVATE_NAME_PUBLIC_ONLY=yes): the rules the script spells, on every event, with no list.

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

From 2026-12-02 GitHub blocks `pull_request_target` in a public repository unless an Actions
event policy allows it (GitHub's changelog of 2026-11-02, "pull_request_target blocked by default
December 2"). A repository policy that targets this file alone and allows that one event lets it
run; without one, each run fails at its start with an annotation and checks nothing.

## What a newer event cancels

Nothing. The job reports `pr-title`, a check main's ruleset requires, and a cancelled check run of
a required name is no pass (pr-title.yaml's concurrency comment holds the measurement). A run
here is seconds long and reads the head and the text as they are when it runs, so letting two
finish costs a runner for those seconds. The one event family carries the pull request, so its
number is the whole key.

## Why the job is named for pr-title, and skips a fork's pull request

The job's check run is named `pr-title`, which main's ruleset requires. GitHub keeps the newest
run of each check name, workflow and event on a head, and a failed one of any event blocks the
merge
(docs/solutions/github/a-head-is-green-by-the-newest-run-of-each-check-name-workflow-and-event-INFRA-256.md),
so a term this job finds holds the pull request out of the merge queue, as a term the lint job's
private-names check found did before. A merge group carries no `pull_request_target` run: ci.yaml's pr-title job
reports the group's `pr-title`, public-only, over a head this job has already checked.

A fork's pull request is skipped, by the same-event id pair
(docs/solutions/github/a-same-event-id-pair-answers-is-this-a-fork-and-needs-a-partner-clause-pr2734.md):
actions/checkout refuses a fork's head under `pull_request_target`, and the job's verdict would let
a fork's author probe the list one guess at a time. The name is an expression whose condition is
the job's `if:`, so a skipped run posts the expression's text, not `pr-title`
(.github/scripts/check-workflow-files.sh, rule 9). A fork's change reaches the merge queue only
once a maintainer takes the branch into this repository, where this job runs.

## Where the list comes from

The private-names Environment holds PRIVATE_NAME_TERMS, and its branch policy admits main alone,
so no workflow file but main's can read it. `deployment: false` reads the Environment's secrets
and creates no deployment, so a pull request's timeline shows none. The repository settings that
create the Environment and its policy are listed in dispatch://INFRA-6739's plan.

## The four steps, and why the head's files are only read

1. main's commit at trusted/ (the event's `GITHUB_SHA`), whose two scripts run;
2. the head at candidate/, with no credential left in its git config;
3. trusted/'s check-private-names.sh over candidate/ (PRIVATE_NAME_SCAN_ROOT), which lists the
   head's files with git and reads them with grep;
4. trusted/'s check-pr-text.sh over the pull request's text, which it reads through GitHub's API
   and a bare clone of its own, and runs trusted/'s check-private-names.sh over.

No step runs a file of candidate/, installs a dependency or uses an action but actions/checkout.
.github/scripts/check-workflow-secrets.py holds this job to that shape, step by step (its
trusted_scanner), so a change that would run the head's code, or read the list in another job,
is refused before it can merge.
