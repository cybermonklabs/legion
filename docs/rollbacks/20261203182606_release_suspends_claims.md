# Rolling back the release that marks a release's claims by their tokens

This release's migration `20261203182606_release_suspends_claims.up.sql` rewrites `issue_releases.suspended` from the roles whose claims a release suspended to the token of each such claim, and adds the column `pod_releases.claims`.

`issue_releases.suspended` now holds the token of each claim a release's own stops suspended as `released`, so the stop of a second claim of a role, the teardown and the cancel each match the claim by its token and not by a role two claims can share.
`pod_releases.claims` is the tokens of the claims the release suspended, joined by commas, which names what the roles it keeps cannot.

The release before this one reads `issue_releases.suspended` as roles and neither reads nor writes `pod_releases.claims`.
The migration's update rewrites the mark of every project's release, so a daemon of the release before left running on the same database would match no claim by the tokens of its own mark; every daemon on the database upgrades, and rolls back, together.

At the rollback, with every project's daemon on that database stopped and before the earlier image is pinned, run the way back in the migration's header (`migrations.WayBack`): it writes each mark in flight back as the roles its claims record, matched by token, project and issue, each once in the order the stops recorded them; drops `pod_releases.claims`; and deletes the migration's version row, so the roll-forward's `Migrate` runs this file again.
A numbered agent's token such as `…-implementer-2` becomes its claim's role `implementer`, not the agent's name.
Only a token whose claim no longer exists keeps the earlier suffix reading, so historical records lose no name.
Run it in its place among [the ways back of the rollback](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs).
What the way back costs is the claims each record named, which the roles it keeps stand for.
