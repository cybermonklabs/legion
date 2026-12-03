package api

//ci:reads packages/envoy/internal/dispatch/store/migrations/*.sql `packages/envoy/internal/dispatch/api/projection_store_test.go#requireNoMigrationWritesAProjection`, which `packages/envoy/internal/dispatch/api/projection_store_test.go#TestNoProjectionRowIsWrittenWithoutTheStore` calls, reads each .sql file of the store's migrations for a write of a projected table

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus/censustest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// projectedTables are the tables migration 20261109022248 made projections of the node and
// tuple store: each row of them names the node it is the projection of, and that node is
// written by the same transaction, before the row. They are the tables
// censustest.ProjectedColumns lists, in order, so a table added there is one this test holds.
var projectedTables = slices.Sorted(maps.Keys(censustest.ProjectedColumns))

// TestNoProjectionRowIsWrittenWithoutTheStore holds every writer of a projected table to the
// one rule the projections rest on: a row of one of them is written only by a transaction that
// writes the row's node in the store first, and the two commit together or not at all.
//
// The source half is the code-rule analyzer projectionwrites (internal/lint/projectionwrites): it
// names every statement of the module's Go code that writes a projected table, so a new writer
// cannot arrive unnoticed, and holds each one that makes or unmakes a row or sets a column the
// store states to the store writer's call path. This test holds the SQL of the same rule - no
// migration, and no stored function or trigger of the schema, makes or unmakes a row of a
// projected table or sets a column the store states (projectedColumns, which holds every column
// of a projected table the census compares, as graphcensus's
// TestEveryColumnTheCensusComparesIsOneTheProjectionScanHolds requires) - and its Postgres halves
// are the proof: a failure injected between the two writes leaves neither side, a row whose node
// was never written is refused inside the statement that writes it, the real write paths leave
// every row they insert with its node and its tuples from the transaction that inserted the row,
// and an update of a column a tuple projects carries the transaction of the tuple it appended.
func TestNoProjectionRowIsWrittenWithoutTheStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("no migration writes a projected table", func(t *testing.T) {
		requireNoMigrationWritesAProjection(t)
	})

	run := newProjectionRun(t)
	t.Run("no stored function or trigger writes a projected table", func(t *testing.T) {
		requireNoStoredFunctionWritesAProjection(t, ctx, run)
	})
	t.Run("no projected table carries a deferred check", func(t *testing.T) {
		requireNoDeferredCheckOnAProjection(t, ctx, run)
	})
	t.Run("a row naming a node the store does not hold is refused inside the statement", func(t *testing.T) {
		requireTheForeignKeyRefusesInsideTheStatement(t, ctx, run)
	})
	t.Run("every statement of a write runs in the node write's own transaction", func(t *testing.T) {
		requireOneTransactionPerWrite(t, ctx, run)
	})
	t.Run("a failure between the two writes leaves neither side", func(t *testing.T) {
		requireNeitherSideSurvivesAFailure(t, ctx, run)
	})
	// The rows are read before any step of the run updates one: an update moves a row's xmin to
	// its own transaction, which the row's node need not share, so the reparent below comes after.
	t.Run("the real write paths leave every row they insert with its node and its tuples", func(t *testing.T) {
		requireEveryRowHasItsNodeAndTuples(t, ctx, run)
	})
	t.Run("a reparent's row carries the transaction of the part_of tuple it appended", func(t *testing.T) {
		requireAReparentCarriesItsTuplesTransaction(t, ctx, run)
	})
	t.Run("no kind outside the list this change moves reached the store", func(t *testing.T) {
		requireOnlyTheMovedKindsReachedTheStore(t, ctx, run)
	})
	t.Run("two writers over one node commit one after the other", func(t *testing.T) {
		requireTwoWritersOverOneNodeCommitInTurn(t, ctx, run)
	})
}

// --- the statement scan -----------------------------------------------------------------

// projectionWriteHead matches the head of every statement that writes a projected table
// (projectedTables): an insert or a delete, which makes or unmakes a row, and an update, which
// changes columns of a row that is already there.
var projectionWriteHead = regexp.MustCompile(`(?is)\b(insert\s+into|delete\s+from|update)\s+(?:only\s+)?(` +
	literalAlternation(projectedTables) + `)\b`)

// literalAlternation is a regular expression matching any one of words, each read literally.
func literalAlternation(words []string) string {
	quoted := make([]string, len(words))
	for index, word := range words {
		quoted[index] = regexp.QuoteMeta(word)
	}
	return strings.Join(quoted, "|")
}

// projectedColumns are the columns of each projected table that the store states, each with
// what states it: censustest.ProjectedColumns, which says why each one stands there, and which
// graphcensus's TestEveryColumnTheCensusComparesIsOneTheProjectionScanHolds holds to every
// column of a projected table the census compares.
var projectedColumns = censustest.ProjectedColumns

// anchorKeysOutsideTheTuple are the keys of a comment's anchor that its anchored_to tuple does
// not state: where in the artifact the anchor sits and whether it still finds its text. A
// jsonb_set of these alone sets no projected column.
var anchorKeysOutsideTheTuple = []string{"block_id", "orphaned", "quote"}

// updateSet matches what follows an update's table up to its assignments: the alias the
// statement may give the table, and set.
var updateSet = regexp.MustCompile(`(?is)^\s+(?:(?:as\s+)?\w+\s+)?set\b`)

// setListEnd matches the words an update's set list ends at, where they stand outside
// parentheses and quotes.
var setListEnd = regexp.MustCompile(`(?i)\b(?:from|where|returning)\b`)

// assignedColumn matches a column an assignment names. anchorColumn and anchorKeyPath match the
// first two arguments of a jsonb_set anchorKeys reads: the anchor itself, and the path of one of
// its keys.
var (
	assignedColumn = regexp.MustCompile(`^[a-z_][a-z0-9_$]*$`)
	anchorColumn   = regexp.MustCompile(`(?i)^(?:\w+\.)?anchor$`)
	anchorKeyPath  = regexp.MustCompile(`(?i)^'\{\s*"?([a-z_][a-z0-9_]*)"?\s*\}'(?:\s*::\s*text\s*\[\s*\])?$`)
)

// matchedClause is one statement found that writes a projected table: its table, how the scan
// names it, and whether the store writer's call path must hold it.
type matchedClause struct {
	table, text string
	held        bool
}

// projectionClauses finds every statement of text that writes a projected table. An insert and
// a delete are held, and an update is held when it sets a column a tuple projects or when the
// scan cannot read what it sets.
func projectionClauses(text string) []matchedClause {
	var found []matchedClause
	for _, match := range projectionWriteHead.FindAllStringSubmatchIndex(text, -1) {
		verb := strings.ToLower(strings.Join(strings.Fields(text[match[2]:match[3]]), " "))
		clause := matchedClause{table: strings.ToLower(text[match[4]:match[5]]), held: true}
		clause.text = verb + " " + clause.table
		if verb == "update" {
			clause.text, clause.held = updateClause(clause.table, text[match[1]:])
		}
		found = append(found, clause)
	}
	return found
}

