---
title: Dispatch verification
---

## Repository settings

`DISPATCH_VERIFICATION_REPOS` is a comma-separated list of `owner/name=PROJECT` entries, such as `example/widgets=ACME`.
Each repository must also be in `DISPATCH_MERGE_WINDOW_REPOS`.
Dispatch compares repository names without regard to case and keeps the first entry for a repository named more than once.
An unset or blank list enables no repository.
An empty entry, invalid repository or project key, or repository outside the window refuses startup.

With any entry set, Dispatch requires `DISPATCH_MERGE_WINDOW_APPROVAL_CHECK=Dispatch verification` and `DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID` to equal `DISPATCH_APP_ID`.
The Dispatch component inputs `verificationRepos`, `mergeWindowApprovalCheck` and `mergeWindowApprovalAppId` render these settings.
These settings alone do not publish a check run.

## Verification documents

A Verification check cannot use `Dispatch verification`, `Legion verification`, `legion-verdict`, `Legion merge order`, `merge-window` or `merge-bot` as its `ci_check`.
These are merge or approval decisions, not CI evidence.
Dispatch refuses a document write that would make a check wait for the decision it gates.
