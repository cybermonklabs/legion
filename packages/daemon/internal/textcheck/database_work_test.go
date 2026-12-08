package textcheck

//ci:reads packages/daemon/**/*.go databaseWork walks every .go file under packages/daemon (../..) for TestEveryCreatedDatabaseIsRecorded, TestEveryDroppedDatabaseIsRecorded, TestEveryRenamedDatabaseIsRecorded, TestEveryDatabaseStatementRecordsItsOutcome, TestEveryShippedMigrationATestRunsIsTimed and TestEveryServerATestStartsIsRead

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// The work a test makes on a database is what testdbcost times (packages/envoy/testdbcost): each
// create, drop and rename of a database, each migration, and each reading of a server a test
// starts itself. The three inventories of this file's tests hold the module's Go source to that,
// each failing on a site that does such work and records nothing, with no database needed:
//
//   - M2 (TestEveryCreatedDatabaseIsRecorded, TestEveryDroppedDatabaseIsRecorded,
//     TestEveryRenamedDatabaseIsRecorded): each string literal that opens a create, a drop or a
//     rename of a database is a site, and the function holding it records a testdbcost.Start span
//     of that kind for each site it holds.
//   - M2c (TestEveryShippedMigrationATestRunsIsTimed): test code that runs a migration's
//     statements itself does it inside testdbcost.Migration.
//   - M2d (TestEveryServerATestStartsIsRead): a function that starts a Postgres server reads its
//     counters after the start and before the stop (testdb.ServerReading).
//
// They are the envoy module's inventories (packages/envoy/internal/textcheck/database_work_test.go)
// over this module: one walk reads every Go file under packages/daemon (databaseWork),
// one directory at a time. The statement inventory keeps that directory's syntax for carrier
// and span bindings; the older inventories use funcFacts. Builders and migration-text readers
// are resolved with the functions of the same directory.
// The daemon's Report point is its store's apply (internal/store/store.go), the servers its tests start
// themselves are legion-testpg's and PostgreSQL 16's container (Postgres16Image), and a function
// of the daemon's own code, which links no testdbcost, is listed where it does such work.

// testdbcostImport is the recorder whose calls the inventories read.
const testdbcostImport = "github.com/sjawhar/envoy/testdbcost"

// siteKinds are the kinds of database site, in the order the M2 tests report them; each is the
// kind of the span that records it.
var siteKinds = []string{"create", "drop", "rename"}

// siteOpenings are the texts that open a create and a drop, written apart so this file holds no
// opening of its own. A rename is an "alter" + " database" whose concatenation names rename.
var siteOpenings = map[string]string{"create": "create" + " database", "drop": "drop" + " database"}

// alterOpening opens an alter of a database, a rename where its text names rename.
var alterOpening = "alter" + " database"

// textReaders are the calls whose arguments are text the code reads rather than a statement it
// sends: a prefix it matches statements against and an error's text. A literal there is no site.
var textReaders = map[string]bool{
	"strings.HasPrefix": true, "strings.TrimPrefix": true, "strings.CutPrefix": true, "strings.Contains": true,
	"bytes.HasPrefix": true, "bytes.TrimPrefix": true, "bytes.CutPrefix": true, "bytes.Contains": true,
	"errors.New": true, "fmt.Errorf": true,
}

// migrationAppliers are the calls that apply a set of migrations and time each one, through the
// store's Report point, its apply (internal/store/store.go), which reports each migration it runs
// to migrationtime: the store's Migrate, its migrate, and the store tests' migrateThrough. The
// store's apply itself is one where it is called on a value (store.apply), funcFacts.call.
var migrationAppliers = map[string]bool{"Migrate": true, "migrate": true, "migrateThrough": true}

// statementSenders are the calls that send a statement to a server: a reader that makes none and
// answers a value only hands what it read on (workWalk.judgeMigrations).
var statementSenders = map[string]bool{
	"Exec": true, "Query": true, "QueryRow": true, "SendBatch": true, "CopyFrom": true,
	"Begin": true, "BeginTx": true, "BeginFunc": true,
}

// reportPoints are the files of the Report points, the methods that apply one migration's
// statements and report it: the store's apply. An Exec of a migration's SQL there is the one
// every run of the store passes, timed by the report it makes.
var reportPoints = []string{"internal/store/store.go"}

// testPGStarts are the commands of legion-testpg (the worker image's script,
// packages/daemon/docker/legion-testpg) that start a server: ensure starts one where none serves,
// start starts one, and reset stops the cluster and starts a new one.
var testPGStarts = []string{"ensure", "start", "reset"}

// postgresImages are the Postgres images a test starts as a container: PostgreSQL 16, which
// internal/ompsessions' left settings test runs with docker (Postgres16Image).
var postgresImages = []string{"Postgres16Image"}

