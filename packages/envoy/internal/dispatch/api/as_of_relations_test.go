// as_of_relations_test.go holds the relation inventory of a read at a cut (by the plan's
// decisions 1 and 2): each statement that an answers route sends at a cut reads a shadowed
// table by its bare name only through its shadow. Outside the shadows it reads only a table that
// the shadows read, or a table that asof.MachineryTables or asof.CutReadTables lists with its
// reason. The test reads every row of the t-routes harness on that harness's rig and world
// (as_of_equality_test.go).
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const asOfProbeRaise = "asof_probe: "

const asOfProbeViews = `select distinct v.relname, t.relname
	from pg_depend d
	join pg_rewrite r on r.oid = d.objid
	join pg_class v on v.oid = r.ev_class
	join pg_class t on t.oid = d.refobjid
	where d.classid = 'pg_rewrite'::regclass and d.refclassid = 'pg_class'::regclass
	  and v.relnamespace = 'public'::regnamespace and t.relnamespace = 'public'::regnamespace
	  and v.relkind in ('v', 'm') and t.oid <> v.oid`

func createAsOfProbe(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	rows, err := database.Pool.Query(ctx, asOfProbeViews)
	if err != nil {
		t.Fatalf("read the views of public: %v", err)
	}
	views, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var read [2]string
		err := row.Scan(&read[0], &read[1])
		return read, err
	})
	if err != nil {
		t.Fatalf("read the views of public: %v", err)
	}
	reaches := map[string][]string{}
	for _, table := range asof.ShadowedTables() {
		reaches[table] = []string{table}
	}
	for grown := true; grown; {
		grown = false
		for _, read := range views {
			view, relation := read[0], read[1]
			for _, table := range reaches[relation] {
				if !slices.Contains(reaches[view], table) {
					reaches[view] = append(reaches[view], table)
					grown = true
				}
			}
		}
	}

	statements := []string{
		`create schema asof_probe`,
		`create function asof_probe.fail(relation text) returns boolean language plpgsql immutable as $$
begin
	raise exception '` + asOfProbeRaise + `% is read by its bare name outside the shadows', relation;
end
$$`,
	}
	for _, relation := range slices.Sorted(maps.Keys(reaches)) {
		named := relation
		if tables := reaches[relation]; !slices.Equal(tables, []string{relation}) {
			slices.Sort(tables)
			named = relation + " (a view of " + strings.Join(tables, ", ") + ")"
		}
		statements = append(statements, fmt.Sprintf(`create view %s as select * from %s where asof_probe.fail('%s')`,
			pgx.Identifier{"asof_probe", relation}.Sanitize(), pgx.Identifier{"public", relation}.Sanitize(),
			strings.ReplaceAll(named, "'", "''")))
	}
	for _, statement := range statements {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("make the probe: %s: %v", statement, err)
		}
	}
}

type asOfProbeRead struct {
	route, caller, target string
}

func (r asOfProbeRead) String() string {
	if r.route == "" {
		return "a statement on a context that no read of the test marked"
	}
	return r.route + " as " + r.caller + ", " + r.target
}

type probedRead struct{}

type probedStatementKey struct{}

type probedStatement struct {
	sql   string
	args  []any
	read  asOfProbeRead
	atCut bool
	err   error
}

type relationProbe struct {
	shadowsFirst *regexp.Regexp
	mu           sync.Mutex
	statements   []*probedStatement
	taken        int
	probing      sync.Map
}

func newRelationProbe() *relationProbe {
	return &relationProbe{shadowsFirst: regexp.MustCompile(`(?is)^(?:\s|--[^\n]*|/\*.*?\*/)*with\s+(?:recursive\s+)?(?:` +
		strings.Join(asof.ShadowedTables(), "|") + `)\s+as\s+not\s+materialized\s+\(`)}
}

func (p *relationProbe) prepare(ctx context.Context, conn *pgx.Conn) (bool, error) {
	marked := ctx.Value(probedRead{}) != nil
	if _, probing := p.probing.Load(conn); probing == marked {
		return true, nil
	}
	statement := "reset search_path"
	if marked {
		statement = "set search_path = asof_probe, public"
	}
	if _, err := conn.PgConn().Exec(ctx, statement).ReadAll(); err != nil {
		p.probing.Delete(conn)
		return false, fmt.Errorf("the probe's %s: %w", statement, err)
	}
	if marked {
		p.probing.Store(conn, struct{}{})
	} else {
		p.probing.Delete(conn)
	}
	return true, nil
}

