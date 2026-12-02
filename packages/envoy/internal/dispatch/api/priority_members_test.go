package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore/prioritytest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestThePriorityMembersTriggersKeepEveryColumnTheyCopy holds the writes the projection
// listens to and the exact status set covered by its in-flight index.
func TestThePriorityMembersTriggersKeepEveryColumnTheyCopy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	// pg_trigger.tgtype stores the row, timing and event flags as a bit mask.
	const (
		row       = 1
		insert    = 4
		deleteRow = 8
		update    = 16
	)
	for _, want := range []struct {
		name, table string
		flags       int16
		columns     []string
	}{
		{"priority_members_issue_insert", "issues", row | insert, nil},
		{"priority_members_issue_parent", "issues", row | update, []string{"parent_key"}},
		{"priority_members_tuple", "priority_tuples", row | insert, nil},
		{"priority_members_issue_facts", "issues", row | update, []string{"claimed_by", "closed_at", "last_event_at", "last_event_at_seq", "last_seq", "project_key", "status"}},
		{"priority_members_issue_delete", "issues", row | deleteRow, nil},
	} {
		var flags int16
		var enabled string
		var columns []string
		err := database.Pool.QueryRow(ctx, `
			select t.tgtype, t.tgenabled::text, array(
				select a.attname::text from pg_attribute a
				where a.attrelid = t.tgrelid and a.attnum = any(t.tgattr)
				order by a.attname::text collate "C"
			)
			from pg_trigger t
			where t.tgrelid = $1::text::regclass and t.tgname = $2 and not t.tgisinternal
		`, want.table, want.name).Scan(&flags, &enabled, &columns)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			t.Errorf("missing trigger %s on %s", want.name, want.table)
		case err != nil:
			t.Errorf("read trigger %s on %s: %v", want.name, want.table, err)
		default:
			if flags != want.flags || (enabled != "O" && enabled != "A") {
				t.Errorf("trigger %s on %s: flags=%d enabled=%q, want an enabled AFTER ROW trigger with flags=%d", want.name, want.table, flags, enabled, want.flags)
			}
			if !slices.Equal(columns, want.columns) {
				t.Errorf("trigger %s on %s fires on columns %v, want %v", want.name, want.table, columns, want.columns)
			}
		}
	}

	var predicate *string
	err := database.Pool.QueryRow(ctx, `
		select pg_get_expr(indpred, indrelid) from pg_index
		where indrelid = 'issues'::regclass and indexrelid = to_regclass('issues_open_in_flight')
	`).Scan(&predicate)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Error("missing index issues_open_in_flight on issues")
		return
	}
	if err != nil {
		t.Fatalf("read index issues_open_in_flight: %v", err)
	}
	if predicate == nil {
		t.Fatal("index issues_open_in_flight has no predicate")
	}
	// PostgreSQL deparses IN on text as = ANY over an array of text literals.
	match := regexp.MustCompile(`^\(\(closed_at IS NULL\) AND \(status = ANY \(ARRAY\[(.*)\]\)\)\)$`).FindStringSubmatch(*predicate)
	if match == nil {
		t.Fatalf("index issues_open_in_flight predicate = %s, want open issues in exactly %v", *predicate, model.IssueStatusesInFlight)
	}
	var statuses []string
	for _, literal := range regexp.MustCompile(`'([^']+)'::text`).FindAllStringSubmatch(match[1], -1) {
		statuses = append(statuses, literal[1])
	}
	slices.Sort(statuses)
	wantStatuses := slices.Clone(model.IssueStatusesInFlight)
	slices.Sort(wantStatuses)
	if !slices.Equal(statuses, wantStatuses) {
		t.Errorf("index issues_open_in_flight predicate = %s, want exactly the statuses %v", *predicate, wantStatuses)
	}
}

