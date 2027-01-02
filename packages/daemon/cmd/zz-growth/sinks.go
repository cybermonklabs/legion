//go:build cgo

package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"iter"
	"maps"
	"path"
	"runtime"
	"runtime/metrics"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unique"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

// sinkMethods are the methods that send SQL to PostgreSQL: Exec, Query, QueryRow, Queue, Prepare
// and CopyFrom of pgx's Conn, Pool, Tx and Batch, ExecParams of pgconn's PgConn, and the Context
// forms of database/sql.
var sinkMethods = map[string]bool{
	"Exec": true, "Query": true, "QueryRow": true, "Queue": true, "Prepare": true, "CopyFrom": true,
	"ExecParams": true, "ExecContext": true, "QueryContext": true, "QueryRowContext": true, "PrepareContext": true,
}

// nonPostgresDrivers are the database/sql driver names that are not PostgreSQL's. A handle sql.Open
// gives for one of them by a constant name sends no SQL to PostgreSQL.
var nonPostgresDrivers = map[string]bool{
	"clickhouse": true, "chhttp": true, "mysql": true, "sqlite": true, "sqlite3": true, "sqlserver": true,
	"mssql": true, "azuresql": true, "godror": true, "oracle": true, "snowflake": true, "duckdb": true,
}

// handleMethods give a database/sql handle that runs SQL on the connection of the handle they are
// called on.
var handleMethods = map[string]bool{"Begin": true, "BeginTx": true, "Conn": true}

// sqlClients are the programs that send SQL to PostgreSQL. The check reads the commands of a psql
// run; a run of any other one sends SQL it does not read.
var sqlClients = map[string]bool{
	"psql": true, "pg_restore": true, "createdb": true, "dropdb": true, "createuser": true, "dropuser": true,
	"vacuumdb": true, "reindexdb": true, "clusterdb": true, "pgbench": true,
}

// commandWrappers are the programs that run a command their arguments give. A run of one sends SQL
// when a word of its arguments names one of sqlClients, or when an argument does not resolve.
var commandWrappers = map[string]bool{
	"sh": true, "bash": true, "dash": true, "zsh": true, "env": true, "sudo": true, "timeout": true, "nice": true,
	"xargs": true, "docker": true, "kubectl": true, "ssh": true, "gcloud": true,
}

// shells are the commandWrappers that run a script: the argument of -c, or a file.
var shells = map[string]bool{"sh": true, "bash": true, "dash": true, "zsh": true}

// readOnlyPackages are standard library packages whose functions give no value an argument reaches
// that the source does not already hold, and change nothing an argument points to: at most they
// reorder or copy a slice's elements. Context's WithValue keeps its value and Value gives back that
// same value, which the source already holds. Fmt's scanning functions and errors.As, which write
// through their arguments, are not among them.
var readOnlyPackages = map[string]bool{
	"bytes": true, "cmp": true, "context": true, "errors": true, "fmt": true, "log": true, "log/slog": true, "maps": true, "math": true,
	"path": true, "path/filepath": true, "slices": true, "sort": true, "strconv": true, "strings": true, "time": true,
	"unicode": true, "unicode/utf8": true,
}

func readOnlyCall(importPath, name string) bool {
	switch {
	case !readOnlyPackages[importPath]:
		return false
	case importPath == "fmt" && strings.Contains(name, "Scan"):
		return false
	case importPath == "errors" && name == "As":
		return false
	}
	return true
}

// modeledPgx are the versions of pgx whose Identifier.Sanitize sanitizeIdentifier computes: the
// check read each one's source, which quotes each part, doubles its double quotes, drops its NUL
// bytes and joins the parts with dots.
var modeledPgx = map[string]bool{"v5.13.0": true, "v5.14.1": true}

const pgxModule = "github.com/jackc/pgx/v5"

// quotedPlaceholder is the string literal the check judges for a value a function of quoteText's
// shape quotes; numberPlaceholders are the integers it judges for strconv's formatted integers.
const quotedPlaceholder = "'x'"

// escapedPlaceholder is the escape string literal the check judges for a value a function of
// escapeText's shape writes, which reads the same whatever standard_conforming_strings is.
const escapedPlaceholder = "E'x'"

var numberPlaceholders = []string{"0", "-1"}

// maxStrings bounds the strings one concatenation, Sprintf call or join gives; past it the check
// refuses. MaxText bounds the length of one string the check builds.
const (
	maxStrings = 4096
	maxText    = 1 << 16
)

// maxRounds bounds the rounds of the fixed point before the check stops following the values that
// still grow, which a value that takes more rounds than that to settle does.
const maxRounds = 30

// maxChain bounds the chain of strings, or of lists of strings, that a node takes round after round,
// each built from one it holds, as x = "a" + x builds them; at that length widen ends the chain. A
// node with up to maxChainScan such values finds the one a new value holds anywhere in it; past that,
// at its start or end, by length.
const (
	maxChain     = 4
	maxChainScan = 256
)

// maxBound bounds the calls whose results the check reads with each call's own arguments, one inside
// another; past it a result is the union over every call. MaxExpansions bounds the call sites
// an os/exec call's program is followed through.
const (
	maxBound      = 12
	maxExecDepth  = 8
	maxExpansions = 1024
)

// goProgram is the previous release's Go source, each package type-checked with the packages of
// the release's modules it imports. A package outside them, such as pgx or the standard library,
// does not resolve, so a name it declares has no type.
type goProgram struct {
	fileset  *token.FileSet
	packages []*goSourcePackage
	ofFile   map[*token.File]*goSourcePackage
}

type goSourcePackage struct {
	files []*ast.File
	info  *types.Info
	pkg   *types.Package
}

// loadGoProgram parses and type-checks the non-test Go files of sources.
func loadGoProgram(sources map[string]string, modules goModules) (*goProgram, error) {
	program := &goProgram{fileset: token.NewFileSet(), ofFile: map[*token.File]*goSourcePackage{}}
	type goSource struct {
		name  string
		files []*ast.File
	}
	packages := map[string]*goSource{}
	byDir := map[string][]string{}
	for _, filename := range slices.Sorted(maps.Keys(sources)) {
		if !strings.HasSuffix(filename, ".go") || strings.HasSuffix(filename, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(program.fileset, filename, sources[filename], parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("parse previous daemon source: %w", err)
		}
		dir := path.Dir(filename)
		key := path.Join(dir, file.Name.Name)
		if packages[key] == nil {
			packages[key] = &goSource{name: file.Name.Name}
			byDir[dir] = append(byDir[dir], key)
		}
		packages[key].files = append(packages[key].files, file)
	}
	checked := map[string]*types.Package{}
	built := map[string]*goSourcePackage{}
	var check func(key string) *types.Package
	importer := importerFunc(func(importPath string) (*types.Package, error) {
		dir, ok := modules.dirOf(importPath)
		if !ok {
			// A package outside the source has no types the check reads, but its name must be
			// the one its import declares, so that a selector such as pgx.Identifier names it.
			pkg := types.NewPackage(importPath, assumedName(importPath))
			pkg.MarkComplete()
			return pkg, nil
		}
		for _, key := range byDir[dir] {
			if packages[key].name == "main" {
				continue
			}
			if pkg := check(key); pkg != nil {
				return pkg, nil
			}
		}
		return nil, fmt.Errorf("the previous release's source has no package %s", importPath)
	})
	check = func(key string) *types.Package {
		if pkg, done := checked[key]; done {
			return pkg
		}
		checked[key] = nil // an import cycle finds no package
		info := &types.Info{
			Types:      map[ast.Expr]types.TypeAndValue{},
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
			Instances:  map[*ast.Ident]types.Instance{}, // the type arguments of each instantiation, for typeArguments
		}
		config := types.Config{Importer: importer, Error: func(error) {}}
		pkg, _ := config.Check(key, program.fileset, packages[key].files, info)
		checked[key] = pkg
		built[key] = &goSourcePackage{files: packages[key].files, info: info, pkg: pkg}
		return pkg
	}
	for _, key := range slices.Sorted(maps.Keys(packages)) {
		check(key)
		program.packages = append(program.packages, built[key])
		for _, file := range built[key].files {
			program.ofFile[program.fileset.File(file.Pos())] = built[key]
		}
	}
	return program, nil
}

// assumedName is the name a package outside the source declares, as Go's tools assume it from the
// import path: its last element, or the one before a major version element such as v5, without a
// go- prefix, up to its first character that cannot be in a Go name, as in yaml.v3.
func assumedName(importPath string) string {
	base := path.Base(importPath)
	if strings.HasPrefix(base, "v") {
		if _, err := strconv.Atoi(base[1:]); err == nil && path.Dir(importPath) != "." {
			base = path.Base(path.Dir(importPath))
		}
	}
	base = strings.TrimPrefix(base, "go-")
	if i := strings.IndexFunc(base, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	}); i >= 0 {
		base = base[:i]
	}
	return base
}

func (program *goProgram) infoAt(pos token.Pos) *types.Info {
	return program.ofFile[program.fileset.File(pos)].info
}

// packageAt is the package of the source file that holds pos.
func (program *goProgram) packageAt(pos token.Pos) *types.Package {
	return program.ofFile[program.fileset.File(pos)].pkg
}

func (program *goProgram) position(pos token.Pos) string {
	return program.fileset.Position(pos).String()
}

// originKind is what a value an expression can have is.
type originKind uint8

const (
	textOrigin     originKind = iota // a string, in text
	numberOrigin                     // an integer constant, in decimal in text
	functionOrigin                   // a function: node is its *ast.FuncDecl or *ast.FuncLit
	listOrigin                       // a composite literal's elements, or a call's arguments, from offset; loose when append built it
	openOrigin                       // a database/sql handle sql.Open gives for the driver in text, "" when the check cannot name it
	fsOrigin                         // a file system a //go:embed directive gives: text is its key in goFlow.embedFS
	globOrigin                       // the names fs.Glob gives: text is the file system's key, a NUL and the pattern
	fileOrigin                       // the text of the embedded file whose path is text
	baseOrigin                       // a path whose last element is text and whose directory the check cannot resolve
	programOrigin                    // the path of the running program, which os.Executable gives
	unknownOrigin                    // a value the check cannot resolve, for the reason in text
	outsideOrigin                    // a value an outside input gives: an environment variable, or a field a decoded message sets; text says which; loose when code the check cannot follow sets it, so that it can be any value the release holds
	seqOrigin                        // the keys or values of each list or map the argument of a call of maps.Keys, maps.Values or slices.Values gives, or the elements of each list slices.Concat joins, as text says: node is the call; loose for a list, in any order
	mixedOrigin                      // a string the release builds from its own text and outside inputs: text holds its parts as encodeParts writes them; loose when they come in any order and number
	callOrigin                       // a call a function value reaches, in the values valueCalls computes: node is the call; pos is the function's
)

// origin is one value an expression can have, with the place that gives it.
type origin struct {
	kind   originKind
	text   string
	pos    token.Pos
	node   ast.Node
	offset int
	loose  bool
}

// originSet holds each value once, by the handle unique gives it: a set holds 8 bytes for each
// value, and the values themselves once for the whole scan.
type originSet map[unique.Handle[origin]]struct{}

func one(o origin) originSet { return originSet{unique.Make(o): {}} }

// put adds a value to the set.
func (set originSet) put(o origin) { set[unique.Make(o)] = struct{}{} }

// has says whether the set holds a value.
func (set originSet) has(o origin) bool {
	_, ok := set[unique.Make(o)]
	return ok
}

// drop takes a value out of the set.
func (set originSet) drop(o origin) { delete(set, unique.Make(o)) }

// all gives the set's values, in no defined order.
func (set originSet) all() iter.Seq[origin] {
	return func(yield func(origin) bool) {
		for h := range set {
			if !yield(h.Value()) {
				return
			}
		}
	}
}

func unknownAt(why string, pos token.Pos) originSet {
	return one(origin{kind: unknownOrigin, text: why, pos: pos})
}

func textAt(text string, pos token.Pos) origin {
	return origin{kind: textOrigin, text: text, pos: pos}
}

func (set originSet) add(more originSet) {
	for h := range more {
		set[h] = struct{}{}
	}
}

func union(sets ...originSet) originSet {
	all := originSet{}
	for _, set := range sets {
		all.add(set)
	}
	return all
}

func (set originSet) sorted() []origin {
	sorted := make([]origin, 0, len(set))
	for h := range set {
		sorted = append(sorted, h.Value())
	}
	slices.SortFunc(sorted, func(a, b origin) int {
		if a.pos != b.pos {
			return int(a.pos) - int(b.pos)
		}
		if a.kind != b.kind {
			return int(a.kind) - int(b.kind)
		}
		if a.offset != b.offset {
			return a.offset - b.offset
		}
		if a.loose != b.loose {
			if a.loose {
				return 1
			}
			return -1
		}
		return strings.Compare(a.text, b.text)
	})
	return sorted
}

// flowEnv binds variables to the values a caller gives them: the parameters of a function whose
// result the check reads for one call, with that function's local variables as the check reads
// them under the binding. A local variable bound to nil is one the check is reading.
type flowEnv = map[*types.Var]originSet

// boundScope keys the function a flowEnv binds the parameters of, as a functionOrigin.
var boundScope = types.NewVar(token.NoPos, nil, "", nil)

func withVar(env flowEnv, v *types.Var, values originSet) flowEnv {
	bound := maps.Clone(env)
	if bound == nil {
		bound = flowEnv{}
	}
	bound[v] = values
	return bound
}

// assignKind is how an assignment gives a variable or field its value.
type assignKind uint8

const (
	assignValue   assignKind = iota // expr is the value
	assignResult                    // the value is result index of the call expr
	assignElement                   // the value is an element of expr, which a range reads
	assignKey                       // the value is a key of expr, which a range reads
	assignZero                      // the value is the empty string, a string variable's zero value
	assignUnknown                   // the check cannot resolve the value, for the reason why
	assignOutside                   // an outside input gives the value, which why names
)

type flowAssignment struct {
	how   assignKind
	expr  ast.Expr
	index int
	pos   token.Pos
	why   string
	// literal marks a field's value a struct literal gives; addressed marks the store that takes
	// the variable's or field's address; typ is the type whose zero value assignZero gives.
	literal   bool
	addressed bool
	typ       types.Type
	// bound marks a value a call that binds a command-line flag gives; soft marks the unknown an
	// element store gives the variable that holds the list or map, which a read of the list's
	// elements passes over, since storedValues gives what such a store writes.
	bound bool
	soft  bool
}

// flowStep is one assignment to a builder: a local string variable that an assignment gives a value
// built from its own. Add marks x += expr; self marks a value that reads the variable. Path is the
// nodes that hold the statement, outermost first, ending with it.
type flowStep struct {
	a    flowAssignment
	add  bool
	self bool
	node ast.Node
	path []ast.Node
}

// flowParam is a parameter: the function that declares it and its index, -1 for a receiver.
type flowParam struct {
	fn       ast.Node
	index    int
	variadic bool
}

// argItem is an argument of an os/exec run; spread marks a list whose elements from offset from
// are the arguments.
type argItem struct {
	expr   ast.Expr
	spread bool
	from   int
}

// sinkCall is a call that sends SQL to PostgreSQL: its SQL arguments, the table identifier of a
// CopyFrom, and the handle it is called on. An exec sink is a command os/exec runs, by a call of
// Command or CommandContext or by an exec.Cmd literal: items are its program and arguments, and fn
// the function that holds it. Values and exempt are what the check finds: the SQL the call can send,
// and why it sends none to PostgreSQL. Psql says whether the command can run an SQL client.
type sinkCall struct {
	call   *ast.CallExpr
	node   ast.Node
	pos    token.Pos
	kind   string
	sql    []ast.Expr
	table  ast.Expr
	handle ast.Expr
	exec   bool
	items  []argItem
	fn     ast.Node

	values originSet
	exempt string
	psql   bool
	// reads is the nodes the sink's last reading read, which the walk from it to frozen nodes
	// starts from.
	reads map[flowNode]int
}

type flowNode struct {
	what  uint8
	key   any
	index int
	pos   token.Pos
}

const (
	nodeVariable uint8 = iota
	nodeParam
	nodeResult
	nodeResults
	nodeUse
	nodeWritten
	nodeAppended
	nodeItem
	nodeRoom
	nodeStored
	nodeValueCalls
	nodeEscapedFuncs
	nodeMembers
)

// goScope is what the scan reads beside the Go files: each file a //go:embed directive can name,
// by its path, and the first file of the source that names standard_conforming_strings, which can
// turn it off and change how PostgreSQL reads a quoted string.
type goScope struct {
	data       map[string]string
	conforming string
}

// goFlow follows the values that reach each call that sends SQL to PostgreSQL in the previous
// release's Go source, back through variables, fields, parameters and results to the constants
// that give them. A parameter's values are the arguments of every call of its function in the
// source, so a function that hands its parameter to such a call, or to another function that
// does, is a wrapper the check derives, to a fixed point, and never lists. A call's result is read
// with that call's own arguments. Each value it cannot follow is an unknown origin with its place
// and reason.
type goFlow struct {
	program *goProgram
	modules goModules
	scope   goScope

	assigns    map[*types.Var][]flowAssignment
	params     map[*types.Var]flowParam
	decls      map[*types.Func]*ast.FuncDecl
	declared   map[*ast.FuncDecl]*types.Func
	signature  map[ast.Node]*types.Signature
	callers    map[*types.Func][]*ast.CallExpr
	byName     map[string][]*ast.CallExpr
	asValue    map[*types.Func]token.Pos
	called     map[*ast.Ident]bool
	litCalls   map[*ast.FuncLit][]*ast.CallExpr
	litVars    map[*ast.FuncLit]*types.Var
	varCalls   map[*types.Var][]*ast.CallExpr
	escapes    map[*types.Var]bool
	returns    map[ast.Node][]*ast.ReturnStmt
	enclosing  map[*ast.CallExpr]ast.Node
	consts     map[*types.Const]token.Pos
	constExprs map[*types.Const]ast.Expr
	typeExprs  map[*types.Var]ast.Expr
	owners     map[*types.Var]*types.TypeName
	outside    map[*types.TypeName]token.Pos
	opens      bool

	builders map[*types.Var]bool
	steps    map[*types.Var][]*flowStep
	points   map[ast.Node][]ast.Node
	declPath map[*types.Var][]ast.Node

	fsVars     map[*types.Var]string
	fileVars   map[*types.Var]string
	embedFS    map[string]map[string]bool
	fsDir      map[string]string
	resultVars map[ast.Node]*types.Var
	cmdChanged map[*types.Var]token.Pos
	// flagTargets are the address expressions a call that binds a command-line flag takes.
	flagTargets map[*ast.UnaryExpr]bool

	sinks []*sinkCall

	memo     map[flowNode]originSet
	round    map[flowNode]bool
	growing  map[flowNode]bool
	frozen   map[flowNode]bool
	grew     bool
	depth    int
	wrappers map[ast.Node]bool
	// number is the round settle runs. Clock counts each time a node's values grow, and grownAt
	// holds the clock of the last time each node's values grew. Computes holds how each node is
	// computed, and reads the nodes its last computation read, each with the clock at which it read
	// it: a node none of whose reads grew since keeps its values without being computed again.
	// Reading holds the reads of each computation that runs now.
	number   int
	clock    int
	grownAt  map[flowNode]int
	computes map[flowNode]func() originSet
	reads    map[flowNode]flowReads
	reading  []map[flowNode]int
	// bound holds the results of calls read with their parameters bound, by boundKey, with the
	// nodes each read; ids numbers the origins those keys name.
	bound map[string]boundRead
	ids   map[origin]int
	// targets is each node a call read to find which functions a function value it calls can
	// be; bounded is what the walk from each sink to the nodes settle stopped found.
	targets map[flowNode]struct{}
	bounded string
	// chains holds, for each node, what widen knows of the strings and lists of strings it holds.
	chains map[flowNode]*chainState
	// decoded is each struct type whose fields a message that a decoding call reads can set, at
	// that call; decodes is each Decode call the walk found, whose receiver it tells afterwards;
	// stdin is each os/exec command variable whose standard input the source sets.
	decoded map[*types.TypeName]token.Pos
	decodes []pendingCall
	stdin   map[*types.Var]token.Pos

	// selves keys, in a flowEnv, each builder's value before the step that reads it. Writes,
	// escaping, the zero values and the rest are what writes.go records.
	selves          map[*types.Var]*types.Var
	writes          []listWrite
	escaping        []ast.Expr
	dynamicCalls    []*ast.CallExpr
	outsideArgs     []ast.Expr
	converted       []ast.Expr
	fieldFuncs      []ast.Expr
	fieldCalls      []fieldCall
	writtenAt       map[ast.Node]token.Pos
	writtenSize     int
	otherNodes      map[ast.Node]bool
	otherSize       int
	storedBy        map[origin][]int
	storedSize      int
	empties         map[token.Pos]*ast.CompositeLit
	zeroTypes       []typedAt
	zeroFields      map[*types.Var]token.Pos
	typeArgs        map[*types.TypeParam][]types.Type
	paramAlias      map[*types.TypeParam]*types.TypeParam
	pendingReach    []pendingReach
	convertedFields map[*types.Var]token.Pos

	// jumps holds each function with a goto. ListAppends is each append step v = append(v, ...)
	// of a builder of a list of strings, listBuilders those builders, and appendCalls every append;
	// appended is what appendedInto finds. Makes and fillStores are what filled reads. Ordered.go
	// records them.
	jumps        map[ast.Node]bool
	listAppends  map[*ast.CallExpr]*types.Var
	listBuilders map[*types.Var]bool
	appendCalls  []*ast.CallExpr
	appended     map[token.Pos][]*ast.CallExpr
	appendedSize int
	makes        map[*ast.CallExpr]makeAt
	fillStores   map[*types.Var][]fillAt
}

// pendingCall is a call whose meaning the walk can tell only once it has read the whole source.
type pendingCall struct {
	info *types.Info
	call *ast.CallExpr
}

// flowReads is the nodes one computation read, each with the clock at which it read the node.
type flowReads struct {
	nodes map[flowNode]int
}

// boundRead is what a function returns for one binding of its parameters, and what reading it read.
type boundRead struct {
	values originSet
	reads  flowReads
}

