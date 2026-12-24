package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// countMigrationFiles names the count's migrations by their files, not by their numbers, which
// move each time the count is renumbered past main's newest migration.
const countMigrationFiles = "*_issue_backlink_*.up.sql"

// No save waits for a count, so no save calls a function of the count that can write, and no
// statement of a save writes or locks a table of the count. The head is the base plus the count,
// so the count's functions and tables are those the head's catalog adds or changes over a
// database migrated with every migration but the count's: functions (kind f or p, outside
// pg_catalog) compared by signature and pg_get_functiondef that can write (VOLATILE, or calling
// such a function at any depth), and relations (pg_class, outside pg_catalog) compared by name.
// Five saves go through the server's handlers, which run no worker of the count and no claim hook:
// a comment that names an issue, a document version with links into issues, a change of a citing
// node's visibility, two comments that name one issue at the same time, and a status move. Each
// statement a save sends (storetest.SentStatements) fails the test where it names such a function,
// or where its plan (EXPLAIN GENERIC_PLAN, since the statement's parameters are not bound) writes
// such a relation, in its own target or a writing CTE, or locks its rows; COPY, TRUNCATE and LOCK,
// which EXPLAIN does not plan, are read from their text. A statement EXPLAIN refuses fails it too,
// other than transaction control, set, listen and the pool's ping, so the check cannot pass on a
// statement it did not read.
func TestNoSaveCallsAWritingFunctionOfTheCount(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	head := storetest.Open(t)
	catalog := readCountCatalog(t, head, openWithoutTheCountMigrations(t))
	sent := &storetest.SentStatements{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: storetest.SentStore(t, head, sent), testHooks: true})

	createReferenceAPIProject(t, handler, "ACME")
	issue := func(title, parent string) string {
		t.Helper()
		input := map[string]string{"project": "ACME", "title": title}
		if parent != "" {
			input["parent"] = parent
		}
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", input, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the issue %q: status=%d body=%s", title, created.Code, created.Body.String())
		}
		return decodeBody[model.Issue](t, created).Key
	}
	// Each title shares no word with another, so no create is refused as a possible duplicate.
	cited := issue("Cited", "")
	elsewhere := issue("Elsewhere", "")
	host := issue("Discussion", "")
	neighbour := issue("Neighbourhood", "")
	child := issue("Moving child", cited)
	upload := func(content string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+host+"/artifacts", map[string]string{
			"name": "links.md", "content": content,
		}, "alice")
	}
	if uploaded := upload("# Links\n"); uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the first version of links.md: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+cited+"/constraints", map[string]any{
		"standard": "Every save answers at once", "reference": "the count's own notes", "visibility": graphstore.VisibilityProject,
	}, "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("write a constraint under %s: status=%d body=%s", cited, written.Code, written.Body.String())
	}
	constraint := decodeBody[constraintRead](t, written).ID

	saves := []struct {
		name string
		save func(t *testing.T)
	}{
		{"a comment that names an issue", func(t *testing.T) {
			createThreadComment(t, handler, host, map[string]any{"body": "Waiting on dispatch://" + cited + "."}, "alice")
		}},
		{"a document version with links into issues", func(t *testing.T) {
			version := upload("# Links\n\nWaiting on dispatch://" + cited + " and dispatch://" + elsewhere + ".\n")
			if version.Code != http.StatusOK && version.Code != http.StatusCreated {
				t.Fatalf("upload the second version of links.md: status=%d body=%s", version.Code, version.Body.String())
			}
		}},
		{"a change of a citing node's visibility", func(t *testing.T) {
			changed := dispatchRequest(t, handler, http.MethodPost, "/api/v1/_test/node-visibility", map[string]string{
				"kind": graphstore.KindConstraint, "id": constraint, "visibility": graphstore.VisibilityAuthor,
			}, "alice")
			if changed.Code != http.StatusNoContent {
				t.Fatalf("make the constraint %s alice's own: status=%d body=%s", constraint, changed.Code, changed.Body.String())
			}
		}},
		{"two comments that name one issue at the same time", func(t *testing.T) {
			requests := []*http.Request{
				newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+host+"/comments", map[string]any{"body": "Both wait on dispatch://" + cited + "."}, "alice"),
				newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+neighbour+"/comments", map[string]any{"body": "So does dispatch://" + cited + "."}, "alice"),
			}
			responses := make([]*httptest.ResponseRecorder, len(requests))
			start := make(chan struct{})
			var both sync.WaitGroup
			for index, request := range requests {
				responses[index] = httptest.NewRecorder()
				both.Go(func() {
					<-start
					handler.ServeHTTP(responses[index], request)
				})
			}
			close(start)
			both.Wait()
			for index, response := range responses {
				if response.Code != http.StatusCreated {
					t.Fatalf("comment %d of the two: status=%d body=%s", index+1, response.Code, response.Body.String())
				}
			}
		}},
		{"a status move", func(t *testing.T) {
			moved := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "in_progress"}, "alice")
			if moved.Code != http.StatusOK {
				t.Fatalf("move %s to in_progress: status=%d body=%s", child, moved.Code, moved.Body.String())
			}
		}},
	}
	type savedStatements struct {
		save       string
		statements []storetest.SentStatement
	}
	var recorded []savedStatements
	for _, save := range saves {
		// The work a save hands to the server's background is the save's too, so each save's
		// statements run from the end of the work before it to the end of its own.
		awaitBackgroundWrites(t, served)
		from := len(sent.Statements())
		save.save(t)
		awaitBackgroundWrites(t, served)
		recorded = append(recorded, savedStatements{save: save.name, statements: sent.Statements()[from:]})
	}
	if blind := sent.Blind(); len(blind) > 0 {
		t.Fatalf("the recorder could not read what the server sent, so a statement of a save may be unread: %v", blind)
	}

	conn, err := head.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection of the head's database for EXPLAIN: %v", err)
	}
	defer conn.Release()
	judge := &statementJudge{conn: conn, catalog: catalog, seen: map[string]statementVerdict{}}
	var record strings.Builder
	fmt.Fprintf(&record, "the functions that the head adds or changes over the base and that can write (%d):\n", len(catalog.writing))
	for _, signature := range catalog.writingSignatures() {
		fmt.Fprintf(&record, "  %s\n", signature)
	}
	fmt.Fprintf(&record, "the relations that the head adds over the base (%d):\n", len(catalog.added))
	for _, relation := range slices.Sorted(maps.Keys(catalog.added)) {
		fmt.Fprintf(&record, "  %s\n", relation)
	}
	var failures []string
	failed := map[string]bool{}
	for _, save := range recorded {
		named := map[string]bool{}
		planned := 0
		for _, statement := range save.statements {
			verdict := judge.verdict(ctx, statement)
			planned += verdict.planned
			for _, signature := range verdict.named {
				named[signature] = true
			}
			for _, problem := range verdict.problems {
				if failure := fmt.Sprintf("%s: %s: %s", save.save, problem, firstChars(statement.SQL, 400)); !failed[failure] {
					failed[failure] = true
					failures = append(failures, failure)
				}
			}
		}
		fmt.Fprintf(&record, "%s: %d statements, %d of them planned by EXPLAIN; the functions outside pg_catalog they name: %v\n",
			save.save, len(save.statements), planned, slices.Sorted(maps.Keys(named)))
		if planned == 0 {
			failures = append(failures, save.save+": EXPLAIN planned none of its statements, so the check read nothing of it")
		}
	}
	if len(failures) > 0 {
		t.Fatalf("%sthe statements that fail:\n  %s", record.String(), strings.Join(failures, "\n  "))
	}
	t.Logf("%sno statement of a save names a function in the first list, or writes or locks a relation in the second", record.String())
}

