-- 20261221101040_silence_deadlines.up.sql — the daemon's two obligation rows: one silence deadline
-- for each claim between turns, and one quiet replacement for each issue whose pod may run an
-- older image.
--
-- The daemon judged a worker's silence, and replaced a quiet pod on an older image, from passes
-- over every claim. Each is now a row with a due moment, and each table has a timer of its own,
-- on a goroutine of its own, that wakes at its earliest due moment (internal/daemon's
-- runDeadlines). An event sets a row due at once: a
-- write of a claim, or a report of its session. A wake moves each row it judges to its next due
-- moment, or to a retry where what refused it passes with time, and deletes it only once its
-- obligation is over.
--
-- silence_deadlines holds one row for each claim of an issue between turns; a claim that leaves
-- its rest loses its row (store's keepSilenceDeadline), and so does one the store deletes.
-- quiet_replacements holds one row for each issue the daemon's start found a live claim of; pod
-- is the pod judged on an older image, empty until a wake judges it. pulls takes a new value of
-- one sequence at each write that sets a row due at once, so a wake moves or deletes only a row no
-- such write touched since it read it, and a row deleted and written again never repeats a value.
--
-- Each claim between turns at the roll forward is given a silence row due at once, so the first
-- wake judges it. The release before reads neither table, so the way back drops them:
--
-- begin;
-- drop table quiet_replacements;
-- drop table silence_deadlines;
-- drop sequence deadline_pulls;
-- delete from schema_version where version = 20261221101040;
-- commit;
create sequence deadline_pulls;

create table silence_deadlines (
	token text primary key references claims (token) on delete cascade,
	project text not null,
	issue text not null,
	due timestamptz not null,
	pulls bigint not null default nextval('deadline_pulls')
);

create index silence_deadlines_due on silence_deadlines (project, due);

create table quiet_replacements (
	project text not null,
	issue text not null,
	pod text not null default '',
	reasons text not null default '',
	due timestamptz not null,
	pulls bigint not null default nextval('deadline_pulls'),
	primary key (project, issue)
);

create index quiet_replacements_due on quiet_replacements (project, due);

insert into silence_deadlines (token, project, issue, due)
select token, project, issue, 'epoch'
from claims
where issue <> '' and role <> '' and state in ('ready', 'idle');