// scanGoSQL finds each call in the Go source that sends SQL to PostgreSQL and follows the values
// of its SQL to a fixed point.
func scanGoSQL(sources map[string]string, modules goModules, scope goScope) (*goFlow, error) {
	program, err := loadGoProgram(sources, modules)
	if err != nil {
		return nil, err
	}
	flow := &goFlow{
		program:     program,
		modules:     modules,
		scope:       scope,
		assigns:     map[*types.Var][]flowAssignment{},
		params:      map[*types.Var]flowParam{},
		decls:       map[*types.Func]*ast.FuncDecl{},
		declared:    map[*ast.FuncDecl]*types.Func{},
		signature:   map[ast.Node]*types.Signature{},
		callers:     map[*types.Func][]*ast.CallExpr{},
		byName:      map[string][]*ast.CallExpr{},
		asValue:     map[*types.Func]token.Pos{},
		called:      map[*ast.Ident]bool{},
		litCalls:    map[*ast.FuncLit][]*ast.CallExpr{},
		litVars:     map[*ast.FuncLit]*types.Var{},
		varCalls:    map[*types.Var][]*ast.CallExpr{},
		escapes:     map[*types.Var]bool{},
		returns:     map[ast.Node][]*ast.ReturnStmt{},
		enclosing:   map[*ast.CallExpr]ast.Node{},
		consts:      map[*types.Const]token.Pos{},
		constExprs:  map[*types.Const]ast.Expr{},
		typeExprs:   map[*types.Var]ast.Expr{},
		owners:      map[*types.Var]*types.TypeName{},
		outside:     map[*types.TypeName]token.Pos{},
		builders:    map[*types.Var]bool{},
		steps:       map[*types.Var][]*flowStep{},
		points:      map[ast.Node][]ast.Node{},
		declPath:    map[*types.Var][]ast.Node{},
		fsVars:      map[*types.Var]string{},
		fileVars:    map[*types.Var]string{},
		embedFS:     map[string]map[string]bool{},
		fsDir:       map[string]string{},
		resultVars:  map[ast.Node]*types.Var{},
		cmdChanged:  map[*types.Var]token.Pos{},
		flagTargets: map[*ast.UnaryExpr]bool{},
		memo:        map[flowNode]originSet{},
		frozen:      map[flowNode]bool{},
		wrappers:    map[ast.Node]bool{},
		computes:    map[flowNode]func() originSet{},
		grownAt:     map[flowNode]int{},
		reads:       map[flowNode]flowReads{},
		bound:       map[string]boundRead{},
		ids:         map[origin]int{},
		targets:     map[flowNode]struct{}{},
		chains:      map[flowNode]*chainState{},
		decoded:     map[*types.TypeName]token.Pos{},
		stdin:       map[*types.Var]token.Pos{},

		selves:          map[*types.Var]*types.Var{},
		writtenAt:       map[ast.Node]token.Pos{},
		empties:         map[token.Pos]*ast.CompositeLit{},
		zeroFields:      map[*types.Var]token.Pos{},
		typeArgs:        map[*types.TypeParam][]types.Type{},
		paramAlias:      map[*types.TypeParam]*types.TypeParam{},
		convertedFields: map[*types.Var]token.Pos{},

		jumps:        map[ast.Node]bool{},
		listAppends:  map[*ast.CallExpr]*types.Var{},
		listBuilders: map[*types.Var]bool{},
		appended:     map[token.Pos][]*ast.CallExpr{},
		makes:        map[*ast.CallExpr]makeAt{},
		fillStores:   map[*types.Var][]fillAt{},
	}
	flow.walk(flow.index)
	flow.settleListBuilders()
	flow.settleFills()
	if len(flow.builders) > 0 {
		flow.walk(flow.indexBuilder)
	}
	for _, pending := range flow.decodes {
		marks := flow.outside
		if flow.isDecoder(pending.info, ast.Unparen(pending.call.Fun).(*ast.SelectorExpr).X, 0) {
			marks = flow.decoded
		}
		flow.passedOutside(pending.info, pending.call, nil, marks)
	}
	flow.settleEffects()
	flow.settle()
	return flow, nil
}

// walk visits each node of the source with the nodes that hold it, outermost first, ending with it.
func (flow *goFlow) walk(visit func(info *types.Info, node ast.Node, stack []ast.Node)) {
	for _, pkg := range flow.program.packages {
		for _, file := range pkg.files {
			var stack []ast.Node
			ast.Inspect(file, func(node ast.Node) bool {
				if node == nil {
					stack = stack[:len(stack)-1]
					return true
				}
				stack = append(stack, node)
				visit(pkg.info, node, stack)
				return true
			})
		}
	}
}

// read reads the SQL each call can send, strictly: a string that does not parse whole is split
// at each semicolon, and a piece that does not parse is a statement the check cannot parse. An
// embedded file a call sends is read at its path, as the migration it is, if it is one. A value
// the check cannot resolve is a write the check cannot read, at its place.
func (flow *goFlow) read(reader *sqlReader) error {
	found := false
	for _, sink := range flow.sinks {
		found = found || !sink.exec || sink.psql
	}
	if !found {
		return errors.New("found no call that sends SQL to PostgreSQL in the previous release's Go source")
	}
	reader.use.Bounded = flow.bounded
	type seenKey struct {
		o    origin
		exec bool
	}
	seen := map[seenKey]bool{}
	listed := map[string]bool{}
	parsed := map[string][]*pgquery.Node{}
	statementsOf := func(text string) []*pgquery.Node {
		statements, done := parsed[text]
		if !done {
			statements = goStatements(text)
			parsed[text] = statements
		}
		return statements
	}
	for _, sink := range flow.sinks {
		if sink.exempt != "" {
			continue
		}
		for _, o := range sink.values.sorted() {
			if seen[seenKey{o, sink.exec}] {
				continue
			}
			seen[seenKey{o, sink.exec}] = true
			at := flow.program.position(o.pos)
			switch o.kind {
			case textOrigin:
				for _, statement := range statementsOf(o.text) {
					reader.read(statement, at)
				}
			case fileOrigin:
				reader.migration = migrationOf(flow.modules.root, o.text)
				for _, statement := range statementsOf(flow.scope.data[o.text]) {
					reader.read(statement, o.text)
				}
				reader.migration = migrationFile{}
			case unknownOrigin:
				reader.unknown(o.text, at)
			case outsideOrigin:
				// A part of a command an outside input gives is outside the check; SQL a call
				// sends to PostgreSQL itself is not.
				if !sink.exec {
					reader.unknown(o.text, at)
					continue
				}
				if line := o.text + " at " + at; !listed[line] {
					listed[line] = true
					reader.use.Outside = append(reader.use.Outside, line)
				}
			case mixedOrigin:
				// SQL built around an outside input is SQL the check cannot read.
				for _, u := range unmixed(o).sorted() {
					reader.unknown(u.text, flow.program.position(u.pos))
				}
			default:
				reader.unknown("a value that is no string", at)
			}
		}
	}
	return nil
}

// goStatements splits a string a Go call sends to PostgreSQL into its statements, nil for one the
// check cannot parse. A string that does not parse whole is split at each semicolon and each piece
// parsed alone. Unlike an embedded file's text, no piece is prose and no line is a psql
// meta-command: PostgreSQL parses each piece the call sends.
func goStatements(text string) []*pgquery.Node {
	if parsed, err := pgquery.Parse(text); err == nil {
		return parsedStatements(parsed)
	}
	var statements []*pgquery.Node
	for _, piece := range splitStatements(text) {
		if parsed, err := pgquery.Parse(piece); err == nil {
			statements = append(statements, parsedStatements(parsed)...)
		} else {
			statements = append(statements, nil)
		}
	}
	return statements
}

func enclosingFunc(stack []ast.Node) ast.Node {
	for i := len(stack) - 2; i >= 0; i-- {
		switch stack[i].(type) {
		case *ast.FuncDecl, *ast.FuncLit:
			return stack[i]
		}
	}
	return nil
}

func packageName(info *types.Info, expr ast.Expr) *types.PkgName {
	ident, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok {
		return nil
	}
	name, _ := info.Uses[ident].(*types.PkgName)
	return name
}

func isInterfaceMethod(fn *types.Func) bool {
	signature, ok := fn.Type().(*types.Signature)
	return ok && signature.Recv() != nil && types.IsInterface(signature.Recv().Type())
}

func isString(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

func isStringTyped(info *types.Info, expr ast.Expr) bool {
	typed, ok := info.Types[expr]
	return ok && typed.Type != nil && isString(typed.Type)
}

// index records what one node of the source tells the flow.
func (flow *goFlow) index(info *types.Info, node ast.Node, stack []ast.Node) {
	flow.effects(info, node, stack)
	if call, ok := flow.builtinCall(node, "append"); ok && len(call.Args) > 0 {
		flow.appendCalls = append(flow.appendCalls, call)
	}
	switch n := node.(type) {
	case *ast.FuncDecl:
		if fn, ok := info.Defs[n.Name].(*types.Func); ok {
			flow.decls[fn] = n
			flow.declared[n] = fn
			flow.signature[n], _ = fn.Type().(*types.Signature)
		}
		flow.addParams(info, n, n.Recv, -1)
		flow.addParams(info, n, n.Type.Params, 0)
		flow.addTypes(info, n.Type.Results)
	case *ast.FuncLit:
		flow.signature[n], _ = info.Types[n].Type.(*types.Signature)
		flow.addParams(info, n, n.Type.Params, 0)
		flow.addTypes(info, n.Type.Results)
	case *ast.ReturnStmt:
		if fn := enclosingFunc(stack); fn != nil {
			flow.returns[fn] = append(flow.returns[fn], n)
		}
	case *ast.AssignStmt:
		flow.assign(info, n)
		flow.listAppend(info, n, stack)
		flow.listFill(info, n, stack)
	case *ast.BranchStmt:
		if n.Tok == token.GOTO {
			flow.jumps[enclosingFunc(stack)] = true
		}
	case *ast.ValueSpec:
		flow.valueSpec(info, n)
	case *ast.RangeStmt:
		if n.Key != nil {
			flow.store(info, n.Key, flowAssignment{how: assignKey, expr: n.X, pos: n.X.Pos()})
		}
		if n.Value != nil {
			flow.store(info, n.Value, flowAssignment{how: assignElement, expr: n.X, pos: n.X.Pos()})
		}
	case *ast.UnaryExpr:
		if n.Op == token.AND && !flow.flagTargets[n] {
			flow.addressOf(info, n.X, n.Pos())
		}
	case *ast.CompositeLit:
		flow.structStores(info, n)
		flow.commandLiteral(info, n, stack)
	case *ast.GenDecl:
		if len(stack) >= 2 {
			if _, top := stack[len(stack)-2].(*ast.File); top && n.Tok == token.VAR {
				flow.embeds(info, n)
			}
		}
	case *ast.TypeSpec:
		if name, ok := info.Defs[n.Name].(*types.TypeName); ok {
			if fields, ok := name.Type().Underlying().(*types.Struct); ok {
				for field := range fields.Fields() {
					flow.owners[field.Origin()] = name
				}
			}
		}
		if fields, ok := n.Type.(*ast.StructType); ok {
			flow.addTypes(info, fields.Fields)
		}
	case *ast.CallExpr:
		flow.call(info, n, stack)
	case *ast.Ident:
		if flow.called[n] {
			return
		}
		switch obj := info.Uses[n].(type) {
		case *types.Func:
			fn := obj.Origin()
			if _, seen := flow.asValue[fn]; !seen {
				flow.asValue[fn] = n.Pos()
			}
		case *types.Var:
			if _, ok := obj.Type().Underlying().(*types.Signature); ok {
				flow.escapes[obj.Origin()] = true
			}
		}
	}
}

func packageLevel(v *types.Var) bool {
	return v.Pkg() != nil && v.Parent() == v.Pkg().Scope()
}

// localString gives the local string variable expr names, nil for any other expression.
func localString(info *types.Info, expr ast.Expr) *types.Var {
	if v := localVar(info, expr); v != nil && isString(v.Type()) {
		return v
	}
	return nil
}

// localVar gives the local variable expr names, nil for any other expression.
func localVar(info *types.Info, expr ast.Expr) *types.Var {
	ident, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok || ident.Name == "_" {
		return nil
	}
	obj := info.Defs[ident]
	if obj == nil {
		obj = info.Uses[ident]
	}
	v, ok := obj.(*types.Var)
	if !ok || v.IsField() || v.Parent() == nil || packageLevel(v) {
		return nil
	}
	return v.Origin()
}

// reads says whether expr reads the variable v.
func reads(info *types.Info, expr ast.Node, v *types.Var) bool {
	found := false
	ast.Inspect(expr, func(node ast.Node) bool {
		if ident, ok := node.(*ast.Ident); ok {
			if used, ok := info.Uses[ident].(*types.Var); ok && used.Origin() == v {
				found = true
			}
		}
		return !found
	})
	return found
}

// copies says whether call copies the list expr is: the spread last argument of append, after its
// first, or the one argument of slices.Clone.
func copies(info *types.Info, call *ast.CallExpr, expr ast.Node) bool {
	n := len(call.Args)
	if n == 0 || call.Args[n-1] != expr {
		return false
	}
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		_, builtin := info.Uses[fun].(*types.Builtin)
		return builtin && fun.Name == "append" && n >= 2 && call.Ellipsis.IsValid()
	case *ast.SelectorExpr:
		pkg := packageName(info, fun.X)
		return pkg != nil && pkg.Imported().Path() == "slices" && fun.Sel.Name == "Clone" && n == 1
	}
	return false
}

// embeds records the variables a //go:embed directive gives: a string or byte slice the text of
// its one file, and a file system the files its patterns match.
func (flow *goFlow) embeds(info *types.Info, decl *ast.GenDecl) {
	for _, spec := range decl.Specs {
		value, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		doc := value.Doc
		if doc == nil && len(decl.Specs) == 1 && !decl.Lparen.IsValid() {
			doc = decl.Doc
		}
		if doc == nil {
			continue
		}
		var patterns []string
		for _, comment := range doc.List {
			if found := goEmbed.FindStringSubmatch(comment.Text); found != nil {
				patterns = append(patterns, embedPatterns(found[1])...)
			}
		}
		if len(patterns) == 0 {
			continue
		}
		dir := path.Dir(flow.program.fileset.Position(decl.Pos()).Filename)
		files := map[string]bool{}
		for _, pattern := range patterns {
			for _, name := range embeddedBy(flow.scope.data, dir, pattern) {
				files[name] = true
			}
		}
		for _, name := range value.Names {
			v, ok := info.Defs[name].(*types.Var)
			if !ok {
				continue
			}
			slice, bytes := v.Type().Underlying().(*types.Slice)
			if isString(v.Type()) || (bytes && types.Identical(slice.Elem(), types.Typ[types.Byte])) {
				if len(files) == 1 {
					for file := range files {
						flow.fileVars[v.Origin()] = file
					}
				}
				continue
			}
			key := flow.program.position(name.Pos())
			flow.fsVars[v.Origin()], flow.embedFS[key], flow.fsDir[key] = key, files, dir
		}
	}
}

// commandLiteral records an exec.Cmd literal as a command os/exec runs: its Path field is the
// program, and its Args field the arguments after the first, which names the program.
func (flow *goFlow) commandLiteral(info *types.Info, lit *ast.CompositeLit, stack []ast.Node) {
	selector, ok := lit.Type.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Cmd" {
		return
	}
	if pkg := packageName(info, selector.X); pkg == nil || pkg.Imported().Path() != "os/exec" {
		return
	}
	sink := &sinkCall{node: lit, pos: lit.Pos(), kind: "an exec.Cmd literal", exec: true, fn: enclosingFunc(stack)}
	var program, args ast.Expr
	for _, element := range lit.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := pair.Key.(*ast.Ident); ok {
			switch key.Name {
			case "Path":
				program = pair.Value
			case "Args":
				args = pair.Value
			}
		}
	}
	if program == nil {
		program = lit
	}
	sink.items = []argItem{{expr: program}}
	if args != nil {
		sink.items = append(sink.items, argItem{expr: args, spread: true, from: 1})
	}
	flow.sinks = append(flow.sinks, sink)
}

func (flow *goFlow) addParams(info *types.Info, fn ast.Node, fields *ast.FieldList, start int) {
	if fields == nil {
		return
	}
	index := start
	for _, field := range fields.List {
		_, variadic := field.Type.(*ast.Ellipsis)
		if len(field.Names) == 0 {
			index++
			continue
		}
		for _, name := range field.Names {
			if v, ok := info.Defs[name].(*types.Var); ok {
				flow.params[v] = flowParam{fn: fn, index: index, variadic: variadic}
				flow.typeExprs[v] = field.Type
			}
			if start >= 0 {
				index++
			}
		}
	}
}

func (flow *goFlow) addTypes(info *types.Info, fields *ast.FieldList) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		for _, name := range field.Names {
			if v, ok := info.Defs[name].(*types.Var); ok {
				flow.typeExprs[v] = field.Type
			}
		}
	}
}

func (flow *goFlow) assign(info *types.Info, n *ast.AssignStmt) {
	switch n.Tok {
	case token.DEFINE, token.ASSIGN:
		if len(n.Lhs) == len(n.Rhs) {
			for i, lhs := range n.Lhs {
				flow.store(info, lhs, flowAssignment{how: assignValue, expr: n.Rhs[i], pos: n.Rhs[i].Pos()})
				if v := localString(info, lhs); v != nil && reads(info, n.Rhs[i], v) {
					flow.builders[v] = true
				}
				flow.resultVar(info, lhs, n.Rhs[i])
				if lit, ok := ast.Unparen(n.Rhs[i]).(*ast.FuncLit); ok {
					if ident, ok := ast.Unparen(lhs).(*ast.Ident); ok && n.Tok == token.DEFINE {
						if v, ok := info.Defs[ident].(*types.Var); ok {
							flow.litVars[lit] = v.Origin()
						}
					}
				}
			}
			return
		}
		if len(n.Rhs) != 1 {
			return
		}
		rhs := ast.Unparen(n.Rhs[0])
		for i, lhs := range n.Lhs {
			if v := localString(info, lhs); v != nil && reads(info, rhs, v) {
				flow.builders[v] = true
			}
			if call, ok := rhs.(*ast.CallExpr); ok {
				flow.store(info, lhs, flowAssignment{how: assignResult, expr: call, index: i, pos: call.Pos()})
				if i == 0 {
					flow.resultVar(info, lhs, call)
				}
			} else if i == 0 {
				flow.store(info, lhs, flowAssignment{how: assignValue, expr: rhs, pos: rhs.Pos()})
			}
		}
	case token.ADD_ASSIGN:
		if v := localString(info, n.Lhs[0]); v != nil && len(n.Lhs) == 1 {
			flow.builders[v] = true
			return
		}
		flow.store(info, n.Lhs[0], flowAssignment{how: assignUnknown, why: "a string appended in place", pos: n.Pos()})
	default:
		for _, lhs := range n.Lhs {
			flow.store(info, lhs, flowAssignment{how: assignUnknown, why: "a value changed in place", pos: n.Pos()})
		}
	}
}

// resultVar records the variable a call's result, or a composite literal, is assigned to.
func (flow *goFlow) resultVar(info *types.Info, lhs, rhs ast.Expr) {
	ident, ok := ast.Unparen(lhs).(*ast.Ident)
	if !ok {
		return
	}
	obj := info.Defs[ident]
	if obj == nil {
		obj = info.Uses[ident]
	}
	v, ok := obj.(*types.Var)
	if !ok {
		return
	}
	rhs = ast.Unparen(rhs)
	if unary, ok := rhs.(*ast.UnaryExpr); ok && unary.Op == token.AND {
		rhs = ast.Unparen(unary.X)
	}
	switch rhs.(type) {
	case *ast.CallExpr, *ast.CompositeLit:
		flow.resultVars[rhs] = v.Origin()
	}
}

func (flow *goFlow) valueSpec(info *types.Info, n *ast.ValueSpec) {
	for i, name := range n.Names {
		switch obj := info.Defs[name].(type) {
		case *types.Const:
			pos := name.Pos()
			if i < len(n.Values) {
				pos = n.Values[i].Pos()
				flow.constExprs[obj] = n.Values[i]
			}
			flow.consts[obj] = pos
		case *types.Var:
			v := obj.Origin()
			if n.Type != nil {
				flow.typeExprs[v] = n.Type
			}
			switch {
			case len(n.Values) == len(n.Names):
				flow.assigns[v] = append(flow.assigns[v], flowAssignment{how: assignValue, expr: n.Values[i], pos: n.Values[i].Pos()})
				flow.resultVar(info, name, n.Values[i])
				if lit, ok := ast.Unparen(n.Values[i]).(*ast.FuncLit); ok {
					flow.litVars[lit] = v
				}
			case len(n.Values) == 1:
				if call, ok := ast.Unparen(n.Values[0]).(*ast.CallExpr); ok {
					flow.assigns[v] = append(flow.assigns[v], flowAssignment{how: assignResult, expr: call, index: i, pos: call.Pos()})
				} else if i == 0 {
					flow.assigns[v] = append(flow.assigns[v], flowAssignment{how: assignValue, expr: n.Values[0], pos: n.Values[0].Pos()})
				}
			case len(n.Values) == 0:
				// A declaration without a value gives the variable its zero value.
				flow.assigns[v] = append(flow.assigns[v], flowAssignment{how: assignZero, pos: name.Pos(), typ: v.Type()})
			}
		}
	}
}

// store records an assignment to a variable or field. A store to an element of a list makes the
// variable that holds it unknown, since the check reads a list's elements from its literal.
func (flow *goFlow) store(info *types.Info, lhs ast.Expr, a flowAssignment) {
	switch l := ast.Unparen(lhs).(type) {
	case *ast.Ident:
		if l.Name == "_" {
			return
		}
		obj := info.Defs[l]
		if obj == nil {
			obj = info.Uses[l]
		}
		if v, ok := obj.(*types.Var); ok {
			flow.assigns[v.Origin()] = append(flow.assigns[v.Origin()], a)
		}
	case *ast.SelectorExpr:
		if selection := info.Selections[l]; selection != nil {
			if field, ok := selection.Obj().(*types.Var); ok {
				flow.assigns[field.Origin()] = append(flow.assigns[field.Origin()], a)
			}
		} else if v, ok := info.Uses[l.Sel].(*types.Var); ok {
			flow.assigns[v.Origin()] = append(flow.assigns[v.Origin()], a)
		} else if holder, ok := ast.Unparen(l.X).(*ast.Ident); ok && (l.Sel.Name == "Path" || l.Sel.Name == "Args") {
			if v, ok := info.Uses[holder].(*types.Var); ok {
				flow.cmdChanged[v.Origin()] = l.Pos()
			}
		} else if holder, ok := ast.Unparen(l.X).(*ast.Ident); ok && l.Sel.Name == "Stdin" && !isNil(info, a.expr) {
			if v, ok := info.Uses[holder].(*types.Var); ok {
				flow.stdin[v.Origin()] = l.Pos()
			}
		}
	case *ast.IndexExpr:
		flow.elementStore(info, l.X, l.Pos(), a.how == assignValue)
	case *ast.IndexListExpr:
		flow.elementStore(info, l.X, l.Pos(), false)
	}
}

// elementSet is why the check cannot resolve a list or map an element store sets.
const elementSet = "a list or map whose element is set at runtime"

// elementStore records a store to an element of the list or map base holds: base's variable then
// holds a value the check cannot resolve, soft when the store gives the element a value, as x[k] = v
// does, which storedValues reads.
func (flow *goFlow) elementStore(info *types.Info, base ast.Expr, pos token.Pos, soft bool) {
	flow.store(info, base, flowAssignment{how: assignUnknown, why: elementSet, pos: pos, soft: soft})
}

// addressTaken is why the check cannot resolve a variable or field whose address is taken.
const addressTaken = "a variable or field whose address is taken"

func (flow *goFlow) addressOf(info *types.Info, x ast.Expr, pos token.Pos) {
	switch e := ast.Unparen(x).(type) {
	case *ast.Ident, *ast.SelectorExpr:
		flow.store(info, e, flowAssignment{how: assignUnknown, why: addressTaken, pos: pos, addressed: true})
	case *ast.IndexExpr:
		flow.elementStore(info, e.X, pos, false)
		flow.writes = append(flow.writes, listWrite{info: info, base: e.X, pos: pos})
	}
}

// structStores records the fields a struct literal gives.
func (flow *goFlow) structStores(info *types.Info, lit *ast.CompositeLit) {
	typed, ok := info.Types[lit]
	if !ok || typed.Type == nil {
		return
	}
	t := typed.Type.Underlying()
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem().Underlying()
	}
	fields, ok := t.(*types.Struct)
	if !ok {
		return
	}
	for i, element := range lit.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := pair.Key.(*ast.Ident); ok {
				if field, ok := info.Uses[key].(*types.Var); ok {
					flow.assigns[field.Origin()] = append(flow.assigns[field.Origin()], flowAssignment{how: assignValue, expr: pair.Value, pos: pair.Value.Pos(), literal: true})
				}
			}
			continue
		}
		if i < fields.NumFields() {
			field := fields.Field(i).Origin()
			flow.assigns[field] = append(flow.assigns[field], flowAssignment{how: assignValue, expr: element, pos: element.Pos(), literal: true})
		}
	}
}