// openWithoutTheCountMigrations is a database migrated with every embedded migration but the
// count's (countMigrationFiles, and any other file of their versions), and with the search
// indexes Open's template builds after its migrations (storetest's migrateWithThisTree), so the
// two catalogs differ by the count alone.
func openWithoutTheCountMigrations(t *testing.T) *store.Store {
	t.Helper()
	embedded := store.Migrations()
	count, err := fs.Glob(embedded, "migrations/"+countMigrationFiles)
	if err != nil {
		t.Fatalf("find the count's migrations: %v", err)
	}
	if len(count) == 0 {
		t.Fatalf("no embedded migration matches %s: the base would be the head, and the check would compare nothing", countMigrationFiles)
	}
	versions := map[string]bool{}
	for _, name := range count {
		version, _, _ := strings.Cut(strings.TrimPrefix(name, "migrations/"), "_")
		versions[version] = true
	}
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		t.Fatalf("list the embedded migrations: %v", err)
	}
	set := fstest.MapFS{}
	for _, entry := range entries {
		if version, _, _ := strings.Cut(entry.Name(), "_"); versions[version] {
			continue
		}
		data, err := fs.ReadFile(embedded, "migrations/"+entry.Name())
		if err != nil {
			t.Fatalf("read the migration %s: %v", entry.Name(), err)
		}
		set["migrations/"+entry.Name()] = &fstest.MapFile{Data: data}
	}
	return storetest.OpenFrom(t, "every migration but the count's: "+strings.Join(count, ", "), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		if err := database.MigrateSet(ctx, set); err != nil {
			return err
		}
		_, err = database.BuildSearchIndexes(ctx)
		return err
	})
}

