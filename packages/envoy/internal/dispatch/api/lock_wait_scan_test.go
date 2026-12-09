//go:build !race

// The scan behind lock_wait_guard_test.go: the lock-wait inventory, its AST checks of helper
// sites, its _test.go lookup for PastTheRolesDefault tests, and the planted-source helpers its
// controls run on. The migrations' lock functions it reads and the locals it folds into a
// statement are lock_wait_functions_test.go's, and the check of an exempt location's entries is
// lock_wait_guard_test.go's. It declares no Test* function of its own.

package api

//ci:reads packages/envoy/**/*_test.go `packages/envoy/internal/dispatch/api/lock_wait_scan_test.go#lockWaitTestsIn`, which `packages/envoy/internal/dispatch/api/lock_wait_guard_test.go#TestEveryLockOnlyStatementWaitsThroughTheLockWaitHelpers` calls, reads as text every _test.go file of each package directory of packages/envoy that holds a site of lockWaitHelperSites, for its tests whose names end in PastTheRolesDefault

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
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

// lockWaitInventory is what takeLockWaitInventory finds: how many files it read, the lock
// functions of the migrations, each helper site and each exemption as the log prints them, the
// package directories that hold a helper site, and every problem, each sorted.
type lockWaitInventory struct {
	files         int
	lockFunctions []string
	helperSites   []string
	exemptions    []string
	helperDirs    []string
	problems      []string
}

// takeLockWaitInventory is takeLockWaitInventoryWith over the server's migrations, read from disk
// once per test binary (sharedServerMigrations).
func takeLockWaitInventory(sources []moduleSource, constants map[string]string) lockWaitInventory {
	migrations, err := sharedServerMigrations()
	if err != nil {
		return lockWaitInventory{problems: []string{fmt.Sprintf("read the server's migrations: %v", err)}}
	}
	return takeLockWaitInventoryWith(sources, constants, migrations)
}

// takeLockWaitInventoryWith reads the files of sources in scope, with the module's string
// constants and the lock functions migrations define (lockFunctionsIn), and holds each site of a
// lock that waits to the two lists (TestEveryLockOnlyStatementWaitsThroughTheLockWaitHelpers).
func takeLockWaitInventoryWith(sources []moduleSource, constants map[string]string, migrations []sqlMigration) lockWaitInventory {
	lockFunctions := lockFunctionsIn(migrations)
	var files []*lockWaitFile
	for _, source := range sources {
		rel := strings.TrimPrefix(filepath.ToSlash(source.path), moduleRoot+"/")
		if inLockWaitScope(rel) {
			files = append(files, readLockWaitFile(source, rel, constants, lockFunctions))
		}
	}
	scan := newLockWaitScan(files, constants, lockFunctions)
	inventory := lockWaitInventory{files: len(files), lockFunctions: slices.Sorted(maps.Keys(lockFunctions))}
	found := map[string]map[string]bool{}
	dirs := map[string]bool{}
	for _, f := range files {
		byLocation := map[string][]lockWaitSite{}
		for _, site := range f.sites {
			byLocation[site.location] = append(byLocation[site.location], site)
		}
		for _, location := range slices.Sorted(maps.Keys(byLocation)) {
			sites := byLocation[location]
			if found[f.rel] == nil {
				found[f.rel] = map[string]bool{}
			}
			found[f.rel][location] = true
			helper := slices.Contains(lockWaitHelperSites[f.rel], location)
			entries, exempt := lockWaitExemptions[f.rel][location]
			switch {
			case helper && exempt:
				inventory.problems = append(inventory.problems, fmt.Sprintf("%s %s is in lockWaitHelperSites and in lockWaitExemptions: name it in one", f.rel, location))
			case helper:
				dirs[f.dir] = true
				problems, note := scan.checkHelperSite(f, location, sites)
				inventory.problems = append(inventory.problems, problems...)
				for _, site := range sites {
					inventory.helperSites = append(inventory.helperSites, site.String()+note)
				}
			case exempt:
				exemptions, problems := checkExemptions(f, location, sites, entries, lockFunctions)
				inventory.exemptions = append(inventory.exemptions, exemptions...)
				inventory.problems = append(inventory.problems, problems...)
			default:
				for _, site := range sites {
					inventory.problems = append(inventory.problems, fmt.Sprintf("%s %s takes a lock that waits, outside the lock-wait helpers and on neither list: %s. "+
						"Take an advisory lock through its advisorystore row without Embed, send a row's or a table's lock through store.ExecLockWait or WriteBatch.QueueLockWait, or name it in lockWaitExemptions with its reason",
						site.file, site.location, site.statement))
				}
			}
		}
	}
	for file, locations := range lockWaitHelperSites {
		for _, location := range locations {
			if !found[file][location] {
				inventory.problems = append(inventory.problems, fmt.Sprintf("%s %s is in lockWaitHelperSites, but the scan finds no lock that waits there: drop the entry, or name the site the lock moved to", file, location))
			}
		}
	}
	for file, locations := range lockWaitExemptions {
		for location, entries := range locations {
			if !found[file][location] {
				for _, entry := range entries {
					inventory.problems = append(inventory.problems, staleExemption(file, location, entry))
				}
			}
		}
	}
	inventory.helperDirs = slices.Sorted(maps.Keys(dirs))
	slices.Sort(inventory.helperSites)
	slices.Sort(inventory.exemptions)
	slices.Sort(inventory.problems)
	return inventory
}