// workExemptions are the listings each inventory reads, by file relative to the walk's root and
// function name ("<file> <function>"), and the Report point files, relative to the root.
type workExemptions struct {
	sites        map[string]string
	migrations   map[string]string
	servers      map[string]string
	reportPoints []string
}

// workInventory is what the walk found: each inventory's offences, as "<path>:<line> <function>:
// <what>".
type workInventory struct {
	unrecorded        map[string][]string
	untimedMigration  []string
	unreadServers     []string
	statementOffences []string
	statementUses     []statementDelegateUse
	statementDefs     map[string]*statementSource
}

// databaseWork is the walk of every Go file under packages/daemon, made once for the test binary:
// the three inventories read the same source.
var databaseWork = sync.OnceValues(func() (*workInventory, error) {
	return readDatabaseWork("../..", workExemptions{sites: databaseSitesExempt, migrations: migrationReadersExempt, servers: serverStartsExempt, reportPoints: reportPoints})
})

// readDatabaseWork walks root, passing over node_modules, vendor, testdata and dot directories,
// and judges each directory's Go files (workWalk.directory).
func readDatabaseWork(root string, exempt workExemptions) (*workInventory, error) {
	var dirs []string
	err := filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			return nil
		}
		if name := entry.Name(); at != root && (name == "node_modules" || name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".")) {
			return filepath.SkipDir
		}
		dirs = append(dirs, at)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", root, err)
	}
	walk := &workWalk{
		root:        root,
		exempt:      exempt,
		inventory:   &workInventory{unrecorded: map[string][]string{}},
		usedSites:   map[string]bool{},
		usedReaders: map[string]bool{},
		usedServers: map[string]bool{},
		reported:    map[string]bool{},
	}
	for _, dir := range dirs {
		if err := walk.directory(dir); err != nil {
			return nil, err
		}
	}
	walk.finish()
	walk.finishStatements()
	return walk.inventory, nil
}

// workWalk is one walk's state: the listings, which of them a function used, and which Report
// point files call their reporting helper.
type workWalk struct {
	root           string
	exempt         workExemptions
	inventory      *workInventory
	usedSites      map[string]bool
	usedReaders    map[string]bool
	usedServers    map[string]bool
	reported       map[string]bool
	statementRoots map[string]string
}

// funcFacts is what one function does that the inventories judge, read from its body.
type funcFacts struct {
	// file is the function's file relative to the walk's root, at its path as walked, and
	// relative the same with forward slashes; name is the function, with its receiver's type for a
	// method, and plain without it, the name its callers call it by. testCode is whether it is
	// test code: a _test.go file's, or a test helper package's (testHelperDir).
	file, relative, name, plain string
	line                        int
	testCode                    bool
	statement                   *statementSource

	// sites are the lines of the database sites the body holds, by kind (M2). builder is the
	// kind of the one site of a function whose body is one return statement: it builds the
	// statement its callers run, and each call of it is a site of theirs.
	sites   map[string][]int
	builder string
	// spans counts the testdbcost.Start calls of the body by their kind, a literal.
	spans map[string]int
	// calls counts each name the body calls, by the name a callee is called by.
	calls map[string]int

	// reads names how the body reads shipped migration text, with the line (M2c), and readsText
	// whether one of those reads answers a file's text (a ReadFile), which only an Exec of the
	// test's own can run, rather than a set of migrations a runner can apply. readIdents are the
	// names the body hands a ReadFile in a path, which a constant of the package can make a path
	// of a migrations directory.
	reads      []string
	readsText  bool
	readIdents map[string]int
	// aliases maps a name the body declares to the name it ranges over or is assigned, so a
	// ReadFile of each path of a package's list reads that list.
	aliases map[string]string
	// migrationSpan is whether the body calls testdbcost.Migration; applies whether it calls a
	// runner that reports (migrationAppliers); and sends whether it sends a statement. returns is
	// whether the function answers a value that can carry migrations (a text, an fs.FS, a
	// migrations.Migration or a slice of them), and returnsText whether that value is a text.
	migrationSpan, applies, sends, returns, returnsText bool
	// untimedSQL are the lines of each Exec(<ctx>, <x>.SQL) of the body outside a
	// testdbcost.Migration.
	untimedSQL []int

	// starts says how the body starts a Postgres server, "" where it starts none (M2d), and
	// startBuilder whether the function's body is one return statement that builds such a start, a
	// run of legion-testpg its callers hand the launcher's runner (ensureRun): each call of it
	// starts a server in its caller. initdb is whether it runs initdb; phases is the phase of each
	// ServerReading the body calls, "" where it is not a literal.
	starts       string
	startBuilder bool
	initdb       bool
	phases       []string
}

