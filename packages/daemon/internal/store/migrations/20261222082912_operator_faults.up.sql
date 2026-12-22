-- The operator reads these records independently of the outbox, which deletes a row after delivery.
-- An earlier daemon neither reads nor writes this table. Keep the records through a rollback.
--
-- Stop the daemons before the way back. An earlier daemon cannot decode a marked recheck
-- or either of the two new architect notices. The way back drops only those outbox rows.
-- It keeps legacy controller notices, issue messages, operator faults, and their marks.
-- On roll-forward, an already-marked recheck is not queued again. If its claim is still
-- unreachable, the daemon can record the fault. An already-marked architect notice is not
-- replayed. The obligation and its refused start remain readable.
--
-- delete from outbox
-- where (kind = 'supervise' and payload->>'op' = 'start' and payload ? 'recheckFailedLaunch')
--    or (kind = 'notice' and payload->>'kind' in ('architect-stalled', 'core-obligation-config'));

alter table claims add column provider_error_epoch bigint not null default 0;

create table operator_faults (
    id bigserial primary key,
    project text not null,
    issue text not null,
    kind text not null,
    dedupe text not null unique,
    notice_row bigint unique,
    evidence jsonb not null,
    opened_at timestamptz not null
);

create index operator_faults_newest on operator_faults (project, opened_at desc, id desc);
