package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var repairBootIssues = []struct{ key, status, parent string }{
	{"ACME-1", "done", ""},
	{"ACME-2", "backlog", "ACME-1"},
	{"ACME-3", "backlog", ""},
	{"ACME-4", "in_progress", "ACME-3"},
}

func TestTheParentStatusRepairValidatesTheProjectList(t *testing.T) {
	t.Parallel()

	t.Run("no project listed", func(t *testing.T) {
		database := closeOverAnOpenIssue(t)
		before := repairBootIssueRecord(t, database)
		process := startRepairBoot(t, database, nil)
		process.waitHealthy(t)
		if after := repairBootIssueRecord(t, database); after != before {
			t.Errorf("the boot with no project listed changed the issues, their comments or their events:\nbefore %s\nafter  %s", before, after)
		}
		requireRepairBootIssues(t, database, repairBootLoaded())
		requireRepairRule(t, process, false)
		stopRepairBoot(t, process)
	})

	t.Run("a project that no row has", func(t *testing.T) {
		database := closeOverAnOpenIssue(t)
		env := stepEnvironment(t, database)
		releaseResult(t, env, 0, "", "migrate")
		before := repairBootIssueRecord(t, database)
		env["DISPATCH_PARENT_STATUS_RULE_PROJECTS"] = "ACME,NOPE"
		releaseResult(t, env, 1, "NOPE", "migrate")
		process := stepProcess(t, database, env)
		process.WaitExit(t, "the refusal of a project that no row has")
		if code := process.Cmd.ProcessState.ExitCode(); code == 0 || !strings.Contains(process.Output.String(), "NOPE") {
			t.Errorf("Dispatch with DISPATCH_PARENT_STATUS_RULE_PROJECTS=ACME,NOPE exited %d, want a refusal that names NOPE:\n%s", code, process.Output.String())
		}
		if after := repairBootIssueRecord(t, database); after != before {
			t.Errorf("the refused step or boot changed the issues, their comments or their events:\nbefore %s\nafter  %s", before, after)
		}
	})
}

func closeOverAnOpenIssue(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, next_number) values ('ACME', 'Acme', 'alice', $1)`,
		len(repairBootIssues)+1); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	for index, issue := range repairBootIssues {
		if _, err := database.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, parent_key, created_by, rank, closed_at)
			values ($1, 'ACME', $2, $3, $4::text, nullif($5::text, ''), '{"kind":"user","id":"alice"}', $6,
			        case when $4::text = 'done' then now() end)
		`, issue.key, index+1, "Issue "+issue.key, issue.status, issue.parent, fmt.Sprintf("U%06d", index+1)); err != nil {
			t.Fatalf("load %s: %v", issue.key, err)
		}
	}
	return database
}

func repairBootLoaded() map[string]string {
	loaded := make(map[string]string, len(repairBootIssues))
	for _, issue := range repairBootIssues {
		loaded[issue.key] = issue.status + " " + cmp.Or(issue.parent, "-")
	}
	return loaded
}

func requireRepairBootIssues(t *testing.T, database *store.Store, want map[string]string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select key, status || ' ' || coalesce(parent_key, '-') from issues`)
	if err != nil {
		t.Fatalf("read the issues: %v", err)
	}
	got := map[string]string{}
	var key, issue string
	if _, err := pgx.ForEachRow(rows, []any{&key, &issue}, func() error {
		got[key] = issue
		return nil
	}); err != nil {
		t.Fatalf("read the issues: %v", err)
	}
	if !maps.Equal(got, want) {
		t.Errorf("the issues are %v, want %v", got, want)
	}
}

func requireRepairBootComments(t *testing.T, database *store.Store, keys ...string) {
	t.Helper()
	var commented []string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(issue_key order by issue_key), '{}') from comments
		where author ->> 'kind' = 'system' and author ->> 'id' = 'parent-status-rule'
	`).Scan(&commented); err != nil {
		t.Fatalf("read the repair's comments: %v", err)
	}
	if !slices.Equal(commented, keys) {
		t.Errorf("Dispatch's system actor commented on %q, want one comment on each of %q", commented, keys)
	}
}

func repairBootIssueRecord(t *testing.T, database *store.Store) string {
	t.Helper()
	var record string
	if err := database.Pool.QueryRow(context.Background(), `
		select jsonb_build_object(
			'issues', (select coalesce(jsonb_agg(jsonb_build_array(key, status, parent_key, last_seq) order by key), '[]') from issues),
			'comments', (select coalesce(jsonb_agg(to_jsonb(c) order by c.id), '[]') from comments c),
			'events', (select coalesce(jsonb_agg(to_jsonb(e) order by e.id), '[]') from events e)
		)::text
	`).Scan(&record); err != nil {
		t.Fatalf("read the issues, their comments and their events: %v", err)
	}
	return record
}

func startRepairBoot(t *testing.T, database *store.Store, env map[string]string) *dispatchProcess {
	t.Helper()
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: env})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s\n%s", dispatchOutputHeading, process.Output.String())
		}
	})
	return process
}

func requireRepairRule(t *testing.T, process *dispatchProcess, on bool) {
	t.Helper()
	answer := process.send(t, http.MethodPatch, "/api/v1/issues/ACME-3", `{"status":"done"}`, asUser(dispatchTestLogin))
	switch {
	case on && (answer.status != http.StatusConflict || answer.code() != "PARENT_STATUS_CONFLICT"):
		t.Errorf("with the rule in ACME, a close of ACME-3 over ACME-4 in work answered %s, want 409 PARENT_STATUS_CONFLICT", answer)
	case !on && answer.status != http.StatusOK:
		t.Errorf("with the rule in no project, a close of ACME-3 over ACME-4 in work answered %s, want 200", answer)
	}
}

func stopRepairBoot(t *testing.T, process *dispatchProcess) {
	t.Helper()
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
	if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("Dispatch exited %d after SIGTERM, want 0", code)
	}
}
