-- A project release stops every role process of a project and deletes the project's Sandboxes,
-- so the project's pods can be moved to another cluster. project_releases is its record, one row
-- per release: when it started (started_at), the time it deletes every pod still waiting
-- (bound_at), when it finished its acts (finished_at), and its result as it grows (result, the
-- daemon's own JSON: each Sandbox's outcome and each claim it stopped). The record is durable, and
-- its acts are not: the release runs in the daemon's process, and only a boot of the daemon on
-- this database ends it, which stamps ended_at and ended_by = 'boot' on every row of the project
-- that has none (store.EndProjectReleasesAtBoot). No release is ever resumed after a boot, so a
-- row with ended_at null is a release of the process that is running now.
--
-- project is the claim token's spelling of the project (claims.project, "legion"), the one the
-- idle release's marks carry too (issue_releases.project), since the release reads both.
--
-- 'project_release' joins the sources of supervise.Claim.SuspendedBy: the release stopped the
-- claim and deleted its pod. The claim keeps its phase, its session and its pending task, and the
-- daemon's next boot starts it again (workflow's booted), whatever role it is. The check is one
-- list, and 20261115060739_claim_suspended_by_controller wrote it last, with 'controller', the
-- project's controller's own suspension, so it is dropped and written again with every value that
-- one took and the new value. Its version stands above 20261115060739's, so on a fresh database,
-- and on one a released daemon migrated, this list is the last word: Migrate applies every
-- unrecorded migration in version order, and a database main migrated has recorded 20261115060739
-- and applies this one after it. No row holds the new value yet, so there is nothing to backfill,
-- and every row the check validates holds one of the values the old check took, 'controller'
-- among them.
--
-- The runbook is docs/kubernetes/the-ways-back-a-rollback-runs.md. Before the runbook's step 2
-- stops the daemons, with this release still running, let this release boot once after a project
-- release, before the earlier image is pinned. A project release stores each claim it stopped as
-- suspended by project_release, and only this release's boot starts those claims again. An earlier
-- daemon reads project_release as a source it does not know. Its boot starts no such claim, and the
-- first event its machine handles for one retires the task the release kept for it. A workflow
-- start, the controller keeper or a resume with the earlier release's CLI still brings such a claim
-- back, without that task. So where legion claims list shows a claim suspended:project_release,
-- boot this release once and let it start the claims, and roll back after that; that boot also
-- finishes any queued update_ask rows the release left (including rows naming claim for a keyed
-- agent, which an earlier release's strict decoder refuses). That boot needs this release's daemon
-- running, which is why it comes before the runbook's step 2. This migration asks for nothing in
-- the runbook's step 6, and nothing after its step 7 has started the earlier daemons.
--
-- It carries no way back of its own: an earlier daemon leaves project_releases and the expanded
-- suspension-source check in place and needs no SQL change. Before pinning an earlier image, let
-- this release start the claims it stopped and finish the queued update asks that an earlier
-- release cannot handle.
create table project_releases (
  id bigint generated always as identity primary key,
  project text not null,
  started_at timestamptz not null,
  bound_at timestamptz not null,
  finished_at timestamptz,
  ended_at timestamptz,
  ended_by text check (ended_by in ('boot')),
  result jsonb not null default '{}');

alter table claims drop constraint if exists claims_suspended_by_check;
alter table claims add constraint claims_suspended_by_check
  check (suspended_by in ('', 'unknown', 'operator', 'daemon', 'exit', 'released', 'controller', 'project_release'));