// catalogFunction is a function outside pg_catalog: its signature, its definition, whether it is
// VOLATILE, whether it returns a trigger, which no statement can call, its body, and the functions
// outside pg_catalog it calls.
type catalogFunction struct {
	schema, name, signature, definition, body string
	volatile, trigger                         bool
	calls                                     []uint32
}

// countCatalog is what the head's catalog adds over the base's: the head's functions outside
// pg_catalog by oid and by name, those of them the head adds or changes that can write, and the
// relations the head adds, by "schema.name" and by oid.
type countCatalog struct {
	functions map[uint32]*catalogFunction
	byName    map[string][]uint32
	writing   map[uint32]bool
	added     map[string]bool
	addedOID  map[uint32]string
}

func (c *countCatalog) writingSignatures() []string {
	signatures := make([]string, 0, len(c.writing))
	for oid := range c.writing {
		signatures = append(signatures, c.functions[oid].signature)
	}
	slices.Sort(signatures)
	return signatures
}

// readCountCatalog compares the head's catalog with the base's, and fails t where the head adds no
// function that can write or no relation, as a base that holds the count would.
func readCountCatalog(t *testing.T, head, base *store.Store) *countCatalog {
	t.Helper()
	ctx := t.Context()
	headFunctions, err := readCatalogFunctions(ctx, head.Pool)
	if err != nil {
		t.Fatalf("read the head's functions: %v", err)
	}
	baseFunctions, err := readCatalogFunctions(ctx, base.Pool)
	if err != nil {
		t.Fatalf("read the base's functions: %v", err)
	}
	baseDefinitions := map[string]string{}
	for _, function := range baseFunctions {
		baseDefinitions[function.signature] = function.definition
	}
	catalog := &countCatalog{functions: headFunctions, byName: map[string][]uint32{}, writing: map[uint32]bool{}, added: map[string]bool{}, addedOID: map[uint32]string{}}
	for oid, function := range headFunctions {
		catalog.byName[function.name] = append(catalog.byName[function.name], oid)
	}
	for _, function := range headFunctions {
		for _, called := range namedFunctions(sqlTokens(function.body)) {
			function.calls = append(function.calls, catalog.resolve(called, true)...)
		}
	}
	canWrite := map[uint32]bool{}
	for oid, function := range headFunctions {
		canWrite[oid] = function.volatile
	}
	for grew := true; grew; {
		grew = false
		for oid, function := range headFunctions {
			if !canWrite[oid] && slices.ContainsFunc(function.calls, func(called uint32) bool { return canWrite[called] }) {
				canWrite[oid], grew = true, true
			}
		}
	}
	for oid, function := range headFunctions {
		if definition, held := baseDefinitions[function.signature]; (!held || definition != function.definition) && canWrite[oid] {
			catalog.writing[oid] = true
		}
	}
	headRelations, err := readCatalogRelations(ctx, head.Pool)
	if err != nil {
		t.Fatalf("read the head's relations: %v", err)
	}
	baseRelations, err := readCatalogRelations(ctx, base.Pool)
	if err != nil {
		t.Fatalf("read the base's relations: %v", err)
	}
	for name, oid := range headRelations {
		if _, held := baseRelations[name]; !held {
			catalog.added[name] = true
			catalog.addedOID[oid] = name
		}
	}
	if len(catalog.writing) == 0 || len(catalog.added) == 0 {
		t.Fatalf("the head adds %d functions that can write and %d relations over the base: a base that holds the count's migrations leaves the check nothing to find",
			len(catalog.writing), len(catalog.added))
	}
	return catalog
}

