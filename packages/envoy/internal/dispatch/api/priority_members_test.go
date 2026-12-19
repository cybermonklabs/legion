package api

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore/prioritytest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// priorityMembersKeepingFunctions are the functions that keep priority_members, each as its
// regprocedure prints it: the function of each trigger on issues and on priority_tuples that
// writes the table or marks the transaction to take its lock exclusive, and each function those
// call, to every depth. Each runs as its owner with search_path pinned to pg_catalog, public, and
// grants PUBLIC no EXECUTE (store migration 20261218171509): a writer's row security then hides no
// issue from the projection, no setting of the writer's session changes what a name in a body
// names, and no role but the owner calls one with the owner's rights.
var priorityMembersKeepingFunctions = []string{
	"issues_priority_members_delete()",
	"issues_priority_members_fields()",
	"issues_priority_members_pair()",
	"issues_priority_members_rank()",
	"issues_priority_members_recompute()",
	"priority_members_lock()",
	"priority_members_lock_shared()",
	"priority_members_mark_exclusive()",
	"priority_members_recompute(text[],text,boolean)",
	"priority_members_trigger_lock(text,boolean)",
	"priority_tuples_priority_members_recompute()",
}

// keepingFunctionSearchPath is the one setting each keeping function carries, as proconfig
// stores it.
const keepingFunctionSearchPath = "search_path=pg_catalog, public"

// plpgsqlNoise is what a function body holds that names nothing it runs: a line comment, a block
// comment and a string literal, which keepingFunctionText blanks before it reads the body's
// calls and tables.
var plpgsqlNoise = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/|'(?:[^']|'')*'`)

// keepingFunctionCall is a call in a body: a name, qualified by public or by nothing, before an
// opening parenthesis. A name another schema qualifies (pg_catalog.hashtext) is not one.
var keepingFunctionCall = regexp.MustCompile(`(?i)(?:^|[^\w.$])(?:public\s*\.\s*)?([a-z_][a-z0-9_$]*)\s*\(`)

// keepingFunctionWrite is a statement of a body that writes priority_members.
var keepingFunctionWrite = regexp.MustCompile(`(?i)\b(?:insert\s+into|update|delete\s+from)\s+(?:public\s*\.\s*)?priority_members\b`)

// keepingFunctionRelation is a relation a body reads or writes after from, join, update or into,
// with the dot that follows a schema's name where the name is a schema's.
var keepingFunctionRelation = regexp.MustCompile(`(?i)\b(?:from|join|update|into)\s+([a-z_][a-z0-9_$]*)(\s*\.)?`)

// schemaFunction is one function of the public schema as the inventory reads it: its name, its
// signature as regprocedure prints it, its body with plpgsqlNoise blanked, whether it runs as its
// owner (prosecdef), its settings (proconfig) and whether its ACL, or the default one where it
// holds none, grants EXECUTE to PUBLIC.
type schemaFunction struct {
	name, signature, body string
	definer               bool
	config                []string
	publicExecute         bool
}

