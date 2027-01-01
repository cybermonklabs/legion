-- 20261207034849_workspace_no_reader.up.sql — the decline of a pod that no path can read, the record
-- of that read and of its two notices, and the record of a person's confirmation that the pod's
-- workspace may go.
--
-- idle_release_declines.reason takes workspace_no_reader (pods.DeclineWorkspaceNoReader): an idle
-- release, the close of a left pod or an update round over a drift that does not break the pod read
-- the issue's workspace before it deleted the pod's disk, and no path of the pod could make the read
-- (runtime.ErrNoWorkspaceReader): no role shim answers the read and no launcher makes it. Such a
-- decline holds the pod until a role of the issue starts a turn or a process again, the runtime holds
-- another pod, or a person's confirmation holds, and no time ends it (pods.IdleDecline.Stands).
-- It preserves work an earlier read of the same pod found (recordDecline, keptWork). Finding no
-- reader does not show that the workspace is clean. The reason check is written again whole, as
-- 20261123050533_idle_release_keeps_no_workspace wrote it, with the new reason added.
--
-- workspace_no_reader_observations is one row for each pod of an issue that no path could read
-- (store's recordNoReader): the project and the issue, the pod's uid, the act that read it
-- (operation: idle_release, left_pod_close or update_round), the reader evidence (evidence), when the
-- read began (observed_at), and the two outbox rows that tell of it, queued in the same transaction:
-- the architect's notice and the controller's notice, both of kind workspace-no-reader
-- (architect_outbox_id, controller_outbox_id). A second read of the same pod queues no notice, after a
-- turn, a start, a daemon restart or the decline's delete, and a new pod is a new row. Such a later
-- read is the row's last read: when the newest one began (last_read_at) and its reader evidence
-- (last_evidence), both null until a second read of the pod finds no reader, so a reader of the
-- records can tell that a read after a start or a confirmation found no reader again. When a notice
-- row ends, the daemon writes its delivery record for its recipient: architect_outcome or
-- controller_outcome is delivered, with the moment in architect_delivered_at or
-- controller_delivered_at, or the reason the row ended undelivered, with no moment (store's
-- EndNoReaderNoticeTx). A row that waits has no outcome. The daemon never deletes a row: it outlives
-- the decline and the pod, as the record of what the daemon told and to whom.
--
-- workspace_release_confirmations is one row for each confirmation a person gave that the workspace
-- of such a pod may go (store.Store.ConfirmPodRelease): the project, the issue and the pod; who asked
-- (caller_kind operator or controller, and caller_session, the controller's session, '' for the
-- operator); the person (confirmed_by, operator where the operator names none); the reference to the
-- person's word (source, which a controller must give); the reason; when the daemon took it
-- (confirmed_at); and the fence it was taken at, the newest start row of the issue's claims
-- (started_row) and their newest turn start (turn_start, null where no claim had a turn). A claim that
-- starts or starts a turn after the fence ends its authority and keeps the row
-- (pods.ReleaseConfirmation.Holds). used_at and used_act are the last act that went on under it. The
-- same confirmation for the same pod and fence is one row (workspace_release_confirmations_fence), so
-- the first actor and moment stay. The daemon never deletes a row.
--
-- The release before knows two reasons. It reads a decline of any other reason over a pod with a
-- live role as a decline for unpushed work, which only a role's act ends, and over a pod with no
-- live role as no decline at all; it reads neither table. It decodes an outbox payload strictly
-- (record.DecodeOutboxPayload) and does not know the kind workspace-no-reader, so a notice of that
-- kind left queued fails its decode at every attempt. The way back therefore deletes each unsent
-- notice and controller notice of that kind, writes each workspace_no_reader decline as
-- workspace_unread, which the release before reads again after an hour, writes the reason check
-- again as 20261123050533 wrote it, drops the two tables, and deletes this migration's version row,
-- so the roll forward applies this file again. The tables are the record of who confirmed the
-- release of a pod and when, so copy both out before the way back.
-- Copy both tables out before you run it, with every project's daemon on that database stopped. The
-- runbook is docs/kubernetes/the-ways-back-a-rollback-runs.md. With every daemon stopped, after the
-- runbook's step 2 and before its step 5 runs the ways back, run:
--   PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1 \
--     -c "\copy workspace_no_reader_observations to 'workspace_no_reader_observations.csv' csv header" \
--     -c "\copy workspace_release_confirmations to 'workspace_release_confirmations.csv' csv header"
-- Keep the two files with the record of the rollback.
-- Run the way back, the last
-- paragraph of this header (migrations.WayBack), with every project's daemon on the database
-- stopped and before the earlier image is pinned, through PGPASSFILE=<pgpass file>
-- psql '<postgres_url>' -X -v ON_ERROR_STOP=1. A rollback runs the ways back of the migrations
-- it goes past newest first, and this one before 20261123050533's, whose way back drops
-- idle_release_declines. Each statement runs again with no error.
-- This migration asks for nothing in the runbook's step 6, and nothing after its step 7 has started
-- the earlier daemons.
--
-- begin;
-- delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'workspace-no-reader';
-- update idle_release_declines set reason = 'workspace_unread' where reason = 'workspace_no_reader';
-- alter table idle_release_declines drop constraint if exists idle_release_declines_reason_check;
-- alter table idle_release_declines add constraint idle_release_declines_reason_check check (reason in ('unpushed_work', 'workspace_unread'));
-- drop table if exists workspace_release_confirmations;
-- drop table if exists workspace_no_reader_observations;
-- delete from schema_version where version = 20261207034849;
-- commit;
alter table idle_release_declines drop constraint idle_release_declines_reason_check;
alter table idle_release_declines add constraint idle_release_declines_reason_check
  check (reason in ('unpushed_work', 'workspace_unread', 'workspace_no_reader'));

create table workspace_no_reader_observations (
  project text not null,
  issue text not null,
  pod_uid text not null check (pod_uid <> ''),
  operation text not null check (operation in ('idle_release', 'left_pod_close', 'update_round')),
  evidence text[] not null default '{}',
  observed_at timestamptz not null,
  last_read_at timestamptz,
  last_evidence text[],
  architect_outbox_id bigint not null unique,
  controller_outbox_id bigint not null unique,
  architect_delivered_at timestamptz,
  architect_outcome text check (btrim(architect_outcome) <> ''),
  controller_delivered_at timestamptz,
  controller_outcome text check (btrim(controller_outcome) <> ''),
  primary key (project, issue, pod_uid),
  check (architect_outbox_id <> controller_outbox_id),
  check (coalesce(architect_outcome = 'delivered', false) = (architect_delivered_at is not null)),
  check (coalesce(controller_outcome = 'delivered', false) = (controller_delivered_at is not null)),
  check ((last_read_at is null) = (last_evidence is null)));

create table workspace_release_confirmations (
  id bigserial primary key,
  project text not null,
  issue text not null,
  pod_uid text not null check (pod_uid <> ''),
  caller_kind text not null check (caller_kind in ('operator', 'controller')),
  caller_session text not null default '',
  confirmed_by text not null check (btrim(confirmed_by) <> ''),
  source text not null default '',
  reason text not null check (btrim(reason) <> ''),
  confirmed_at timestamptz not null,
  started_row bigint not null check (started_row >= 0),
  turn_start timestamptz,
  used_at timestamptz,
  used_act text check (used_act in ('idle_release', 'left_pod_close', 'update_round')),
  check ((used_at is null) = (used_act is null)),
  check (caller_kind = 'controller' or caller_session = ''),
  check (caller_kind = 'operator' or btrim(source) <> ''));

create unique index workspace_release_confirmations_fence on workspace_release_confirmations
  (project, issue, pod_uid, started_row, coalesce(turn_start, '-infinity'::timestamptz));