// catalogFunctionsSQL reads every function outside pg_catalog. The body of a C or internal
// function is a symbol, which calls nothing; every other body is read for the names it calls once
// every function's name is known (readCountCatalog), and a body in SQL-standard form records what
// it calls in pg_depend.
const catalogFunctionsSQL = `select p.oid, n.nspname, p.proname, p.oid::pg_catalog.regprocedure::text, pg_catalog.pg_get_functiondef(p.oid),
    p.provolatile = 'v', p.prorettype in ('pg_catalog.trigger'::pg_catalog.regtype, 'pg_catalog.event_trigger'::pg_catalog.regtype),
    case when l.lanname in ('c', 'internal') then '' else p.prosrc end,
    array(select d.refobjid from pg_catalog.pg_depend d
      where d.classid = 'pg_catalog.pg_proc'::pg_catalog.regclass and d.objid = p.oid
        and d.refclassid = 'pg_catalog.pg_proc'::pg_catalog.regclass)
  from pg_catalog.pg_proc p
  join pg_catalog.pg_namespace n on n.oid = p.pronamespace
  join pg_catalog.pg_language l on l.oid = p.prolang
  where p.prokind in ('f', 'p') and n.nspname <> 'pg_catalog'`

func readCatalogFunctions(ctx context.Context, pool *store.Pool) (map[uint32]*catalogFunction, error) {
	rows, err := pool.Query(ctx, catalogFunctionsSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	functions := map[uint32]*catalogFunction{}
	for rows.Next() {
		var oid uint32
		function := &catalogFunction{}
		if err := rows.Scan(&oid, &function.schema, &function.name, &function.signature, &function.definition,
			&function.volatile, &function.trigger, &function.body, &function.calls); err != nil {
			return nil, err
		}
		functions[oid] = function
	}
	return functions, rows.Err()
}

// catalogRelationsSQL reads every relation outside pg_catalog by its schema and name. A toast
// relation is named by its table's oid, which differs between two databases of one schema, and no
// statement names one.
const catalogRelationsSQL = `select n.nspname || '.' || c.relname, c.oid
  from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
  where n.nspname not in ('pg_catalog', 'pg_toast') and n.nspname !~ '^pg_(toast_)?temp_'`

func readCatalogRelations(ctx context.Context, pool *store.Pool) (map[string]uint32, error) {
	rows, err := pool.Query(ctx, catalogRelationsSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	relations := map[string]uint32{}
	for rows.Next() {
		var name string
		var oid uint32
		if err := rows.Scan(&name, &oid); err != nil {
			return nil, err
		}
		relations[name] = oid
	}
	return relations, rows.Err()
}

// resolve is the head's functions a name in SQL text may call: every function of that name, in
// its schema where the text names one. A function that returns a trigger runs only as a trigger,
// so callable leaves it out where the name is a call in a function's body, where the trigger
// function of issues would otherwise read as issue_backlink_mark_issues(keys, reason).
func (c *countCatalog) resolve(name qualifiedName, callable bool) []uint32 {
	var found []uint32
	for _, oid := range c.byName[name.name] {
		function := c.functions[oid]
		if (name.schema == "" || name.schema == function.schema) && (!callable || !function.trigger) {
			found = append(found, oid)
		}
	}
	return found
}

// sqlToken is a token of SQL text: a word, lower-cased as Postgres folds it; a quoted identifier
// or a string literal, by its contents; or any other byte of code alone, or a parameter or a
// number whole. start and end are its bytes in the text.
type sqlToken struct {
	kind       sqlTokenKind
	text       string
	start, end int
}

type sqlTokenKind int

const (
	sqlWordToken sqlTokenKind = iota
	sqlQuotedToken
	sqlLiteralToken
	sqlOtherToken
)

func (token sqlToken) is(text string) bool { return token.kind == sqlOtherToken && token.text == text }

func (token sqlToken) word(text string) bool { return token.kind == sqlWordToken && token.text == text }

func (token sqlToken) identifier() bool {
	return token.kind == sqlWordToken || token.kind == sqlQuotedToken
}

// sqlTokens is src's tokens on the spans Postgres's lexer reads (sqlSpans), its comments left
// out, so a name in a comment is never read as a call or a statement's verb.
func sqlTokens(src string) []sqlToken {
	var tokens []sqlToken
	at := 0
	for span := range sqlSpans(src) {
		start := at
		at += len(span.text)
		switch span.kind {
		case sqlQuotedIdentifier:
			tokens = append(tokens, sqlToken{kind: sqlQuotedToken, text: strings.ReplaceAll(strings.Trim(span.text, `"`), `""`, `"`), start: start, end: at})
		case sqlString:
			tokens = append(tokens, sqlToken{kind: sqlLiteralToken, text: literalContents(span.text), start: start, end: at})
		case sqlCodeSpan:
			code := span.text
			for i := 0; i < len(code); {
				end := i + 1
				kind := sqlOtherToken
				switch c := code[i]; {
				case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
					i++
					continue
				case identifierByte(c):
					for end < len(code) && identifierByte(code[end]) {
						end++
					}
					if c != '$' && (c < '0' || c > '9') {
						kind = sqlWordToken
					}
				}
				text := code[i:end]
				if kind == sqlWordToken {
					text = strings.ToLower(text)
				}
				tokens = append(tokens, sqlToken{kind: kind, text: text, start: start + i, end: start + end})
				i = end
			}
		}
	}
	return tokens
}

// literalContents is the text a string literal's span holds between its delimiters.
func literalContents(literal string) string {
	if tag := dollarTag.FindString(literal); tag != "" {
		return strings.TrimSuffix(literal[len(tag):], tag)
	}
	literal = strings.TrimLeft(literal, "Ee")
	return strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(literal, "'"), "'"), "''", "'")
}