// testHelperDir is whether dir, relative to the walk's root, is a test helper package's: one of
// its elements begins or ends with "test" (internal/testpg, internal/testpg/testdb,
// internal/clock/clocktest).
func testHelperDir(dir string) bool {
	return slices.ContainsFunc(strings.Split(dir, "/"), func(element string) bool {
		return strings.HasPrefix(element, "test") || strings.HasSuffix(element, "test")
	})
}

// directory parses each Go file of dir, keeps its functions' facts and its package's constants
// that name a migrations directory, and judges them.
func (w *workWalk) directory(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	relativeDir, err := filepath.Rel(w.root, dir)
	if err != nil {
		return err
	}
	relativeDir = filepath.ToSlash(relativeDir)
	helper := testHelperDir(relativeDir)
	var facts []*funcFacts
	constants := map[string][]string{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		at := filepath.Join(dir, entry.Name())
		fileSet := token.NewFileSet()
		file, err := parser.ParseFile(fileSet, at, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		relative := path.Join(relativeDir, entry.Name())
		read := fileReader{
			fileSet: fileSet, at: filepath.ToSlash(at), relative: relative, pkg: file.Name.Name,
			testCode: helper || strings.HasSuffix(entry.Name(), "_test.go"),
			dbcost:   importNames(file, testdbcostImport),
			root:     w.root, syntax: file,
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Body == nil {
					continue
				}
				f := read.function(decl)
				if f.calls["reportMigration"] > 0 {
					w.reported[relative] = true
				}
				facts = append(facts, f)
			case *ast.GenDecl:
				w.packageLevel(read, decl, constants)
			}
		}
	}
	w.judgeSites(facts)
	w.judgeStatements(facts)
	w.judgeMigrations(facts, migrationConstants(constants))
	w.judgeServers(facts)
	return nil
}

// packageLevel reads a declaration outside every function: a database site there is in no
// function, where no span can time it, and a constant or variable whose value names a migrations
// directory is kept, with the names its value refers to (migrationConstants).
func (w *workWalk) packageLevel(read fileReader, decl *ast.GenDecl, constants map[string][]string) {
	outside := &funcFacts{sites: map[string][]int{}, spans: map[string]int{}, calls: map[string]int{}, readIdents: map[string]int{}, aliases: map[string]string{}}
	ast.Walk(factWalk{read: read, f: outside}, decl)
	for _, kind := range siteKinds {
		for _, line := range outside.sites[kind] {
			w.inventory.unrecorded[kind] = append(w.inventory.unrecorded[kind], fmt.Sprintf("%s:%d: a %s site outside every function, which no span can time", read.at, line, kind))
		}
	}
	for _, kind := range []string{"create", "drop"} {
		for _, line := range outside.sites[kind] {
			w.inventory.statementOffences = append(w.inventory.statementOffences,
				fmt.Sprintf("%s:%d: %s statement outside every function", read.at, line, kind))
		}
	}
	if decl.Tok != token.CONST && decl.Tok != token.VAR {
		return
	}
	for _, spec := range decl.Specs {
		value, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, name := range value.Names {
			if i >= len(value.Values) {
				continue
			}
			names, idents := pathOf(value.Values[i])
			refs := make([]string, 0, len(idents)+1)
			for ident := range idents {
				refs = append(refs, ident)
			}
			if names {
				refs = append(refs, "")
			}
			constants[name.Name] = refs
		}
	}
}

// migrationConstants are the package's constants and variables whose value names a migrations
// directory, by a literal or through another of them: those whose references hold "" (a literal
// of their own) and, until none is added, those that refer to one already found.
func migrationConstants(constants map[string][]string) map[string]bool {
	found := map[string]bool{}
	for added := true; added; {
		added = false
		for name, refs := range constants {
			if found[name] {
				continue
			}
			for _, ref := range refs {
				if ref == "" || found[ref] {
					found[name] = true
					added = true
					break
				}
			}
		}
	}
	return found
}

// fileReader is what reading one file's functions needs: where it is, its package, whether it is
// test code, and the names it imports testdbcost under.
type fileReader struct {
	fileSet      *token.FileSet
	at, relative string
	pkg          string
	testCode     bool
	dbcost       map[string]bool
	root         string
	syntax       *ast.File
}