// problem is what is wrong with site standing in lockWaitExemptions for reason, or "" where its
// statement shows nothing wrong.
func (reason lockWaitReason) problem(site lockWaitSite, lockFunctions map[string]bool) string {
	var fault string
	switch reason {
	case rowLockReadsItsAnswer:
		if constantSelect.MatchString(site.statement) || strings.HasPrefix(site.statement, "select pg_advisory_") && !strings.Contains(site.statement, " from ") ||
			lockFunctionCall(site.statement, lockFunctions) {
			fault = "it returns no data"
		}
	case rowLockReadsWhetherARowAnswered:
		if !constantSelect.MatchString(site.statement) || !rowLockWaits(site.statement) {
			fault = "it is not a row lock that selects a constant"
		}
	case lockInsideALargerStatement:
		if !strings.HasPrefix(site.statement, "with ") {
			fault = "it is not a with ahead of a write or a read"
		}
	case lockUnderItsOwnStatementTimeout:
		if !strings.HasPrefix(site.statement, statementTimeoutSpelled) {
			fault = "its statement does not set its statement_timeout ahead of its lock"
		}
	case migrationLockWait:
		if !strings.HasPrefix(site.file, "internal/pgmigrate/") {
			fault = "it is outside internal/pgmigrate"
		}
	default:
		fault = "that is not a reason this guard names"
	}
	if fault == "" {
		return ""
	}
	return fmt.Sprintf("%s %s is in lockWaitExemptions as %s, but %s: %s", site.file, site.location, reason, fault, site.statement)
}

// pastTheRolesDefaultTest is a test function whose name ends in PastTheRolesDefault.
var pastTheRolesDefaultTest = regexp.MustCompile(`(?m)^func (Test\w*PastTheRolesDefault)\(`)

// lockWaitTestsIn reads, as text, every _test.go file of dir, a module-relative directory, and
// answers its tests whose names end in PastTheRolesDefault, sorted.
func lockWaitTestsIn(dir string) ([]string, error) {
	directory := filepath.Join(moduleRoot, filepath.FromSlash(dir))
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}
	var tests []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		text, err := os.ReadFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			return nil, err
		}
		for _, match := range pastTheRolesDefaultTest.FindAllSubmatch(text, -1) {
			tests = append(tests, string(match[1]))
		}
	}
	slices.Sort(tests)
	return tests, nil
}

// lockWaitScopeRoots are the module-relative directories whose non-test Go files the lock-wait
// inventory reads: the Dispatch server, its seed command, its packages and the migration runner.
var lockWaitScopeRoots = []string{"cmd/dispatch/", "cmd/dispatch-seed/", "internal/dispatch/", "internal/pgmigrate/"}

// advisoryRegistryDir is the advisory lock registry, whose files the inventory does not read: each
// of its statements is a take a caller makes through one of its take paths (Take.Exec, Scan and
// Query, Batch.Send), which send every take that waits between the statements that lift the
// session's default statement_timeout around it, its own rule (advisorystore's lockwait.go, held by
// its TestEveryTakeThatWaitsWaitsPastTheRolesDefault). TestNoAdvisoryLockOutsideTheRegistry holds
// every advisory lock to the registry, and the one take that goes out without the lift, a take a
// caller embeds in a statement of its own (Take.Embed), is a site of the inventory at the caller
// (embeddedTakes).
const advisoryRegistryDir = "internal/dispatch/store/advisorystore/"

// inLockWaitScope reports whether the file at rel, a module-relative path, is one the inventory
// reads: under a scope root, outside the advisory lock registry (advisoryRegistryDir), and in no
// directory that holds test support only (a name that ends in test, such as storetest or
// legiontest, and testdata, testlimits and benchtime).
func inLockWaitScope(rel string) bool {
	if !slices.ContainsFunc(lockWaitScopeRoots, func(root string) bool { return strings.HasPrefix(rel, root) }) ||
		strings.HasPrefix(rel, advisoryRegistryDir) {
		return false
	}
	for _, directory := range strings.Split(path.Dir(rel), "/") {
		if strings.HasSuffix(directory, "test") || directory == "testdata" || directory == "testlimits" || directory == "benchtime" {
			return false
		}
	}
	return true
}

// statementTimeoutSpelled is how an embedded take's statement renders a call of
// store.StatementTimeoutSetting (embeddedTakeText): the `set local` it spells, its bound a gap.
const statementTimeoutSpelled = "set local statement_timeout = ?"

// embeddedTakes are the registry takes file's functions embed in a statement of their own: each call
// of Embed whose first argument renders to text (embeddedTakeText), named by its function, with that
// statement normalised. Such a take goes out without the lift (Take.Embed), so each is a site the
// inventory holds to the two lists, whatever its statement shows: the take's own lock is a fragment
// the statement reads at run time (Take.SQL), which renders as a gap. An Embed whose statement is no
// text the scan renders is beyond its reach. A call of an embedder's Embed takes a context first,
// which renders to no text.
func embeddedTakes(file *ast.File, constants map[string]string, locals map[ast.Node]foldedLocals) []locatedStatement {
	var takes []locatedStatement
	for _, declared := range file.Decls {
		function, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(function, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || calledName(call) != "Embed" || len(call.Args) == 0 {
				return true
			}
			for _, text := range embeddedTakeText(call.Args[0], file.Name.Name, constants, locals[function]) {
				takes = append(takes, locatedStatement{function: function.Name.Name, statement: normalSQL(text)})
			}
			return true
		})
	}
	return takes
}

