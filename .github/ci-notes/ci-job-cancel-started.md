# Notes for the cancel-started job

Derivations of `.github/workflows/ci.yaml#cancel-started`.
A value's own arithmetic stays beside the value.

[Source context for “The router: every check a pull request or the merge queue runs” copied from ci.md](ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs)
[Source context for “The jobs outside ci-ok's accounting” copied from ci.md](ci.md#the-jobs-outside-ci-oks-accounting)
[Source context for “The merge queue's cancel act. Main's queue builds each group on top” copied from ci.md](ci.md#the-merge-queues-cancel-act-mains-queue-builds-each-group-on-top)
[Source context for “Notes for the CI router” copied from ci.md](ci.md#notes-for-the-ci-router)

## The router: every check a pull request or the merge queue runs

Job: `cancel-started`
Jobs started: 1, on a merge group
Runner: arm64
What it does: #the-merge-queues-cancel-act-mains-queue-builds-each-group-on-top

## The jobs outside ci-ok's accounting

`cancel-started` exists
only to stop a merge-group run the queue has already thrown away, so it runs only on
`merge_group`, holds `actions: write`, runs no dependency code, reports no result to ci-ok
and is no job any verdict waits for.

## The merge queue's cancel act. Main's queue builds each group on top

`cancel-started` runs at the start of every merge-group run, with no `needs:` so that it
starts at once, and it has one act: it cancels the groups of the same pull request the
queue has replaced, which test a tree that will not land. Its own queue branch names that
pull request (`gh-readonly-queue/<base>/pr-<n>-<parent sha>`), and
.github/scripts/merge-group-cancels.sh decides from it and the run list which runs those
are: the script makes no GitHub call and prints one `cancel <run id>` line per run to
force-cancel, in the order to act on them; its header says what it reads and why.

Each cancel is `POST /repos/{owner}/{repo}/actions/runs/{id}/force-cancel`, acted on in that
order. A force-cancel bypasses `if: always()` — the step of a running job is left skipped,
not run, measured on a probe run of this repository — so a force-cancelled run posts no
ci-ok, and its ci-ok job, which waits for every job of the run, is left unstarted or
cancelled rather than concluding one. That is what this act wants: a failing ci-ok on a
group the queue still holds could
take an innocent pull request out of the queue.

The job follows these rules:
  * it runs only on `merge_group` and only on attempt 1
    (.github/ci-notes/ci-job-ci-ok.md#why-a-re-run-attempt-of-a-merge-group-run-is-refused-in-a-step
    says why a re-run attempt does nothing);
  * `permissions:` is `actions: write` and nothing else. `gh run list` and the force-cancel
    need it (a scope granted `write` grants its read); the checkout needs no
    `contents: read`, because this repository is public and GitHub serves a public
    repository's git data to any valid token — measured here with `git ls-remote` over https
    against a public repository the token holds no grant on at all, which succeeded;
  * it carries no ci-ok-report step and reports nothing to ci-ok, so its id is in
    CI_OK_EXEMPT in this file's env, outside ci-ok's accounting;
  * it runs this repository's own .github/scripts/cancel-started-act.sh, and the
    merge-group-cancels.sh that script runs, out of the run's own checkout and nothing else:
    no bun, no go, no node, no installed dependency, no npm or
    bunx tool. A merge-group run checks out the queued tree, so the script it runs is the
    queued change's copy, which that change's review has read;
  * its step's token is ${{ github.token }}, and its time limit is short: the act is a
    handful of API calls.

A force-cancel that fails leaves a warning rather than a red job: the run it names may have
completed between the list and the call, and an act that reclaims nothing is no failure of
the run it runs in.

The act reads its run list through .github/scripts/gh-read.sh's gh_read, three attempts, so a
refusal GitHub lifts by itself is read again: merge-group run 45467602844 (pull request #5331's
second group) went red whole when that list answered HTTP 500 once, in job 138706588845. A list
still refused after the three attempts fails the job as before. That is the whole of the
protection, on purpose: from 2026-11-24T22:00Z to 2026-11-27, 1,212 merge-group runs ran, 90
failed, and cancel-started succeeded in all 90, so the act's refusals are not told apart by
status.

## What the cancel-started job checks out

The job reads nothing of the tree but .github/scripts/cancel-started-act.sh and the
merge-group-cancels.sh it runs, so the .github cone is the whole checkout it needs.