// function reads decl's facts.
func (r fileReader) function(decl *ast.FuncDecl) *funcFacts {
	f := &funcFacts{
		file: r.at, relative: r.relative, plain: decl.Name.Name, name: decl.Name.Name,
		line: r.fileSet.Position(decl.Pos()).Line, testCode: r.testCode,
		sites: map[string][]int{}, spans: map[string]int{}, calls: map[string]int{}, readIdents: map[string]int{}, aliases: map[string]string{},
		statement: newStatementSource(r, decl),
	}
	if decl.Recv != nil && len(decl.Recv.List) > 0 {
		f.name = receiverName(decl.Recv.List[0].Type) + "." + decl.Name.Name
	}
	if decl.Type.Results != nil {
		for _, result := range decl.Type.Results.List {
			written := types.ExprString(result.Type)
			switch {
			case written == "string" || written == "[]string" || written == "[]byte":
				f.returns, f.returnsText = true, true
			case strings.Contains(written, "FS") || strings.Contains(written, "Migration"):
				f.returns = true
			}
		}
	}
	ast.Walk(factWalk{read: r, f: f}, decl.Body)
	if len(decl.Body.List) == 1 {
		if _, ok := decl.Body.List[0].(*ast.ReturnStmt); !ok {
			return f
		}
		for _, kind := range siteKinds {
			if len(f.sites[kind]) > 0 {
				f.builder = kind
			}
		}
		f.startBuilder = f.starts != ""
	}
	return f
}

// receiverName is the name of a method's receiver type, its pointer and type arguments left out.
func receiverName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.StarExpr:
		return receiverName(expr.X)
	case *ast.IndexExpr:
		return receiverName(expr.X)
	case *ast.IndexListExpr:
		return receiverName(expr.X)
	case *ast.Ident:
		return expr.Name
	}
	return types.ExprString(expr)
}

// factWalk visits one function's body (or a declaration outside every function), keeping what
// the inventories judge in f. Its flags hold for the node it visits and those below: inText under
// a textReaders call, whose literals are no site; inConcat under a + concatenation, which is
// judged as a rename once, at its top; inMigration under a testdbcost.Migration call.
type factWalk struct {
	read                          fileReader
	f                             *funcFacts
	inText, inConcat, inMigration bool
	statementText                 bool
}

func (w factWalk) Visit(node ast.Node) ast.Visitor {
	switch node := node.(type) {
	case nil:
		return nil
	case *ast.BasicLit:
		if node.Kind != token.STRING || w.inText {
			break
		}
		text := literalText(node)
		for kind, opening := range siteOpenings {
			if opens(text, opening) {
				w.f.sites[kind] = append(w.f.sites[kind], w.line(node))
				if !w.statementText {
					w.f.keepStatementSite(node, kind)
				}
			}
		}
		if !w.inConcat && opens(text, alterOpening) && strings.Contains(text, "rename") {
			w.f.sites["rename"] = append(w.f.sites["rename"], w.line(node))
		}
	case *ast.BinaryExpr:
		if node.Op != token.ADD || w.inConcat {
			break
		}
		if !w.inText && concatenatedRename(node) {
			w.f.sites["rename"] = append(w.f.sites["rename"], w.line(node))
		}
		w.inConcat = true
	case *ast.CallExpr:
		return w.call(node)
	case *ast.CompositeLit:
		w.testPGRun(node)
	case *ast.Ident:
		if slices.Contains(postgresImages, node.Name) {
			w.f.starts = "starts a container of " + node.Name
		}
	case *ast.SelectorExpr:
		if x, ok := node.X.(*ast.Ident); ok && x.Name == "migrations" && node.Sel.Name == "All" {
			w.f.reads = append(w.f.reads, fmt.Sprintf("migrations.All at line %d", w.line(node)))
		}
	case *ast.RangeStmt:
		if over, ok := node.X.(*ast.Ident); ok {
			for _, each := range []ast.Expr{node.Key, node.Value} {
				if name, ok := each.(*ast.Ident); ok && name.Name != "_" {
					w.f.aliases[name.Name] = over.Name
				}
			}
		}
	case *ast.AssignStmt:
		if len(node.Lhs) == 1 && len(node.Rhs) == 1 {
			name, named := node.Lhs[0].(*ast.Ident)
			value, valued := node.Rhs[0].(*ast.Ident)
			if named && valued {
				w.f.aliases[name.Name] = value.Name
			}
		}
	}
	return w
}

