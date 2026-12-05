package pgplan

// The fixtures of the plan rows of dispatch://INFRA-7786 ("The test rows" of its plan), each one
// statement over a database the daemon's migrations built, followed by `analyze claims`.

// historyClaims are the claims of a long-running deployment's finished work: 10,000 retired claims
// of project legion on 2,000 issues (LEGION-1000 to LEGION-2999, five roles each) under 500 trees
// (each fourth issue a root), two of them recording the sessions ses-77384 and ses-78507, whose
// hashtext is equal, and 1,000 claims of project other, whose tokens sort after every legion
// token in byte order.
const historyClaims = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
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
`

// HistoryFixture writes historyClaims alone: the fixture's retired claims of other issues and
// trees and its claims of project other, for a test that seeds the live claims and the issues of
// its own beside them, on keys below LEGION-1000 (internal/daemon's rows of dispatch://INFRA-7786).
// A test key whose tokens sort after LEGION-1099's keeps its retired claims out of PoisonClaims'
// 500 (LEGION-208, not LEGION-1 or LEGION-101).
const HistoryFixture = historyClaims + `analyze claims`

// ClaimsFixture writes "the fixture": historyClaims; 200 live claims on 40 issues of legion
// (LEGION-1 to LEGION-40, five roles each, in five live states) under 10 trees (LEGION-1,
// LEGION-5, …, LEGION-37), each recording the session ses-<n>; two live claims of one role on
// LEGION-41; and the session ses-shared that the live architects of LEGION-42 and LEGION-43
// record. It writes the issues rows of LEGION-1 to LEGION-43 in their trees.
const ClaimsFixture = historyClaims + `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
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
analyze issues`

// The counts of ClaimsFixture.
const (
	// FixtureRetired is its retired claims, all of project legion.
	FixtureRetired = 10000
	// FixtureLive is its live claims of project legion.
	FixtureLive = 204
	// FixtureOther is its claims of project other.
	FixtureOther = 1000
	// FixtureLegion is every claim of project legion.
	FixtureLegion = FixtureRetired + FixtureLive
)

// PoisonClaims makes ClaimsFixture "poisoned": 500 of the retired claims of other issues carry a
// locator that names the tmux runtime and holds no tmux member, which the store's scanClaim
// refuses, so a statement that returns one of them to Go fails, naming its token.
const PoisonClaims = `update claims set locator = '{"runtime":"tmux","claim":"poisoned","incarnation":"1:2"}'::jsonb
	where token in (select token from claims where project = 'legion' and state = 'retired' order by token limit 500);
analyze claims`

// ProjectFixture writes "the project fixture": 2,500 claims of project legion on 500 issues
// (LEGION-1 to LEGION-500, five roles each), the 200 of LEGION-1 to LEGION-40 live and the rest
// retired, among 30,000 claims of 30 other projects, 1,000 each (alpha1 to alpha15, other, zeta16
// to zeta29), whose tokens sort before and after legion's, so a read of the whole table costs the
// planner more than claims_project, in the plan with the project's value and in the generic plan,
// which knows only that a project holds one claim in 31. At four to one over four other projects
// (10,000 claims), PostgreSQL 18.7 reads the project's fifth of a table this small in one
// sequential scan in both plans.
const ProjectFixture = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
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
analyze claims`

// The counts of ProjectFixture.
const (
	// ProjectLegion is its claims of project legion, ProjectLive the live ones among them.
	ProjectLegion = 2500
	ProjectLive   = 200
)