// call records a call: the function it calls, and whether it sends SQL.
func (flow *goFlow) call(info *types.Info, call *ast.CallExpr, stack []ast.Node) {
	flow.enclosing[call] = enclosingFunc(stack)
	fun := flow.callee(info, call.Fun)
	var followed *types.Signature
	readOnly := false
	switch f := fun.(type) {
	case *ast.Ident:
		flow.called[f] = true
		switch obj := info.Uses[f].(type) {
		case *types.Func:
			flow.callers[obj.Origin()] = append(flow.callers[obj.Origin()], call)
			followed, _ = obj.Type().(*types.Signature)
		case *types.Var:
			flow.varCalls[obj.Origin()] = append(flow.varCalls[obj.Origin()], call)
			flow.dynamicCalls = append(flow.dynamicCalls, call)
		}
	case *ast.SelectorExpr:
		flow.called[f.Sel] = true
		if selection := info.Selections[f]; selection != nil {
			switch selection.Kind() {
			case types.MethodVal:
				fn := selection.Obj().(*types.Func)
				if isInterfaceMethod(fn) {
					flow.byName[fn.Name()] = append(flow.byName[fn.Name()], call)
				} else {
					flow.callers[fn.Origin()] = append(flow.callers[fn.Origin()], call)
					followed, _ = fn.Type().(*types.Signature)
				}
			case types.FieldVal:
				field := selection.Obj().(*types.Var)
				flow.varCalls[field.Origin()] = append(flow.varCalls[field.Origin()], call)
				flow.dynamicCalls = append(flow.dynamicCalls, call)
			case types.MethodExpr:
				delete(flow.called, f.Sel) // the method is a value: its receiver is an argument
			}
		} else if name := packageName(info, f.X); name != nil {
			if fn, ok := info.Uses[f.Sel].(*types.Func); ok {
				flow.callers[fn.Origin()] = append(flow.callers[fn.Origin()], call)
				followed, _ = fn.Type().(*types.Signature)
			} else if name.Imported().Path() == "database/sql" && f.Sel.Name == "Open" {
				flow.opens = true
			} else if decoders[name.Imported().Path()] && f.Sel.Name == "Unmarshal" {
				flow.passedOutside(info, call, nil, flow.decoded)
				readOnly = true
			} else {
				readOnly = readOnlyCall(name.Imported().Path(), f.Sel.Name)
				if path := name.Imported().Path(); path == "flag" || strings.HasSuffix(path, "/pflag") {
					flow.bindFlag(info, call, f.Sel.Name)
				}
			}
		} else {
			flow.byName[f.Sel.Name] = append(flow.byName[f.Sel.Name], call)
			if f.Sel.Name == "Decode" {
				flow.decodes = append(flow.decodes, pendingCall{info: info, call: call})
				readOnly = true
			}
			flow.bindFlag(info, call, f.Sel.Name)
		}
	case *ast.FuncLit:
		flow.litCalls[f] = append(flow.litCalls[f], call)
		followed, _ = info.Types[f].Type.(*types.Signature)
	default:
		// A call of a function value an index, a call or an assertion gives.
		if typed := info.Types[fun]; !typed.IsType() && !typed.IsBuiltin() {
			flow.dynamicCalls = append(flow.dynamicCalls, call)
		}
	}
	if typed := info.Types[fun]; !typed.IsType() && !typed.IsBuiltin() && !readOnly {
		flow.passedOutside(info, call, followed, flow.outside)
	}
	flow.sink(info, call, fun, stack)
}

// callee is the function expression of a call, without parentheses or type arguments.
func (flow *goFlow) callee(info *types.Info, fun ast.Expr) ast.Expr {
	fun = ast.Unparen(fun)
	switch f := fun.(type) {
	case *ast.IndexExpr:
		if _, ok := info.Types[f.Index]; ok && info.Types[f.Index].IsType() {
			return ast.Unparen(f.X)
		}
	case *ast.IndexListExpr:
		return ast.Unparen(f.X)
	}
	return fun
}

// decoders are the packages whose Unmarshal function, and whose decoder's Decode method, set the
// fields of the value an argument points to from a message they read.
var decoders = map[string]bool{"encoding/json": true, "gopkg.in/yaml.v3": true, "gopkg.in/yaml.v2": true, "sigs.k8s.io/yaml": true}

// isDecoder says whether expr is a decoder one of decoders' NewDecoder gives: the call, or a
// variable the source assigns only such calls.
func (flow *goFlow) isDecoder(info *types.Info, expr ast.Expr, depth int) bool {
	if depth > 8 {
		return false
	}
	switch e := ast.Unparen(expr).(type) {
	case *ast.CallExpr:
		selector, ok := ast.Unparen(e.Fun).(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "NewDecoder" {
			return false
		}
		pkg := packageName(info, selector.X)
		return pkg != nil && decoders[pkg.Imported().Path()]
	case *ast.Ident:
		v, ok := info.Uses[e].(*types.Var)
		if !ok || len(flow.assigns[v.Origin()]) == 0 {
			return false
		}
		decoder := false
		for _, a := range flow.assigns[v.Origin()] {
			if a.how == assignZero {
				continue // a nil decoder decodes nothing
			}
			if a.how != assignValue || !flow.isDecoder(flow.program.infoAt(a.expr.Pos()), a.expr, depth+1) {
				return false
			}
			decoder = true
		}
		return decoder
	}
	return false
}

func isNil(info *types.Info, expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	typed, ok := info.Types[expr]
	return ok && typed.IsNil()
}

// passedOutside records in marks each struct type whose fields a call can change where the check
// cannot see: one a pointer, slice or map of reaches as an argument of a call the check does not
// follow, or as an argument of an interface parameter.
func (flow *goFlow) passedOutside(info *types.Info, call *ast.CallExpr, followed *types.Signature, marks map[*types.TypeName]token.Pos) {
	for i, arg := range call.Args {
		if followed != nil {
			params := followed.Params()
			var param types.Type
			switch {
			case followed.Variadic() && i >= params.Len()-1 && params.Len() > 0:
				if variadic, ok := params.At(params.Len() - 1).Type().(*types.Slice); ok {
					param = variadic.Elem()
				}
			case i < params.Len():
				param = params.At(i).Type()
			}
			if param != nil && !types.IsInterface(param) {
				continue
			}
		}
		if typed, ok := info.Types[arg]; ok && typed.Type != nil {
			flow.reachOutside(typed.Type, false, arg.Pos(), map[types.Type]bool{}, marks)
		}
	}
}

func (flow *goFlow) reachOutside(t types.Type, reference bool, pos token.Pos, seen map[types.Type]bool, marks map[*types.TypeName]token.Pos) {
	if seen[t] {
		return
	}
	seen[t] = true
	switch typed := types.Unalias(t).(type) {
	case *types.TypeParam:
		flow.pendingReach = append(flow.pendingReach, pendingReach{param: typed, reference: reference, pos: pos, marks: marks})
	case *types.Signature:
		// Code that holds a function can call it and keep what it returns.
		for result := range typed.Results().Variables() {
			flow.reachOutside(result.Type(), false, pos, seen, marks)
		}
	case *types.Interface:
		for method := range typed.Methods() {
			flow.reachOutside(method.Type(), false, pos, seen, marks)
		}
	case *types.Named:
		// Code that holds a value can call its exported methods, by an interface or by reflection,
		// and keep what they return.
		for method := range typed.Methods() {
			if method.Exported() {
				flow.reachOutside(method.Type(), false, pos, seen, marks)
			}
		}
		if fields, ok := typed.Underlying().(*types.Struct); ok {
			if reference {
				name := typed.Origin().Obj()
				if _, marked := marks[name]; !marked {
					marks[name] = pos
				}
				return
			}
			for field := range fields.Fields() {
				flow.reachOutside(field.Type(), false, pos, seen, marks)
			}
			return
		}
		flow.reachOutside(typed.Underlying(), reference, pos, seen, marks)
	case *types.Pointer:
		flow.reachOutside(typed.Elem(), true, pos, seen, marks)
	case *types.Slice:
		flow.reachOutside(typed.Elem(), true, pos, seen, marks)
	case *types.Map:
		flow.reachOutside(typed.Key(), true, pos, seen, marks)
		flow.reachOutside(typed.Elem(), true, pos, seen, marks)
	case *types.Chan:
		flow.reachOutside(typed.Elem(), true, pos, seen, marks)
	case *types.Array:
		flow.reachOutside(typed.Elem(), reference, pos, seen, marks)
	case *types.Struct:
		for field := range typed.Fields() {
			flow.reachOutside(field.Type(), reference, pos, seen, marks)
		}
	}
}

// closeOutside marks each struct type a marked one holds, whose fields the same call can change.
func (flow *goFlow) closeOutside(marks map[*types.TypeName]token.Pos) {
	for changed := true; changed; {
		changed = false
		names := slices.Collect(maps.Keys(marks))
		slices.SortFunc(names, func(a, b *types.TypeName) int { return int(a.Pos()) - int(b.Pos()) })
		for _, name := range names {
			fields, ok := name.Type().Underlying().(*types.Struct)
			if !ok {
				continue
			}
			before := len(marks)
			for field := range fields.Fields() {
				flow.reachOutside(field.Type(), true, marks[name], map[types.Type]bool{}, marks)
			}
			changed = changed || len(marks) > before
		}
	}
}

// sink records a call that sends SQL to PostgreSQL: a call of one of sinkMethods on a value whose
// type the check cannot resolve, as each of pgx's and database/sql's is, or of a method of an
// interface of the source with a string parameter, which such a value can implement; and a call
// of os/exec's Command or CommandContext, which sends SQL when it runs an SQL client.
func (flow *goFlow) sink(info *types.Info, call *ast.CallExpr, fun ast.Expr, stack []ast.Node) {
	selector, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	name := selector.Sel.Name
	if selection := info.Selections[selector]; selection != nil {
		if selection.Kind() != types.MethodVal || !sinkMethods[name] {
			return
		}
		fn := selection.Obj().(*types.Func)
		if !isInterfaceMethod(fn) {
			return
		}
		params := fn.Type().(*types.Signature).Params()
		for i := range params.Len() {
			if isString(params.At(i).Type()) && i < len(call.Args) {
				recv := fn.Type().(*types.Signature).Recv().Type()
				flow.sinks = append(flow.sinks, &sinkCall{call: call, node: call, pos: call.Pos(), kind: fmt.Sprintf("%s of the interface %s", name, types.TypeString(recv, types.RelativeTo(nil))), sql: []ast.Expr{call.Args[i]}, fn: enclosingFunc(stack)})
				return
			}
		}
		return
	}
	if pkg := packageName(info, selector.X); pkg != nil {
		if pkg.Imported().Path() == "os/exec" && (name == "Command" || name == "CommandContext") {
			nameIndex := 0
			if name == "CommandContext" {
				nameIndex = 1
			}
			if len(call.Args) <= nameIndex {
				return
			}
			sink := &sinkCall{call: call, node: call, pos: call.Pos(), kind: "os/exec." + name, exec: true, fn: enclosingFunc(stack)}
			for i := nameIndex; i < len(call.Args); i++ {
				sink.items = append(sink.items, argItem{expr: call.Args[i], spread: call.Ellipsis.IsValid() && i == len(call.Args)-1})
			}
			flow.sinks = append(flow.sinks, sink)
		}
		return
	}
	if !sinkMethods[name] {
		return
	}
	sql, table := flow.sqlArguments(info, name, call.Args)
	if len(sql) == 0 && table == nil {
		return
	}
	flow.sinks = append(flow.sinks, &sinkCall{call: call, node: call, pos: call.Pos(), kind: name + " on a value whose type the check cannot resolve", sql: sql, table: table, handle: selector.X, fn: enclosingFunc(stack)})
}

// sqlArguments names the arguments of a call of a sink method that hold SQL, and the table
// identifier of a CopyFrom. A first argument that is a string is SQL, as database/sql's is; one
// that is a context is followed by the SQL, as pgx's is. A first argument the check cannot tell is
// judged with the next.
func (flow *goFlow) sqlArguments(info *types.Info, name string, args []ast.Expr) ([]ast.Expr, ast.Expr) {
	if len(args) == 0 {
		return nil, nil
	}
	first := 0
	if !isStringTyped(info, args[0]) && flow.isContext(info, args[0], 0) {
		first = 1
	}
	switch name {
	case "Queue":
		return args[:1], nil
	case "ExecContext", "QueryContext", "QueryRowContext", "PrepareContext":
		if len(args) > 1 {
			return args[1:2], nil
		}
		return nil, nil
	case "Prepare":
		rest := args[first:]
		switch len(rest) {
		case 0:
			return nil, nil
		case 1:
			return rest[:1], nil
		}
		return rest[1:2], nil
	case "CopyFrom":
		if len(args) >= 3 && isStringTyped(info, args[2]) {
			return args[2:3], nil
		}
		if len(args) >= 2 {
			return nil, args[1]
		}
		return nil, nil
	}
	switch {
	case isStringTyped(info, args[0]):
		return args[:1], nil
	case first == 1:
		if len(args) > 1 {
			return args[1:2], nil
		}
		return nil, nil
	case len(args) == 1:
		return args[:1], nil
	}
	return args[:2], nil
}

// isContext says whether expr is a context.Context: a call of package context, a Context method
// call, or a variable, parameter or field declared as one or given one by package context.
func (flow *goFlow) isContext(info *types.Info, expr ast.Expr, depth int) bool {
	if depth > 8 {
		return false
	}
	var v *types.Var
	switch e := ast.Unparen(expr).(type) {
	case *ast.CallExpr:
		if selector, ok := ast.Unparen(e.Fun).(*ast.SelectorExpr); ok {
			if pkg := packageName(info, selector.X); pkg != nil {
				return pkg.Imported().Path() == "context"
			}
			return selector.Sel.Name == "Context" && len(e.Args) == 0
		}
		return false
	case *ast.Ident:
		v, _ = info.Uses[e].(*types.Var)
	case *ast.SelectorExpr:
		if selection := info.Selections[e]; selection != nil {
			v, _ = selection.Obj().(*types.Var)
		}
	}
	if v == nil {
		return false
	}
	v = v.Origin()
	if typeExpr := flow.typeExprs[v]; typeExpr != nil {
		selector, ok := typeExpr.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg := packageName(flow.program.infoAt(typeExpr.Pos()), selector.X)
		return pkg != nil && pkg.Imported().Path() == "context" && selector.Sel.Name == "Context"
	}
	for _, a := range flow.assigns[v] {
		switch a.how {
		case assignValue, assignResult:
			if flow.isContext(flow.program.infoAt(a.expr.Pos()), a.expr, depth+1) {
				return true
			}
		}
	}
	return false
}

// settle follows the values of every sink to a fixed point: each round reads every sink anew from
// the values the rounds before found, until a round finds no new value. A node is computed again
// only when a node it read grew since its last computation; the round with no new value checks
// that every node is stable.
func (flow *goFlow) settle() {
	for round := 0; ; round++ {
		flow.number, flow.round, flow.growing, flow.grew = round, map[flowNode]bool{}, map[flowNode]bool{}, false
		for _, sink := range flow.sinks {
			debugRoot = sink
			flow.reading = append(flow.reading, map[flowNode]int{})
			if sink.exec {
				sink.values, sink.psql = flow.execValues(sink)
			} else {
				values := originSet{}
				budget := maxExpansions
				for _, arg := range sink.sql {
					values.add(flow.sqlArg(arg, sink.fn, 0, &budget))
				}
				if sink.table != nil {
					values.add(flow.copyTables(sink.table))
				}
				sink.values = values
				sink.exempt = flow.exemption(sink)
			}
			sink.reads = flow.reading[len(flow.reading)-1]
			flow.reading = flow.reading[:len(flow.reading)-1]
		}
		debugGrowth(flow, round)
		if round == 1 {
			debugRoots(flow)
		}
		if !flow.grew {
			flow.frozenReach()
			return
		}
		if round >= maxRounds {
			for key := range flow.growing {
				flow.frozen[key] = true
				flow.memo[key].put(origin{kind: unknownOrigin, text: "a value built through a recursive call the check cannot bound", pos: key.pos})
				flow.clock++
				flow.grownAt[key] = flow.clock
			}
		}
	}
}

// frozenReach walks the reads each sink's last reading made, and the reads of each node it reached,
// to the nodes settle stopped following after maxRounds. The walk follows the nodes computations
// read, not their values: a sink none of whose reads reaches a stopped node read only nodes whose
// values are complete. A stopped node can miss only values of its own Go type, so the walk leaves a
// node that gives the written lists or the appends into a list's room only for a node whose values
// can reach a list of strings or functions: those two read only the lists in the values they read.
// A sink that reaches a stopped node refuses, and so does every sink when a stopped node whose values
// can reach a function feeds which functions a call of a function value can reach, since that
// call's edges are then incomplete. Bounded says what the walk found.
func (flow *goFlow) frozenReach() {
	if len(flow.frozen) == 0 {
		flow.bounded = fmt.Sprintf("The Go scan reached a fixed point in %d rounds; it stopped following no value", flow.number+1)
		return
	}
	first := func(queue []flowNode, counts func(flowNode) bool) (flowNode, bool) {
		seen := map[flowNode]bool{}
		var found []flowNode
		for len(queue) > 0 {
			key := queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			if seen[key] {
				continue
			}
			seen[key] = true
			if flow.frozen[key] && counts(key) {
				found = append(found, key)
			}
			hub := key.what == nodeWritten || key.what == nodeAppended || key.what == nodeStored
			for next := range flow.reads[key].nodes {
				if !seen[next] && (!hub || holdsList(flow.nodeType(next))) {
					queue = append(queue, next)
				}
			}
		}
		if len(found) == 0 {
			return flowNode{}, false
		}
		return slices.MinFunc(found, func(a, b flowNode) int {
			return strings.Compare(flow.program.position(a.pos), flow.program.position(b.pos))
		}), true
	}
	reached := 0
	for _, sink := range flow.sinks {
		if key, ok := first(slices.Collect(maps.Keys(sink.reads)), func(flowNode) bool { return true }); ok {
			reached++
			sink.values.add(unknownAt(fmt.Sprintf("a value built through a recursive call the check stopped following after %d rounds, at %s", maxRounds, flow.program.position(key.pos)), sink.pos))
		}
	}
	target := "no call of a function value depends on one"
	if key, ok := first(slices.Collect(maps.Keys(flow.targets)), func(key flowNode) bool { return holdsFunction(flow.nodeType(key)) }); ok {
		target = "a call of a function value depends on one, at " + flow.program.position(key.pos) + ", so every call that sends SQL refuses"
		for _, sink := range flow.sinks {
			sink.values.add(unknownAt(fmt.Sprintf("a call of a function value whose functions a recursive call the check stopped following after %d rounds gives, at %s", maxRounds, flow.program.position(key.pos)), sink.pos))
		}
	}
	flow.bounded = fmt.Sprintf("The Go scan stopped following %d values after %d rounds; %d of %d calls that send SQL read one and refuse; %s",
		len(flow.frozen), maxRounds, reached, len(flow.sinks), target)
}

// nodeType gives the Go type of the values a node holds, nil where the check knows none.
func (flow *goFlow) nodeType(key flowNode) types.Type {
	switch key.what {
	case nodeVariable, nodeParam:
		switch k := key.key.(type) {
		case *types.Var:
			return k.Type()
		case *types.Const:
			return k.Type()
		}
	case nodeUse:
		if use, ok := key.key.(builderUse); ok {
			return use.v.Type()
		}
	case nodeResult, nodeItem:
		expr, ok := key.key.(ast.Expr)
		if !ok {
			return nil
		}
		t := flow.program.infoAt(expr.Pos()).Types[expr].Type
		if tuple, ok := t.(*types.Tuple); ok {
			if key.index < 0 || key.index >= tuple.Len() {
				return nil
			}
			return tuple.At(key.index).Type()
		}
		return t
	case nodeResults:
		var signature *types.Signature
		switch fn := key.key.(type) {
		case *ast.FuncDecl:
			signature = flow.signature[fn]
		case *ast.FuncLit:
			signature, _ = flow.program.infoAt(fn.Pos()).Types[fn].Type.(*types.Signature)
		}
		if signature == nil || key.index < 0 || key.index >= signature.Results().Len() {
			return nil
		}
		return signature.Results().At(key.index).Type()
	}
	return nil
}

// holdsFunction says whether a value of type t can hold or reach a function value.
func holdsFunction(t types.Type) bool {
	return reachesType(t, func(t types.Type) bool {
		_, fn := t.Underlying().(*types.Signature)
		return fn
	}, map[types.Type]bool{})
}

// holdsList says whether a value of type t can hold or reach a list, map, array or channel whose
// elements or keys can hold or reach a string or a function value.
func holdsList(t types.Type) bool {
	return reachesType(t, func(t types.Type) bool {
		var inner []types.Type
		switch u := t.Underlying().(type) {
		case *types.Slice:
			inner = []types.Type{u.Elem()}
		case *types.Array:
			inner = []types.Type{u.Elem()}
		case *types.Chan:
			inner = []types.Type{u.Elem()}
		case *types.Map:
			inner = []types.Type{u.Key(), u.Elem()}
		default:
			return false
		}
		for _, elem := range inner {
			if reachesType(elem, func(t types.Type) bool {
				switch u := t.Underlying().(type) {
				case *types.Basic:
					return u.Info()&types.IsString != 0
				case *types.Signature:
					return true
				}
				return false
			}, map[types.Type]bool{}) {
				return true
			}
		}
		return false
	}, map[types.Type]bool{})
}

// reachesType says whether t, or a type a value of t holds as an element, key, field or pointed-to
// value, is a type is accepts. An interface or a type parameter can hold any value, and a type the
// check does not know can be any type, so each counts.
func reachesType(t types.Type, is func(types.Type) bool, seen map[types.Type]bool) bool {
	if t == nil {
		return true
	}
	t = types.Unalias(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	if _, param := t.(*types.TypeParam); param {
		return true
	}
	if is(t) {
		return true
	}
	var inner []types.Type
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return u.Kind() == types.Invalid || u.Kind() == types.UnsafePointer
	case *types.Interface, *types.Signature:
		return true
	case *types.Pointer:
		inner = []types.Type{u.Elem()}
	case *types.Slice:
		inner = []types.Type{u.Elem()}
	case *types.Array:
		inner = []types.Type{u.Elem()}
	case *types.Chan:
		inner = []types.Type{u.Elem()}
	case *types.Map:
		inner = []types.Type{u.Key(), u.Elem()}
	case *types.Struct:
		for field := range u.Fields() {
			inner = append(inner, field.Type())
		}
	case *types.Tuple:
		for v := range u.Variables() {
			inner = append(inner, v.Type())
		}
	default:
		return true
	}
	for _, x := range inner {
		if reachesType(x, is, seen) {
			return true
		}
	}
	return false
}

// targetValues gives the functions a function value can be, noting each node it read in targets.
func (flow *goFlow) targetValues(read func() originSet) originSet {
	flow.reading = append(flow.reading, map[flowNode]int{})
	fns := read()
	nodes := flow.reading[len(flow.reading)-1]
	flow.reading = flow.reading[:len(flow.reading)-1]
	for key, at := range nodes {
		flow.targets[key] = struct{}{}
		flow.noteRead(key, at)
	}
	return fns
}

// node gives the values of one variable, parameter or result, brought up to date for this round.
// A node read again while it is brought up to date gives the values the rounds before found.
func (flow *goFlow) node(key flowNode, compute func() originSet) originSet {
	if _, ok := flow.computes[key]; !ok {
		flow.computes[key] = compute
		if len(debugStack) > 0 {
			debugParent[key] = debugStack[len(debugStack)-1]
		} else {
			debugRootOf[key] = debugRoot
		}
	}
	flow.update(key)
	flow.noteRead(key, flow.clock)
	return flow.memo[key]
}

// update brings a node up to date once a round: it first brings up to date each node the node's
// last computation read, and computes the node again only when one of those has grown since.
func (flow *goFlow) update(key flowNode) {
	if flow.round[key] || flow.frozen[key] {
		return
	}
	flow.round[key] = true
	if reads, ok := flow.reads[key]; ok && flow.verify(reads) {
		return
	}
	flow.reading = append(flow.reading, map[flowNode]int{})
	// The bound comes first: a string it refuses is never held, so widen would read it as new again
	// each time the node computes it.
	debugStack = append(debugStack, key)
	have := flow.memo[key]
	got := flow.widen(key, boundUnknown(key, have, boundTexts(key, have, boundMixed(have, flow.computes[key]()))))
	debugStack = debugStack[:len(debugStack)-1]
	flow.reads[key] = flowReads{nodes: flow.reading[len(flow.reading)-1]}
	flow.reading = flow.reading[:len(flow.reading)-1]
	have = flow.memo[key]
	if have == nil {
		have = originSet{}
		flow.memo[key] = have
	}
	grown := false
	for o := range got {
		if _, ok := have[o]; !ok {
			have[o] = struct{}{}
			grown = true
			debugNote(flow, key, o.Value())
		}
	}
	if grown {
		flow.grew = true
		flow.growing[key] = true
		flow.clock++
		flow.grownAt[key] = flow.clock
	}
}

// maxUnknown bounds the values the check cannot resolve that one node holds, each with its reason
// and place.
const maxUnknown = 16

// pastUnknowns is the reason of the one unknown a node holds in place of each past maxUnknown.
const pastUnknowns = "more values the check cannot resolve than it lists for one value"

// boundUnknown gives the values a node takes of got, when it already holds have: past maxUnknown
// values the check cannot resolve, each further one is one unknown at the node's place; and past
// maxUnknown of the unknowns other nodes hold in place of strings, each further one is one such at
// the node's place. An unknown refuses wherever it reaches a call that sends SQL or runs a program,
// so the one in its place refuses there as each would. Without the bound a parameter that every
// caller's unknowns reach, as a logging helper's, holds one for each call in the release, and each
// function it passes them to holds them again; so the unknown another node holds in place of values
// past a bound counts here as any other, and only the node's own does not. A loose unknown keeps its
// own place: it marks an element store, which storedValues stands for.
func boundUnknown(key flowNode, have, got originSet) originSet {
	// bound gives the bound o counts toward: 1 for a value the check cannot resolve, 2 for the
	// unknown another node holds in place of strings, 0 for neither.
	bound := func(o origin) int {
		switch {
		case o.kind != unknownOrigin || o.loose || o.pos == key.pos && (o.text == pastUnknowns || o.text == pastStrings):
			return 0
		case o.text == pastStrings:
			return 2
		}
		return 1
	}
	var held [3]int
	for h := range have {
		held[bound(h.Value())]++
	}
	var fresh [3][]unique.Handle[origin]
	for h := range got {
		if _, ok := have[h]; !ok {
			if b := bound(h.Value()); b != 0 {
				fresh[b] = append(fresh[b], h)
			}
		}
	}
	if held[1]+len(fresh[1]) <= maxUnknown && held[2]+len(fresh[2]) <= maxUnknown {
		return got
	}
	bounded := originSet{}
	for h := range got {
		if _, ok := have[h]; ok || bound(h.Value()) == 0 {
			bounded[h] = struct{}{}
		}
	}
	past := [3]string{1: pastUnknowns, 2: pastStrings}
	for _, b := range []int{1, 2} {
		slices.SortFunc(fresh[b], func(hx, hy unique.Handle[origin]) int {
			x, y := hx.Value(), hy.Value()
			if c := cmp.Compare(x.pos, y.pos); c != 0 {
				return c
			}
			return strings.Compare(x.text, y.text)
		})
		for i, h := range fresh[b] {
			if held[b]+i >= maxUnknown {
				bounded.put(origin{kind: unknownOrigin, text: past[b], pos: key.pos})
				break
			}
			bounded[h] = struct{}{}
		}
	}
	return bounded
}

// pastStrings is the reason of the one unknown a node holds in place of each string past
// maxStrings.
const pastStrings = "more strings than the check lists for one value"

// stringsOnly says whether o is the unknown boundTexts puts in place of strings: it stands for
// strings alone, so it can be no list, map or function.
func stringsOnly(o origin) bool {
	return o.kind == unknownOrigin && !o.loose && o.text == pastStrings
}

// boundTexts gives the values a node takes of got, when it already holds have: past maxStrings
// strings, each a text or a path whose last element the check knows, each further one is one
// unknown at the node's place. The unknown refuses wherever it reaches a call that sends SQL or runs
// a program, as a string the check does not list would. Without the bound a parameter that every
// caller's messages reach, as a helper's that redacts or cuts text, holds each message the release
// builds, and each function it passes them to holds them again; the walks for lists and functions
// reach such helpers through every write and every value that escapes.
func boundTexts(key flowNode, have, got originSet) originSet {
	isString := func(o origin) bool { return o.kind == textOrigin || o.kind == baseOrigin }
	held := 0
	for h := range have {
		if isString(h.Value()) {
			held++
		}
	}
	var fresh []unique.Handle[origin]
	for h := range got {
		if _, ok := have[h]; !ok && isString(h.Value()) {
			fresh = append(fresh, h)
		}
	}
	if held+len(fresh) <= maxStrings {
		return got
	}
	slices.SortFunc(fresh, func(ha, hb unique.Handle[origin]) int {
		a, b := ha.Value(), hb.Value()
		if c := cmp.Compare(a.pos, b.pos); c != 0 {
			return c
		}
		if c := cmp.Compare(a.kind, b.kind); c != 0 {
			return c
		}
		return strings.Compare(a.text, b.text)
	})
	bounded := originSet{}
	for h := range got {
		if _, ok := have[h]; ok || !isString(h.Value()) {
			bounded[h] = struct{}{}
		}
	}
	for i, h := range fresh {
		if held+i >= maxStrings {
			bounded.put(origin{kind: unknownOrigin, text: pastStrings, pos: key.pos})
			break
		}
		bounded[h] = struct{}{}
	}
	return bounded
}

// maxMixed bounds the strings built around outside inputs that one node holds.
const maxMixed = 64

// boundMixed gives the values a node takes of got, when it already holds have: past maxMixed
// strings built around outside inputs, each further one is what text built around an outside input
// is to a reader that needs its whole text, an unknown where each of its outside inputs comes from.
// Prose a release builds from many fields of decoded or outside-set structs would otherwise give a
// node a string for each combination of its pieces; the bound keeps the strings a command is built
// from, which are few, and refuses the rest.
func boundMixed(have, got originSet) originSet {
	held := 0
	for h := range have {
		if h.Value().kind == mixedOrigin {
			held++
		}
	}
	var fresh []origin
	for h := range got {
		if _, ok := have[h]; !ok && h.Value().kind == mixedOrigin {
			fresh = append(fresh, h.Value())
		}
	}
	if held+len(fresh) <= maxMixed {
		return got
	}
	slices.SortFunc(fresh, func(a, b origin) int {
		if c := cmp.Compare(len(a.text), len(b.text)); c != 0 {
			return c
		}
		if c := strings.Compare(a.text, b.text); c != 0 {
			return c
		}
		return cmp.Compare(a.pos, b.pos)
	})
	bounded := originSet{}
	for o := range got.all() {
		if o.kind != mixedOrigin {
			bounded.put(o)
		}
	}
	for o := range have.all() {
		if got.has(o) && o.kind == mixedOrigin {
			bounded.put(o)
		}
	}
	for i, o := range fresh {
		if held+i < maxMixed {
			bounded.put(o)
			continue
		}
		bounded.add(unmixed(o))
	}
	return bounded
}

// chainValue is a string, or the strings of a list of strings in order, that widen follows.
type chainValue struct {
	kind originKind
	text string
}

// chainOf gives the chain value of a string, or of a list of strings the check reads in order. A
// mixed string chains with release text, its outside inputs set apart by bytes no text holds.
func chainOf(o origin) (chainValue, bool) {
	switch {
	case o.kind == textOrigin:
		return chainValue{kind: textOrigin, text: o.text}, true
	case o.kind == mixedOrigin:
		var b strings.Builder
		if o.loose {
			b.WriteString("\x01")
		}
		for _, p := range decodeParts(o.text) {
			if p.outside {
				b.WriteString("\x00")
				b.WriteString(p.text)
				b.WriteString("\x00")
				continue
			}
			b.WriteString(p.text)
		}
		return chainValue{kind: textOrigin, text: b.String()}, true
	case isSequence(o):
		_, texts, _ := strings.Cut(o.text, "\x00")
		return chainValue{kind: listOrigin, text: texts}, true
	}
	return chainValue{}, false
}

// chainState is what widen knows of a node's strings and lists of strings: the length of the chain
// that ends at each, and the lengths of their texts, by kind.
type chainState struct {
	depth   map[chainValue]int
	lengths map[originKind]map[int]bool
	ended   map[chainValue]bool // the values widen ends; a value's depth never falls
}

// depthOf gives the length of the chain a new value extends: one more than the longest chain of a
// shorter value of its kind it holds, and 0 when it holds none.
func (state *chainState) depthOf(value chainValue) int {
	if state == nil {
		return 0
	}
	depth := 0
	if len(state.depth) <= maxChainScan {
		for held, d := range state.depth {
			if held.kind == value.kind && held.text != "" && len(held.text) < len(value.text) && strings.Contains(value.text, held.text) {
				depth = max(depth, d+1)
			}
		}
		return depth
	}
	for n := range state.lengths[value.kind] {
		if n == 0 || n >= len(value.text) {
			continue
		}
		for _, part := range []string{value.text[:n], value.text[len(value.text)-n:]} {
			if d, ok := state.depth[chainValue{kind: value.kind, text: part}]; ok {
				depth = max(depth, d+1)
			}
		}
	}
	return depth
}

// widen ends the chains along which a node's values can grow without end. Under a flow that does
// not order assignments, x = "a" + x, or append([]string{"a"}, x...), gives x a longer value each
// round, with no last one. A new string or list of strings that holds a shorter one of the node
// extends that one's chain; one that would make a chain maxChain long refuses in its place: a string
// becomes an unknown at the place that builds it, and a list the loose list of the append that builds
// it, whose elements count in no order. The node takes the same in place of that value each time it
// computes it again, so a cycle reaches a fixed point; each value it replaces refuses wherever it
// reaches a call that sends SQL.
func (flow *goFlow) widen(key flowNode, got originSet) originSet {
	have := flow.memo[key]
	state := flow.chains[key]
	var added map[chainValue]int
	var out originSet
	for h := range got {
		if _, ok := have[h]; ok {
			continue
		}
		o := h.Value()
		value, ok := chainOf(o)
		if !ok {
			continue
		}
		if state == nil || !state.ended[value] {
			if depth := state.depthOf(value); depth < maxChain {
				if added == nil {
					added = map[chainValue]int{}
				}
				added[value] = depth
				continue
			}
			if state.ended == nil {
				state.ended = map[chainValue]bool{}
			}
			state.ended[value] = true
		}
		if out == nil {
			out = maps.Clone(got)
		}
		delete(out, h)
		out.add(flow.widening(o))
	}
	if len(added) > 0 {
		if state == nil {
			state = &chainState{depth: map[chainValue]int{}, lengths: map[originKind]map[int]bool{}}
			flow.chains[key] = state
		}
		for value, depth := range added {
			if held, ok := state.depth[value]; !ok || depth > held {
				state.depth[value] = depth
			}
			if state.lengths[value.kind] == nil {
				state.lengths[value.kind] = map[int]bool{}
			}
			state.lengths[value.kind][len(value.text)] = true
		}
	}
	if out == nil {
		return got
	}
	return out
}

// widenedText is the unknown a string widen ends takes.
const widenedText = "a string that grows each round, as code builds it from itself without end"

// widening gives what widen puts in place of a value: the loose list of the append that builds a
// list of strings, and an unknown at the place that builds a string.
func (flow *goFlow) widening(o origin) originSet {
	debugWidened[fmt.Sprintf("kind=%d at=%s", o.kind, flow.program.position(o.pos))]++
	if call, ok := flow.builtinCall(o.node, "append"); ok && isSequence(o) && len(call.Args) > 0 {
		return flow.looseAppend(call, nil)
	}
	return unknownAt(widenedText, o.pos)
}

// noteRead notes that the computation that runs now read key when the clock read at, keeping the
// earliest such read.
func (flow *goFlow) noteRead(key flowNode, at int) {
	if n := len(flow.reading); n > 0 {
		if have, ok := flow.reading[n-1][key]; !ok || at < have {
			flow.reading[n-1][key] = at
		}
	}
}

// verify brings up to date each node a computation read, and says whether none of them has grown
// since the computation read it.
func (flow *goFlow) verify(reads flowReads) bool {
	for key := range reads.nodes {
		flow.update(key)
	}
	for key, at := range reads.nodes {
		if flow.grownAt[key] > at {
			return false
		}
	}
	return true
}

// eval gives the values expr can have. Env gives the values of variables a caller binds.
func (flow *goFlow) eval(expr ast.Expr, env flowEnv) originSet {
	info := flow.program.infoAt(expr.Pos())
	if typed, ok := info.Types[expr]; ok && typed.Value != nil && typed.Value.Kind() != constant.Unknown {
		return flow.constant(info, expr, typed.Value)
	}
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return flow.eval(e.X, env)
	case *ast.Ident:
		obj := info.Uses[e]
		if obj == nil {
			obj = info.Defs[e]
		}
		if v, ok := obj.(*types.Var); ok {
			v = v.Origin()
			if self, ok := flow.selves[v]; ok {
				if set, ok := env[self]; ok && set != nil {
					return set // a builder read by the step that gives its next value
				}
			}
			if flow.builders[v] && flow.points[e] != nil {
				return flow.builderAt(v, e, env)
			}
			if set, ok := env[v]; ok && set != nil {
				if _, param := flow.params[v]; param && len(flow.assigns[v]) > 0 {
					return flow.paramIn(v, set, env)
				}
				return set
			}
			if flow.boundLocal(env, v) {
				return flow.localIn(v, env)
			}
		}
		return flow.object(obj, e.Pos())
	case *ast.SelectorExpr:
		if selection := info.Selections[e]; selection != nil {
			switch obj := selection.Obj().(type) {
			case *types.Var:
				if values, ok := flow.literalField(info, e, obj, env); ok {
					return values
				}
				return flow.variable(obj.Origin())
			case *types.Func:
				return flow.function(obj, e.Pos())
			}
		}
		if pkg := packageName(info, e.X); pkg != nil {
			if info.Uses[e.Sel] == nil {
				if fn, ok := outsideFunction(pkg.Imported().Path(), e.Sel.Name, e.Pos()); ok {
					return fn
				}
			}
			return flow.object(info.Uses[e.Sel], e.Pos())
		}
		return unknownAt("a field of a value whose type the check cannot resolve", e.Pos())
	case *ast.CallExpr:
		if env != nil {
			return flow.callIn(e, 0, env)
		}
		return flow.result(e, 0)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return unknownAt("an operator the check does not fold", e.Pos())
		}
		return flow.concat(flow.eval(e.X, env), flow.eval(e.Y, env), e.Pos())
	case *ast.FuncLit:
		return one(origin{kind: functionOrigin, node: e, pos: e.Pos()})
	case *ast.CompositeLit:
		return one(origin{kind: listOrigin, node: e, pos: e.Pos()})
	case *ast.IndexExpr:
		if fun := flow.callee(info, e); fun != e {
			return flow.eval(fun, env)
		}
		values := flow.element(info, flow.eval(e.X, env), e.Index, e.Pos())
		if typed, ok := info.Types[e.X]; ok && typed.Type != nil {
			if m, ok := typed.Type.Underlying().(*types.Map); ok {
				values.add(flow.zeroOf(m.Elem(), e.Pos())) // a key the map does not hold
			}
		}
		return values
	case *ast.SliceExpr:
		return flow.slice(info, flow.eval(e.X, env), e)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return flow.eval(e.X, env)
		}
		if e.Op == token.ARROW {
			return unknownAt("a value received from a channel", e.Pos())
		}
	case *ast.StarExpr:
		// The check gives a pointer the values of what it points to, and marks a variable whose
		// address code takes as one it cannot resolve; what an outside pointer points to is
		// outside input.
		values := originSet{}
		for o := range flow.eval(e.X, env).all() {
			if o.kind == outsideOrigin {
				values.put(o)
				continue
			}
			values.add(unknownAt("a value read through a pointer", e.Pos()))
		}
		if len(values) == 0 {
			return unknownAt("a value read through a pointer", e.Pos())
		}
		return values
	case *ast.TypeAssertExpr:
		return unknownAt("a type assertion", e.Pos())
	case *ast.KeyValueExpr:
		return flow.eval(e.Value, env)
	}
	return unknownAt("an expression the check cannot resolve", expr.Pos())
}