// call keeps what a call says, and answers the walk of its function and arguments.
func (w factWalk) call(call *ast.CallExpr) ast.Visitor {
	w.inConcat = false
	name, qualifier := callee(call.Fun)
	if name == "" {
		return w
	}
	f := w.f
	if !w.inText && !w.statementText {
		f.keepStatementCall(call, name)
	}
	f.calls[name]++
	switch {
	case w.read.dbcost[qualifier] && name == "Start":
		if len(call.Args) >= 2 {
			if kind, ok := stringLiteral(call.Args[1]); ok {
				f.spans[kind]++
			}
		}
	case w.read.dbcost[qualifier] && name == "Migration":
		f.migrationSpan = true
		w.inMigration = true
	case name == "ServerReading":
		phase := ""
		if len(call.Args) >= 3 {
			phase, _ = stringLiteral(call.Args[2])
		}
		f.phases = append(f.phases, phase)
	case name == "apply" && qualifier != "":
		// The store's apply, called on a store: the Report point itself.
		f.applies = true
	case name == "All" && qualifier == "" && w.read.pkg == "migrations":
		// migrations.All, as the package's own tests call it.
		f.reads = append(f.reads, fmt.Sprintf("All at line %d", w.line(call)))
	}
	f.applies = f.applies || migrationAppliers[name]
	f.sends = f.sends || statementSenders[name]
	if name == "ReadFile" {
		// os.ReadFile(name), a ReadFile method (an embed.FS's) and fs.ReadFile(fsys, name).
		at := 0
		if qualifier == "fs" {
			at = 1
		}
		if at < len(call.Args) {
			names, idents := pathOf(call.Args[at])
			if names {
				f.reads = append(f.reads, fmt.Sprintf("a ReadFile of a migrations directory at line %d", w.line(call)))
				f.readsText = true
			}
			for ident := range idents {
				f.readIdents[ident] = w.line(call)
			}
		}
	}
	if name == "Exec" && len(call.Args) == 2 && !w.inMigration {
		if field, ok := call.Args[1].(*ast.SelectorExpr); ok && field.Sel.Name == "SQL" {
			f.untimedSQL = append(f.untimedSQL, w.line(call))
		}
	}
	if name == "Command" || name == "CommandContext" {
		w.program(call, name)
	}
	if textReaders[qualifier+"."+name] {
		w.inText = true
	}
	if statementSenders[name] && len(call.Args) > 2 {
		ast.Walk(w, call.Fun)
		for i, arg := range call.Args {
			child := w
			child.statementText = w.statementText || i >= 2
			ast.Walk(child, arg)
		}
		return nil
	}
	return w
}

// program reads the program an exec.Command or exec.CommandContext runs: postgres, by a literal
// path, a filepath.Join whose last element is a literal, or a variable whose name holds it, starts
// a server, as pg_ctl does with start and legion-testpg does with a command of testPGStarts;
// initdb prepares a data directory and starts none.
func (w factWalk) program(call *ast.CallExpr, name string) {
	args := call.Args
	if name == "CommandContext" && len(args) > 0 {
		args = args[1:]
	}
	if len(args) == 0 {
		return
	}
	program := strings.ToLower(programName(args[0]))
	literals := make([]string, 0, len(args)-1)
	for _, arg := range args[1:] {
		if text, ok := stringLiteral(arg); ok {
			literals = append(literals, text)
		}
	}
	switch {
	case strings.Contains(program, "testpg"):
		for _, text := range literals {
			if slices.Contains(testPGStarts, text) {
				w.f.starts = "runs legion-testpg " + text
			}
		}
	case strings.Contains(program, "postgres"):
		w.f.starts = "runs postgres"
	case strings.Contains(program, "pg_ctl") || strings.Contains(program, "pgctl"):
		if slices.Contains(literals, "start") {
			w.f.starts = "runs pg_ctl start"
		}
	case strings.Contains(program, "initdb"):
		w.f.initdb = true
	}
}

// programName is the name expr gives a program: a literal's base name, a variable's or a field's
// name, or the last element of a filepath.Join or path.Join where it is a literal.
func programName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if text, ok := stringLiteral(expr); ok {
			return path.Base(text)
		}
	case *ast.Ident:
		return expr.Name
	case *ast.SelectorExpr:
		return expr.Sel.Name
	case *ast.CallExpr:
		if name, _ := callee(expr.Fun); name == "Join" && len(expr.Args) > 0 {
			return programName(expr.Args[len(expr.Args)-1])
		}
	}
	return ""
}

// testPGRun reads a composite literal that names a run of legion-testpg that starts a server: a
// list whose first element is the script (the launcher's testPGProgram, or a literal naming
// legion-testpg) and a later one a command of testPGStarts, as a step list holds one; or a value
// of the launcher's run type (testPGRun) whose command field is such a command.
func (w factWalk) testPGRun(lit *ast.CompositeLit) {
	if len(lit.Elts) >= 2 && strings.Contains(strings.ToLower(programName(lit.Elts[0])), "testpg") {
		for _, elt := range lit.Elts[1:] {
			if text, ok := stringLiteral(elt); ok && slices.Contains(testPGStarts, text) {
				w.f.starts = "runs legion-testpg " + text
			}
		}
	}
	if lit.Type == nil || !strings.Contains(strings.ToLower(types.ExprString(lit.Type)), "testpg") {
		return
	}
	for _, elt := range lit.Elts {
		pair, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := pair.Key.(*ast.Ident); ok && key.Name == "command" {
			if text, ok := stringLiteral(pair.Value); ok && slices.Contains(testPGStarts, text) {
				w.f.starts = "runs legion-testpg " + text
			}
		}
	}
}

