// Package claimseed holds the claims of a table of production's shape that the tests of
// internal/store and internal/daemon seed, as SQL: visible claims of the shape of INFRA's
// legion_infra.claims (Visible), the rounds of dead rows its claim writes leave (Round), and a
// bulk of retired claims, each on a done issue of another project (Retired), whose count makes the
// heap as large as a test needs. It imports no package of the module: internal/store's own tests
// import it, and internal/store cannot be its import.
package claimseed

import (
	"fmt"
	"strings"
)

// ClaimColumns are the columns the seed writes of each claim.
const ClaimColumns = `token, project, tree, issue, role, generation, session, session_file, state, failure,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by`

// WithoutAutovacuum sets autovacuum_enabled = false on every table and materialized view of the
// database it runs in, as that database's catalog lists them, and toast.autovacuum_enabled = false,
// which PostgreSQL sets on the relation's TOAST table and takes and ignores where it has none.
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

// Visible writes 18,642 claims of project infra: five roles on each of its issues numbered 1 to
// 3728 and two on issue 3729. The claims of each issue whose number ends in 00 to 17 are live, 3,415
// claims, about the live share of INFRA's table; half of those are suspended and the rest idle,
// working or launching, so IdlePods answers 342 issues. The trees: issue 1's tree holds issues 1 to
// 800 (4,000 claims), then four trees of 300 issues, fifteen of 80 and the rest of 13. Each
// root and each issue whose number ends in 7 has an architect, so a tree holds the root's architect
// and its children's. Each failure is padded to 896 characters, so a page holds about six claims,
// as on INFRA's table after the claims_reads migration rewrote it. Then claims is analyzed, as
// that migration's last statement did. It first takes every table out of autovacuum's reach
// (WithoutAutovacuum).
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
	// Rounds is the rounds the dead rows are written in (Round).
	Rounds = 20
	// Copies is the dead copies each live claim gets, each off its page: with the old version
	// each claim's own write leaves, claims_live holds fifteen entries for each live claim, about
	// as many as INFRA's held.
	Copies = 13
	// DeadBulk is the dead rows of issue 0 of project infra, which no read names, that make the heap 34
	// times the pages pg_class counts, as a heap that grew past its last analyze is.
	DeadBulk = 1630000
)

// Round is round r (0 to Rounds-1) of the dead rows: copy r+1 of each live claim where r is below
// Copies, and every Rounds-th of bulk dead rows from r+1, in one insert whose rows are ordered by a
// digest of their tokens, so the copies stand apart among the bulk; then a write of each claim
// whose token falls in round r's bucket, which moves its live version off its page. So the live
// versions spread over the heap, which a vacuum then cannot truncate. DeleteDead then deletes the
// copies and the bulk.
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

// DeleteDead deletes the dead rows' copies and bulk (Round).
const DeleteDead = `delete from claims where token like '%~%' or issue = 'INFRA-0'`

// Retired writes count done issues of project BULK, BULK-1 to BULK-<count>, each its own tree, and
// on each one visible retired claim: those on BULK-1 to BULK-<own> of project, a project token
// (claim.ProjectToken), the rest of project bulk. Each failure is padded as Visible pads them, so a
// page holds about six claims. A read of the live claims, of one tree's claims or of one project's
// issues reads none of them, while a concurrent build of an index of claims scans every page of
// the heap, so count sets how long each scan of such a build lasts. Some statements of the daemon's
// boot read the whole table, record.Postgres.RecentClaimIssues among them, which matches issues by
// a prefix no index serves, so count adds to the boot's reads too.
func Retired(count, own int, project string) string {
	if project == "" || strings.Trim(project, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
		panic(fmt.Sprintf("claimseed: %q is not a project token", project))
	}
	return fmt.Sprintf(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
select 'BULK-' || n, 'BULK-' || n, 'BULK', 'bulk issue', 'done', 1, 'done', lpad(n::text, 8, '0'), 0
from generate_series(1, %[1]d) as n;
insert into claims (`+ClaimColumns+`)
select format('legion-%%s-bulk-%%s-planner', p, n), p, 'BULK-' || n, 'BULK-' || n, 'planner', 1, 'ses-bulk-' || n, '', 'retired',
	repeat(md5(n::text), 28), 0, 0, 0, 0, ''
from generate_series(1, %[1]d) as n,
	lateral (select case when n <= %[2]d then '%[3]s' else 'bulk' end as p) as o`, count, own, project)
}