// qualifiedName is a function name a text calls, with the schema it names, if any.
type qualifiedName struct{ schema, name string }

// namedFunctions is each name tokens call: a name followed by an opening parenthesis, read in each
// string literal too, since a string can hold SQL that EXECUTE runs.
func namedFunctions(tokens []sqlToken) []qualifiedName {
	var names []qualifiedName
	for index, token := range tokens {
		if token.kind == sqlLiteralToken {
			names = append(names, namedFunctions(sqlTokens(token.text))...)
			continue
		}
		if !token.identifier() || index+1 == len(tokens) || !tokens[index+1].is("(") {
			continue
		}
		name := qualifiedName{name: token.text}
		if index >= 2 && tokens[index-1].is(".") && tokens[index-2].identifier() {
			name.schema = tokens[index-2].text
		}
		names = append(names, name)
	}
	return names
}

// tokenStatements cuts tokens into statements at each semicolon: a simple query may hold several.
func tokenStatements(tokens []sqlToken) [][]sqlToken {
	var cut [][]sqlToken
	start := 0
	for index, token := range tokens {
		if token.is(";") {
			if index > start {
				cut = append(cut, tokens[start:index])
			}
			start = index + 1
		}
	}
	if start < len(tokens) {
		cut = append(cut, tokens[start:])
	}
	return cut
}

// transactionVerbs is each verb of a statement that begins, ends or marks a transaction, which
// EXPLAIN does not plan and which reads and writes no relation.
var transactionVerbs = map[string]bool{
	"begin": true, "start": true, "commit": true, "end": true, "rollback": true, "abort": true, "savepoint": true, "release": true,
}