// TestThePriorityMembersKeepingFunctionsRunAsTheirOwner reads, on a store with every migration
// applied, every trigger on public.issues and public.priority_tuples, and the functions each
// trigger's function calls, followed through each body until no new one appears. A trigger keeps
// priority_members where its function runs priority_members_mark_exclusive or a function it
// reaches writes the table, and the functions those triggers reach are held to
// priorityMembersKeepingFunctions exactly, so a new one fails here by name. Each is held to
// security definer, to proconfig exactly keepingFunctionSearchPath, to granting EXECUTE to no
// PUBLIC, and to naming each table of the schema it reads or writes with the schema. Then it reads
// both forms of the priorities read (readPriorities) under each of the three states the records of
// its two fills give it (the membership's fill not done, the fields' not done, and both done),
// which between them send each of its walk, issue-field and stored texts, and holds that no
// statement either form sends names a function of the schema that runs as its owner, so the read
// itself runs as its caller.
//
// Negative controls: 20261218171509 without the revoke of one keeping function fails naming it
// ("grants EXECUTE to PUBLIC"); one keeping function altered to security invoker there fails
// naming it ("runs as its invoker"); one unqualified issues in a body fails naming the function
// and issues.
func TestThePriorityMembersKeepingFunctionsRunAsTheirOwner(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)

	functions := map[string][]schemaFunction{}
	rows, err := database.Pool.Query(ctx, `
		select p.proname, p.oid::regprocedure::text, p.prosrc, p.prosecdef, coalesce(p.proconfig, '{}'),
		       exists (
		           select 1 from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a
		           where a.grantee = 0 and a.privilege_type = 'EXECUTE')
		from pg_proc p
		where p.pronamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatalf("read the schema's functions: %v", err)
	}
	var function schemaFunction
	if _, err := pgx.ForEachRow(rows, []any{&function.name, &function.signature, &function.body, &function.definer, &function.config, &function.publicExecute}, func() error {
		function.body = plpgsqlNoise.ReplaceAllString(function.body, " ")
		functions[function.name] = append(functions[function.name], function)
		return nil
	}); err != nil {
		t.Fatalf("read the schema's functions: %v", err)
	}
	rows, err = database.Pool.Query(ctx, `
		select relname from pg_class
		where relnamespace = 'public'::regnamespace and relkind in ('r', 'p', 'v', 'm', 'f')`)
	if err != nil {
		t.Fatalf("read the schema's tables: %v", err)
	}
	tableNames, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the schema's tables: %v", err)
	}
	rows, err = database.Pool.Query(ctx, `
		select t.tgname, c.relname, p.proname
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal and t.tgrelid in ('public.issues'::regclass, 'public.priority_tuples'::regclass)
		order by c.relname, t.tgname`)
	if err != nil {
		t.Fatalf("read the triggers on issues and priority_tuples: %v", err)
	}
	type trigger struct{ name, table, function string }
	var tgName, tgTable, tgFunction string
	var triggers []trigger
	if _, err := pgx.ForEachRow(rows, []any{&tgName, &tgTable, &tgFunction}, func() error {
		triggers = append(triggers, trigger{tgName, tgTable, tgFunction})
		return nil
	}); err != nil {
		t.Fatalf("read the triggers on issues and priority_tuples: %v", err)
	}

	// reached is every function of the schema name's bodies call, to every depth, name included.
	reached := func(name string) []string {
		seen := map[string]bool{name: true}
		for next := []string{name}; len(next) > 0; {
			current := next[0]
			next = next[1:]
			for _, f := range functions[current] {
				for _, call := range keepingFunctionCall.FindAllStringSubmatch(f.body, -1) {
					callee := strings.ToLower(call[1])
					if _, schema := functions[callee]; schema && !seen[callee] {
						seen[callee] = true
						next = append(next, callee)
					}
				}
			}
		}
		return slices.Sorted(maps.Keys(seen))
	}
	keeping := map[string]bool{}
	var keepers []string
	for _, tg := range triggers {
		closure := reached(tg.function)
		keeps := tg.function == "priority_members_mark_exclusive" || slices.ContainsFunc(closure, func(name string) bool {
			return slices.ContainsFunc(functions[name], func(f schemaFunction) bool { return keepingFunctionWrite.MatchString(f.body) })
		})
		if !keeps {
			continue
		}
		keepers = append(keepers, tg.table+"."+tg.name)
		for _, name := range closure {
			keeping[name] = true
		}
	}
	t.Logf("the triggers that keep priority_members: %v", keepers)
	var found []string
	for name := range keeping {
		for _, f := range functions[name] {
			found = append(found, f.signature)
		}
	}
	slices.Sort(found)
	if !slices.Equal(found, priorityMembersKeepingFunctions) {
		t.Errorf("the functions that keep priority_members are %v, want %v: a function missing from the list keeps the table without its review, and one listed and not found no longer keeps it",
			found, priorityMembersKeepingFunctions)
	}
	tables := map[string]bool{}
	for _, table := range tableNames {
		tables[table] = true
	}
	for _, name := range slices.Sorted(maps.Keys(keeping)) {
		for _, f := range functions[name] {
			if !f.definer {
				t.Errorf("%s runs as its invoker, want security definer: a writer's row security would hide issues from it", f.signature)
			}
			if !slices.Equal(f.config, []string{keepingFunctionSearchPath}) {
				t.Errorf("%s sets %q, want exactly [%s]", f.signature, f.config, keepingFunctionSearchPath)
			}
			if f.publicExecute {
				t.Errorf("%s grants EXECUTE to PUBLIC, want it revoked: any role could call it with its owner's rights", f.signature)
			}
			for _, relation := range keepingFunctionRelation.FindAllStringSubmatch(f.body, -1) {
				if relation[2] == "" && tables[strings.ToLower(relation[1])] {
					t.Errorf("%s names the table %s without its schema: %q", f.signature, relation[1], strings.TrimSpace(relation[0]))
				}
			}
		}
	}

	// ownerRun names, by a word of its own, each function of the schema that runs as its owner.
	type ownerRun struct {
		signature string
		named     *regexp.Regexp
	}
	var ownerRuns []ownerRun
	for name, overloads := range functions {
		for _, f := range overloads {
			if f.definer {
				ownerRuns = append(ownerRuns, ownerRun{f.signature, regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(name) + `\b`)})
			}
		}
	}
	trace := &speedTrace{}
	readStore := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = trace
	})
	readCtx := context.WithValue(ctx, countedRead{}, true)
	sentTexts := map[string]bool{}
	for _, state := range []struct {
		name            string
		members, fields bool
	}{
		{"the membership's fill not done", false, true},
		{"the fields' fill not done", true, false},
		{"every fill done", true, true},
	} {
		for _, record := range []struct {
			table string
			done  bool
		}{{"priority_members_fill", state.members}, {"priority_members_fields_fill", state.fields}} {
			if _, err := database.Pool.Exec(ctx, `update public.`+record.table+` set done = $1`, record.done); err != nil {
				t.Fatalf("%s: set the record of %s done = %t: %v", state.name, record.table, record.done, err)
			}
		}
		server := directServer(Deps{Store: readStore})
		for _, form := range []struct {
			name    string
			summary bool
		}{{"full", false}, {"summary", true}} {
			if _, _, err := server.readPriorities(readCtx, []string{}, form.summary); err != nil {
				t.Fatalf("%s: read the %s priorities: %v", state.name, form.name, err)
			}
			sent, _ := trace.take()
			if len(sent) == 0 {
				t.Fatalf("%s: the trace saw no statement of the %s priorities read", state.name, form.name)
			}
			sentTexts[sent[len(sent)-1].sql] = true
			for i, statement := range sent {
				for _, run := range ownerRuns {
					if run.named.MatchString(statement.sql) {
						t.Errorf("%s: statement %d of the %s priorities read names %s, which runs as its owner", state.name, i+1, form.name, run.signature)
					}
				}
			}
		}
	}
	for _, text := range []struct{ name, sql string }{
		{"priorityReadWalkQuery", priorityReadWalkQuery}, {"prioritySummaryWalkQuery", prioritySummaryWalkQuery},
		{"priorityReadIssuesQuery", priorityReadIssuesQuery}, {"prioritySummaryIssuesQuery", prioritySummaryIssuesQuery},
		{"priorityReadQuery", priorityReadQuery}, {"prioritySummaryQuery", prioritySummaryQuery},
	} {
		if !sentTexts[text.sql] {
			t.Errorf("no state of the fills made the read send %s, so the trace holds nothing of it", text.name)
		}
	}
}

// TestThePriorityMembersCarryTheirMemberIssuesProject writes, through the routes, projects OPEN and
// HUSH and three chains of one priority across them: (a) an issue of HUSH that states the priority
// over an issue of OPEN, (b) an issue of OPEN that states it over an issue of HUSH, and (c) an
// issue of OPEN that states it over an issue of HUSH over an issue of OPEN. Each fill's record
// reads done before the first write, as a filled deployment's does, so the triggers write every
// row. Before and after each write kind - a parent cleared, a parent set, a move of the issue that
// states the priority in (b) to another project in SQL (no route moves an issue's project), a
// parent moved, a status, a close, the priority stated on the middle issue of (c) and retracted
// there - each row of priority_members carries its member issue's project, the one a separate read
// of issues gives; the issue of OPEN in (a) has its row of the priority wherever it has its parent,
// so a row-security policy that reads each row's project counts it under the priority for a reader
// of OPEN; every row equals what prioritytest computes in Go from the base tables; and
// graphcensus.CensusPriorityMembers reads no difference.
//
// Negative control: priority_members_recompute writing each row with the project of the nearest
// issue that states the priority instead of the member issue's fails at parent-set, at chain (a),
// whose top issue is of HUSH: `chain (a): OPEN-1's row of compiler carries project HUSH, its
// issue's is OPEN`. The fixture passes it, since the status move of each of its issues writes that
// issue's own project onto its rows (issues_priority_members_fields).
func TestThePriorityMembersCarryTheirMemberIssuesProject(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	fillPriorityMembers(t, database)
	createTestProject(t, handler, "OPEN", "HUSH")
	const priority = "compiler"
	createTestPriority(t, handler, map[string]any{"id": priority, "title": "Compiler"}, "alice")
	states := []string{priority}

	hushRoot := seedPriorityIssue(t, handler, "HUSH", "Hidden issue that states the priority", "todo", "", states)
	openLeaf := seedPriorityIssue(t, handler, "OPEN", "Visible child of the hidden issue", "todo", hushRoot, nil)
	deepRoot := seedPriorityIssue(t, handler, "OPEN", "Visible issue that states the priority two levels up", "todo", "", states)
	hushMiddle := seedPriorityIssue(t, handler, "HUSH", "Hidden middle issue", "todo", deepRoot, nil)
	deepLeaf := seedPriorityIssue(t, handler, "OPEN", "Visible leaf below the hidden middle issue", "todo", hushMiddle, nil)
	// Written last of OPEN's issues, so its number is free in HUSH when it moves there.
	openRoot := seedPriorityIssue(t, handler, "OPEN", "Visible issue that states the priority above a hidden child", "todo", "", states)
	hushLeaf := seedPriorityIssue(t, handler, "HUSH", "Hidden child of the visible issue", "todo", openRoot, nil)

	// chains are the issues of each chain as the fixture writes them, top first, in the order
	// requireOwnProjects reads their rows.
	chains := []struct {
		name string
		keys []string
	}{
		{"(a)", []string{hushRoot, openLeaf}},
		{"(b)", []string{openRoot, hushLeaf}},
		{"(c)", []string{deepRoot, hushMiddle, deepLeaf}},
	}
	var keys []string
	for _, chain := range chains {
		keys = append(keys, chain.keys...)
	}
	requireOwnProjects := func(t *testing.T) {
		t.Helper()
		issueProjects := map[string]string{}
		var key, project string
		rows, err := database.Pool.Query(t.Context(), `select key, project_key from public.issues where key = any($1)`, keys)
		if err != nil {
			t.Fatalf("read the projects of the fixture's issues: %v", err)
		}
		if _, err := pgx.ForEachRow(rows, []any{&key, &project}, func() error {
			issueProjects[key] = project
			return nil
		}); err != nil {
			t.Fatalf("read the projects of the fixture's issues: %v", err)
		}
		stored := map[string]*string{}
		var rowProject *string
		rows, err = database.Pool.Query(t.Context(), `
			select issue_key, project_key from public.priority_members where priority_id = $1`, priority)
		if err != nil {
			t.Fatalf("read the rows of %s: %v", priority, err)
		}
		if _, err := pgx.ForEachRow(rows, []any{&key, &rowProject}, func() error {
			stored[key] = rowProject
			return nil
		}); err != nil {
			t.Fatalf("read the rows of %s: %v", priority, err)
		}
		for _, chain := range chains {
			for _, key := range chain.keys {
				carried, found := stored[key]
				if !found {
					continue
				}
				delete(stored, key)
				if carried == nil || *carried != issueProjects[key] {
					text := "null"
					if carried != nil {
						text = *carried
					}
					t.Fatalf("chain %s: %s's row of %s carries project %s, its issue's is %s", chain.name, key, priority, text, issueProjects[key])
				}
			}
		}
		if len(stored) != 0 {
			t.Fatalf("priority_members holds rows of %s for issues of no chain: %v", priority, slices.Sorted(maps.Keys(stored)))
		}
	}
	requireOpenLeafCounted := func(t *testing.T, counted bool) {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*) from public.priority_members where issue_key = $1 and priority_id = $2`, openLeaf, priority).Scan(&rows); err != nil {
			t.Fatalf("count the rows of %s: %v", openLeaf, err)
		}
		switch {
		case counted && rows != 1:
			t.Fatalf("chain (a): %s, the issue of OPEN under the issue of HUSH that states %s, has %d rows of it, want 1: a reader of OPEN would count it under no priority",
				openLeaf, priority, rows)
		case !counted && rows != 0:
			t.Fatalf("%s has %d rows of %s with no parent, want none", openLeaf, rows, priority)
		}
	}
	check := func(t *testing.T, openLeafCounted bool) {
		t.Helper()
		requireOwnProjects(t)
		requireOpenLeafCounted(t, openLeafCounted)
		prioritytest.CheckStoredMembers(t, database.Pool)
		report, err := graphcensus.CensusPriorityMembers(t.Context(), database)
		if err != nil {
			t.Fatalf("take the census of priority_members: %v", err)
		}
		if !report.Equal() {
			var lines bytes.Buffer
			report.Write(&lines)
			t.Errorf("the census of priority_members reads a difference:\n%s", lines.String())
		}
	}
	if !t.Run("fixture", func(t *testing.T) { check(t, true) }) {
		return
	}

	patch := func(t *testing.T, key, field string, value any) {
		t.Helper()
		mustPriorityWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{field: value}, http.StatusOK)
	}
	for _, step := range []struct {
		name            string
		write           func(*testing.T)
		openLeafCounted bool
	}{
		{"parent-cleared", func(t *testing.T) { patch(t, openLeaf, "parent", nil) }, false},
		{"parent-set", func(t *testing.T) { patch(t, openLeaf, "parent", hushRoot) }, true},
		{"project-move", func(t *testing.T) {
			result, err := database.Pool.Exec(t.Context(), `update public.issues set project_key = 'HUSH' where key = $1`, openRoot)
			if err != nil || result.RowsAffected() != 1 {
				t.Fatalf("move %s to HUSH: %s, %v", openRoot, result, err)
			}
		}, true},
		{"parent-moved", func(t *testing.T) { patch(t, hushLeaf, "parent", hushMiddle) }, true},
		{"status", func(t *testing.T) { moveTestIssue(t, handler, deepLeaf, "in_progress", "alice") }, true},
		{"close", func(t *testing.T) { moveTestIssue(t, handler, deepLeaf, "done", "alice") }, true},
		{"advance", func(t *testing.T) { patch(t, hushMiddle, "advances", states) }, true},
		{"retract", func(t *testing.T) { patch(t, hushMiddle, "advances", []string{}) }, true},
	} {
		if !t.Run(step.name, func(t *testing.T) {
			step.write(t)
			check(t, step.openLeafCounted)
		}) {
			break
		}
	}
}
