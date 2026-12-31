---
title: Dispatch verification
---

## Repository settings

`DISPATCH_VERIFICATION_REPOS` names the repositories where Dispatch is to write its own check run, `Dispatch verification`, as the GitHub App that `DISPATCH_APP_ID` names.
Dispatch reads and checks the setting at startup, and no part of Dispatch writes that check: an entry changes only what startup accepts.
It is a comma-separated list of `owner/name=PROJECT` entries, such as `example/widgets=ACME`.
Each repository must also be in `DISPATCH_MERGE_WINDOW_REPOS`; Dispatch compares the names without regard to case and keeps the first entry of a repository named more than once.
`PROJECT` is the Dispatch project key that owns the repository's pull requests that no issue owns.
An unset or blank list names no repository.
An empty entry, an entry with no project, an invalid repository name or project key, or a repository outside the window refuses startup, naming the setting and the entry.
While `DISPATCH_MERGE_WINDOW_REPOS` is itself refused, Dispatch still checks each entry's form and withholds only the rule that its repository is in the window.

The Dispatch component renders this setting from its `verificationRepos` input.
An entry does not change the merge window's approval settings.

## The App that posts the check

`ENVOY_VERIFICATION_APP_ID` names the GitHub Apps that post `Dispatch verification`, as numeric App ids separated by commas, such as both Apps of a cutover.
The listener and Dispatch both read it: the listener logs at startup whether it is set, and Dispatch logs the Apps when it is set and its CI reconcile starts.
The listener marks each run of that name that one of these Apps posted, and logs `dispatch verification run marked` with the head and the run id.
Dispatch's CI reconcile marks such a run when it records the run first.
A marked run stays in a settlement's `check_runs` with its conclusion, and stays out of the settled CI snapshot, every summary group and `failing_checks`: it never reddens or passes a head's settlement, so the check is never CI evidence.
A queued or in-progress marked run holds no settlement by itself; but where Dispatch answers verify requests, its answer waits while the check suite of the App that posted the run has not completed, as it waits for any App's unfinished check suite.
Each listed App's newest marked run also stays in `check_runs_by_app`, so a ruleset that still pins either App of a cutover finds that App's run.
A marked run that completes, or whose conclusion changes, re-arms a settled head, as the merge window's run does, so a merger that waits on the head wakes.
A new completed conclusion of a listed App's run in `check_runs_by_app` re-arms the head too.
The listener and the reconcile drop a run of that name from any other App: the record keeps only its id under its GitHub Actions suite, so the suite still counts it, and the listener logs `dispatch verification run of another app dropped` once the record's write succeeds.
The listener's `envoy.webhook` line for such a run has the observation `dropped`.
Unset or blank, nothing is marked or dropped, and a run of that name counts as any other run.
A malformed entry refuses startup, naming the setting and the entry.
The Dispatch component renders the setting from its `verificationAppIds` input.

## Checks that prove no check

A Verification check's `ci_check` never names a check that Dispatch's or Legion's own processes post: `Dispatch verification`, `Legion verification`, `legion-verdict`, `Legion merge order`, `merge-window` or `merge-bot`, whichever App posted the run.
Each is a merge or approval decision, not CI evidence.
No run of one of them proves a Verification check: the CI selection that the results routes, the check settler and the merge bot's gate share leaves each out, and a waiting review's head stays unread while its record holds only such runs and statuses.
The issue page's checks chip judges none of them either, and reads `none` for a head with no other run.
Every API write that would introduce such a `ci_check` is refused with `400 INVALID_CI_CHECK`, and settlement removes one from a browser's write with a `block.invalid` event.
No CI run proves a check that an earlier build stored with such a `ci_check`.
A repository's `.dispatch/ci-checks.yaml` may not name one either, as a mapped name, an `apps` name or a `workflows` name.
A stored version of the map that names one fails each read of that repository's map, and of no other repository's: the checks it would prove read as unread, naming the failure, and an agent's result write that needs the map fails.
The merge window counts a commit status of one of those names in none of its check lists: only the check's run counts.
A gap in the commit statuses of one of those names hides none of that check's runs, since the window reads no status of it.
That holds only in a view that the store accepts (`ci_window_evidence_current`): the store refuses a head's whole view while, for example, a receipt of the head has no stored copy.
In a view that an older build stored, which may hold such a name decided by its status, the window decides each of those names from its runs alone when it reads the view; a name that a gap left unread stays unread.
A hold of the head as a whole hides every name, a status made before the CI lane's latest activation its cause or not: such a status proves no check, but its time proves that the head is older than the activation, so a delivery of any run of it may have been lost ([CI backfill](/legion/dispatch/server/ci-backfill/)).