// embeddedTakeText is the text argumentTexts renders of an embedded take's statement, with each
// call of StatementTimeoutSetting its `+` chain concatenates spelled as the setting it writes
// (statementTimeoutSpelled), so a statement that bounds its own lock reads so.
func embeddedTakeText(expression ast.Expr, pkg string, constants map[string]string, locals foldedLocals) []string {
	return argumentTexts(withStatementTimeoutsSpelled(ast.Unparen(expression)), pkg, constants, locals)
}

// withStatementTimeoutsSpelled is expression with each call of StatementTimeoutSetting its `+`
// chain concatenates put in place as a literal of statementTimeoutSpelled.
func withStatementTimeoutsSpelled(expression ast.Expr) ast.Expr {
	switch node := expression.(type) {
	case *ast.CallExpr:
		if calledName(node) == "StatementTimeoutSetting" {
			return &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(statementTimeoutSpelled)}
		}
	case *ast.ParenExpr:
		return withStatementTimeoutsSpelled(node.X)
	case *ast.BinaryExpr:
		if node.Op == token.ADD {
			return &ast.BinaryExpr{X: withStatementTimeoutsSpelled(node.X), Op: token.ADD, Y: withStatementTimeoutsSpelled(node.Y)}
		}
	}
	return expression
}

const (
	// tableLockName is a table's name in a table lock statement: schema-qualified or not, each part
	// bare or double-quoted, with or without a * after it.
	tableLockName = `(?:[a-z_][a-z0-9_$]*|"(?:[^"]|"")*")(?:\.(?:[a-z_][a-z0-9_$]*|"(?:[^"]|"")*"))*(?: ?\*)?`
	// tableLockNames is the list of names a table lock statement takes, separated by commas. A name
	// the source builds at runtime renders as a gap (literalText), so a name of the list may be
	// missing, as in internal/pgmigrate's first lock (`lock table , in share update exclusive
	// mode`), but the list is never empty.
	tableLockNames = `(?:` + tableLockName + `(?: ?, ?(?:` + tableLockName + `)?)*|,(?: ?` + tableLockName + `)?(?: ?, ?(?:` + tableLockName + `)?)*)`
	// tableLockMode is one of Postgres's eight table lock modes.
	tableLockMode = `(?:access share|row share|row exclusive|share update exclusive|share row exclusive|share|exclusive|access exclusive)`
	// tableLockBody is a table lock clause, as Postgres takes it (LOCK [ TABLE ] [ ONLY ] name [,
	// ...] [ IN lockmode MODE ]): lock table and its names, with or without a mode, or lock and its
	// names with a mode, which keeps a short English text such as `lock owners` out. A name the
	// source fills at run time renders as a gap, so lock with a mode may stand with no names
	// (`lock in exclusive mode`).
	tableLockBody = `lock (?:table (?:only )?` + tableLockNames + `(?: in ` + tableLockMode + ` mode\b)?|(?:only )?(?:` + tableLockNames + ` )?in ` + tableLockMode + ` mode\b)`
)

var (
	// lockWaitSQLWord is a word that makes a text read as SQL beside a lock clause.
	lockWaitSQLWord = regexp.MustCompile(`\b(?:select|perform)\b`)
	// advisoryLockWait is an advisory lock that waits; a pg_try_advisory_* waits for nothing.
	advisoryLockWait = regexp.MustCompile(`\bpg_advisory_(?:xact_)?lock(?:_shared)?\s*\(`)
	// ownerLockFunctionWait is the owner lock function at a level that waits.
	ownerLockFunctionWait = regexp.MustCompile(`owner_lock\(\s*'(?:exclusive|shared)'`)
	// tableLockStatement is a whole statement that is a table lock with no nowait, since a lock
	// with nowait waits for nothing. A semicolon may end it, and one that ends it lets lock and its
	// names stand with no mode (`lock issues;`), which no English text reads as.
	tableLockStatement = regexp.MustCompile(`^(?:` + tableLockBody + `;?|lock (?:only )?` + tableLockNames + `;)$`)
	// waitingTableLockClause is a table lock clause inside a larger SQL statement, with the nowait
	// that makes it wait for nothing in its group.
	waitingTableLockClause = regexp.MustCompile(`\b` + tableLockBody + `( nowait\b)?`)
	// waitingRowLockClause is a row-lock clause, with its `of` list and, in its group, the skip
	// locked or nowait that makes it wait for nothing.
	waitingRowLockClause = regexp.MustCompile(`\bfor\s+(?:update|no\s+key\s+update|share|key\s+share)\b(?:\s+of\s+[a-z_"][a-z0-9_."]*(?:\s*,\s*[a-z_"][a-z0-9_."]*)*)?(\s+(?:skip\s+locked|nowait)\b)?`)
	// constantSelect is a select whose one column is a constant, which returns no data.
	constantSelect = regexp.MustCompile(`^select (?:\d+|true|false|null|'[^']*')(?: as [a-z_]+)?(?: (?:from|where|for|limit)\b|$)`)
)