func (w factWalk) line(node ast.Node) int { return w.read.fileSet.Position(node.Pos()).Line }

// callee is the name a call calls by, and the name of the package or value it is selected from
// ("" for a plain name, or one selected from no name).
func callee(fun ast.Expr) (name, qualifier string) {
	switch fun := fun.(type) {
	case *ast.Ident:
		return fun.Name, ""
	case *ast.SelectorExpr:
		if x, ok := fun.X.(*ast.Ident); ok {
			return fun.Sel.Name, x.Name
		}
		return fun.Sel.Name, ""
	case *ast.IndexExpr:
		return callee(fun.X)
	case *ast.IndexListExpr:
		return callee(fun.X)
	}
	return "", ""
}

// importNames is each name file imports importPath under: the path's last element where the import
// names none, as it is for testdbcost, the name it gives otherwise, and "." for a dot import.
func importNames(file *ast.File, importPath string) map[string]bool {
	names := map[string]bool{}
	for _, spec := range file.Imports {
		if written, _ := strconv.Unquote(spec.Path.Value); written != importPath {
			continue
		}
		if spec.Name == nil {
			names[path.Base(importPath)] = true
		} else {
			names[spec.Name.Name] = true
		}
	}
	return names
}

// literalText is a string literal's text, lower-cased.
func literalText(lit *ast.BasicLit) string {
	text, err := strconv.Unquote(lit.Value)
	if err != nil {
		text = lit.Value
	}
	return strings.ToLower(text)
}

// stringLiteral is expr's text where it is a string literal.
func stringLiteral(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(lit.Value)
	return text, err == nil
}

// opens is whether text, lower-cased, begins with opening once its leading blanks are cut.
func opens(text, opening string) bool {
	return strings.HasPrefix(strings.TrimLeft(text, " \t\r\n"), opening)
}

// concatenatedRename is whether the concatenation expr is a rename: its first operand a literal
// that opens an alter of a database, and one of its literals naming rename.
func concatenatedRename(expr *ast.BinaryExpr) bool {
	operands := concatenated(expr, nil)
	first, ok := operands[0].(*ast.BasicLit)
	if !ok || first.Kind != token.STRING || !opens(literalText(first), alterOpening) {
		return false
	}
	for _, operand := range operands {
		if lit, ok := operand.(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.Contains(literalText(lit), "rename") {
			return true
		}
	}
	return false
}

// concatenated is the operands of the + concatenation expr, in order.
func concatenated(expr ast.Expr, operands []ast.Expr) []ast.Expr {
	switch e := expr.(type) {
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return concatenated(e.Y, concatenated(e.X, operands))
		}
	case *ast.ParenExpr:
		return concatenated(e.X, operands)
	}
	return append(operands, expr)
}

// pathOf reads a path a ReadFile is handed, or a constant's value: whether a literal of it names a
// migrations directory (an element "migrations" of a slash-separated literal, a filepath.Join's
// element or a + operand), and the names it refers to, which a constant of the package can make
// such a path.
func pathOf(expr ast.Expr) (names bool, idents map[string]bool) {
	idents = map[string]bool{}
	ast.Inspect(expr, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.BasicLit:
			if text, ok := stringLiteral(node); ok && slices.Contains(strings.Split(text, "/"), "migrations") {
				names = true
			}
		case *ast.Ident:
			idents[node.Name] = true
		case *ast.SelectorExpr:
			// A field, or a package's member (filepath.Join, os.Args), is no constant of this
			// package's.
			return false
		}
		return true
	})
	return names, idents
}

// byPlainName indexes a directory's functions by the name their callers call them by.
func byPlainName(facts []*funcFacts) map[string][]*funcFacts {
	index := map[string][]*funcFacts{}
	for _, f := range facts {
		index[f.plain] = append(index[f.plain], f)
	}
	return index
}

// closure is the functions of a directory for which holds is true, or which call one of the
// directory's functions for which it is: a helper's timing reaches each function that calls it.
func closure(facts []*funcFacts, holds func(*funcFacts) bool) map[*funcFacts]bool {
	index := byPlainName(facts)
	found := map[*funcFacts]bool{}
	for _, f := range facts {
		found[f] = holds(f)
	}
	for added := true; added; {
		added = false
		for _, f := range facts {
			if found[f] {
				continue
			}
			for name := range f.calls {
				if slices.ContainsFunc(index[name], func(g *funcFacts) bool { return g != f && found[g] }) {
					found[f] = true
					added = true
					break
				}
			}
		}
	}
	return found
}