// TestThePriorityMembersCarryTheProjectsOfEachChain holds the inputs to the reader's row
// policy: the nearest assertion and every project between it and the member, in either
// direction across project boundaries, before and after the writes that can change them.
func TestThePriorityMembersCarryTheProjectsOfEachChain(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "OPEN", "HUSH")
	const priority = "compiler"
	createTestPriority(t, handler, map[string]any{"id": priority, "title": "Compiler"}, "alice")
	states := []string{priority}

	hushRoot := seedPriorityIssue(t, handler, "HUSH", "Hidden assertion", "todo", "", states)
	openLeaf := seedPriorityIssue(t, handler, "OPEN", "Visible child of hidden assertion", "todo", hushRoot, nil)
	deepRoot := seedPriorityIssue(t, handler, "OPEN", "Visible assertion above two levels", "todo", "", states)
	hushMiddle := seedPriorityIssue(t, handler, "HUSH", "Hidden middle issue", "todo", deepRoot, nil)
	deepLeaf := seedPriorityIssue(t, handler, "OPEN", "Visible leaf below hidden middle issue", "todo", hushMiddle, nil)
	// Create this root last so its issue number is free in HUSH when it moves there.
	openRoot := seedPriorityIssue(t, handler, "OPEN", "Visible assertion above hidden child", "todo", "", states)
	hushLeaf := seedPriorityIssue(t, handler, "HUSH", "Hidden child of visible assertion", "todo", openRoot, nil)

	assertChain := func(t *testing.T, chain, key string, want ...string) {
		t.Helper()
		var stored, rebuilt []string
		if err := database.Pool.QueryRow(t.Context(), `
			select m.chain_projects, e.chain_projects
			from priority_members m join priority_members_expected() e using (issue_key, priority_id)
			where m.issue_key = $1 and m.priority_id = $2
		`, key, priority).Scan(&stored, &rebuilt); err != nil {
			t.Fatalf("chain %s, read chain_projects of %s: %v", chain, key, err)
		}
		if !slices.Equal(stored, want) {
			t.Fatalf("chain %s: %s chain_projects = %v, want %v", chain, key, stored, want)
		}
		if !slices.Equal(rebuilt, want) {
			t.Fatalf("chain %s: %s rebuilt chain_projects = %v, want %v", chain, key, rebuilt, want)
		}
	}
	check := func(t *testing.T) {
		t.Helper()
		prioritytest.CheckMembers(t, database.Pool, prioritytest.ExpectedMembers(prioritytest.ReadRawRows(t, database.Pool)))
	}
	if !t.Run("fixture", func(t *testing.T) {
		assertChain(t, "(a)", openLeaf, "HUSH", "OPEN")
		assertChain(t, "(b)", hushLeaf, "HUSH", "OPEN")
		assertChain(t, "(c)", deepLeaf, "HUSH", "OPEN")
		check(t)
	}) {
		return
	}

	patch := func(t *testing.T, key, field string, value any) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{field: value}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("patch %s %s: status=%d body=%s", key, field, response.Code, response.Body.String())
		}
	}
	for _, step := range []struct {
		name  string
		write func(*testing.T)
	}{
		{"parent-cleared", func(t *testing.T) { patch(t, openLeaf, "parent", nil) }},
		{"parent-set", func(t *testing.T) { patch(t, openLeaf, "parent", hushRoot) }},
		{"project-move", func(t *testing.T) {
			result, err := database.Pool.Exec(t.Context(), `update issues set project_key = 'HUSH' where key = $1`, openRoot)
			if err != nil || result.RowsAffected() != 1 {
				t.Fatalf("move %s to HUSH: %s, %v", openRoot, result, err)
			}
			assertChain(t, "(b) after project move", hushLeaf, "HUSH")
		}},
		{"parent-moved", func(t *testing.T) { patch(t, hushLeaf, "parent", hushMiddle) }},
		{"status", func(t *testing.T) { moveTestIssue(t, handler, deepLeaf, "in_progress", "alice") }},
		{"advance", func(t *testing.T) {
			patch(t, hushMiddle, "advances", states)
			assertChain(t, "(c) middle issue's own chain", hushMiddle, "HUSH")
			assertChain(t, "(b) leaf below nearest assertion", hushLeaf, "HUSH")
		}},
		{"retract", func(t *testing.T) { patch(t, hushMiddle, "advances", []string{}) }},
	} {
		if !t.Run(step.name, func(t *testing.T) {
			step.write(t)
			check(t)
		}) {
			break
		}
	}
}

