package api

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// vectorSetRead matches one read of a vector set's store: the embeddings table, which holds the
// set main reads, or embedding_set_rows, which holds every other set (dispatch://INFRA-5538, the
// plan's "Two stores"), named after from, join or using, or after the comma of a from list
// (`from issues i, embeddings e`), with its schema or without. A `delete from` is a write and no
// read, so the match takes the delete with it and the first group says it is one, as docs'
// projectionRead reads a projected table. It reads a statement as the scan gives it, lowercased
// with its whitespace collapsed.
var vectorSetRead = regexp.MustCompile(
	`(\bdelete )?(?:\b(?:from|join|using) |, ?)(?:only )?(?:public\.)?(?:embeddings|embedding_set_rows)\b`)

// readsAVectorSet reports whether one normalised statement reads a vector set's store.
func readsAVectorSet(statement string) bool {
	for _, read := range vectorSetRead.FindAllStringSubmatch(statement, -1) {
		if read[1] == "" {
			return true
		}
	}
	return false
}

// migrationFunctionStatement matches, in a migration with its comments taken out, one create
// function with its name and its dollar-quoted body, or one drop function with its name, so the
// migrations read in order leave each function's newest body and no function a later migration
// dropped. It is keyed_write_guard_test.go's sqlFunctionDefinition with the schema a name may
// carry (`public.search_coverage_issue_refresh`) and the drops; that file is behind the `!race`
// tag and this one is not.
var migrationFunctionStatement = regexp.MustCompile(
	`(?is)\bcreate\s+(?:or\s+replace\s+)?function\s+(?:public\.)?([a-z_][a-z0-9_]*)\s*\(.*?\$\$(.*?)\$\$` +
		`|\bdrop\s+function\s+(?:if\s+exists\s+)?(?:public\.)?([a-z_][a-z0-9_]*)`)

// migrationLineComment is a migration's `--` comment, which says in prose what the statements do
// and is no statement.
var migrationLineComment = regexp.MustCompile(`--[^\n]*`)

// migrationFunction is one SQL function as the migrations leave it: the migration that defines it
// last, and its body, lowercased with its whitespace collapsed.
type migrationFunction struct {
	migration, body string
}