// takesALockThatWaits reports whether statement, normalised, takes a lock that waits for its
// holder: it is a table lock statement with no nowait (tableLockStatement); it holds a semicolon
// and a table lock with no nowait (tableLockWaits), as a lock after another statement of the same
// text does; its only work is to call a lock function of lockFunctions (lockFunctionCall); or it
// reads as SQL, by a select or a perform, and takes an advisory lock but a try, the owner lock
// function at a level that waits, a table lock with no nowait, or a row lock with no skip locked
// or nowait. A text that is only the words `lock table`, as internal/pgmigrate's tables of
// statement kinds hold them, names no table and takes no lock.
func takesALockThatWaits(statement string, lockFunctions map[string]bool) bool {
	if tableLockStatement.MatchString(statement) || lockFunctionCall(statement, lockFunctions) {
		return true
	}
	if strings.Contains(statement, ";") && tableLockWaits(statement) {
		return true
	}
	if !lockWaitSQLWord.MatchString(statement) {
		return false
	}
	return advisoryLockWait.MatchString(statement) || ownerLockFunctionWait.MatchString(statement) || tableLockWaits(statement) || rowLockWaits(statement)
}

// tableLockWaits reports whether statement holds a table lock clause that waits: one with no nowait
// after it.
func tableLockWaits(statement string) bool {
	for _, match := range waitingTableLockClause.FindAllStringSubmatchIndex(statement, -1) {
		if match[2] < 0 {
			return true
		}
	}
	return false
}

// rowLockWaits reports whether statement takes a row lock that waits: one with no skip locked or
// nowait after it.
func rowLockWaits(statement string) bool {
	for _, match := range waitingRowLockClause.FindAllStringSubmatchIndex(statement, -1) {
		if match[2] < 0 {
			return true
		}
	}
	return false
}

// normalSQL is text as sqlStatementsIn normalises a statement, lowercased with its whitespace
// collapsed, and trimmed.
func normalSQL(text string) string {
	return strings.TrimSpace(sqlWhitespace.ReplaceAllString(strings.ToLower(text), " "))
}

func isSprintf(call *ast.CallExpr) bool {
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	qualifier, ok := selector.X.(*ast.Ident)
	return ok && qualifier.Name == "fmt" && selector.Sel.Name == "Sprintf"
}

// sprintfText renders a fmt.Sprintf call whose format resolves to text, each argument that
// resolves put in place of its verb and each other one as its own literals (literalsWithin), so a
// statement that names its lock function through a verb is read with that name in place.
func sprintfText(call *ast.CallExpr, pkg string, constants map[string]string) (string, bool) {
	if !isSprintf(call) || len(call.Args) == 0 {
		return "", false
	}
	format, ok := literalText(ast.Unparen(call.Args[0]), pkg, constants)
	if !ok {
		return "", false
	}
	args := make([]any, len(call.Args)-1)
	for index, arg := range call.Args[1:] {
		text, ok := literalText(ast.Unparen(arg), pkg, constants)
		if !ok {
			text = " " + literalsWithin(arg) + " "
		}
		args[index] = text
	}
	return fmt.Sprintf(format, args...), true
}

// argumentTexts is the text a call's argument carries: a literal, a `+` chain, a resolved
// constant, or a fmt.Sprintf whose format resolves; a chain once for each value that the locals of
// locals it concatenates can take (foldedTexts).
func argumentTexts(arg ast.Expr, pkg string, constants map[string]string, locals foldedLocals) []string {
	if call, ok := ast.Unparen(arg).(*ast.CallExpr); ok {
		if text, ok := sprintfText(call, pkg, constants); ok {
			return []string{text}
		}
		return nil
	}
	return foldedTexts(ast.Unparen(arg), pkg, constants, locals)
}

// statementsWithin is sqlStatementsIn over node, the locals of locals folded (foldedStatementsIn),
// with each fmt.Sprintf in it rendered too (sprintfText), every statement normalised.
func statementsWithin(node ast.Node, pkg string, constants map[string]string, locals foldedLocals) []string {
	var statements []string
	for _, statement := range foldedStatementsIn(node, pkg, constants, locals) {
		statements = append(statements, strings.TrimSpace(statement))
	}
	ast.Inspect(node, func(visited ast.Node) bool {
		if call, ok := visited.(*ast.CallExpr); ok {
			if text, ok := sprintfText(call, pkg, constants); ok {
				statements = append(statements, normalSQL(text))
			}
		}
		return true
	})
	return statements
}

// eachLocatedNode calls visit with each part of file that sqlStatementsByFunction names a
// statement by: each top-level function with its name, and each package-level value with its
// name (the names of a declaration of several, comma-joined, where its values are not one per
// name).
func eachLocatedNode(file *ast.File, visit func(node ast.Node, function, value string)) {
	for _, declared := range file.Decls {
		general, ok := declared.(*ast.GenDecl)
		if !ok {
			if function, ok := declared.(*ast.FuncDecl); ok {
				visit(function, function.Name.Name, "")
			}
			continue
		}
		for _, spec := range general.Specs {
			values, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			names := make([]string, len(values.Names))
			for index, name := range values.Names {
				names[index] = name.Name
			}
			for index, value := range values.Values {
				if len(values.Values) == len(values.Names) {
					visit(value, "", names[index])
				} else {
					visit(value, "", strings.Join(names, ", "))
				}
			}
		}
	}
}

