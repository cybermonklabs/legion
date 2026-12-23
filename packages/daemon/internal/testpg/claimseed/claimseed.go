package claimseed

import (
	"fmt"
	"strings"
)

const ClaimColumns = `token, project, tree, issue, role, generation, session, session_file, state, failure,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by`

const WithoutAutovacuum = `do $$
declare
	relation regclass;
begin
	for relation in select c.oid from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'm') and n.nspname not in ('pg_catalog', 'information_schema')
	loop
		execute format('alter table %s set (autovacuum_enabled = false, toast.autovacuum_enabled = false)', relation);
	end loop;
end $$`

const Visible = WithoutAutovacuum + ";\n" + `insert into claims (` + ClaimColumns + `)
select format('legion-infra-infra-%s-%s', i, role), 'infra', 'INFRA-' || root, 'INFRA-' || i, role, 1, 'ses-' || n, '',
	case when not live then 'retired' when i % 2 = 0 then 'suspended'
		else (array['idle', 'idle', 'idle', 'working', 'launching'])[n % 5 + 1] end,
	repeat(md5(n::text), 28), 0, 0, 0, 0, case when live and i % 2 = 0 then 'operator' else '' end
from generate_series(0, 18641) as n,
	lateral (select n / 5 + 1 as i) as a,
	lateral (select case when i <= 800 then 1
			when i <= 2000 then 801 + (i - 801) / 300 * 300
			when i <= 3200 then 2001 + (i - 2001) / 80 * 80
			else 3201 + (i - 3201) / 13 * 13 end as root,
		i % 100 < 18 as live) as b,
	lateral (select case when n % 5 = 0 and (i = root or i % 10 = 7) then 'architect'
		else (array['merger', 'planner', 'implementer', 'tester', 'reviewer'])[n % 5 + 1] end as role) as c;
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
select distinct issue, tree, 'INFRA', 'issue', 'implementing', 1, 'in_progress', lpad(substr(issue, 7), 8, '0'), 0 from claims;
analyze claims;
analyze issues`

const (
	Rounds   = 20
	Copies   = 13
	DeadBulk = 1630000
)

func Round(r, bulk int) string {
	var parts []string
	if r < Copies {
		parts = append(parts, fmt.Sprintf(`select format('%%s~%%s', token, %d), project, tree, issue, role, session, state, failure, suspended_by
		from claims where not retired and token not like '%%~%%' and issue <> 'INFRA-0'`, r+1))
	}
	if bulk > 0 {
		parts = append(parts, fmt.Sprintf(`select 'legion-infra-infra-0-bulk-' || n, 'infra', 'INFRA-0', 'INFRA-0', 'planner', '', 'retired', repeat(md5(n::text), 56), ''
		from generate_series(%d, %d, %d) as n`, r+1, bulk, Rounds))
	}
	insert := ""
	if len(parts) > 0 {
		insert = `insert into claims (` + ClaimColumns + `)
select token, project, tree, issue, role, 1, session, '', state, failure, 0, 0, 0, 0, suspended_by from (
	` + strings.Join(parts, "\n\tunion all\n\t") + `
) as dead (token, project, tree, issue, role, session, state, failure, suspended_by) order by md5(token);
`
	}
	return insert + fmt.Sprintf(`update claims set generation = generation + 1
	where token not like '%%~%%' and issue <> 'INFRA-0' and abs(hashtext(token)) %% %d = %d`, Rounds, r)
}

const DeleteDead = `delete from claims where token like '%~%' or issue = 'INFRA-0'`

func Retired(count int) string {
	return fmt.Sprintf(`insert into claims (`+ClaimColumns+`)
select format('legion-bulk-bulk-%%s-planner', n), 'bulk', 'BULK-' || n, 'BULK-' || n, 'planner', 1, 'ses-bulk-' || n, '', 'retired',
	repeat(md5(n::text), 28), 0, 0, 0, 0, ''
from generate_series(1, %d) as n`, count)
}
