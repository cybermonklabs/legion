package api

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus/censustest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/testcheckout"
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
// This test is the coverage, and it reads source alone. The scan names every statement that
// writes a projected table, so a new writer cannot arrive unnoticed, refuses one whose table is
// built at runtime at a site the test does not name (runtimeTableSites), and holds each one that
// makes or unmakes a row or sets a column the store states (projectedColumns, which holds every
// column of a projected table the census compares, as graphcensus's
// TestEveryColumnTheCensusComparesIsOneTheProjectionScanHolds requires) to the store writer's
// call path; and no migration writes a projected table. The two scans share nothing, so each
// runs as a parallel subtest of its own, and neither opens a database.
// TestAProjectionRowCommitsOnlyWithItsNode holds the Postgres halves, which are the proof.
func TestNoProjectionRowIsWrittenWithoutTheStore(t *testing.T) {
	t.Parallel()
	t.Run("every write of a projected row or a projected column sits on the store writer's call path", func(t *testing.T) {
		t.Parallel()
		requireEveryWriteIsOnTheStorePath(t, readProjectionWriters(t))
	})
	t.Run("no migration writes a projected table", func(t *testing.T) {
		t.Parallel()
		requireNoMigrationWritesAProjection(t)
	})
}

// --- the source scan --------------------------------------------------------------------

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

// storeWriters are the store's own writers as a call names them: every function of graphstore a
// write of graph_nodes and graph_tuples from outside it goes through
// (graphstoretest.WriteFunctions), the one list graphstore's register of the store's write sites
// reads too (TestEveryStoreWriteCallSiteIsListed). Among them are the node writes a projection row
// follows (Write, QueueWrite, QueueNodes) and the append of what a write stated under its event
// (Caused, QueueCaused), which records a link's legacy_source_seq independently of its cause
// when a late index's refs.QueueStamp publishes it at that transaction's own event.
var storeWriters = func() []string {
	var calls []string
	for _, name := range graphstoretest.WriteFunctions() {
		calls = append(calls, "func:graphstore."+name)
	}
	return calls
}()

// projectionWrite is one statement of the sources that writes a projected table. held marks one
// the store writer's call path must hold: an insert, a delete, or an update that sets a column a
// tuple projects.
type projectionWrite struct {
	table  string
	file   string
	line   int
	clause string
	inside string
	held   bool
}

// sourceFunction is one function or method of the repository's non-test Go sources: the calls
// it makes, as the names a call resolves to, and the projection writes its own body issues.
type sourceFunction struct {
	key    string
	file   string
	line   int
	calls  []string
	writes []projectionWrite
}

// projectionSources is the repository's call graph as a name-resolved approximation, with every
// projection write found in it and every write whose table is built at runtime.
type projectionSources struct {
	functions map[string]*sourceFunction
	// byCall answers the functions a call key names: a plain function by its package and
	// name, a method by its package and method name, since a receiver's type needs the type
	// checker and a method call inside a package is resolved well enough by its name.
	byCall map[string][]string
	writes []projectionWrite
	// runtime is every statement whose table the scan cannot read, since its name is built at
	// runtime; runtimeTableSites says which of them reach a projected table.
	runtime []runtimeTableWrite
	files   int
}

