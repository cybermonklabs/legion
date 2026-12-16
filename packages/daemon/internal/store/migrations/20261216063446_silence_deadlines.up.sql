-- 20261216063446_silence_deadlines.up.sql — one silence deadline for each claim between turns.
--
-- The daemon judged a worker's silence by reading every claim once a minute. A claim of an issue
-- between turns now holds one row here, due when its silence is next judged. A write of the claim,
-- or a report of its session, sets the row due at once ('epoch'); the daemon's one timer wakes at
-- the earliest due, judges the claims due and moves each row to its next due, or deletes it
-- (internal/daemon's wakeDueSilences). A claim that leaves its rest between turns loses its row
-- (store's keepSilenceDeadline), and so does one the store deletes. pulls counts the writes that
-- set a row due at once, so a wake moves only a row no such write changed since it read it.
--
-- Each claim between turns at the roll forward is given a row due at once, so the first wake
-- judges it. The release before reads no such table, so the way back drops it:
--
-- begin;
-- drop table silence_deadlines;
-- delete from schema_version where version = 20261216063446;
-- commit;
create table silence_deadlines (
	token text primary key references claims (token) on delete cascade,
	project text not null,
	issue text not null,
	due timestamptz not null,
	pulls bigint not null default 0
);

create index silence_deadlines_due on silence_deadlines (project, due);

insert into silence_deadlines (token, project, issue, due)
select token, project, issue, 'epoch'
from claims
where issue <> '' and role <> '' and state in ('ready', 'idle');
