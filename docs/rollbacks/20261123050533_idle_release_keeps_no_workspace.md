# Rolling back the release that keeps no saved workspace

Migration `20261123050533_idle_release_keeps_no_workspace.up.sql` drops `workspace_bundles`, where the release before saved a released pod's unpushed work, adds `idle_release_declines` and adds `issue_releases.turn_start`.
Before the upgrade, drain the releases in flight, and copy out every saved bundle worth keeping:
a release that the earlier daemon marked and whose save ran, but whose teardown had not run, would take its pod after the upgrade with its bundle dropped.
With the earlier daemon still running, wait until `select issue from issue_releases` prints no row, then stop it.
For each row of `select issue, release_id, size_bytes from workspace_bundles`, write the bundle out with `PGPASSFILE=<pgpass file> psql '<postgres_url>' -XAt -c "select encode(bundle, 'base64') from workspace_bundles where issue = '<KEY>'" | base64 -d > <dir>/<KEY>.bundle` ([Reaching the daemon's database by hand](../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand)), with `<dir>` the directory that command writes it to, check it with `git bundle list-heads <dir>/<KEY>.bundle`, and fetch it with git's object check into a clone of the repository fetched from GitHub first, as step 3 of [Carrying unpushed work out of an issue's pod](../kubernetes/carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod) fetches its bundle, with git 2.46 or later: `git -c fetch.fsckObjects=true fetch <dir>/<KEY>.bundle 'refs/legion-bundle/*:refs/remotes/bundle-<KEY>/*'`; the row's `head` is the working copy's commit and `bookmarks` maps each bookmark to its commit.
Then tell the roles of each such issue, through Dispatch, where their copied work is: a role the earlier daemon released wakes on this release with no bundle restored, and its wake task and its plugin's notice say only that an idle release made by a release before this one lost the work it had not pushed.

The release before reads and writes `workspace_bundles` at every idle pass and every role start, so a rollback to it runs the needed ways back from their migration headers with every daemon of the database stopped, before the earlier image is pinned.
A workspace check that a left pod's close queued (an `issue_bundle` row whose payload names `closeRoles`), and one that a launcher reads (whose payload names `launcher` or `close`), is no row the release before can read, and nor is that close's `suspend` or `issue_suspend`, whose payload names `turnStart`, or the teardown (`issue_release`) or the suspension (`issue_suspend`) that a launcher's clean read lets through, whose payload names `podUid`, the pod that read found clean, so let the outbox run dry of them first: `select count(*) from outbox where kind = 'issue_bundle' or payload ? 'turnStart' or payload ? 'podUid'` prints 0.
Nor does the release before decode the notice kinds `workspace-kept` and `workspace-taken`, which a later release added with no migration of their own, so delete the unsent ones before the ways back, the copies queued for the controller among them: `delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' in ('workspace-kept', 'workspace-taken')`.
An update round of that later release can also have kept a pod for its disk (R7 of #5285).
It records the keep as an idle release's decline (`idle_release_declines`), which this release's way back drops.
The earlier release then holds no pod for that decline, and its next update round replaces the pod whatever its disk holds.
First list the kept pods with `select issue, pod_uid, reason, commits, changed from idle_release_declines`.
Have a role of each issue push its work, or tell its architect through Dispatch that the rollback will take it.
A later migration, `20261125023041_idle_release_declines_told_pod.up.sql`, adds `idle_release_declines.told_pod`, the pod its architect's `workspace-kept` notice named.
The release before it reads no such column and writes its rows without it.
On a rollback to the release that keeps no saved workspace but whose launcher makes no read (contract 217), take the two steps for the launcher's check rows and the `workspace-kept` notices, and run no way back of these migrations.
A later one again, `20261125023100_pod_replacements.up.sql`, adds `pod_replacements`, where the daemon records each replacement of an issue pod that may take a disk, from before the act until the architect's `workspace-taken` notice of it is queued (a round's record stays after that, marked finished, until no claim holds its round); no earlier release reads it, and a row it still holds at the rollback is a notice the architect is not sent, so read them first with `select issue, pod_uid, record from pod_replacements where not record ? 'finished'` and tell each issue's architect, through Dispatch, what the row's read found.
A row whose `record` has the key `finished` is the kept record of a round that has ended; leave it out of that read, since it owes no notice.
A later one again, `20261129151407_pod_replacement_pause_hold.up.sql`, adds `pod_replacements.pause_hold_id`, the pause hold that stood on the issue's pod when the daemon wrote the row; no earlier release reads it.

**The selected ways back run in one transaction.**
For a rollback past all four migrations, take the blocks from their own headers in this order:

1. `20261129151407_pod_replacement_pause_hold.up.sql`

2. `20261125023100_pod_replacements.up.sql`

3. `20261125023041_idle_release_declines_told_pod.up.sql`

4. `20261123050533_idle_release_keeps_no_workspace.up.sql`

Use only recorded migrations absent from the target release, as [The ways back a rollback runs](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs) selects them.
Apply each block's inner condition before including it.
Complete any prerequisite ways back before this group, as their headers require.
Keep every daemon of the database stopped, before the earlier image is pinned.
Put the selected blocks in a temporary SQL file, `<group.sql>`.
Put `BEGIN;` before the first selected block.
Put `COMMIT;` after the last selected block.
Do not commit between them.
Run `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1 -f <group.sql>` once.
If a statement fails, that invocation exits without committing the transaction.
Correct the failure.
Rerun the whole transaction rather than its remaining suffix.
Do not run a grouped block again at its separate printed position.

A full crossing drops `pod_replacements.pause_hold_id`, `pod_replacements` and `idle_release_declines.told_pod`.
It recreates `workspace_bundles`, empty, and drops `idle_release_declines` and `issue_releases.turn_start`.
The four ways back delete their own version rows, so the next upgrade reapplies all four forward migrations.

A partial crossing runs no unselected block:

- If the target holds `20261125023100` but not `20261129151407`, run none of this group.
  The target names each column it writes and reads no `pause_hold_id`.
  Leave that column and its version row in place.

- If the target holds `20261125023041` but not `20261125023100`, run only the selected pause-hold and pod-replacements blocks, together.
  Leave the told-pod and workspace-recreation blocks out.
  Their tables, columns and version rows stay as they are.

The contract 217 rollback described above also runs none of this group.

Every daemon that shares the database moves together, on the way up and on the way back, since these tables hold every project's rows.
A bundle the earlier daemon saves after the rollback is dropped by that roll forward, so copy it out first as above.
A pod this release started still runs a launcher with no restore: the earlier daemon's `launcher_bundle` slices close that launcher's connection, its start fails once, and the retry starts the role with the workspace the pod has, since the earlier daemon spent the bundle's one attempt on the first send.
An earlier daemon's `bundle-workspace` frame reaches this release's shim as an unknown command and is refused, so that daemon cancels the release and keeps the pod.

A rollback past `20261207034849_workspace_no_reader` first takes the audit-table export steps in [Rolling back the release that keeps a pod no path can read until a person confirms](20261207034849_workspace_no_reader.md#rolling-back-the-release-that-keeps-a-pod-no-path-can-read-until-a-person-confirms).
Its way back is in the last paragraph of its migration's header and runs in [the printed order](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs), before the grouped transaction above drops `idle_release_declines`.