func (flow *goFlow) constant(info *types.Info, expr ast.Expr, value constant.Value) originSet {
	switch value.Kind() {
	case constant.String:
		pos := expr.Pos()
		var name *ast.Ident
		switch e := ast.Unparen(expr).(type) {
		case *ast.Ident:
			name = e
		case *ast.SelectorExpr:
			name = e.Sel
		}
		if name != nil {
			if c, ok := info.Uses[name].(*types.Const); ok {
				if declared, ok := flow.consts[c]; ok {
					pos = declared
				}
			}
		}
		return one(origin{kind: textOrigin, text: constant.StringVal(value), pos: pos})
	case constant.Int:
		return one(origin{kind: numberOrigin, text: value.ExactString(), pos: expr.Pos()})
	}
	return unknownAt("a constant the check does not format", expr.Pos())
}

func (flow *goFlow) object(obj types.Object, pos token.Pos) originSet {
	switch o := obj.(type) {
	case nil:
		return unknownAt("a name the check cannot resolve", pos)
	case *types.Const:
		if o.Val().Kind() == constant.Unknown {
			if declared := flow.constExprs[o]; declared != nil {
				return flow.node(flowNode{what: nodeVariable, key: o, pos: declared.Pos()}, func() originSet { return flow.eval(declared, nil) })
			}
			return unknownAt("a name the check cannot resolve", pos)
		}
		declared, ok := flow.consts[o]
		if !ok {
			declared = pos
		}
		if o.Val().Kind() == constant.String {
			return one(origin{kind: textOrigin, text: constant.StringVal(o.Val()), pos: declared})
		}
		if o.Val().Kind() == constant.Int {
			return one(origin{kind: numberOrigin, text: o.Val().ExactString(), pos: declared})
		}
		return unknownAt("a constant the check does not format", pos)
	case *types.Var:
		return flow.variable(o.Origin())
	case *types.Func:
		return flow.function(o, pos)
	case *types.Nil:
		return nil
	}
	return unknownAt("a name the check cannot resolve", pos)
}

// variable gives the values of a variable, field or parameter: each value an assignment gives it,
// or, for a parameter, each argument a call gives it. A builder's are every value it can have.
func (flow *goFlow) variable(v *types.Var) originSet {
	if flow.builders[v] {
		return flow.node(flowNode{what: nodeVariable, key: v, pos: v.Pos()}, func() originSet { return flow.fold(v, token.NoPos, nil, nil) })
	}
	if _, ok := flow.params[v]; ok {
		if len(flow.assigns[v]) == 0 {
			return flow.paramValues(v)
		}
		// A parameter the function assigns, or whose address or elements it writes, also has the
		// values those give it.
		return flow.node(flowNode{what: nodeVariable, key: v, pos: v.Pos()}, func() originSet {
			values := union(flow.paramValues(v))
			for _, a := range flow.assigns[v] {
				values.add(flow.assignedIn(a, nil))
			}
			return values
		})
	}
	return flow.node(flowNode{what: nodeVariable, key: v, pos: v.Pos()}, func() originSet {
		values := originSet{}
		for _, a := range flow.assigns[v] {
			values.add(flow.assignedIn(a, nil))
		}
		if pos, ok := flow.zeroFields[v]; ok {
			values.add(flow.zeroOf(v.Type(), pos)) // a value of its struct the source creates without it
		}
		if pos, ok := flow.convertedFields[v]; ok {
			owner := "a struct"
			if name := flow.owners[v]; name != nil {
				owner = name.Name()
			}
			values.add(unknownAt(fmt.Sprintf("a field of %s, which a conversion from another struct type sets", owner), pos))
		}
		if key, ok := flow.fsVars[v]; ok {
			values.put(origin{kind: fsOrigin, text: key, pos: v.Pos()})
		}
		if file, ok := flow.fileVars[v]; ok {
			values.put(origin{kind: fileOrigin, text: file, pos: v.Pos()})
		}
		if owner := flow.owners[v]; owner != nil {
			if pos, ok := flow.outside[owner]; ok {
				// Code the check cannot follow sets the field: its value is an outside input, and
				// loose, since that code can give it any value the release holds.
				values.put(origin{kind: outsideOrigin, text: fmt.Sprintf("a field of %s, which a call the check cannot follow can change", owner.Name()), pos: pos, loose: true})
			} else if pos, ok := flow.decoded[owner]; ok {
				values.put(origin{kind: outsideOrigin, text: fmt.Sprintf("a field of %s, which a message a decoding call reads sets", owner.Name()), pos: pos})
			}
		}
		return values
	})
}

func (flow *goFlow) paramValues(v *types.Var) originSet {
	site := flow.params[v]
	return flow.node(flowNode{what: nodeParam, key: v, pos: v.Pos()}, func() originSet { return flow.param(v, site) })
}

func (flow *goFlow) assignedIn(a flowAssignment, env flowEnv) originSet {
	switch a.how {
	case assignValue:
		return flow.eval(a.expr, env)
	case assignResult:
		call := a.expr.(*ast.CallExpr)
		if env != nil {
			return flow.callIn(call, a.index, env)
		}
		return flow.result(call, a.index)
	case assignElement:
		return flow.elements(flow.eval(a.expr, env), a.pos, false)
	case assignKey:
		return flow.elements(flow.eval(a.expr, env), a.pos, true)
	case assignZero:
		if a.typ != nil {
			return flow.zeroOf(a.typ, a.pos)
		}
		return one(textAt("", a.pos))
	}
	if a.how == assignOutside {
		return one(origin{kind: outsideOrigin, text: a.why, pos: a.pos})
	}
	if a.soft {
		return one(origin{kind: unknownOrigin, text: a.why, pos: a.pos, loose: true})
	}
	return unknownAt(a.why, a.pos)
}

// boundLocal says whether v is a local variable, not a builder or parameter, of the function whose
// parameters env binds.
func (flow *goFlow) boundLocal(env flowEnv, v *types.Var) bool {
	scope, ok := env[boundScope]
	if !ok || v.IsField() || packageLevel(v) || flow.builders[v] {
		return false
	}
	if _, param := flow.params[v]; param {
		return false
	}
	for o := range scope.all() {
		return within(v.Pos(), o.node)
	}
	return false
}

// localIn gives the values of a local variable under env's binding, once for the binding. One
// whose own value gives it is read unbound.
func (flow *goFlow) localIn(v *types.Var, env flowEnv) originSet {
	if set, ok := env[v]; ok {
		if set == nil {
			return flow.variable(v)
		}
		return set
	}
	env[v] = nil
	values := originSet{}
	for _, a := range flow.assigns[v] {
		values.add(flow.assignedIn(a, env))
	}
	env[v] = values
	return values
}

func within(pos token.Pos, node ast.Node) bool {
	return node != nil && node.Pos() <= pos && pos < node.End()
}

