insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select format('legion-legion-legion-%s-%s', 1 + n / 5, r.role), 'legion',
	'LEGION-' || (1 + (n / 5) / 4 * 4), 'LEGION-' || (1 + n / 5), r.role, 0, 'ses-' || n, '',
	case when n < 200 then 'idle' else 'retired' end, 0, 0, 0, 0
from generate_series(0, 2499) as n,
	lateral (select (array['architect', 'planner', 'implementer', 'tester', 'reviewer'])[n % 5 + 1] as role) as r;
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select format('legion-%s-%s-%s-implementer', p.project, p.project, n), p.project, upper(p.project) || '-' || n,
	upper(p.project) || '-' || n, 'implementer', 0, 'ses-' || p.project || n, '', 'idle', 0, 0, 0, 0
from generate_series(1, 1000) as n, (select case when k = 0 then 'other' when k <= 15 then 'alpha' || k else 'zeta' || k end
	from generate_series(0, 29) as k) as p (project);
analyze claims