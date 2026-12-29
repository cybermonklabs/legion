-- 20261123050533_idle_release_keeps_no_workspace.up.sql — the daemon keeps no saved workspace:
-- workspace_bundles goes, idle_release_declines records the idle release the daemon last declined
-- for each issue, so no pass asks the issue's pod again until something it can see has changed,
-- and issue_releases records the newest turn of the pod's claims when a release is marked.
--
-- What this takes out: the table workspace_bundles, which 20261101222725_workspace_bundles.up.sql
-- made and 20261102174500, 20261102224250 and 20261103214558 changed. An idle release saved a
-- released pod's unpushed work there as a git bundle, and the next pod's launcher restored it.
-- This release saves nothing and restores nothing: an idle release takes a pod only when the
-- workspace read finds no commit on a working copy or a local bookmark that no branch or tag on
-- origin holds and no working-copy change (internal/daemon's outbox, checkIssueWorkspace). Every
-- row the table still holds is work that no pod restored, or a confirmation that never arrived.
-- An operator copies out the rows worth keeping before this release runs; the drop deletes the rest
-- with the table.
--
-- Before the upgrade, drain the releases in flight, and copy out every saved bundle worth keeping:
-- a release that the earlier daemon marked and whose save ran, but whose teardown had not run,
-- would take its pod after the upgrade with its bundle dropped. These steps come before the upgrade
-- to this release and are no step of a rollback. With the earlier daemon still running, wait until
-- select issue from issue_releases prints no row, then stop it. For each row of select issue,
-- release_id, size_bytes from workspace_bundles, write the bundle out with
--   PGPASSFILE=<pgpass file> psql '<postgres_url>' -XAt -c "select encode(bundle, 'base64') from workspace_bundles where issue = '<KEY>'" | base64 -d > <dir>/<KEY>.bundle
-- with <dir> the directory that command writes it to, check it with git bundle list-heads
-- <dir>/<KEY>.bundle, and fetch it with git's object check into a clone of the repository fetched
-- from GitHub first, with git 2.46 or later:
--   git -c fetch.fsckObjects=true fetch <dir>/<KEY>.bundle 'refs/legion-bundle/*:refs/remotes/bundle-<KEY>/*'
-- The row's head is the working copy's commit and bookmarks maps each bookmark to its commit. Then
-- tell the roles of each such issue, through Dispatch, where their copied work is: a role the
-- earlier daemon released wakes on this release with no bundle restored, and its wake task and its
-- plugin's notice say only that an idle release made by a release before this one lost the work it
-- had not pushed.
--
-- What this adds: idle_release_declines, one row per issue whose release, or whose left pod's
-- close, the workspace check declined (store.Store.DeclineIssueRelease, DeclineLeftPodClose). The
-- row names the role the workspace was read through and told, why the check declined (reason:
-- unpushed_work, or workspace_unread where the read failed), what the read found (head, commits,
-- changed), declined_at, the moment the role was told of that work, checked_at, the moment of the
-- last read, started_row, the newest start row of the issue's claims at the last read, and
-- pod_uid, the pod the last read was made in ('' where the runtime could not say). A read that
-- finds the same work again moves checked_at, started_row and pod_uid and keeps declined_at, and
-- tells nobody. The rules keep the pod under the decline's reason until a role of the issue starts
-- a turn after checked_at (claims.last_turn_start), a role process is started again (a start row
-- above started_row) or the runtime holds another pod than pod_uid; a workspace_unread decline
-- also ends an hour after checked_at (pods.IdleDecline).
--
-- And issue_releases.turn_start, the newest claims.last_turn_start of the issue's claims when the
-- release was marked, null where none had a turn. A claim whose last turn started after it ran a
-- turn since the mark, which cancels the release at its role stops and its teardown as a turn in
-- progress does (store's releaseOvertaken), so a whole turn between the mark and a role's stop is
-- not missed. The release before writes no turn_start, and its marks read null, which reads every
-- recorded turn as one since the mark: such a release is cancelled and asked again, which costs a
-- release and loses nothing.
--
-- The release before reads and writes workspace_bundles at every idle pass and every role start,
-- and reads no row of idle_release_declines and no turn_start. A rollback to it therefore runs the
-- way back, the last paragraph of this header (migrations.WayBack), with every daemon of the
-- database stopped, before the earlier image is pinned. It makes workspace_bundles again, empty
-- and in the shape the release before reads, drops idle_release_declines and
-- issue_releases.turn_start, which the release before never reads, and deletes this migration's
-- version row, so a roll forward runs this file again. Every daemon that shares the database moves
-- together, on the way up and on the way back, since these tables hold every project's rows.
-- internal/store's TestTheWayBackOfTheReleaseThatKeepsNoSavedWorkspace runs these.
--
-- A rollback to the release before takes the steps below, each in its window of the runbook
-- docs/kubernetes/the-ways-back-a-rollback-runs.md.
--
-- Before the runbook's step 2 stops the daemons, with this release still running, let the outbox
-- run dry of the rows the release before cannot read, and list the kept pods. A workspace check
-- that a left pod's close queued (an issue_bundle row whose payload names closeRoles), and one that
-- a launcher reads (whose payload names launcher or close), is no row the release before can read,
-- and nor is that close's suspend or issue_suspend, whose payload names turnStart, or the teardown
-- (issue_release) or the suspension (issue_suspend) that a launcher's clean read lets through,
-- whose payload names podUid, the pod that read found clean, so let the outbox run dry of them
-- first:
--   select count(*) from outbox where kind = 'issue_bundle' or payload ? 'turnStart' or payload ? 'podUid'
-- prints 0. An update round of a later release can also have kept a pod for its disk (R7 of #5285).
-- It records the keep as an idle release's decline (idle_release_declines), which this release's
-- way back drops. The earlier release then holds no pod for that decline, and its next update round
-- replaces the pod whatever its disk holds. First list the kept pods with select issue, pod_uid,
-- reason, commits, changed from idle_release_declines. Have a role of each issue push its work, or
-- tell its architect through Dispatch that the rollback will take it. Only this release's daemon
-- runs those outbox rows, and a role pushes only while it runs, so both steps end before the
-- daemons stop.
--
-- With every daemon stopped, before the runbook's step 5 runs the ways back: the release before
-- does not decode the notice kinds workspace-kept and workspace-taken, which a later release added
-- with no migration of their own, so delete the unsent ones before the ways back, the copies queued
-- for the controller among them:
--   delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' in ('workspace-kept', 'workspace-taken')
-- Read the rows of pod_replacements and tell each architect, as the header of
-- 20261125023100_pod_replacements.up.sql says. On a rollback to the release that keeps no saved
-- workspace but whose launcher makes no read (contract 217), take the two steps for the launcher's
-- check rows and the workspace-kept notices, and run no way back of these migrations (this one,
-- 20261125023041, 20261125023100 and 20261129151407).
--
-- At the runbook's step 5, the ways back of these four migrations run in the grouped transaction
-- below. This header is the one place where that transaction and its full-crossing and
-- partial-crossing rules are written: the headers of 20261125023041_idle_release_declines_told_pod,
-- 20261125023100_pod_replacements and 20261129151407_pod_replacement_pause_hold name it here.
--
-- The selected ways back run in one transaction. For a rollback past all four migrations, take the
-- blocks from their own headers in this order:
-- 1. 20261129151407_pod_replacement_pause_hold.up.sql
-- 2. 20261125023100_pod_replacements.up.sql
-- 3. 20261125023041_idle_release_declines_told_pod.up.sql
-- 4. 20261123050533_idle_release_keeps_no_workspace.up.sql
-- Use only recorded migrations absent from the target release, as
-- docs/kubernetes/the-ways-back-a-rollback-runs.md selects them. Apply each block's inner condition
-- before including it. Complete any prerequisite ways back before this group, as their headers
-- require. Keep every daemon of the database stopped, before the earlier image is pinned. Put the
-- selected blocks in a temporary SQL file, <group.sql>. Put BEGIN; before the first selected block.
-- Put COMMIT; after the last selected block. Do not commit between them. Run
--   PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1 -f <group.sql>
-- once. If a statement fails, that invocation exits without committing the transaction. Correct the
-- failure. Rerun the whole transaction rather than its remaining suffix. Do not run a grouped block
-- again at its separate printed position.
--
-- A full crossing drops pod_replacements.pause_hold_id, pod_replacements and
-- idle_release_declines.told_pod. It recreates workspace_bundles, empty, and drops
-- idle_release_declines and issue_releases.turn_start. The four ways back delete their own version
-- rows, so the next upgrade reapplies all four forward migrations.
--
-- A partial crossing runs no unselected block:
-- If the target holds 20261125023100 but not 20261129151407, run none of this group. The target
-- names each column it writes and reads no pause_hold_id. Leave that column and its version row in
-- place.
-- If the target holds 20261125023041 but not 20261125023100, run only the selected pause-hold and
-- pod-replacements blocks, together. Leave the told-pod and workspace-recreation blocks out. Their
-- tables, columns and version rows stay as they are.
-- The contract 217 rollback described above also runs none of this group.
--
-- A rollback past 20261207034849_workspace_no_reader first takes the audit-table export steps in
-- the header of 20261207034849_workspace_no_reader.up.sql. Its way back is in the last paragraph of
-- its migration's header and runs in the printed order
-- (docs/kubernetes/the-ways-back-a-rollback-runs.md), before the grouped transaction above drops
-- idle_release_declines.
--
-- These migrations ask for nothing in the runbook's step 6, and nothing after its step 7 has
-- started the daemons of the release before. A bundle the earlier daemon saves after the rollback
-- is dropped by that roll forward, so copy it out first as above, once a later upgrade comes.
--
-- create table public.workspace_bundles (issue text primary key, bundle bytea not null, size_bytes bigint not null, at timestamptz not null, head text not null, tips jsonb not null default '[]'::jsonb, bookmarks jsonb not null default '{}'::jsonb, release_id bigint not null check (release_id > 0), attempt_pod_uid text, attempt_at timestamptz, source_pod_uid text not null check (source_pod_uid <> ''), attempt_outcome text, constraint workspace_bundles_attempt_whole check ((attempt_pod_uid is null) = (attempt_at is null)), constraint workspace_bundles_attempt_outcome check (case when attempt_pod_uid is null then attempt_outcome is null else attempt_outcome in ('sent', 'refused_older') end));
-- drop table public.idle_release_declines;
-- alter table public.issue_releases drop column if exists turn_start;
-- delete from public.schema_version where version = 20261123050533;
drop table workspace_bundles;
create table idle_release_declines (
    project     text        not null,
    issue       text        not null,
    declined_at timestamptz not null,
    checked_at  timestamptz not null,
    role        text        not null check (role <> ''),
    reason      text        not null check (reason in ('unpushed_work', 'workspace_unread')),
    head        text        not null default '',
    commits     integer     not null default 0 check (commits >= 0),
    changed     boolean     not null default false,
    started_row bigint      not null default 0 check (started_row >= 0),
    pod_uid     text        not null default '',
    primary key (project, issue),
    check (checked_at >= declined_at)
);
alter table issue_releases add column if not exists turn_start timestamptz;