// TestThePriorityMembersKeepingFunctionsRunAsTheirOwner checks that writes keep membership
// across the writer's row security boundary, but neither form of the read names an owner-run function.
func TestThePriorityMembersKeepingFunctionsRunAsTheirOwner(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	trace := &speedTrace{}
	readStore := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = trace
	})
	server := directServer(Deps{Store: readStore})
	readCtx := context.WithValue(ctx, countedRead{}, true)
	statements := make(map[string][]speedStatement, 2)
	for _, form := range []struct {
		name    string
		summary bool
	}{{"full", false}, {"summary", true}} {
		if _, _, err := server.readPriorities(readCtx, []string{}, form.summary); err != nil {
			t.Fatalf("read %s priorities: %v", form.name, err)
		}
		sent, _ := trace.take()
		if len(sent) == 0 {
			t.Fatalf("the trace saw no statements for the %s priorities read", form.name)
		}
		statements[form.name] = sent
	}

	rows, err := database.Pool.Query(ctx, `
		with keeping as (
			select oid from pg_proc
			where pronamespace = 'public'::regnamespace and starts_with(proname, 'priority_members_')
			union
			select tgfoid from pg_trigger
			where tgrelid in ('public.issues'::regclass, 'public.priority_tuples'::regclass)
				and starts_with(tgname, 'priority_members_')
		)
		select p.proname, p.oid::regprocedure::text, p.prosecdef, p.proconfig, k.oid is not null
		from pg_proc p left join keeping k on k.oid = p.oid
		where k.oid is not null or (p.pronamespace = 'public'::regnamespace and p.prosecdef)
		order by 2
	`)
	if err != nil {
		t.Fatalf("read the keeping functions and public owner-run functions: %v", err)
	}
	defer rows.Close()
	keeping := 0
	const searchPath = "search_path=pg_catalog, public"
	for rows.Next() {
		var name, signature string
		var definer, keepsMembers bool
		var settings []string
		if err := rows.Scan(&name, &signature, &definer, &settings, &keepsMembers); err != nil {
			t.Fatalf("read a function's security settings: %v", err)
		}
		if keepsMembers {
			keeping++
			if !definer {
				t.Errorf("%s runs as its invoker, want security definer", signature)
			}
			if !slices.Equal(settings, []string{searchPath}) {
				t.Errorf("%s sets %q, want exactly %q", signature, settings, searchPath)
			}
		}
		if definer {
			word := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(name) + `\b`)
			for form, sent := range statements {
				for i, statement := range sent {
					if word.MatchString(statement.sql) {
						t.Errorf("the %s priorities read's statement %d names owner-run function %s", form, i+1, signature)
					}
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the keeping functions and public owner-run functions: %v", err)
	}
	if keeping == 0 {
		t.Fatal("the migrated database holds no priority_members keeping functions")
	}
}

// TestAPriorityMembersRefreshReadsItsSubtreeAndNotTheTables holds the cost every create under a
// parent, reparent and advances write adds through the projection's triggers: a refresh of one
// leaf reads a few heap pages of issues and of priority_members, under the generic plan that a
// trigger's statements settle on, whatever the count of issues. Its statements once joined the
// subtree to both tables in forms the generic plan hashed, which read every page of each on
// every such write: 1,128 pages of issues and 1,211 of priority_members to refresh one leaf of a
// database of 28,049 issues.
func TestAPriorityMembersRefreshReadsItsSubtreeAndNotTheTables(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "CORE")
	for _, id := range []string{"compiler", "runtime"} {
		createTestPriority(t, handler, map[string]any{"id": id, "title": id, "description": "# Why\n\nWork for " + id + "."}, "alice")
	}
	member := seedPriorityIssue(t, handler, "CORE", "Member", "todo", "", []string{"compiler", "runtime"})
	// Enough issues that a read of a whole table is tens of pages, in a tree of four children to
	// an issue under the member, so each carries both priorities. The fan-out keeps the column's
	// statistics a deployment's: the generic plan estimates a step of the walk from the count of
	// distinct parents, and one parent of every issue would make it expect each step to return
	// the whole table, which no deployment's parent links make it expect.
	const issues = 4000
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, parent_key, created_by, created_at, updated_at, rank, last_seq)
		select 'CORE-' || (1000 + k), 'CORE', 1000 + k, 'Tree issue ' || k, 'todo',
		       case when k = 0 then $1 else 'CORE-' || (1000 + (k - 1) / 4) end,
		       (select created_by from issues where key = $1), now(), now(), lpad((1000 + k)::text, 8, '0') || '/tree', 0
		from generate_series(0, $2::int - 1) k
		order by k
	`, member, issues); err != nil {
		t.Fatalf("write the tree: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze issues, priority_members`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// A plpgsql statement runs under a plan made for its values for its first five executions
	// and may then settle on the generic one; this holds the generic plan from the first.
	if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_generic_plan`); err != nil {
		t.Fatal(err)
	}
	// The last issue of the tree, whose children would be numbers the tree does not reach.
	const leaf = "CORE-4999"
	if _, err := tx.Exec(ctx, `select public.priority_members_refresh($1) from generate_series(1, 6)`, leaf); err != nil {
		t.Fatalf("warm the refresh: %v", err)
	}
	// pg_stat_get_xact_blocks_fetched counts this transaction's reads of a relation's heap
	// pages, an index's apart, so a scan of a whole table shows as its page count.
	const fetched = `select pg_stat_get_xact_blocks_fetched('public.issues'::regclass), pg_stat_get_xact_blocks_fetched('public.priority_members'::regclass),
		pg_relation_size('public.issues') / 8192, pg_relation_size('public.priority_members') / 8192`
	var issuesBefore, membersBefore, issuesAfter, membersAfter, issuesPages, membersPages int64
	if err := tx.QueryRow(ctx, fetched).Scan(&issuesBefore, &membersBefore, &issuesPages, &membersPages); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select public.priority_members_refresh($1)`, leaf); err != nil {
		t.Fatalf("refresh the leaf: %v", err)
	}
	if err := tx.QueryRow(ctx, fetched).Scan(&issuesAfter, &membersAfter, &issuesPages, &membersPages); err != nil {
		t.Fatal(err)
	}
	issuesRead, membersRead := issuesAfter-issuesBefore, membersAfter-membersBefore
	t.Logf("a refresh of one leaf read %d of the %d heap pages of issues and %d of the %d of priority_members", issuesRead, issuesPages, membersRead, membersPages)
	if membersPages < 40 || issuesPages < 40 {
		t.Fatalf("the fixture's tables hold %d and %d pages, too few to tell a scan of either from its probes", issuesPages, membersPages)
	}
	const bound = 16
	if issuesRead > bound {
		t.Errorf("a refresh of one leaf read %d heap pages of issues, want at most %d: a statement of priority_members_refresh reads issues other than by its key", issuesRead, bound)
	}
	if membersRead > bound {
		t.Errorf("a refresh of one leaf read %d heap pages of priority_members, want at most %d: a statement of priority_members_refresh reads the projection other than by its key", membersRead, bound)
	}
}