// readProjectionWriters parses every non-test Go source of the repository (repositoryRoot) and
// answers its call graph with the projection writes in it. It fails t itself on a source it cannot
// walk to, parse or name.
//
// The walk lists the files in its lexical order, and a pool of runtime.GOMAXPROCS(0) workers
// parses them, each file on its own and without the object resolution nothing of the scan reads
// (parser.SkipObjectResolution: read takes every name from the syntax itself). The files are
// recorded one after another in the walk's order, so what the scan records - which of two
// functions declared under one name takes the suffixed key, the order of its writes - does not
// depend on the order the pool parsed them in. A file is handed to the pool at most twice the
// pool's size ahead of the one being recorded, so the scan holds a few syntax trees at a time
// rather than the repository's.
func readProjectionWriters(t *testing.T) *projectionSources {
	t.Helper()
	root := repositoryRoot(t)
	var paths []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (repositoryWalkSkips[entry.Name()] || entry.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		t.Fatalf("read the repository's Go sources: %v", err)
	}

	type parsedFile struct {
		path string
		file *ast.File
		err  error
	}
	type parse struct {
		path   string
		parsed chan<- parsedFile
	}
	ctx, stop := context.WithCancel(t.Context())
	var group sync.WaitGroup
	// The pool is stopped, and then waited for, however the scan ends: a t.Fatal ends it through
	// runtime.Goexit, which runs these defers as a return does. stop ends the producer when the
	// scan ends before it has recorded every file, and the producer's close of parses ends the
	// workers.
	defer group.Wait()
	defer stop()
	workers := runtime.GOMAXPROCS(0)
	parses := make(chan parse)
	// queued holds the answer of each file handed to the pool, in the walk's order; its capacity
	// is how far ahead of the file being recorded the pool may parse.
	queued := make(chan (<-chan parsedFile), 2*workers)
	group.Go(func() {
		defer close(queued)
		defer close(parses)
		for _, path := range paths {
			answer := make(chan parsedFile, 1)
			select {
			case queued <- answer:
			case <-ctx.Done():
				return
			}
			select {
			case parses <- parse{path, answer}:
			case <-ctx.Done():
				return
			}
		}
	})
	fset := token.NewFileSet()
	for range workers {
		group.Go(func() {
			for next := range parses {
				file, err := parser.ParseFile(fset, next.path, nil, parser.SkipObjectResolution)
				next.parsed <- parsedFile{next.path, file, err}
			}
		})
	}

	sources := &projectionSources{functions: map[string]*sourceFunction{}, byCall: map[string][]string{}}
	for answer := range queued {
		parsed := <-answer
		if parsed.err != nil {
			t.Fatalf("read the repository's Go sources: parse %s: %v", parsed.path, parsed.err)
		}
		name, err := filepath.Rel(root, parsed.path)
		if err != nil {
			t.Fatalf("read the repository's Go sources: name %s under %s: %v", parsed.path, root, err)
		}
		sources.files++
		sources.read(fset, parsed.file, name)
	}
	if sources.files < 100 {
		t.Fatalf("the scan read %d Go source, which is no repository: it is looking in the wrong place", sources.files)
	}
	return sources
}

// read records one parsed file: the functions it declares, the calls each makes, the projection
// writes in its string literals, and the writes whose table it builds at runtime.
func (s *projectionSources) read(fset *token.FileSet, file *ast.File, name string) {
	pkg := file.Name.Name
	imports := map[string]string{}
	for _, imported := range file.Imports {
		path := strings.Trim(imported.Path.Value, `"`)
		alias := path[strings.LastIndex(path, "/")+1:]
		if imported.Name != nil {
			alias = imported.Name.Name
		}
		imports[alias] = path[strings.LastIndex(path, "/")+1:]
	}
	for _, declared := range file.Decls {
		function, ok := declared.(*ast.FuncDecl)
		if !ok || function.Body == nil {
			continue
		}
		key := pkg + "." + function.Name.Name
		index := "func:" + key
		if function.Recv != nil {
			key = pkg + "." + receiverName(function.Recv) + "." + function.Name.Name
			index = "method:" + pkg + "." + function.Name.Name
		}
		for suffix := 2; s.functions[key] != nil; suffix++ {
			key = fmt.Sprintf("%s#%d", key, suffix)
		}
		held := &sourceFunction{key: key, file: name, line: fset.Position(function.Pos()).Line}
		s.functions[key] = held
		s.byCall[index] = append(s.byCall[index], key)
		// A concatenation is read once, from its outermost +; its inner ones are marked here.
		inner := map[*ast.BinaryExpr]bool{}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			switch found := node.(type) {
			case *ast.CallExpr:
				call := callKey(pkg, imports, found.Fun)
				if call != "" {
					held.calls = append(held.calls, call)
				}
				if call == "func:fmt.Sprintf" {
					s.runtime = append(s.runtime, formattedTableWrites(fset, found, name, key)...)
				}
			case *ast.BinaryExpr:
				if found.Op == token.ADD && !inner[found] {
					s.runtime = append(s.runtime, concatenatedTableWrites(fset, concatenation(found, inner), name, key)...)
				}
			case *ast.BasicLit:
				if found.Kind != token.STRING {
					return true
				}
				// A parsed literal always unquotes; its quoted form is read if one ever did not.
				literal, err := strconv.Unquote(found.Value)
				if err != nil {
					literal = found.Value
				}
				for _, clause := range projectionClauses(literal) {
					// A raw literal spans lines, so a statement in it is named by the line its head
					// is on; an interpreted literal is one line.
					line := fset.Position(found.Pos()).Line
					if strings.HasPrefix(found.Value, "`") {
						line += strings.Count(literal[:clause.offset], "\n")
					}
					write := projectionWrite{
						table: clause.table, file: name, line: line,
						clause: clause.text, inside: key, held: clause.held,
					}
					held.writes = append(held.writes, write)
					s.writes = append(s.writes, write)
				}
			}
			return true
		})
	}
}