// newestMigrationFunctions is every SQL function Dispatch's migrations under root create and no
// later migration drops, each with the newest body a migration gives it. The migrations are read
// in the order of their names, which is the order the runner applies them in.
func newestMigrationFunctions(root string) (map[string]migrationFunction, error) {
	directory := filepath.Join(root, "internal", "dispatch", "store", "migrations")
	paths, err := filepath.Glob(filepath.Join(directory, "*.up.sql"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no migrations under %s", directory)
	}
	slices.Sort(paths)
	functions := map[string]migrationFunction{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		text := migrationLineComment.ReplaceAllString(string(data), "")
		for _, statement := range migrationFunctionStatement.FindAllStringSubmatch(text, -1) {
			if statement[3] != "" {
				delete(functions, strings.ToLower(statement[3]))
				continue
			}
			functions[strings.ToLower(statement[1])] = migrationFunction{
				migration: filepath.Base(path),
				body:      sqlWhitespace.ReplaceAllString(strings.ToLower(statement[2]), " "),
			}
		}
	}
	return functions, nil
}

// sqlCallOf matches a call of any of functions, nil when there are none.
func sqlCallOf(functions []string) *regexp.Regexp {
	if len(functions) == 0 {
		return nil
	}
	return regexp.MustCompile(`\b(?:` + strings.Join(functions, "|") + `)\s*\(`)
}

// vectorSetReadingFunctions is every SQL function of functions that reads a vector set's store:
// one whose body reads it (readsAVectorSet), or calls another such function, which reads it as
// surely as a statement of its own.
func vectorSetReadingFunctions(functions map[string]migrationFunction) map[string]bool {
	reading := map[string]bool{}
	for changed := true; changed; {
		changed = false
		calls := sqlCallOf(slices.Sorted(maps.Keys(reading)))
		for name, function := range functions {
			if !reading[name] && (readsAVectorSet(function.body) || (calls != nil && calls.MatchString(function.body))) {
				reading[name], changed = true, true
			}
		}
	}
	return reading
}

// meaningReadersPath is the census's key for the SQL functions: the migrations' directory, within
// which each function is named by the migration that gives it its newest body.
const meaningReadersPath = "internal/dispatch/store/migrations/"

// vectorSetReaders is the census: every producer of a statement that reads a vector set's store
// (vectorSetRead), or calls a SQL function that reads one, by the file it is declared in, within
// the module, and its symbol, with the set it reads. A Go producer is named by the function the
// statement is spelled in, or, for a statement declared outside any function, by the
// package-level constant or variable that holds it; a function that runs such a statement as it
// stands is not a second producer, since the statement is the declaration's and is listed there.
// A SQL function is named by the migration that gives it its newest body (meaningReadersPath) and
// its own name.
//
// The meaning statements of search and of the related-item check are rendered for one set, the
// one a request's snapshot of the sets reads (searchSnapshot): the embeddings store's, which holds
// the vectors of every model and is read under the query embedder's identity (`e.model = $11`), or
// a set of the new store, read under its id. The queue, the coverage pass and the counts read
// every model's rows of the embeddings store, or one set of the new store. The line beside an
// entry is for the reader: nothing here compares it with the statement.
var vectorSetReaders = map[string]map[string]string{
	"cmd/dispatch-seed/embeddings.go": {
		"embeddedRows": "the embeddings store's set alone, at the seed's model: the first window by id of every other owner, which the seed gives a vector",
	},
	"cmd/dispatch-seed/next_set.go": {
		"writeNextSet": "the embeddings store's set, whose rows the seed's next set copies, and that next set of the new store alone, of embedding_set_rows under its id: its rows and vectors counted, and the counts its move records",
	},
	"cmd/dispatch-seed/report.go": {
		"reportDistributions": "the embeddings store's set alone, of every model: the seed report's rows that hold a vector and owners with an embedded window, kind by kind",
		"reportSubjects":      "the embeddings store's set alone: the statement the seed report prints for reading the subjects' query vector",
	},
	"internal/dispatch/api/search_vector_sets.go": {
		"meaningSetFrom": "the one set each meaning statement of search and of the related-item check is rendered for (searchKinds.statementsOf, searchAsOfMeaningQuery, relatedMeaningStatementsOf): the embeddings store's, in main's words, at the query embedder's identity (`e.model = $11`, the cross-project leg's `$3`), or one set of the new store, of embedding_set_rows under its id; the issue, document, comment, ask and message arms, the as-of windows walk and the cross-project leg all name the store through it",
	},
	"internal/dispatch/benchtime/subjects.go": {
		"bindSubjects": "the one set search reads on the database measured (movedSet): the embeddings store's, at whatever model embedded the subject issue, or the set of the new store the newest move went to, under its id: the query vector and its model, which the benchmarks bind as a search's $9 and $11",
	},
	"internal/dispatch/docs/block_index.go": {
		"owners": "the embeddings store's set alone, of every model: the owner keys of one window kind's windows, which the whole-text retire pass walks",
		"retire": "the embeddings store's set alone, of every model: the whole-text rows whose owner holds a window with a vector of its current text, which it deletes",
	},
	"internal/dispatch/embedqueue/counts.go": {
		"countsGroups":   "the embeddings store's set alone, of every model: the window classes the coverage recount counts",
		"refreshIssues":  "the embeddings store's set alone, through search_coverage_issue_refresh: the issues whose coverage state rows the recount refreshes",
		"staleIssueKeys": "the embeddings store's set alone: each issue's row id and xmin, the inputs a stale coverage state row records otherwise",
		"windowClasses":  "the embeddings store's set alone, of every model: the window kinds' classes, kind, model, matched and dead",
	},
	"internal/dispatch/embedqueue/coverage.go": {
		"coverageReadStatement":        "the embeddings store's set alone: each window kind's oldest lacking row, which the coverage route reads beside search_coverage_counts",
		"dropForeignVectors":           "the embeddings store's set alone: the vectors of a model other than the configured identity, which the coverage pass empties",
		"foreignRows":                  "the embeddings store's set alone: whether a vector or a dead row of a model other than the configured identity is left",
		"foreignRowsLeft":              "the embeddings store's set alone: how many vectors and dead rows of a model other than the configured identity are left",
		"insertMissingIssues":          "the embeddings store's set alone: whether an issue has a row, before the coverage pass inserts each issue that has none",
		"insertMissingIssuesStatement": "the one set of the new store it is rendered for, of embedding_set_rows under its id: whether an issue has a row, before the coverage pass of that set inserts each issue that has none",
		"issueSourceFrom":              "the embeddings store's set alone: an issue's row, whose content_hash is one input of the issue's source (issueSource)",
		"readmitForeignDead":           "the embeddings store's set alone: the dead rows of a model other than the configured identity, which the coverage pass makes pending again",
		"recordIssueSources":           "the embeddings store's set alone: the issue rows whose inputs the coverage pass records in embedding_issue_sources",
		"repairStaleIssues":            "the embeddings store's set alone: the issue rows whose text is not the issue's text now, which the coverage pass queues again",
		"repairStaleIssuesStatement":   "the one set of the new store it is rendered for, of embedding_set_rows under its id: the issue rows whose text is not the issue's text now at the set's text version, which the coverage pass of that set queues again",
		"setCoverageStatement":         "the one set of the new store it is rendered for, of embedding_set_rows under its id: each kind's oldest lacking row of the set, which the coverage route reads beside the set's counts, for the current set or the next one",
		"settleDeadNothingToEmbed":     "the embeddings store's set alone: the dead rows whose text has nothing to embed, which the coverage pass settles",
		"settleDeadStatement":          "the one set of the new store it is rendered for, of embedding_set_rows under its id: the dead rows whose text has nothing to embed, which the coverage pass of that set settles",
	},
	"internal/dispatch/embedqueue/queue.go": {
		"nextPendingDue":          "the embeddings store's set alone, of every model: when the earliest pending row falls due",
		"nextPendingDueStatement": "the one set of the new store it is rendered for, of embedding_set_rows under its id: when the earliest pending row of the set falls due",
		"scanPendingStatement":    "the one set the queue fills (embedqueue.Deps.Set): the embeddings store's, of every model, in main's words, or one set of the new store, of embedding_set_rows under its id; the pending rows due now, which the queue claims",
	},
	"internal/dispatch/refs/blocks.go": {
		"BlockEmbeddingStates": "the one set search reads (api's blockEmbeddingStates, from the request's snapshot of the sets): the embeddings store's, of every model, or one set of the new store, of embedding_set_rows under its id; whether each block an owner's windows cover is embedded at its current text, which api's artifacts.go and item_blocks.go answer",
	},
	"internal/dispatch/store/embedding_project_key_fill.go": {
		"fillEmbeddingProjectKeysBatchQuery": "the embeddings store's set alone: the next batch of rows in key order, which the boot fill labels with their owner's project_key",
	},
	"internal/dispatch/vectorsets/counts.go": {
		"recountSet": "the one set of the new store it names as $1, of embedding_set_rows: the set's classes, which its recount counts from its rows",
	},
	"internal/dispatch/vectorsets/drop.go": {
		"deleteSetRows":             "the one dropped set of the new store it names as $1, of embedding_set_rows: the next batch of the set's rows, which the drop deletes",
		"droppedSetsHoldingStorage": "every dropped set of the new store, of embedding_set_rows: whether each still holds a row of its own, which the drop reads to take the storage away from those alone and leave every other dropped set as it stands",
		"embeddingsStoreToEmpty":    "the embeddings store's set alone, of every model: whether the table still holds a row once that set is dropped, which the drop then truncates",
	},
	meaningReadersPath + "20261124011834_search_coverage_counts.up.sql": {
		"search_coverage_issue_refresh":             "the embeddings store's set alone: an issue's row, whose vector, model and dead flag class the issue's coverage state row",
		"search_coverage_issues_refresh":            "the embeddings store's set alone, through search_coverage_issue_refresh: the issue a write to issues concerns",
		"search_coverage_artifacts_refresh":         "the embeddings store's set alone, through search_coverage_issue_refresh: the issue a write to a primary document concerns",
		"search_coverage_artifact_versions_refresh": "the embeddings store's set alone, through search_coverage_issue_refresh: the issue whose primary document a version write concerns",
		"search_coverage_count_embeddings":          "the embeddings store's set alone, through search_coverage_issue_refresh: the issues an insert, update or delete of embeddings wrote",
		"search_coverage_truncated":                 "the embeddings store's set alone, through search_coverage_issue_refresh: every issue, after a truncate of embeddings, artifacts or artifact_versions",
	},
}

// TestEveryMeaningReaderReadsTheSetItNames holds the names half of what the next vector set rests
// on (dispatch://INFRA-5538, RC4): a search, the related-item check, a coverage count and every
// other reader of a vector set reads the one set it names, and never a mix of two. This half is
// that every producer of a statement that reads a vector set's store is named, with the set it
// reads, so a reader added tomorrow cannot read embeddings unnoticed while search reads another
// set.
//
// It scans every non-test Go file of the module (moduleSources), the Dispatch server and its
// commands among them, for a statement, assembled as the other source guards of this package
// assemble one (sqlStatementsByFunction, stringConstants), that reads embeddings or
// embedding_set_rows (vectorSetRead) or calls a SQL function that does; and every SQL function of
// Dispatch's migrations, at its newest body, that reads either or calls a function that does. It
// fails for a producer no entry of vectorSetReaders names and for an entry that names no producer,
// since a census that keeps an entry it no longer covers stops saying anything.
//
// Its reach is the statement as the scan can assemble it, as the item-writer census's is
// (TestEveryWriterOfAnItemRowIsOnTheOwnerLockCensus): a store named by a runtime value or a format
// verb is not read off the text, so a builder that renders a statement for a set names the
// store's table in its own text.
//
// The second half is the set each meaning producer of search and of the related-item check reads
// (meaningStatementsOf, every statement TestMainMeaningStatementsGolden holds): rendered for the
// embeddings store's set, whatever the id of its catalog row, each equals its golden byte for byte
// (testdata/main_meaning_statements), and rendered for a set of the new store at 1,024 dimensions
// each reads embedding_set_rows alone, names the set's id as a literal in every read of it, orders
// by the set's own vector expression, compares the bound identity with the set's, and names no
// embeddings and no model column. The coverage route's statement of the embeddings store's set is
// held to main's by embedqueue's TestMainCoverageStatementGolden; a set of the new store has a
// statement of its own there (setCoverageStatement, on the census above).
func TestEveryMeaningReaderReadsTheSetItNames(t *testing.T) {
	t.Parallel()
	sources := moduleSources(t)
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	functions, err := newestMigrationFunctions(moduleRoot)
	if err != nil {
		t.Fatal(err)
	}
	readingFunctions := vectorSetReadingFunctions(functions)
	readingCall := sqlCallOf(slices.Sorted(maps.Keys(readingFunctions)))
	type read struct {
		path, function, value, statement string
	}
	var reads []read
	declared := map[string]bool{}
	for _, source := range sources {
		path := filepath.ToSlash(source.path)
		for _, located := range sqlStatementsByFunction(source.file, constants) {
			if !readsAVectorSet(located.statement) && (readingCall == nil || !readingCall.MatchString(located.statement)) {
				continue
			}
			if located.function == "" {
				declared[located.statement] = true
			}
			reads = append(reads, read{path, located.function, located.value, located.statement})
		}
	}
	var unlisted []string
	answered := map[string]map[string]bool{}
	answer := func(file, symbol string) {
		if answered[file] == nil {
			answered[file] = map[string]bool{}
		}
		answered[file][symbol] = true
	}
	for _, found := range reads {
		symbol := found.function
		if symbol == "" {
			symbol = found.value
		} else if declared[found.statement] {
			// The function runs a package-level statement as it stands: that declaration is
			// the producer, and is accounted for under its own name.
			continue
		}
		if symbol == "" {
			unlisted = append(unlisted, fmt.Sprintf("%s, in no function and no value: %s", found.path, found.statement))
			continue
		}
		file := vectorSetReaderFile(found.path, symbol)
		if file == "" {
			unlisted = append(unlisted, fmt.Sprintf("%s %s: %s", found.path, symbol, found.statement))
			continue
		}
		answer(file, symbol)
	}
	for name := range readingFunctions {
		file := meaningReadersPath + functions[name].migration
		if _, listed := vectorSetReaders[file][name]; !listed {
			unlisted = append(unlisted, fmt.Sprintf("%s %s: %s", file, name, functions[name].body))
			continue
		}
		answer(file, name)
	}
	slices.Sort(unlisted)
	if unlisted = slices.Compact(unlisted); len(unlisted) > 0 {
		t.Errorf("a reader of a vector set's store is on no entry of the census (vectorSetReaders):\n\t%s\n"+
			"Add it, by its file and its symbol, with the set it reads: the embeddings store's alone, or the set it "+
			"is rendered for. A search, the related-item check and every count read one set, never a mix of two.",
			strings.Join(unlisted, "\n\t"))
	}
	var stale []string
	for file, symbols := range vectorSetReaders {
		for symbol := range symbols {
			if !answered[file][symbol] {
				stale = append(stale, file+" "+symbol)
			}
		}
	}
	slices.Sort(stale)
	if len(stale) > 0 {
		t.Errorf("a census entry answers no reader of a vector set's store, so it says nothing:\n\t%s\n"+
			"Delete it, or name the symbol that reads the store now.", strings.Join(stale, "\n\t"))
	}

	const rewrite = "`cd packages/envoy && go test -count=1 -run '^TestMainMeaningStatementsGolden$' ./internal/dispatch/api/ -update` in a checkout of main holding that test alone"
	embeddings := vectorsets.Set{ID: 3, Store: vectorsets.EmbeddingsStore, TextVersion: itemblocks.TextOne, Dimension: 1536}
	mains := meaningStatementsOf(embeddings)
	requireMainMeaningStatementsManifest(t, mains, mainMeaningStatementsManifestOf(mains), rewrite)

	const identity = "azure:example.services.ai.azure.com/embed-v-5-0"
	next := vectorsets.Set{ID: 4711, Store: vectorsets.SetRowsStore, Identity: identity, TextVersion: itemblocks.TextTwo, Dimension: 1024}
	nexts := meaningStatementsOf(next)
	setID := strconv.FormatInt(next.ID, 10)
	embeddingsRead := regexp.MustCompile(`\bembeddings\b`)
	for _, name := range slices.Sorted(maps.Keys(mains)) {
		rendered, ok := nexts[name]
		if !ok {
			t.Errorf("%s has no form rendered for %s", name, next)
			continue
		}
		text := sqlWhitespace.ReplaceAllString(strings.ToLower(rendered.text), " ")
		reads, named := strings.Count(text, "from embedding_set_rows "), strings.Count(text, ".set_id = "+setID+" and ")
		switch {
		case reads == 0:
			t.Errorf("%s (%s, %s) rendered for %s reads no embedding_set_rows:\n%s", name, rendered.set, rendered.form, next, rendered.text)
		case reads != named:
			t.Errorf("%s (%s, %s) rendered for %s reads embedding_set_rows %d times and names the set's id %s as a literal %d times:\n%s",
				name, rendered.set, rendered.form, next, reads, setID, named, rendered.text)
		case strings.Count(text, "::text = "+strings.ToLower(store.QuoteLiteral(identity))) != reads:
			t.Errorf("%s (%s, %s) rendered for %s does not compare the bound identity with %s in each read:\n%s",
				name, rendered.set, rendered.form, next, identity, rendered.text)
		case !strings.Contains(text, "embedding::vector(1024)"):
			t.Errorf("%s (%s, %s) rendered for %s orders by no vector at the set's size:\n%s", name, rendered.set, rendered.form, next, rendered.text)
		case embeddingsRead.MatchString(text) || strings.Contains(text, ".model "):
			t.Errorf("%s (%s, %s) rendered for %s names embeddings or a model column:\n%s", name, rendered.set, rendered.form, next, rendered.text)
		}
	}
}

// vectorSetReaderFile is the file key of vectorSetReaders whose entries name symbol, declared in
// the file at path, empty when none does. The census is keyed by the path within the module, so a
// file is matched by its suffix, as the item-writer census matches one (censusEntry).
func vectorSetReaderFile(path, symbol string) string {
	for file, symbols := range vectorSetReaders {
		if !strings.HasSuffix(path, "/"+file) {
			continue
		}
		if _, listed := symbols[symbol]; listed {
			return file
		}
	}
	return ""
}