// statementVerdict is what one statement does that the check reads: each function outside
// pg_catalog it names, how many of its statements EXPLAIN planned, and each way it fails.
type statementVerdict struct {
	named    []string
	planned  int
	problems []string
}

// statementJudge judges statements on conn, a connection of the head's database outside the
// recorder, once for each text and parameter types.
type statementJudge struct {
	conn     *pgxpool.Conn
	catalog  *countCatalog
	seen     map[string]statementVerdict
	prepared int
}

func (j *statementJudge) verdict(ctx context.Context, statement storetest.SentStatement) statementVerdict {
	key := fmt.Sprint(statement.SQL, "\x00", statement.ParameterTypes)
	if verdict, judged := j.seen[key]; judged {
		return verdict
	}
	verdict := j.judge(ctx, statement)
	j.seen[key] = verdict
	return verdict
}

func (j *statementJudge) judge(ctx context.Context, statement storetest.SentStatement) statementVerdict {
	var verdict statementVerdict
	if statement.SQL == storetest.PoolPing {
		return verdict
	}
	tokens := sqlTokens(statement.SQL)
	named := map[string]bool{}
	for _, name := range namedFunctions(tokens) {
		for _, oid := range j.catalog.resolve(name, false) {
			function := j.catalog.functions[oid]
			if !named[function.signature] && j.catalog.writing[oid] {
				verdict.problems = append(verdict.problems, "it names "+function.signature+", which the head adds or changes and which can write")
			}
			named[function.signature] = true
		}
	}
	verdict.named = slices.Sorted(maps.Keys(named))
	parts := tokenStatements(tokens)
	if len(parts) == 0 {
		verdict.problems = append(verdict.problems, "EXPLAIN refuses it: it holds no statement")
	}
	for _, part := range parts {
		verb := part[0]
		switch {
		case verb.kind == sqlWordToken && transactionVerbs[verb.text],
			verb.word("prepare") && len(part) > 1 && part[1].word("transaction"),
			verb.word("set"), verb.word("listen"):
		case verb.word("copy"), verb.word("truncate"), verb.word("lock"):
			verdict.problems = append(verdict.problems, j.namedTargets(ctx, part, statement.SQL)...)
		default:
			text := statement.SQL[part[0].start:part[len(part)-1].end]
			var types []uint32
			if len(parts) == 1 {
				types = statement.ParameterTypes
			}
			problems, err := j.planned(ctx, text, types)
			if err != nil {
				verdict.problems = append(verdict.problems, fmt.Sprintf("EXPLAIN refuses it: %v", err))
				continue
			}
			verdict.planned++
			verdict.problems = append(verdict.problems, problems...)
		}
	}
	return verdict
}

// namedTargets is each relation the head adds that a COPY into it, a TRUNCATE or a LOCK names. A
// COPY out of a relation, or of a query, reads it.
func (j *statementJudge) namedTargets(ctx context.Context, part []sqlToken, source string) []string {
	verb := part[0].text
	index := 1
	name := func() (string, bool) {
		if index >= len(part) || !part[index].identifier() {
			return "", false
		}
		start, end := part[index].start, part[index].end
		index++
		for index+1 < len(part) && part[index].is(".") && part[index+1].identifier() {
			end = part[index+1].end
			index += 2
		}
		return source[start:end], true
	}
	var targets []string
	if verb == "copy" {
		target, named := name()
		if !named {
			return nil
		}
		if index < len(part) && part[index].is("(") {
			for index < len(part) && !part[index].is(")") {
				index++
			}
			index++
		}
		if index >= len(part) || !part[index].word("from") {
			return nil
		}
		targets = append(targets, target)
	} else {
		if index < len(part) && part[index].word("table") {
			index++
		}
		for {
			if index < len(part) && part[index].word("only") {
				index++
			}
			target, named := name()
			if !named {
				break
			}
			targets = append(targets, target)
			if index < len(part) && part[index].is("*") {
				index++
			}
			if index < len(part) && part[index].is(",") {
				index++
				continue
			}
			break
		}
	}
	var problems []string
	for _, target := range targets {
		var oid *uint32
		if err := j.conn.QueryRow(ctx, `select pg_catalog.to_regclass($1)::oid`, target).Scan(&oid); err != nil {
			problems = append(problems, fmt.Sprintf("its %s names %s, which the head's catalog does not resolve: %v", verb, target, err))
			continue
		}
		if oid == nil {
			continue
		}
		if relation, added := j.catalog.addedOID[*oid]; added {
			problems = append(problems, fmt.Sprintf("its %s names %s, which the head adds", verb, relation))
		}
	}
	return problems
}

