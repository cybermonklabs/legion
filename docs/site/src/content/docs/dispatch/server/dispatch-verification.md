---
title: Dispatch verification
---

## Repository settings

`DISPATCH_VERIFICATION_REPOS` names the repositories where Dispatch is to write its own check run, `Dispatch verification`, as the GitHub App that `DISPATCH_APP_ID` names.
This release reads and checks the setting at startup, but no part of Dispatch writes the check yet: its writer comes in a later release, and until then an entry changes only what startup accepts.
It is a comma-separated list of `owner/name=PROJECT` entries, such as `example/widgets=ACME`.
Each repository must also be in `DISPATCH_MERGE_WINDOW_REPOS`; Dispatch compares the names without regard to case and keeps the first entry of a repository named more than once.
`PROJECT` is the Dispatch project key that owns the repository's pull requests that no issue owns.
An unset or blank list names no repository.
An empty entry, an entry with no project, an invalid repository name or project key, or a repository outside the window refuses startup, naming the setting and the entry.
While `DISPATCH_MERGE_WINDOW_REPOS` is itself refused, Dispatch still checks each entry's form and withholds only the rule that its repository is in the window.

The Dispatch component renders this setting from its `verificationRepos` input.
An entry does not change the merge window's approval settings.

## Checks that prove no check

A Verification check's `ci_check` never names a check that Dispatch's or Legion's own processes post: `Dispatch verification`, `Legion verification`, `legion-verdict`, `Legion merge order`, `merge-window` or `merge-bot`, whichever App posted the run.
Each is a merge or approval decision, not CI evidence.
Every API write that would introduce such a `ci_check` is refused with `400 INVALID_CI_CHECK`, and settlement removes one from a browser's write with a `block.invalid` event.
A repository's `.dispatch/ci-checks.yaml` may not name one either, as a mapped name, an `apps` name or a `workflows` name.
The merge window counts a commit status of one of those names in none of its check lists: only the check's run counts.
A gap in commit statuses hides none of the check's runs, whatever context caused it and also where it holds the head as a whole; a status of one of those names made before the CI lane's latest activation holds only its own context, never its head as a whole ([CI backfill](/legion/dispatch/server/ci-backfill/), which also says how a hold that an earlier release wrote is cleared).
A stored view can still leave a check unread by a gap that an earlier release read otherwise; once in each Dispatch process, the merge window's repair takes each stored view of an open head that leaves a check unread again from the CI record, and a pass that cannot decode a stored view, whose read of the CI record fails, or whose write newer evidence made stale leaves that repository to the next pass.