// updateClause reads what an update of table sets, rest being the statement after the table's
// name, and answers how the scan names the update and whether it sets a column a tuple
// projects (updateSets).
func updateClause(table, rest string) (string, bool) {
	named, held := updateSets(table, rest)
	return updateText(table, named), held
}

// updateText is how the scan names an update of the table label names, which sets what named
// says (updateSets): nil for a set list the scan cannot read.
func updateText(label string, named []string) string {
	if named == nil {
		return "update " + label + ", whose set list the scan cannot read"
	}
	return "update " + label + " setting " + strings.Join(named, ", ")
}

// updateSets reads the set list of an update of table, rest being the statement after the
// table's name: each assignment as the scan names it, and whether one sets a column a tuple
// projects (projectedColumns, read for that table). An assignment the scan cannot read is held
// as one that does, and so is a set list it cannot find, for which it answers no names.
func updateSets(table, rest string) ([]string, bool) {
	set := updateSet.FindStringIndex(rest)
	if set == nil {
		return nil, true
	}
	assignments, _ := splitOutside(rest[set[1]:], setListEnd)
	named := []string{}
	held := false
	for _, assignment := range assignments {
		target, value, ok := strings.Cut(assignment, "=")
		columns := assignedColumns(target)
		if !ok || columns == nil {
			named = append(named, strconv.Quote(strings.Join(strings.Fields(assignment), " "))+", which the scan cannot read")
			held = true
			continue
		}
		for _, column := range columns {
			states, projected := projectedColumns[table][column]
			switch {
			case table == "comments" && column == "anchor" && len(columns) == 1:
				write, projects := anchorWrite(value)
				named = append(named, write)
				held = held || projects
			case projected:
				named = append(named, column+" ("+states+")")
				held = true
			default:
				named = append(named, column)
			}
		}
	}
	return named, held
}

// assignedColumns answers the columns the target of one assignment names - one column, or a
// parenthesised list of them - each without the subscript or field it may assign into, and nil
// for a target the scan cannot read.
func assignedColumns(target string) []string {
	target = strings.TrimSpace(target)
	if strings.HasPrefix(target, "(") && strings.HasSuffix(target, ")") {
		target = target[1 : len(target)-1]
	}
	var columns []string
	for _, name := range strings.Split(target, ",") {
		name = strings.TrimSpace(name)
		if cut := strings.IndexAny(name, "[."); cut >= 0 {
			name = name[:cut]
		}
		name = strings.ToLower(strings.Trim(name, `"`))
		if !assignedColumn.MatchString(name) {
			return nil
		}
		columns = append(columns, name)
	}
	return columns
}

// anchorWrite names what value, what an assignment gives a comment's anchor, writes of it, and
// whether that sets the column the anchored_to tuple projects. A jsonb_set of keys of
// anchorKeysOutsideTheTuple alone, one over another, keeps the artifact that tuple names and
// sets nothing it projects. A jsonb_set of the artifact_id key sets it, and so does every other
// write of the anchor - the whole anchor, or a key the scan cannot tell from the artifact's.
func anchorWrite(value string) (string, bool) {
	keys, readable := anchorKeys(value)
	if !readable || len(keys) == 0 {
		return "anchor (" + projectedColumns["comments"]["anchor"] + ")", true
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	named := "the anchor's " + strings.Join(keys, " and ") + " key"
	if len(keys) > 1 {
		named += "s"
	}
	for _, key := range keys {
		if !slices.Contains(anchorKeysOutsideTheTuple, key) {
			return named + " (" + projectedColumns["comments"]["anchor"] + ")", true
		}
	}
	return named, false
}

// anchorKeys reads value as the anchor itself or a jsonb_set of one key of what it is given,
// that being the anchor or another such jsonb_set, and answers the keys it sets, innermost first.
// It answers false for any other value.
func anchorKeys(value string) ([]string, bool) {
	value = strings.TrimSpace(value)
	if anchorColumn.MatchString(value) {
		return []string{}, true
	}
	open := strings.IndexByte(value, '(')
	if open < 0 || !strings.EqualFold(strings.TrimSpace(value[:open]), "jsonb_set") {
		return nil, false
	}
	inside := value[open+1:]
	arguments, end := splitOutside(inside, nil)
	if end == len(inside) || inside[end] != ')' || strings.TrimSpace(inside[end+1:]) != "" {
		return nil, false
	}
	if len(arguments) != 3 && len(arguments) != 4 {
		return nil, false
	}
	path := anchorKeyPath.FindStringSubmatch(strings.TrimSpace(arguments[1]))
	if path == nil {
		return nil, false
	}
	keys, readable := anchorKeys(arguments[0])
	if !readable {
		return nil, false
	}
	return append(keys, strings.ToLower(path[1])), true
}

// splitOutside splits text at its commas that stand outside parentheses, quotes and SQL
// comments, up to the first closing parenthesis text did not open, the first semicolon, or the
// first match of stop, each outside them too. It answers the parts and the index it stopped at.
func splitOutside(text string, stop *regexp.Regexp) ([]string, int) {
	ends := map[int]bool{}
	if stop != nil {
		for _, at := range stop.FindAllStringIndex(text, -1) {
			ends[at[0]] = true
		}
	}
	var parts []string
	depth, start := 0, 0
	for index := 0; index < len(text); index++ {
		switch char := text[index]; {
		case char == '\'' || char == '"':
			index = closingQuote(text, index)
		case strings.HasPrefix(text[index:], "--"):
			if newline := strings.IndexByte(text[index:], '\n'); newline >= 0 {
				index += newline
			} else {
				index = len(text)
			}
		case char == '(':
			depth++
		case char == ')' && depth > 0:
			depth--
		case depth > 0:
			// Inside parentheses only their nesting is read.
		case char == ')' || char == ';' || ends[index]:
			return append(parts, text[start:index]), index
		case char == ',':
			parts = append(parts, text[start:index])
			start = index + 1
		}
	}
	return append(parts, text[start:]), len(text)
}

// closingQuote answers the index of the quote that closes the one at open, a doubled quote
// standing for one inside, or the end of text where none does.
func closingQuote(text string, open int) int {
	for index := open + 1; index < len(text); index++ {
		if text[index] != text[open] {
			continue
		}
		if index+1 < len(text) && text[index+1] == text[open] {
			index++
			continue
		}
		return index
	}
	return len(text)
}

// requireNoMigrationWritesAProjection reads every migration of the schema: none of them makes
// or unmakes a row of a projected table or sets a column a tuple projects, so no row of one and
// no such column was ever written outside a writer. An update of another column, which restates
// nothing the store holds, is listed.
func requireNoMigrationWritesAProjection(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir("../store/migrations")
	if err != nil {
		t.Fatalf("read the migrations: %v", err)
	}
	read := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		body, err := os.ReadFile(filepath.Join("../store/migrations", entry.Name()))
		if err != nil {
			t.Fatalf("read migration %s: %v", entry.Name(), err)
		}
		read++
		for _, clause := range projectionClauses(pgmigrate.WithoutComments(string(body))) {
			if !clause.held {
				t.Logf("migration %s: %s: no column it sets is one a tuple projects", entry.Name(), clause.text)
				continue
			}
			t.Errorf("migration %s writes %s: %s", entry.Name(), clause.table, clause.text)
		}
	}
	if read == 0 {
		t.Fatal("no migration was read, so nothing was checked")
	}
	t.Logf("%d migrations read, none making or unmaking a row of a projected table or setting a column a tuple projects", read)
}

