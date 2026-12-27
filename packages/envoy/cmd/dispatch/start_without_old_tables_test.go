package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var replacedTables = []string{
	"merge_bot_judgements", "merge_bot_outcome_claims", "merge_bot_staging_claims", "merge_bot_staging_prefixes",
	"merge_bot_tree_claims", "merge_window_queues", "pull_request_deploys", "pull_request_texts",
	"route_roster_session_projects", "session_projects", "session_projects_filled", "session_reached_projects",
}

func dropReplacedTables(t *testing.T, db *store.Store) {
	t.Helper()
	migrateSQL(t, db, `do $$
	declare
		copying record;
		replaced constant text[] := array['`+strings.Join(replacedTables, `', '`)+`'];
	begin
		for copying in
			select t.tgname, t.tgrelid::regclass as owner_table
			from pg_trigger t join pg_proc p on p.oid = t.tgfoid
			where not t.tgisinternal and p.prosrc ~ ('\m(' || array_to_string(replaced, '|') || ')\M')
		loop
			execute format('drop trigger %I on %s', copying.tgname, copying.owner_table);
		end loop;
		execute 'drop table ' || array_to_string(replaced, ', ') || ' cascade';
	end $$`)
}

// The release after this one drops these tables while servers of this release still start and serve.
func TestAServerStartsAndServesOnceTheReplacedTablesAreGone(t *testing.T) {
	t.Parallel()
	const missingRelation = "SQLSTATE 42P01"
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	dropReplacedTables(t, db)
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	p.createProject(t, "GONE", "Without the old tables")
	issue, _ := p.createIssueIn(t, "GONE", "Written after the drop", "# Spec\n\nA passage.")
	p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", `{"body":"written after the drop"}`, http.StatusCreated)
	p.call(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"status":"done"}`, http.StatusOK)
	p.call(t, http.MethodGet, "/api/v1/issues/"+issue, "", http.StatusOK)
	p.Terminate(t)
	releaseProcessExit(t, p.Process, 0)
	if out := p.Output.String(); strings.Contains(out, missingRelation) {
		t.Fatalf("the server asked for a table that is gone:\n%s", out)
	}
}
