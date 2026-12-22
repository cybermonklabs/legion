-- Replay each saved manual pass from Dispatch to restore its effective check version.
-- The way back leaves the check states but loses their effective versions.
--
-- begin;
-- alter table check_states drop column if exists check_version;
-- delete from schema_version where version = 20261222043050;
-- commit;
alter table check_states add column check_version integer not null default 0;

update issues i
set check_states_seq = least(coalesce(i.check_states_seq, 0), greatest(0, saved.first_seq - 1))
from (
	select issue, min(dispatch_seq) as first_seq
	from check_states where state = 'yes' and ci_case = ''
	group by issue
) saved
where i.key = saved.issue;
