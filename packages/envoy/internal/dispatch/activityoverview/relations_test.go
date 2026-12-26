package activityoverview

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Every relation this package's statements name, read from its own source: the name after from,
// join or insert into. A name this package's SQL writes that no migration creates is a statement
// that cannot run, and these tests have no database to find that out, so the check is static.
//
// It is the check whose absence let `issue_blockers` stand in the pass: a relation that does not
// exist, in a statement no unit test runs, found by a reader rather than by a test.
var namesARelation = regexp.MustCompile(`(?is)\b(?:from|join|insert\s+into)\s+([a-z_][a-z0-9_]*)`)

// sqlComment is a SQL line comment, which a statement may carry and which names no relation:
// "the rows from the database the preview read" is prose, not a from clause.
var sqlComment = regexp.MustCompile(`--[^\n]*`)

// isAStatement tells a statement from the prose of a message: a literal with no SQL verb in it
// names no relation, whatever English words follow a "from" in it.
var isAStatement = regexp.MustCompile(`(?is)\b(?:select|insert\s+into|update\s+\w+\s+set|delete\s+from|create\s+table)\b`)

// createsARelation finds what the migrations create, by table or by view.
var createsARelation = regexp.MustCompile(`(?is)create\s+(?:or\s+replace\s+)?(?:unlogged\s+|materialized\s+)?(?:table|view)\s+(?:if\s+not\s+exists\s+)?([a-z_][a-z0-9_]*)`)

// notRelations are the words that follow from, join or insert into in this package's SQL and name
// no relation: a sub-select's opening, a lateral's, and the json functions a reader unpacks a
// kept list with.
var notRelations = []string{"select", "lateral", "unnest", "json_each", "generate_series", "values"}

// The migrations are read from the set the server embeds (store.Migrations), not from the
// source tree: a test runs in a sandbox that holds its runfiles and not the repository, and a
// check that cannot find the schema must not be mistaken for one that found no fault in it.

func TestEveryRelationThisPackageNamesExistsInTheSchema(t *testing.T) {
	created := relationsTheSchemaCreates(t)
	named := relationsThisPackageNames(t, ".")
	if len(named) == 0 {
		// An empty reading is the failure this check exists to refuse: it would pass while
		// reading nothing at all.
		t.Fatal("this package's own files name no relation at all, so the check read nothing")
	}
	for _, relation := range named {
		if !created[relation] {
			t.Errorf("this package names the relation %q, and no migration creates it as a table or a view: "+
				"a statement naming it cannot run", relation)
		}
	}
	t.Logf("relations named: %d (%s); all found in the schema", len(named), strings.Join(named, ", "))
}

// The control: a relation this package does not have must fail the check, or the check passing
// says nothing. It runs the same reading over a source of its own.
func TestTheRelationCheckFailsOnARelationTheSchemaDoesNotHave(t *testing.T) {
	created := relationsTheSchemaCreates(t)
	misspelt := "activity_overview_isue"
	if created[misspelt] {
		t.Fatalf("the control's misspelt relation %q exists, so the control proves nothing", misspelt)
	}
	named := relationsIn("select blocked from " + misspelt + " join issues i on i.key = a.issue_key")
	if !slices.Contains(named, misspelt) {
		t.Fatalf("the reading does not find %q in a statement that names it: %v", misspelt, named)
	}
	missing := 0
	for _, relation := range named {
		if !created[relation] {
			missing++
		}
	}
	if missing != 1 {
		t.Errorf("the check finds %d relations the schema does not have in the control's statement, want the one", missing)
	}
	// And the relation beside it, which does exist, must not be reported: a check that fails on
	// everything is no better than one that fails on nothing.
	if !created["issues"] {
		t.Error("the control's real relation issues is not found in the schema, so the reading is wrong")
	}
}

// relationsThisPackageNames reads every non-test Go file of dir and returns the relations its
// statements name, sorted and without repeats.
func relationsThisPackageNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read this package's files: %v", err)
	}
	var named []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		// Only the statements are read, never the prose beside them: a comment that says "from
		// the issue rows" names no relation, and a check that read it would report English.
		for _, relation := range relationsInStatements(t, filepath.Join(dir, name)) {
			if !slices.Contains(named, relation) {
				named = append(named, relation)
			}
		}
	}
	slices.Sort(named)
	return named
}

// relationsInStatements is the relations the string literals of one Go file name. The file is
// parsed, so a relation is read from a statement and never from a comment or an identifier.
func relationsInStatements(t *testing.T, path string) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var named []string
	ast.Inspect(parsed, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		text, err := strconv.Unquote(literal.Value)
		if err != nil {
			return true
		}
		text = sqlComment.ReplaceAllString(text, "")
		if !isAStatement.MatchString(text) {
			return true
		}
		for _, relation := range relationsIn(text) {
			if !slices.Contains(named, relation) {
				named = append(named, relation)
			}
		}
		return true
	})
	slices.Sort(named)
	return named
}

// relationsIn is the relations a text's statements name, without the words that name none.
func relationsIn(text string) []string {
	var named []string
	for _, match := range namesARelation.FindAllStringSubmatch(text, -1) {
		relation := strings.ToLower(match[1])
		if slices.Contains(notRelations, relation) || slices.Contains(named, relation) {
			continue
		}
		named = append(named, relation)
	}
	slices.Sort(named)
	return named
}

// relationsTheSchemaCreates is every relation the migrations create.
func relationsTheSchemaCreates(t *testing.T) map[string]bool {
	t.Helper()
	created := map[string]bool{}
	migrations := store.Migrations()
	err := fs.WalkDir(migrations, ".", func(path string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case entry.IsDir() || !strings.HasSuffix(path, ".up.sql"):
			return nil
		}
		source, err := fs.ReadFile(migrations, path)
		if err != nil {
			return err
		}
		for _, match := range createsARelation.FindAllStringSubmatch(string(source), -1) {
			created[strings.ToLower(match[1])] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	if len(created) == 0 {
		t.Fatal("the migrations create no relation at all, so the check read nothing")
	}
	return created
}