// explainNode is a node of EXPLAIN (FORMAT JSON)'s plan, with what the check reads of it.
type explainNode struct {
	NodeType     string `json:"Node Type"`
	Operation    string `json:"Operation"`
	Schema       string `json:"Schema"`
	RelationName string `json:"Relation Name"`
	SubplanName  string `json:"Subplan Name"`
	TargetTables []struct {
		Schema       string `json:"Schema"`
		RelationName string `json:"Relation Name"`
	} `json:"Target Tables"`
	Plans []explainNode `json:"Plans"`
}

// planned is each relation the head adds that text's generic plan writes, in a ModifyTable node of
// its own or of a CTE, or locks, in a scan under a LockRows node. It plans text by the simple
// protocol, which leaves its parameters unbound, where EXPLAIN's GENERIC_PLAN infers their types;
// where it cannot, as for a parameter whose type the statement's Parse named, it plans the
// statement prepared with those types and run with NULLs, under force_generic_plan.
func (j *statementJudge) planned(ctx context.Context, text string, types []uint32) ([]string, error) {
	connection := j.conn.Conn().PgConn()
	results, err := connection.Exec(ctx, "explain (verbose, format json, generic_plan) "+text).ReadAll()
	var plan []byte
	var refusal *pgconn.PgError
	switch {
	case err == nil:
		plan = results[0].Rows[0][0]
	case errors.As(err, &refusal) && (refusal.Code == "42P18" || refusal.Code == "42P08") && types != nil:
		if plan, err = j.plannedPrepared(ctx, text, types); err != nil {
			return nil, err
		}
	default:
		return nil, err
	}
	var explained []struct {
		Plan explainNode `json:"Plan"`
	}
	if err := json.Unmarshal(plan, &explained); err != nil || len(explained) != 1 {
		return nil, fmt.Errorf("its plan does not read as one JSON plan (%v): %s", err, plan)
	}
	found := map[string]bool{}
	var walk func(node explainNode, locking bool)
	walk = func(node explainNode, locking bool) {
		if node.NodeType == "ModifyTable" {
			relations := []string{node.Schema + "." + node.RelationName}
			for _, target := range node.TargetTables {
				relations = append(relations, target.Schema+"."+target.RelationName)
			}
			for _, relation := range relations {
				if j.catalog.added[relation] {
					found[fmt.Sprintf("it writes %s, which the head adds (%s%s)", relation, strings.ToLower(node.Operation), cteOf(node))] = true
				}
			}
		}
		locking = locking || node.NodeType == "LockRows"
		if locking && node.RelationName != "" && j.catalog.added[node.Schema+"."+node.RelationName] {
			found[fmt.Sprintf("it locks rows of %s, which the head adds", node.Schema+"."+node.RelationName)] = true
		}
		for _, child := range node.Plans {
			walk(child, locking)
		}
	}
	walk(explained[0].Plan, false)
	return slices.Sorted(maps.Keys(found)), nil
}

func cteOf(node explainNode) string {
	if strings.HasPrefix(node.SubplanName, "CTE ") {
		return ", in " + node.SubplanName
	}
	return ""
}