// matchedClause is one statement found that writes a projected table: its table, how the scan
// names it, where its head starts in the text it was found in, and whether the store writer's
// call path must hold it.
type matchedClause struct {
	table, text string
	offset      int
	held        bool
}

// projectionClauses finds every statement of text that writes a projected table. An insert and
// a delete are held, and an update is held when it sets a column a tuple projects or when the
// scan cannot read what it sets.
func projectionClauses(text string) []matchedClause {
	var found []matchedClause
	for _, match := range projectionWriteHead.FindAllStringSubmatchIndex(text, -1) {
		verb := strings.ToLower(strings.Join(strings.Fields(text[match[2]:match[3]]), " "))
		clause := matchedClause{table: strings.ToLower(text[match[4]:match[5]]), offset: match[0], held: true}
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

// --- the writes whose table is built at runtime -----------------------------------------

// runtimeTableWrite is one statement of the sources whose table name is built at runtime, so the
// scan cannot read which table it writes: its verb, the expression its table is named by, and
// the text after that table, each runtime part of it written as {expression}.
type runtimeTableWrite struct {
	file, inside string
	line         int
	verb, table  string
	rest         string
}

// site is how runtimeTableSites names the statement's site: its file, its function and its
// head, which no edit elsewhere in the file moves.
func (w runtimeTableWrite) site() string {
	return w.file + "#" + w.inside + ": " + w.verb + " " + w.table
}

// runtimeTableSite is what the test says of one site whose table is built at runtime: the
// projected tables its table can be, none for a site that never writes one, and, for an update
// of them, what it sets in each, as the scan names the set list it reads after the table for
// that table (updateSets).
type runtimeTableSite struct {
	tables []string
	sets   []string
}

// runtimeTableSites names every statement of the sources whose table name is built at runtime,
// by its site (runtimeTableWrite.site). The scan cannot read such a table, so a statement at a
// site this list does not name fails the test, and so does a site it names where no such
// statement stands any longer. A site that reaches a projected table is then held as a statement
// naming that table is: its insert or delete to the store writer's call path, and its update
// there too where it sets a column a tuple projects.
var runtimeTableSites = map[string]runtimeTableSite{
	// The one-time pin of a legacy quote anchor's block, over asks and then comments
	// (BackfillAnchorBlocks): the anchor's block_id key alone, which keeps its artifact.
	"packages/envoy/internal/dispatch/docs/anchor_blocks.go#docs.*Service.backfillAnchorBlock: update table": {
		tables: []string{"comments"}, sets: []string{"the anchor's block_id key"},
	},
	// A version's refresh of the anchors on its document, over asks and comments: the anchor's
	// quote and orphaned keys alone, which keep its artifact.
	"packages/envoy/internal/dispatch/docs/anchor_refresh.go#docs.*Service.refreshAnchors: update update.table": {
		tables: []string{"comments"}, sets: []string{"the anchor's orphaned and quote keys"},
	},
	// The block index of a comment, a message and an ask, over the item's own tables (refs'
	// itemTables): its block state, blocks, block texts and block links, none of them projected.
	"packages/envoy/internal/dispatch/refs/item_blocks.go#refs.ItemIndexing.queueRecordIndexed: update i.tables.state":  {},
	"packages/envoy/internal/dispatch/refs/item_blocks.go#refs.clearItemWindowsOwed: update tables.state":               {},
	"packages/envoy/internal/dispatch/refs/item_blocks.go#refs.ItemIndexing.queueStateLock: insert into i.tables.state": {},
	"packages/envoy/internal/dispatch/refs/item_blocks.go#refs.ItemIndexing.queueBlocks: update tables.blocks":          {},
	"packages/envoy/internal/dispatch/refs/item_blocks.go#refs.ItemIndexing.queueBlocks: insert into tables.blocks":     {},
	"packages/envoy/internal/dispatch/refs/item_blocks.go#refs.ItemIndexing.queueBlocks: insert into tables.texts":      {},
	"packages/envoy/internal/dispatch/refs/item_blocks.go#refs.ItemIndexing.queueBlockRefs: delete from tables.refs":    {},
	"packages/envoy/internal/dispatch/refs/item_blocks.go#refs.ItemIndexing.queueBlockRefs: insert into tables.refs":    {},
	"packages/envoy/internal/dispatch/refs/item_blocks.go#refs.markItemBlocksOwed: update tables.state":                 {},
	// The tombstone of a deleted comment or message (refs.TombstoneItem): each block's stored
	// excerpt and each text a revision recorded, over the item's own blocks and block texts
	// tables, none of them projected.
	"packages/envoy/internal/dispatch/refs/item_blocks.go#refs.TombstoneItem: update tables.blocks": {},
	"packages/envoy/internal/dispatch/refs/item_blocks.go#refs.TombstoneItem: update tables.texts":  {},
	// A delete's settle of its post's pending send attempts (queueDeletedPostSettlement):
	// comment_deliveries or message_deliveries, neither of them projected.
	"packages/envoy/internal/dispatch/api/post_history.go#api.queueDeletedPostSettlement: update read.table": {},
	// The row of a project's delivery-rank setting its create writes (createProjectFrom):
	// project_rank_orders (deliveryrank.SettingTable), not projected.
	"packages/envoy/internal/dispatch/api/projects.go#api.*server.createProjectFrom: insert into deliveryrank.SettingTable": {},
	// The stamp of an item's block links (refs.Stamp): comment_block_refs, message_block_refs or
	// ask_block_refs, never block_refs, whose stamp is a statement of its own beside it.
	"packages/envoy/internal/dispatch/refs/refs.go#refs.queueStamp: update tables.refs": {},
	// The settle of one source an owed-index queue held: block_grammar_owed or refs_grammar_owed.
	"packages/envoy/internal/dispatch/refs/rebuild.go#refs.OwedQueue.settleOwedStatement: delete from queue.table": {},
	// The daemon's kept decisions and approvals, parked_decisions and readmitted_approvals, in a
	// database of its own.
	"packages/daemon/internal/record/store.go#record.*Postgres.MoveKeptClaims: update table":    {},
	"packages/daemon/internal/store/kept_decisions.go#store.releaseKeptDecisions: update table": {},
	// The advance of a boot fill's cursor and done flag (CursorFill.batch) over its own progress
	// row: priority_members_fill, priority_members_fields_fill, priority_members_order_fill or
	// issue_resolved_fill, none of them projected, for the fills cursorFillTables declares alone
	// (requireEveryCursorFillDeclared, which requireEveryWriteIsOnTheStorePath calls).
	"packages/envoy/internal/dispatch/store/cursor_fill.go#store.*CursorFill.batch: update f.table": {},
	// The partition attach moves rows only into the newly created meaning-vector partition,
	// which is not a node or tuple projection.
	"packages/envoy/internal/dispatch/store/meaning_vectors_partitions.go#store.attachMeaningVectorPartitionInTx: insert into child": {},
	// A migration runner's version table, which its caller names: schema_migrations for
	// Dispatch's store (store.versionTable) and the broker's own for the broker. pgmigrate records
	// each migration it applies and fills the identity of a row an earlier runner wrote; its test
	// helper package, which every runner's tests share, writes rows of that table to drive the
	// refusals. Neither reaches a projected table.
	"packages/envoy/internal/pgmigrate/identity.go#pgmigrate.writeFixes: update pgx.Identifier{…}.Sanitize()":                     {},
	"packages/envoy/internal/pgmigrate/identity.go#pgmigrate.Record: insert into pgx.Identifier{…}.Sanitize()":                    {},
	"packages/envoy/internal/pgmigrate/pgmigratetest/identity.go#pgmigratetest.RunIdentityChecks: insert into table":              {},
	"packages/envoy/internal/pgmigrate/pgmigratetest/identity.go#pgmigratetest.RunIdentityChecks: update table":                   {},
	"packages/envoy/internal/pgmigrate/pgmigratetest/identity.go#pgmigratetest.CheckVersionsOfAnEarlierRunner: update table":      {},
	"packages/envoy/internal/pgmigrate/pgmigratetest/identity.go#pgmigratetest.CheckVersionsOfAnEarlierRunner: insert into table": {},
	// A consumer-name family's selection records and sentinel (consumernames/pgstore's put, the
	// store of Dispatch's and the daemons' families): intake_consumers
	// (consumernames.IntakeConsumersTable), which is not projected.
	"packages/envoy/consumernames/pgstore/pgstore.go#pgstore.*Store.put: insert into table": {},
	"packages/envoy/consumernames/pgstore/pgstore.go#pgstore.*Store.put: update table":      {},
	// The writer hold's tables in cipher's own database (natshold.Store, created by
	// internal/cipher/store/migrations/0044_nats_hold.up.sql), each named by its schema at runtime
	// (Store.table): nats_hold and its log, the hold records and their deletes, and the cutover
	// rows, none of which is projected.
	"packages/envoy/internal/cipher/natshold/store.go#natshold.Store.Move: update s.table(\"nats_hold\")":                             {},
	"packages/envoy/internal/cipher/natshold/store.go#natshold.Store.Move: insert into s.table(\"nats_hold_log\")":                    {},
	"packages/envoy/internal/cipher/natshold/store.go#natshold.Store.Restore: insert into s.table(\"nats_hold\")":                     {},
	"packages/envoy/internal/cipher/natshold/store.go#natshold.Store.Restore: insert into s.table(\"nats_hold_log\")":                 {},
	"packages/envoy/internal/cipher/natshold/store.go#natshold.Store.PutRecord: insert into s.table(\"nats_hold_records\")":           {},
	"packages/envoy/internal/cipher/natshold/store.go#natshold.Store.PutRecord: update s.table(\"nats_hold_records\")":                {},
	"packages/envoy/internal/cipher/natshold/store.go#natshold.Store.DeleteCohort: delete from s.table(\"nats_hold_records\")":        {},
	"packages/envoy/internal/cipher/natshold/store.go#natshold.Store.DeleteCohort: insert into s.table(\"nats_hold_record_deletes\")": {},
	"packages/envoy/internal/cipher/natshold/store.go#natshold.Store.PutCutover: insert into s.table(\"nats_cutover\")":               {},
}

// runtimeTableHead matches a literal that ends where a write's table begins, the expression
// after it in a concatenation naming that table; formattedTableHead matches the head of a write
// whose table a format's verb names.
var (
	runtimeTableHead   = regexp.MustCompile(`(?is)\b(insert\s+into|delete\s+from|update)\s+(?:only\s+)?$`)
	formattedTableHead = regexp.MustCompile(`(?is)\b(insert\s+into|delete\s+from|update)\s+(?:only\s+)?%[sv]`)
)

// statementGoesOn matches, by verb, how a statement's text goes on past its table: an update's
// alias and set, a delete's alias and where, using or returning or nothing more, an insert's
// column list or rows. A head followed by anything else - `update %s: %w`, or a write step's
// description, `"update " + table + " anchor"` - is prose and no statement.
var statementGoesOn = map[string]*regexp.Regexp{
	"update":      updateSet,
	"delete from": regexp.MustCompile(`(?is)^(?:\s+(?:as\s+)?\w+)?\s*(?:$|;|\b(?:where|using|returning)\b)`),
	"insert into": regexp.MustCompile(`(?is)^(?:\s+as\s+\w+)?\s*(?:\(|\b(?:select|values|default\s+values|overriding|with)\b)`),
}

// concatenation flattens the + chain at expression into its parts, marking each inner + of it.
func concatenation(expression ast.Expr, inner map[*ast.BinaryExpr]bool) []ast.Expr {
	binary, ok := expression.(*ast.BinaryExpr)
	if !ok || binary.Op != token.ADD {
		return []ast.Expr{expression}
	}
	inner[binary] = true
	return append(concatenation(binary.X, inner), concatenation(binary.Y, inner)...)
}

// stringLiteral answers a string literal and its text, and false for any other expression.
func stringLiteral(expression ast.Expr) (*ast.BasicLit, string, bool) {
	literal, ok := expression.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return nil, "", false
	}
	text, err := strconv.Unquote(literal.Value)
	if err != nil {
		text = literal.Value
	}
	return literal, text, true
}

// literalLine is the line of the text at offset in literal: a raw literal spans lines.
func literalLine(fset *token.FileSet, literal *ast.BasicLit, text string, offset int) int {
	line := fset.Position(literal.Pos()).Line
	if strings.HasPrefix(literal.Value, "`") {
		line += strings.Count(text[:offset], "\n")
	}
	return line
}

// concatenatedTableWrites finds each write in a concatenation whose table is the part after a
// literal ending at a write's head: `update ` + tables.state + ` set ...`.
func concatenatedTableWrites(fset *token.FileSet, parts []ast.Expr, file, inside string) []runtimeTableWrite {
	var found []runtimeTableWrite
	for index := range len(parts) - 1 {
		literal, text, ok := stringLiteral(parts[index])
		if !ok {
			continue
		}
		head := runtimeTableHead.FindStringSubmatchIndex(text)
		if head == nil {
			continue
		}
		var rest strings.Builder
		for _, part := range parts[index+2:] {
			if _, text, ok := stringLiteral(part); ok {
				rest.WriteString(text)
			} else {
				rest.WriteString("{" + types.ExprString(part) + "}")
			}
		}
		verb := strings.ToLower(strings.Join(strings.Fields(text[head[2]:head[3]]), " "))
		if !statementGoesOn[verb].MatchString(rest.String()) {
			continue
		}
		found = append(found, runtimeTableWrite{
			file: file, inside: inside, line: literalLine(fset, literal, text, head[0]),
			verb: verb, table: types.ExprString(parts[index+1]), rest: rest.String(),
		})
	}
	return found
}

// formattedTableWrites finds each write in a fmt.Sprintf format whose table one of the format's
// verbs names: `update %s set ...`, the table being the argument that verb takes.
func formattedTableWrites(fset *token.FileSet, call *ast.CallExpr, file, inside string) []runtimeTableWrite {
	if len(call.Args) == 0 {
		return nil
	}
	literal, format, ok := stringLiteral(call.Args[0])
	if !ok {
		return nil
	}
	var found []runtimeTableWrite
	for _, head := range formattedTableHead.FindAllStringSubmatchIndex(format, -1) {
		rest := format[head[1]:]
		verb := strings.ToLower(strings.Join(strings.Fields(format[head[2]:head[3]]), " "))
		if !statementGoesOn[verb].MatchString(rest) {
			continue
		}
		table := "an argument the call does not pass"
		if argument := 1 + formatVerbs(format[:head[1]-2]); argument < len(call.Args) {
			table = types.ExprString(call.Args[argument])
		}
		found = append(found, runtimeTableWrite{
			file: file, inside: inside, line: literalLine(fset, literal, format, head[0]),
			verb: verb, table: table, rest: rest,
		})
	}
	return found
}

// formatVerbs counts the verbs of a format, each of which takes one argument; %% takes none.
func formatVerbs(format string) int {
	verbs := 0
	for index := 0; index < len(format); index++ {
		if format[index] != '%' {
			continue
		}
		if index+1 < len(format) && format[index+1] == '%' {
			index++
			continue
		}
		verbs++
	}
	return verbs
}

// runtimeTableWrites holds every write the sources build their table for at runtime to
// runtimeTableSites, and answers the writes of a projected table the named ones make, with how
// many sites it matched. It fails on a write at a site the list does not name, on a site it
// names where no such write stands any longer, and on an update the list says sets, in one of
// the tables it reaches, other than the scan reads there.
func (s *projectionSources) runtimeTableWrites(t *testing.T) ([]projectionWrite, int) {
	t.Helper()
	matched := map[string]bool{}
	var writes []projectionWrite
	for _, write := range s.runtime {
		key := write.site()
		site, named := runtimeTableSites[key]
		if !named {
			t.Errorf("%s:%d %s %s inside %s: the statement's table is built at runtime, so the scan cannot read which table it writes: runtimeTableSites names each such site, here %q, with the projected tables it reaches and the columns it sets",
				write.file, write.line, write.verb, write.table, write.inside, key)
			continue
		}
		matched[key] = true
		if len(site.tables) == 0 {
			t.Logf("%s:%d %s %s in %s: a table built at runtime, which the test names as no projected table", write.file, write.line, write.verb, write.table, write.inside)
			continue
		}
		for _, table := range site.tables {
			label := table + " (its table built at runtime: " + write.table + ")"
			clause, held := write.verb+" "+label, true
			if write.verb == "update" {
				var named []string
				named, held = updateSets(table, write.rest)
				if !slices.Equal(named, site.sets) {
					t.Errorf("%s:%d update %s inside %s: runtimeTableSites says it sets %q in %s, and the scan reads it setting %q there",
						write.file, write.line, write.table, write.inside, site.sets, table, named)
				}
				clause = updateText(label, named)
			}
			writes = append(writes, projectionWrite{
				table: table, file: write.file, line: write.line, clause: clause, inside: write.inside, held: held,
			})
		}
	}
	for _, key := range slices.Sorted(maps.Keys(runtimeTableSites)) {
		if !matched[key] {
			t.Errorf("runtimeTableSites names %q, and no statement whose table is built at runtime stands there any longer: the list names the sites the scan cannot read, so that one comes out of it", key)
		}
	}
	return writes, len(matched)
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

// callKey is the name a call resolves to: a package-qualified function, a function of the
// caller's own package, or a method of it by name.
func callKey(pkg string, imports map[string]string, fun ast.Expr) string {
	switch called := fun.(type) {
	case *ast.Ident:
		return "func:" + pkg + "." + called.Name
	case *ast.SelectorExpr:
		if receiver, ok := called.X.(*ast.Ident); ok {
			if imported, isPackage := imports[receiver.Name]; isPackage {
				return "func:" + imported + "." + called.Sel.Name
			}
		}
		return "method:" + pkg + "." + called.Sel.Name
	}
	return ""
}

func receiverName(fields *ast.FieldList) string {
	if len(fields.List) == 0 {
		return "?"
	}
	switch receiver := fields.List[0].Type.(type) {
	case *ast.Ident:
		return receiver.Name
	case *ast.StarExpr:
		if named, ok := receiver.X.(*ast.Ident); ok {
			return "*" + named.Name
		}
	case *ast.IndexExpr:
		if named, ok := receiver.X.(*ast.Ident); ok {
			return named.Name
		}
	}
	return "?"
}

// requireEveryWriteIsOnTheStorePath reports every write of a projected table the sources hold,
// with the call path it sits in, and fails on a held one no store write covers.
//
// A row's existence and the columns of its table the store states (projectedColumns) are what
// the row's node and its tuples state, so an insert, a delete and an update that sets one of
// those columns is held: it is written only beside the store write that states the same. An
// update of any other column restates nothing the store holds; it is listed with its call path,
// or as reached by no store write, and passes.
//
// A write is covered when its function writes the store itself, or when a function that does
// reaches it: the two then run in one call, and so in one transaction. The block index's own
// link writer is the second case - refs.IndexBlocks writes the nodes and calls it.
//
// A statement whose table is built at runtime is held as the projected tables runtimeTableSites
// says it reaches (runtimeTableWrites), and fails where the list does not name its site. The site
// of CursorFill.batch reaches no projected table for the fills cursorFillTables declares, and a
// CursorFill on any other table fails here (requireEveryCursorFillDeclared).
//
// The writers of comments are held to the commentsRowWriters names, each by the function the
// scan reports its statement in: another function that makes, unmakes or sets a projected column
// of a comments row fails, even where a store write reaches it, and so does a name of the list
// the scan no longer finds there. The seed's is one of them, the one writer of comments
// outside internal/dispatch, so a scan that read less of the repository than it should fails
// too rather than passing on the writers it did find.
func requireEveryWriteIsOnTheStorePath(t *testing.T, sources *projectionSources) {
	t.Helper()
	covered, from := sources.reachedByAStoreWrite()
	if len(sources.writes) == 0 {
		t.Fatalf("the scan over %d Go source found no write of a projected table, and the %d writers of comments alone are known (commentsRowWriters)",
			sources.files, len(commentsRowWriters))
	}
	runtimeWrites, sites := sources.runtimeTableWrites(t)
	requireEveryCursorFillDeclared(t)
	writes := slices.Concat(sources.writes, runtimeWrites)
	// commentWrites is every held statement of comments by the function it is in, as
	// commentsRowWriters names one.
	commentWrites := map[string][]string{}
	held, listed := 0, 0
	for _, write := range writes {
		if write.table == "comments" && write.held {
			site := write.file + "#" + write.inside
			commentWrites[site] = append(commentWrites[site], fmt.Sprintf("%s at line %d", write.clause, write.line))
		}
		_, reached := covered[write.inside]
		path := "which no store write reaches"
		if reached {
			path = "through " + strings.Join(sources.path(from, write.inside), " -> ")
		}
		switch {
		case !write.held:
			listed++
			t.Logf("%s:%d %s in %s, %s: no column it sets is one a tuple projects", write.file, write.line, write.clause, write.inside, path)
		case !reached:
			held++
			t.Errorf("%s:%d %s inside %s, which no store write reaches: a row of a projected table is made, unmade or given a column a tuple projects only beside the store write that states it",
				write.file, write.line, write.clause, write.inside)
		default:
			held++
			t.Logf("%s:%d %s in %s, %s", write.file, write.line, write.clause, write.inside, path)
		}
	}
	t.Logf("%d writes of a projected table found: %d held to the store writer's call path, %d updates of columns no tuple projects listed; %d statements whose table is built at runtime, at %d sites the test names",
		len(writes), held, listed, len(sources.runtime), sites)
	for _, site := range slices.Sorted(maps.Keys(commentWrites)) {
		if !slices.Contains(commentsRowWriters, site) {
			t.Errorf("%s makes, unmakes or sets a projected column of a comments row (%s), and it is none of the %d writers of comments the check names (commentsRowWriters): a new writer of comments is one the check's own words name before this test admits it",
				site, strings.Join(commentWrites[site], "; "), len(commentsRowWriters))
			continue
		}
		t.Logf("writer of comments %s: %s", site, strings.Join(commentWrites[site], "; "))
	}
	for _, site := range commentsRowWriters {
		if _, found := commentWrites[site]; !found {
			t.Errorf("commentsRowWriters names %s, and the scan found no statement there that makes, unmakes or sets a projected column of a comments row: either that writer moved and the list follows it, or the scan read less of the repository than it should",
				site)
		}
	}
}

// commentsRowWriters are the functions whose statements make or unmake a comments row or set a
// column of it a tuple projects, by the file each is in and the function that issues the
// statement, as the scan names a write: the comment create's row, which the comment route and the
// comment an issue write leaves both queue (queueCommentRow), the comment reply, the seed's
// batches of comments, each beside the nodes the batch's rows project, and the comment write of
// the backfill and of the block-index tick (c-projection-write, Verification v108).
var commentsRowWriters = []string{
	"packages/envoy/internal/dispatch/api/comment_create.go#api.queueCommentRow",
	"packages/envoy/internal/dispatch/api/comment_delivery.go#api.*server.answerCommentDelivery",
	"packages/envoy/cmd/dispatch-seed/write_items.go#main.*seedRun.writeComments",
	"packages/envoy/internal/dispatch/refs/comment_nodes.go#refs.CommentWrite.Queue",
}

// reachedByAStoreWrite answers every function a store write reaches, with the function each was
// first reached from, so a path can be read back.
func (s *projectionSources) reachedByAStoreWrite() (map[string]struct{}, map[string]string) {
	writers := map[string]struct{}{}
	var queue []string
	for key, function := range s.functions {
		for _, call := range function.calls {
			if slices.Contains(storeWriters, call) {
				writers[key] = struct{}{}
				queue = append(queue, key)
				break
			}
		}
	}
	sort.Strings(queue)
	from := map[string]string{}
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		for _, call := range s.functions[key].calls {
			for _, called := range s.byCall[call] {
				if _, seen := writers[called]; seen {
					continue
				}
				writers[called] = struct{}{}
				from[called] = key
				queue = append(queue, called)
			}
		}
	}
	return writers, from
}

// path is how a store write reaches key, read back from the first caller each function was
// reached from.
func (s *projectionSources) path(from map[string]string, key string) []string {
	path := []string{key}
	for range 32 {
		caller, ok := from[key]
		if !ok {
			break
		}
		path = append([]string{caller}, path...)
		key = caller
	}
	return path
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

// repositoryWalkSkips are the directories a walk of the repository's files leaves out, since none
// holds a source file git tracks: version control's own, the linked worktrees a checkout may keep
// at its root (.gitignore's /.worktrees/), installed packages and build output. Under Bazel the
// runfiles hold none of them.
var repositoryWalkSkips = map[string]bool{
	".git":         true,
	".jj":          true,
	".worktrees":   true,
	"build":        true,
	"dist":         true,
	"node_modules": true,
	"vendor":       true,
}

// repositoryRoot is the directory the repository's files start at. Under Bazel it is the root of
// the test's runfiles tree (testcheckout.Runfile), which holds the files the target declares and
// no other, so a test reads only its declared inputs and the read of an undeclared file fails;
// under go test it is the checkout's root, found by climbing out of the package's directory to
// the directory that holds .git or .jj.
func repositoryRoot(t *testing.T) string {
	t.Helper()
	if runfiles := testcheckout.Runfile(""); runfiles != "" {
		return runfiles
	}
	here := testcheckout.Dir(t)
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
