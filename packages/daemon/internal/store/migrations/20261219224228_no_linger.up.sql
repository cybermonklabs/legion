-- Retire the linger deadline after moving queued expiry rows to the front of the outbox.
-- Rows for the end of retros retain their due time so the existing wake window remains intact.
-- Run the way back with every daemon sharing this database stopped.
--
-- begin;
-- alter table issues add column if not exists linger_until timestamptz;
-- update issues set linger_until = now() where key = tree and phase = 'done';
-- create index if not exists issues_lingering_roots on issues (project, linger_until)
--     where linger_until is not null and key = tree;
-- create table if not exists handovers (
--     issue text primary key references issues(key) on delete cascade,
--     tree text not null,
--     linger_generation bigint not null check (linger_generation > 0),
--     cancelled boolean not null default false
-- );
-- delete from schema_version where version = 20261219224228;
-- commit;
update outbox set next_at = now()
where kind = 'linger_close' and not (payload ? 'retrosEnded') and next_at > now();

delete from outbox where kind = 'dispatch_status' and payload->>'kind' = 'hand-over';
drop table handovers;
alter table issues drop column linger_until;
