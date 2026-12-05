package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// migrateSubjects are the functions of the package's test files whose subject is Migrate itself,
// each with its reason: each takes a store from emptyStore and calls its Migrate, and none of them
// needs only a migrated database, so none takes migratedStore. The walk tells each of them apart
// today (the count Migrate answers is read, or the test applies or writes something first); one
// the walk could not tell apart stays named here, and the test leaves it out of its list. The
// seeded migration tests, which call migrateThrough to the version below their migration and write
// their rows before Migrate applies it and every later one, are told apart by that migrateThrough,
// which names the store between, and are not named one by one.
var migrateSubjects = map[string]string{
	"TestMigrateAppliesEveryEmbeddedMigration": "Migrate from nothing is its subject: the count it answers is every " +
		"embedded migration, and the version it leaves the newest",
	"TestMigrateAppliesALowerMigrationADatabaseAlreadyPastItLacks": "an order test: every migration but 0041 is applied " +
		"first, and Migrate applies 0041 alone",
	"TestTheRepositoryCorrectionAppliesAfterEveryHigherVersion": "an order test: every migration but the repository " +
		"correction is applied, and an issue written, before Migrate applies the correction last",
	"TestTheOutboxCheckAdmitsEveryKindWhicheverOrderTheMigrationsRan": "an order test: each case applies the migrations " +
		"of an order of its own and queues every kind the schema admits before Migrate applies the rest",
	"TestTheOutboxCheckAdmitsTheKindsOfTheCloseWhicheverOrderTheMigrationsRan": "an order test: each case applies the " +
		"migrations of an order of its own and queues every kind the schema admits before Migrate applies the rest",
	"TestADatabaseMainMigratedUpgradesWithEveryRowItHolds": "an upgrade test: main's migrations, main's kind check and " +
		"the rows main's daemon writes come first, and Migrate is the upgrade over them",
	"TestADatabaseMainMigratedWithRowsOfItsNewestKindsUpgrades": "an upgrade test: main's migrations and a row of each " +
		"of its newest kinds come first, and Migrate is the upgrade over them",
	"upgradeFrom": "the upgrade tests' helper: a release's migrations and its rows come first, and Migrate is the " +
		"upgrade over them, whose count it reads",
}

// storeMigration is one place a function of the package's test files takes a store from
// emptyStore (store := emptyStore(t)) and later calls that store's Migrate, in the same block: the
// emptyStore call's line, in the function declaration that holds it, a function literal inside it
// included. first is whether the first statement after it that names the store is that Migrate,
// with the count it answers unread (`_` or no assignment at all): a database emptyStore made and
// Migrate brought through every embedded migration, with nothing else done to it between, which is
// what migratedStore clones.
type storeMigration struct {
	namedIn
	first bool
}

// emptyStoreMigrations walks each test file of dir for each storeMigration.
func emptyStoreMigrations(t *testing.T, dir string) []storeMigration {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	files := token.NewFileSet()
	var found []storeMigration
	for _, entry := range entries {
		file := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(files, filepath.Join(dir, file), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, decl := range parsed.Decls {
			function, ok := decl.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				var block []ast.Stmt
				switch node := node.(type) {
				case *ast.BlockStmt:
					block = node.List
				case *ast.CaseClause:
					block = node.Body
				case *ast.CommClause:
					block = node.Body
				default:
					return true
				}
				for i, statement := range block {
					store := emptyStoreTakenBy(statement)
					if store == "" {
						continue
					}
					rest := block[i+1:]
					next := slices.IndexFunc(rest, func(next ast.Stmt) bool { return namesVariable(next, store) })
					if next < 0 {
						continue
					}
					first := migratesUnread(rest[next], store)
					if first || slices.ContainsFunc(rest[next:], func(later ast.Stmt) bool { return callsMigrateIn(later, store) }) {
						found = append(found, storeMigration{
							namedIn: namedIn{file: file, line: files.Position(statement.Pos()).Line, function: function.Name.Name},
							first:   first,
						})
					}
				}
				return true
			})
		}
	}
	return found
}