// lockWaitStatements is sqlStatementsByFunction over file with each fmt.Sprintf rendered as well
// (sprintfText), named by the function or the package-level value that holds it. The functions of
// each name that locals maps a function of to its folded locals are walked again, those locals
// folded (foldedStatementsIn), since sqlStatementsByFunction names a statement by its function's
// name alone.
func lockWaitStatements(file *ast.File, constants map[string]string, locals map[ast.Node]foldedLocals) []locatedStatement {
	statements := sqlStatementsByFunction(file, constants)
	refolded := map[string]bool{}
	for function := range locals {
		refolded[function.(*ast.FuncDecl).Name.Name] = true
	}
	if len(refolded) > 0 {
		statements = slices.DeleteFunc(statements, func(statement locatedStatement) bool { return refolded[statement.function] })
		for _, declared := range file.Decls {
			if function, ok := declared.(*ast.FuncDecl); ok && refolded[function.Name.Name] {
				for _, statement := range foldedStatementsIn(function, file.Name.Name, constants, locals[function]) {
					statements = append(statements, locatedStatement{function: function.Name.Name, statement: statement})
				}
			}
		}
	}
	eachLocatedNode(file, func(node ast.Node, function, value string) {
		ast.Inspect(node, func(visited ast.Node) bool {
			if call, ok := visited.(*ast.CallExpr); ok {
				if text, ok := sprintfText(call, file.Name.Name, constants); ok {
					statements = append(statements, locatedStatement{function: function, value: value, statement: normalSQL(text)})
				}
			}
			return true
		})
	})
	return statements
}

// builderFields maps, for each package-level value of file, each statement of a function literal
// bound to a keyed field of a composite literal in it to that field's name: a builder its callers
// call through the field (store's repoRenameLines, its hold and its lockRows), which the
// inventory names value.field, apart from the value's other statements.
func builderFields(file *ast.File, constants map[string]string) map[string]map[string]string {
	fields := map[string]map[string]string{}
	eachLocatedNode(file, func(node ast.Node, function, value string) {
		if function != "" {
			return
		}
		ast.Inspect(node, func(visited ast.Node) bool {
			pair, ok := visited.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			key, keyed := pair.Key.(*ast.Ident)
			literal, builds := pair.Value.(*ast.FuncLit)
			if !keyed || !builds {
				return true
			}
			if fields[value] == nil {
				fields[value] = map[string]string{}
			}
			for _, statement := range statementsWithin(literal, file.Name.Name, constants, nil) {
				fields[value][statement] = key.Name
			}
			return false
		})
	})
	return fields
}

// lockWaitHelperNames are the lock-wait helpers, as a call names them by its selector's name or
// a bare identifier (calledName, issue_route_writer_guard_test.go's): store.ExecLockWait,
// store.ExecLockWaitTag and (*store.WriteBatch).QueueLockWait.
var lockWaitHelperNames = []string{"ExecLockWait", "ExecLockWaitTag", "QueueLockWait"}

// liftsTheDefault reports whether call lifts the session's default statement_timeout for the
// statement queued after it by hand: a store.QueueLiftDefaultStatementTimeout, or a Queue of
// store.LiftDefaultStatementTimeout.
func liftsTheDefault(call *ast.CallExpr) bool {
	switch calledName(call) {
	case "QueueLiftDefaultStatementTimeout":
		return true
	case "Queue":
		return slices.ContainsFunc(call.Args, func(arg ast.Expr) bool {
			switch node := ast.Unparen(arg).(type) {
			case *ast.Ident:
				return node.Name == "LiftDefaultStatementTimeout"
			case *ast.SelectorExpr:
				return node.Sel.Name == "LiftDefaultStatementTimeout"
			}
			return false
		})
	}
	return false
}

// carriedBy is what an argument carries to its call: the identifiers, selectors, literals and
// calls of its `+` chains and parentheses, and those of each fmt.Sprintf among them, which it
// marks in sprintfs, so the walk takes such a Sprintf as part of the argument rather than as a
// call of its own.
func carriedBy(expression ast.Expr, sprintfs map[*ast.CallExpr]bool) []ast.Expr {
	switch node := expression.(type) {
	case *ast.ParenExpr:
		return carriedBy(node.X, sprintfs)
	case *ast.BinaryExpr:
		if node.Op == token.ADD {
			return append(carriedBy(node.X, sprintfs), carriedBy(node.Y, sprintfs)...)
		}
	case *ast.CallExpr:
		if isSprintf(node) {
			sprintfs[node] = true
			var carried []ast.Expr
			for _, arg := range node.Args {
				carried = append(carried, carriedBy(arg, sprintfs)...)
			}
			return carried
		}
	}
	return []ast.Expr{expression}
}

// lockWaitSiteKind is what a site's location names.
type lockWaitSiteKind int

const (
	// inAFunction is a top-level function or method, its function literals included.
	inAFunction lockWaitSiteKind = iota
	// inAValue is a package-level constant or variable.
	inAValue
	// inAField is the function literals bound to one field of a package-level value (builderFields).
	inAField
)

// lockWaitSite is one statement of the scope that takes a lock that waits: its module-relative
// file, its location (a function's name, a package-level value's name, or value.field), and its
// normalised text.
type lockWaitSite struct {
	file, location string
	kind           lockWaitSiteKind
	statement      string
}

func (s lockWaitSite) String() string {
	return s.file + " " + s.location + ": " + s.statement
}

// lockWaitCall is one call of a file in scope: whether it is a lock-wait helper (or a Queue after
// a lift of the default in the same declaration, liftsTheDefault), the texts each argument carries
// where it resolves to text (argumentTexts), and what its arguments carry (carriedBy).
type lockWaitCall struct {
	call    *ast.CallExpr
	helper  bool
	texts   []string
	carried []ast.Expr
}

// lockWaitRange is a range over a call's answer: the call, and each use in the loop's body of the
// element it ranges over.
type lockWaitRange struct {
	call *ast.CallExpr
	uses []*ast.Ident
}