// plannedPrepared is the generic plan of text prepared with types and run with NULLs: the plan
// GENERIC_PLAN gives, for a statement whose parameter types its text alone does not fix.
func (j *statementJudge) plannedPrepared(ctx context.Context, text string, types []uint32) ([]byte, error) {
	connection := j.conn.Conn().PgConn()
	j.prepared++
	name := fmt.Sprintf("direct_call_%d", j.prepared)
	description, err := connection.Prepare(ctx, name, text, types)
	if err != nil {
		return nil, err
	}
	defer func() { _ = connection.Deallocate(context.WithoutCancel(ctx), name) }()
	arguments := ""
	if count := len(description.ParamOIDs); count > 0 {
		arguments = "(" + strings.TrimSuffix(strings.Repeat("null, ", count), ", ") + ")"
	}
	results, err := connection.Exec(ctx, "begin; set local plan_cache_mode = force_generic_plan; "+
		"explain (verbose, format json) execute "+name+arguments+"; rollback").ReadAll()
	if err != nil {
		if _, rollback := connection.Exec(context.WithoutCancel(ctx), "rollback").ReadAll(); rollback != nil {
			return nil, errors.Join(err, rollback)
		}
		return nil, err
	}
	return results[2].Rows[0][0], nil
}

func firstChars(statement string, n int) string {
	text := strings.Join(strings.Fields(statement), " ")
	if len(text) > n {
		return text[:n] + "..."
	}
	return text
}

var dollarTag = regexp.MustCompile(`^\$(?:(?:[A-Za-z_]|[^\x00-\x7F])(?:[A-Za-z_0-9]|[^\x00-\x7F])*)?\$`)

func identifierByte(b byte) bool {
	return b == '_' || b == '$' || b >= 0x80 || (b >= '0' && b <= '9') || (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

type sqlSpanKind int

const (
	sqlCodeSpan sqlSpanKind = iota
	sqlLineComment
	sqlBlockComment
	sqlString
	sqlQuotedIdentifier
)

type sqlSpan struct {
	kind sqlSpanKind
	text string
}

func sqlSpans(src string) iter.Seq[sqlSpan] {
	return func(yield func(sqlSpan) bool) {
		codeFrom := 0
		for i := 0; i < len(src); {
			start, end := i, i
			var kind sqlSpanKind
			switch rest := src[i:]; {
			case strings.HasPrefix(rest, "--"):
				kind, end = sqlLineComment, len(src)
				if newline := strings.IndexByte(rest, '\n'); newline >= 0 {
					end = i + newline
				}
			case strings.HasPrefix(rest, "/*"):
				kind = sqlBlockComment
				for depth := 0; end < len(src); {
					switch {
					case strings.HasPrefix(src[end:], "/*"):
						depth, end = depth+1, end+2
					case strings.HasPrefix(src[end:], "*/"):
						depth, end = depth-1, end+2
					default:
						end++
					}
					if depth == 0 {
						break
					}
				}
			case src[i] == '\'':
				escapes := i > 0 && (src[i-1] == 'E' || src[i-1] == 'e') && (i == 1 || !identifierByte(src[i-2]))
				if escapes {
					start = i - 1
				}
				kind, end = sqlString, spanQuotedEnd(src, i, escapes)
			case src[i] == '"':
				kind, end = sqlQuotedIdentifier, spanQuotedEnd(src, i, false)
			case src[i] == '$' && (i == 0 || !identifierByte(src[i-1])) && dollarTag.MatchString(rest):
				tag := dollarTag.FindString(rest)
				kind, end = sqlString, len(src)
				if close := strings.Index(rest[len(tag):], tag); close >= 0 {
					end = i + len(tag) + close + len(tag)
				}
			default:
				i++
				continue
			}
			if start > codeFrom && !yield(sqlSpan{sqlCodeSpan, src[codeFrom:start]}) {
				return
			}
			if !yield(sqlSpan{kind, src[start:end]}) {
				return
			}
			i, codeFrom = end, end
		}
		if codeFrom < len(src) {
			yield(sqlSpan{sqlCodeSpan, src[codeFrom:]})
		}
	}
}

func spanQuotedEnd(src string, open int, escapes bool) int {
	quote := src[open]
	for i := open + 1; i < len(src); i++ {
		switch {
		case escapes && src[i] == '\\':
			i++
		case src[i] == quote && i+1 < len(src) && src[i+1] == quote:
			i++
		case src[i] == quote:
			return i + 1
		}
	}
	return len(src)
}
