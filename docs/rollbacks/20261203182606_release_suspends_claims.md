20261203182606_release_suspends_claims rewrites `issue_releases.suspended` to hold the token of each claim a release suspended, not the role, and adds the column `pod_releases.claims`, the tokens of the claims the release suspended; a rollback past it runs the way back its header gives after 20261205150818_merge_forward_own, then 20261205150814_plan_roles, then 20261206053940_sign_off_wake, then 20261207052802_status_write_ids, where the rollback crosses them, which writes each mark's suspended set back as the role each token's claim records, matched by token, project and issue, with the token's suffix read as the role only where no such claim stands, drops `pod_releases.claims` and deletes the migration's version row, before every remaining way back ([Rolling back the release that marks a release's claims by their tokens](#rolling-back-the-release-that-marks-a-releases-claims-by-their-tokens)).

#### Rolling back the release that marks a release's claims by their tokens

With every daemon using the database stopped, first run [the step-run way back](20261207052831_step_runs.md#rolling-back-the-release-that-stores-one-row-for-each-run-of-a-step).
Run each way back on this page only when its migration is recorded and the destination release does not hold it.

This release's migration `20261203182606_release_suspends_claims.up.sql` rewrites `issue_releases.suspended` from the roles whose claims a release suspended to the token of each such claim, and adds the column `pod_releases.claims`.

`issue_releases.suspended` now holds the token of each claim a release's own stops suspended as `released`, so the stop of a second claim of a role, the teardown and the cancel each match the claim by its token and not by a role two claims can share.
`pod_releases.claims` is the tokens of the claims the release suspended, joined by commas, which names what the roles it keeps cannot.

The release before this one reads `issue_releases.suspended` as roles and neither reads nor writes `pod_releases.claims`.
The update below rewrites the mark of every project's release, so a daemon of the release before left running on the same database would match no claim by the tokens of its own mark; every daemon on the database upgrades, and rolls back, together.

First run [the step-run way back](20261207052831_step_runs.md#rolling-back-the-release-that-stores-one-row-for-each-run-of-a-step).
At the rollback, with every project's daemon on that database stopped and before the earlier image is pinned, run the way back in the migration's header (`migrations.WayBack`): it writes each mark in flight back as the roles its claims record, matched by token, project and issue, each once in the order the stops recorded them; drops `pod_releases.claims`; and deletes the migration's version row, so the roll-forward's `Migrate` runs this file again.
A numbered agent's token such as `…-implementer-2` becomes its claim's role `implementer`, not the agent's name.
Only a token whose claim no longer exists keeps the earlier suffix reading, so historical records lose no name.
Run `20261205150818_merge_forward_own` first, then `20261205150814_plan_roles`, then the way back in the header of `20261206053940_sign_off_wake.up.sql` ([`docs/rollbacks/20261206053940_sign_off_wake.md`](20261206053940_sign_off_wake.md)), the last paragraph of that header, then `20261207052802_status_write_ids`, where the rollback runs them, then this way back, before every remaining way back the rollback runs.
Next run `20261203182604_pod_resume_claim.up.sql` ([Rolling back the release that keys a pod resume by its claim](20261203182604_pod_resume_claim.md#rolling-back-the-release-that-keys-a-pod-resume-by-its-claim)), then `20261203131223_step_suspension_and_delivery_agent`.
After `release_suspends_claims`, `pod_resume_claim` and `step_suspension_and_delivery_agent`, run `20261207001429_production_check_of_each_merge`, `20261205212853_claim_launch_failure_times`, `20261205174728_release_cyber_policy_holds`, `20261205154717_claim_starting_since`, `20261204085751_cap_prompt`, then the older releases, in that order.
Run each only where the store recorded it and the destination release does not hold it.
Newest means the newest to reach main, not the largest migration stamp.
What the way back costs is the claims each record named, which the roles it keeps stand for.