// lockWaitFile is one file in scope as the inventory reads it: its sites, its calls and ranges
// over a call, and the locals each of its functions folds (foldableLocals), where it folds one.
type lockWaitFile struct {
	rel, dir, pkg string
	source        moduleSource
	sites         []lockWaitSite
	calls         []lockWaitCall
	ranges        []lockWaitRange
	locals        map[ast.Node]foldedLocals
}

// at names node's place in f, as a problem prints it.
func (f *lockWaitFile) at(node ast.Node) string {
	return f.rel + ":" + strconv.Itoa(f.source.positions.Position(node.Pos()).Line)
}

func readLockWaitFile(source moduleSource, rel string, constants map[string]string, lockFunctions map[string]bool) *lockWaitFile {
	file := source.file
	f := &lockWaitFile{rel: rel, dir: path.Dir(rel), pkg: file.Name.Name, source: source, locals: map[ast.Node]foldedLocals{}}
	for _, declared := range file.Decls {
		if function, ok := declared.(*ast.FuncDecl); ok {
			if locals := foldableLocals(function, f.pkg, constants); len(locals) > 0 {
				f.locals[function] = locals
			}
		}
	}
	fields := builderFields(file, constants)
	seen := map[lockWaitSite]bool{}
	for _, located := range lockWaitStatements(file, constants, f.locals) {
		site := lockWaitSite{file: rel, location: located.function, kind: inAFunction, statement: strings.TrimSpace(located.statement)}
		if located.function == "" {
			site.location, site.kind = located.value, inAValue
			if field, ok := fields[located.value][site.statement]; ok {
				site.location, site.kind = located.value+"."+field, inAField
			}
		}
		if seen[site] || !takesALockThatWaits(site.statement, lockFunctions) {
			continue
		}
		seen[site] = true
		f.sites = append(f.sites, site)
	}
	for _, located := range embeddedTakes(file, constants, f.locals) {
		site := lockWaitSite{file: rel, location: located.function, kind: inAFunction, statement: strings.TrimSpace(located.statement)}
		if !seen[site] {
			seen[site] = true
			f.sites = append(f.sites, site)
		}
	}
	for _, declared := range file.Decls {
		f.readCalls(declared, constants)
	}
	return f
}

// readCalls adds the calls of one top-level declaration, and its ranges over a call.
func (f *lockWaitFile) readCalls(declared ast.Decl, constants map[string]string) {
	locals := f.locals[declared]
	var lifts []token.Pos
	ast.Inspect(declared, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && liftsTheDefault(call) {
			lifts = append(lifts, call.Pos())
		}
		return true
	})
	sprintfs := map[*ast.CallExpr]bool{}
	ast.Inspect(declared, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.RangeStmt:
			if loop, ok := rangeOverACall(node); ok {
				f.ranges = append(f.ranges, loop)
			}
		case *ast.CallExpr:
			// The walk reaches a call before the calls in its arguments, so a Sprintf an
			// argument carries is marked before the walk reaches it.
			if sprintfs[node] {
				return true
			}
			name := calledName(node)
			call := lockWaitCall{call: node, helper: slices.Contains(lockWaitHelperNames, name) ||
				name == "Queue" && slices.ContainsFunc(lifts, func(lift token.Pos) bool { return lift < node.Pos() })}
			for _, arg := range node.Args {
				for _, text := range argumentTexts(arg, f.pkg, constants, locals) {
					call.texts = append(call.texts, normalSQL(text))
				}
				call.carried = append(call.carried, carriedBy(arg, sprintfs)...)
			}
			f.calls = append(f.calls, call)
		}
		return true
	})
}

func rangeOverACall(loop *ast.RangeStmt) (lockWaitRange, bool) {
	call, isCall := ast.Unparen(loop.X).(*ast.CallExpr)
	element, named := loop.Value.(*ast.Ident)
	if !isCall || !named || element.Obj == nil {
		return lockWaitRange{}, false
	}
	ranged := lockWaitRange{call: call}
	ast.Inspect(loop.Body, func(node ast.Node) bool {
		if use, ok := node.(*ast.Ident); ok && use.Obj == element.Obj {
			ranged.uses = append(ranged.uses, use)
		}
		return true
	})
	return ranged, true
}

// lockWaitScan is every file in scope, with what the check of a helper site reads across them:
// the expressions a helper call's arguments carry, each range over a call, and the migrations'
// lock functions.
type lockWaitScan struct {
	constants     map[string]string
	lockFunctions map[string]bool
	files         []*lockWaitFile
	toAHelper     map[ast.Expr]bool
	rangesOver    map[*ast.CallExpr]lockWaitRange
}

func newLockWaitScan(files []*lockWaitFile, constants map[string]string, lockFunctions map[string]bool) *lockWaitScan {
	scan := &lockWaitScan{constants: constants, lockFunctions: lockFunctions, files: files, toAHelper: map[ast.Expr]bool{}, rangesOver: map[*ast.CallExpr]lockWaitRange{}}
	for _, f := range files {
		for _, call := range f.calls {
			if call.helper {
				for _, carried := range call.carried {
					scan.toAHelper[carried] = true
				}
			}
		}
		for _, loop := range f.ranges {
			scan.rangesOver[loop.call] = loop
		}
	}
	return scan
}