// key is how a listing names f: its file relative to the walk's root and its name.
func (f *funcFacts) key() string { return f.relative + " " + f.name }

// at is how an offence names f: its path as walked, its line and its name.
func (f *funcFacts) at(line int) string { return fmt.Sprintf("%s:%d %s", f.file, line, f.name) }

// judgeSites holds each function of a directory to M2: for each kind, the sites it holds, its
// literals and its calls of the directory's builders of that kind, are no more than the spans
// of that kind it records. A function listed in databaseSitesExempt is the daemon's own code,
// which links no testdbcost; one of test code is refused the listing.
func (w *workWalk) judgeSites(facts []*funcFacts) {
	builders := map[string]string{}
	for _, f := range facts {
		if f.builder != "" {
			builders[f.plain] = f.builder
		}
	}
	for _, f := range facts {
		if f.builder != "" {
			continue
		}
		for _, kind := range siteKinds {
			lines := slices.Clone(f.sites[kind])
			built := 0
			for name, builderKind := range builders {
				if builderKind == kind {
					built += f.calls[name]
				}
			}
			n := len(lines) + built
			if n == 0 {
				continue
			}
			if _, ok := w.exempt.sites[f.key()]; ok {
				w.usedSites[f.key()] = true
				if f.testCode {
					w.inventory.unrecorded[kind] = append(w.inventory.unrecorded[kind], f.key()+
						": exempt as the daemon's own code, which links no testdbcost, but it is test code; record its spans and take it out of the exemptions")
				}
				continue
			}
			if f.spans[kind] >= n {
				continue
			}
			line := f.line
			if len(lines) > 0 {
				line = lines[0]
			}
			w.inventory.unrecorded[kind] = append(w.inventory.unrecorded[kind], fmt.Sprintf(
				"%s: %d %s site(s) (%d literal, %d built by a call of a builder) and %d testdbcost.Start span(s) of kind %q",
				f.at(line), n, kind, len(lines), built, f.spans[kind], kind))
		}
	}
}

// judgeMigrations holds a directory to M2c: an Exec of a migration's SQL outside the Report
// points runs in testdbcost.Migration, and each function of test code that reads shipped
// migration text times it, hands it to a runner that reports it, answers it to callers that are
// judged in turn, or is listed as reading it without running it.
func (w *workWalk) judgeMigrations(facts []*funcFacts, constants map[string]bool) {
	for _, f := range facts {
		if slices.Contains(w.exempt.reportPoints, f.relative) {
			continue
		}
		for _, line := range f.untimedSQL {
			w.inventory.untimedMigration = append(w.inventory.untimedMigration, f.at(line)+
				": runs a migration's SQL outside testdbcost.Migration, which times it as the migration it is")
		}
	}
	timed := closure(facts, func(f *funcFacts) bool { return f.migrationSpan })
	applies := closure(facts, func(f *funcFacts) bool { return f.applies })
	sends := closure(facts, func(f *funcFacts) bool { return f.sends })
	reads := map[*funcFacts][]string{}
	text := map[*funcFacts]bool{}
	for _, f := range facts {
		what := slices.Clone(f.reads)
		text[f] = f.readsText
		for ident, line := range f.readIdents {
			if constants[ident] || constants[f.aliases[ident]] {
				what = append(what, fmt.Sprintf("a ReadFile of %s, a migrations directory's path, at line %d", ident, line))
				text[f] = true
			}
		}
		if len(what) > 0 {
			reads[f] = what
		}
	}
	// A reader that sends no statement and answers a value hands what it read to its callers,
	// which read it in turn: a text where it answers one, the SQL of a migration it read from the
	// embedded set (admit's embeddedMigration) as much as a file's, which only an Exec of the
	// caller's own can run. A reader listed in migrationReadersExempt answers nothing a caller
	// could run (a name, a version, a way back its header's comment holds), which its listing
	// says, so its callers read nothing of it.
	index := byPlainName(facts)
	returner := map[*funcFacts]bool{}
	for added := true; added; {
		added = false
		for _, f := range facts {
			_, listed := w.exempt.migrations[f.key()]
			if reads[f] != nil && !listed && !returner[f] && !timed[f] && !applies[f] && !sends[f] && f.returns {
				returner[f] = true
				added = true
			}
		}
		for _, f := range facts {
			for name := range f.calls {
				for _, g := range index[name] {
					if g == f || !returner[g] {
						continue
					}
					if what := "what " + g.plain + " answers"; !slices.Contains(reads[f], what) {
						reads[f] = append(reads[f], what)
						added = true
					}
					if g.returnsText && !text[f] {
						text[f] = true
						added = true
					}
				}
			}
		}
	}
	for _, f := range facts {
		if reads[f] == nil || !f.testCode {
			continue
		}
		_, listed := w.exempt.migrations[f.key()]
		// A file's text runs only through an Exec of the test's own, which a runner the test also
		// calls does not time; a set of migrations can go to a runner that reports each.
		judged := timed[f] || returner[f] || (!text[f] && applies[f])
		switch {
		case judged && listed:
			w.inventory.untimedMigration = append(w.inventory.untimedMigration, f.key()+
				": listed as reading shipped migration text without running it, but it times or applies what it reads, or answers it; take it out of the listing")
			w.usedReaders[f.key()] = true
		case judged:
		case listed:
			w.usedReaders[f.key()] = true
		case text[f]:
			w.inventory.untimedMigration = append(w.inventory.untimedMigration, fmt.Sprintf(
				"%s: reads a shipped migration's text (%s) and runs none of it inside testdbcost.Migration",
				f.at(f.line), strings.Join(reads[f], ", ")))
		default:
			w.inventory.untimedMigration = append(w.inventory.untimedMigration, fmt.Sprintf(
				"%s: reads shipped migrations (%s) and neither runs them inside testdbcost.Migration nor hands them to a runner that reports each (the store's Migrate, migrate or apply)",
				f.at(f.line), strings.Join(reads[f], ", ")))
		}
	}
}

