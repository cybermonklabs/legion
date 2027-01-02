package store

import (
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const checkResultsOlderThanRoleRuleVersion = 20261231220300

// TestTheKeyFillGetsPastAResultThatALaterRuleForbids stores a result as an earlier release did, before the rule on its role.
// Without the migration the fill stops at it. The result keeps its role, and the rule still refuses that role to a new one.
func TestTheKeyFillGetsPastAResultThatALaterRuleForbids(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, checkResultsOlderThanRoleRuleVersion-1)
	seedContentProjects(t, database)
	var rule string
	if err := database.Pool.QueryRow(ctx, `select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'public.check_results'::regclass and conname = 'check_results_role_check'`).Scan(&rule); err != nil {
		t.Fatalf("read the rule on a result's role: %v", err)
	}
	changeRow(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ('a0000000-0000-4000-8000-000000000001', 'KEYCASE-1', 'SEEDA', 'verification', 'verification.md', 'doc', '{"kind":"user","id":"carol"}')`)
	changeRow(t, database, `alter table check_results drop constraint check_results_role_check`)
	changeRow(t, database, `set session_replication_role = replica;
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, created_at)
			select 'KEYCASE-1', 'KEYCASE-1', 'a0000000-0000-4000-8000-000000000001', 'c' || n, 1, 'digest', role, repeat('a', 40), 'pass', '{"kind":"user","id":"carol"}', '2026-11-29T00:00:00Z'
			from unnest(array['controller', 'tester', '']) with ordinality stored (role, n);
		reset session_replication_role`)
	changeRow(t, database, `alter table check_results add constraint check_results_role_check `+rule)
	fill := func() error {
		return database.fillKeys(ctx, discardLog, RowSecurityClasses, []keyFill{{table: "check_results"}})
	}
	if err := fill(); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Fatalf("before the migration the fill answers %v, want the refusal of the role", err)
	}

	migrateAbove(t, database, checkResultsOlderThanRoleRuleVersion-1, checkResultsOlderThanRoleRuleVersion+1)
	if err := fill(); err != nil {
		t.Fatalf("after the migration the fill answers %v", err)
	}
	contentWant(t, database, `select string_agg(quote_literal(role), ' ' order by check_block_id) from check_results`, `'controller' 'tester' ''`)
	contentWant(t, database, `select count(*)::text from check_results t where `+RowSecurityClasses.unfilledRow("check_results", "t"), "0")
	contentWant(t, database, `select convalidated::text from pg_constraint where conrelid = 'public.check_results'::regclass and conname = 'check_results_role_check'`, "true")
	if _, err := database.Pool.Exec(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		select issue_key, check_issue_key, check_artifact_id, 'c4', check_version, check_sha256, role, commit_sha, verdict, actor from check_results where role = 'controller'`); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Errorf("a new result with the role controller is answered %v, want the refusal of the role", err)
	}
}