// checkHelperSite checks the claim of the helper site at location of f, whose sites are sites,
// and answers its problems and a note the log prints beside each of its sites.
func (scan *lockWaitScan) checkHelperSite(f *lockWaitFile, location string, sites []lockWaitSite) ([]string, string) {
	switch sites[0].kind {
	case inAFunction:
		return scan.checkFunctions(f, location, sites, functionDeclarations(f.source.file, location), location, false), ""
	case inAField:
		value, field, _ := strings.Cut(location, ".")
		return scan.checkFunctions(f, location, sites, fieldFunctions(f.source.file, value, field), field, true), ""
	}
	value, ok := packageValue(f.source.file, location)
	if ok {
		_, ok = literalText(ast.Unparen(value), f.pkg, scan.constants)
	}
	if !ok {
		return nil, " (a value that is not text: what reads its fields is beyond the scan)"
	}
	return scan.checkValue(f, location), ""
}

// checkFunctions checks that the statements of a helper site in a function or in a field's
// function literals, bodies, reach Postgres through a lock-wait helper: every call in them that
// carries the text of a lock that waits is a helper (lockWaitCall.helper), and every statement of
// the site is carried by such a call or returned. A statement returned makes bodies a builder,
// whose calls checkBuilderCalls checks: by name, through a selector alone where selectorOnly.
func (scan *lockWaitScan) checkFunctions(f *lockWaitFile, location string, sites []lockWaitSite, bodies []ast.Node, name string, selectorOnly bool) []string {
	var problems []string
	carried, returned := map[string]bool{}, map[string]bool{}
	for _, body := range bodies {
		for _, call := range f.calls {
			if call.call.Pos() < body.Pos() || call.call.Pos() >= body.End() {
				continue
			}
			for _, text := range call.texts {
				if !takesALockThatWaits(text, scan.lockFunctions) {
					continue
				}
				carried[text] = true
				if !call.helper {
					problems = append(problems, fmt.Sprintf("%s %s runs %s through %s at %s, which is not a lock-wait helper",
						f.rel, location, text, types.ExprString(call.call.Fun), f.at(call.call)))
				}
			}
		}
		var block *ast.BlockStmt
		switch node := body.(type) {
		case *ast.FuncDecl:
			block = node.Body
		case *ast.FuncLit:
			block = node.Body
		}
		if block == nil {
			continue
		}
		ast.Inspect(block, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				for _, result := range node.Results {
					for _, statement := range statementsWithin(result, f.pkg, scan.constants, f.locals[body]) {
						returned[statement] = true
					}
				}
			}
			return true
		})
	}
	builder := false
	for _, site := range sites {
		switch {
		case carried[site.statement]:
		case returned[site.statement]:
			builder = true
		default:
			problems = append(problems, fmt.Sprintf("%s %s is in lockWaitHelperSites, but no call there carries its lock and it does not return it, so the scan cannot see it reach a lock-wait helper: %s",
				f.rel, location, site.statement))
		}
	}
	if builder {
		problems = append(problems, scan.checkBuilderCalls(f, location, name, selectorOnly)...)
	}
	return problems
}

// checkBuilderCalls checks that every call in scope of name, a builder of f's package that returns
// the lock of the helper site at location, gives its answer to a lock-wait helper: as an argument
// of a helper call, or as the call a range runs over, every use of whose element is one.
func (scan *lockWaitScan) checkBuilderCalls(f *lockWaitFile, location, name string, selectorOnly bool) []string {
	var problems []string
	for _, from := range scan.files {
		for _, call := range from.calls {
			if calledName(call.call) != name || !callsInto(call.call, from, f, selectorOnly) || scan.toAHelper[call.call] {
				continue
			}
			loop, ranged := scan.rangesOver[call.call]
			if ranged && len(loop.uses) > 0 && !slices.ContainsFunc(loop.uses, func(use *ast.Ident) bool { return !scan.toAHelper[use] }) {
				continue
			}
			problems = append(problems, fmt.Sprintf("%s calls %s, which builds the lock of %s %s, and gives its answer to no lock-wait helper",
				from.at(call.call), types.ExprString(call.call.Fun), f.rel, location))
		}
	}
	return problems
}

// checkValue checks that every call in scope that carries name, a package-level value of f that
// is the text of a lock that waits, in an argument is a lock-wait helper.
func (scan *lockWaitScan) checkValue(f *lockWaitFile, name string) []string {
	var problems []string
	for _, from := range scan.files {
		for _, call := range from.calls {
			if call.helper {
				continue
			}
			for _, carried := range call.carried {
				if refersTo(carried, from, f, name) {
					problems = append(problems, fmt.Sprintf("%s passes %s, the lock of %s %s, to %s, which is not a lock-wait helper",
						from.at(call.call), types.ExprString(carried), f.rel, name, types.ExprString(call.call.Fun)))
				}
			}
		}
	}
	return problems
}

// callsInto reports whether call, in file from, can call a declaration of to's package: by its
// bare name from the same directory (unless selectorOnly), through a selector from the same
// directory (a method, a field), or qualified by to's package name from another directory.
func callsInto(call *ast.CallExpr, from, to *lockWaitFile, selectorOnly bool) bool {
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		return !selectorOnly && from.dir == to.dir
	case *ast.SelectorExpr:
		if from.dir == to.dir {
			return true
		}
		qualifier, ok := fun.X.(*ast.Ident)
		return !selectorOnly && ok && qualifier.Name == to.pkg
	}
	return false
}

