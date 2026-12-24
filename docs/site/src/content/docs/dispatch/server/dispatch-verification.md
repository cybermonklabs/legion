---
title: Dispatch verification
---

## Repository settings

`DISPATCH_VERIFICATION_REPOS` is a comma-separated list of `owner/name=PROJECT` entries, such as `example/widgets=ACME`.
Each repository must also be in `DISPATCH_MERGE_WINDOW_REPOS`.
Dispatch compares repository names without regard to case and keeps the first entry for a repository named more than once.
An unset or blank list enables no repository.
An empty entry, invalid repository or project key, or repository outside the window refuses startup.

The Dispatch component renders this setting from its `verificationRepos` input.
`Dispatch verification` uses the GitHub App named by `DISPATCH_APP_ID`.
Configuring an entry does not change the merge window's approval settings.

## GitHub App settings

Set `ENVOY_VERIFICATION_APP_ID` to the same comma-separated list of GitHub App IDs on the listener and on Dispatch.
For Dispatch, the component renders this setting from `verificationAppIds`.
Use both App IDs during an App change.
The record keeps each App's newest run, so a branch rule can still read the old App's result after the new App posts its run.
When two records of the same head report that run, the window orders dated copies by GitHub time.
At an equal GitHub completion time, a completed non-pass wins even if a recorder saw the pass later.
An undated success cannot satisfy the pinned check, and an undated non-pass keeps it from passing until a newer result from its record replaces it.
Within one record, an undated failure of Dispatch verification can replace a dated pass for the same run, even if the run is unmarked.
An undated pass cannot replace a dated result.

With the list set, the listener marks `Dispatch verification` runs from those Apps as Dispatch's own check.
Dispatch applies the same rule when it recovers a run from GitHub.
Both ignore runs of that name from unlisted Apps, including runs stored while the list was unset.
When the list is unset or blank, both include every finished run of that name in the ordinary continuous integration (CI) groups, including runs already marked in the record.
Every write of the same `CheckRunID` preserves its stored mark, including an absent mark.
At startup, the listener republishes affected settled heads when the App list changes from unset to set or from set to unset.
While the list remains set, changing its App IDs affects the next settlement the listener publishes for that head.
The merge window and merge bot use Dispatch's current App list when they read the head, without waiting for that settlement.
A later unmarked completion recorded under another spelling of the repository can also replace the marked result for the pinned App.
Replacing an excluded run with a marked one does not invalidate an already verified snapshot.
An unfinished run with a stored mark stays outside the CI groups and does not hold settlement, even with the list unset.
When a stored marked run finishes, changes its terminal conclusion, or receives a later GitHub completion time, its record can move to a newer generation without changing the snapshot.
This lets the window use the updated result even if it already read an earlier result for that run.
If a settlement claim already stands, the listener lets it publish first and then publishes again at the newer generation without another verification request.
If a marked run changes from a non-pass to a pass during that claim, readers keep its previous result and ordering time until the record advances.
An update that only adds a GitHub time to the same conclusion is still visible.

With the list set, a marked run stays in `check_runs` with its conclusion but does not appear in any CI group.
It cannot hold or fail CI settlement.
A new completed run or an update to a completed run's conclusion or GitHub completion time causes the listener to publish another settlement.
If the head was already settled with a verified snapshot and that snapshot did not change, this does not require another verification request.

The Legion daemon reads the marked run's own conclusion for merge readiness, not as a CI failure or cancellation.
A new conclusion can wake the merger even when GitHub keeps the same run ID.

Upgrade Dispatch before the listener, or keep the verification writers disabled until Dispatch is upgraded.
The new listener refuses a same-time pass after a non-pass, and the new Dispatch publisher sends a later completion time when it corrects a result.

The daemon stores `inNoGroup` and `conclusionGeneration` with the run in its pull request records and in `pull_request_settled_heads`.
To roll back verification, disable the writer entries and unset `ENVOY_VERIFICATION_APP_ID` on both the listener and Dispatch.
Let the listener republish affected heads with their finished verification runs in the ordinary CI groups.
After the first `Dispatch verification` run is marked, keep the Legion daemon at this release or a later release that includes this change, even after you unset the App list.

A released merger eligible for the idle backstop defaults to 60 minutes.
A merger in a declared wait instead recovers when its own timer expires, which can be up to 24 hours away.

## Verification documents

A Verification check cannot use `Dispatch verification`, `Legion verification`, `legion-verdict`, `Legion merge order`, `merge-window` or `merge-bot` as its `ci_check`.
These are merge or approval decisions, not CI evidence.
Dispatch refuses a document write that would make a check wait for the decision it gates.
