insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select format('legion-legion-legion-%s-%s', 1 + n / 5, r.role), 'legion',
	'LEGION-' || (1 + (n / 5) / 4 * 4), 'LEGION-' || (1 + n / 5), r.role, 0, 'ses-' || n, '',
	(array['working', 'idle', 'suspended', 'launching', 'ready'])[n % 5 + 1], 0, 0, 0, 0
from generate_series(0, 199) as n,
	lateral (select (array['architect', 'planner', 'implementer', 'tester', 'reviewer'])[n % 5 + 1] as role) as r;
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
	('legion-legion-legion-41-implementer', 'legion', 'LEGION-41', 'LEGION-41', 'implementer', 0, 'ses-41a', '', 'working', 0, 0, 0, 0),
	('legion-legion-legion-41-implementer-2', 'legion', 'LEGION-41', 'LEGION-41', 'implementer', 0, 'ses-41b', '', 'idle', 0, 0, 0, 0),
	('legion-legion-legion-42-architect', 'legion', 'LEGION-42', 'LEGION-42', 'architect', 0, 'ses-shared', '', 'idle', 0, 0, 0, 0),
	('legion-legion-legion-43-architect', 'legion', 'LEGION-43', 'LEGION-43', 'architect', 0, 'ses-shared', '', 'suspended', 0, 0, 0, 0);
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
select 'LEGION-' || n, case when n <= 40 then 'LEGION-' || (1 + (n - 1) / 4 * 4) else 'LEGION-' || n end, 'legion',
	'issue ' || n, 'implementing', 0, 'in_progress', lpad(n::text, 6, '0'), 0
from generate_series(1, 43) as n;
analyze claims;
analyze issues