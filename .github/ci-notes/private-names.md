# Notes for the private-name workflow

The derivations of `.github/workflows/private-names.yaml`, which points into this file.
Each `# why:` line of that workflow names the section below that holds the derivation its trigger, its concurrency, its job or its steps rest on.
In the text below, "this workflow" and "here" refer to that file.

## What this workflow checks, and why only it holds the list

A pull request's head and its text (title, body, branch name, commit messages, issue comments, reviews
and review comments) name no private deployment repository, company, internal host or term of
the deployment's own list (.github/scripts/check-private-names.sh's four rules,
and check-pr-text.sh over the text).

The term list, PRIVATE_NAME_TERMS, is a secret, and a pull request could print any secret a job it can change reads.
On `pull_request`, `pull_request_review` and `merge_group` GitHub runs the pull request's own workflow files, and a push or a dispatched run of any branch runs that branch's, so no job a pull request can change holds a secret, and every other job reads one only from a GitHub Environment that admits main alone.
ci.yaml's private-names job, the graph-selected Bazel tests that run the check (over the tree, the built site, and the packed Claude Code plugin's dist/ and legion/, less the community skills it bundles), docs-site.yaml's build job, both pr-title jobs and ci-proof-reader.yaml's read job (through `ci-test-results proof`, over a window reading's printed lines before it publishes them) run the check public-only (PRIVATE_NAME_PUBLIC_ONLY=yes):
the rules the script spells, on every event, with no list.
Such a run's stdout says, beside its verdict, that the list was not checked, names the jobs that check it and what each reads (this workflow, the head and text of a same-repository pull request; docs-pages.yaml's site_names job, the built site; the names jobs of the release workflows, each release's changelog entries and, in pi_envoy_names and pi_legion_names, the whole packed pi-envoy and pi-legion packages and, in claude_envoy_names, the packed Claude Code plugin's dist/ and legion/, less the community skills it bundles, and the whole packed Codex plugin) and gives the command that checks it by hand with public-only off, `agent-secrets PRIVATE_NAME_TERMS -- env PRIVATE_NAME_PUBLIC_ONLY=no .github/scripts/check-private-names.sh [path...]`: a public-only pass is no pass of the list.

This workflow is where the list meets a pull request.
GitHub takes its file, and every file it runs, from main: the trigger is `pull_request_target`.
The pull request's head is checked out beside them and read as data alone.

## Why pull_request_target, and these types

`pull_request_target` runs the workflow file of the default branch whatever the pull request changes and whatever its base branch, with `GITHUB_REF` the default branch and `GITHUB_SHA` that branch's newest commit (GitHub's changelog of 2025-11-07, "Actions pull_request_target and environment branch protections changes").
So a pull request that edits this file, or that targets a branch other than main, runs main's copy of it, and the private-names Environment, which admits main alone, admits the run.

The types are the ones on which the head or the text can change:
`opened`, `synchronize`, `reopened`, `ready_for_review` (ci.yaml's four) and `edited` (pr-title.yaml's one).
A draft is checked too: the run is seconds long.
No `branches` filter narrows the bases: a pull request into another branch shows its head and text as publicly as one into main, and a later pull request into main reads its own text, not that one's.
Rule 9 of .github/scripts/check-workflow-files.sh refuses a base filter on this trigger.

From 2026-12-02 GitHub blocks `pull_request_target` in a public repository unless an Actions event policy allows it (GitHub's changelog of 2026-11-02, "pull_request_target blocked by default December 2").
A repository policy that targets this file alone and allows that one event lets it run.
Without one, each run fails at its start with an annotation, no job runs, and the head gets no `private-names` check run.
That stops a merge only once main's ruleset requires `private-names` (the next section but one);
until then a run that does not start, for that or any other reason (a disabled workflow, a changed policy), lets the pull request merge unchecked.

## What a newer event cancels

No run of this workflow cancels a run of it that is in progress:
the job reports `private-names`, which main's ruleset is to require, and a cancelled check run of a required name is no pass (pr-title.yaml's concurrency comment holds the measurement).
A run here is seconds long, so letting two finish costs a runner for those seconds.
A run that has not started is GitHub's to drop: of the runs waiting on the group's running one it keeps the newest pending and cancels the one before it.
The newer run checks the head its own event names, and the text as it now is against the list.
An `edited` event that names none of the title, the body and the base starts no job, and its run takes a group of its own, `private-names-<number>-none`, so it never takes the pending place of a run that scans.
Every other run's group is `private-names-<number>`: the one event family carries the pull request, so its number is the key.

## Why the job has a check name of its own, and skips a fork's pull request