func (p *relationProbe) record(ctx context.Context, sql string, args []any) *probedStatement {
	read, marked := ctx.Value(probedRead{}).(asOfProbeRead)
	if !marked && !p.shadowsFirst.MatchString(sql) {
		return nil
	}
	_, atCut := asof.CutFrom(ctx)
	statement := &probedStatement{sql: sql, args: args, read: read, atCut: atCut}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statements = append(p.statements, statement)
	return statement
}

func (p *relationProbe) ended(statement *probedStatement, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	statement.err = err
}

func (p *relationProbe) recorded() []probedStatement {
	p.mu.Lock()
	defer p.mu.Unlock()
	return probedCopies(p.statements)
}

func (p *relationProbe) take() []probedStatement {
	p.mu.Lock()
	defer p.mu.Unlock()
	statements := probedCopies(p.statements[p.taken:])
	p.taken = len(p.statements)
	return statements
}

func probedCopies(statements []*probedStatement) []probedStatement {
	copies := make([]probedStatement, len(statements))
	for index, statement := range statements {
		copies[index] = *statement
	}
	return copies
}

func (p *relationProbe) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if statement := p.record(ctx, data.SQL, data.Args); statement != nil {
		return context.WithValue(ctx, probedStatementKey{}, statement)
	}
	return ctx
}

func (p *relationProbe) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if statement, ok := ctx.Value(probedStatementKey{}).(*probedStatement); ok {
		p.ended(statement, data.Err)
	}
}

func (p *relationProbe) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (p *relationProbe) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if statement := p.record(ctx, data.SQL, data.Args); statement != nil {
		p.ended(statement, data.Err)
	}
}

func (p *relationProbe) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func probeRead(t *testing.T, rig *asOfRig, caller asOfReader, target string, read asOfProbeRead) asOfAnswer {
	t.Helper()
	request := rig.key.presenting(t, http.MethodGet, target, caller.token, nil)
	request.Header.Set(displayTreesHeader, "1")
	request = request.WithContext(context.WithValue(request.Context(), probedRead{}, read))
	response := rig.serve(request)
	return asOfAnswer{status: response.Code, header: response.Header().Clone(), body: bytes.Clone(response.Body.Bytes())}
}

var statementStart = regexp.MustCompile(`(?s)^(?:\s|--[^\n]*|/\*.*?\*/)*([A-Za-z]+|\()`)

func planned(sql string) bool {
	match := statementStart.FindStringSubmatch(sql)
	return match != nil && slices.Contains([]string{"select", "with", "values", "table", "("}, strings.ToLower(match[1])) &&
		!settingSelect.MatchString(sql)
}

var settingSelect = regexp.MustCompile(`(?is)^(?:\s|--[^\n]*|/\*.*?\*/)*select\s+set_config\s*\(`)

func scannedRelations(node any, skip map[string]bool, relations map[string]bool) {
	switch value := node.(type) {
	case []any:
		for _, element := range value {
			scannedRelations(element, skip, relations)
		}
	case map[string]any:
		if name, ok := value["Subplan Name"].(string); ok {
			if table, cte := strings.CutPrefix(name, "CTE "); cte && skip[table] {
				return
			}
		}
		if relation, ok := value["Relation Name"].(string); ok {
			relations[relation] = true
		}
		for _, child := range value {
			scannedRelations(child, skip, relations)
		}
	}
}

func explainScans(ctx context.Context, database *store.Store, sql string, args []any, skip map[string]bool) (map[string]bool, error) {
	var plan []byte
	if err := database.Pool.QueryRow(ctx, "explain (format json) "+sql, args...).Scan(&plan); err != nil {
		return nil, err
	}
	var decoded any
	if err := json.Unmarshal(plan, &decoded); err != nil {
		return nil, fmt.Errorf("decode the plan: %w", err)
	}
	names := map[string]bool{}
	scannedRelations(decoded, skip, names)
	return qualifiedRelations(ctx, database, names)
}