// judgeServers holds a directory to M2d: a function that starts a Postgres server, by its own
// call or by a call of a builder of the directory's that builds such a start (ensureRun), reads
// its counters twice, once after the start and once before the stop, unless it is listed in
// serverStartsExempt as starting no server a test measures; and one that runs initdb and starts
// no server is listed too.
func (w *workWalk) judgeServers(facts []*funcFacts) {
	builders := map[string]string{}
	for _, f := range facts {
		if f.startBuilder {
			builders[f.plain] = f.starts
		}
	}
	names := make([]string, 0, len(builders))
	for name := range builders {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, f := range facts {
		if f.startBuilder {
			continue
		}
		starts := f.starts
		for _, name := range names {
			if starts == "" && f.calls[name] > 0 {
				starts = builders[name] + " (" + name + ")"
			}
		}
		_, listed := w.exempt.servers[f.key()]
		if listed {
			w.usedServers[f.key()] = true
		}
		switch {
		case listed && len(f.phases) > 0:
			w.inventory.unreadServers = append(w.inventory.unreadServers, f.key()+
				": listed as starting no server a test measures, but it reads one; take it out of the listing")
		case listed && starts == "" && !f.initdb:
			w.inventory.unreadServers = append(w.inventory.unreadServers, f.key()+
				": listed as starting no server a test measures, but it starts none and runs no initdb any more; take it out of the listing")
		case listed:
		case starts != "":
			if len(f.phases) < 2 || !slices.Contains(f.phases, "before") || !slices.Contains(f.phases, "after") {
				w.inventory.unreadServers = append(w.inventory.unreadServers, fmt.Sprintf(
					"%s: %s and records %d ServerReading call(s) with phases %q; it reads the server's counters once after the start (\"before\") and once before the stop (\"after\")",
					f.at(f.line), starts, len(f.phases), f.phases))
			}
		case f.initdb:
			w.inventory.unreadServers = append(w.inventory.unreadServers, f.at(f.line)+
				": runs initdb and starts no server; list it among the functions that start no server a test measures, or read the server it starts")
		}
	}
}

// finish adds each listing no function used, and each Report point that reports nothing, then
// sorts every list.
func (w *workWalk) finish() {
	for key := range w.exempt.sites {
		if !w.usedSites[key] {
			for _, kind := range siteKinds {
				w.inventory.unrecorded[kind] = append(w.inventory.unrecorded[kind], key+": exempt, but it holds no database site any more; take it out of the exemptions")
			}
		}
	}
	for key := range w.exempt.migrations {
		if !w.usedReaders[key] {
			w.inventory.untimedMigration = append(w.inventory.untimedMigration, key+": listed as reading shipped migration text, but no such function reads it any more; take it out of the listing")
		}
	}
	for key := range w.exempt.servers {
		if !w.usedServers[key] {
			w.inventory.unreadServers = append(w.inventory.unreadServers, key+": listed as starting no server a test measures, but no such function is there any more; take it out of the listing")
		}
	}
	for _, point := range w.exempt.reportPoints {
		if !w.reported[point] {
			w.inventory.untimedMigration = append(w.inventory.untimedMigration, point+": a Report point, whose Exec of a migration's SQL needs no testdbcost.Migration, but it calls no reportMigration")
		}
	}
	for _, kind := range siteKinds {
		slices.Sort(w.inventory.unrecorded[kind])
	}
	slices.Sort(w.inventory.untimedMigration)
	slices.Sort(w.inventory.unreadServers)
}
