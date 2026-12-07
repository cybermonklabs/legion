# Notes for the priority-conflicts job

Derivations of `.github/workflows/ci.yaml#priority-conflicts`.
A value's own arithmetic stays beside the value.

[Source context for “The router: every check a pull request or the merge queue runs” copied from ci.md](ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs)

## The router: every check a pull request or the merge queue runs

Job: `priority-conflicts`
Jobs started: 1
Runner: arm64
What it does: #why-a-change-that-conflicts-with-a-priority-pull-request-fails

## Why a change that conflicts with a priority pull request fails

A pull request labelled `priority` merges first. No other change may land ahead of it a conflict
with it, which would leave the priority pull request, once approved or queued, to resolve a
conflict it did not make. The priority-conflicts job runs .github/scripts/priority-conflicts.sh on
every pull request that is not a draft and on every merge group, and no output of changes gates it, so
ci-ok fails with it and the check is required without a change to main's ruleset. A person
asked for exactly that: a blocking check that holds every other change to the priority pull
requests all the time. The script's header says what it reads, what counts as a change's
conflict, and why a read it could not make fails the check rather than pass it.

The label is read live on every run, through GraphQL, a page of 100 at a time, and the check makes
no Dispatch call: whoever keeps the label in step with the priorities moves it on the pull
requests, and the next run reads it. Only a priority pull request that is approved or in the merge
queue is held against other changes: one still in review may change much before it lands, and
holding every other pull request to a head that may not merge would block work for nothing. A
change whose every pull request is labelled `priority` is not held to the others; a priority pull
request in a merge group with other pull requests is judged with them. In a merge group the change
is every squash commit from main's commit under the group to its head
(.github/ci-notes/ci.md#the-commit-a-change-is-measured-against), which .github/scripts/merge-group-entries.sh lists:
the group's own pull request and each entry ahead of it, which the queue lands with the group. So
a group behind an entry that conflicts with a priority pull request fails too, and a priority
pull request that is itself an entry of that range is passed over as one of the change's own,
since it lands with the group. Where the group conflicts with a priority pull request, the script
judges each commit of the range on the commit before it, and the failure names the pull requests
whose own commits add the conflict, each to merge main. A priority entry is never one of them:
priority pull requests are not held to each other, so a conflict that only a priority entry's
commit adds, such as an entry ahead that conflicts with another approved priority pull request,
fails neither that entry's group nor the groups behind it. Where no one commit adds the conflict
alone, the failure names every pull request of the group that is not labelled `priority`.

A priority pull request that has fallen behind main does not fail every other change in the
conflicts it already has with main. The plain merge of a change with such a head carries every one
of those conflicts, and on 2026-11-26 the one approved priority pull request, #4156, conflicted
with main in 304 files, so a check of the plain merge would have failed every pull request of the
repository. Where the plain merge conflicts, the script merges the change's base with the
priority pull request too and counts only the conflicts the change's merge adds to that one: a
new conflict anywhere, inside a file the priority pull request already conflicts on or not, fails
the check, and one the base's merge holds alike does not. The script's header says how it tells
them apart.

Both events, because they answer two questions. On a pull request the check tells the author at
once, at the push, and judges the change as the queue will land it, one squash commit on its
base, so a pull request a priority pull request is stacked on gets the verdict its merge group
will get. The merge group is the gate: a pull request that passed before a priority pull
request was approved is checked again when it is queued, against the priority pull requests
approved or queued then, and the ci-ok-report step posts the failing ci-ok as soon as the job
fails at the front of the queue. A failure names the priority pull request, its title and the
files, and the remedy: wait for it to merge, then merge main and resolve the conflict.

What it costs: one ubuntu-24.04-arm job on every pull request push and every merge group, which
is a standard runner of a public repository and bills nothing. Its timeout is 10 minutes; it
fetches only when a priority pull request other than the event's own is approved or queued, and
the script's header counts the git merge-tree runs it makes for each.

## What the priority-conflicts job's scopes are for

`pull-requests: read` is the script's one read: the open pull requests labelled priority,
through GitHub's GraphQL API. `contents: read`, `actions: read` and `checks: write` are the
ci-ok-report step's, the step every job ci-ok judges ends with. The script's fetch needs no
token: this repository is public, and the script fetches it anonymously, as the ci-ok job's hold
step reads the queue's refs.

priority-conflicts runs on arm64 for the reason .github/ci-notes/ci.md#why-a-job-runs-on-arm64-when-nothing-it-runs-depends-on-the-architecture gives: git, jq and gh are all it runs.