// indexBuilder records each assignment to a builder, with the nodes that hold it, each read of
// one, and each bare return of a function whose named result is one.
func (flow *goFlow) indexBuilder(info *types.Info, node ast.Node, stack []ast.Node) {
	builder := func(expr ast.Expr) *types.Var {
		if expr == nil {
			return nil
		}
		if v := localVar(info, expr); v != nil && flow.builders[v] {
			return v
		}
		return nil
	}
	record := func(v *types.Var, at ast.Node, step *flowStep) {
		step.node, step.path = at, slices.Clone(stack)
		if step.a.expr != nil {
			step.self = step.self || reads(info, step.a.expr, v)
		}
		flow.steps[v] = append(flow.steps[v], step)
	}
	switch n := node.(type) {
	case *ast.AssignStmt:
		for i, lhs := range n.Lhs {
			v := builder(lhs)
			switch {
			case v == nil:
			case n.Tok == token.ADD_ASSIGN:
				record(v, n, &flowStep{a: flowAssignment{how: assignValue, expr: n.Rhs[0], pos: n.Rhs[0].Pos()}, add: true, self: true})
			case n.Tok != token.DEFINE && n.Tok != token.ASSIGN:
				record(v, n, &flowStep{a: flowAssignment{how: assignUnknown, why: "a value changed in place", pos: n.Pos()}})
			case len(n.Lhs) == len(n.Rhs):
				record(v, n, &flowStep{a: flowAssignment{how: assignValue, expr: n.Rhs[i], pos: n.Rhs[i].Pos()}})
			case len(n.Rhs) == 1:
				record(v, n, &flowStep{a: multiple(n.Rhs[0], i)})
			}
		}
	case *ast.ValueSpec:
		for i, name := range n.Names {
			v, ok := info.Defs[name].(*types.Var)
			if !ok || !flow.builders[v.Origin()] {
				continue
			}
			a := flowAssignment{how: assignZero, pos: name.Pos(), typ: v.Type()}
			switch {
			case len(n.Values) == len(n.Names):
				a = flowAssignment{how: assignValue, expr: n.Values[i], pos: n.Values[i].Pos()}
			case len(n.Values) == 1:
				a = multiple(n.Values[0], i)
			}
			record(v.Origin(), n, &flowStep{a: a})
		}
	case *ast.RangeStmt:
		if v := builder(n.Key); v != nil {
			record(v, n.Key, &flowStep{a: flowAssignment{how: assignKey, expr: n.X, pos: n.X.Pos()}})
		}
		if v := builder(n.Value); v != nil {
			record(v, n.Value, &flowStep{a: flowAssignment{how: assignElement, expr: n.X, pos: n.X.Pos()}})
		}
	case *ast.Ident:
		if v, ok := info.Uses[n].(*types.Var); ok && flow.builders[v.Origin()] {
			flow.points[n] = slices.Clone(stack)
		}
		if v, ok := info.Defs[n].(*types.Var); ok && flow.builders[v.Origin()] {
			flow.declPath[v.Origin()] = slices.Clone(stack)
		}
	case *ast.ReturnStmt:
		if len(n.Results) > 0 {
			return
		}
		if signature := flow.signature[enclosingFunc(stack)]; signature != nil {
			for result := range signature.Results().Variables() {
				if flow.builders[result.Origin()] {
					flow.points[n] = slices.Clone(stack)
					return
				}
			}
		}
	}
}

// multiple is the value index of a multiple assignment from one expression: a result of a call,
// the value of a map lookup, type assertion or receive, or the boolean that follows it.
func multiple(rhs ast.Expr, index int) flowAssignment {
	rhs = ast.Unparen(rhs)
	if call, ok := rhs.(*ast.CallExpr); ok {
		return flowAssignment{how: assignResult, expr: call, index: index, pos: call.Pos()}
	}
	if index == 0 {
		return flowAssignment{how: assignValue, expr: rhs, pos: rhs.Pos()}
	}
	return flowAssignment{how: assignUnknown, why: "the second value of a lookup", pos: rhs.Pos()}
}

// builderUse is a read of builder v at node at. A return without results reads each named result
// at the same node.
type builderUse struct {
	v  *types.Var
	at ast.Node
}

// builderAt gives the values a builder has where the node at reads it.
func (flow *goFlow) builderAt(v *types.Var, at ast.Node, env flowEnv) originSet {
	if env != nil {
		return flow.fold(v, at.Pos(), flow.points[at], env)
	}
	return flow.node(flowNode{what: nodeUse, key: builderUse{v, at}, pos: at.Pos()}, func() originSet { return flow.fold(v, at.Pos(), flow.points[at], nil) })
}

// fold gives the values a builder can have at a place, from its first value through each of its
// assignments in source order: one that always runs before the place replaces the values, and any
// other adds to them. A loop that builds the variable from its own value is unrolled when it
// ranges over a list literal, or over a package-level list the source only reads; any other
// refuses. A read in a function literal, which can run at any time, and a read without a place,
// see every value, and so does every read in a function with a goto, which can run its
// assignments in any order; there an assignment that reads the builder refuses.
func (flow *goFlow) fold(v *types.Var, at token.Pos, path []ast.Node, env flowEnv) originSet {
	declFn := enclosingFunc(flow.declPath[v])
	jumps := flow.jumps[declFn]
	all := path == nil || enclosingFunc(path) != declFn || jumps
	values := flow.initial(v, env)
	steps := flow.steps[v]
	for i := 0; i < len(steps); i++ {
		step := steps[i]
		if enclosingFunc(step.path) != declFn {
			values = flow.literalStep(v, step, values, env)
			continue
		}
		if jumps {
			if step.add || step.self {
				values.add(flow.unordered(v, "a string a function that jumps with goto builds from its own value", step.node.Pos()))
			} else {
				values = union(values, flow.stepValue(v, step, values, env))
			}
			continue
		}
		loop := buildLoop(v, step.path)
		builds := loop != nil && flow.loopBuilds(v, loop, declFn)
		if !all && step.node.End() > at {
			if within(at, loop) {
				if builds {
					values.add(flow.unordered(v, "a string a loop builds from its own value, read inside the loop", at))
				} else {
					values = union(values, flow.stepValue(v, step, values, env))
				}
			}
			continue
		}
		if builds {
			end := i
			for end+1 < len(steps) && within(steps[end+1].node.Pos(), loop) {
				end++
			}
			if !all && within(at, loop) {
				values.add(flow.unordered(v, "a string a loop builds from its own value, read inside the loop", at))
			} else {
				values = flow.unroll(v, loop, steps[i:end+1], values, env, declFn, all)
			}
			i = end
			continue
		}
		value := flow.stepValue(v, step, values, env)
		if !all && definite(step.path, at) {
			values = union(value)
		} else {
			values = union(values, value)
		}
	}
	for _, a := range flow.assigns[v] {
		if a.how == assignUnknown || a.how == assignOutside || a.bound {
			values.add(flow.assignedIn(a, nil))
		}
	}
	return values
}

// initial is a builder's value before its first assignment: a parameter's arguments, the empty
// string of a named result, and nothing for a variable its declaration assigns.
func (flow *goFlow) initial(v *types.Var, env flowEnv) originSet {
	if set, ok := env[v]; ok && set != nil {
		return union(set)
	}
	if _, ok := flow.params[v]; ok {
		return union(flow.paramValues(v))
	}
	if declPath := flow.declPath[v]; len(declPath) >= 2 {
		switch declPath[len(declPath)-2].(type) {
		case *ast.AssignStmt, *ast.ValueSpec, *ast.RangeStmt:
			return originSet{}
		}
	}
	return one(textAt("", v.Pos()))
}

// literalStep adds the value of an assignment in a function literal, which can run at any time.
func (flow *goFlow) literalStep(v *types.Var, step *flowStep, values originSet, env flowEnv) originSet {
	if step.self {
		return union(values, unknownAt("a string a function literal builds from its own value", step.node.Pos()))
	}
	return union(values, flow.stepValue(v, step, values, env))
}

func (flow *goFlow) stepValue(v *types.Var, step *flowStep, values originSet, env flowEnv) originSet {
	if step.add {
		return flow.concat(values, flow.eval(step.a.expr, env), step.node.Pos())
	}
	if step.self {
		env = withVar(env, flow.selfVar(v), values)
	}
	return flow.assignedIn(step.a, env)
}

// selfVar keys, in a flowEnv, the value a builder has before the step that reads it.
func (flow *goFlow) selfVar(v *types.Var) *types.Var {
	self, ok := flow.selves[v]
	if !ok {
		self = types.NewVar(v.Pos(), v.Pkg(), v.Name(), v.Type())
		flow.selves[v] = self
	}
	return self
}

// paramIn gives a bound parameter's values: the arguments env binds it to, and each value the
// function assigns it, read under the same binding until they stop growing.
func (flow *goFlow) paramIn(v *types.Var, set originSet, env flowEnv) originSet {
	values := union(set)
	for range maxBound {
		inner := withVar(env, flow.selfVar(v), values)
		next := union(values)
		for _, a := range flow.assigns[v] {
			next.add(flow.assignedIn(a, inner))
		}
		if len(next) == len(values) {
			return next
		}
		values = next
	}
	values.add(unknownAt("a parameter a function builds from its own value", v.Pos()))
	return values
}

// buildLoop is the outermost loop that holds the last node of path but not the variable's
// declaration.
func buildLoop(v *types.Var, path []ast.Node) ast.Node {
	for _, node := range path[:len(path)-1] {
		switch node.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			if !within(v.Pos(), node) {
				return node
			}
		}
	}
	return nil
}

func (flow *goFlow) loopBuilds(v *types.Var, loop, declFn ast.Node) bool {
	for _, step := range flow.steps[v] {
		if step.self && within(step.node.Pos(), loop) && enclosingFunc(step.path) == declFn {
			return true
		}
	}
	return false
}

// definite says whether the statement that ends path always runs before at: the list of
// statements that holds it holds at too.
func definite(path []ast.Node, at token.Pos) bool {
	for i := len(path) - 2; i >= 0; i-- {
		switch path[i].(type) {
		case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause:
			return within(at, path[i])
		}
	}
	return false
}

// unroll folds the steps of a loop into values, once for each element of the list it ranges over,
// in order, with the range variables bound to each element and its index. Each iteration walks the
// loop's body: a step that always runs replaces the values, one that may run adds to them, and one
// a branch the check decides skips does nothing; after a break that may end the loop every later
// step adds. For a read that sees every value each step adds, since the read can come between any
// two. A builder of a list the walk cannot unroll gives its loose lists.
func (flow *goFlow) unroll(v *types.Var, loop ast.Node, steps []*flowStep, values originSet, env flowEnv, declFn ast.Node, all bool) originSet {
	refuse := func(why string) originSet { return union(values, flow.unordered(v, why, loop.Pos())) }
	rangeStmt, ok := loop.(*ast.RangeStmt)
	if !ok {
		return refuse("a string a loop builds from its own value, which the check unrolls only over a list literal")
	}
	for _, step := range steps {
		for _, node := range step.path[:len(step.path)-1] {
			switch node.(type) {
			case *ast.ForStmt, *ast.RangeStmt:
				if node != loop && within(node.Pos(), loop) {
					return refuse("a string a loop inside a loop builds from its own value")
				}
			}
		}
	}
	items, ok := flow.unrollItems(rangeStmt, env)
	if !ok {
		return refuse("a string a loop builds from its own value over a list that is no literal the source only reads")
	}
	info := flow.program.infoAt(loop.Pos())
	key, value := rangeVariable(info, rangeStmt.Key), rangeVariable(info, rangeStmt.Value)
	for _, v := range []*types.Var{key, value} {
		for _, a := range flow.assigns[v] {
			if v != nil && a.expr != rangeStmt.X {
				return refuse("a string a loop builds from its own value over a list whose range variable the loop also assigns")
			}
		}
	}
	label := loopLabel(steps[0].path, loop)
	stopped := reachNo
	for index, item := range items {
		bound := maps.Clone(env)
		if bound == nil {
			bound = flowEnv{}
		}
		if key != nil {
			bound[key] = one(origin{kind: numberOrigin, text: strconv.Itoa(index), pos: item.Pos()})
		}
		if value != nil {
			bound[value] = union(flow.eval(item, env))
		}
		walk := &iteration{flow: flow, info: info, loop: rangeStmt, label: label, key: key, value: value, index: index, item: item, reached: map[ast.Node]reach{}}
		walk.list(rangeStmt.Body.List, reachYes)
		for _, step := range steps {
			if enclosingFunc(step.path) != declFn {
				values = flow.literalStep(v, step, values, bound)
				continue
			}
			runs, ok := walk.reached[step.node]
			if !ok {
				runs = reachMaybe
			}
			if all || stopped != reachNo {
				runs = min(runs, reachMaybe)
			}
			switch runs {
			case reachYes:
				values = union(flow.stepValue(v, step, values, bound))
			case reachMaybe:
				values = union(values, flow.stepValue(v, step, values, bound))
			}
		}
		if walk.stop == reachYes {
			break
		}
		stopped = max(stopped, walk.stop)
	}
	return values
}

// unrollItems gives the elements a range reads, in order: those of a slice or array literal, of
// the literal a package-level variable holds when the source only ranges over it or reads its
// elements, or of the literal env binds a parameter to.
func (flow *goFlow) unrollItems(rangeStmt *ast.RangeStmt, env flowEnv) ([]ast.Expr, bool) {
	var lit *ast.CompositeLit
	info := flow.program.infoAt(rangeStmt.Pos())
	x := ast.Unparen(rangeStmt.X)
	if v := localVar(info, x); v != nil {
		if bound := flow.boundList(v, env); bound != nil {
			x = bound
		}
	}
	if call, ok := x.(*ast.CallExpr); ok {
		// A function of the source that returns a copy of a package-level list gives its
		// elements in order.
		var found bool
		if x, info, found = flow.copiedList(info, call); !found {
			return nil, false
		}
	}
	switch x := x.(type) {
	case *ast.CompositeLit:
		lit = x
	case *ast.Ident, *ast.SelectorExpr:
		ident, ok := x.(*ast.Ident)
		if selector, isSelector := x.(*ast.SelectorExpr); isSelector {
			ident, ok = selector.Sel, packageName(info, selector.X) != nil
		}
		if !ok {
			return nil, false
		}
		w, ok := info.Uses[ident].(*types.Var)
		if !ok || !packageLevel(w) {
			return nil, false
		}
		assigns := flow.assigns[w.Origin()]
		if len(assigns) != 1 || assigns[0].how != assignValue {
			return nil, false
		}
		lit, _ = ast.Unparen(assigns[0].expr).(*ast.CompositeLit)
	}
	if lit == nil || flow.changed(origin{kind: listOrigin, node: lit, pos: lit.Pos()}, rangeStmt.Pos()) != nil {
		return nil, false
	}
	typed := flow.program.infoAt(lit.Pos()).Types[lit]
	if typed.Type == nil {
		return nil, false
	}
	switch typed.Type.Underlying().(type) {
	case *types.Slice, *types.Array:
	default:
		return nil, false
	}
	for _, element := range lit.Elts {
		if _, ok := element.(*ast.KeyValueExpr); ok {
			return nil, false
		}
	}
	return lit.Elts, true
}

// copiedList gives the list a call copies, with the types of its package: the copy one return of a
// function of the source gives, by append after its first argument or by slices.Clone.
func (flow *goFlow) copiedList(info *types.Info, call *ast.CallExpr) (ast.Expr, *types.Info, bool) {
	if len(call.Args) != 0 {
		return nil, nil, false
	}
	var fn *types.Func
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		fn, _ = info.Uses[f].(*types.Func)
	case *ast.SelectorExpr:
		if packageName(info, f.X) != nil {
			fn, _ = info.Uses[f.Sel].(*types.Func)
		}
	}
	if fn == nil {
		return nil, nil, false
	}
	decl := flow.decls[fn.Origin()]
	if decl == nil || decl.Body == nil || len(decl.Body.List) != 1 {
		return nil, nil, false
	}
	ret, ok := decl.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil, nil, false
	}
	copied, ok := ast.Unparen(ret.Results[0]).(*ast.CallExpr)
	if !ok || len(copied.Args) == 0 {
		return nil, nil, false
	}
	declInfo := flow.program.infoAt(decl.Pos())
	list := copied.Args[len(copied.Args)-1]
	if !copies(declInfo, copied, list) {
		return nil, nil, false
	}
	if made, ok := ast.Unparen(copied.Args[0]).(*ast.CallExpr); len(copied.Args) == 2 && ok {
		if maker, ok := ast.Unparen(made.Fun).(*ast.Ident); !ok || maker.Name != "make" {
			return nil, nil, false
		}
	} else if len(copied.Args) != 1 {
		return nil, nil, false
	}
	return ast.Unparen(list), declInfo, true
}

// literalField gives a field of a value env binds to struct literals, read from each literal, when
// only struct literals give that field values and no call outside the source can set it.
func (flow *goFlow) literalField(info *types.Info, e *ast.SelectorExpr, field *types.Var, env flowEnv) (originSet, bool) {
	ident, ok := ast.Unparen(e.X).(*ast.Ident)
	if !ok || env == nil {
		return nil, false
	}
	v, ok := info.Uses[ident].(*types.Var)
	if !ok {
		return nil, false
	}
	bound := env[v.Origin()]
	selection := info.Selections[e]
	if len(bound) == 0 || selection == nil || len(selection.Index()) != 1 {
		return nil, false
	}
	field = field.Origin()
	if !flow.literalOnly(field) {
		return nil, false
	}
	index := selection.Index()[0]
	values := originSet{}
	for o := range bound.all() {
		lit, ok := o.node.(*ast.CompositeLit)
		if o.kind != listOrigin || !ok || o.loose || o.offset != 0 || flow.synthetic(lit) || flow.changed(o, e.Pos()) != nil {
			return nil, false
		}
		litInfo := flow.program.infoAt(lit.Pos())
		typed := litInfo.Types[lit]
		if typed.Type == nil {
			return nil, false
		}
		fields, ok := typed.Type.Underlying().(*types.Struct)
		if !ok || index >= fields.NumFields() || fields.Field(index).Origin() != field {
			return nil, false
		}
		var element ast.Expr
		for i, el := range lit.Elts {
			if pair, ok := el.(*ast.KeyValueExpr); ok {
				if key, ok := pair.Key.(*ast.Ident); ok {
					if named, ok := litInfo.Uses[key].(*types.Var); ok && named.Origin() == field {
						element = pair.Value
					}
				}
			} else if i == index {
				element = el
			}
		}
		if element == nil {
			if !isString(field.Type()) {
				return nil, false
			}
			values.put(textAt("", lit.Pos()))
			continue
		}
		values.add(flow.item(element))
	}
	return values, true
}

// param gives the arguments each call of the parameter's function gives it.
func (flow *goFlow) param(v *types.Var, site flowParam) originSet {
	calls, why := flow.callSites(site.fn)
	if why != "" {
		return unknownAt(why, v.Pos())
	}
	flow.wrappers[site.fn] = true
	values := originSet{}
	for _, call := range calls {
		values.add(flow.argumentIn(call, site, nil))
	}
	return values
}

// sqlArg gives the values of the SQL a call that sends SQL to PostgreSQL takes. When that is a
// parameter of the function that holds the call, it is the argument each call of the function gives,
// read in that call's own function, through each wrapper in turn up to maxExecDepth: a parameter's
// own values join every caller's, so a wrapper every query passes through would hold each string of
// the release, past any bound one node keeps. It reads what param reads, call by call: a call that
// gives the parameter no one argument, and each call past budget, gives what param takes from it.
func (flow *goFlow) sqlArg(expr ast.Expr, fn ast.Node, depth int, budget *int) originSet {
	v := flow.paramOf(expr, fn)
	if v == nil || depth >= maxExecDepth {
		return flow.eval(expr, nil)
	}
	site := flow.params[v]
	calls, why := flow.callSites(site.fn)
	if why != "" {
		return unknownAt(why, v.Pos())
	}
	flow.wrappers[site.fn] = true
	values := originSet{}
	for _, call := range calls {
		*budget--
		arg, ok := flow.oneArgument(call, site)
		if !ok || *budget < 0 {
			values.add(flow.argumentIn(call, site, nil))
			continue
		}
		values.add(flow.sqlArg(arg, flow.enclosing[call], depth+1, budget))
	}
	return values
}

// oneArgument gives the one expression a call gives a parameter that is neither a receiver nor
// variadic, as argumentIn reads it; false when the call gives it no such expression.
func (flow *goFlow) oneArgument(call *ast.CallExpr, site flowParam) (ast.Expr, bool) {
	if site.index < 0 || site.variadic || site.index >= len(call.Args) {
		return nil, false
	}
	if signature := flow.signature[site.fn]; signature != nil && len(call.Args) == 1 && signature.Params().Len() > 1 {
		return nil, false
	}
	return call.Args[site.index], true
}

// callSites lists the calls of a function: a function literal's direct calls and those of the
// variable it is assigned to, and a declared function's calls by name; a method's also include
// each call of a method of its name on an interface or on a value whose type the check cannot
// resolve, which can be one of its type, whose arguments can be given to its parameters. A call
// in another package cannot name an unexported method, as Go's identifiers that are not exported
// differ between packages. A function used as a value is also called by each call whose function
// value the flow gives it, as valueCalls finds them.
func (flow *goFlow) callSites(fnNode ast.Node) ([]*ast.CallExpr, string) {
	switch fn := fnNode.(type) {
	case *ast.FuncLit:
		calls := slices.Clone(flow.litCalls[fn])
		v := flow.litVars[fn]
		switch {
		case v != nil && !flow.escapes[v]:
			return append(calls, flow.varCalls[v]...), ""
		case len(calls) > 0 && v == nil:
			return calls, ""
		}
		more, ok := flow.valueCalls(fn)
		switch {
		case ok:
			return append(calls, more...), ""
		case v != nil:
			return nil, "a parameter of a function literal used as a value"
		}
		return nil, "a parameter of a function literal the check cannot follow to its calls"
	case *ast.FuncDecl:
		obj := flow.declared[fn]
		if obj == nil {
			return nil, "a parameter of a function the check cannot resolve"
		}
		calls := slices.Clone(flow.callers[obj])
		if pos, ok := flow.asValue[obj]; ok {
			if fn.Recv != nil {
				return nil, fmt.Sprintf("a parameter of %s, which %s uses as a value", obj.Name(), flow.program.position(pos))
			}
			more, ok := flow.valueCalls(fn)
			if !ok {
				return nil, fmt.Sprintf("a parameter of %s, which %s uses as a value", obj.Name(), flow.program.position(pos))
			}
			return append(calls, more...), ""
		}
		if fn.Recv != nil {
			signature := flow.signature[fn]
			for _, call := range flow.byName[obj.Name()] {
				if !obj.Exported() && flow.program.packageAt(call.Pos()) != obj.Pkg() {
					continue
				}
				if signature == nil || (arityMatches(signature, call) && flow.argumentsFit(signature, call)) {
					calls = append(calls, call)
				}
			}
			if len(calls) == 0 {
				return nil, fmt.Sprintf("a parameter of the method %s, which no call in the source reaches", obj.Name())
			}
		}
		return calls, ""
	}
	return nil, "a parameter of a function the check cannot resolve"
}

// valueCalls gives the calls through a function value that the flow gives fn: each call of a
// variable, a field, an element or a result that can hold fn. False when fn's value can reach code
// the check cannot see, which can call it with any value: as an argument of such code, converted
// to an interface, stored through a pointer, an element or a field, sent on a channel, or held in a
// list or a struct that reaches any of those.
func (flow *goFlow) valueCalls(fn ast.Node) ([]*ast.CallExpr, bool) {
	if flow.escapedFuncs().has(origin{kind: functionOrigin, node: fn, pos: fn.Pos()}) {
		return nil, false
	}
	all := flow.node(flowNode{what: nodeValueCalls}, func() originSet {
		found := originSet{}
		for _, call := range flow.dynamicCalls {
			for o := range flow.eval(call.Fun, nil).all() {
				if o.kind == functionOrigin && o.node != nil {
					found.put(origin{kind: callOrigin, node: call, pos: o.node.Pos()})
				}
			}
		}
		return found
	})
	var calls []*ast.CallExpr
	for _, o := range all.sorted() {
		if o.pos == fn.Pos() {
			calls = append(calls, o.node.(*ast.CallExpr))
		}
	}
	return calls, true
}

