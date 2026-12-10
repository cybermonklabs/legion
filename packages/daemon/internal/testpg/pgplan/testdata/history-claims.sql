insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select format('legion-legion-legion-%s-%s', 1000 + n / 5, r.role), 'legion',
	'LEGION-' || (1000 + (n / 5) / 4 * 4), 'LEGION-' || (1000 + n / 5), r.role, 0,
	case n when 17 then 'ses-77384' when 18 then 'ses-78507' else 'ses-r' || n end, '', 'retired', 0, 0, 0, 0
from generate_series(0, 9999) as n,
	lateral (select (array['architect', 'planner', 'implementer', 'tester', 'reviewer'])[n % 5 + 1] as role) as r;
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select format('legion-other-other-%s-implementer', n), 'other', 'OTHER-' || n, 'OTHER-' || n, 'implementer', 0,
	'ses-o' || n, '', 'idle', 0, 0, 0, 0
from generate_series(1, 1000) as n;
