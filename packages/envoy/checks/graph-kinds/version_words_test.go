package graphkinds

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var readsOfTheWordsColumn = map[string]string{
	"searchAsOfDocumentsThen in internal/dispatch/api/search/searchkit/search_as_of.go":                "hands the column on to versions.SearchForQuery",
	"searchAsOfReadableVersionsWithoutWords in internal/dispatch/api/search/searchkit/search_as_of.go": "asks whether a version waits for its words",
	"ReadRowDrives in internal/dispatch/api/apitest/routedrives/read_class_drive.go":                   "names a route, and no column",
	"WriteDifferingSpecVector in internal/dispatch/textversions/textversionstest/shape.go":             "writes another list into the column",
	"versionsWithoutWordsQuery in internal/dispatch/store/version_words.go":                            "asks whether a version waits for its words",
	"oldestVersionsWithoutWordsQuery in internal/dispatch/store/version_words.go":                      "asks whether a version waits for its words",
	"fillVersionWordsQuery in internal/dispatch/store/version_words.go":                                "writes the words of a version that waits for them",
	"fillNewestVersionWordsQuery in internal/dispatch/store/version_words.go":                          "copies the words of the newest version, which is never folded",
	"writeDocument in internal/dispatch/versions/pass.go":                                              "asks whether a version waits for its words",
	"neverFoldedFrom in internal/dispatch/versions/fold.go":                                            "asks whether a version waits for its words",
	"readSection in internal/dispatch/versions/fold.go":                                                "reads the words of versions that are not folded, to fold them",
	"markFoldedVersions in internal/dispatch/versions/fold.go":                                         "compares the words with their section and folds them",
	"SearchCoverageIssue in internal/dispatch/store/advisorystore/families.go":                         "names triggers, and no column",
	"copyRepackDocuments in internal/dispatch/versions/repack_check.go":                                "makes the words of a version that waits for them",
	"insertVersion in internal/dispatch/textversions/textversionstest/textversionstest.go":             "makes the words of the version that it inserts",
	"reportWords in cmd/dispatch-seed/report.go":                                                       "reads the newest version of each document, which is never folded",
}

var (
	versionsNamed = regexp.MustCompile(`\bartifact_versions(?:\s+as)?(?:\s+([a-z_]+))?`)
	bareSearch    = regexp.MustCompile(`(?:^|[^.\w])search\b`)
	afterATable   = strings.Fields("where set join on order group limit left cross using for union offset inner values as from select returning and")
)

// TestEachReadOfTheWordsColumnItselfIsListed: artifact_versions.search of a folded version holds a marker in place of its
// words, and versions.SearchOf gives the words.
func TestEachReadOfTheWordsColumnItselfIsListed(t *testing.T) {
	reads := map[string]bool{}
	for root, below := range map[string]string{"../..": "", "../../../../dispatch/internal": "internal/dispatch"} {
		err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() && entry.Name() == "node_modules" {
				return filepath.SkipDir
			}
			if entry.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
				return nil
			}
			name, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			source, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			for _, declaration := range readersOfTheWordsColumn(t, file, source) {
				reads[declaration+" in "+path.Join(below, filepath.ToSlash(name))] = true
			}
			return nil
		})
		if err != nil {
			t.Fatalf("read the Go files of %s: %v", root, err)
		}
	}
	for _, read := range slices.Sorted(maps.Keys(reads)) {
		if readsOfTheWordsColumn[read] == "" {
			t.Errorf("%s reads artifact_versions.search: read it with versions.SearchOf, or list it with the reason why the column itself is right", read)
		}
	}
	for _, read := range slices.Sorted(maps.Keys(readsOfTheWordsColumn)) {
		if !reads[read] {
			t.Errorf("%s does not read artifact_versions.search, so take it out of readsOfTheWordsColumn", read)
		}
	}
}

func readersOfTheWordsColumn(t *testing.T, name string, source []byte) []string {
	t.Helper()
	if !strings.Contains(string(source), "artifact_versions") {
		return nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	var readers []string
	read := func(name string, node ast.Node) {
		var sql strings.Builder
		ast.Inspect(node, func(node ast.Node) bool {
			if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
				if text, err := strconv.Unquote(literal.Value); err == nil {
					sql.WriteString(text + " ")
				}
			}
			return true
		})
		if readsTheWordsColumn(sql.String()) {
			readers = append(readers, name)
		}
	}
	for _, declaration := range file.Decls {
		switch declaration := declaration.(type) {
		case *ast.FuncDecl:
			read(declaration.Name.Name, declaration)
		case *ast.GenDecl:
			for _, spec := range declaration.Specs {
				if values, ok := spec.(*ast.ValueSpec); ok {
					read(values.Names[0].Name, values)
				}
			}
		}
	}
	return readers
}

func readsTheWordsColumn(sql string) bool {
	for _, named := range versionsNamed.FindAllStringSubmatch(sql, -1) {
		alias := named[1]
		if alias == "" || slices.Contains(afterATable, alias) {
			if bareSearch.MatchString(sql) {
				return true
			}
		} else if regexp.MustCompile(`\b` + alias + `\.search\b`).MatchString(sql) {
			return true
		}
	}
	return false
}

func TestAReadOfTheWordsColumnIsFoundUnderEachName(t *testing.T) {
	for sql, reads := range map[string]bool{
		"select v.search from artifact_versions v":                          true,
		"select w.search from public.artifact_versions as w where w.id = 1": true,
		"select search from artifact_versions where id = 1":                 true,
		"select d.search from artifact_versions v join document_search d":   false,
		"select artifact_version_search(a.held) from artifact_versions a":   false,
		"select search from document_search":                                false,
	} {
		if readsTheWordsColumn(sql) != reads {
			t.Errorf("%s reads the column: %t, want %t", sql, !reads, reads)
		}
	}
}
