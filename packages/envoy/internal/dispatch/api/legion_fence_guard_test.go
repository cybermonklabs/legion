//go:build !race

// The guard is static, as keyed_write_guard_test.go's is: it reads the module's source and its
// migrations, so the race detector adds nothing to it.

package api

//ci:reads packages/envoy/**/*.go !**/*_test.go `packages/envoy/internal/dispatch/api/module_source_test.go#scanModuleSources` walks packages/envoy (infra, testdata and all) and parses every .go file it finds but the test files, for `packages/envoy/internal/dispatch/api/legion_fence_guard_test.go#TestOnlyTheRaiseWritesTheFence`, which reads each statement of them that writes legion_fences
//ci:reads packages/envoy/internal/dispatch/store/migrations/*.sql `packages/envoy/internal/dispatch/api/legion_fence_guard_test.go#fenceMigrationWrites`, which TestOnlyTheRaiseWritesTheFence calls, reads every migration for its statements that write legion_fences

import (
	"fmt"
	"go/ast"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The one writer of legion_fences (dispatch://INFRA-7307, R2: only the raise moves a fence): the
// function legion.RaiseFence, in the file that declares it.
const (
	fenceWriterFile     = "internal/dispatch/legion/fence.go"
	fenceWriterPackage  = "legion"
	fenceWriterFunction = "RaiseFence"
)

// fenceTable names legion_fences in a statement as the scan reads it, lower-cased: bare, after a
// schema, or quoted.
var fenceTable = regexp.MustCompile(`\blegion_fences\b`)

// TestOnlyTheRaiseWritesTheFence (plan, Inventories: only the raise writes a fence) reads every
// statement of the module as the other static guards read one (sqlStatementsByFunction over the
// module's non-test Go files, moduleSources, its constants in place), and every statement that
// writeStatement matches and that names legion_fences must be in legion.RaiseFence: in its own
// body, or a package-level value of fence.go that its body names (its raiseWrite). A statement of a
// migration is allowed too (fenceMigrationWrites). Every one found is logged with where it is. A
// test writes the fence directly on purpose, to seed a state, so test sources are outside the scan,
// as TestOnlyQueueReviewWritesReviews leaves them. The scan must see RaiseFence's own write, or it
// would pass by seeing nothing.
func TestOnlyTheRaiseWritesTheFence(t *testing.T) {
	t.Parallel()
	sources := moduleSources(t)
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	var found, offences []string
	inRaise := 0
	for _, source := range sources {
		path := strings.TrimPrefix(filepath.ToSlash(source.path), moduleRoot+"/")
		writer := strings.HasSuffix(path, fenceWriterFile) && source.file.Name.Name == fenceWriterPackage
		var named map[string]bool
		if writer {
			named = namesInFunction(source.file, fenceWriterFunction)
		}
		for _, located := range sqlStatementsByFunction(source.file, constants) {
			if !writeStatement.MatchString(located.statement) || !fenceTable.MatchString(located.statement) {
				continue
			}
			site := path + ", " + statementSite(located) + ": " + located.statement
			switch {
			case writer && located.function == fenceWriterFunction:
				inRaise++
				found = append(found, site)
			case writer && located.function == "" && named[located.value]:
				found = append(found, site)
			default:
				offences = append(offences, site)
			}
		}
	}
	migrations, err := fenceMigrationWrites(moduleRoot)
	if err != nil {
		t.Fatal(err)
	}
	found = append(found, migrations...)
	// A constant's declaration reads as its statement twice, by its name and by its value.
	slices.Sort(found)
	for _, site := range slices.Compact(found) {
		t.Logf("a write of legion_fences where it may be: %s", site)
	}
	slices.Sort(offences)
	offences = slices.Compact(offences)
	if len(migrations) == 0 {
		t.Logf("no migration writes legion_fences")
	}
	if len(offences) > 0 {
		t.Fatalf("only legion.RaiseFence (%s) and the migrations may write legion_fences, and these statements also do:\n\t%s\n"+
			"Raise a fence through legion.RaiseFence instead: it waits on the fence's gate for every transaction of an "+
			"older epoch and refuses beside a process that does not check the fence, and a write anywhere else moves "+
			"the fence past both.", fenceWriterFile, strings.Join(offences, "\n\t"))
	}
	if inRaise == 0 {
		t.Fatalf("the scan finds no write of legion_fences in legion.RaiseFence (%s): if its statement moved, or is "+
			"built around a value the scan cannot resolve, this guard now passes by seeing nothing", fenceWriterFile)
	}
}

// namesInFunction is every identifier the body of file's top-level function name uses: the
// package-level values whose statements are that function's.
func namesInFunction(file *ast.File, name string) map[string]bool {
	names := map[string]bool{}
	for _, declared := range file.Decls {
		function, ok := declared.(*ast.FuncDecl)
		if !ok || function.Recv != nil || function.Name.Name != name || function.Body == nil {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok {
				names[ident.Name] = true
			}
			return true
		})
	}
	return names
}

// statementSite names where a located statement is: its function, or the package-level value it
// is the value of.
func statementSite(located locatedStatement) string {
	switch {
	case located.function != "":
		return "in the function " + located.function
	case located.value != "":
		return "in the value " + located.value
	}
	return "outside any function or value"
}

// fenceMigrationWrites is every statement of the module's migrations under root that
// writeStatement matches and that names legion_fences, each with the migration it is in: a
// migration's text with its comments blanked by PostgreSQL's lexical rules (sqlCode), lower-cased,
// its whitespace collapsed, and cut at each semicolon. A function's body is cut too, which leaves
// each of its statements whole.
func fenceMigrationWrites(root string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(root, "internal", "dispatch", "store", "migrations", "*.sql"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no migrations under %s", root)
	}
	slices.Sort(paths)
	var writes []string
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		text := sqlWhitespace.ReplaceAllString(strings.ToLower(sqlCode(string(data))), " ")
		for statement := range strings.SplitSeq(text, ";") {
			statement = strings.TrimSpace(statement)
			if writeStatement.MatchString(statement) && fenceTable.MatchString(statement) {
				writes = append(writes, strings.TrimPrefix(filepath.ToSlash(path), filepath.ToSlash(root)+"/")+": "+statement)
			}
		}
	}
	return writes, nil
}