// escapedFuncs gives each function whose value can reach code the check cannot see, as
// valueCalls reads it. Only a value whose type can hold a function can hold one.
func (flow *goFlow) escapedFuncs() originSet {
	return flow.node(flowNode{what: nodeEscapedFuncs}, func() originSet {
		found := originSet{}
		note := func(values originSet) {
			for o := range values.all() {
				if o.kind == functionOrigin && o.node != nil {
					found.put(origin{kind: functionOrigin, node: o.node, pos: o.node.Pos()})
				}
			}
		}
		seen := map[types.Type]bool{}
		// note keeps no place, so one walk from every value gives what a walk from each would.
		values := originSet{}
		for _, list := range [][]ast.Expr{flow.outsideArgs, flow.converted, flow.escaping, flow.fieldFuncs} {
			for _, e := range list {
				typed, ok := flow.program.infoAt(e.Pos()).Types[e]
				if ok && typed.Type != nil && !holdsFunc(typed.Type, seen) {
					continue
				}
				values.add(flow.eval(e, nil))
			}
		}
		note(values)
		for l := range flow.reachable(values).all() {
			note(flow.storedValues(l, false))
			whole := origin{kind: listOrigin, node: l.node, pos: l.node.Pos()}
			note(flow.roomValues(whole))
			for _, item := range flow.listItems(whole, false) {
				note(flow.eval(item, nil))
			}
		}
		for _, f := range flow.fieldCalls {
			note(flow.reachable(flow.result(f.call, f.index)))
			note(flow.result(f.call, f.index))
		}
		return found
	})
}

// holdsFunc says whether a value of type t can hold a function: a function, an interface, a type
// parameter, or a pointer, list, map, channel or struct that can hold one. Seen keeps each answer.
func holdsFunc(t types.Type, seen map[types.Type]bool) bool {
	if held, ok := seen[t]; ok {
		return held
	}
	seen[t] = false
	held := false
	switch u := t.Underlying().(type) {
	case *types.Signature, *types.Interface, *types.TypeParam:
		held = true
	case *types.Pointer:
		held = holdsFunc(u.Elem(), seen)
	case *types.Slice:
		held = holdsFunc(u.Elem(), seen)
	case *types.Array:
		held = holdsFunc(u.Elem(), seen)
	case *types.Chan:
		held = holdsFunc(u.Elem(), seen)
	case *types.Map:
		held = holdsFunc(u.Key(), seen) || holdsFunc(u.Elem(), seen)
	case *types.Struct:
		for field := range u.Fields() {
			if holdsFunc(field.Type(), seen) {
				held = true
				break
			}
		}
	case *types.Tuple:
		for v := range u.Variables() {
			if holdsFunc(v.Type(), seen) {
				held = true
				break
			}
		}
	}
	seen[t] = held
	return held
}

func arityMatches(signature *types.Signature, call *ast.CallExpr) bool {
	n := signature.Params().Len()
	if signature.Variadic() {
		return len(call.Args) >= n-1
	}
	return len(call.Args) == n || (len(call.Args) == 1 && n > 1)
}

// argumentsFit says whether each argument of a call whose type the check knows can be given to its
// parameter of the signature. An argument or parameter whose type does not resolve can.
func (flow *goFlow) argumentsFit(signature *types.Signature, call *ast.CallExpr) bool {
	params := signature.Params()
	if len(call.Args) == 1 && params.Len() > 1 {
		return true
	}
	info := flow.program.infoAt(call.Pos())
	for i, arg := range call.Args {
		var param types.Type
		switch {
		case signature.Variadic() && i >= params.Len()-1:
			param = params.At(params.Len() - 1).Type()
			if slice, ok := param.(*types.Slice); ok && !call.Ellipsis.IsValid() {
				param = slice.Elem()
			}
		case i < params.Len():
			param = params.At(i).Type()
		}
		typed, ok := info.Types[arg]
		if param == nil || !ok || typed.Type == nil || !knownType(typed.Type) || !knownType(param) {
			continue
		}
		if !types.AssignableTo(typed.Type, param) {
			return false
		}
	}
	return true
}

// knownType says whether every part of t resolves, so that assignability to it can be judged.
func knownType(t types.Type) bool {
	switch typed := types.Unalias(t).(type) {
	case *types.Basic:
		return typed.Kind() != types.Invalid
	case *types.Named:
		return true
	case *types.Pointer:
		return knownType(typed.Elem())
	case *types.Slice:
		return knownType(typed.Elem())
	case *types.Array:
		return knownType(typed.Elem())
	case *types.Map:
		return knownType(typed.Key()) && knownType(typed.Elem())
	case *types.Chan:
		return knownType(typed.Elem())
	}
	return false
}

// argumentIn gives the values a call gives the parameter under env: its argument, the elements of
// a variadic parameter, or the receiver.
func (flow *goFlow) argumentIn(call *ast.CallExpr, site flowParam, env flowEnv) originSet {
	if site.index < 0 {
		if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
			return flow.eval(selector.X, env)
		}
		return unknownAt("a receiver the check cannot resolve", call.Pos())
	}
	signature := flow.signature[site.fn]
	if signature != nil && len(call.Args) == 1 && signature.Params().Len() > 1 {
		if inner, ok := ast.Unparen(call.Args[0]).(*ast.CallExpr); ok {
			if env != nil {
				return flow.callIn(inner, site.index, env)
			}
			return flow.result(inner, site.index)
		}
	}
	if site.variadic {
		if call.Ellipsis.IsValid() {
			if site.index < len(call.Args) {
				return flow.eval(call.Args[site.index], env)
			}
			return nil
		}
		return one(origin{kind: listOrigin, node: call, offset: site.index, pos: call.Pos()})
	}
	if site.index < len(call.Args) {
		return flow.eval(call.Args[site.index], env)
	}
	return nil
}

func (flow *goFlow) function(fn *types.Func, pos token.Pos) originSet {
	if decl := flow.decls[fn.Origin()]; decl != nil {
		return one(origin{kind: functionOrigin, node: decl, pos: decl.Pos()})
	}
	return unknownAt("a function outside the source", pos)
}

// result gives the values of one result of a call.
func (flow *goFlow) result(call *ast.CallExpr, index int) originSet {
	return flow.node(flowNode{what: nodeResult, key: call, index: index, pos: call.Pos()}, func() originSet {
		return flow.callIn(call, index, nil)
	})
}

// callIn gives the values of one result of a call whose arguments env binds the variables of.
func (flow *goFlow) callIn(call *ast.CallExpr, index int, env flowEnv) originSet {
	info := flow.program.infoAt(call.Pos())
	fun := ast.Unparen(call.Fun)
	if typed := info.Types[fun]; typed.IsType() {
		if index == 0 && len(call.Args) == 1 {
			return flow.eval(call.Args[0], env)
		}
		return unknownAt("a conversion the check cannot resolve", call.Pos())
	} else if typed.IsBuiltin() {
		return flow.builtin(call, fun, index, env)
	}
	fun = flow.callee(info, fun)
	switch f := fun.(type) {
	case *ast.Ident:
		switch obj := info.Uses[f].(type) {
		case *types.Func:
			return flow.callFunc(obj, call, index, env)
		case *types.Var:
			return flow.callValues(flow.targetValues(func() originSet { return flow.eval(f, env) }), call, index, env)
		}
		return unknownAt("the result of a function the check cannot resolve", call.Pos())
	case *ast.SelectorExpr:
		if selection := info.Selections[f]; selection != nil {
			switch obj := selection.Obj().(type) {
			case *types.Func:
				if isInterfaceMethod(obj) {
					return unknownAt("the result of the interface method "+obj.Name(), call.Pos())
				}
				return flow.callFunc(obj, call, index, env)
			case *types.Var:
				return flow.callValues(flow.targetValues(func() originSet { return flow.variable(obj.Origin()) }), call, index, env)
			}
		}
		if pkg := packageName(info, f.X); pkg != nil {
			if fn, ok := info.Uses[f.Sel].(*types.Func); ok {
				return flow.callFunc(fn, call, index, env)
			}
			return flow.outsideResult(pkg.Imported().Path(), f.Sel.Name, call, index, env)
		}
		switch {
		case handleMethods[f.Sel.Name]:
			return flow.eval(f.X, env)
		case f.Sel.Name == "Sanitize" && len(call.Args) == 0 && index == 0:
			return flow.sanitize(flow.eval(f.X, env), call.Pos())
		case f.Sel.Name == "ReadFile" && len(call.Args) == 1 && index == 0:
			return flow.readFile(flow.eval(f.X, env), flow.eval(call.Args[0], env), call.Pos())
		}
		if values, ok := flow.methodResult(f, call, env); ok && index == 0 {
			return values
		}
		return unknownAt(fmt.Sprintf("the result of %s on a value whose type the check cannot resolve", f.Sel.Name), call.Pos())
	case *ast.FuncLit:
		return flow.results(f, index, call.Pos())
	}
	return flow.callValues(flow.targetValues(func() originSet { return flow.eval(fun, env) }), call, index, env)
}

// builtin gives the result of append, the lists it can append to and a list of what it appends,
// each loose, since its elements are no longer in the order a literal gives; and of make, an
// empty list.
func (flow *goFlow) builtin(call *ast.CallExpr, fun ast.Expr, index int, env flowEnv) originSet {
	name := ""
	if ident, ok := fun.(*ast.Ident); ok {
		name = ident.Name
	}
	switch {
	case name == "append" && index == 0 && len(call.Args) > 0:
		if values, ok := flow.appendSequence(call, env); ok {
			return values
		}
		return flow.looseAppend(call, env)
	case name == "make" && index == 0:
		return one(origin{kind: listOrigin, node: call, offset: len(call.Args), pos: call.Pos()})
	}
	return unknownAt("the result of a builtin function", call.Pos())
}

// looseAppend gives the lists an append whose order the check cannot read gives: each list it can
// append to and each it appends with ..., loose, or the list of what it appends.
func (flow *goFlow) looseAppend(call *ast.CallExpr, env flowEnv) originSet {
	lists := originSet{}
	loosen := func(values originSet) {
		for o := range values.all() {
			if o.kind == listOrigin {
				o.loose = true
			}
			lists.put(o)
		}
	}
	loosen(flow.eval(call.Args[0], env))
	switch {
	case call.Ellipsis.IsValid() && len(call.Args) == 2:
		loosen(flow.eval(call.Args[1], env))
	case len(call.Args) > 1:
		lists.put(origin{kind: listOrigin, node: call, offset: 1, pos: call.Pos(), loose: true})
	}
	return lists
}

// callFunc gives a result of a call of a function of the source: the string-literal placeholder
// for a function of quoteText's shape, and otherwise what its returns give with its parameters
// bound to this call's arguments.
func (flow *goFlow) callFunc(fn *types.Func, call *ast.CallExpr, index int, env flowEnv) originSet {
	decl := flow.decls[fn.Origin()]
	if decl == nil {
		return unknownAt("the result of "+fn.Name()+", which is outside the source", call.Pos())
	}
	if index == 0 && flow.escapeText(decl) {
		return one(textAt(escapedPlaceholder, call.Pos()))
	}
	if index == 0 && flow.quoteText(decl) {
		if flow.scope.conforming != "" {
			return unknownAt("a string "+fn.Name()+" quotes, which the check does not read, since "+flow.scope.conforming, call.Pos())
		}
		return one(textAt(quotedPlaceholder, call.Pos()))
	}
	return flow.boundResults(decl, call, index, env)
}

// quoteText says whether a function has exactly the shape
//
//	func f(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
//
// whose result is a string literal whatever s is, while standard_conforming_strings is on.
func (flow *goFlow) quoteText(decl *ast.FuncDecl) bool {
	ret, info, text, ok := flow.stringReturn(decl)
	if !ok {
		return false
	}
	signature := flow.signature[decl]
	outer, ok := ast.Unparen(ret).(*ast.BinaryExpr)
	if !ok || outer.Op != token.ADD || !text(outer.Y, "'") {
		return false
	}
	inner, ok := ast.Unparen(outer.X).(*ast.BinaryExpr)
	if !ok || inner.Op != token.ADD || !text(inner.X, "'") {
		return false
	}
	call, ok := ast.Unparen(inner.Y).(*ast.CallExpr)
	if !ok || len(call.Args) != 3 || call.Ellipsis.IsValid() {
		return false
	}
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "ReplaceAll" {
		return false
	}
	if pkg := packageName(info, selector.X); pkg == nil || pkg.Imported().Path() != "strings" {
		return false
	}
	param, ok := ast.Unparen(call.Args[0]).(*ast.Ident)
	return ok && info.Uses[param] == signature.Params().At(0) && text(call.Args[1], "'") && text(call.Args[2], "''")
}

// escapeText says whether a function has exactly the shape
//
//	func f(s string) string { return "E'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(s) + "'" }
//
// with its two pairs in either order, whose result is an escape string literal that reads as s
// whatever standard_conforming_strings is: each backslash and each quote of s is doubled.
func (flow *goFlow) escapeText(decl *ast.FuncDecl) bool {
	ret, info, text, ok := flow.stringReturn(decl)
	if !ok {
		return false
	}
	outer, ok := ast.Unparen(ret).(*ast.BinaryExpr)
	if !ok || outer.Op != token.ADD || !text(outer.Y, "'") {
		return false
	}
	inner, ok := ast.Unparen(outer.X).(*ast.BinaryExpr)
	if !ok || inner.Op != token.ADD || !text(inner.X, "E'") {
		return false
	}
	replace, ok := ast.Unparen(inner.Y).(*ast.CallExpr)
	if !ok || len(replace.Args) != 1 || replace.Ellipsis.IsValid() {
		return false
	}
	method, ok := ast.Unparen(replace.Fun).(*ast.SelectorExpr)
	if !ok || method.Sel.Name != "Replace" {
		return false
	}
	replacer, ok := ast.Unparen(method.X).(*ast.CallExpr)
	if !ok || len(replacer.Args) != 4 || replacer.Ellipsis.IsValid() {
		return false
	}
	constructor, ok := ast.Unparen(replacer.Fun).(*ast.SelectorExpr)
	if !ok || constructor.Sel.Name != "NewReplacer" {
		return false
	}
	if pkg := packageName(info, constructor.X); pkg == nil || pkg.Imported().Path() != "strings" {
		return false
	}
	pairs := func(first, second int) bool {
		return text(replacer.Args[first], `\`) && text(replacer.Args[first+1], `\\`) &&
			text(replacer.Args[second], "'") && text(replacer.Args[second+1], "''")
	}
	if !pairs(0, 2) && !pairs(2, 0) {
		return false
	}
	param, ok := ast.Unparen(replace.Args[0]).(*ast.Ident)
	return ok && info.Uses[param] == flow.signature[decl].Params().At(0)
}

// stringReturn gives the one expression a function of one string parameter and one string result
// returns, the types of its package, and a test of whether an expression is a given string literal.
func (flow *goFlow) stringReturn(decl *ast.FuncDecl) (ast.Expr, *types.Info, func(ast.Expr, string) bool, bool) {
	if decl.Recv != nil || decl.Body == nil || len(decl.Body.List) != 1 {
		return nil, nil, nil, false
	}
	signature := flow.signature[decl]
	if signature == nil || signature.Params().Len() != 1 || signature.Results().Len() != 1 ||
		!isString(signature.Params().At(0).Type()) || !isString(signature.Results().At(0).Type()) {
		return nil, nil, nil, false
	}
	ret, ok := decl.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil, nil, nil, false
	}
	info := flow.program.infoAt(decl.Pos())
	text := func(expr ast.Expr, want string) bool {
		lit, ok := ast.Unparen(expr).(*ast.BasicLit)
		if !ok {
			return false
		}
		typed := info.Types[lit]
		return typed.Value != nil && typed.Value.Kind() == constant.String && constant.StringVal(typed.Value) == want
	}
	return ret.Results[0], info, text, true
}

// boundResults gives what a function returns at index for one call, with its parameters bound to
// the call's arguments, to a depth of maxBound calls; past it, or for a call it cannot bind, what
// the function returns for every call.
func (flow *goFlow) boundResults(decl *ast.FuncDecl, call *ast.CallExpr, index int, env flowEnv) originSet {
	signature := flow.signature[decl]
	if flow.depth >= maxBound || decl.Body == nil || signature == nil || (len(call.Args) == 1 && signature.Params().Len() > 1) {
		return flow.results(decl, index, call.Pos())
	}
	bound := flowEnv{boundScope: one(origin{kind: functionOrigin, node: decl, pos: decl.Pos()})}
	info := flow.program.infoAt(decl.Pos())
	var params []*types.Var
	for _, field := range decl.Type.Params.List {
		for _, name := range field.Names {
			v, ok := info.Defs[name].(*types.Var)
			if !ok {
				continue
			}
			params = append(params, v.Origin())
			bound[v.Origin()] = union(flow.argumentIn(call, flow.params[v.Origin()], env))
		}
	}
	// A function read for the same values of its parameters gives the same values while nothing it
	// read has grown; one read past maxBound gives a superset, which is also sound for this call.
	key := flow.boundKey(decl, index, bound, params)
	if read, ok := flow.bound[key]; ok && flow.verify(read.reads) {
		for node, at := range read.reads.nodes {
			flow.noteRead(node, at)
		}
		return read.values
	}
	flow.depth++
	flow.reading = append(flow.reading, map[flowNode]int{})
	values := flow.returnsIn(decl, index, bound)
	reads := flowReads{nodes: flow.reading[len(flow.reading)-1]}
	flow.reading = flow.reading[:len(flow.reading)-1]
	flow.depth--
	for node, at := range reads.nodes {
		flow.noteRead(node, at)
	}
	flow.bound[key] = boundRead{values: values, reads: reads}
	return values
}

// boundKey identifies a read of decl's result at index by the values its binding gives each of its
// parameters, each origin by the number ids gives it.
func (flow *goFlow) boundKey(decl ast.Node, index int, bound flowEnv, params []*types.Var) string {
	key := fmt.Appendf(nil, "%p/%d", decl, index)
	for _, v := range params {
		ids := make([]int, 0, len(bound[v]))
		for o := range bound[v].all() {
			id, ok := flow.ids[o]
			if !ok {
				id = len(flow.ids)
				flow.ids[o] = id
			}
			ids = append(ids, id)
		}
		slices.Sort(ids)
		key = append(key, '|')
		for _, id := range ids {
			key = strconv.AppendInt(append(key, ','), int64(id), 10)
		}
	}
	return string(key)
}

// results gives the values a function returns at index, for every call.
func (flow *goFlow) results(fnNode ast.Node, index int, pos token.Pos) originSet {
	return flow.node(flowNode{what: nodeResults, key: fnNode, index: index, pos: fnNode.Pos()}, func() originSet {
		if decl, ok := fnNode.(*ast.FuncDecl); ok && decl.Body == nil {
			return unknownAt("the result of a function without a body", pos)
		}
		return flow.returnsIn(fnNode, index, nil)
	})
}

// returnsIn gives the values the returns of a function give at index under env.
func (flow *goFlow) returnsIn(fnNode ast.Node, index int, env flowEnv) originSet {
	signature := flow.signature[fnNode]
	values := originSet{}
	for _, ret := range flow.returns[fnNode] {
		switch {
		case len(ret.Results) == 0:
			if signature == nil || index >= signature.Results().Len() {
				continue
			}
			result := signature.Results().At(index).Origin()
			switch {
			case flow.builders[result] && flow.points[ret] != nil:
				values.add(flow.builderAt(result, ret, env))
			case flow.boundLocal(env, result):
				values.add(flow.localIn(result, env))
			default:
				values.add(flow.variable(result))
			}
		case len(ret.Results) == 1 && signature != nil && signature.Results().Len() > 1:
			if call, ok := ast.Unparen(ret.Results[0]).(*ast.CallExpr); ok {
				if env != nil {
					values.add(flow.callIn(call, index, env))
				} else {
					values.add(flow.result(call, index))
				}
			}
		case index < len(ret.Results):
			values.add(flow.eval(ret.Results[index], env))
		}
	}
	return values
}

// callValues gives a result of a call of each function value fns holds: what a function of the
// source returns, and what the check gives the result of a function of a package outside the source
// that it follows as a value, read with the call's own arguments.
func (flow *goFlow) callValues(fns originSet, call *ast.CallExpr, index int, env flowEnv) originSet {
	pos := call.Pos()
	values := originSet{}
	for o := range fns.all() {
		switch o.kind {
		case functionOrigin:
			if o.node == nil {
				importPath, name := splitFunctionText(o.text)
				values.add(flow.outsideResult(importPath, name, call, index, env))
				continue
			}
			values.add(flow.results(o.node, index, pos))
		case unknownOrigin:
			values.put(o)
		case outsideOrigin:
			debugCalled[flow.program.position(pos)+" <- "+o.text+" @ "+flow.program.position(o.pos)]++
			values.add(unknownAt(o.text, o.pos))
		default:
			debugCalled[flow.program.position(pos)+" <- no function, kind "+strconv.Itoa(int(o.kind))]++
			values.add(unknownAt("a call of a value that is no function", pos))
		}
	}
	return values
}

// outsideResult gives the result of a function of a package outside the source: fmt.Sprintf of a
// format and arguments the check resolves; strings.Join of a list it resolves; strconv's formatted
// integers, as numberPlaceholders; the file and names an embedded file system gives; the program
// paths os/exec.LookPath, path/filepath.Join and os.Executable give; and the handle of
// database/sql's Open.
func (flow *goFlow) outsideResult(importPath, name string, call *ast.CallExpr, index int, env flowEnv) originSet {
	arg := func(i int) originSet {
		if i < len(call.Args) {
			return flow.eval(call.Args[i], env)
		}
		return unknownAt("an argument the call does not give", call.Pos())
	}
	if values, ok := flow.environmentResult(importPath, name, call, index, env); ok {
		return values
	}
	switch {
	case index != 0:
	case importPath == "fmt" && name == "Sprintf":
		return flow.sprintf(call, env)
	case importPath == "strings" && name == "Join" && len(call.Args) == 2:
		return flow.join(arg(0), arg(1), call.Pos())
	case importPath == "strconv" && (name == "Itoa" || name == "FormatInt" || name == "FormatUint"):
		numbers := originSet{}
		for _, number := range numberPlaceholders {
			numbers.put(textAt(number, call.Pos()))
		}
		return numbers
	case importPath == "io/fs" && name == "ReadFile" && len(call.Args) == 2:
		return flow.readFile(arg(0), arg(1), call.Pos())
	case importPath == "io/fs" && name == "Glob" && len(call.Args) == 2:
		return flow.glob(arg(0), arg(1), call.Pos())
	case importPath == "os/exec" && name == "LookPath" && len(call.Args) == 1:
		return arg(0)
	case (importPath == "path/filepath" || importPath == "path") && name == "Join":
		return flow.joinPath(call, env)
	case importPath == "os" && name == "Executable":
		return one(origin{kind: programOrigin, pos: call.Pos()})
	case importPath == "os" && (name == "Getenv" || name == "LookupEnv"):
		return one(origin{kind: outsideOrigin, text: "the result of os." + name, pos: call.Pos()})
	case importPath == "database/sql" && name == "Open":
		handles := originSet{}
		if len(call.Args) == 0 {
			return one(origin{kind: openOrigin, pos: call.Pos()})
		}
		for o := range arg(0).all() {
			driver := ""
			if o.kind == textOrigin {
				driver = o.text
			}
			handles.put(origin{kind: openOrigin, text: driver, pos: call.Pos()})
		}
		if len(handles) == 0 {
			handles.put(origin{kind: openOrigin, pos: call.Pos()})
		}
		return handles
	}
	return unknownAt(fmt.Sprintf("the result of %s.%s", importPath, name), call.Pos())
}

// textsOf splits values into the distinct strings among them, an embedded file's text among them,
// and the rest, each of which a string cannot be built from. The order of the strings is not
// defined: each caller builds a set from them.
func (flow *goFlow) textsOf(values originSet, pos token.Pos, numbers bool) ([]any, originSet) {
	var texts []any
	seenTexts, seenNumbers := map[string]bool{}, map[string]bool{}
	rest := originSet{}
	for o := range values.all() {
		switch {
		case o.kind == textOrigin || o.kind == fileOrigin:
			text := o.text
			if o.kind == fileOrigin {
				text = flow.scope.data[o.text]
			}
			if !seenTexts[text] {
				seenTexts[text] = true
				texts = append(texts, text)
			}
		case o.kind == numberOrigin && numbers:
			if seenNumbers[o.text] {
				continue
			}
			seenNumbers[o.text] = true
			if n, err := strconv.ParseInt(o.text, 10, 64); err == nil {
				texts = append(texts, n)
			} else if n, err := strconv.ParseUint(o.text, 10, 64); err == nil {
				texts = append(texts, n)
			} else {
				rest.add(unknownAt("an integer the check does not format", pos))
			}
		case o.kind == unknownOrigin:
			rest.put(o)
		case o.kind == outsideOrigin:
			// Text the release builds around an outside input is a mixture the check cannot read.
			rest.add(unknownAt(o.text, o.pos))
		case o.kind == mixedOrigin:
			rest.add(unmixed(o))
		case o.kind == baseOrigin:
			rest.add(unknownAt("a path whose directory the check cannot resolve", o.pos))
		case o.kind == programOrigin:
			rest.add(unknownAt("the path of the running program", o.pos))
		default:
			rest.add(unknownAt("a value that is no string", pos))
		}
	}
	return texts, rest
}

func (flow *goFlow) sprintf(call *ast.CallExpr, env flowEnv) originSet {
	if len(call.Args) == 0 || call.Ellipsis.IsValid() {
		return unknownAt("a Sprintf call whose arguments the check cannot resolve", call.Pos())
	}
	formats, values := flow.textsOf(flow.eval(call.Args[0], env), call.Pos(), false)
	args := make([][]any, len(call.Args)-1)
	total := len(formats)
	for i, arg := range call.Args[1:] {
		var rest originSet
		args[i], rest = flow.formatArgs(flow.eval(arg, env), arg.Pos())
		values.add(rest)
		total *= len(args[i])
	}
	if total > maxStrings {
		values.add(unknownAt(fmt.Sprintf("a Sprintf call of more than %d strings", maxStrings), call.Pos()))
		return values
	}
	combination := make([]any, len(args))
	var fill func(i int)
	fill = func(i int) {
		if i == len(args) {
			for _, format := range formats {
				values.add(formatted(format.(string), combination, call.Pos()))
			}
			return
		}
		for _, value := range args[i] {
			combination[i] = value
			fill(i + 1)
		}
	}
	if total > 0 {
		fill(0)
	}
	return values
}

// products gives each sequence of strings items can give, one string for each item in order, or
// false past maxStrings sequences, adding each value that is no string to rest.
func (flow *goFlow) products(items []ast.Expr, rest originSet) ([][]string, bool) {
	sequences := [][]string{{}}
	for _, item := range items {
		texts, more := flow.textsOf(flow.item(item), item.Pos(), false)
		rest.add(more)
		if len(sequences)*len(texts) > maxStrings {
			return nil, false
		}
		var next [][]string
		for _, prefix := range sequences {
			for _, text := range texts {
				next = append(next, append(slices.Clone(prefix), text.(string)))
			}
		}
		sequences = next
	}
	return sequences, true
}

// join gives the strings strings.Join gives for each list in order, with each separator. A list
// whose order the check cannot tell, as one append built or a map, or one element writes change,
// gives a loose string of its elements where looseJoin takes it, and refuses otherwise.
func (flow *goFlow) join(lists, separators originSet, pos token.Pos) originSet {
	seps, values := flow.textsOf(separators, pos, false)
	based := holdsBase(lists)
	unordered := func(o origin, refusal originSet) originSet {
		if joined, ok := flow.looseJoin(flow.elements(one(o), pos, false), seps, pos); ok {
			return joined
		}
		return refusal
	}
	for o := range lists.all() {
		if elements, written, ok := flow.ordered(o, pos); ok {
			if written != nil {
				values.add(written)
				continue
			}
			flow.joinStrings(elements, seps, pos, values)
			continue
		}
		switch {
		case o.kind == outsideOrigin:
			// A join of a list an outside input gives is an outside input; with what element
			// writes store into it, a loose string.
			if len(flow.storedValues(o, false)) == 0 {
				values.put(o)
				continue
			}
			values.add(unordered(o, unknownAt("a join of a list the check cannot read in order", pos)))
			continue
		case softUnknown(o) && based:
			continue
		case o.kind == unknownOrigin:
			values.put(o)
			continue
		case o.kind == seqOrigin || o.kind == listOrigin && (o.loose || keyed(o)):
			values.add(unordered(o, unknownAt("a join of a list the check cannot read in order", pos)))
			continue
		case o.kind != listOrigin:
			values.add(unknownAt("a join of a list the check cannot read in order", pos))
			continue
		}
		if written := flow.changed(o, pos); written != nil {
			if flow.changedOther(o) {
				values.add(written)
				continue
			}
			values.add(unordered(o, written))
			continue
		}
		var elements []originSet
		for _, item := range flow.listItems(o, false) {
			elements = append(elements, flow.item(item))
		}
		flow.joinStrings(elements, seps, pos, values)
	}
	return values
}

// sanitizeIdentifier computes pgx's Identifier.Sanitize for each version in modeledPgx.
func sanitizeIdentifier(parts []string) string {
	quoted := make([]string, len(parts))
	for i, part := range parts {
		quoted[i] = `"` + strings.ReplaceAll(strings.ReplaceAll(part, "\x00", ""), `"`, `""`) + `"`
	}
	return strings.Join(quoted, ".")
}

// sanitize gives what pgx.Identifier{...}.Sanitize() gives for each literal whose parts the check
// resolves, when the release pins a pgx whose Sanitize sanitizeIdentifier computes.
func (flow *goFlow) sanitize(identifiers originSet, pos token.Pos) originSet {
	if version := flow.modules.requires[pgxModule]; !modeledPgx[version] {
		return unknownAt(fmt.Sprintf("a pgx.Identifier Sanitize of pgx %q, whose Sanitize the check does not model", version), pos)
	}
	values := originSet{}
	for o := range identifiers.all() {
		lit, ok := o.node.(*ast.CompositeLit)
		switch {
		case o.kind == unknownOrigin:
			values.put(o)
			continue
		case o.kind == outsideOrigin:
			values.add(unknownAt(o.text, o.pos))
			continue
		case o.kind != listOrigin || !ok || o.loose || o.offset != 0 || keyed(o) || !flow.pgxIdentifier(lit):
			values.add(unknownAt("a Sanitize of a value that is no pgx.Identifier literal", pos))
			continue
		}
		if written := flow.changed(o, pos); written != nil {
			values.add(written)
			continue
		}
		sequences, ok := flow.products(lit.Elts, values)
		if !ok {
			values.add(unknownAt(fmt.Sprintf("a Sanitize of more than %d identifiers", maxStrings), pos))
			continue
		}
		for _, sequence := range sequences {
			values.put(textAt(sanitizeIdentifier(sequence), pos))
		}
	}
	return values
}

func (flow *goFlow) pgxIdentifier(lit *ast.CompositeLit) bool {
	selector, ok := lit.Type.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Identifier" {
		return false
	}
	pkg := packageName(flow.program.infoAt(lit.Pos()), selector.X)
	return pkg != nil && pkg.Imported().Path() == pgxModule
}