// emptyStoreTakenBy is the variable statement assigns emptyStore's store to, "" where it is no
// such assignment.
func emptyStoreTakenBy(statement ast.Stmt) string {
	assign, ok := statement.(*ast.AssignStmt)
	if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
		return ""
	}
	variable, ok := assign.Lhs[0].(*ast.Ident)
	call, isCall := assign.Rhs[0].(*ast.CallExpr)
	if !ok || variable.Name == "_" || !isCall {
		return ""
	}
	if callee, ok := call.Fun.(*ast.Ident); !ok || callee.Name != "emptyStore" {
		return ""
	}
	return variable.Name
}

// namesVariable answers whether node names the variable name anywhere: a field or a method of
// another value that has the same name (x.name) is no use of it.
func namesVariable(node ast.Node, name string) bool {
	named := false
	ast.Inspect(node, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.SelectorExpr:
			named = named || namesVariable(node.X, name)
			return false
		case *ast.Ident:
			named = named || node.Name == name
		}
		return !named
	})
	return named
}

// migratesUnread answers whether statement calls store's Migrate and leaves the count it answers
// unread: store.Migrate(ctx) alone, `_, err := store.Migrate(ctx)`, or that assignment as an if's
// init.
func migratesUnread(statement ast.Stmt, store string) bool {
	if ifStatement, ok := statement.(*ast.IfStmt); ok && ifStatement.Init != nil {
		statement = ifStatement.Init
	}
	switch statement := statement.(type) {
	case *ast.ExprStmt:
		return callsMigrateOn(statement.X, store)
	case *ast.AssignStmt:
		count, ok := statement.Lhs[0].(*ast.Ident)
		return ok && count.Name == "_" && len(statement.Rhs) == 1 && callsMigrateOn(statement.Rhs[0], store)
	}
	return false
}

// callsMigrateIn answers whether node holds a call of store.Migrate anywhere.
func callsMigrateIn(node ast.Node, store string) bool {
	calls := false
	ast.Inspect(node, func(node ast.Node) bool {
		if expression, ok := node.(ast.Expr); ok && callsMigrateOn(expression, store) {
			calls = true
		}
		return !calls
	})
	return calls
}

// callsMigrateOn answers whether expression is store.Migrate(…).
func callsMigrateOn(expression ast.Expr, store string) bool {
	call, ok := expression.(*ast.CallExpr)
	if !ok {
		return false
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || method.Sel.Name != "Migrate" {
		return false
	}
	receiver, ok := method.X.(*ast.Ident)
	return ok && receiver.Name == store
}

// A test that needs a database migrated through every embedded migration, and nothing else of the
// way it got there, takes migratedStore(t), a file copy of the template TestMain migrated once,
// rather than emptyStore(t) and a Migrate of its own, which applies every migration again on a
// database of its own: the same work in each such test. Each function of the package's test files
// that takes a store from emptyStore and calls its Migrate before it does anything else with it,
// the count Migrate answers unread (storeMigration's first), is listed as "<file>:<line> in
// <func>", unless migrateSubjects names it as a test whose subject is Migrate itself. A function
// migrateSubjects names that takes no store from emptyStore to call its Migrate is listed too, so
// the list holds no name that stands for nothing.
func TestEveryStoreTestThatOnlyNeedsAMigratedDatabaseClonesOne(t *testing.T) {
	t.Parallel()
	var sites []string
	migrates := map[string]bool{}
	for _, site := range emptyStoreMigrations(t, ".") {
		migrates[site.function] = true
		if _, subject := migrateSubjects[site.function]; site.first && !subject {
			sites = append(sites, site.where(""))
		}
	}
	if len(sites) != 0 {
		t.Errorf("each of these takes emptyStore(t) and Migrates it before anything else, only to have a migrated database; take migratedStore(t) in its place:\n%s",
			strings.Join(sites, "\n"))
	}
	for name, reason := range migrateSubjects {
		if !migrates[name] {
			t.Errorf("migrateSubjects names %s (%s), but no function of that name takes a store from emptyStore(t) and calls its Migrate: take it off the list",
				name, reason)
		}
	}
}