// refersTo reports whether expression, carried in file from, names the package-level value name
// of to's package: bare from the same directory, or qualified by to's package name from another.
func refersTo(expression ast.Expr, from, to *lockWaitFile, name string) bool {
	switch node := expression.(type) {
	case *ast.Ident:
		return node.Name == name && from.dir == to.dir
	case *ast.SelectorExpr:
		qualifier, ok := node.X.(*ast.Ident)
		return ok && node.Sel.Name == name && qualifier.Name == to.pkg && from.dir != to.dir
	}
	return false
}

// packageValue is the value file declares for the package-level name, where it declares one value
// per name.
func packageValue(file *ast.File, name string) (ast.Expr, bool) {
	for _, declared := range file.Decls {
		general, ok := declared.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range general.Specs {
			values, ok := spec.(*ast.ValueSpec)
			if !ok || len(values.Values) != len(values.Names) {
				continue
			}
			for index, declaredName := range values.Names {
				if declaredName.Name == name {
					return values.Values[index], true
				}
			}
		}
	}
	return nil, false
}

// functionDeclarations are the top-level functions and methods of file named name.
func functionDeclarations(file *ast.File, name string) []ast.Node {
	var functions []ast.Node
	for _, declared := range file.Decls {
		if function, ok := declared.(*ast.FuncDecl); ok && function.Name.Name == name {
			functions = append(functions, function)
		}
	}
	return functions
}

// fieldFunctions are the function literals bound to field in the package-level value name of file.
func fieldFunctions(file *ast.File, name, field string) []ast.Node {
	value, ok := packageValue(file, name)
	if !ok {
		return nil
	}
	var literals []ast.Node
	ast.Inspect(value, func(node ast.Node) bool {
		pair, ok := node.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		if key, ok := pair.Key.(*ast.Ident); ok && key.Name == field {
			if literal, ok := pair.Value.(*ast.FuncLit); ok {
				literals = append(literals, literal)
				return false
			}
		}
		return true
	})
	return literals
}

// withPlantedFile is withPlantedBody with a body that runs statement through tx.Exec.
func withPlantedFile(t *testing.T, sources []moduleSource, function, statement string) []moduleSource {
	t.Helper()
	return withPlantedBody(t, sources, function, fmt.Sprintf("_, err := tx.Exec(ctx, %q, id)\n\treturn err", statement))
}

// withPlantedBody is sources with internal/dispatch/api/planted_lock.go beside them, a file whose
// one function, function, of ctx, tx and id, has body, Go source.
func withPlantedBody(t *testing.T, sources []moduleSource, function, body string) []moduleSource {
	t.Helper()
	text := fmt.Sprintf("package api\n\nimport (\n\t\"context\"\n\n\t\"github.com/jackc/pgx/v5\"\n)\n\n"+
		"func %s(ctx context.Context, tx pgx.Tx, id string) error {\n\t%s\n}\n", function, body)
	return append(slices.Clone(sources), parsedSource(t, moduleRoot+"/internal/dispatch/api/planted_lock.go", text))
}

// withReplacement is sources with the file at rel, module-relative, parsed again from its text with
// old, which it must hold once, replaced.
func withReplacement(t *testing.T, sources []moduleSource, rel, old, replacement string) []moduleSource {
	t.Helper()
	index := sourceIndex(t, sources, rel)
	text, err := os.ReadFile(sources[index].path)
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(text), old); count != 1 {
		t.Fatalf("%s holds %q %d times, want once: the control no longer plants its fault", rel, old, count)
	}
	planted := slices.Clone(sources)
	planted[index] = parsedSource(t, sources[index].path, strings.Replace(string(text), old, replacement, 1))
	return planted
}

// withoutFunction is sources with the top-level function name left out of the file at rel.
func withoutFunction(t *testing.T, sources []moduleSource, rel, name string) []moduleSource {
	t.Helper()
	index := sourceIndex(t, sources, rel)
	file := *sources[index].file
	file.Decls = slices.DeleteFunc(slices.Clone(file.Decls), func(declared ast.Decl) bool {
		function, ok := declared.(*ast.FuncDecl)
		return ok && function.Name.Name == name
	})
	if len(file.Decls) == len(sources[index].file.Decls) {
		t.Fatalf("%s declares no function %s: the control no longer plants its fault", rel, name)
	}
	planted := slices.Clone(sources)
	planted[index] = moduleSource{path: sources[index].path, file: &file, positions: sources[index].positions}
	return planted
}

// aFunctionExemption is the first entry of lockWaitExemptions, in the order of its files and then
// its locations, whose location is a function its file declares.
func aFunctionExemption(t *testing.T, sources []moduleSource) (string, string) {
	t.Helper()
	for _, rel := range slices.Sorted(maps.Keys(lockWaitExemptions)) {
		index := sourceIndex(t, sources, rel)
		for _, location := range slices.Sorted(maps.Keys(lockWaitExemptions[rel])) {
			if len(functionDeclarations(sources[index].file, location)) > 0 {
				return rel, location
			}
		}
	}
	t.Fatal("no entry of lockWaitExemptions is a function")
	return "", ""
}

func sourceIndex(t *testing.T, sources []moduleSource, rel string) int {
	t.Helper()
	index := slices.IndexFunc(sources, func(source moduleSource) bool {
		return filepath.ToSlash(source.path) == moduleRoot+"/"+rel
	})
	if index < 0 {
		t.Fatalf("the module's sources hold no %s", rel)
	}
	return index
}

func parsedSource(t *testing.T, sourcePath, text string) moduleSource {
	t.Helper()
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, sourcePath, text, 0)
	if err != nil {
		t.Fatal(err)
	}
	return moduleSource{path: sourcePath, file: file, positions: positions}
}