// --- the fixture the Postgres halves run on ---------------------------------------------

// projectionRun is one database the real write paths wrote: an issue with its spec document, a
// plain comment, a comment anchored to that document, a comment on a project document, a
// session's reply to a mention, which is the delivery path's own write, and a project document
// holding a quote, one of whose paragraphs the run later moves out of that quote.
type projectionRun struct {
	handler  http.Handler
	database *store.Store
	issue    string
	specID   string
	specRef  string
	project  string
	// comments are the ids every comment the run wrote, and documents the artifact ids whose
	// blocks the index wrote.
	comments  []string
	projectID string
	// moverID is the document requireAReparentCarriesItsTuplesTransaction reparents a block of.
	moverID string
}

func newProjectionRun(t *testing.T) *projectionRun {
	t.Helper()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(listener.Close)
	// The run's pool reports every statement to connectionWatch, so a watched write's statements
	// are read on the connection each of them ran on, the ones a helper ran outside the
	// transaction it was handed among them.
	handler, database, _ := newTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clocktest.Held(), store: storetest.TracedStore(t, storetest.Open(t), connectionWatch{}),
	})
	issue := createInteractionIssue(t, handler, "PROJ", "A projection of its node",
		"# Spec\n\nA passage the anchor names.\n")
	run := &projectionRun{handler: handler, database: database, issue: issue.Key, specID: issue.PrimaryArtifactID, project: "PROJ"}
	if err := database.Pool.QueryRow(context.Background(),
		`select ref_key from artifacts where id = $1::uuid`, run.specID).Scan(&run.specRef); err != nil {
		t.Fatalf("read the spec's address: %v", err)
	}

	plain := createThreadComment(t, handler, run.issue, map[string]any{"body": "A plain remark."}, "alice")
	anchored := createThreadComment(t, handler, run.issue, map[string]any{
		"body": "A remark on the passage.", "anchor": map[string]any{"artifact": "spec", "quote": "passage"},
	}, "alice")
	// The document cites the issue, so the block index writes a block_refs row too: a link a
	// block holds is the third projection, and it is written beside the node of the block
	// holding it.
	document := createProjectDocument(t, handler, run.project, "Design notes",
		"# Design notes\n\nA project passage citing dispatch://"+run.issue+".\n")
	run.projectID = document.ID
	owned := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
		"body": "A remark the document owns.",
	}, "alice")
	if owned.Code != http.StatusCreated {
		t.Fatalf("comment on the project document: status=%d body=%s", owned.Code, owned.Body.String())
	}
	ownedComment := decodeBody[model.Comment](t, owned)
	// The document a later step reparents a block of (moverMarkdown). Its rows are inserted here,
	// with every other row the strict read holds to its inserting transaction.
	run.moverID = createProjectDocument(t, handler, run.project, "Moves", moverMarkdown).ID

	mentioned := decodeMentionedComment(t, postMentionedComment(t, handler, run.issue, map[string]any{
		"body": "Can this ship, @s1?", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	answered := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+mentioned.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Yes, it can ship.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("answer the mention: status=%d body=%s", answered.Code, answered.Body.String())
	}
	reply := decodeBody[model.Comment](t, answered)
	run.comments = []string{plain.ID, anchored.ID, ownedComment.ID, mentioned.ID, reply.ID}
	return run
}

// requireNoStoredFunctionWritesAProjection reads the catalogue: no function of the schema and
// no trigger makes or unmakes a row of a projected table or sets a column a tuple projects, so a
// write hidden in plpgsql is found where the Go sources cannot show it. Each scan gathers every
// such write it finds and fails on a set that is not empty, naming each row of it: a scan that
// only logs its rows cannot fail.
func requireNoStoredFunctionWritesAProjection(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	// prolang is the oid of a pg_language row, so the language is named through pg_language.
	// An internal function's body is the name of a C entry point, not statements, so it is left
	// out. 'internal'::regtype::oid is the oid of the type named internal (2281), which no
	// language has, so comparing prolang with it left nothing out.
	functions, read := catalogueProjectionWrites(t, ctx, run, `
		select p.proname, p.prosrc
		from pg_proc p
		join pg_namespace n on n.oid = p.pronamespace
		where n.nspname = current_schema()
			and p.prolang <> (select l.oid from pg_language l where l.lanname = 'internal')
	`)
	if read == 0 {
		t.Fatal("no stored function was read, so nothing was checked")
	}
	if len(functions) != 0 {
		t.Errorf("stored functions write a projected table:\n  %s", strings.Join(functions, "\n  "))
	}
	// Every trigger of the schema, on whichever table, with the body it runs: a trigger on any
	// table can write a projected table, and a deferred constraint trigger writes it at COMMIT,
	// where no writer can be named.
	triggers, fired := catalogueProjectionWrites(t, ctx, run, `
		select c.relname || '.' || t.tgname
				|| case when t.tgdeferrable then ' (deferrable constraint trigger)' else '' end
				|| ' -> ' || p.proname,
			p.prosrc
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		join pg_namespace n on n.oid = c.relnamespace
		join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal and n.nspname = current_schema()
	`)
	if fired == 0 {
		t.Fatal("no trigger was read, so nothing was checked")
	}
	if len(triggers) != 0 {
		t.Errorf("triggers write a projected table:\n  %s", strings.Join(triggers, "\n  "))
	}
	t.Logf("%d stored functions and %d triggers of the schema read", read, fired)
}

// catalogueProjectionWrites runs a catalogue query answering a name and the body it runs, and
// answers every write of a projected table those bodies hold that the store writer's path must
// hold (projectionClauses), each named by its row, with how many rows it read. An update of a
// column no tuple projects is listed.
func catalogueProjectionWrites(t *testing.T, ctx context.Context, run *projectionRun, query string) ([]string, int) {
	t.Helper()
	rows, err := run.database.Pool.Query(ctx, query)
	if err != nil {
		t.Fatalf("read the catalogue: %v", err)
	}
	defer rows.Close()
	var writes []string
	read := 0
	for rows.Next() {
		var name, body string
		if err := rows.Scan(&name, &body); err != nil {
			t.Fatalf("read a row of the catalogue: %v", err)
		}
		read++
		for _, clause := range projectionClauses(pgmigrate.WithoutComments(body)) {
			if !clause.held {
				t.Logf("%s: %s: no column it sets is one a tuple projects", name, clause.text)
				continue
			}
			writes = append(writes, fmt.Sprintf("%s writes %s: %s", name, clause.table, clause.text))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the catalogue: %v", err)
	}
	return writes, read
}

// deferredCountersOfAProjection is the deferred work a projected table may carry: work that
// checks nothing about the projection, so running it at COMMIT takes no check away from the
// writer. comments_watermark raises the comment list's ETag counter for every write of a
// comment row (migration 20261106020619). It is deferred because an immediate trigger takes
// the counter row where the write happens and holds it to commit, which serialises every
// comment write of one issue behind the longest transaction touching it. A constraint trigger
// stands in pg_constraint as well as pg_trigger, so both of its spellings are named.
var deferredCountersOfAProjection = []string{
	"comments constraint comments_watermark",
	"comments trigger comments_watermark",
}

// requireNoDeferredCheckOnAProjection proves the foreign key is checked where the row is
// written: no constraint and no trigger of a projected table is deferrable, so nothing queues
// the check for COMMIT, where a writer could no longer be named. The counters named above are
// the exception, each one work the writer is not waiting on an answer from.
func requireNoDeferredCheckOnAProjection(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	deferred, err := readStrings(ctx, run.database.Pool, `
		select c.relname || ' constraint ' || n.conname
		from pg_constraint n join pg_class c on c.oid = n.conrelid
		where c.relname = any($1) and n.condeferrable
		union all
		select c.relname || ' trigger ' || t.tgname
		from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where c.relname = any($1) and t.tgdeferrable
		order by 1
	`, projectedTables)
	if err != nil {
		t.Fatalf("read the deferred checks of the projected tables: %v", err)
	}
	deferred = slices.DeleteFunc(deferred, func(found string) bool {
		return slices.Contains(deferredCountersOfAProjection, found)
	})
	if len(deferred) != 0 {
		t.Errorf("the projected tables carry deferred checks %v, and a deferred check runs at COMMIT, away from the writer", deferred)
	}
	keys, err := readStrings(ctx, run.database.Pool, `
		select c.relname || ' ' || n.conname from pg_constraint n join pg_class c on c.oid = n.conrelid
		where c.relname = any($1) and n.contype = 'f' and n.confrelid = 'graph_nodes'::regclass
		order by 1
	`, projectedTables)
	if err != nil {
		t.Fatalf("read the node foreign keys: %v", err)
	}
	if len(keys) != len(projectedTables) {
		t.Errorf("the tables carry %v, want one foreign key to graph_nodes on each of %v", keys, projectedTables)
	}
}

// requireTheForeignKeyRefusesInsideTheStatement writes a projection row with the node write
// left out. The insert itself is refused, and the transaction is aborted from that statement
// on, which is what a check that is not deferred means.
func requireTheForeignKeyRefusesInsideTheStatement(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	tx, err := run.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write with no node: %v", err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `
		insert into comments (issue_key, author, body, node_kind, node_address)
		values ($1, '{"kind":"user","id":"alice"}', 'A row whose node was never written.', $2, gen_random_uuid()::text)
	`, run.issue, graphstore.KindComment)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "23503" {
		t.Fatalf("the insert of a row naming no node answered %v, want the foreign key's 23503", err)
	}
	if _, err := tx.Exec(ctx, `select 1`); err == nil {
		t.Error("the transaction read on after the refusal, so the check did not run inside the statement")
	}
}

// --- the watched transaction ------------------------------------------------------------

// issuedStatement is one statement a writer ran, with the backend it ran on and the
// transaction it belonged to.
type issuedStatement struct {
	sql  string
	pid  int32
	txid int64
}

// watchedTx is the transaction a writer under test runs in. It records what every statement
// the writer issues ran on, and can fail the write at a statement of the test's choosing,
// either before the statement runs (the writer is handed an error) or by aborting the
// transaction so the statement itself errors.
type watchedTx struct {
	pgx.Tx
	statements []issuedStatement
	// failBefore is the number of statements to let through; -1 lets every one through. A
	// value equal to the count of a whole write fails nothing, and the caller injects the
	// failure itself once the write has run.
	failBefore int
	abort      bool
	injected   bool
	// traced is every statement the write issued on the run's pool, read by the tracer on the
	// connection each ran on (connectionWatch): a statement a helper sent through a pooled
	// connection never passes through this transaction, and is recorded there all the same.
	traced *watchedWrite
	// backend is the process id of the connection the transaction holds, read when it began.
	backend uint32
}

// connectionWatch is the tracer on the run's pool. It keeps nothing itself: a write under watch
// carries its own record on its context (watchedWriteKey), so a statement is recorded for the
// write that issued it, whichever connection of the pool it ran on, and the run's other work is
// recorded nowhere.
type connectionWatch struct{}

// watchedWriteKey marks the context of one watched write with the record its statements go to.
type watchedWriteKey struct{}

// tracedStatement is one statement a watched write issued, with the backend process id of the
// connection it ran on.
type tracedStatement struct {
	sql string
	pid uint32
}

// watchedWrite is what one watched write issued on the run's pool, in the order it issued it.
type watchedWrite struct {
	mu         sync.Mutex
	statements []tracedStatement
}

func (w *watchedWrite) add(sql string, pid uint32) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.statements = append(w.statements, tracedStatement{sql: strings.Join(strings.Fields(sql), " "), pid: pid})
}

func (w *watchedWrite) all() []tracedStatement {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.statements)
}

// index answers the position of the first statement holding clause, and -1 for none.
func (w *watchedWrite) index(clause string) int {
	for position, statement := range w.all() {
		if strings.Contains(statement.sql, clause) {
			return position
		}
	}
	return -1
}

// elsewhere is every statement the write ran on a connection other than the one its
// transaction holds, each named with the backend it ran on: the helper that sent it is the
// writer's code that ran it outside the transaction it was handed.
func (w *watchedTx) elsewhere() []string {
	var off []string
	for _, statement := range w.traced.all() {
		if statement.pid != w.backend {
			off = append(off, fmt.Sprintf("backend %d: %s", statement.pid, statement.sql))
		}
	}
	return off
}

func (connectionWatch) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if write, watched := ctx.Value(watchedWriteKey{}).(*watchedWrite); watched {
		write.add(data.SQL, conn.PgConn().PID())
	}
	return ctx
}

func (connectionWatch) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The batch half: a statement sent in a batch is reported here rather than as a query start, and
// a write that batches its statements is watched as one that sends them one by one.
func (connectionWatch) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (connectionWatch) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if write, watched := ctx.Value(watchedWriteKey{}).(*watchedWrite); watched {
		write.add(data.SQL, conn.PgConn().PID())
	}
}

func (connectionWatch) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// errInjected is the failure the test injects between two writes.
var errInjected = errors.New("injected failure between the node write and the projection write")

func (w *watchedTx) before(ctx context.Context, sql string) error {
	if w.failBefore >= 0 && len(w.statements) == w.failBefore && !w.injected {
		w.injected = true
		if !w.abort {
			return errInjected
		}
		// One statement of the write errors: the transaction is aborted under it, so the
		// statement the writer issues next is the one that fails.
		_, _ = w.Tx.Exec(ctx, `select 1 / 0`)
	}
	statement := issuedStatement{sql: strings.Join(strings.Fields(sql), " ")}
	if err := w.Tx.QueryRow(ctx, `
		select activity.pid, txid_current() from pg_stat_activity activity where activity.pid = pg_backend_pid()
	`).Scan(&statement.pid, &statement.txid); err != nil {
		// An aborted transaction answers nothing; the statement is still recorded, since what
		// the writer issued is what this watch is for.
		statement.pid, statement.txid = 0, 0
	}
	w.statements = append(w.statements, statement)
	return nil
}

func (w *watchedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := w.before(ctx, sql); err != nil {
		return pgconn.CommandTag{}, err
	}
	return w.Tx.Exec(ctx, sql, args...)
}

func (w *watchedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := w.before(ctx, sql); err != nil {
		return nil, err
	}
	return w.Tx.Query(ctx, sql, args...)
}

func (w *watchedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := w.before(ctx, sql); err != nil {
		return errorRow{err}
	}
	return w.Tx.QueryRow(ctx, sql, args...)
}

// SendBatch records each statement of a write phase's batch (store.WriteBatch) as Exec records
// one, in the order the batch holds them, and then sends the batch. A failure injected at one of
// them fails the whole batch, as the batch is sent at once: none of its statements runs.
func (w *watchedTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	for _, queued := range b.QueuedQueries {
		if err := w.before(ctx, queued.SQL); err != nil {
			return errorBatch{err}
		}
	}
	return w.Tx.SendBatch(ctx, b)
}

// errorBatch answers an injected failure to a caller that reads a batch's results.
type errorBatch struct{ err error }

func (r errorBatch) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, r.err }
func (r errorBatch) Query() (pgx.Rows, error)         { return nil, r.err }
func (r errorBatch) QueryRow() pgx.Row                { return errorRow{r.err} }
func (r errorBatch) Close() error                     { return r.err }
func (r errorBatch) Tx() pgx.Tx                       { return nil }

// errorRow answers an injected failure to a caller that reads one row.
type errorRow struct{ err error }

func (r errorRow) Scan(...any) error { return r.err }

// after is the failure injected once a write has run every statement it has, which is the
// direction that fails after the last of the two writes.
func (w *watchedTx) after(ctx context.Context) error {
	if w.failBefore < 0 || w.injected {
		return nil
	}
	w.injected = true
	if !w.abort {
		return errInjected
	}
	_, err := w.Tx.Exec(ctx, `select 1 / 0`)
	return err
}

// index answers the position of the first statement holding clause, and -1 for none.
func (w *watchedTx) index(clause string) int {
	for position, statement := range w.statements {
		if strings.Contains(statement.sql, clause) {
			return position
		}
	}
	return -1
}

// projectionWriter is one writer of a projected table as this test drives it: the write
// itself, run in the transaction it is handed, and the rows it leaves behind, read back from a
// connection of their own.
type projectionWriter struct {
	name string
	// table is the projected table the write's projection statement writes, and node the
	// clause that writes the row's node.
	table string
	// write runs the whole write - the node, the row, and the facts the row projects - in the
	// caller's transaction.
	write func(ctx context.Context, tx pgx.Tx) error
	// left is what either side of the write left behind, read outside its transaction: every
	// row of the projection and of the store the write would have written, each as the row
	// itself, so a row a rollback left committed is reported as what it holds.
	left func(ctx context.Context) ([]string, error)
}

// projectionWriters are the two writers a transaction of this tree runs: the comment write,
// which writes a comment's node and then its row, and the block index, which writes a version's
// block nodes and then the document_blocks rows that project them.
func projectionWriters(t *testing.T, run *projectionRun) []projectionWriter {
	t.Helper()
	commentID := mustUUID(t, run)
	blockVersion := 900
	blockAddress := run.specRef + "#watched"
	return []projectionWriter{{
		name:  "the comment write",
		table: "comments",
		write: func(ctx context.Context, tx pgx.Tx) error {
			stored, err := commentStored(ctx, tx, commentID, model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC(), nil, &run.projectID, run.project, nil)
			if err != nil {
				return err
			}
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				graphstore.QueueNodes(b, stored.written)
				return nil
			}); err != nil {
				return err
			}
			// The row the node is written for. It carries the columns the write under test
			// owns - the node's address - and no more: what the rest of a comment holds is
			// the create route's, and is not what this writer is.
			if _, err := tx.Exec(ctx, `
				insert into comments (id, issue_key, author, body, node_kind, node_address)
				values ($1::uuid, $2, '{"kind":"user","id":"alice"}', 'A watched remark.', $3, $1)
			`, commentID, run.issue, graphstore.KindComment); err != nil {
				return err
			}
			return graphstore.Caused(ctx, tx, stored.written, graphstore.NoEvent)
		},
		left: func(ctx context.Context) ([]string, error) {
			return readStrings(ctx, run.database.Pool, `
				select 'comments ' || row_to_json(c)::text from comments c where c.id::text = $1
				union all
				select 'graph_nodes ' || row_to_json(n)::text from graph_nodes n where n.kind = 'comment' and n.id = $1
			`, commentID)
		},
	}, {
		name:  "the block index",
		table: "document_blocks",
		write: func(ctx context.Context, tx pgx.Tx) error {
			markdown := "# Watched\n\nA watched passage.\n"
			blocks := []model.ArtifactBlock{{ID: "watched", Type: "paragraph", From: 11, To: len(markdown) - 1}}
			_, won, written, err := refs.IndexBlocks(ctx, tx, run.specID, blockVersion, time.Now().UTC(), markdown, blocks, nil, nil, text.Origins{})
			if err != nil {
				return err
			}
			if !won {
				return fmt.Errorf("the pass at version %d lost the fence, so it wrote nothing to watch", blockVersion)
			}
			return graphstore.Caused(ctx, tx, written, graphstore.NoEvent)
		},
		left: func(ctx context.Context) ([]string, error) {
			return readStrings(ctx, run.database.Pool, `
				select 'document_blocks ' || row_to_json(b)::text from document_blocks b
				where b.artifact_id = $2::uuid and b.node_address = $1
				union all
				select 'graph_nodes ' || row_to_json(n)::text from graph_nodes n where n.kind = 'block' and n.id = $1
			`, blockAddress, run.specID)
		},
	}}
}

func mustUUID(t *testing.T, run *projectionRun) string {
	t.Helper()
	var id string
	if err := run.database.Pool.QueryRow(context.Background(), `select gen_random_uuid()::text`).Scan(&id); err != nil {
		t.Fatalf("draw an id for the watched comment: %v", err)
	}
	return id
}

// requireOneTransactionPerWrite runs each writer in a watched transaction and reads what every
// statement it issued ran on: one backend and one transaction, the node write's.
//
// Two records are read. The tracer on the run's pool saw every statement the write issued, on
// the connection each ran on, so a helper that sent one through a pooled connection of its own
// is caught by the backend that statement ran on, whether or not it wrote anything the rollback
// could leave. The transaction's own record (watchedTx) names the transaction each statement
// it carried ran in. And a row the rollback left committed is read back out of the database and
// reported as the row it is, beside the statements that ran outside the transaction.
func requireOneTransactionPerWrite(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	for _, writer := range projectionWriters(t, run) {
		watched := run.runWatched(t, ctx, writer, -1, false)
		leftover, err := writer.left(ctx)
		if err != nil {
			t.Fatalf("read what %s left behind: %v", writer.name, err)
		}
		if len(leftover) != 0 {
			t.Errorf("%s left these rows committed after its transaction rolled back:\n  %s\nand ran these statements outside that transaction:\n  %s",
				writer.name, strings.Join(leftover, "\n  "), strings.Join(watched.elsewhere(), "\n  "))
		}
		traced := watched.traced.all()
		tracedNode := watched.traced.index("insert into graph_nodes")
		if tracedNode < 0 {
			t.Fatalf("%s issued no node write on the run's pool; it ran %v", writer.name, traced)
		}
		nodeBackend := traced[tracedNode].pid
		if nodeBackend != watched.backend {
			t.Errorf("%s wrote its node on backend %d, and the transaction it was handed holds backend %d",
				writer.name, nodeBackend, watched.backend)
		}
		for position, statement := range traced {
			if statement.pid != nodeBackend {
				t.Errorf("%s ran statement %d on backend %d, and its node write on backend %d: %s",
					writer.name, position, statement.pid, nodeBackend, statement.sql)
			}
		}

		if len(watched.statements) < 2 {
			t.Fatalf("%s issued %d statement through its transaction, which is no write", writer.name, len(watched.statements))
		}
		nodeWrite := watched.index("insert into graph_nodes")
		if nodeWrite < 0 {
			t.Fatalf("%s issued no node write; it ran %v", writer.name, statementTexts(watched.statements))
		}
		projection := watched.index("into " + writer.table)
		if projection < 0 {
			t.Fatalf("%s wrote no row of %s; it ran %v", writer.name, writer.table, statementTexts(watched.statements))
		}
		if projection < nodeWrite {
			t.Errorf("%s writes the %s row at statement %d and its node at %d: the node comes first, because the foreign key is checked inside the row's own statement",
				writer.name, writer.table, projection, nodeWrite)
		}
		wanted := watched.statements[nodeWrite]
		for position, statement := range watched.statements {
			if statement.pid != wanted.pid || statement.txid != wanted.txid {
				t.Errorf("%s ran statement %d on backend %d in transaction %d, and its node write on backend %d in transaction %d: %s",
					writer.name, position, statement.pid, statement.txid, wanted.pid, wanted.txid, statement.sql)
			}
		}
		if off := watched.elsewhere(); len(off) == 0 {
			t.Logf("%s ran %d statements on the run's pool, all on backend %d, and its transaction %d", writer.name, len(traced), nodeBackend, wanted.txid)
		}
	}
}

func statementTexts(statements []issuedStatement) []string {
	texts := make([]string, len(statements))
	for index, statement := range statements {
		texts[index] = statement.sql
	}
	return texts
}

// runWatched runs one writer in a transaction of its own and rolls it back, answering what it
// issued. failBefore is the statement to fail the write at, -1 for a write that is let through.
func (r *projectionRun) runWatched(t *testing.T, ctx context.Context, writer projectionWriter, failBefore int, abort bool) *watchedTx {
	t.Helper()
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", writer.name, err)
	}
	watched := &watchedTx{Tx: tx, failBefore: failBefore, abort: abort,
		traced: &watchedWrite{}, backend: tx.Conn().PgConn().PID()}
	// The write runs on a context carrying its record, so the tracer on the run's pool records
	// every statement it issues, on whichever connection it ran.
	ctx = context.WithValue(ctx, watchedWriteKey{}, watched.traced)
	writeErr := writer.write(ctx, watched)
	if writeErr == nil {
		writeErr = watched.after(ctx)
	}
	if failBefore < 0 && writeErr != nil {
		t.Fatalf("%s failed with nothing injected: %v", writer.name, writeErr)
	}
	if failBefore >= 0 && writeErr == nil {
		t.Errorf("%s ran to the end with a failure injected before statement %d", writer.name, failBefore)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll %s back: %v", writer.name, err)
	}
	return watched
}

// requireNeitherSideSurvivesAFailure fails each writer between its two writes and after both of
// them, as a failure of the writer's own and as a statement of the write erroring, and reads
// neither side afterwards: the node and the row commit together or not at all.
func requireNeitherSideSurvivesAFailure(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	for _, writer := range projectionWriters(t, run) {
		whole := run.runWatched(t, ctx, writer, -1, false)
		projection := whole.index("into " + writer.table)
		if projection < 0 {
			t.Fatalf("%s wrote no row of %s", writer.name, writer.table)
		}
		for _, injection := range []struct {
			what  string
			point int
		}{
			{"before the projection write", projection},
			{"after the projection write", len(whole.statements)},
		} {
			for _, abort := range []bool{false, true} {
				how := "the writer is handed a failure"
				if abort {
					how = "a statement of the write errors"
				}
				failed := run.runWatched(t, ctx, writer, injection.point, abort)
				leftover, err := writer.left(ctx)
				if err != nil {
					t.Fatalf("read what %s left: %v", writer.name, err)
				}
				if len(leftover) != 0 {
					t.Errorf("%s, failed %s while %s, left these rows committed:\n  %s\nand ran these statements outside its transaction:\n  %s\nthe two commit together or not at all",
						writer.name, injection.what, how, strings.Join(leftover, "\n  "), strings.Join(failed.elsewhere(), "\n  "))
				}
			}
		}
		t.Logf("%s: neither side survives a failure before or after the projection write, injected either way", writer.name)
	}
}

// --- what the real write paths left -------------------------------------------------------

// requireEveryRowHasItsNodeAndTuples reads the plain case: every row the run's own requests
// inserted names a node the store holds, and the transaction that inserted the row wrote that
// node and stated at least one fact about it.
//
// A row's xmin is the transaction that wrote it, which is how the three are compared: the row's
// xmin, its node's and each of its tuples'. Both sides are required of every row, so a row whose
// node another transaction wrote, or whose transaction stated no fact about its node, fails
// naming the transactions it read. Every row is read before any step of the run updates one: a
// later update moves the row's xmin to its own transaction, which its node need not share, and
// requireAReparentCarriesItsTuplesTransaction holds such an update to the tuple it appended.
func requireEveryRowHasItsNodeAndTuples(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	for _, table := range projectedTables {
		orphans, err := readStrings(ctx, run.database.Pool, `
			select coalesce(row.node_kind, '(none)') || ' ' || coalesce(row.node_address, '(none)')
				|| ': the row at xmin ' || row.xmin::text
				|| ', its node at xmin ' || coalesce(node.xmin::text, '(no node)')
				|| ', its tuples at xmin ' || coalesce(facts.xmins, '(no tuple)')
			from `+table+` row
			left join graph_nodes node on node.kind = row.node_kind and node.id = row.node_address
			left join lateral (
				select string_agg(distinct fact.xmin::text, ', ') as xmins,
					bool_or(fact.xmin::text = row.xmin::text) as same
				from graph_tuples fact
				where fact.from_kind = row.node_kind and fact.from_id = row.node_address
			) facts on true
			where node.kind is null
			   or node.xmin::text <> row.xmin::text
			   or facts.same is not true
			order by 1
		`)
		if err != nil {
			t.Fatalf("read the rows of %s against the store: %v", table, err)
		}
		if len(orphans) != 0 {
			t.Errorf("%s holds %d row(s) whose node and tuples were not written by the row's own transaction:\n  %s",
				table, len(orphans), strings.Join(orphans, "\n  "))
		}
		var written int
		if err := run.database.Pool.QueryRow(ctx, `select count(*) from `+table).Scan(&written); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
		if written == 0 {
			t.Errorf("the run wrote no row of %s, so nothing of it was read", table)
		}
		t.Logf("%s: %d rows, each with its node and the facts its own transaction stated", table, written)
	}
	for _, comment := range run.comments {
		node, found, err := graphstore.ReadNode(ctx, run.database.Pool, graphstore.KindComment, comment)
		if err != nil || !found {
			t.Fatalf("read the node of comment %s: found %v, %v", comment, found, err)
		}
		if node.Supertag != graphstore.KindComment || node.State != graphstore.StateLive || node.SourceEvent == graphstore.NoEvent {
			t.Errorf("the node of comment %s is %+v, want the comment supertag, live, and caused by the event that stored it", comment, node)
		}
		for attribute, want := range map[string]string{
			graphstore.AttributeVisibility: graphstore.VisibilityProject,
			graphstore.AttributeState:      graphstore.StateLive,
		} {
			value, held, err := graphstore.CurrentValue(ctx, run.database.Pool, graphstore.KindComment, comment, attribute)
			if err != nil {
				t.Fatalf("read the %s of comment %s: %v", attribute, comment, err)
			}
			if !held || value != want {
				t.Errorf("comment %s states %s = %q (held %v), want %q", comment, attribute, value, held, want)
			}
		}
	}
	// The two relations, each on the comment that has one: the anchored comment points at the
	// document its anchor names, and the project document's comment at the document it
	// belongs to.
	anchored := run.relations(t, ctx, graphstore.TupleAnchoredTo)
	if len(anchored) != 1 || anchored[0] != run.specRef {
		t.Errorf("the run's anchored_to tuples point at %v, want the spec alone", anchored)
	}
	owned := run.relations(t, ctx, graphstore.TupleOwnedBy)
	if len(owned) != 1 || !strings.HasPrefix(owned[0], run.project+"/") {
		t.Errorf("the run's owned_by tuples point at %v, want the project document alone", owned)
	}
}

// relations are the far ends every comment of the run holds under kind.
func (r *projectionRun) relations(t *testing.T, ctx context.Context, kind string) []string {
	t.Helper()
	ends, err := readStrings(ctx, r.database.Pool, `
		select to_id from graph_tuples
		where from_kind = $1 and kind = $2 and to_kind = 'artifact' and asserted
		order by to_id
	`, graphstore.KindComment, kind)
	if err != nil {
		t.Fatalf("read the %s tuples of the run's comments: %v", kind, err)
	}
	return ends
}

// moverMarkdown is the document requireAReparentCarriesItsTuplesTransaction reparents a block of:
// a quote holding two paragraphs, the second of which (moverLine) the run moves out of the quote
// to the document's own level. An edit's move lands a block at that level alone
// (pmdoc.MoveBlock), so the block moves out of a container rather than into one, and the quote
// keeps its first paragraph, as a move that would empty it is refused. Each paragraph is one
// line, so the moved one's text reads the same outside the quote as inside it, and the version
// that moves it changes no text of it.
const (
	moverLine     = "A line that moves."
	moverMarkdown = "# Moves\n\n> A quoted line.\n>\n> " + moverLine + "\n"
)

// moverBlock is one document_blocks row of the mover document, as the reparent reads it.
type moverBlock struct {
	id, blockType, excerpt, parent, address, xmin string
	changedVersion                                int
}

// moverBlocks reads every document_blocks row of the run's mover document.
func (r *projectionRun) moverBlocks(t *testing.T, ctx context.Context) []moverBlock {
	t.Helper()
	rows, err := r.database.Pool.Query(ctx, `
		select block_id, type, coalesce(excerpt, ''), coalesce(parent_block_id, ''), coalesce(node_address, ''),
		       xmin::text, changed_version
		from document_blocks where artifact_id = $1::uuid
		order by block_id
	`, r.moverID)
	if err != nil {
		t.Fatalf("read the mover document's blocks: %v", err)
	}
	defer rows.Close()
	var blocks []moverBlock
	for rows.Next() {
		var block moverBlock
		if err := rows.Scan(&block.id, &block.blockType, &block.excerpt, &block.parent, &block.address,
			&block.xmin, &block.changedVersion); err != nil {
			t.Fatalf("scan a block of the mover document: %v", err)
		}
		blocks = append(blocks, block)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the mover document's blocks: %v", err)
	}
	return blocks
}

// requireAReparentCarriesItsTuplesTransaction drives one update of a column a tuple projects
// through a real write path, and reads both transaction ids. The run moves the mover document's
// second quoted paragraph out of its quote, as a person's edit does, and changes no text of it.
// The version that edit settles into is indexed in its own transaction, which appends the
// part_of tuple from the block to the document and the retraction of its part_of the quote, and
// updates the block's document_blocks row to name no parent, the column that tuple projects
// (planBlockParents and queueBlockParents, refs/block_nodes.go): the row's xmin must be that
// tuple's. The block's node is not written again, because nothing of it moved, so its xmin is
// printed beside the two and compared with neither. An update of a column no tuple projects - a
// comment's body, its resolution, a block's text - is the foreign key's and the census's to hold,
// not this one's.
func requireAReparentCarriesItsTuplesTransaction(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	before := run.moverBlocks(t, ctx)
	var moving, quote moverBlock
	for _, block := range before {
		switch {
		case block.blockType == "blockquote":
			quote = block
		case block.blockType == "paragraph" && block.excerpt == moverLine:
			moving = block
		}
	}
	if quote.id == "" || moving.id == "" || moving.parent != quote.id {
		t.Fatalf("the mover document holds %+v, want the paragraph %q inside a quote", before, moverLine)
	}
	moved := dispatchRequest(t, run.handler, http.MethodPost, "/api/v1/artifacts/"+run.moverID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "move", "block": moving.id, "after": "block:" + quote.id}},
	}, "alice")
	if moved.Code != http.StatusOK || !strings.Contains(moved.Body.String(), `"changed":true`) {
		t.Fatalf("move the paragraph out of the quote: status=%d body=%s", moved.Code, moved.Body.String())
	}
	// The edit's version settles after the edit answers. The tuple its block index appends is
	// read once it has committed, and the row after it, so both are the reparent's.
	var asserted []string
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var err error
		asserted, err = readStrings(ctx, run.database.Pool, `
			select xmin::text from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = 'artifact' and asserted
			order by seq
		`, refs.BlockNodeKind, moving.address, graphstore.TuplePartOf)
		if err != nil {
			t.Fatalf("read the moved block's part_of tuple to its document: %v", err)
		}
		if len(asserted) != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("15s after the move the store holds no part_of tuple from %s to its document", moving.address)
		}
	}
	if len(asserted) != 1 {
		t.Fatalf("the store holds %d part_of tuples from %s to its document, want the one its reparent appended", len(asserted), moving.address)
	}
	var after moverBlock
	for _, block := range run.moverBlocks(t, ctx) {
		if block.id == moving.id {
			after = block
		}
	}
	if after.parent != "" {
		t.Fatalf("after the move the moved block's row names the parent %q, and its part_of tuple names its document", after.parent)
	}
	// A changed_version that moved would be the row rewritten for its text, an update of a
	// column no tuple projects, and not the reparent this check reads.
	if after.changedVersion != moving.changedVersion {
		t.Fatalf("the move took the moved block's changed_version from %d to %d, so its row was rewritten for its text and not for its parent alone",
			moving.changedVersion, after.changedVersion)
	}
	retracted, err := readStrings(ctx, run.database.Pool, `
		select xmin::text from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $1 and to_id = $4 and not asserted
		order by seq
	`, refs.BlockNodeKind, moving.address, graphstore.TuplePartOf, quote.address)
	if err != nil {
		t.Fatalf("read the retraction of the moved block's part_of the quote: %v", err)
	}
	var node string
	if err := run.database.Pool.QueryRow(ctx, `select xmin::text from graph_nodes where kind = $1 and id = $2`,
		refs.BlockNodeKind, moving.address).Scan(&node); err != nil {
		t.Fatalf("read the moved block's node: %v", err)
	}
	t.Logf("the moved block %s: its row at xmin %s (inserted at %s), the part_of tuple its reparent appended at xmin %s, the retraction of its part_of the quote at xmin %v, its node at xmin %s",
		moving.address, after.xmin, moving.xmin, asserted[0], retracted, node)
	if after.xmin != asserted[0] {
		t.Errorf("the reparented block %s's row carries xmin %s and the part_of tuple its reparent appended carries xmin %s: the update of the column and the fact it projects are not one transaction's",
			moving.address, after.xmin, asserted[0])
	}
}

// requireOnlyTheMovedKindsReachedTheStore fails on a node of any kind but the three this change
// moves - the kinds the three projected tables of migration 20261109022248 name - less the
// kinds the store holds of people and agents and the two its block schema writes, which no
// projection backs, and the four kinds whose nodes name the project a read is limited by
// - an issue, a document, an ask and a message, each written at its own
// create site, beside the rows it writes, which carry no node columns.
func requireOnlyTheMovedKindsReachedTheStore(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	moved := []string{"block", "block_ref", "comment"}
	allowed := append(slices.Clone(moved),
		graphstore.KindPerson, graphstore.KindSession, graphstore.KindRole, graphstore.KindPage,
		"supertag", "attribute",
		graphstore.KindIssue, graphstore.KindArtifact, graphstore.KindAsk, graphstore.KindMessage)
	for _, column := range []string{"select distinct kind from graph_nodes", "select distinct from_kind from graph_tuples"} {
		kinds, err := readStrings(ctx, run.database.Pool, column+" order by 1")
		if err != nil {
			t.Fatalf("read the kinds the store holds: %v", err)
		}
		for _, kind := range kinds {
			if !slices.Contains(allowed, kind) {
				t.Errorf("the store holds a %s, and this change moves %v alone", kind, moved)
			}
		}
	}
}

// requireTwoWritersOverOneNodeCommitInTurn runs two writes over one comment's node at once. The
// second waits at that node's row until the first commits, both commit, and the census over
// the projections and the store reads no difference after them.
func requireTwoWritersOverOneNodeCommitInTurn(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	before, err := projectionCensus(ctx, run.database)
	if err != nil {
		t.Fatalf("read the census before the two writes: %v", err)
	}
	if before != 0 {
		t.Fatalf("the census reads %d difference before the two writes, and the run's own paths wrote every row", before)
	}
	held := run.comments[0]
	node := func(state string) []graphstore.Node {
		return []graphstore.Node{{
			Kind: graphstore.KindComment, ID: held, Supertag: graphstore.KindComment,
			Visibility: graphstore.VisibilityProject, State: state,
			MadeAt: time.Now().UTC(), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
		}}
	}
	first, err := run.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the first write: %v", err)
	}
	defer first.Rollback(ctx)
	if err := graphstore.Write(ctx, first, node(graphstore.StateLive), nil); err != nil {
		t.Fatalf("the first write: %v", err)
	}
	second := make(chan error, 1)
	go func() {
		tx, err := run.database.Pool.Begin(ctx)
		if err != nil {
			second <- err
			return
		}
		if err := graphstore.Write(ctx, tx, node(graphstore.StateLive), nil); err != nil {
			_ = tx.Rollback(ctx)
			second <- err
			return
		}
		second <- tx.Commit(ctx)
	}()
	select {
	case err := <-second:
		t.Fatalf("the second write over the node finished while the first held it: %v", err)
	case <-time.After(250 * time.Millisecond):
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatalf("commit the first write: %v", err)
	}
	select {
	case err := <-second:
		if err != nil {
			t.Fatalf("the second write: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the second write never finished after the first committed")
	}
	after, err := projectionCensus(ctx, run.database)
	if err != nil {
		t.Fatalf("read the census after the two writes: %v", err)
	}
	if after != 0 {
		t.Errorf("the census reads %d difference after the two writes, want none", after)
	}
}

// projectionCensus counts the differences between the projections and the store: a row naming
// no node, and a comment node no comments row projects. A row naming a node the store does not
// hold is the foreign key's, which refuses it at the writer.
func projectionCensus(ctx context.Context, database *store.Store) (int, error) {
	total := 0
	for _, table := range projectedTables {
		var missing int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from `+table+` where node_kind is null or node_address is null
		`).Scan(&missing); err != nil {
			return 0, fmt.Errorf("count the rows of %s naming no node: %w", table, err)
		}
		total += missing
	}
	var unprojected int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from graph_nodes node
		where node.kind = $1 and not exists (
			select 1 from comments row where row.node_kind = node.kind and row.node_address = node.id)
	`, graphstore.KindComment).Scan(&unprojected); err != nil {
		return 0, fmt.Errorf("count the comment nodes no row projects: %w", err)
	}
	return total + unprojected, nil
}

// --- small readers ------------------------------------------------------------------------

func readStrings(ctx context.Context, q graphstore.Queryer, sql string, args ...any) ([]string, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var answers []string
	for rows.Next() {
		var answer string
		if err := rows.Scan(&answer); err != nil {
			return nil, err
		}
		answers = append(answers, answer)
	}
	return answers, rows.Err()
}

// repositoryRoot is the directory the repository's sources start at, found by climbing out of
// the package this test runs in.
func repositoryRoot(t *testing.T) string {
	t.Helper()
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatalf("read the test's own directory: %v", err)
	}
	for directory := here; ; {
		for _, marker := range []string{".git", ".jj"} {
			if _, err := os.Stat(filepath.Join(directory, marker)); err == nil {
				return directory
			}
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatalf("no repository root above %s", here)
		}
		directory = parent
	}
}