// readFile gives the embedded file fs.ReadFile, or an embed.FS's ReadFile, reads for each name of
// each embedded file system.
func (flow *goFlow) readFile(systems, names originSet, pos token.Pos) originSet {
	if len(systems) == 0 {
		return unknownAt("a ReadFile from a file system the check cannot resolve", pos)
	}
	values := originSet{}
	for system := range systems.all() {
		switch system.kind {
		case fsOrigin:
		case unknownOrigin:
			values.put(system)
			continue
		case outsideOrigin:
			values.add(unknownAt(system.text, system.pos))
			continue
		default:
			values.add(unknownAt("a ReadFile from a file system the check cannot resolve", pos))
			continue
		}
		for name := range names.all() {
			file := path.Join(flow.fsDir[system.text], name.text)
			switch {
			case name.kind != textOrigin:
				values.add(unknownAt("a ReadFile whose name the check cannot resolve", pos))
			case flow.embedFS[system.text][file]:
				values.put(origin{kind: fileOrigin, text: file, pos: pos})
			default:
				values.add(unknownAt(fmt.Sprintf("a ReadFile of %q, which the embedded files do not hold", name.text), pos))
			}
		}
	}
	return values
}

// glob gives the names fs.Glob gives for each pattern in each embedded file system.
func (flow *goFlow) glob(systems, patterns originSet, pos token.Pos) originSet {
	values := originSet{}
	for system := range systems.all() {
		if system.kind != fsOrigin {
			values.add(unknownAt("a Glob of a file system the check cannot resolve", pos))
			continue
		}
		for pattern := range patterns.all() {
			if pattern.kind != textOrigin {
				values.add(unknownAt("a Glob whose pattern the check cannot resolve", pos))
				continue
			}
			values.put(origin{kind: globOrigin, text: system.text + "\x00" + pattern.text, pos: pos})
		}
	}
	return values
}

// globNames lists the names a globOrigin matches, in order.
func (flow *goFlow) globNames(o origin) []string {
	key, pattern, _ := strings.Cut(o.text, "\x00")
	var names []string
	for _, file := range slices.Sorted(maps.Keys(flow.embedFS[key])) {
		name := strings.TrimPrefix(file, flow.fsDir[key]+"/")
		if matched, err := path.Match(pattern, name); err == nil && matched {
			names = append(names, name)
		}
	}
	return names
}

// joinPath gives the paths path/filepath.Join gives: each when every part resolves, and otherwise
// one whose last element is each the last part can end the path with, which names a program.
func (flow *goFlow) joinPath(call *ast.CallExpr, env flowEnv) originSet {
	if len(call.Args) == 0 || call.Ellipsis.IsValid() {
		return unknownAt("a path join whose parts the check cannot resolve", call.Pos())
	}
	parts := make([]originSet, len(call.Args))
	for i, arg := range call.Args {
		parts[i] = flow.eval(arg, env)
	}
	return flow.joinValues(parts, call.Pos())
}

// joinDir stands for the directory the parts before the last give, in joinValues.
const joinDir = "\x00dir"

// joinValues gives the paths Join gives for parts. When a part does not resolve, the path's last
// element is the last part's own, where it names one: a part that ends the path with no element of
// its own, such as "" or "a/..", leaves the last element of the parts before it, and one that
// leaves their directory, such as "..", ends it with an element the check cannot resolve. An
// outside input that the last part holds decides the path.
func (flow *goFlow) joinValues(parts []originSet, pos token.Pos) originSet {
	if len(parts) == 0 {
		return one(textAt("", pos))
	}
	joined, whole := []string{""}, true
	for _, part := range parts {
		texts, rest := flow.textsOf(part, pos, false)
		if len(rest) > 0 || len(joined)*len(texts) > maxStrings {
			whole = false
			break
		}
		var next []string
		for _, prefix := range joined {
			for _, text := range texts {
				next = append(next, path.Join(prefix, text.(string)))
			}
		}
		joined = next
	}
	values := originSet{}
	if whole {
		for _, text := range joined {
			values.put(textAt(text, pos))
		}
		return values
	}
	var before originSet
	for _, o := range parts[len(parts)-1].sorted() {
		switch o.kind {
		case textOrigin:
			switch rel := path.Join(joinDir, o.text); {
			case rel == joinDir:
				if before == nil {
					before = flow.joinValues(parts[:len(parts)-1], pos)
				}
				values.add(before)
			case rel == "." || rel == ".." || strings.HasPrefix(rel, "../"):
				values.add(unknownAt("a path whose last element the check cannot resolve", pos))
			default:
				values.put(origin{kind: baseOrigin, text: path.Base(rel), pos: pos})
			}
		case baseOrigin, outsideOrigin, unknownOrigin:
			values.put(o)
		case mixedOrigin:
			values.add(lastElement(o, pos))
		default:
			values.add(unknownAt("a value that is no string", pos))
		}
	}
	return values
}

// listItems is the elements of a list origin: those of its composite literal, the values of a
// map's, or the arguments of its call, from its offset.
func (flow *goFlow) listItems(o origin, keys bool) []ast.Expr {
	var items []ast.Expr
	switch node := o.node.(type) {
	case *ast.CompositeLit:
		for _, element := range node.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				if keys {
					items = append(items, pair.Key)
				} else {
					items = append(items, pair.Value)
				}
				continue
			}
			items = append(items, element)
		}
	case *ast.CallExpr:
		items = node.Args
	}
	if o.offset >= len(items) {
		return nil
	}
	return items[o.offset:]
}

func keyed(o origin) bool {
	lit, ok := o.node.(*ast.CompositeLit)
	if !ok {
		return false
	}
	for _, element := range lit.Elts {
		if _, ok := element.(*ast.KeyValueExpr); ok {
			return true
		}
	}
	return false
}

// elements gives the values a range over values reads: the elements, or with keys the keys, of
// each list, and the names of a Glob. A list that element writes alone change holds its literal's
// values and what those writes store; the marker of an element store stands for those beside it.
func (flow *goFlow) elements(values originSet, pos token.Pos, keys bool) originSet {
	found := originSet{}
	based := holdsBase(values)
	for o := range values.all() {
		switch o.kind {
		case listOrigin:
			if elements, written, ok := flow.ordered(o, pos); ok {
				switch {
				case written != nil:
					found.add(written)
				case keys:
					for i := range elements {
						found.put(origin{kind: numberOrigin, text: strconv.Itoa(i), pos: pos})
					}
				default:
					for _, element := range elements {
						found.add(element)
					}
				}
				continue
			}
			if written := flow.changed(o, pos); written != nil {
				if flow.changedOther(o) {
					found.add(written)
					continue
				}
				if !keys || flow.isMap(o) {
					found.add(flow.storedValues(o, keys))
				}
			}
			if keys && o.loose {
				found.add(unknownAt("an index of a list append built", pos))
				continue
			}
			if o.loose {
				found.add(flow.looseElements(o, pos))
				continue
			}
			if !keys {
				found.add(flow.gapZero(o, pos))
			}
			if keys && !keyed(o) {
				for i := range flow.listItems(o, false) {
					found.put(origin{kind: numberOrigin, text: strconv.Itoa(i), pos: pos})
				}
				continue
			}
			for _, item := range flow.listItems(o, keys) {
				found.add(flow.item(item))
			}
		case globOrigin:
			if keys {
				found.add(unknownAt("an index of the names a Glob gives", pos))
				continue
			}
			for _, name := range flow.globNames(o) {
				found.put(textAt(name, o.pos))
			}
		case seqOrigin:
			found.add(flow.members(o, pos, keys))
		case unknownOrigin, outsideOrigin:
			if softUnknown(o) && based {
				continue
			}
			found.put(o)
			if o.kind == outsideOrigin {
				found.add(flow.storedValues(o, keys))
			}
		default:
			found.add(unknownAt("a range over a value that is no list", pos))
		}
	}
	return found
}

// members gives what a range or an index reads of the keys or values a call of maps.Keys,
// maps.Values or slices.Values gives, or of the elements of the lists slices.Concat joins. A range over the iterator gives each member to its one
// variable; a list slices.Collect or slices.Sorted makes of them holds the members in an order the
// check cannot tell, so its index is unknown. Element writes to that list add what they store;
// any other write refuses.
func (flow *goFlow) members(o origin, pos token.Pos, keys bool) originSet {
	index := 0
	if keys {
		index = 1
	}
	if o.loose {
		index += 2
	}
	// A node, so that a list built from its own members, as x = slices.Concat(x, y) builds it,
	// reaches a fixed point.
	return flow.node(flowNode{what: nodeMembers, key: o.node, index: index, pos: pos}, func() originSet { return flow.readMembers(o, pos, keys) })
}

func (flow *goFlow) readMembers(o origin, pos token.Pos, keys bool) originSet {
	written := flow.changed(o, pos)
	if written != nil && flow.changedOther(o) {
		return written
	}
	if keys && o.loose {
		return unknownAt("an index of a list the check cannot read in order", pos)
	}
	call := o.node.(*ast.CallExpr)
	sources := call.Args[:1]
	if o.text == "concat" {
		sources = call.Args
	}
	found := originSet{}
	for _, source := range sources {
		found.add(flow.elements(flow.eval(source, nil), pos, o.text == "keys"))
	}
	if written != nil {
		found.add(flow.storedValues(o, false))
	}
	return found
}

// item gives the values an element of a literal or an argument of an append can hold. Each is a
// node, so that an element read from its own list, as x = append(x, x[0]) reads it, reaches a
// fixed point and does not read itself without end.
func (flow *goFlow) item(expr ast.Expr) originSet {
	if typed, ok := flow.program.infoAt(expr.Pos()).Types[expr]; ok && typed.Value != nil {
		return flow.eval(expr, nil)
	}
	return flow.node(flowNode{what: nodeItem, key: expr, pos: expr.Pos()}, func() originSet { return flow.eval(expr, nil) })
}

func (flow *goFlow) element(info *types.Info, values originSet, index ast.Expr, pos token.Pos) originSet {
	at := -1
	if typed := info.Types[index]; typed.Value != nil && typed.Value.Kind() == constant.Int {
		if n, ok := constant.Int64Val(typed.Value); ok {
			at = int(n)
		}
	}
	found := originSet{}
	based := holdsBase(values)
	for o := range values.all() {
		switch o.kind {
		case listOrigin:
			if elements, written, ok := flow.ordered(o, pos); ok {
				switch {
				case written != nil:
					found.add(written)
				case at >= 0 && at < len(elements):
					found.add(elements[at])
				case at < 0:
					for _, element := range elements {
						found.add(element)
					}
				}
				continue
			}
			if written := flow.changed(o, pos); written != nil {
				// A constant index of a list reads its literal's element, which any write can
				// change; an element of a map or a computed index reads any of its values.
				if flow.changedOther(o) || at >= 0 && !keyed(o) && !flow.isMap(o) {
					found.add(written)
					continue
				}
				found.add(flow.storedValues(o, false))
			}
			if o.loose {
				found.add(flow.looseElements(o, pos))
				continue
			}
			found.add(flow.gapZero(o, pos))
			items := flow.listItems(o, false)
			if at < 0 || keyed(o) || o.loose {
				for _, item := range items {
					found.add(flow.item(item))
				}
			} else if at < len(items) {
				found.add(flow.item(items[at]))
			}
		case globOrigin:
			for _, name := range flow.globNames(o) {
				found.put(textAt(name, o.pos))
			}
		case seqOrigin:
			found.add(flow.members(o, pos, false))
		case unknownOrigin, outsideOrigin:
			if softUnknown(o) && based {
				continue
			}
			found.put(o)
			if o.kind == outsideOrigin {
				found.add(flow.storedValues(o, false))
			}
		default:
			found.add(unknownAt("an element of a value that is no list", pos))
		}
	}
	return found
}

// slice gives the lists a slice expression gives. A slice from a constant start with no end keeps
// its list in order from that offset, stopped one past the list's end, since every offset past
// its last element reads none; so a function that hands itself its list without its first element
// reaches a fixed point. A slice with an end or a start the check cannot compute, or of a literal
// with keys, whose offsets count elements and not indexes, gives a loose list: its elements, in no
// order the check can tell.
func (flow *goFlow) slice(info *types.Info, values originSet, e *ast.SliceExpr) originSet {
	low, exact := 0, e.High == nil
	if e.Low != nil {
		exact = false
		if typed := info.Types[e.Low]; typed.Value != nil && typed.Value.Kind() == constant.Int {
			if n, ok := constant.Int64Val(typed.Value); ok {
				low, exact = int(n), e.High == nil
			}
		}
	}
	found := originSet{}
	for o := range values.all() {
		switch o.kind {
		case listOrigin:
			switch {
			case o.loose:
			case exact && !keyed(o):
				o.offset = min(o.offset+low, flow.listEnd(o)+1)
			default:
				o.loose = true
			}
			found.put(o)
		case unknownOrigin, outsideOrigin, globOrigin:
			found.put(o)
		default:
			found.add(unknownAt("a slice of a value that is no list", e.Pos()))
		}
	}
	return found
}

// listEnd is the offset of a list origin's end: the number of its strings for a sequence, and of
// its node's elements or arguments otherwise. A list make gives starts there.
func (flow *goFlow) listEnd(o origin) int {
	o.offset = 0
	if isSequence(o) {
		return len(sequenceTexts(o))
	}
	return len(flow.listItems(o, false))
}

// copyTables gives the statement a CopyFrom runs for each table identifier it can copy into.
func (flow *goFlow) copyTables(table ast.Expr) originSet {
	found := originSet{}
	for o := range flow.eval(table, nil).all() {
		elements, written, ordered := flow.ordered(o, table.Pos())
		switch {
		case ordered || o.kind == listOrigin && !o.loose && !keyed(o):
			if !ordered {
				written = flow.changed(o, table.Pos())
				for _, item := range flow.listItems(o, false) {
					elements = append(elements, flow.item(item))
				}
			}
			if written != nil {
				found.add(written)
				continue
			}
			sequences, ok := flow.productsOf(elements, table.Pos(), found)
			if !ok {
				found.add(unknownAt(fmt.Sprintf("a COPY into more than %d tables", maxStrings), o.pos))
				continue
			}
			for _, sequence := range sequences {
				if len(sequence) > 0 {
					found.put(textAt("copy "+sanitizeIdentifier(sequence)+" from stdin", o.pos))
				}
			}
		case o.kind == unknownOrigin:
			found.put(o)
		case o.kind == outsideOrigin:
			found.add(unknownAt(o.text, o.pos))
		default:
			found.add(unknownAt("a COPY into a table the check cannot resolve", o.pos))
		}
	}
	return found
}

// exemption says why a call sends no SQL to PostgreSQL: its handle is one sql.Open gives for a
// driver that is not PostgreSQL's, by a constant name, wherever the handle comes from.
func (flow *goFlow) exemption(sink *sinkCall) string {
	if !flow.opens || sink.handle == nil {
		return ""
	}
	handles := flow.eval(sink.handle, nil)
	var drivers []string
	for o := range handles.all() {
		if o.kind != openOrigin || !nonPostgresDrivers[o.text] {
			return ""
		}
		if !slices.Contains(drivers, o.text) {
			drivers = append(drivers, o.text)
		}
	}
	if len(drivers) == 0 {
		return ""
	}
	slices.Sort(drivers)
	return "a database/sql handle sql.Open gives for the driver " + strings.Join(drivers, ", ")
}

// execValues gives the SQL a command os/exec runs can send, and whether it can run an SQL client.
// When the program is a parameter of the function that holds the command, the command is read once
// for each call of that function, through each wrapper in turn; and once for each list a range
// variable holds when the program and its arguments both come from it. A program the check cannot
// resolve can be any client.
func (flow *goFlow) execValues(sink *sinkCall) (originSet, bool) {
	if v := flow.resultVars[sink.node]; v != nil {
		if pos, changed := flow.cmdChanged[v]; changed {
			return unknownAt(fmt.Sprintf("an os/exec command whose Path or Args %s changes", flow.program.position(pos)), sink.pos), true
		}
	}
	type expansion struct {
		items []argItem
		fn    ast.Node
	}
	values := originSet{}
	sends := false
	work := []expansion{{sink.items, sink.fn}}
	var done []expansion
	for depth := 0; len(work) > 0; depth++ {
		var next []expansion
		for _, e := range work {
			if len(e.items) == 0 {
				continue
			}
			if e.fn == nil || depth >= maxExecDepth || flow.paramOf(e.items[0].expr, e.fn) == nil {
				done = append(done, e)
				continue
			}
			calls, why := flow.callSites(e.fn)
			if why != "" {
				values.add(unknownAt("an os/exec program the check cannot resolve ("+why+"), which can be an SQL client", sink.pos))
				sends = true
				continue
			}
			flow.wrappers[e.fn] = true
			for _, site := range calls {
				next = append(next, expansion{flow.substitute(e.items, e.fn, site), flow.enclosing[site]})
			}
		}
		if len(done)+len(next) > maxExpansions {
			return union(values, unknownAt(fmt.Sprintf("an os/exec program reached through more than %d calls", maxExpansions), sink.pos)), true
		}
		work = next
	}
	for _, e := range done {
		for _, env := range flow.correlations(e.items) {
			programs := originSet{}
			for _, program := range flow.eval(e.items[0].expr, env).sorted() {
				if program.kind == mixedOrigin {
					programs.add(lastElement(program, sink.pos))
					continue
				}
				programs.put(program)
			}
			for _, program := range programs.sorted() {
				var name string
				switch program.kind {
				case textOrigin, baseOrigin:
					name = path.Base(program.text)
				case programOrigin:
					continue
				case outsideOrigin:
					// The program is the outside input's; every part the release builds is read
					// as each program the check models would read it.
					values.put(origin{kind: outsideOrigin, text: "a program from " + program.text, pos: sink.pos})
					sends = true
					if v := flow.resultVars[sink.node]; v != nil {
						if pos, ok := flow.stdin[v]; ok {
							values.add(unknownAt(fmt.Sprintf("a standard input %s gives a program an outside input names, which the check does not read", flow.program.position(pos)), sink.pos))
						}
					}
					for _, arguments := range flow.sequences(e.items[1:], env) {
						values.add(outsideRunSQL(arguments, sink.pos))
					}
					continue
				default:
					why := "a value that is no string"
					if program.kind == unknownOrigin {
						why = program.text
					}
					values.add(unknownAt("an os/exec program the check cannot resolve ("+why+"), which can be an SQL client", sink.pos))
					sends = true
					continue
				}
				if !sqlClients[name] && !commandWrappers[name] {
					continue
				}
				for _, arguments := range flow.sequences(e.items[1:], env) {
					sql, sent := runSQL(name, arguments, sink.pos)
					values.add(sql)
					sends = sends || sent
				}
			}
		}
	}
	return values, sends
}

