20261203182606_release_suspends_claims rewrites `issue_releases.suspended` to hold the token of each claim a release suspended, not the role, and adds the column `pod_releases.claims`, the tokens of the claims the release suspended.
A rollback past it follows [the release rollback order](20261207052831_step_runs.md#release-rollback-order), including `20261210084214_legacy_reviewer_runs` and the rest of the step-run release first.
Its own way back writes each mark's suspended set back as the roles its tokens name, drops `pod_releases.claims` and deletes the migration's version row ([Rolling back the release that marks a release's claims by their tokens](#rolling-back-the-release-that-marks-a-releases-claims-by-their-tokens)).

#### Rolling back the release that marks a release's claims by their tokens

With every daemon using the database stopped, first follow [the release rollback order](20261207052831_step_runs.md#release-rollback-order), from `20261210084214_legacy_reviewer_runs` through `20261204062900_join_wait`.
Run each way back on this page only when its migration is recorded and the destination release does not hold it.

This release's migration `20261203182606_release_suspends_claims.up.sql` rewrites `issue_releases.suspended` from the roles whose claims a release suspended to the token of each such claim, and adds the column `pod_releases.claims`.

`issue_releases.suspended` now holds the token of each claim a release's own stops suspended as `released`, so the stop of a second claim of a role, the teardown and the cancel each match the claim by its token and not by a role two claims can share.
`pod_releases.claims` is the tokens of the claims the release suspended, joined by commas, which names what the roles it keeps cannot.

The release before this one reads `issue_releases.suspended` as roles and neither reads nor writes `pod_releases.claims`.
The update below rewrites the mark of every project's release, so a daemon of the release before left running on the same database would match no claim by the tokens of its own mark; every daemon on the database upgrades, and rolls back, together.

At the rollback, with every project's daemon on that database stopped and before the earlier image is pinned, run the way back in the migration's header (`migrations.WayBack`): it writes each mark in flight back as the role each of its tokens names, the token's last part, each once, in the order the stops recorded them; drops `pod_releases.claims`; and deletes the migration's version row, so the roll-forward's `Migrate` runs this file again.
Run this way back after the older main releases' ways back: next change follows repo, pull requests by repository and number, step commits, the status-write-ids conversion for each project, then sign-off wake.
Next run `20261203182604_pod_resume_claim.up.sql` ([Rolling back the release that keys a pod resume by its claim](20261203182604_pod_resume_claim.md#rolling-back-the-release-that-keys-a-pod-resume-by-its-claim)), then `20261203131223_step_suspension_and_delivery_agent`.
After `release_suspends_claims`, `pod_resume_claim` and `step_suspension_and_delivery_agent`, run `20261207001429_production_check_of_each_merge`, `20261205212853_claim_launch_failure_times`, `20261205174728_release_cyber_policy_holds`, `20261205154717_claim_starting_since`, `20261204085751_cap_prompt`, then the older releases, in that order.
Run each only where the store recorded it and the destination release does not hold it.
Newest means the newest to reach main, not the largest migration stamp.
What the way back costs is the claims each record named, which the roles it keeps stand for.