The job's check run is named `private-names`, and rule 9 of .github/scripts/check-workflow-files.sh refuses every other job that can carry that name, plainly or as a literal of its name expression, but ci.yaml's merge-group job (a job of a workflow that runs only when another calls it posts its check under the caller job's name, so it carries none), and that check fails a pull request's ci-ok and its `workflow-files` check (.github/workflows/workflow-files.yaml), and a merge group's ci-ok.
The rule holds in a pull request that leaves rule 9 as main has it:
a pull request runs its own copy of the rule, and a name built another way (a `format()` call, a matrix value) is not read, so the review of a pull request's workflow files holds back a hostile one.
ci.yaml's job of that name runs on every attempt of a merge group (so a re-run clears a scan an infrastructure failure cut), on the daily run as `private-names (schedule)`, and on the first attempt of the merge bot's push of its own branch as `private-names`, where a failure ends the run failed and so turns the staging red, as the queue's merge group run would.
ci-ok needs it, so on those runs ci-ok posts only once the scan has ended; `ci-ok` fails wherever that public scan ran and failed, and on the merge bot's push ci-ok also fails unless the scan ran and succeeded, since the bot reads ci-ok alone.
On every other run GitHub skips it and its check run carries its name expression's text.
Rule 9 reads that three-arm name beside the job's `if:` of its three conditions, and workflow_paths.py holds both (rule 13).
So once main's ruleset requires `private-names`, a term this job finds holds the pull request out of the merge queue, and so does a run that never starts, since the required check is then missing rather than passed by another workflow's row.
Under the name `pr-title`, which ci.yaml's and pr-title.yaml's public-only jobs also report, a run that never started would leave only their passing rows (docs/solutions/github/a-head-is-green-by-the-newest-run-of-each-check-name-workflow-and-event-INFRA-256.md).
Until the ruleset requires the name, a failed run here is a red check that blocks nothing.

The same rule holds back every open pull request whose head saw none of this workflow's events since it merged:
such a head has no `private-names` row, and a required check with no row never passes. .github/scripts/private-names-sweep.sh, run with --dry-run before the ruleset requires the name and without it right after, lists the open pull requests into main whose ready, same-repository head carries no `private-names` check run and edits each body once (an HTML comment appended, or removed where the body ends with it).
That `edited` event runs this workflow and pr-title.yaml, not ci.yaml, so no suite runs again and no pull request leaves the queue.
It passes over a pull request on a `legion/<KEY>` branch, the one a Legion daemon tracks, until it is approved:
a new check run there wakes or messages that issue's Legion roles, and such a pull request takes the check at the push or edit that answers its review.
An approved one is edited all the same: main keeps an approval across pushes (`dismiss_stale_reviews_on_push` is false), and nothing else would start the check on its head before the merge.
A tracked pull request approved after the sweep with no push since this workflow merged takes the check from a second run of the sweep, so the sweep is run again until its `--dry-run` would edit none.
Its header says what it reads and when it stops.

A fork's pull request is skipped, by the same-event id pair (docs/solutions/github/a-same-event-id-pair-answers-is-this-a-fork-and-needs-a-partner-clause-pr2734.md):
actions/checkout refuses a fork's head under `pull_request_target`, and the job's verdict would let a fork's author probe the list one guess at a time.
The job's `if:` also skips an `edited` event that names none of the title, the body and the base (What is checked when).
The name is an expression whose condition is the job's whole `if:`, word for word, as rule 9 requires, so a skipped run posts the expression's text, not `private-names`, and a fork's head carries no `private-names` check from this workflow.
Once the ruleset requires the name, a fork's pull request therefore waits out of the queue until its branch is taken into this repository, unless a job of its own workflow files carries the name:
rule 9 refuses that in its ci-ok while the pull request leaves the rule as main has it, and the review of its workflow files holds back one that does not.
Until the ruleset requires the name, a fork's change gets the public rules alone before it merges (its own pull-request jobs and the merge group's), and no term of the list is checked against it.

## What is checked when