// runSQL gives the SQL a run of an SQL client or a command wrapper sends with the arguments, and
// whether it sends any: psql's commands; for another client, SQL the check does not read; and for
// a wrapper, the SQL of a client a word of its arguments names, which the check does not read, an
// argument the check cannot resolve, or a script file a shell runs without -c.
func runSQL(name string, arguments []originSet, at token.Pos) (originSet, bool) {
	switch {
	case name == "psql":
		return psqlSQL(arguments, at), true
	case sqlClients[name]:
		return unknownAt("a run of "+name+", whose SQL the check does not read", at), true
	}
	values := originSet{}
	command := !shells[name]
	outside := false
	for _, argument := range arguments {
		for _, o := range argument.sorted() {
			if o.kind == outsideOrigin {
				outside = true
				values.put(origin{kind: outsideOrigin, text: "an argument of " + name + " from " + o.text, pos: at})
				continue
			}
			if o.kind != textOrigin && o.kind != mixedOrigin {
				values.add(unknownAt("an argument of "+name+" the check cannot resolve, which can run an SQL client", at))
				continue
			}
			// A shell reads a script with outside inputs in it for the clients its own words name;
			// each outside input is listed.
			words, outs := shellParts(o)
			for _, p := range outs {
				outside = true
				values.put(origin{kind: outsideOrigin, text: "an argument of " + name + " from " + p.text, pos: at})
			}
			if first := decodeFirst(o); shells[name] && strings.HasPrefix(first, "-") && !strings.HasPrefix(first, "--") && strings.Contains(first, "c") {
				command = true
			}
			for _, word := range words {
				if client := path.Base(word); sqlClients[client] {
					values.add(unknownAt(fmt.Sprintf("a %s command that runs %s, whose SQL the check does not read", name, client), at))
				}
			}
			for _, client := range joinedClients(o) {
				values.add(unknownAt(fmt.Sprintf("a %s command with a word an outside input and release text make, which can run %s", name, client), at))
			}
		}
	}
	if outside && !shells[name] {
		// The program the wrapper runs can be the outside input's: read the arguments the release
		// builds as psql's too.
		commands, _ := psqlCommands(arguments, at)
		values.add(commands)
	}
	if !command {
		values.add(unknownAt("a "+name+" run of a script the check cannot read", at))
	}
	return values, len(values) > 0
}

// shellWords splits a shell command into its words, at spaces and at the characters that quote
// or join commands, so that each program it can run is one word.
func shellWords(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		return strings.ContainsRune(" \t\n\r\v\f;|&()<>'\"`$=", r)
	})
}

// paramOf gives the parameter of fn that expr names, when the parameter holds only what the calls
// of fn give it: a parameter fn assigns, or whose address or elements it writes, or a builder, also
// holds what those give it, which no call's argument does; nil for those and for any other expr.
func (flow *goFlow) paramOf(expr ast.Expr, fn ast.Node) *types.Var {
	ident, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok {
		return nil
	}
	v, ok := flow.program.infoAt(ident.Pos()).Uses[ident].(*types.Var)
	if !ok {
		return nil
	}
	v = v.Origin()
	if site, ok := flow.params[v]; ok && site.fn == fn && len(flow.assigns[v]) == 0 && !flow.builders[v] {
		return v
	}
	return nil
}

// substitute replaces each parameter of fn among items with the arguments the call gives it.
func (flow *goFlow) substitute(items []argItem, fn ast.Node, call *ast.CallExpr) []argItem {
	var substituted []argItem
	for _, item := range items {
		v := flow.paramOf(item.expr, fn)
		if v == nil {
			substituted = append(substituted, item)
			continue
		}
		site := flow.params[v]
		switch {
		case site.index < 0:
			if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
				substituted = append(substituted, argItem{expr: selector.X})
			}
		case site.variadic && item.spread:
			for i := site.index + item.from; i < len(call.Args); i++ {
				substituted = append(substituted, argItem{expr: call.Args[i], spread: call.Ellipsis.IsValid() && i == len(call.Args)-1})
			}
		case site.index < len(call.Args):
			substituted = append(substituted, argItem{expr: call.Args[site.index], spread: item.spread, from: item.from})
		}
	}
	return substituted
}

// correlations binds a range variable that both the program and an argument read to each list it
// holds in turn, so a program and its arguments are read from the same list.
func (flow *goFlow) correlations(items []argItem) []flowEnv {
	inProgram := flow.rangeVars(items[0].expr)
	for _, item := range items[1:] {
		for _, v := range flow.rangeVars(item.expr) {
			if !slices.Contains(inProgram, v) {
				continue
			}
			var envs []flowEnv
			for _, o := range flow.variable(v).sorted() {
				envs = append(envs, flowEnv{v: one(o)})
			}
			return envs
		}
	}
	return []flowEnv{nil}
}

func (flow *goFlow) rangeVars(expr ast.Expr) []*types.Var {
	var found []*types.Var
	ast.Inspect(expr, func(node ast.Node) bool {
		ident, ok := node.(*ast.Ident)
		if !ok {
			return true
		}
		v, ok := flow.program.infoAt(ident.Pos()).Uses[ident].(*types.Var)
		if !ok {
			return true
		}
		v = v.Origin()
		assigns := flow.assigns[v]
		if len(assigns) == 0 || slices.ContainsFunc(assigns, func(a flowAssignment) bool { return a.how != assignElement }) {
			return true
		}
		if !slices.Contains(found, v) {
			found = append(found, v)
		}
		return true
	})
	return found
}

// sequences lists each argument list items can be, each argument as the values it can have. A
// spread list append built, whose order the check cannot tell, is arguments it cannot resolve.
func (flow *goFlow) sequences(items []argItem, env flowEnv) [][]originSet {
	sequences := [][]originSet{{}}
	for _, item := range items {
		values := flow.eval(item.expr, env)
		if !item.spread {
			for i := range sequences {
				sequences[i] = append(sequences[i], values)
			}
			continue
		}
		var next [][]originSet
		for _, o := range values.sorted() {
			var elements []originSet
			if ordered, written, ok := flow.ordered(o, item.expr.Pos()); ok {
				if written != nil {
					elements = []originSet{written}
				} else {
					elements = ordered[min(item.from, len(ordered)):]
				}
			} else if written := flow.changed(o, item.expr.Pos()); written != nil {
				elements = []originSet{written}
			} else if o.kind == listOrigin && keyed(o) {
				elements = []originSet{unknownAt("arguments a keyed list literal gives", item.expr.Pos())}
			} else if o.kind == listOrigin && !o.loose {
				for _, element := range flow.listItems(o, false) {
					elements = append(elements, flow.item(element))
				}
				elements = elements[min(item.from, len(elements)):]
			} else if o.kind == outsideOrigin {
				elements = []originSet{one(o)}
			} else {
				elements = []originSet{unknownAt("arguments the check cannot resolve", item.expr.Pos())}
			}
			for _, sequence := range sequences {
				next = append(next, append(slices.Clone(sequence), elements...))
			}
		}
		if len(next) > maxExpansions {
			return [][]originSet{{unknownAt(fmt.Sprintf("more than %d argument lists", maxExpansions), item.expr.Pos())}}
		}
		sequences = next
	}
	return sequences
}

// psqlSQL gives the SQL psql runs with the arguments: each -c or --command value. A script file,
// standard input, and an argument the check cannot resolve are SQL it cannot read; an argument an
// outside input gives is outside the check.
func psqlSQL(arguments []originSet, at token.Pos) originSet {
	values, command := psqlCommands(arguments, at)
	for _, argument := range arguments {
		for _, o := range argument.sorted() {
			switch o.kind {
			case textOrigin:
			case outsideOrigin:
				values.put(origin{kind: outsideOrigin, text: "a psql argument from " + o.text, pos: at})
			case mixedOrigin:
				for _, p := range outsideParts(decodeParts(o.text)) {
					values.put(origin{kind: outsideOrigin, text: "a psql argument from " + p.text, pos: at})
				}
			default:
				values.add(unknownAt("a psql argument the check cannot resolve", at))
			}
		}
	}
	if !command {
		values.add(unknownAt("SQL psql reads from its standard input", at))
	}
	return values
}

// psqlCommands gives each -c or --command value among the arguments as psql reads it, and whether
// there is one. A script file psql runs is SQL the check cannot read.
func psqlCommands(arguments []originSet, at token.Pos) (originSet, bool) {
	values := originSet{}
	command := false
	for i, argument := range arguments {
		for _, o := range argument.sorted() {
			if o.kind == mixedOrigin && mixedCommand(o) {
				// An outside input that is part of a command or a script's name decides what psql
				// runs.
				if parts := decodeParts(o.text); !o.loose && !parts[0].outside && isFileOption(parts[0].text) {
					values.add(unknownAt("a script file psql runs", at))
					continue
				}
				command = true
				values.add(unknownAt("a psql command the check cannot resolve", at))
				continue
			}
			if o.kind != textOrigin {
				continue
			}
			switch text := o.text; {
			case text == "-c" || text == "--command":
				command = true
				if i+1 < len(arguments) {
					for _, sql := range arguments[i+1].sorted() {
						switch sql.kind {
						case textOrigin:
							values.put(sql)
						case outsideOrigin:
							values.put(origin{kind: outsideOrigin, text: "a psql command from " + sql.text, pos: at})
						default:
							values.add(unknownAt("a psql command the check cannot resolve", at))
						}
					}
				}
			case strings.HasPrefix(text, "--command="):
				command = true
				values.put(origin{kind: textOrigin, text: strings.TrimPrefix(text, "--command="), pos: o.pos})
			case strings.HasPrefix(text, "-c") && !strings.HasPrefix(text, "--"):
				command = true
				values.put(origin{kind: textOrigin, text: text[2:], pos: o.pos})
			case isFileOption(text):
				values.add(unknownAt("a script file psql runs", at))
			}
		}
	}
	return values, command
}

// outsideRunSQL gives the SQL a program an outside input names can send with the arguments the
// release builds, read as each program the check models would read them: each -c or --command
// value as psql's, and each word that names an SQL client as a wrapper's. An argument the check
// cannot resolve is SQL it cannot read; an argument an outside input gives is outside the check.
func outsideRunSQL(arguments []originSet, at token.Pos) originSet {
	values, _ := psqlCommands(arguments, at)
	for _, argument := range arguments {
		for _, o := range argument.sorted() {
			switch o.kind {
			case textOrigin, mixedOrigin:
				words, outs := shellParts(o)
				for _, word := range words {
					if client := path.Base(word); sqlClients[client] {
						values.add(unknownAt(fmt.Sprintf("a command an outside input names that runs %s, whose SQL the check does not read", client), at))
					}
				}
				for _, p := range outs {
					values.put(origin{kind: outsideOrigin, text: "an argument from " + p.text, pos: at})
				}
				for _, client := range joinedClients(o) {
					values.add(unknownAt(fmt.Sprintf("a command an outside input names with a word an outside input and release text make, which can run %s", client), at))
				}
			case outsideOrigin:
				values.put(origin{kind: outsideOrigin, text: "an argument from " + o.text, pos: at})
			default:
				values.add(unknownAt("an argument of a program an outside input names, which the check cannot resolve", at))
			}
		}
	}
	return values
}

// The rest of this file is a scratch print (not for merge).

var debugWidened = map[string]int{}

// DebugWidenings prints each place widen replaced values at, with how many times.
func DebugWidenings() {
	for _, k := range slices.Sorted(maps.Keys(debugWidened)) {
		fmt.Printf("WIDENED %s times=%d\n", k, debugWidened[k])
	}
}

var (
	debugStarted  = time.Now()
	debugNew      = map[flowNode][]origin{}
	debugNewCount = map[flowNode]int{}
	debugKinds    = map[originKind]int{}
)

var debugNotes int

func debugNote(flow *goFlow, key flowNode, o origin) {
	debugNotes++
	if n := len(flow.memo[key]); (n == 5000 || n == 20000) && debugChains < 0 {
		debugChains++
		debugChain(flow, key)
	}
	if len(debugNew[key]) < 3 {
		debugNew[key] = append(debugNew[key], o)
	}
	debugNewCount[key]++
	debugKinds[o.kind]++
}

func debugGrowth(flow *goFlow, round int) {
	debugRoundNow.Store(int64(round))
	fmt.Printf("PHASE round %d growing=%d clock=%d frozen=%d memo=%d at %v\n", round, len(flow.growing), flow.clock, len(flow.frozen), len(flow.memo), time.Since(debugStarted).Round(time.Millisecond))
	keys := slices.Collect(maps.Keys(debugNew))
	slices.SortFunc(keys, func(a, b flowNode) int {
		if c := strings.Compare(flow.program.position(a.pos), flow.program.position(b.pos)); c != 0 {
			return c
		}
		return int(a.what) - int(b.what)
	})
	byWhat := map[uint8]int{}
	for _, k := range keys {
		byWhat[k.what]++
	}
	fmt.Printf("GROW round %d nodes=%d bywhat=%v newkinds=%v\n", round, len(keys), byWhat, debugKinds)
	debugCensus(flow, fmt.Sprintf("round=%d", round), round%3 == 0)
	if round >= 1 && round <= 3 || round == 24 || round == 29 {
		for i, k := range keys {
			if i >= 500 {
				break
			}
			var news []string
			for _, o := range debugNew[k] {
				t := o.text
				if len(t) > 120 {
					t = t[:60] + "..." + t[len(t)-60:]
				}
				where, nodeAt := "-", "-"
				if o.pos.IsValid() {
					where = flow.program.position(o.pos)
				}
				if o.node != nil {
					nodeAt = fmt.Sprintf("%T@%s", o.node, flow.program.position(o.node.Pos()))
				}
				news = append(news, fmt.Sprintf("k%d:%q@%s off=%d loose=%v node=%s", o.kind, t, where, o.offset, o.loose, nodeAt))
			}
			fmt.Printf("GROWN %d what=%d key=%T at=%s idx=%d memo=%d new=%d %s\n", round, k.what, k.key, flow.program.position(k.pos), k.index, len(flow.memo[k]), debugNewCount[k], strings.Join(news, " | "))
		}
	}
	debugNew, debugNewCount, debugKinds = map[flowNode][]origin{}, map[flowNode]int{}, map[originKind]int{}
}

var debugRoundNow atomic.Int64

var (
	debugStack  []flowNode
	debugParent = map[flowNode]flowNode{}
	debugRootOf = map[flowNode]*sinkCall{}
	debugRoot   *sinkCall
	debugChains int
)

// debugChain prints the nodes whose first computation first read key, back to the sink that
// started it.
func debugChain(flow *goFlow, key flowNode) {
	id := debugChains
	seen := map[flowNode]bool{}
	k := key
	for step := 0; step < 100000; step++ {
		if seen[k] {
			fmt.Printf("CHAIN %d loop\n", id)
			return
		}
		seen[k] = true
		name := ""
		switch x := k.key.(type) {
		case *types.Var:
			name = x.Name()
		case *ast.FuncDecl:
			name = x.Name.Name
		}
		if step < 12 || debugDepth(k) < 40 {
			fmt.Printf("CHAIN %d step=%d what=%d key=%T name=%s at=%s idx=%d size=%d\n", id, step, k.what, k.key, name, flow.program.position(k.pos), k.index, len(flow.memo[k]))
		}
		p, ok := debugParent[k]
		if !ok {
			if sink := debugRootOf[k]; sink != nil {
				fmt.Printf("CHAIN %d root exec=%v kind=%s at=%s\n", id, sink.exec, sink.kind, flow.program.position(sink.pos))
			} else {
				fmt.Printf("CHAIN %d root none\n", id)
			}
			return
		}
		k = p
	}
	fmt.Printf("CHAIN %d truncated\n", id)
}

// debugDepth counts the parents of k up to its root.
func debugDepth(k flowNode) int {
	n := 0
	for {
		p, ok := debugParent[k]
		if !ok || n > 100000 {
			return n
		}
		k = p
		n++
	}
}

// debugRoots credits each node's values to the sink its first-demand chain starts at.
func debugRoots(flow *goFlow) {
	rootOf := map[flowNode]*sinkCall{}
	find := func(k flowNode) *sinkCall {
		var path []flowNode
		var root *sinkCall
		for steps := 0; steps < 1000000; steps++ {
			if r, ok := rootOf[k]; ok {
				root = r
				break
			}
			path = append(path, k)
			p, ok := debugParent[k]
			if !ok {
				root = debugRootOf[k]
				break
			}
			k = p
		}
		for _, q := range path {
			rootOf[q] = root
		}
		return root
	}
	type tally struct {
		nodes, values, texts int
	}
	by := map[*sinkCall]*tally{}
	total := 0
	for k, set := range flow.memo {
		r := find(k)
		t := by[r]
		if t == nil {
			t = &tally{}
			by[r] = t
		}
		t.nodes++
		t.values += len(set)
		total += len(set)
		for o := range set.all() {
			if o.kind == textOrigin {
				t.texts++
			}
		}
	}
	sinks := slices.Collect(maps.Keys(by))
	slices.SortFunc(sinks, func(a, b *sinkCall) int { return by[b].values - by[a].values })
	fmt.Printf("ROOTS sinks=%d total=%d\n", len(sinks), total)
	for i, sk := range sinks {
		if i >= 40 {
			break
		}
		t := by[sk]
		if sk == nil {
			fmt.Printf("ROOT none nodes=%d values=%d texts=%d\n", t.nodes, t.values, t.texts)
			continue
		}
		var sqlAt []string
		for _, e := range sk.sql {
			sqlAt = append(sqlAt, fmt.Sprintf("%T@%s", e, flow.program.position(e.Pos())))
		}
		for _, it := range sk.items {
			sqlAt = append(sqlAt, fmt.Sprintf("item %T@%s", it.expr, flow.program.position(it.expr.Pos())))
		}
		fmt.Printf("ROOT exec=%v kind=%s at=%s nodes=%d values=%d texts=%d args=%s\n", sk.exec, sk.kind, flow.program.position(sk.pos), t.nodes, t.values, t.texts, strings.Join(sqlAt, ","))
	}
}

// debugCensus prints what the flow holds now: the memo's values by kind and by node kind, widen's
// chain states, each node's reads, the results of bound calls, and the heap; with heap, after a
// collection, the live heap and the heap profile grouped by the first frame of the check (HEAPTOP)
// and by the first two (HEAP2TOP). It prints as it goes, so a run the pod kills still leaves it.
func debugCensus(flow *goFlow, label string, heap bool) {
	entries, textBytes := 0, 0
	byKind, byWhat := map[originKind]int{}, map[uint8]int{}
	for k, set := range flow.memo {
		entries += len(set)
		byWhat[k.what] += len(set)
		for o := range set.all() {
			byKind[o.kind]++
			textBytes += len(o.text)
		}
	}
	depth, ended, lengths := 0, 0, 0
	for _, c := range flow.chains {
		depth += len(c.depth)
		ended += len(c.ended)
		for _, l := range c.lengths {
			lengths += len(l)
		}
	}
	reads, maxReads := 0, 0
	for _, r := range flow.reads {
		reads += len(r.nodes)
		maxReads = max(maxReads, len(r.nodes))
	}
	boundVals, boundReads, boundKeyBytes := 0, 0, 0
	for k, b := range flow.bound {
		boundVals += len(b.values)
		boundReads += len(b.reads.nodes)
		boundKeyBytes += len(k)
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	fmt.Printf("CENSUS %s memo nodes=%d entries=%d byKind=%v byWhat=%v summedTextMiB=%d chains=%d depth=%d ended=%d lengths=%d reads=%d/%d max=%d bound=%d values=%d boundReads=%d keyMiB=%d ids=%d heap=%dMiB sys=%dMiB at %v\n",
		label, len(flow.memo), entries, byKind, byWhat, textBytes>>20, len(flow.chains), depth, ended, lengths, len(flow.reads), reads, maxReads,
		len(flow.bound), boundVals, boundReads, boundKeyBytes>>20, len(flow.ids), m.HeapAlloc>>20, m.Sys>>20, time.Since(debugStarted).Round(time.Second))
	if !heap {
		return
	}
	// The live heap as of the last collection, with no forced collection: runtime.GC() here upset
	// the pacer, and the next cycle let the heap grow past twice the live heap (probe24).
	live := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(live)
	fmt.Printf("CENSUS %s live heap=%dMiB sys=%dMiB objects=%d at %v\n", label, live[0].Value.Uint64()>>20, m.Sys>>20, m.HeapObjects, time.Since(debugStarted).Round(time.Second))
	var buf bytes.Buffer
	if err := pprof.Lookup("heap").WriteTo(&buf, 1); err != nil {
		fmt.Printf("PROFERR %v\n", err)
		return
	}
	one, two := map[string]int64{}, map[string]int64{}
	var inuse int64
	var frames []string
	flush := func() {
		if inuse == 0 || len(frames) == 0 {
			return
		}
		one[frames[0]] += inuse
		key := frames[0]
		if len(frames) > 1 {
			key += " <- " + frames[1]
		}
		two[key] += inuse
	}
	for _, line := range strings.Split(buf.String(), "\n") {
		switch {
		case line != "" && line[0] >= '0' && line[0] <= '9':
			flush()
			inuse, frames = 0, nil
			if fields := strings.Fields(line); len(fields) > 1 {
				inuse, _ = strconv.ParseInt(fields[1], 10, 64)
			}
		case strings.HasPrefix(line, "#\t"):
			fields := strings.Fields(line)
			// A test binary names the package under test by its import path, not main.
			if len(fields) < 4 || !(strings.HasPrefix(fields[2], "main.") || strings.Contains(fields[2], "/zz-growth.")) {
				continue
			}
			file := fields[3]
			if i := strings.LastIndex(file, "/"); i >= 0 {
				file = file[i+1:]
			}
			frames = append(frames, fields[2]+" "+file)
		}
	}
	flush()
	buf = bytes.Buffer{}
	for _, table := range []struct {
		name string
		m    map[string]int64
	}{{"HEAPTOP", one}, {"HEAP2TOP", two}} {
		keys := slices.Collect(maps.Keys(table.m))
		var total int64
		for _, k := range keys {
			total += table.m[k]
		}
		slices.SortFunc(keys, func(a, b string) int { return cmp.Compare(table.m[b], table.m[a]) })
		fmt.Printf("%s %s total=%dMiB\n", table.name, label, total>>20)
		for i, k := range keys {
			if i == 25 {
				break
			}
			fmt.Printf("%s %s %dMiB %s\n", table.name, label, table.m[k]>>20, k)
		}
	}
}

// debugCalled counts each outside value a call of a function value turned into an unknown.
var debugCalled = map[string]int{}
