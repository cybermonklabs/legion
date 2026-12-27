---
title: Closing stale pull requests
---
## Closing stale pull requests

Set `DISPATCH_CLOSE_PULL_REQUESTS=on` to let the delivery reconcile close stale pull requests after refreshing their heads, whether or not delivery settings are saved.
Unset leaves the close step off, and any other set value, including an empty one, refuses startup.
Leave it unset on test, development and load-run servers that use real GitHub App credentials with their own database.
Dispatch logs whether the step is enabled at startup.

The step considers open pull requests that Dispatch attributes to an issue and whose head branch is in the same repository as the base.
It does not write to locked conversations or archived repositories.
It closes a pull request of a `done` issue, or an issue in `backlog` for at least an hour, unless the issue has an unfinished Legion phase.
If no event records the move to `backlog`, the hour starts at the issue's last update (`issues.updated_at`).
The status of a parent issue does not make a pull request eligible.
For other statuses, the issue must advance a live priority, its own or inherited, and the pull request's GitHub update time must be more than seven days old.
An active Legion phase or an admission entry of the issue or its nearest ancestor labelled `legion` keeps the pull request open, as does a live or unresponsive session's claim on the issue.
Without an Envoy client the step skips idle priority closes; if the listener cannot answer a session lookup, it skips the remaining idle priority closes in that pass.

The step tries unfinished attempts with no refusal, then new `done` and `backlog` entries before new idle priority entries, newest entry first within each group.
Refused writes, locked or archived pull requests and pull requests whose commit list GitHub refuses for good use the remaining reads, oldest refusal first.
An unlock or unarchive lets the attempt proceed again.
A pull request whose commit list GitHub fails to return now, as on an outage status, a timeout or a broken connection, keeps its attempt and is read again on the next pass.
If GitHub refuses the commit list for good, Dispatch defers the pull request behind new work, as it does for a lock.
This includes a non-outage error status, a list past the size limit, or a page that does not decode.
The close step still requires the commit read when the title alone decides attribution.
Where that read fails for a cause other than a rate limit, stored commit keys can stand in only when they prove the same actual history repository, captured base and head under the current attribution inputs and rule, on a row still complete and marked.
A fork's same-number pull request and a matching base branch name do not prove an installed parent's history.
The step drops a new fork entry so it is not read again for that entry.
Each pass reads at most 20 pull requests afresh and records at most five closes.
Before writing to GitHub it reads the pull request and issue again to confirm that the pull request is still open, attributed to the same issue and eligible for the same entry.
It records the attempt in `pull_request_closes` before writing.
It posts one comment before the close, naming the Dispatch issue, the rule and how to keep the pull request.
A retry first reads the pull request and recovers a missing comment ID from the App's marker, starting one minute before the attempt to allow for differences between clocks.
Before checking whether it can write again, the step repairs an unrecorded close on the original issue, even if attribution or eligibility has changed.
For a closed pull request with a recorded comment, GitHub's issue events decide if Dispatch closed it.
The newest close event must name the App's bot and be at or after the comment.
Dispatch drops attempts for merged pull requests and closed pull requests without that evidence.
If Dispatch sent a close and the pull request is open, it checks the same events for a close by the App.
If the App closed it and someone reopened it, Dispatch records the close without sending another close request.
A GitHub 4xx other than a rate limit clears the sent marker.
A 5xx keeps the marker, which Dispatch clears if the pull request is open and the events show no close by the App.
Dispatch records the close and the issue's `issue.pull_request_closed` event in one transaction.
The event uses the issue status that Dispatch checked before the close request, even if the issue changes status before repair.
If an open pull request is no longer eligible, the step drops an attempt with a posted comment and deletes one without a comment.
A reopen after a `done` or `backlog` close stays open until the issue enters one of those statuses again.
Reopening an idle pull request counts as a GitHub update and starts the seven-day wait over.

`githubapp` mints Dispatch's ordinary installation token with only the reads the installation grants from `readPermissions`: Actions, checks, contents, issues, metadata, pull requests and statuses.
The close step uses that token for its ordinary reads and mints a separate token for the comment and close, after checking the installation's grant.
The close token covers one repository and grants `pull_requests: write` alone, apart from GitHub's implicit `metadata: read`.
It stays out of the read-token cache and is reused only for that repository within the pass.
A missing write grant is logged once per affected installation per pass and skips the writes without failing the pass.
Once the step knows that an installation lacks the grant, it skips fresh reads for that installation except for stored closed heads and attempts with a sent close.
If a sent close did not apply, the attempt costs one fresh read and one issue-events lookup.
The step clears the sent marker and skips later reads once it knows the grant is missing.
If GitHub cannot return a pull request and confirms the App is not installed on its repository, the step skips that repository for the rest of the pass.
A GitHub rate limit stops the close step; other GitHub refusals are logged for the affected pull request.

