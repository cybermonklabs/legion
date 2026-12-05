20261203182606_release_suspends_claims rewrites `issue_releases.suspended` to hold the token of each claim a release suspended, not the role, and adds the column `pod_releases.claims`, the tokens of the claims the release suspended; a rollback past it runs the way back its header gives first, which writes each mark's suspended set back as the roles its tokens name, drops `pod_releases.claims` and deletes the migration's version row ([Rolling back the release that marks a release's claims by their tokens](#rolling-back-the-release-that-marks-a-releases-claims-by-their-tokens)).

#### Rolling back the release that marks a release's claims by their tokens

This release's migration `20261203182606_release_suspends_claims.up.sql` rewrites `issue_releases.suspended` from the roles whose claims a release suspended to the token of each such claim, and adds the column `pod_releases.claims`.

`issue_releases.suspended` now holds the token of each claim a release's own stops suspended as `released`, so the stop of a second claim of a role, the teardown and the cancel each match the claim by its token and not by a role two claims can share.
`pod_releases.claims` is the tokens of the claims the release suspended, joined by commas, which names what the roles it keeps cannot.

The release before this one reads `issue_releases.suspended` as roles and neither reads nor writes `pod_releases.claims`.
The update below rewrites the mark of every project's release, so a daemon of the release before left running on the same database would match no claim by the tokens of its own mark; every daemon on the database upgrades, and rolls back, together.

At the rollback, with every project's daemon on that database stopped and before the earlier image is pinned, run the way back in the migration's header (`migrations.WayBack`): it writes each mark in flight back as the role each of its tokens names, the token's last part, each once, in the order the stops recorded them; drops `pod_releases.claims`; and deletes the migration's version row, so the roll-forward's `Migrate` runs this file again.
A rollback runs the ways back of the migrations it goes past newest first, so run this one after the way back of each migration above it that the store recorded (`20261204000500_stacked_merge_snapshots`, then `20261204000400_tree_run`, then `20261204000300_delivery_branch`, then `20261204000201_waited_starts`, then `20261204000200_step_wait` and then `20261204000100_task_held`) and before that of `20261203182604_pod_resume_claim.up.sql` ([Rolling back the release that keys a pod resume by its claim](20261203182604_pod_resume_claim.md#rolling-back-the-release-that-keys-a-pod-resume-by-its-claim)); each older migration's rollback runs after it, in descending version order.
What the way back costs is the claims each record named, which the roles it keeps stand for.
