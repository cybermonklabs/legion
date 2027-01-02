package versionwords

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/checks/gofiles"
)

var readsOfTheWordsColumn = map[string]string{
	"searchAsOfDocumentsThen in internal/dispatch/api/search/searchkit/search_as_of_documents.go":                "hands the column on to versions.SearchForQuery",
	"searchAsOfReadableVersionsWithoutWords in internal/dispatch/api/search/searchkit/search_as_of_documents.go": "asks whether a version waits for its words",
	"ReadRowDrives in internal/dispatch/api/apitest/routedrives/read_class_drive.go":                             "names a route, and no column",
	"WriteDifferingSpecVector in internal/dispatch/textversions/textversionstest/shape.go":                       "writes another list into the column",
	"specVectorLeftSQL in internal/dispatch/textversions/specvectors.go":                                         "asks whether a version waits for its words",
	"versionsWithoutWordsQuery in internal/dispatch/store/version_words.go":                                      "asks whether a version waits for its words",
	"oldestVersionsWithoutWordsQuery in internal/dispatch/store/version_words.go":                                "asks whether a version waits for its words",
	"fillVersionWordsQuery in internal/dispatch/store/version_words.go":                                          "writes the words of a version that waits for them",
	"fillNewestVersionWordsQuery in internal/dispatch/store/version_words.go":                                    "copies the words of the newest version, which is never folded",
	"writeDocument in internal/dispatch/versions/pass.go":                                                        "asks whether a version waits for its words",
	"neverFoldedFrom in internal/dispatch/versions/fold.go":                                                      "asks whether a version waits for its words",
	"readSection in internal/dispatch/versions/fold.go":                                                          "reads the words of versions that are not folded, to fold them",
	"markFoldedVersions in internal/dispatch/versions/fold.go":                                                   "compares the words with their section and folds them",
	"SearchCoverageIssue in internal/dispatch/store/advisorystore/families.go":                                   "names triggers, and no column",
	"copyRepackDocuments in internal/dispatch/versions/repack_check.go":                                          "makes the words of a version that waits for them",
	"insertVersion in internal/dispatch/textversions/textversionstest/textversionstest.go":                       "makes the words of the version that it inserts",
	"reportWords in cmd/dispatch-seed/report.go":                                                                 "reads the newest version of each document, which is never folded",
}

const versionsPackage = "github.com/sjawhar/envoy/internal/dispatch/versions"

var (
	versionsNamed = regexp.MustCompile(`\bartifact_versions(?:\s+as)?(?:\s+([a-z_]+))?`)
	bareSearch    = regexp.MustCompile(`(?:^|[^.\w])search\b`)
	afterATable   = strings.Fields("where set join on order group limit left cross using for union offset inner values as from select returning and")
)

// TestEachReadOfTheWordsColumnItselfIsListed: artifact_versions.search of a folded version holds a marker in place of its
// words, and versions.SearchOf gives the words.
func TestEachReadOfTheWordsColumnItselfIsListed(t *testing.T) {
	reads := map[string]bool{}
	err := gofiles.Each(func(name string, source []byte) {
		for _, declaration := range readersOfTheWordsColumn(t, name, source) {
			reads[declaration+" in "+name] = true
		}
	})
	if err != nil {
		t.Fatal(err)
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
	if !strings.Contains(string(source), "artifact_versions") && !strings.Contains(string(source), versionsPackage) {
		return nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	versionsName := "versions"
	for _, imported := range file.Imports {
		if imported.Path.Value == strconv.Quote(versionsPackage) && imported.Name != nil {
			versionsName = imported.Name.Name
		}
	}
	var readers []string
	read := func(name string, node ast.Node) {
		var sql strings.Builder
		var aliases []string
		ast.Inspect(node, func(node ast.Node) bool {
			if text, ok := textOf(node); ok {
				sql.WriteString(text + " ")
			}
			if call, ok := node.(*ast.CallExpr); ok && len(call.Args) > 0 {
				if called, ok := call.Fun.(*ast.SelectorExpr); ok {
					of, named := called.X.(*ast.Ident)
					if alias, ok := textOf(call.Args[0]); ok && named && of.Name == versionsName {
						aliases = append(aliases, alias)
					}
				}
			}
			return true
		})
		if readsTheWordsColumn(sql.String(), aliases...) {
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

func textOf(node ast.Node) (string, bool) {
	literal, ok := node.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(literal.Value)
	return text, err == nil
}

// readsTheWordsColumn is whether a text names the column of artifact_versions, or of one of these aliases, which the same
// declaration gives to a function of the package versions.
func readsTheWordsColumn(sql string, aliases ...string) bool {
	for _, alias := range aliases {
		if namesTheSearchOf(alias, sql) {
			return true
		}
	}
	for _, named := range versionsNamed.FindAllStringSubmatch(sql, -1) {
		alias := named[1]
		if alias == "" || slices.Contains(afterATable, alias) {
			if bareSearch.MatchString(sql) {
				return true
			}
		} else if namesTheSearchOf(alias, sql) {
			return true
		}
	}
	return false
}

func namesTheSearchOf(alias, sql string) bool {
	return alias != "" && regexp.MustCompile(`\b`+regexp.QuoteMeta(alias)+`\.search\b`).MatchString(sql)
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

func TestAReadOfTheWordsColumnIsFoundInAPieceOfAStatement(t *testing.T) {
	for source, readers := range map[string][]string{
		`import "github.com/sjawhar/envoy/internal/dispatch/versions"
var piece = "(av.search is null or " + versions.SearchSizeOf("av") + " > 1)"`: {"piece"},
		`import dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
func piece() string { return "(av.search is null or " + dispatchversions.SearchSizeOf("av") + " > 1)" }`: {"piece"},
		`import "github.com/sjawhar/envoy/internal/dispatch/versions"
var piece = "(d.search is null or " + versions.SearchSizeOf("av") + " > 1)"`: nil,
		`var piece = "(av.search is null or " + other.SearchSizeOf("av") + " > 1)"`: nil,
	} {
		if found := readersOfTheWordsColumn(t, "piece.go", []byte("package piece\n"+source)); !slices.Equal(found, readers) {
			t.Errorf("in\n%s\nthe readers of the column are %q, want %q", source, found, readers)
		}
	}
}