The head's files are checked at each run that starts: at each of the types above, but an `edited` event that names none of the title, the body and the base, which starts no job, since it brings no new head, no text and no new base.
The pull request's title, body, branch name, commit messages, issue comments, reviews and review comments are checked with the title rule and the four rules at `opened`, `synchronize`, `reopened` and `ready_for_review`, and on `edited` as the edit decides.
GitHub's `edited` payload names each field the edit changed under `changes`: the title, the body and the base, several at once.
An edit that changes the title or the body and not the base runs check-pr-text.sh list-only where the conditions below hold (PR_TEXT_LIST_ONLY=yes, which runs check-private-names.sh with PRIVATE_NAME_RULES=terms): the fourth rule over the same text, and neither the title rule nor the first three rules.
pr-title.yaml's job runs on every such edit too, for every base, applies those rules public-only and posts `pr-title`, so on a list-only edit each rule of the text check runs once.
That job runs the copies of pr-title.yaml, check-pr-text.sh, check-private-names.sh and gh-read.sh in the pull request's merge commit, and only when GitHub starts a `pull_request` run for the edit.
So the step "Choose the rules the text step applies to this edit" (.github/scripts/private-names-text-rules.sh, from trusted/) makes such an edit list-only only where both hold.
First, the pull request's base is main, the event's default branch, and the pull request changes none of the four against its merge base with main: each path's git tree entry, its mode and its blob, is the same at the head as at the merge base, which GitHub's compare of main's commit with the head names; a symlink, a changed mode and a deleted file each count as a change, and a symlink is never followed.
For a pull request into another branch, a `legion/<KEY>` join branch say, the merge commit takes its copies from that branch and the head together, and the comparison with main does not establish which copies those are: the branch's can be older than main's, and a head cut from a newer main can bring newer ones, so the comparison vouches for the companion's copies only when the base is main.
A pull request into main whose head is behind main and changes none of the four keeps the list-only mode, since its merge commit takes main's copy of each.
Second, GitHub runs its `pull_request` workflows for the edit: the pull request's mergeable state, read then, is MERGEABLE (GitHub makes no merge commit for a conflict, and runs no `pull_request` workflow without one), and the head commit's message holds no skip annotation.
Otherwise, a read or a fetch that fails included, the step names why (the base, the first changed path, the mergeable state or the annotation), and the text step applies the title rule and the four rules from main's copy: so a pull request that weakens the check still meets main's public rules on its edits, and an edit GitHub gives no `pull_request` run gets its one run of them here.
An edit that changes the base, with the title or the body or alone, runs the text step whole, the title rule and the four rules, from main's copy, as the other types do: the edit moves the base, and the comparison with main establishes the companion's copies only when the base is main.
A list-only run with no list fails with exit 2, whatever its event, so it never passes over a list it did not read.
Each text step whose rules ran prints one `PR_TEXT_RECEIPT` line once the check has run, which check-pr-text.sh's header spells: its mode, the rules it applied, the pull request, the event's head and the pull request's `updated_at` from the answer it read the text from, with no text and no hash, so a reading of the runs can tell which edits each covered.
The rules are read from what ran: a run with the list that read no term reports `no-list` and no rule 4, and a run whose check did not reach its verdict (a refusal with exit 2, a signal, a script that did not start, a failure partway) prints no receipt, since it applied no rule as a whole.
A report the script cannot read or print, or a receipt it cannot build or write, prints no receipt and ends the run with exit 2, or with the signal's status where a write ends the script by a signal (a closed pipe).

An issue comment, review or review comment posted after the last of those events is not checked against the list before the merge:
`pull_request_target` does not run on a comment or a review, and ci.yaml's merge-group pr-title is public-only.
Such text is public from the moment it is posted, and the squash merge takes the title alone, so the merge publishes nothing it adds.

## Where the list comes from

The private-names Environment holds PRIVATE_NAME_TERMS, and its branch policy admits main alone, so no workflow file but main's can read it.
`deployment: false` reads the Environment's secrets and creates no deployment, so a pull request's timeline shows none.
An Environment a job names that does not exist yet GitHub creates on first use, with no branch policy and no secret, and the job then reads the repository secret of the same name while one exists.
So the Environments, their policies and their secrets come first, and the repository secrets are deleted last, once main's runs read the Environment copies.

## The five steps, and why the head's files are only read

1. main's commit at trusted/ (the event's `GITHUB_SHA`);

2. the head at candidate/, with no credential left in its git config;

3. trusted/'s check-private-names.sh over candidate/ (PRIVATE_NAME_SCAN_ROOT), which lists the
   head's files with git and reads them with grep;

4. on an edit of the title or the body, trusted/'s private-names-text-rules.sh, which reads the
   tree entries of the text check's four files at candidate/'s head and at the merge base, which
   it fetches with no blobs into a repository of its own, and two answers of GitHub's API
   (What is checked when);

5. trusted/'s check-pr-text.sh over the pull request's text, which it reads through GitHub's API
   and a bare clone of its own, and runs trusted/'s check-private-names.sh over, with the rules
   the event decides (What is checked when).

No step runs a file of candidate/, installs a dependency or uses an action but actions/checkout.