func qualifiedRelations(ctx context.Context, database *store.Store, names map[string]bool) (map[string]bool, error) {
	if len(names) == 0 {
		return map[string]bool{}, nil
	}
	rows, err := database.Pool.Query(ctx, `
		select c.relname, array_agg(n.nspname::text order by n.nspname)
		  from pg_class c join pg_namespace n on n.oid = c.relnamespace
		 where c.relname = any($1) and c.relkind in ('r', 'p', 'm', 'f')
		 group by c.relname`, slices.Collect(maps.Keys(names)))
	if err != nil {
		return nil, fmt.Errorf("read the schemas of the scanned relations: %w", err)
	}
	schemas := map[string][]string{}
	var name string
	var held []string
	_, err = pgx.ForEachRow(rows, []any{&name, &held}, func() error {
		schemas[name] = slices.Clone(held)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the schemas of the scanned relations: %w", err)
	}
	relations := map[string]bool{}
	for name := range names {
		held := schemas[name]
		if len(held) != 1 {
			return nil, fmt.Errorf("the plan scans a relation named %s, which %d schemas hold (%s), so the guard cannot tell which it scans", name, len(held), strings.Join(held, ", "))
		}
		relations[held[0]+"."+name] = true
	}
	return relations, nil
}

const asOfStatementLength = 600

func unlistedScan(relation string) string {
	return "a statement that the store bound under the cut scans " + relation + " outside the shadows, which no shadow reads, " +
		"neither asof.MachineryTables nor asof.CutReadTables lists, and pg_partition_tree gives for no table they list"
}

func reportFailures(t *testing.T, failures map[string][]string) {
	t.Helper()
	for _, failure := range slices.Sorted(maps.Keys(failures)) {
		t.Errorf("%s\n    in: %s", failure, strings.Join(failures[failure], "\n        "))
	}
}

// TestAPastTimeStatementReadsNoShadowedTableDirectly reads every row of the t-routes harness at
// the cut, as each caller of the harness with as_of and as the token cut at the cut, on the
// harness's world (seedAsOfWorld, written again after the cut). It holds each statement of those
// reads to two rules.
//
//  1. No statement reads a shadowed table by its bare name outside the shadows. A connection
//     that a read at the cut acquires has asof_probe first on its search_path (relationProbe,
//     createAsOfProbe). Thus a bare name that the shadows do not hold resolves to a view of
//     asof_probe, and the view raises an error that names the table. This includes a statement
//     that the store did not bind, a statement on a pool that does not bind, and a function that
//     reads the table by its bare name. The caller lookup, the gate and asOfGate's read of now()
//     go through the probe too, because they run on the context of the read.
//  2. Each statement that the store bound under the cut reads outside the shadows only a base
//     table that the shadows read, a table that asof.MachineryTables or asof.CutReadTables lists,
//     or a partition that pg_partition_tree gives for a listed table that no shadow reads (the
//     plan of a read of text_trees scans its partition text_trees_v<N>): decision 2 admits those
//     tables and no other table with no shadow, and a table is a partition by the catalog, never
//     by its name. The test plans each such statement with its arguments (EXPLAIN (FORMAT JSON),
//     each scanned relation's schema read from the catalog: explainScans) with each shadow made
//     materialized, so PostgreSQL plans each shadow as a subplan of its own ("CTE <table>"), and
//     holds each relation that the plan scans outside those subplans. So a table with no shadow
//     that a statement names with its schema (public.route_roster) fails too. A shadowed table
//     that a statement names with its schema is
//     a base table that the shadows read: the reads of the present log that decide what changed
//     after the cut name public.events (asof.AsksWordingUnknownStatement), and the keyword
//     relation reads the present deleted_at of a post from public.comments and public.messages
//     (decision 14).
//
// Each read must be served as the harness serves it at the cut (servedAtTheCut), so that no read
// passes because it stopped before its statements ran. A document removed after the cut answers
// 404 at the cut. And each row must send at least one statement that the store bound under the
// cut, so that no row passes with nothing to hold.
//
// The world, the cut, the fill and what a statement may scan outside the shadows are the
// parent's. Each row's reads then run as a subtest of its own, named by the row's route, one row
// after another. A row's subtest sends its reads, waits for their detached work
// (awaitBackgroundWrites), and holds each statement that the probe recorded from its first read
// on (relationProbe.take): its reads' own, and any that a read at the cut sent on a context of
// its own. The parent holds a statement that the probe recorded outside every row's reads.
//
// After the rows, the subtest planted_undeclared_projection_read reads a planted projection at
// the cut: public.asof_planted_projection, a table that the test makes, that no shadow reads and
// that neither list names. It reads it under a route of its own, which is no row of
// asOfEqualityRows, so TestEveryAnswersRouteHasAnEqualityRow still holds the rows to the routes
// that answer as_of. Rule 2 must report that read, naming the table and the route, and the read
// must fail the test in no other way. The subtest planted_undeclared_partition_read does the same
// with a planted partitioned table, public.asof_planted_partitioned, whose one partition is named
// public.text_trees_planted as a partition of text_trees would be: rule 2 must report the scan of
// that partition by its name, since neither list names its parent.
//
// The test's log names, for each row's route, each shadowed table whose shadow a statement of the
// row bound at the cut, over every read of the row: one line for each route, sorted, as
// bound_shadows route="<METHOD> <pattern>" tables=<table>,<table>,... The route is the method and
// the pattern, as the request line names them. A statement that a read of the row sent on a
// context of its own is the row's. The planted read is in no line.
//
//nolint:paralleltest // it runs alone: its time is its seeding, settling and plans, which every other test of the package running beside it stretched past the 60 s case cap.
func TestAPastTimeStatementReadsNoShadowedTableDirectly(t *testing.T) {
	database := storetest.Open(t)
	createAsOfProbe(t, database)
	probe := newRelationProbe()
	ci := &listenerBridgeFixture{}
	ci.set(settledBridgeFixture(""), true, nil)
	rig := newAsOfRigOn(t, storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = probe
		config.PrepareConn = probe.prepare
	}), testServerOptions{ciRecords: ci, stagedCI: true})
	world := seedAsOfWorld(t, rig.handler, rig.database)
	setDefaultRepository(t, rig.handler, asOfProject, "acme/widgets")
	asOfUpload(t, rig.handler, "/api/v1/issues/"+world.parent, "verification.md",
		twoChecks+"\n"+ciCheckBlock("ci-absent", `negative_control="Make the fixture fail." ci_check="runme"`))
	writeHead(t, rig.database, "acme/widgets", 70, headCommit, "open", world.parent)
	recordedResponse := recordResult(t, rig.handler, world.parent, resultBody("ci-absent", "pass", headCommit, map[string]any{"role": "reviewer"}))
	if recordedResponse.Code != http.StatusCreated {
		t.Fatalf("record an absent-job reviewer result before the cut: status=%d body=%s", recordedResponse.Code, recordedResponse.Body.String())
	}
	resultID := decodeBody[recordedResult](t, recordedResponse).Result.ID
	var absent bool
	var role, repo string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select ci_absent, role, commit_repo from check_results where id = $1::uuid
	`, resultID).Scan(&absent, &role, &repo); err != nil || !absent || role != "reviewer" || repo != "acme/widgets" {
		t.Fatalf("stored absent-job reviewer result: ci_absent=%t role=%q repo=%q err=%v", absent, role, repo, err)
	}
	callers := rig.callers(t)
	rig.settle(t)
	cut := rig.cut(t)
	awaitDatabasePast(t, rig.database, cut.Time())
	world.writeAfterTheCut(t, rig.handler)
	rig.settle(t)
	fillTextVersionsPast(t, rig.database, cut)
	cutCaller := rig.cutCaller(t, cut)

	shadowed := map[string]bool{}
	members := map[string]string{}
	var materialize, collapse []string
	for _, table := range asof.ShadowedTables() {
		shadowed[table] = true
		member := asof.Shadows(cut, table)
		members[table] = member
		materialize = append(materialize, member, strings.Replace(member, " as not materialized (", " as materialized (", 1))
		collapse = append(collapse, member, table+" as not materialized (<its shadow>)")
	}
	materialized, collapsed := strings.NewReplacer(materialize...), strings.NewReplacer(collapse...)
	describe := func(sql string) string {
		text := strings.Join(strings.Fields(collapsed.Replace(sql)), " ")
		if len(text) > asOfStatementLength {
			return text[:asOfStatementLength] + fmt.Sprintf("… (%d bytes)", len(text))
		}
		return text
	}

	outside := map[string]bool{}
	for table := range shadowed {
		bound, err := asof.Bind("select * from "+table, cut)
		if err != nil {
			t.Fatalf("bind a read of %s: %v", table, err)
		}
		scans, err := explainScans(t.Context(), database, bound, nil, nil)
		if err != nil {
			t.Fatalf("plan the shadow of %s: %v", table, err)
		}
		maps.Copy(outside, scans)
	}
	var listed []string
	for _, name := range slices.Concat(slices.Collect(maps.Keys(asof.CutReadTables)), slices.Collect(maps.Keys(asof.MachineryTables))) {
		outside["public."+name] = true
		if !shadowed[name] {
			listed = append(listed, name)
		}
	}
	admitPartitions := func() error {
		rows, err := database.Pool.Query(t.Context(), `
			select n.nspname || '.' || c.relname
			  from unnest($1::text[]) as listed (name)
			 cross join lateral pg_partition_tree(to_regclass('public.' || listed.name)) as tree
			  join pg_class c on c.oid = tree.relid
			  join pg_namespace n on n.oid = c.relnamespace
			 where tree.level > 0`, listed)
		if err != nil {
			return err
		}
		partitions, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, partition := range partitions {
			outside[partition] = true
		}
		return nil
	}

	const plantedTable = "public.asof_planted_projection"
	if _, err := database.Pool.Exec(t.Context(), "create table "+plantedTable+" (issue_key text, note text)"); err != nil {
		t.Fatalf("make the planted projection %s: %v", plantedTable, err)
	}
	const plantedPartition = "public.text_trees_planted"
	if _, err := database.Pool.Exec(t.Context(), `
		create table public.asof_planted_partitioned (issue_key text, note text) partition by list (issue_key);
		create table `+plantedPartition+` partition of public.asof_planted_partitioned default
	`); err != nil {
		t.Fatalf("make the planted partitioned projection and its partition %s: %v", plantedPartition, err)
	}

	outside[plantedTable] = true
	plans := map[string]map[string]bool{}
	scannedOutside := map[string]int{}
	recorded, bound := 0, 0
	inspect := func(statements []probedStatement) (map[string]int, map[string]map[string]bool, map[string][]string) {
		boundByRoute, shadowsByRoute, failures := map[string]int{}, map[string]map[string]bool{}, map[string][]string{}
		fail := func(failure string, read asOfProbeRead) {
			if reads := failures[failure]; !slices.Contains(reads, read.String()) {
				failures[failure] = append(reads, read.String())
			}
		}
		if err := admitPartitions(); err != nil {
			failures["read the partitions of the listed tables from the catalog: "+err.Error()] = []string{"the test's own read"}
		}
		recorded += len(statements)
		for _, statement := range statements {
			var postgres *pgconn.PgError
			if errors.As(statement.err, &postgres) && strings.HasPrefix(postgres.Message, asOfProbeRaise) {
				fail(postgres.Message+": "+describe(statement.sql), statement.read)
				continue
			}
			if !statement.atCut && !probe.shadowsFirst.MatchString(statement.sql) || !planned(statement.sql) {
				continue
			}
			bound++
			route := statement.read.route
			boundByRoute[route]++
			shadows := shadowsByRoute[route]
			if shadows == nil {
				shadows = map[string]bool{}
				shadowsByRoute[route] = shadows
			}
			for table, member := range members {
				if strings.Contains(statement.sql, member) {
					shadows[table] = true
				}
			}
			if statement.err != nil {
				fail(fmt.Sprintf("a statement that the store bound under the cut ended with %v, so the test cannot plan it: %s",
					statement.err, describe(statement.sql)), statement.read)
				continue
			}
			variant := materialized.Replace(statement.sql)
			key := variant + "\x00" + fmt.Sprint(statement.args...)
			scans, done := plans[key]
			if !done {
				var err error
				if scans, err = explainScans(t.Context(), database, variant, statement.args, shadowed); err != nil {
					fail(fmt.Sprintf("EXPLAIN of a statement that the store bound under the cut fails: %v: %s", err, describe(statement.sql)), statement.read)
					continue
				}
				plans[key] = scans
			}
			for relation := range scans {
				scannedOutside[relation]++
				if !outside[relation] {
					fail(unlistedScan(relation)+": "+describe(statement.sql), statement.read)
				}
			}
		}
		return boundByRoute, shadowsByRoute, failures
	}

	boundShadows := map[string]map[string]bool{}
	_, _, failures := inspect(probe.take())
	reportFailures(t, failures)
	for _, row := range asOfEqualityRows {
		t.Run(row.route, func(t *testing.T) {
			for _, read := range row.reads(world) {
				for _, caller := range append(slices.Clone(callers), cutCaller) {
					target := read.target
					if caller.token != cutCaller.token {
						target = withAsOf(t, target, cut)
					}
					sent := asOfProbeRead{route: row.route, caller: caller.name, target: target}
					answer := probeRead(t, rig, caller, target, sent)
					served := read
					served.missing = read.missing || read.removed
					if problem := servedAtTheCut(row.route, served, caller, answer); problem != "" {
						t.Errorf("%s: %s", sent, problem)
					}
					if row.route == "GET /api/v1/issues/{key}/results" && answer.status == http.StatusOK {
						var results issueResults
						if err := json.Unmarshal(answer.body, &results); err != nil {
							t.Fatalf("%s: decode the results at the cut: %v", sent, err)
						}
						check := checkOf(t, results, "ci-absent")
						if len(check.Results) != 1 || check.Results[0].ID != resultID || check.Results[0].Role != "reviewer" {
							t.Errorf("%s: absent-job result at the cut = %+v, want recorded reviewer result %s", sent, check.Results, resultID)
						}
					}
				}
			}
			awaitBackgroundWrites(t, rig.served)
			boundByRoute, shadowsByRoute, failures := inspect(probe.take())
			reportFailures(t, failures)
			if boundByRoute[row.route] == 0 {
				t.Errorf("%s: its reads at the cut sent no statement that the store bound under the cut, so the test holds nothing of it", row.route)
			}
			shadows := map[string]bool{}
			maps.Copy(shadows, shadowsByRoute[row.route])
			maps.Copy(shadows, shadowsByRoute[""])
			boundShadows[row.route] = shadows
		})
	}
	_, _, failures = inspect(probe.take())
	reportFailures(t, failures)

	planted := asOfProbeRead{route: "GET /api/v1/_planted/projection", caller: "planted", target: "/api/v1/_planted/projection"}
	for _, plant := range []struct{ name, statement, scanned string }{
		{"planted_undeclared_projection_read", `select p.note from asof_planted_projection p join issues i on i.key = p.issue_key`, plantedTable},
		{"planted_undeclared_partition_read", `select p.note from asof_planted_partitioned p join issues i on i.key = p.issue_key`, plantedPartition},
	} {
		t.Run(plant.name, func(t *testing.T) {
			ctx := asof.WithCut(context.WithValue(t.Context(), probedRead{}, planted), cut)
			if _, err := rig.database.Pool.Exec(ctx, plant.statement); err != nil {
				t.Fatalf("%s: the planted read at the cut: %v", planted, err)
			}
			_, _, failures := inspect(probe.take())
			reported := ""
			for failure, reads := range failures {
				if strings.HasPrefix(failure, unlistedScan(plant.scanned)+": ") && slices.Contains(reads, planted.String()) {
					reported = failure
				}
			}
			if reported == "" {
				t.Errorf("the guard reported no statement of %s that scans %s, which no shadow reads, neither list names and is no partition of a listed table",
					planted, plant.scanned)
			}
			delete(failures, reported)
			reportFailures(t, failures)
		})
	}

	seen := make([]string, 0, len(scannedOutside))
	for _, relation := range slices.Sorted(maps.Keys(scannedOutside)) {
		seen = append(seen, fmt.Sprintf("%s (%d)", relation, scannedOutside[relation]))
	}
	t.Logf("the cut is %s; %d statements recorded, %d bound under the cut, %d distinct plans; scanned outside the shadows: %s",
		cut, recorded, bound, len(plans), strings.Join(seen, ", "))
	for _, route := range slices.Sorted(maps.Keys(boundShadows)) {
		t.Logf("bound_shadows route=%q tables=%s", route, strings.Join(slices.Sorted(maps.Keys(boundShadows[route])), ","))
	}
}
