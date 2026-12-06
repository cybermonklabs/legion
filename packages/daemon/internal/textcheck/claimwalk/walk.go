// Package claimwalk lists every statement the daemon sends that reads a named table, by parsing
// its Go source with go/parser and building nothing, so a test can hold the list to an inventory
// (internal/textcheck's TestEveryStatementThatReadsClaimsIsInTheInventory) and compare a
// statement's text at two commits (internal/store's
// TestTheMeasuredPairsCoverTheProblemAndEveryChangedStatement).
//
// The source the walk reads is the daemon's: each package of the module root's go.mod names that a
// main package of the module reaches through the imports of non-test files, the main packages
// among them (reachable). A package no such chain reaches is no source the daemon runs, and the walk
// reads none of it: internal/testpg, which only tests import, is such a package, by its imports
// and by no list of names. A root that holds no main package fails the walk.
// A constant of a package of another module that the go.mod replaces with a local directory
// (`replace github.com/sjawhar/envoy => ../envoy`) is read as a value, through each constant alias
// it names, from that directory's non-test files (externalConstant); that module's sends are no
// source of the walk. A variable of such a package, a constant two of its files declare, and any
// value of a package no local replacement holds stay parts the walk cannot read.
//
// A fragment is a string constant, variable or literal in which the table is a relation: in a
// from, join, using or update clause or a comma list of one, or the target of insert into; a
// table whose name only begins with the table's (claim_sessions) is not. A function that returns
// such text and sends nothing is a fragment too. A helper is a function that sends text one of its
// string parameters gives (of the type string or a string type the source declares), directly,
// through a conversion, or through a call of a function or method of the walk whose returns hold
// it, or an element of one of its []string parameters (readClaims, queryClaims, claimWhere,
// listenerClaim, claimInRelease, record's runClearStatements, and clearGeneration through
// clearIssueBy's relatedRows). A send is a call of Query, QueryRow or Exec whose SQL argument
// could be a string, or a call of a helper. Source-proven non-string arguments, such as process
// Exec's argv slice, are not SQL. Unknown string arguments remain sends.
//
// Every runtime send must have complete source values (readSent). An unknown SQL-capable part
// refuses the send at its file:line, even beside a visible claims query: it could add another
// claims read. Known numeric and boolean values may remain display placeholders because they
// cannot contain a SQL relation. Once every possible text is validated, a send is listed for each
// possible text that contains the table relation; a fully read text without it is another
// table's, and a send with no such text is unrelated. Relation detection uses assembled texts, so
// "select token from "+table is found when table can be "claims".
//
// The send of the SQL field of an unchanged migrations.Migration parameter is classified
// separately (migrationSent). Its type is internal/store/migrations.Migration, resolved through
// source imports, and its field is SQL; its function's name does not affect classification.
// Result.Migrations lists this send without parsing embedded files. The inventory requires its
// migration line, and migration time and its tests prove it.
//
// The walk reads a text by one rule for every variable: a local, a parameter and a named result
// alike hold the set of every value their function gives them (scope). That is "" where one is
// declared with no value (`var x string`, a named result), the caller's argument for a parameter's
// incoming value, and each value of each `=`, `:=`, `var x = ...` and `+=`, of each multiple
// assignment, of each call of several results (`a, err := f()`, read through f's returns), of each
// assignment in a function literal, a deferred one among them, of each return to a named result,
// and of each implicitly repeated constant, which repeats the expression before it. A return in a
// function whose result is named, bare or not, reads that set; any other return reads its own
// value, and every return of a fragment function is one text of its call, one that holds no table
// text among them. A range gives its value variable each element of its collection (elementsOf):
// of a slice, array or map literal, of append (its first argument's, each later argument, or the
// slice after ...), of a call of a function of the walk (its returns'), of a local (each of its
// values'), and of a parameter (each caller's argument's); a range over no element sends nothing. A
// collection is read only when its uses cannot write or expose aliases to its elements
// (collectionWritten). Element and field writes, addresses, method calls, assignments to aliases,
// literals containing aliases, channel sends and unknown calls make the collection unreadable. A
// slice of it shares its elements, so the slice's own use is held to the same rule (a range over
// x[:n] reads). Returning a collection variable is also an escape: a caller could mutate the
// original through the returned slice. This applies to parameters as well as locals, and a
// returned package collection is opaque. Helpers returning fresh slice literals remain readable.
// A call that gives the collection to a parameter of a slice or array type whose elements hold no
// reference (plainCollection) reads where the function neither writes nor exposes it, and, where
// the function only returns it or a slice of it (returnsOnlyAlias), where the call's own use is
// such a use.
// A package-level slice, array or map string literal is readable too, where nothing in the walk's
// input writes it (findWrites) and the same check of shares covers every function and package
// initializer in the walked source (packageCollectionSites). Both find it by name, through import
// aliases too, whether or not a local shadows that name. Written, escaped and returned package
// collections refuse the send.
// Sparse arrays and slices remain unread rather than omitting their implicit zero elements.
// The permitted uses are ranges, safe builtins, read-only calls and append forms that do not
// expose an unchecked alias. A field of a struct literal, including an element in a literal
// collection of structs, is readable; record's RenameCandidates uses this shape.
//
// strings.Join reads its collection as the sequence a reading takes, not as a set of elements
// (sequenceOf): each value of the local, as textOf takes one, so `parts := []string{a}` with
// `parts = append(parts, b)` in one branch joins to the text with b and to the text without it. A
// collection a use can write or share, an unknown one, and one a loop appends to itself are no
// sequence, and the send fails. strings.ReplaceAll, ToLower, ToUpper and TrimSpace give the text
// Go computes from argument texts that hold no unread part (stdText).
//
// Where that rule fails a send or leaves a part unread, the walk reads the send again, running
// each call whose arguments it knows as Go runs it (readTexts, interpretCall): a function of one
// string result, or a function literal a package-level value calls, built of assignments, if,
// range over a finite slice or count, append, make, an element a local slice it alone holds is
// given, len, conversions, + and comparisons, strings.Join and its like, and calls of such
// functions (record's pauseFreeClause, sqlText and issueStandsAtStepSQL). A method of a type the
// source declares, with a value receiver, called on a value whose type the source declares (a
// constant or variable of that type, a typed local or parameter, or a conversion), takes that
// value, a copy, as its first argument, so `clearedIssue.relatedRows()` compares the constant it is
// called on and gives its one text; a pointer receiver, which can write the value, stops it. It
// reads the one text those arguments give; at any other form it stops and the call is read by its
// returns as before.
// A package-level collection it reads holds its literal's elements at any time where nothing writes
// them and no use can share them. While Go gives a package its package-level values, it holds them
// too where each such share is in a package that imports that one (heldAt): Go gives a package its
// values after those of the packages it imports, and runs no function of a package that imports it
// before.
// So record's stepPhases, an append of phase.Order that record's package-level values read, holds
// phase.Order's literal, although workflow, which imports record, later shares that slice.
//
// The reads of one variable in one evaluation of an expression take one value, as Go evaluates
// them: "a"+x+"b"+x reads x once, and a range variable read four times in one text, as store's
// tellKeptDecisions reads its table, is one element in all four; two reads of one variable in one
// evaluation that take one value share that value's one evaluation, as Go computed it once. A read
// inside the value of another variable is an evaluation of its own, made where that value was given,
// so it takes a value of its own:
//
//	where := " where project = $1"
//	first := "select token from claims" + where
//	where = " where issue = $1"
//	tx.Query(ctx, first+" union select token from claims"+where)
//
// lists four texts, project then issue among them, the one the code sends. A variable a function
// literal assigns, one whose address the code takes and one the code calls a method on can change
// between two reads of one evaluation, so each of its reads takes a value of its own. A method call
// gets a copy of the variable and writes nothing only where each declaration of the variable's name
// that the call can reach, in its function and in its package, writes a type of the walk's input
// that declares the method directly with a value receiver and with no pointer receiver
// (copiesReceiver); a method promoted through an embedded field, a pointer receiver's, an
// unresolved one and one of a type outside the input can write it.
// Locals that every assignment or declaration gives values together, each of one declaration and
// none assigned in a function literal (correlated), hold one statement's values at any read: their
// reads in one evaluation take that one statement, so `a, b := x, y` then `a, b = p, q` gives two
// texts, not four. A read inside another variable's value still chooses alone, as above. Where a
// value names its own variable (x = x + y, x += y), that name is each value given to it before in
// the source where the code cannot run the assignment again after a later one; inside a loop or a
// function literal the variable is declared outside, and in a function with a goto, it is every
// value of the variable, and a variable that so reads itself inside its own value has texts
// without end, so the walk fails the send.
//
// Every readable return of a string-producing walk function is expanded at a SQL send, including
// returns with no table text. A helper that returns "" or " or true" therefore yields two actual
// SQL texts, not a placeholder hiding a changed bound. String conversions are read when their
// source values are string-like. Unknown fields, indexed values, receives and external results
// refuse the send even beside a visible table. Numeric and boolean placeholders never supply a
// where clause, token range or limit to internal/textcheck's inventory rules.
//
// Some forms give a variable a value that is no expression the walk can read (unread): a write
// through its address (&x, or a method called on it that can write it), a write of its field or
// element, a function literal's parameter, a range's key over a collection that is no slice, array,
// string or count, the zero value of a type that is no string type, an assignment by an operator
// other than +=, ++ and --, and a comma-ok form's second value. Such a value is the variable's
// alone, as Go's blocks resolve the name (resolve), while the values the walk reads of variables of
// one name in one function all count, which only adds texts. The walk writes such a variable as the
// one part {name} only where every value it takes is of these forms and none can hold table text
// (writable, noTable): a range's index, a zero value, a comma-ok form's second value, an x++. Where
// a value of it can hold table text, a doubtful one (a write through its address, a write of its
// field, a function literal's parameter, a key of a map) among them, the walk fails at the send,
// naming the send and the place of the form; where the variable takes a value the walk reads beside
// values of these forms that hold no text, the walk fails at a send that is a statement, whose texts
// would write it two ways, and passes one that reads no table, since such a value holds no name.
//
// Package-level constants remain readable. A package-level string variable, including a named
// type whose underlying type is string, is refused unless its initializer is proved beyond linker
// -X (packageValueReason): it calls an actual function declared in the walked source, a function
// literal included, or reads another package variable (beyondLinkerX). A conversion of a constant
// is not such a call, and an unclassified initializer proves nothing. A variable with no
// initializer is refused too. Every input of an allowed initializer is read under these same
// rules, so a cached builder does not hide a replaceable string. A //go: line in either doc
// comment group of a variable declaration refuses that variable whatever its type: //go:embed,
// //go:linkname and other directives can give it a value outside the source. Collections with no
// directive keep the finite, read-only rules above.
//
// Any other package-level variable is read only where nothing in the walk's input writes it (findWrites).
// The walk finds each write by its place in every function body and package-level value of every
// file it reads, whatever holds it: a function declaration, an init function, a function literal at
// any depth or a package-level initializer, of the variable's package or of another. It counts a
// write by name, the variable's identifier in its own package or a selector of it through an
// import's name or alias, whether or not a local shadows that name, so a refusal can be too wide
// and never too narrow: an assignment (=, :=, += and the other operators) or an x++ or x-- whose
// left side roots in the variable, a range that gives it a value with =, an & of it, and a selector
// of it, each method call among them but one that gets a copy (copiesReceiver). Each write fails
// each send that reads the variable, naming the send and the write's place, and, where the variable
// is of a type of numbers or booleans, such a send that is a statement alone.
//
// Helper parameters are validated at their callers, with every argument bound to its parameter.
// Method receivers take the value the call is made on, and a receiver's declared source type
// resolves its method (callee). A receiver sent without a caller binding remains unknown.
// A helper used as a function or method value, or in a call the walk cannot resolve, is also
// checked on its own (references). Its unbound text parameters then refuse its sends; a visible
// table prefix does not exempt them.
//
// Wherever the walk cannot read a use of table text into a statement, it fails, naming the place:
// the send whose text it cannot read (a read past maxDepth or through values that form a cycle,
// readings past maxCombinations, a helper that sends through itself, a variable of the forms
// above, a part that can hold any text), a fragment function's return it cannot read (a read past
// maxDepth), a call two methods could answer, or each unread use of a literal, constant, variable
// or fragment function (UnreadUses). Reads are tracked per use: a readable use elsewhere hides no
// unread use of the same text. This includes parameters given table text, and locals that depend on
// them, through nested calls.
package claimwalk

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Statement is one text a statement the walk found can send: the package (its directory under the
// root), the function that sends it (Type.Method for a method), its order among that function's
// statements, and its text as far as the source gives it: each part the walk cannot read is
// written {name}. A call that can send several texts is one Statement for each, alike but for
// the text, so one Key names them all.
type Statement struct {
	Package, Function string
	Order             int
	Text              string
	File              string
	Line              int
}

// Key is the statement's name as an inventory line writes it: package, function and order.
func (s Statement) Key() string {
	return s.Package + " " + s.Function + " " + strconv.Itoa(s.Order)
}

// Call is one call of a named method the walk was asked to find.
type Call struct {
	Package, Function, Method string
	File                      string
	Line                      int
}

// Declaration is one method declaration: its package, receiver type and name.
type Declaration struct {
	Package, Receiver, Name string
}

// Result is what one walk found: the statements that read the table at run time; the sends of a
// migration's SQL (migrationSent), each a Statement whose text is the one part {name.SQL}, which
// no reader of Statements or the Matcher sees; the calls of the methods it was asked to find; and
// every method declaration.
type Result struct {
	Statements   []Statement
	Migrations   []Statement
	Calls        []Call
	Declarations []Declaration
}

// Matcher names the statements of a walk that a statement sent at run time can be: a test that
// records what a store sends (a pgx tracer) holds each statement to its inventory line with it.
// A call that can send several texts that name the table is several Statements, one for each
// text, so a statement sent is held to the text of the form it was sent in. A fully read text of
// the same call that names no such relation is no Statement.
type Matcher struct {
	statements []Statement
	patterns   []*regexp.Regexp
}

// Unread is a part of a statement's text the walk could not read, as Statement.Text writes it:
// {name}, never empty, so SQL's empty array literal '{}' is none.
var Unread = regexp.MustCompile(`\{[^{}]+\}`)

// Matcher is a Matcher of r's statements.
func (r Result) Matcher() *Matcher {
	m := &Matcher{statements: r.Statements}
	for _, statement := range r.Statements {
		var pattern strings.Builder
		pattern.WriteString("^")
		last := 0
		for _, at := range Unread.FindAllStringIndex(statement.Text, -1) {
			pattern.WriteString(regexp.QuoteMeta(statement.Text[last:at[0]]))
			pattern.WriteString(".*?")
			last = at[1]
		}
		pattern.WriteString(regexp.QuoteMeta(statement.Text[last:]))
		pattern.WriteString("$")
		m.patterns = append(m.patterns, regexp.MustCompile(pattern.String()))
	}
	return m
}

// Match is each statement whose text is the whole of sql once sql is flattened as the walk
// flattens a text, each part the walk could not read standing for any text. Of a call's several
// texts, each is its own statement: one matches the form sql was sent in, and another only where
// its unread parts can stand for the difference.
func (m *Matcher) Match(sql string) []Statement {
	flat := flatten(sql)
	var found []Statement
	for i, pattern := range m.patterns {
		if pattern.MatchString(flat) {
			found = append(found, m.statements[i])
		}
	}
	return found
}

// Walk lists every statement of the daemon's source under root (the package's doc: the packages a
// main package of root's module reaches) that sends a fragment of table, every send of a
// migration's SQL, every call of a method named in methods, and every method declaration. It fails
// where root holds no go.mod or no main package (reachable), naming a send whose text it cannot
// read or that holds an unknown SQL-capable part (readSent, maxCombinations, templatesOf,
// writable), a fragment function's return it cannot read (fragmentReturns), a call two
// methods could answer (callee), and each use of table text it cannot read into a statement
// (UnreadUses). Reads are tracked per use, so a readable use elsewhere hides none. On UnreadUses
// alone the Result is still whole: every statement, migration, call and declaration the walk read.
// On any other error the Result is empty.
func Walk(root, table string, methods ...string) (Result, error) {
	w := &walker{
		relation:        regexp.MustCompile(`(?is)(?:\bfrom|\bjoin|\busing|\bupdate|\binto|,)\s+` + regexp.QuoteMeta(table) + `\b`),
		files:           token.NewFileSet(),
		constants:       map[string]ast.Expr{},
		short:           map[string]ast.Expr{},
		constPkg:        map[string]string{},
		constImports:    map[string]map[string]string{},
		externals:       map[string]int{},
		loaded:          map[string]bool{},
		packageVars:     map[string]bool{},
		packageVarShort: map[string]string{},
		varTypes:        map[string]ast.Expr{},
		directives:      map[string]*ast.Comment{},
		varDecls:        map[string]*ast.Ident{},
		written:         map[string][]packageWrite{},
		types:           map[string]ast.Expr{},
		typeShort:       map[string]string{},
		functions:       map[string]*function{},
		funcShort:       map[string]*function{},
		methodsNamed:    map[string][]*function{},
		methodsByName:   map[string][]*function{},
		scopes:          map[*function]*scope{},
		results:         map[funcResult][]ast.Expr{},
		resultOfs:       map[callResult]*resultOf{},
		held:            map[funcResult][]string{},
		collections:     map[*ast.Ident]*part{},
		packageSites:    map[string][]collectionSite{},
		aliasReturns:    map[*ast.Ident]bool{},
		resolved:        map[*ast.BlockStmt]map[*ast.Ident]*ast.Ident{},
		methods:         methods,
		read:            map[ast.Expr]bool{},
	}
	if err := w.parse(root); err != nil {
		return Result{}, err
	}
	w.findWrites()
	if err := w.classify(); err != nil {
		return Result{}, err
	}
	w.references()
	result, err := w.result()
	if err != nil {
		return Result{}, err
	}
	if err := w.fragmentParameters(); err != nil {
		return Result{}, err
	}
	if unread, err := w.unreadUses(); err != nil {
		return Result{}, err
	} else if unread != nil {
		return result, unread
	}
	return result, nil
}

type function struct {
	pkg, name, file string
	// recv is the method's receiver type and recvName the receiver's name, both "" for a function
	// that is no method.
	recv, recvName string
	decl           *ast.FuncDecl
	params         []string
	// strings marks the parameters of the type string and slices those of a type of strings in a
	// row ([]string, [n]string, ...string), whose elements a send can read; paramTypes is each
	// parameter's declared type and paramDecl the identifier that declares it; variadic is whether
	// the last parameter is a ...T.
	strings, slices map[string]bool
	paramTypes      map[string]ast.Expr
	paramDecl       map[string]*ast.Ident
	variadic        bool
	// imports is each import of the function's file by the name the file gives it.
	imports map[string]string
	// helper: the parameters whose text the function sends, by position, and each send that sends
	// them (helperOf).
	helperParams []int
	sends        []helperSend
	// ownsFragment: a send of the helper holds table text of its own, whatever it is handed.
	ownsFragment bool
	// templates are the complete texts the helper sends, with each string parameter written
	// {name} and each []string element {name[]}. templating detects recursion; templated marks
	// the cached result.
	templates             []template
	templating, templated bool
	// fragment: the function returns table text and sends nothing; returned is each text its call
	// can take (fragmentReturns, resultsAt).
	fragment bool
	returned []ast.Expr
	// fragmentParams marks incoming parameters that can receive table text, propagated only
	// after the statements are read so helper templates do not become extra statements.
	fragmentParams map[string]bool
	// escaped is the first place the source names the function other than in a call the walk
	// reads (references), nil where it names it in such calls alone.
	escaped ast.Node
	// declOf is each identifier of a variable the function declares, where declared and where
	// used, by the identifier that declares it (resolve); typeOf is the type the source writes for
	// a variable, by that identifier; decls is each declaration in the function by name
	// (declarationsIn); unstable is each variable name whose value can change between two reads
	// of one evaluation; correlated is each local's group of locals that every statement gives
	// values together (correlated); parents is each node's parent. Each is made with its scope.
	declOf     map[*ast.Ident]*ast.Ident
	typeOf     map[*ast.Ident]ast.Expr
	decls      *declarations
	unstable   map[string]bool
	correlated map[string]string
	parents    map[ast.Node]ast.Node
}

type sourceFile struct {
	pkg, path string
	tree      *ast.File
	// imports is each import of the file by the name the file gives it (importsOf).
	imports map[string]string
}

type walker struct {
	relation *regexp.Regexp
	files    *token.FileSet
	// module is the module path of root's go.mod, and parsed each file of a package the walk reads
	// (reachable).
	module string
	parsed []sourceFile
	// constants keys each package-level constant and variable that has a value by package and
	// name, a string variable declared with none its "" among them; short and constPkg key them by
	// the package's last path element, as another package names them (record.X), and constPkg is
	// the package a short key's value is of. constImports is the imports of the file that declares
	// each value or type, used to resolve its expressions and named types (constScope, stringTypeIn).
	constants    map[string]ast.Expr
	short        map[string]ast.Expr
	constPkg     map[string]string
	constImports map[string]map[string]string
	// replacements is each module the module's go.mod replaces with a local directory, by module
	// path, that directory by its absolute path (readModule). externals counts the declarations of
	// each constant of a package such a directory holds, by import path and name, and loaded marks
	// each import path whose constants were read (loadExternal).
	replacements map[string]string
	externals    map[string]int
	loaded       map[string]bool
	// packageVars is each package-level variable by package and name, packageVarShort the same key
	// by the package's last path element and name, varTypes the type each package-level variable
	// or constant declares, an implicitly repeated constant the type it repeats, nil where it
	// declares none (receiverType), and written each write of one in the walk's input, found by
	// name (findWrites), after which the walk reads none of its values.
	packageVars     map[string]bool
	packageVarShort map[string]string
	varTypes        map[string]ast.Expr
	written         map[string][]packageWrite
	// directives is the first //go: line in each variable declaration's doc comment groups.
	// varDecls holds the identifier that declares each package variable.
	directives map[string]*ast.Comment
	varDecls   map[string]*ast.Ident
	// types is each package-level type's declared type by package and name, and typeShort that key
	// by the package's last path element and name (isStringType).
	types     map[string]ast.Expr
	typeShort map[string]string
	// functions keys each function that is no method by package and name, and funcShort by its
	// package's last path element and name; methodsNamed is each method of a package by package
	// and name, whatever its receiver type (callee), and methodsByName each method of any package
	// by its name (references).
	functions     map[string]*function
	funcShort     map[string]*function
	methodsNamed  map[string][]*function
	methodsByName map[string][]*function
	scopes        map[*function]*scope
	// results is each text a function gives each of its results (resultsAt), and resultOfs each
	// result of a call of several results as a value (resultOf), each made once.
	results   map[funcResult][]ast.Expr
	resultOfs map[callResult]*resultOf
	// held is the parameters each result of a function holds (heldParams), collections why a
	// collection variable's elements cannot be read, nil where they can (collectionWritten), and
	// aliasReturns whether a function only returns its collection parameter (returnsOnlyAlias),
	// each made once. resolved is the declarations of each body the interpreter runs (interpretCall).
	held         map[funcResult][]string
	collections  map[*ast.Ident]*part
	aliasReturns map[*ast.Ident]bool
	resolved     map[*ast.BlockStmt]map[*ast.Ident]*ast.Ident
	// packageSites is each use that can share a package-level collection's elements, by the
	// collection (packageCollectionSites), each made once. imports is each package of the module
	// that each package's non-test files import (reachable).
	packageSites map[string][]collectionSite
	imports      map[string][]string
	order        []*function
	methods      []string
	// read is each expression textOf visited while reading a Statement's text, per use rather
	// than per shared value, including uses inside constants, locals, fragments and helpers.
	read map[ast.Expr]bool
}

// maxDepth bounds the walk's descent into one expression and the values it reads. A descent past
// it fails the walk, naming the send (unreadable).
const maxDepth = 64

// maxCombinations bounds the readings of one send's text: the combinations of a value for each
// variable the text reads in each evaluation, of a return for each call of a function whose returns
// it reads, of an element for each range, and of a template for the helper it goes through
// (reading). A send past it fails the walk, naming the send and the count: its texts are more than
// a reader can hold each to an index, and their count grows with each value a function adds. The
// count stops at maxCombinations², so such a send cannot hold the walk.
const maxCombinations = 64

// The one value type whose field the walk lists as a migration (migrationSent): the SQL of a
// migrations.Migration, the type internal/store/migrations declares for each migration the binary
// embeds.
const (
	migrationPackage = "internal/store/migrations"
	migrationType    = "Migration"
	migrationField   = "SQL"
)

// unreadable is why the walk cannot read a text, as the send or return the text is of completes the
// sentence (atSend): its read descends past maxDepth, or a local's values form a cycle.
type unreadable string

func (u unreadable) Error() string { return string(u) }

var tooDeep = unreadable(fmt.Sprintf("whose read descends past maxDepth (%d) expressions and values", maxDepth))

// errVoid ends a reading in which a range takes an element of a collection that holds none: the
// code sends no text there, so the reading is no text of the send.
var errVoid = errors.New("a reading of a range over no element")

// atSend is err as the walk reports it: an unreadable reason completes a sentence that names s's
// function and the send or return at `at` (verb), and any other error, which names its own site, is
// kept as it is.
func (w *walker) atSend(s *scope, at ast.Node, verb string, err error) error {
	var reason unreadable
	if !errors.As(err, &reason) {
		return err
	}
	position := w.files.Position(at.Pos())
	return fmt.Errorf("%s %s %s at %s:%d a text %s", s.fn.pkg, s.fn.name, verb, position.Filename, position.Line, reason)
}

// packageScope is the scope a package-level constant's value is read in.
func packageScope(pkg string) *scope {
	return &scope{fn: &function{pkg: pkg, strings: map[string]bool{}}, locals: map[string][]*value{}}
}

// constScope is the scope the value of key, a package-level constant or variable by package (or
// import path) and name, is read in: its package's, with the imports of the file that declares it,
// so a selector in the value resolves through that file's imports.
func (w *walker) constScope(key string) *scope {
	s := packageScope(key[:strings.LastIndex(key, ".")])
	s.fn.imports = w.constImports[key]
	return s
}

// parse reads root's module path, parses each non-test Go file under root, and declares the files
// of each package a main package reaches (reachable).
func (w *walker) parse(root string) error {
	module, replacements, err := readModule(root)
	if err != nil {
		return err
	}
	w.module, w.replacements = module, replacements
	var files []sourceFile
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); name == "testdata" || name == "node_modules" || name == "vendor" || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(w.files, path, nil, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		files = append(files, sourceFile{pkg: filepath.ToSlash(rel), path: path, tree: file, imports: importsOf(file)})
		return nil
	})
	if err != nil {
		return err
	}
	reached, err := w.reachable(root, files)
	if err != nil {
		return err
	}
	for _, file := range files {
		if reached[file.pkg] {
			w.parsed = append(w.parsed, file)
			w.declare(file)
		}
	}
	// A parameter or a receiver of a string type, one the source declares among them, holds text
	// (paramsIn); the types are known once every file is declared.
	for _, f := range w.order {
		for name, t := range f.paramTypes {
			f.strings[name] = w.isStringType(f.pkg, t, 0)
		}
	}
	return nil
}

// readModule is the module path root's go.mod names, and each module it replaces with a local
// directory (a path beginning ./ or ../, or an absolute one), by module path, that directory by its
// absolute path: the source of the constants a package of that module declares (loadExternal). A
// replacement by another module and version is no directory.
func readModule(root string) (string, map[string]string, error) {
	raw, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", nil, fmt.Errorf("read the module of %s, whose main packages and the packages they import are the source the walk reads: %w", root, err)
	}
	module := ""
	replacements := map[string]string{}
	inReplace := false
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if comment := strings.Index(line, "//"); comment >= 0 {
			line = strings.TrimSpace(line[:comment])
		}
		if rest, ok := strings.CutPrefix(line, "module"); ok && module == "" && rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
			module = strings.Trim(strings.TrimSpace(rest), `"`)
			continue
		}
		if rest, ok := strings.CutPrefix(line, "replace"); ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '(') {
			rest = strings.TrimSpace(rest)
			if rest == "(" {
				inReplace = true
				continue
			}
			line = rest
		} else if inReplace && line == ")" {
			inReplace = false
			continue
		} else if !inReplace {
			continue
		}
		old, replaced, ok := strings.Cut(line, "=>")
		oldFields, newFields := strings.Fields(old), strings.Fields(replaced)
		if !ok || len(oldFields) == 0 || len(newFields) != 1 {
			continue
		}
		dir := strings.Trim(newFields[0], `"`)
		if !strings.HasPrefix(dir, "./") && !strings.HasPrefix(dir, "../") && !filepath.IsAbs(dir) {
			continue
		}
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(root, filepath.FromSlash(dir))
		}
		replacements[strings.Trim(oldFields[0], `"`)] = dir
	}
	if module == "" {
		return "", nil, fmt.Errorf("%s names no module", filepath.Join(root, "go.mod"))
	}
	return module, replacements, nil
}

// externalConstant is the key, by import path and name, of the constant x, read in s, names in a
// package outside the module that a local replacement holds (readModule, loadExternal), "" where it
// names none: a variable, which any code can write, a function, a constant declared in more than
// one file (such as two build-tagged variants), and any name of a package no local replacement
// holds stay parts the walk cannot read. Such a package's sends are no source of the walk.
func (w *walker) externalConstant(s *scope, x *ast.SelectorExpr) string {
	p, ok := x.X.(*ast.Ident)
	if !ok || s.fn.declOf[p] != nil {
		return ""
	}
	path, ok := s.fn.imports[p.Name]
	if !ok || path == w.module || strings.HasPrefix(path, w.module+"/") {
		return ""
	}
	w.loadExternal(path)
	if key := path + "." + x.Sel.Name; w.externals[key] == 1 {
		return key
	}
	return ""
}

// loadExternal reads, once, the constants of the non-test files of the package at import path,
// where a local replacement of its module holds it: each with its value and its file's imports,
// an implicitly repeated one with the expressions it repeats. A directory or file it cannot read
// gives no constant, so a value of it stays a part the walk cannot read.
func (w *walker) loadExternal(path string) {
	if w.loaded[path] {
		return
	}
	w.loaded[path] = true
	module := ""
	for replaced := range w.replacements {
		if (path == replaced || strings.HasPrefix(path, replaced+"/")) && len(replaced) > len(module) {
			module = replaced
		}
	}
	if module == "" {
		return
	}
	dir := filepath.Join(w.replacements[module], filepath.FromSlash(strings.TrimPrefix(path, module)))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(w.files, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		imports := importsOf(file)
		for _, decl := range file.Decls {
			d, ok := decl.(*ast.GenDecl)
			if !ok || d.Tok != token.CONST {
				continue
			}
			var repeated []ast.Expr
			for _, spec := range d.Specs {
				v, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				values := v.Values
				if len(values) == 0 {
					values = repeated
				}
				repeated = values
				if len(values) != len(v.Names) {
					continue
				}
				for i, constant := range v.Names {
					key := path + "." + constant.Name
					w.externals[key]++
					w.constants[key] = values[i]
					w.constImports[key] = imports
				}
			}
		}
	}
}

// importsOf is each import of file by the name file gives it: its own name, else the last element
// of its path.
func importsOf(file *ast.File) map[string]string {
	imports := map[string]string{}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := path[strings.LastIndex(path, "/")+1:]
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imports[name] = path
	}
	return imports
}

// reachable is each package of files that a main package of the module reaches: each main package,
// and each package of the module that a non-test file of a reached package imports. It fails where
// files hold no main package, since a walk of none would read nothing and pass.
func (w *walker) reachable(root string, files []sourceFile) (map[string]bool, error) {
	imported := map[string][]string{}
	var queue []string
	for _, file := range files {
		if file.tree.Name.Name == "main" {
			queue = append(queue, file.pkg)
		}
		for _, spec := range file.tree.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			switch {
			case path == w.module:
				imported[file.pkg] = append(imported[file.pkg], ".")
			case strings.HasPrefix(path, w.module+"/"):
				imported[file.pkg] = append(imported[file.pkg], strings.TrimPrefix(path, w.module+"/"))
			}
		}
	}
	if len(queue) == 0 {
		return nil, fmt.Errorf("%s holds no main package of the module %s: the walk reads the packages a main package imports, directly or through others, so it would read none", root, w.module)
	}
	reached := map[string]bool{}
	for len(queue) > 0 {
		pkg := queue[0]
		queue = queue[1:]
		if !reached[pkg] {
			reached[pkg] = true
			queue = append(queue, imported[pkg]...)
		}
	}
	w.imports = imported
	return reached, nil
}

// declare keys file's package-level types, constants, variables and functions.
func (w *walker) declare(file sourceFile) {
	pkg := file.pkg
	last := pkg[strings.LastIndex(pkg, "/")+1:]
	for _, decl := range file.tree.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			// repeated is the values an implicitly repeated constant repeats, and repeatedType the
			// type: the last given in d.
			var repeated []ast.Expr
			var repeatedType ast.Expr
			for _, spec := range d.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					w.types[pkg+"."+spec.Name.Name] = spec.Type
					w.typeShort[last+"."+spec.Name.Name] = pkg + "." + spec.Name.Name
					w.constImports[pkg+"."+spec.Name.Name] = file.imports
				case *ast.ValueSpec:
					values, typ := spec.Values, spec.Type
					if d.Tok == token.CONST {
						if len(values) == 0 {
							values, typ = repeated, repeatedType
						}
						repeated, repeatedType = values, typ
					}
					given := w.givenBy(pkg, len(spec.Names), values)
					for i, name := range spec.Names {
						w.varTypes[pkg+"."+name.Name] = typ
						w.constImports[pkg+"."+name.Name] = file.imports
						if d.Tok == token.VAR {
							w.packageVars[pkg+"."+name.Name] = true
							w.packageVarShort[last+"."+name.Name] = pkg + "." + name.Name
							w.varDecls[pkg+"."+name.Name] = name
							for _, group := range []*ast.CommentGroup{d.Doc, spec.Doc} {
								if group == nil {
									continue
								}
								for _, comment := range group.List {
									if strings.HasPrefix(comment.Text, "//go:") && w.directives[pkg+"."+name.Name] == nil {
										w.directives[pkg+"."+name.Name] = comment
									}
								}
							}
						}
						var value ast.Expr
						switch {
						case len(spec.Values) == 0 && d.Tok == token.VAR && isString(spec.Type):
							value = &ast.BasicLit{ValuePos: name.Pos(), Kind: token.STRING, Value: `""`}
						case len(given[i]) == 1:
							value = given[i][0]
						}
						if value != nil {
							w.constants[pkg+"."+name.Name] = value
							w.short[last+"."+name.Name] = value
							w.constPkg[last+"."+name.Name] = pkg
						}
					}
				}
			}
		case *ast.FuncDecl:
			f := &function{pkg: pkg, name: d.Name.Name, file: file.path, decl: d, strings: map[string]bool{}, slices: map[string]bool{},
				paramTypes: map[string]ast.Expr{}, paramDecl: map[string]*ast.Ident{}, imports: file.imports}
			f.recv, f.recvName = receiver(d)
			if f.recvName != "" {
				f.paramTypes[f.recvName] = d.Recv.List[0].Type
			}
			if f.recv != "" {
				f.name = f.recv + "." + d.Name.Name
			}
			for _, field := range d.Type.Params.List {
				for _, name := range field.Names {
					f.params = append(f.params, name.Name)
					f.strings[name.Name] = isString(field.Type)
					f.slices[name.Name] = isStrings(field.Type)
					f.paramTypes[name.Name] = field.Type
					f.paramDecl[name.Name] = name
				}
				if len(field.Names) == 0 {
					f.params = append(f.params, "_")
				}
				_, f.variadic = field.Type.(*ast.Ellipsis)
			}
			if d.Recv == nil {
				w.functions[pkg+"."+d.Name.Name] = f
				w.funcShort[last+"."+d.Name.Name] = f
			} else {
				w.methodsNamed[pkg+"."+d.Name.Name] = append(w.methodsNamed[pkg+"."+d.Name.Name], f)
				w.methodsByName[d.Name.Name] = append(w.methodsByName[d.Name.Name], f)
			}
			w.order = append(w.order, f)
		}
	}
}

// receiver is d's receiver type and the receiver's name, "" for each d lacks.
func receiver(d *ast.FuncDecl) (typ, name string) {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return "", ""
	}
	field := d.Recv.List[0]
	if len(field.Names) > 0 {
		name = field.Names[0].Name
	}
	t := field.Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	switch generic := t.(type) {
	case *ast.IndexExpr:
		t = generic.X
	case *ast.IndexListExpr:
		t = generic.X
	}
	if ident, ok := t.(*ast.Ident); ok {
		typ = ident.Name
	}
	return typ, name
}

// isString is whether t is the type string.
func isString(t ast.Expr) bool {
	ident, ok := t.(*ast.Ident)
	return ok && ident.Name == "string"
}

// isStrings is whether t is a type of strings in a row: []string, [n]string or ...string.
func isStrings(t ast.Expr) bool {
	switch x := t.(type) {
	case *ast.ArrayType:
		return isString(x.Elt)
	case *ast.Ellipsis:
		return isString(x.Elt)
	}
	return false
}

// sendMethods are the calls that send a statement.
var sendMethods = map[string]bool{"Query": true, "QueryRow": true, "Exec": true}

// scope is one function's view of its variables (the package's doc): each local, parameter and
// named result, by name, holds every value the function gives it, in source order. A parameter's
// incoming value comes first, its own name, which a call whose returns a text reads takes as the
// caller's argument and any other read writes {name}; a receiver's likewise. A named result holds
// its zero value, "" for a string type, and each value a return gives it, a closure's where the
// closure is written. Then each `:=`, `=` and `var x = ...`, the zero value for `var x T` with none,
// the repeated expression for an implicitly repeated constant, `x + y` for `x += y`, result i of a
// call of several results for the i-th variable a multiple assignment gives from it (resultOf), for
// a comma-ok form the value its one-value form gives (and T's zero value for `v.(T)`), for a range's
// value variable each element of its collection (elementOf), and for each form that gives no
// expression the walk reads an unread value (unread). A value given to a name the function does not
// declare that names a package-level variable is no local's: it is a write of that variable, which
// findWrites finds by name. Where a value names its own local (x = x + y, x += y), that name is each
// value the local was given before it, where the assignment cannot run again after a later one, or
// every value of the local where it can (before -1); where the local was given none, it is what the
// name is outside the locals: a parameter's incoming value, which is how its first value reads, or a
// constant. The walk reads no control flow, so each value given anywhere in the function, in a
// closure, a deferred one among them, in any branch or case, or to a shadowing name alike, is a
// value the local can hold at a send. A call whose returns the text reads is read in a scope of its
// own (id): caller is the calling scope, call the call, at the evaluation of the caller the call is
// in, and args the argument it gives each parameter, read the first time the call's text reads that
// parameter and kept in env. self and before are, in a value, its local and how many values that
// local was given before it.
type scope struct {
	fn     *function
	locals map[string][]*value
	caller *scope
	call   *ast.CallExpr
	args   map[string]ast.Expr
	env    map[string]string
	id     int
	at     int
	self   string
	before int
}

// value is one value a function gives a local: the expression, the local, how many values the
// function gave the local before it, which a read of the local's own name in expr can take (-1
// for every value, where the assignment can run again after a later one), the identifier that
// declares the variable it is given to (resolve), nil where none does, and the node that gives it
// (from): the assignment or declaration, or the form of an unread value; nil for a parameter's
// incoming value and a result's zero value.
type value struct {
	expr   ast.Expr
	local  string
	before int
	decl   *ast.Ident
	from   ast.Node
}

// valuesOf is the values name can hold where s reads it: in a value of name, those given before it,
// or every one where that value can be given again after them.
func (s *scope) valuesOf(name string) []*value {
	values := s.locals[name]
	if name == s.self && s.before >= 0 {
		values = values[:s.before]
	}
	return values
}

// valuesFor is the values s reads for x, a use of a local's name (valuesOf), and the name a
// reading's choice keys them by: each value of that name the walk reads, a shadowed variable's as
// well, since such a value only adds texts, and the unread values of the variable x denotes alone,
// since another variable's would fail a send that never reads it. Where it holds an unread value,
// the key names that variable too.
func (s *scope) valuesFor(x *ast.Ident) ([]*value, string) {
	values := s.valuesOf(x.Name)
	if !slices.ContainsFunc(values, func(v *value) bool { _, ok := v.expr.(*unread); return ok }) {
		return values, x.Name
	}
	decl := s.fn.declOf[x]
	var kept []*value
	for _, v := range values {
		if _, ok := v.expr.(*unread); !ok || v.decl == nil || decl == nil || v.decl == decl {
			kept = append(kept, v)
		}
	}
	return kept, fmt.Sprintf("%s@%p", x.Name, decl)
}

// in is s as v's expression reads it.
func (s *scope) in(v *value) *scope {
	view := *s
	view.self, view.before = v.local, v.before
	return &view
}

// unread is a value a form gives a variable that is no expression the walk reads (the package's
// doc): Expr is where the form gives it, form names the form, from is each expression the value is
// drawn from, and typ the type of a zero value. A doubtful value comes from code the walk does not
// read as giving it, a write through the variable's address, a write of its field or element, a
// function literal's call, or a map's key, so it can hold any text; a value with neither from nor
// doubt, a zero value, a range's index or a comma-ok form's second value, holds no table text.
type unread struct {
	ast.Expr
	form  string
	from  []ast.Expr
	typ   ast.Expr
	doubt bool
}

// elementOf is the value a range gives its value variable, name: each element of the collection
// Expr that the walk can read (elementsOf), one element in one evaluation.
type elementOf struct {
	ast.Expr
	name string
}

// element is one element of a collection, or one value of a field: expr, read in s, of the type typ
// where the source writes one; or, where expr is nil, text: a part the walk cannot read, whose part
// is why it can hold any text, or a helper's []string parameter's element {name[]}, which each call
// of the helper fills (text), with no part.
type element struct {
	s    *scope
	expr ast.Expr
	typ  ast.Expr
	text string
	part *part
}

// part is a part of a text the walk writes {name} and cannot read, which can hold any text: its
// name as the text writes it, the form that gives it, and where that form is.
type part struct {
	name string
	form string
	at   ast.Node
}

// template is one text a helper sends its parameters in (templatesOf), and the first part of it that
// can hold any text, nil where none does.
type template struct {
	text string
	part *part
	// beside is why the text fails where the send is a statement (writable), named at its send.
	beside error
}

// resultOf is result index of call, a call of several results, as a multiple assignment from it
// (a, err := f()) or a call it gives all its arguments (g(f())) takes it.
type resultOf struct {
	*ast.CallExpr
	index int
}

// ofSend is whether r is a result of a send, rows, a command tag or an error, which is no text.
func (r *resultOf) ofSend(w *walker, s *scope) bool {
	_, send := w.sqlArgument(s, r.CallExpr)
	return send
}

// funcResult is result index of a function, callResult result index of a call.
type (
	funcResult struct {
		f     *function
		index int
	}
	callResult struct {
		call  *ast.CallExpr
		index int
	}
)

// packageWrite is a write of a package-level variable (findWrites), the form at `at`, in fn: the
// function, or the package-level declaration (eachScope), that holds it.
type packageWrite struct {
	fn *function
	at ast.Node
}

// visited is each value, call result and package-level variable a read went through, each read
// once.
type visited map[any]bool

// nesting is where a node of a function is among the loops and function literals around it: a
// value given inside more of them than its variable is declared in can be given again after any
// other (repeatable), and one given inside more function literals can be given between two reads
// of one evaluation (unstable).
type nesting struct{ loops, literals int }

func (w *walker) scopeOf(f *function) *scope {
	if cached, ok := w.scopes[f]; ok {
		return cached
	}
	s := &scope{fn: f, locals: map[string][]*value{}}
	w.scopes[f] = s
	if f.decl.Body == nil {
		return s
	}
	f.declOf = resolve(f.decl)
	f.decls = declarationsIn(f.decl)
	f.typeOf = map[*ast.Ident]ast.Expr{}
	f.unstable = map[string]bool{}
	f.parents = map[ast.Node]ast.Node{}
	// hasGoto: a goto can run any statement again, so every value of f can be given again. repeats
	// is the values each implicitly repeated constant of f repeats.
	hasGoto := false
	repeats := map[*ast.ValueSpec][]ast.Expr{}
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BranchStmt:
			hasGoto = hasGoto || x.Tok == token.GOTO
		case *ast.GenDecl:
			if x.Tok == token.CONST {
				var last []ast.Expr
				for _, spec := range x.Specs {
					if v, ok := spec.(*ast.ValueSpec); ok {
						if len(v.Values) > 0 {
							last = v.Values
						} else {
							repeats[v] = last
						}
					}
				}
			}
		}
		return true
	})
	// stack is each node the inspection is inside, for the function a return is of and the loops
	// and literals around a value; declared is where each variable is declared.
	var stack []ast.Node
	declared := map[*ast.Ident]nesting{}
	// around is where the inspection is (nesting): each loop whose repeated part, and each function
	// literal, holds the node it is at, and, for own, the range or literal that node is, which
	// declares the variables it gives values.
	around := func(own bool) nesting {
		var at nesting
		for i := 0; i+1 < len(stack); i++ {
			switch parent := stack[i].(type) {
			case *ast.ForStmt:
				if stack[i+1] != ast.Node(parent.Init) {
					at.loops++
				}
			case *ast.RangeStmt:
				if stack[i+1] != ast.Node(parent.X) {
					at.loops++
				}
			case *ast.FuncLit:
				at.literals++
			}
		}
		if own && len(stack) > 0 {
			switch stack[len(stack)-1].(type) {
			case *ast.RangeStmt:
				at.loops++
			case *ast.FuncLit:
				at.literals++
			}
		}
		return at
	}
	// give gives the variable id names, where declared or used, the value expr, which the node
	// giving gives (value.from).
	var giving ast.Node
	give := func(id *ast.Ident, expr ast.Expr) {
		if id.Name == "_" {
			return
		}
		decl := f.declOf[id]
		before := len(s.locals[id.Name])
		if decl == id {
			if _, ok := declared[id]; !ok {
				declared[id] = around(true)
			}
		} else if decl != nil {
			at, of := around(false), declared[decl]
			if at.literals > of.literals {
				f.unstable[id.Name] = true
			}
			if hasGoto || at.loops > of.loops || at.literals > of.literals {
				before = -1
			}
		}
		s.locals[id.Name] = append(s.locals[id.Name], &value{expr: expr, local: id.Name, before: before, decl: decl, from: giving})
	}
	// doubt gives the variable id names a doubtful value of form once, at the form's first place.
	type doubtKey struct {
		decl       *ast.Ident
		name, form string
	}
	doubted := map[doubtKey]bool{}
	doubt := func(id *ast.Ident, at ast.Expr, form string) {
		f.unstable[id.Name] = true
		if key := (doubtKey{decl: f.declOf[id], name: id.Name, form: form}); !doubted[key] {
			doubted[key] = true
			give(id, &unread{Expr: at, form: form, doubt: true})
		}
	}
	// variable is the package-level variable e names, by package and name, "" where it names none:
	// a name no block of f declares, or another package's variable.
	variable := func(e ast.Expr) string { return w.packageVariable(f, e) }
	// root is the variable of f at the root of e, through its selectors, indexes, slices, stars and
	// parentheses, nil where e roots in none.
	root := func(e ast.Expr) *ast.Ident {
		for {
			switch x := e.(type) {
			case *ast.ParenExpr:
				e = x.X
			case *ast.SelectorExpr:
				e = x.X
			case *ast.IndexExpr:
				e = x.X
			case *ast.IndexListExpr:
				e = x.X
			case *ast.SliceExpr:
				e = x.X
			case *ast.StarExpr:
				e = x.X
			case *ast.Ident:
				if f.declOf[x] != nil {
					return x
				}
				return nil
			default:
				return nil
			}
		}
	}
	// assign gives the variable target names each of values; a write of a field, an element or
	// through a pointer gives its root variable a doubtful value. A package-level variable takes
	// none: findWrites counts the assignment as a write of it.
	assign := func(target ast.Expr, values ...ast.Expr) {
		if variable(target) != "" {
			return
		}
		if ident, ok := ast.Unparen(target).(*ast.Ident); ok {
			for _, v := range values {
				give(ident, v)
			}
			return
		}
		if id := root(target); id != nil {
			doubt(id, target, "a write of its field or element")
		}
	}
	// A parameter's or receiver's incoming value is its own name, read with no value before it.
	for _, list := range []*ast.FieldList{f.decl.Recv, f.decl.Type.Params} {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			for _, name := range field.Names {
				f.typeOf[name] = field.Type
				incoming := &ast.Ident{NamePos: name.Pos(), Name: name.Name}
				f.declOf[incoming] = name
				give(name, incoming)
			}
		}
	}
	w.giveZeros(f.pkg, f.decl.Type, give)
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if len(stack) > 0 {
			f.parents[n] = stack[len(stack)-1]
		}
		stack = append(stack, n)
		giving = n
		switch a := n.(type) {
		case *ast.FuncLit:
			for _, field := range a.Type.Params.List {
				for _, name := range field.Names {
					f.typeOf[name] = field.Type
					doubt(name, name, "a parameter of a function literal, whose calls the walk does not read")
				}
			}
			w.giveZeros(f.pkg, a.Type, give)
		case *ast.ReturnStmt:
			t := f.decl.Type
			for i := len(stack) - 1; i >= 0; i-- {
				if lit, ok := stack[i].(*ast.FuncLit); ok {
					t = lit.Type
					break
				}
			}
			fields := resultFields(t)
			for i, field := range fields {
				if field.name == nil || len(a.Results) == 0 {
					continue
				}
				returned := w.returnedAt(f.pkg, a, fields, i)
				if ident, ok := returned.(*ast.Ident); returned == nil || (ok && f.declOf[ident] == field.name) {
					continue
				}
				give(field.name, returned)
			}
		case *ast.AssignStmt:
			given := w.givenBy(f.pkg, len(a.Lhs), a.Rhs)
			for i, lhs := range a.Lhs {
				switch a.Tok {
				case token.DEFINE, token.ASSIGN:
					if ident, ok := lhs.(*ast.Ident); ok && a.Tok == token.DEFINE && f.declOf[ident] == ident && len(a.Rhs) == len(a.Lhs) {
						if lit, ok := ast.Unparen(a.Rhs[i]).(*ast.CompositeLit); ok && lit.Type != nil {
							f.typeOf[ident] = lit.Type
						}
					}
					assign(lhs, given[i]...)
				case token.ADD_ASSIGN:
					assign(lhs, &ast.BinaryExpr{X: lhs, OpPos: a.TokPos, Op: token.ADD, Y: a.Rhs[i]})
				default:
					assign(lhs, &unread{Expr: a.Rhs[i], form: "x " + a.Tok.String() + " y", from: []ast.Expr{lhs, a.Rhs[i]}})
				}
			}
		case *ast.IncDecStmt:
			assign(a.X, &unread{Expr: a.X, form: "x" + a.Tok.String(), from: []ast.Expr{a.X}})
		case *ast.ValueSpec:
			values := a.Values
			if len(values) == 0 {
				values = repeats[a]
			}
			given := w.givenBy(f.pkg, len(a.Names), values)
			for i, name := range a.Names {
				if a.Type != nil {
					f.typeOf[name] = a.Type
				}
				if len(values) == 0 {
					give(name, w.zeroOf(f.pkg, a.Type, name))
					continue
				}
				for _, v := range given[i] {
					give(name, v)
				}
			}
		case *ast.RangeStmt:
			if a.Tok == token.ILLEGAL {
				break
			}
			if a.Key != nil {
				key := &unread{Expr: a.X, form: "a range's index"}
				if !w.indexed(f, a.X) {
					key.form, key.doubt = "a range's key, or its element where it gives no value variable, which the walk does not read", true
				}
				assign(a.Key, key)
			}
			if a.Value != nil {
				if ident, ok := a.Value.(*ast.Ident); ok && a.Tok == token.DEFINE {
					f.typeOf[ident] = elementType(a.X)
				}
				assign(a.Value, &elementOf{Expr: a.X, name: exprName(a.Value)})
			}
		case *ast.UnaryExpr:
			if a.Op != token.AND {
				break
			}
			if id := root(a.X); id != nil {
				doubt(id, a, "a write through its address")
			}
		case *ast.SelectorExpr:
			id := root(a.X)
			if id == nil {
				break
			}
			call, called := f.parents[a].(*ast.CallExpr)
			called = called && call.Fun == ast.Expr(a)
			// A field read of a variable whose struct type the source writes changes nothing, and
			// neither does a call of a method whose value receiver gets a copy of the variable.
			if x, ok := a.X.(*ast.Ident); ok && !called && w.hasField(f.pkg, f.typeOf[f.declOf[x]], a.Sel.Name) {
				break
			}
			if called && w.copiesReceiver(f.pkg, f.imports, f.decls, a.X, a.Sel.Name) {
				break
			}
			doubt(id, a, "a method called on it, which can write it through its address")
		}
		return true
	})
	f.correlated = correlated(s)
	return s
}

// correlated is, by name, each local's group of locals that Go gives values together: each value
// of each of them comes, in the same order, from one assignment or declaration that gives every
// one of them a value, each value of one name is of its one declaration, and no function literal
// its declaration is outside gives it one (unstable). A read of each of them in one evaluation then
// holds the values one statement gave, so such reads take one choice, keyed by the group's sorted
// names. A value read inside another variable's value is an evaluation of its own and chooses
// alone, so a text built before a later assignment still mixes the old value with the new.
func correlated(s *scope) map[string]string {
	bySources := map[string][]string{}
	for name, values := range s.locals {
		if len(values) < 2 || s.fn.unstable[name] {
			continue
		}
		var sources strings.Builder
		seen := map[ast.Node]bool{}
		together := true
		for _, v := range values {
			_, assigned := v.from.(*ast.AssignStmt)
			_, declared := v.from.(*ast.ValueSpec)
			if !(assigned || declared) || v.decl == nil || v.decl != values[0].decl || seen[v.from] {
				together = false
				break
			}
			seen[v.from] = true
			fmt.Fprintf(&sources, "%p;", v.from)
		}
		if together {
			bySources[sources.String()] = append(bySources[sources.String()], name)
		}
	}
	groups := map[string]string{}
	for _, names := range bySources {
		if len(names) < 2 {
			continue
		}
		slices.Sort(names)
		key := strings.Join(names, ",")
		for _, name := range names {
			groups[name] = key
		}
	}
	return groups
}

// copiesReceiver is the one exception to the rule that a method call on a variable writes it (the
// package's doc): whether the call of the method name on x, read in package pkg in a file that
// imports imports, inside a function or package-level value whose declarations are decls, gets a
// copy of each variable x can name, so it writes none. For an identifier, that is each declaration
// of its name in decls and the package-level one in pkg; for a selector of an imported package's
// variable through a name decls does not declare, that variable's declaration. Each must write a
// type (declarationsIn, packageVarType) that the walk's input declares, by a name decls does not
// declare as a type of its own, that declares the method name directly with a value receiver
// (valueMethod) and has no method of that name with a pointer receiver (pointerMethod). A
// declaration that writes no type, or a type outside the input, a method promoted through an
// embedded field, a pointer receiver's, an unresolved one, any other x, and a name no declaration
// holds can write it.
func (w *walker) copiesReceiver(pkg string, imports map[string]string, decls *declarations, x ast.Expr, name string) bool {
	type declared struct {
		pkg string
		t   ast.Expr
	}
	var found []declared
	switch e := ast.Unparen(x).(type) {
	case *ast.Ident:
		for _, t := range decls.vars[e.Name] {
			if typ, ok := ast.Unparen(t).(*ast.Ident); ok && decls.types[typ.Name] {
				return false
			}
			found = append(found, declared{pkg: pkg, t: t})
		}
		key := pkg + "." + e.Name
		_, valued := w.varTypes[key]
		_, typed := w.types[key]
		switch {
		case w.packageVars[key]:
			found = append(found, declared{pkg: pkg, t: w.packageVarType(key)})
		case valued || typed || w.functions[key] != nil:
			return false
		}
	case *ast.SelectorExpr:
		key := w.variableIn(pkg, imports, nil, e)
		if p, ok := e.X.(*ast.Ident); !ok || key == "" || len(decls.vars[p.Name]) > 0 {
			return false
		}
		found = append(found, declared{pkg: key[:strings.LastIndex(key, ".")], t: w.packageVarType(key)})
	}
	for _, v := range found {
		if w.valueMethod(v.pkg, v.t, name) == nil || w.pointerMethod(v.pkg, v.t, name) {
			return false
		}
	}
	return len(found) > 0
}

// packageVarType is the type the declaration of the package-level variable key writes: the type
// it declares, or the type of the composite literal that is its value; nil where it writes none.
func (w *walker) packageVarType(key string) ast.Expr {
	if t := w.varTypes[key]; t != nil {
		return t
	}
	if lit, ok := ast.Unparen(w.constants[key]).(*ast.CompositeLit); ok {
		return lit.Type
	}
	return nil
}

// pointerMethod is whether package pkg declares a method name whose receiver is a pointer to t, a
// type of pkg.
func (w *walker) pointerMethod(pkg string, t ast.Expr, name string) bool {
	typ, ok := ast.Unparen(t).(*ast.Ident)
	if !ok {
		return false
	}
	for _, m := range w.methodsNamed[pkg+"."+name] {
		if m.decl.Recv == nil || len(m.decl.Recv.List) != 1 {
			continue
		}
		if star, ok := m.decl.Recv.List[0].Type.(*ast.StarExpr); ok {
			if recv, ok := star.X.(*ast.Ident); ok && recv.Name == typ.Name {
				return true
			}
		}
	}
	return false
}

// declarations is each declaration of a variable a function declaration or a package-level value
// holds, in any scope of it, by name (declarationsIn): vars is the type each declaration writes,
// nil where it writes none, and types each name it declares as a type, a local type or a type
// parameter, which hides the package's type of that name.
type declarations struct {
	vars  map[string][]ast.Expr
	types map[string]bool
}

// declarationsIn is each declaration root holds, a function declaration or a package-level value
// (declarations). A declaration writes a type where it is a receiver's, a parameter's or a named
// result's, of root's function or of a function literal in it, a var or const that writes one, or
// one whose value is a composite literal, whose type it writes. A `:=` with any other value, which
// counts as a declaration whether or not its block declares the name already, a range's variable
// and a type switch's write none.
func declarationsIn(root ast.Node) *declarations {
	d := &declarations{vars: map[string][]ast.Expr{}, types: map[string]bool{}}
	declare := func(name *ast.Ident, t ast.Expr) {
		if name.Name != "_" {
			d.vars[name.Name] = append(d.vars[name.Name], t)
		}
	}
	fields := func(list *ast.FieldList, types bool) {
		if list == nil {
			return
		}
		for _, field := range list.List {
			for _, name := range field.Names {
				if types {
					d.types[name.Name] = true
				} else {
					declare(name, field.Type)
				}
			}
		}
	}
	literal := func(values []ast.Expr, n, i int) ast.Expr {
		if len(values) != n {
			return nil
		}
		if lit, ok := ast.Unparen(values[i]).(*ast.CompositeLit); ok {
			return lit.Type
		}
		return nil
	}
	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			fields(x.Recv, false)
			fields(x.Type.TypeParams, true)
			if x.Recv != nil && len(x.Recv.List) == 1 {
				t := x.Recv.List[0].Type
				if star, ok := t.(*ast.StarExpr); ok {
					t = star.X
				}
				var params []ast.Expr
				switch generic := t.(type) {
				case *ast.IndexExpr:
					params = []ast.Expr{generic.Index}
				case *ast.IndexListExpr:
					params = generic.Indices
				}
				for _, param := range params {
					if id, ok := param.(*ast.Ident); ok {
						d.types[id.Name] = true
					}
				}
			}
			fields(x.Type.Params, false)
			fields(x.Type.Results, false)
		case *ast.FuncLit:
			fields(x.Type.Params, false)
			fields(x.Type.Results, false)
		case *ast.AssignStmt:
			if x.Tok != token.DEFINE {
				break
			}
			for i, lhs := range x.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					declare(id, literal(x.Rhs, len(x.Lhs), i))
				}
			}
		case *ast.RangeStmt:
			if x.Tok != token.DEFINE {
				break
			}
			for _, e := range []ast.Expr{x.Key, x.Value} {
				if id, ok := e.(*ast.Ident); ok {
					declare(id, nil)
				}
			}
		case *ast.ValueSpec:
			for i, name := range x.Names {
				t := x.Type
				if t == nil {
					t = literal(x.Values, len(x.Names), i)
				}
				declare(name, t)
			}
		case *ast.TypeSpec:
			d.types[x.Name.Name] = true
		}
		return true
	})
	return d
}

// valueMethod is the method name of the type t, which package pkg declares, whose receiver is a
// value of t itself, nil where t is no type pkg declares or it has no such method: a pointer
// receiver can write the value, and a generic type's receiver is no plain t.
func (w *walker) valueMethod(pkg string, t ast.Expr, name string) *function {
	typ, ok := ast.Unparen(t).(*ast.Ident)
	if !ok {
		return nil
	}
	if _, declared := w.types[pkg+"."+typ.Name]; !declared {
		return nil
	}
	for _, m := range w.methodsNamed[pkg+"."+name] {
		if m.decl.Recv == nil || len(m.decl.Recv.List) != 1 {
			continue
		}
		if recv, ok := m.decl.Recv.List[0].Type.(*ast.Ident); ok && recv.Name == typ.Name {
			return m
		}
	}
	return nil
}

// receiverType is the type the source declares for x, read in s, the value a method call is made
// on: a local's or parameter's written type (typeOf), a package-level constant's or variable's
// (declaredType), or the type of a conversion to a type of s's package (conversionType); nil for
// any other.
func (w *walker) receiverType(s *scope, x ast.Expr) ast.Expr {
	switch e := ast.Unparen(x).(type) {
	case *ast.Ident:
		if decl := s.fn.declOf[e]; decl != nil {
			return s.fn.typeOf[decl]
		}
		return w.declaredType(s.fn.pkg, e.Name)
	case *ast.CallExpr:
		if fun, ok := e.Fun.(*ast.Ident); ok && s.fn.declOf[fun] == nil {
			return w.conversionType(s.fn.pkg, e)
		}
	}
	return nil
}

// declaredType is the type the package-level constant or variable name of package pkg declares,
// or, for a constant that declares none, the type its value converts to (conversionType).
func (w *walker) declaredType(pkg, name string) ast.Expr {
	key := pkg + "." + name
	if t := w.varTypes[key]; t != nil {
		return t
	}
	if value, ok := w.constants[key]; ok && !w.packageVars[key] {
		return w.conversionType(pkg, value)
	}
	return nil
}

// conversionType is T where e is a conversion T(v) to a type T that package pkg declares, nil for
// any other e.
func (w *walker) conversionType(pkg string, e ast.Expr) ast.Expr {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil
	}
	if fun, ok := call.Fun.(*ast.Ident); ok {
		if _, declared := w.types[pkg+"."+fun.Name]; declared {
			return fun
		}
	}
	return nil
}

// receiverMethod is the method sel, read in s, calls with a value receiver (valueMethod) on a value
// whose type the source declares (receiverType), nil where sel selects from an imported package or
// names no such method.
func (w *walker) receiverMethod(s *scope, sel *ast.SelectorExpr) *function {
	if p, ok := sel.X.(*ast.Ident); ok && s.fn.declOf[p] == nil {
		if _, imported := s.fn.imports[p.Name]; imported {
			return nil
		}
	}
	return w.valueMethod(s.fn.pkg, w.receiverType(s, sel.X), sel.Sel.Name)
}

// elementType is the element type a range over x gives, where x is a slice, array or map literal.
func elementType(x ast.Expr) ast.Expr {
	if lit, ok := ast.Unparen(x).(*ast.CompositeLit); ok {
		switch t := lit.Type.(type) {
		case *ast.ArrayType:
			return t.Elt
		case *ast.MapType:
			return t.Value
		}
	}
	return nil
}

// numberTypes are Go's types of numbers and booleans, whose values' texts hold no name.
var numberTypes = map[string]bool{
	"bool": true, "byte": true, "rune": true, "uintptr": true, "float32": true, "float64": true, "complex64": true, "complex128": true,
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true, "uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
}

// indexed is whether a range over x, in f, gives its key variable an index or a count: x is a
// literal, a slice or array literal, a call of append, len or of make of a slice, or a variable whose
// written type is a slice, an array or a number.
func (w *walker) indexed(f *function, x ast.Expr) bool {
	switch c := ast.Unparen(x).(type) {
	case *ast.BasicLit:
		return true
	case *ast.CompositeLit:
		_, slice := c.Type.(*ast.ArrayType)
		return slice
	case *ast.CallExpr:
		fun, ok := c.Fun.(*ast.Ident)
		if !ok || f.declOf[fun] != nil || w.functions[f.pkg+"."+fun.Name] != nil {
			return false
		}
		switch fun.Name {
		case "append", "len":
			return true
		case "make":
			if len(c.Args) > 0 {
				_, slice := c.Args[0].(*ast.ArrayType)
				return slice
			}
		}
	case *ast.Ident:
		if decl := f.declOf[c]; decl != nil {
			switch t := f.typeOf[decl].(type) {
			case *ast.ArrayType, *ast.Ellipsis:
				return true
			case *ast.Ident:
				return numberTypes[t.Name] && t.Name != "bool"
			}
		}
	}
	return false
}

// structField is one field of a struct type: its name, an embedded field's type's, and its type.
type structField struct {
	name string
	typ  ast.Expr
}

// structFields is each field of t, in package pkg, in order, where t is a struct type, a pointer to
// one or a package-level type declared as one, and the package its fields' types are written in;
// none where t is no struct type the walk knows.
func (w *walker) structFields(pkg string, t ast.Expr, depth int) ([]structField, string) {
	if depth > maxDepth || t == nil {
		return nil, ""
	}
	switch x := ast.Unparen(t).(type) {
	case *ast.StarExpr:
		return w.structFields(pkg, x.X, depth+1)
	case *ast.StructType:
		var fields []structField
		for _, field := range x.Fields.List {
			if len(field.Names) == 0 {
				fields = append(fields, structField{name: embeddedName(field.Type), typ: field.Type})
			}
			for _, name := range field.Names {
				fields = append(fields, structField{name: name.Name, typ: field.Type})
			}
		}
		return fields, pkg
	case *ast.Ident:
		if declared, ok := w.types[pkg+"."+x.Name]; ok {
			return w.structFields(pkg, declared, depth+1)
		}
	case *ast.SelectorExpr:
		if p, ok := x.X.(*ast.Ident); ok {
			if key, ok := w.typeShort[p.Name+"."+x.Sel.Name]; ok {
				return w.structFields(key[:strings.LastIndex(key, ".")], w.types[key], depth+1)
			}
		}
	}
	return nil, ""
}

// embeddedName is the name of an embedded field of type t.
func embeddedName(t ast.Expr) string {
	switch x := t.(type) {
	case *ast.StarExpr:
		return embeddedName(x.X)
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.IndexExpr:
		return embeddedName(x.X)
	case *ast.IndexListExpr:
		return embeddedName(x.X)
	case *ast.Ident:
		return x.Name
	}
	return ""
}

// hasField is whether t, in package pkg, is a struct type the walk knows with a field named name
// (structFields).
func (w *walker) hasField(pkg string, t ast.Expr, name string) bool {
	fields, _ := w.structFields(pkg, t, 0)
	return slices.ContainsFunc(fields, func(field structField) bool { return field.name == name })
}

// resolve maps each identifier in d that names a variable d declares, where declared and where
// used, to the identifier that declares it, by Go's block scopes: d's receiver, parameters and
// named results and each function literal's, each `:=` name its block does not declare yet, each
// var and const, and a range's and a type switch's variables, each from where it is declared to
// its block's end. A name no block of d declares, a package-level one, maps to none.
func resolve(d *ast.FuncDecl) map[*ast.Ident]*ast.Ident {
	r := &resolver{of: map[*ast.Ident]*ast.Ident{}}
	r.open()
	r.fields(d.Recv)
	r.fields(d.Type.Params)
	r.fields(d.Type.Results)
	if d.Body != nil {
		r.stmts(d.Body.List)
	}
	return r.of
}

// resolver is resolve's state: the names each open block declares, innermost last, and each
// identifier resolved so far.
type resolver struct {
	blocks []map[string]*ast.Ident
	of     map[*ast.Ident]*ast.Ident
}

func (r *resolver) open() { r.blocks = append(r.blocks, map[string]*ast.Ident{}) }

func (r *resolver) close() { r.blocks = r.blocks[:len(r.blocks)-1] }

func (r *resolver) declare(id *ast.Ident) {
	if id.Name != "_" {
		r.blocks[len(r.blocks)-1][id.Name] = id
	}
	r.of[id] = id
}

func (r *resolver) fields(list *ast.FieldList) {
	if list == nil {
		return
	}
	for _, field := range list.List {
		for _, name := range field.Names {
			r.declare(name)
		}
	}
}

// expr resolves each name e uses, a selector's selected name aside, and opens a block for each
// function literal in it.
func (r *resolver) expr(e ast.Expr) {
	if e == nil {
		return
	}
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			r.open()
			r.fields(x.Type.Params)
			r.fields(x.Type.Results)
			r.stmts(x.Body.List)
			r.close()
			return false
		case *ast.SelectorExpr:
			r.expr(x.X)
			return false
		case *ast.Ident:
			for i := len(r.blocks) - 1; i >= 0; i-- {
				if declared, ok := r.blocks[i][x.Name]; ok {
					r.of[x] = declared
					break
				}
			}
		}
		return true
	})
}

func (r *resolver) stmts(list []ast.Stmt) {
	for _, s := range list {
		r.stmt(s)
	}
}

func (r *resolver) stmt(s ast.Stmt) {
	switch x := s.(type) {
	case *ast.BlockStmt:
		r.open()
		r.stmts(x.List)
		r.close()
	case *ast.ExprStmt:
		r.expr(x.X)
	case *ast.SendStmt:
		r.expr(x.Chan)
		r.expr(x.Value)
	case *ast.IncDecStmt:
		r.expr(x.X)
	case *ast.GoStmt:
		r.expr(x.Call)
	case *ast.DeferStmt:
		r.expr(x.Call)
	case *ast.ReturnStmt:
		for _, e := range x.Results {
			r.expr(e)
		}
	case *ast.LabeledStmt:
		r.stmt(x.Stmt)
	case *ast.AssignStmt:
		for _, e := range x.Rhs {
			r.expr(e)
		}
		for _, lhs := range x.Lhs {
			id, ok := lhs.(*ast.Ident)
			switch {
			case x.Tok != token.DEFINE || !ok:
				r.expr(lhs)
			case r.blocks[len(r.blocks)-1][id.Name] != nil:
				r.of[id] = r.blocks[len(r.blocks)-1][id.Name]
			default:
				r.declare(id)
			}
		}
	case *ast.DeclStmt:
		if d, ok := x.Decl.(*ast.GenDecl); ok {
			for _, spec := range d.Specs {
				if v, ok := spec.(*ast.ValueSpec); ok {
					r.expr(v.Type)
					for _, e := range v.Values {
						r.expr(e)
					}
					for _, name := range v.Names {
						r.declare(name)
					}
				}
			}
		}
	case *ast.IfStmt:
		r.open()
		r.stmt(x.Init)
		r.expr(x.Cond)
		r.stmt(x.Body)
		r.stmt(x.Else)
		r.close()
	case *ast.ForStmt:
		r.open()
		r.stmt(x.Init)
		r.expr(x.Cond)
		r.stmt(x.Post)
		r.stmt(x.Body)
		r.close()
	case *ast.RangeStmt:
		r.expr(x.X)
		r.open()
		for _, e := range []ast.Expr{x.Key, x.Value} {
			if id, ok := e.(*ast.Ident); ok && x.Tok == token.DEFINE {
				r.declare(id)
			} else {
				r.expr(e)
			}
		}
		r.stmt(x.Body)
		r.close()
	case *ast.SwitchStmt:
		r.open()
		r.stmt(x.Init)
		r.expr(x.Tag)
		r.clauses(x.Body)
		r.close()
	case *ast.TypeSwitchStmt:
		r.open()
		r.stmt(x.Init)
		r.stmt(x.Assign)
		r.clauses(x.Body)
		r.close()
	case *ast.SelectStmt:
		r.clauses(x.Body)
	}
}

// clauses resolves each case or communication clause of body, each in a block of its own.
func (r *resolver) clauses(body *ast.BlockStmt) {
	for _, clause := range body.List {
		r.open()
		switch c := clause.(type) {
		case *ast.CaseClause:
			for _, e := range c.List {
				r.expr(e)
			}
			r.stmts(c.Body)
		case *ast.CommClause:
			r.stmt(c.Comm)
			r.stmts(c.Body)
		}
		r.close()
	}
}

// givenBy is each value an assignment or declaration of rhs gives each of its n variables: each
// expression its own where they pair, result i of a call of several results for the i-th, and for
// a comma-ok form, the value its one-value form gives (with T's zero value for `v.(T)`) for the
// first and an unread value for the second. A declaration with no value gives none.
func (w *walker) givenBy(pkg string, n int, rhs []ast.Expr) [][]ast.Expr {
	given := make([][]ast.Expr, n)
	if len(rhs) == n {
		for i := range given {
			given[i] = []ast.Expr{rhs[i]}
		}
		return given
	}
	if len(rhs) != 1 || n < 2 {
		return given
	}
	switch x := ast.Unparen(rhs[0]).(type) {
	case *ast.CallExpr:
		for i := range given {
			given[i] = []ast.Expr{w.resultOf(x, i)}
		}
		return given
	case *ast.TypeAssertExpr:
		given[0] = []ast.Expr{rhs[0], w.zeroOf(pkg, x.Type, rhs[0])}
	default:
		given[0] = []ast.Expr{rhs[0]}
	}
	for i := 1; i < n; i++ {
		given[i] = []ast.Expr{&unread{Expr: rhs[0], form: "a comma-ok form's second value"}}
	}
	return given
}

// resultOf is result i of call as a value, one for each call and i.
func (w *walker) resultOf(call *ast.CallExpr, i int) *resultOf {
	key := callResult{call: call, index: i}
	if r, ok := w.resultOfs[key]; ok {
		return r
	}
	r := &resultOf{CallExpr: call, index: i}
	w.resultOfs[key] = r
	return r
}

// resultField is one result of a function: its name, nil where it has none, and its type.
type resultField struct {
	name *ast.Ident
	typ  ast.Expr
}

func resultFields(t *ast.FuncType) []resultField {
	if t.Results == nil {
		return nil
	}
	var fields []resultField
	for _, field := range t.Results.List {
		if len(field.Names) == 0 {
			fields = append(fields, resultField{typ: field.Type})
		}
		for _, name := range field.Names {
			fields = append(fields, resultField{name: name, typ: field.Type})
		}
	}
	return fields
}

// giveZeros gives each named result of t its zero value, which it holds until a value is given.
func (w *walker) giveZeros(pkg string, t *ast.FuncType, give func(*ast.Ident, ast.Expr)) {
	for _, field := range resultFields(t) {
		if field.name != nil {
			give(field.name, w.zeroOf(pkg, field.typ, field.name))
		}
	}
}

// zeroOf is the zero value of type t in package pkg: "" for a string type, else an unread value of
// type t, which holds no table text.
func (w *walker) zeroOf(pkg string, t ast.Expr, at ast.Expr) ast.Expr {
	if w.isStringType(pkg, t, 0) {
		return &ast.BasicLit{ValuePos: at.Pos(), Kind: token.STRING, Value: `""`}
	}
	return &unread{Expr: at, form: "the zero value of a type that is no string type", typ: t}
}

// isStringType is whether t, in package pkg, is string or a package-level type declared as one.
func (w *walker) isStringType(pkg string, t ast.Expr, depth int) bool {
	if depth > maxDepth {
		return false
	}
	switch x := ast.Unparen(t).(type) {
	case *ast.Ident:
		if x.Name == "string" {
			return true
		}
		if declared, ok := w.types[pkg+"."+x.Name]; ok {
			return w.isStringType(pkg, declared, depth+1)
		}
	case *ast.SelectorExpr:
		if p, ok := x.X.(*ast.Ident); ok {
			if key, ok := w.typeShort[p.Name+"."+x.Sel.Name]; ok {
				return w.isStringType(key[:strings.LastIndex(key, ".")], w.types[key], depth+1)
			}
		}
	}
	return false
}

// nonTextType is whether a value of type t, in package pkg, writes no name as text: t is one of
// Go's types of numbers or booleans, or a package-level type declared as one with no method that
// gives fmt its text (String, Error, Format, GoString).
func (w *walker) nonTextType(pkg string, t ast.Expr, depth int) bool {
	if depth > maxDepth || t == nil {
		return false
	}
	var key string
	switch x := ast.Unparen(t).(type) {
	case *ast.Ident:
		if numberTypes[x.Name] {
			return true
		}
		key = pkg + "." + x.Name
	case *ast.SelectorExpr:
		p, ok := x.X.(*ast.Ident)
		if !ok {
			return false
		}
		key = w.typeShort[p.Name+"."+x.Sel.Name]
	default:
		return false
	}
	declared, ok := w.types[key]
	if !ok {
		return false
	}
	at := strings.LastIndex(key, ".")
	for _, method := range []string{"String", "Error", "Format", "GoString"} {
		if slices.ContainsFunc(w.methodsNamed[key[:at]+"."+method], func(m *function) bool { return m.recv == key[at+1:] }) {
			return false
		}
	}
	return w.nonTextType(key[:at], declared, depth+1)
}

// nonTextCall is whether call, in s's function, gives a value whose text holds no name: a
// conversion to a type of numbers or booleans (nonTextType), len or cap, or strconv's Itoa,
// FormatBool or FormatFloat, or FormatInt or FormatUint in a base of 10 or less.
func (w *walker) nonTextCall(s *scope, call *ast.CallExpr) bool {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if s.fn.declOf[fun] != nil || w.functions[s.fn.pkg+"."+fun.Name] != nil {
			return false
		}
		return fun.Name == "len" || fun.Name == "cap" || w.nonTextType(s.fn.pkg, fun, 0)
	case *ast.SelectorExpr:
		p, ok := fun.X.(*ast.Ident)
		if !ok || s.fn.declOf[p] != nil {
			return false
		}
		if p.Name == "strconv" {
			switch fun.Sel.Name {
			case "Itoa", "FormatBool", "FormatFloat":
				return true
			case "FormatInt", "FormatUint":
				if len(call.Args) == 2 {
					if lit, ok := call.Args[1].(*ast.BasicLit); ok && lit.Kind == token.INT {
						base, err := strconv.Atoi(lit.Value)
						return err == nil && base <= 10
					}
				}
			}
			return false
		}
		return w.nonTextType(s.fn.pkg, fun, 0)
	}
	return false
}

// converted is the value call, in s's function, converts to a string type: string(x), or T(x) for a
// type T declared as one.
func (w *walker) converted(s *scope, call *ast.CallExpr) (ast.Expr, bool) {
	if len(call.Args) != 1 || w.nonStringArgument(s, call.Args[0], 0, visited{}) {
		return nil, false
	}
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if s.fn.declOf[fun] != nil || w.functions[s.fn.pkg+"."+fun.Name] != nil {
			return nil, false
		}
		if _, declared := w.types[s.fn.pkg+"."+fun.Name]; fun.Name == "string" || declared && w.isStringType(s.fn.pkg, fun, 0) {
			return call.Args[0], true
		}
	case *ast.SelectorExpr:
		if p, ok := fun.X.(*ast.Ident); ok && s.fn.declOf[p] == nil {
			if _, declared := w.typeShort[p.Name+"."+fun.Sel.Name]; declared && w.isStringType(s.fn.pkg, fun, 0) {
				return call.Args[0], true
			}
		}
	}
	return nil, false
}

// isBuiltin is whether call, in s's function, calls Go's builtin name: no variable and no function
// of the walk's package takes the name.
func (w *walker) isBuiltin(s *scope, call *ast.CallExpr, name string) bool {
	fun, ok := call.Fun.(*ast.Ident)
	return ok && fun.Name == name && s.fn.declOf[fun] == nil && w.functions[s.fn.pkg+"."+name] == nil
}

// resultsAt is each text a call of f takes for f's result i (resultOf), nil where f is no function
// of the walk or has no such result: where the result is named, the name, whose values are each
// value the function gives it, every return's among them (scope); else, outside f's closures, in
// source order, each return's (returnedAt).
func (w *walker) resultsAt(f *function, i int) []ast.Expr {
	if f == nil || f.decl.Body == nil {
		return nil
	}
	key := funcResult{f: f, index: i}
	if cached, ok := w.results[key]; ok {
		return cached
	}
	var returned []ast.Expr
	if fields := resultFields(f.decl.Type); i < len(fields) {
		if name := fields[i].name; name != nil && name.Name != "_" {
			returned = []ast.Expr{name}
		} else {
			ast.Inspect(f.decl.Body, func(n ast.Node) bool {
				if _, ok := n.(*ast.FuncLit); ok {
					return false
				}
				if ret, ok := n.(*ast.ReturnStmt); ok {
					if e := w.returnedAt(f.pkg, ret, fields, i); e != nil {
						returned = append(returned, e)
					}
				}
				return true
			})
		}
	}
	w.results[key] = returned
	return returned
}

// returnedAt is the value ret gives result i of fields: its i-th value, result i of the one call of
// several results it returns, or, for a bare return of a result named _, its zero value.
func (w *walker) returnedAt(pkg string, ret *ast.ReturnStmt, fields []resultField, i int) ast.Expr {
	switch {
	case len(ret.Results) == len(fields):
		return ret.Results[i]
	case len(ret.Results) == 1:
		if call, ok := ast.Unparen(ret.Results[0]).(*ast.CallExpr); ok {
			return w.resultOf(call, i)
		}
	case len(ret.Results) == 0:
		return w.zeroOf(pkg, fields[i].typ, fields[i].typ)
	}
	return nil
}

// fragmentful reports whether e holds table text in any value of each local it reads, including
// incoming parameters marked by fragmentParameters, the returns of a call of several results it
// reads, and the elements of a range's collection; an unread value holds none it can tell. read is
// the values read so far, each read once. It fails past maxDepth.
func (w *walker) fragmentful(s *scope, e ast.Expr, depth int, read visited) (bool, error) {
	if depth > maxDepth {
		return false, tooDeep
	}
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return false, nil
		}
		text, err := strconv.Unquote(x.Value)
		return err == nil && w.relation.MatchString(text), nil
	case *ast.ParenExpr:
		return w.fragmentful(s, x.X, depth+1, read)
	case *ast.TypeAssertExpr:
		return w.fragmentful(s, x.X, depth+1, read)
	case *ast.BinaryExpr:
		return w.anyFragmentful(s, depth, read, x.X, x.Y)
	case *elementOf:
		return w.collectionFragmentful(s, x.Expr, depth+1, read)
	case *ast.Ident:
		if values := s.valuesOf(x.Name); len(values) > 0 {
			for _, v := range values {
				if read[v] {
					continue
				}
				read[v] = true
				if found, err := w.fragmentful(s.in(v), v.expr, depth+1, read); found || err != nil {
					return found, err
				}
			}
			return false, nil
		}
		if s.fn.fragmentParams[x.Name] {
			return true, nil
		}
		if s.fn.strings[x.Name] || slices.Contains(s.fn.params, x.Name) {
			return false, nil
		}
		if value, ok := w.constants[s.fn.pkg+"."+x.Name]; ok {
			return w.fragmentful(w.constScope(s.fn.pkg+"."+x.Name), value, depth+1, read)
		}
	case *ast.SelectorExpr:
		if key := w.externalConstant(s, x); key != "" {
			return w.fragmentful(w.constScope(key), w.constants[key], depth+1, read)
		}
		if pkg, ok := x.X.(*ast.Ident); ok {
			if value, ok := w.short[pkg.Name+"."+x.Sel.Name]; ok {
				return w.fragmentful(w.constScope(w.constPkg[pkg.Name+"."+x.Sel.Name]+"."+x.Sel.Name), value, depth+1, read)
			}
		}
	case *ast.CallExpr:
		f, err := w.callee(s, x)
		if err != nil {
			return false, err
		}
		if f != nil && f.fragment {
			return true, nil
		}
		return w.anyFragmentful(s, depth, read, x.Args...)
	case *resultOf:
		if read[x] || x.ofSend(w, s) {
			return false, nil
		}
		read[x] = true
		found := w.callees(s, x.CallExpr)
		if len(found) == 0 {
			return w.anyFragmentful(s, depth, read, x.Args...)
		}
		// The call fails as callee says only where a method it can name returns table text.
		for _, f := range found {
			if held, err := w.anyFragmentful(w.scopeOf(f), depth, read, w.resultsAt(f, x.index)...); !held || err != nil {
				if err != nil {
					return false, err
				}
				continue
			}
			if _, err := w.callee(s, x.CallExpr); err != nil {
				return false, err
			}
			return true, nil
		}
		return false, nil
	}
	return false, nil
}

// anyFragmentful reports whether any of exprs, read below depth, holds table text (fragmentful).
func (w *walker) anyFragmentful(s *scope, depth int, read visited, exprs ...ast.Expr) (bool, error) {
	for _, e := range exprs {
		if found, err := w.fragmentful(s, e, depth+1, read); found || err != nil {
			return found, err
		}
	}
	return false, nil
}

// collectionFragmentful reports whether an element of the collection e, in s's function, holds
// table text the walk can see (fragmentful): an element of a literal, a field of a struct literal
// among them, an argument of append, an element of a local's value, or of a call's return.
func (w *walker) collectionFragmentful(s *scope, e ast.Expr, depth int, read visited) (bool, error) {
	if depth > maxDepth {
		return false, tooDeep
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return w.collectionFragmentful(s, x.X, depth+1, read)
	case *ast.CompositeLit:
		for _, element := range x.Elts {
			if keyed, ok := element.(*ast.KeyValueExpr); ok {
				element = keyed.Value
			}
			if found, err := w.fragmentful(s, element, depth+1, read); found || err != nil {
				return found, err
			}
			if found, err := w.collectionFragmentful(s, element, depth+1, read); found || err != nil {
				return found, err
			}
		}
	case *ast.CallExpr:
		if w.isBuiltin(s, x, "append") {
			for i, arg := range x.Args {
				var found bool
				var err error
				if i == 0 || (x.Ellipsis.IsValid() && i == len(x.Args)-1) {
					found, err = w.collectionFragmentful(s, arg, depth+1, read)
				} else {
					found, err = w.fragmentful(s, arg, depth+1, read)
				}
				if found || err != nil {
					return found, err
				}
			}
			return false, nil
		}
		for _, f := range w.callees(s, x) {
			for _, returned := range w.resultsAt(f, 0) {
				if found, err := w.collectionFragmentful(w.scopeOf(f), returned, depth+1, read); found || err != nil {
					return found, err
				}
			}
		}
	case *ast.Ident:
		for _, v := range s.valuesOf(x.Name) {
			if read[v] {
				continue
			}
			read[v] = true
			if found, err := w.collectionFragmentful(s.in(v), v.expr, depth+1, read); found || err != nil {
				return found, err
			}
		}
	case *elementOf:
		return w.collectionFragmentful(s, x.Expr, depth+1, read)
	}
	return false, nil
}

// paramsIn is the string and []string parameters of s's function that e's text holds in any value
// of each local it reads, through the calls of functions of the walk it reads (callParams) and the
// elements of each range it reads (collectionParams); read is the values read so far, each read
// once. It fails past maxDepth.
func (w *walker) paramsIn(s *scope, e ast.Expr, depth int, read visited) ([]string, error) {
	if depth > maxDepth {
		return nil, tooDeep
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return w.paramsIn(s, x.X, depth+1, read)
	case *ast.TypeAssertExpr:
		return w.paramsIn(s, x.X, depth+1, read)
	case *resultOf:
		return w.callParams(s, x.CallExpr, x.index, depth+1, read)
	case *elementOf:
		return w.collectionParams(s, x.Expr, depth+1, read)
	case *ast.BinaryExpr:
		return w.paramsOfEach(s, depth, read, x.X, x.Y)
	case *ast.Ident:
		if values := s.valuesOf(x.Name); len(values) > 0 {
			var found []string
			for _, v := range values {
				if read[v] {
					continue
				}
				read[v] = true
				names, err := w.paramsIn(s.in(v), v.expr, depth+1, read)
				if err != nil {
					return nil, err
				}
				found = append(found, names...)
			}
			return found, nil
		}
		if s.fn.strings[x.Name] {
			return []string{x.Name}, nil
		}
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && (pkg.Name == "fmt" || pkg.Name == "strings") {
				return w.paramsOfEach(s, depth, read, x.Args...)
			}
		}
		if inner, ok := w.converted(s, x); ok {
			return w.paramsIn(s, inner, depth+1, read)
		}
		return w.callParams(s, x, 0, depth+1, read)
	}
	return nil, nil
}

// paramsOfEach is the string parameters each of exprs, read below depth, holds (paramsIn).
func (w *walker) paramsOfEach(s *scope, depth int, read visited, exprs ...ast.Expr) ([]string, error) {
	var found []string
	for _, e := range exprs {
		names, err := w.paramsIn(s, e, depth+1, read)
		if err != nil {
			return nil, err
		}
		found = append(found, names...)
	}
	return found, nil
}

// collectionParams is the parameters of s's function that the elements of the collection e hold:
// a []string parameter itself, and the parameters each element of a literal, each argument of
// append, each value of a local, and each return of a call of a function of the walk hold.
func (w *walker) collectionParams(s *scope, e ast.Expr, depth int, read visited) ([]string, error) {
	if depth > maxDepth {
		return nil, tooDeep
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return w.collectionParams(s, x.X, depth+1, read)
	case *ast.CompositeLit:
		var found []string
		for _, element := range x.Elts {
			if keyed, ok := element.(*ast.KeyValueExpr); ok {
				element = keyed.Value
			}
			names, err := w.paramsIn(s, element, depth+1, read)
			if err != nil {
				return nil, err
			}
			found = append(found, names...)
		}
		return found, nil
	case *ast.CallExpr:
		if !w.isBuiltin(s, x, "append") {
			return w.callParams(s, x, 0, depth+1, read)
		}
		var found []string
		for i, arg := range x.Args {
			var names []string
			var err error
			if i == 0 || (x.Ellipsis.IsValid() && i == len(x.Args)-1) {
				names, err = w.collectionParams(s, arg, depth+1, read)
			} else {
				names, err = w.paramsIn(s, arg, depth+1, read)
			}
			if err != nil {
				return nil, err
			}
			found = append(found, names...)
		}
		return found, nil
	case *resultOf:
		return w.callParams(s, x.CallExpr, x.index, depth+1, read)
	case *ast.Ident:
		if values := s.valuesOf(x.Name); len(values) > 0 {
			var found []string
			for _, v := range values {
				if _, ok := v.expr.(*unread); ok || read[v] {
					continue
				}
				read[v] = true
				names, err := w.collectionParams(s.in(v), v.expr, depth+1, read)
				if err != nil {
					return nil, err
				}
				found = append(found, names...)
			}
			return found, nil
		}
		if s.fn.slices[x.Name] {
			return []string{x.Name}, nil
		}
	}
	return nil, nil
}

// callParams is the parameters of s's function that result index of call holds, where call names
// one function of the walk: for each parameter of that function its result holds (heldParams), the
// parameters the call's argument for it holds, as a text or as a collection.
func (w *walker) callParams(s *scope, call *ast.CallExpr, index, depth int, read visited) ([]string, error) {
	found := w.callees(s, call)
	if len(found) != 1 || found[0].decl.Body == nil {
		return nil, nil
	}
	f := found[0]
	var names []string
	for _, held := range w.heldParams(f, index) {
		i := slices.Index(f.params, held)
		var more []string
		var err error
		if held == f.recvName {
			// A method's receiver is the value the call is made on.
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				more, err = w.paramsIn(s, sel.X, depth+1, read)
			}
			if err != nil {
				return nil, err
			}
			names = append(names, more...)
			continue
		}
		if f.slices[held] {
			more, err = w.argCollectionParams(s, call, f, i, depth+1, read)
		} else if arg := w.argument(s, call, i, len(f.params)); arg != nil {
			more, err = w.paramsIn(s, arg, depth+1, read)
		}
		if err != nil {
			return nil, err
		}
		names = append(names, more...)
	}
	return names, nil
}

// argCollectionParams is the parameters of s's function that call's argument for f's []string
// parameter i holds as elements (collectionParams): for f's last ...string parameter, each argument
// from i on, or the slice given after `...`.
func (w *walker) argCollectionParams(s *scope, call *ast.CallExpr, f *function, i, depth int, read visited) ([]string, error) {
	if f.variadic && i == len(f.params)-1 && !call.Ellipsis.IsValid() {
		if i >= len(call.Args) {
			return nil, nil
		}
		return w.paramsOfEach(s, depth, read, call.Args[i:]...)
	}
	if arg := w.argument(s, call, i, len(f.params)); arg != nil {
		return w.collectionParams(s, arg, depth+1, read)
	}
	return nil, nil
}

// heldParams is each parameter of f that its result index holds, as a text or as elements, each
// made once. A call of f inside its own returns adds none of them.
func (w *walker) heldParams(f *function, index int) []string {
	key := funcResult{f: f, index: index}
	if held, ok := w.held[key]; ok {
		return held
	}
	w.held[key] = nil
	s := w.scopeOf(f)
	var names []string
	for _, e := range w.resultsAt(f, index) {
		asText, err := w.paramsIn(s, e, 0, visited{})
		if err != nil {
			asText = f.params
		}
		asElements, err := w.collectionParams(s, e, 0, visited{})
		if err != nil {
			asElements = f.params
		}
		names = append(names, asText...)
		names = append(names, asElements...)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	w.held[key] = names
	return names
}

// callee is the function of the walk a call names: a function of the caller's package by its name,
// a function of another package by that package's last path element, or a method of the caller's
// package. A method called on the calling method's own receiver is its receiver type's method of
// that name, where that type declares one, and one called on a variable whose written type is a
// type of the package that declares a method of that name is that method (typedMethod); any other
// is the one method of that name in the package that is a helper or a fragment function, and where
// two or more are, the call fails the walk, naming it.
func (w *walker) callee(s *scope, call *ast.CallExpr) (*function, error) {
	found := w.callees(s, call)
	switch len(found) {
	case 0:
		return nil, nil
	case 1:
		return found[0], nil
	}
	var meant []string
	for _, m := range found {
		meant = append(meant, m.name)
	}
	position := w.files.Position(call.Pos())
	return nil, fmt.Errorf("%s %s calls %s at %s:%d, which can be any of the methods %s of its package that send or return table text: the walk cannot tell which one's text the call sends",
		s.fn.pkg, s.fn.name, exprName(call.Fun), position.Filename, position.Line, strings.Join(meant, ", "))
}

// callees is each function of the walk call can name (callee): none, the one it names, or each
// method of its name in the package that is a helper or a fragment function.
func (w *walker) callees(s *scope, call *ast.CallExpr) []*function {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if f := w.functions[s.fn.pkg+"."+fun.Name]; f != nil {
			return []*function{f}
		}
	case *ast.SelectorExpr:
		named := w.methodsNamed[s.fn.pkg+"."+fun.Sel.Name]
		if ident, ok := fun.X.(*ast.Ident); ok {
			if s.fn.recv != "" && ident.Name == s.fn.recvName {
				if at := slices.IndexFunc(named, func(m *function) bool { return m.recv == s.fn.recv }); at >= 0 {
					return named[at : at+1]
				}
			} else if f, ok := w.funcShort[ident.Name+"."+fun.Sel.Name]; ok {
				return []*function{f}
			} else if m := typedMethod(s.fn, ident, named); m != nil {
				return []*function{m}
			}
		}
		var meant []*function
		for _, m := range named {
			if m.fragment || len(m.helperParams) > 0 {
				meant = append(meant, m)
			}
		}
		return meant
	}
	return nil
}

// typedMethod is the method of named, the methods of one name of f's package, that a call on x, a
// variable f declares, names: the one whose receiver type is the type the source writes for x (or a
// pointer to it), nil where it writes none or that type declares no such method.
func typedMethod(f *function, x *ast.Ident, named []*function) *function {
	decl := f.declOf[x]
	if decl == nil {
		return nil
	}
	t := f.typeOf[decl]
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	typ, ok := t.(*ast.Ident)
	if !ok {
		return nil
	}
	if at := slices.IndexFunc(named, func(m *function) bool { return m.recv == typ.Name }); at >= 0 {
		return named[at]
	}
	return nil
}

// sqlArgument is the possible SQL argument of a send: the second, after the context. A call whose
// second argument is provably not a string is not a SQL send, even if its selector is named Exec:
// process execution takes an argv slice there. Unknown argument types remain possible SQL.
func (w *walker) sqlArgument(s *scope, call *ast.CallExpr) (ast.Expr, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !sendMethods[sel.Sel.Name] || len(call.Args) < 2 ||
		w.nonStringArgument(s, call.Args[1], 0, visited{}) {
		return nil, false
	}
	return call.Args[1], true
}

// nonStringArgument proves only source-level non-string argument shapes. It does not classify an
// unread string as harmless: fields, receives and external string results remain possible SQL.
func (w *walker) nonStringArgument(s *scope, e ast.Expr, depth int, seen visited) bool {
	if depth > maxDepth {
		return false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		return x.Kind != token.STRING
	case *ast.CompositeLit:
		return !w.isStringType(s.fn.pkg, x.Type, 0)
	case *ast.CallExpr:
		return w.isBuiltin(s, x, "append") || w.isBuiltin(s, x, "make") ||
			w.isBuiltin(s, x, "len") || w.isBuiltin(s, x, "cap")
	case *ast.Ident:
		t := s.fn.typeOf[s.fn.declOf[x]]
		if t == nil {
			t = s.fn.paramTypes[x.Name]
		}
		switch ast.Unparen(t).(type) {
		case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.FuncType, *ast.StructType, *ast.StarExpr, *ast.Ellipsis:
			return true
		}
		if w.nonTextType(s.fn.pkg, t, 0) {
			return true
		}
		if values, _ := s.valuesFor(x); len(values) > 0 {
			for _, v := range values {
				if seen[v] {
					return false
				}
				seen[v] = true
				if !w.nonStringArgument(s.in(v), v.expr, depth+1, seen) {
					return false
				}
			}
			return true
		}
	}
	return false
}

// classify finds the fragment functions and the helpers, each by a fixpoint over the functions,
// since a helper can send through another and a fragment function's return can hold another's
// call; then the helpers that send table text of their own, by a fixpoint of its own for the same
// reason.
func (w *walker) classify() error {
	for changed := true; changed; {
		changed = false
		// The parameters a result holds turn on which methods a call can name, which this pass can
		// change, so each pass reads them anew.
		w.held = map[funcResult][]string{}
		for _, f := range w.order {
			if f.decl.Body == nil {
				continue
			}
			s := w.scopeOf(f)
			// A function's returns, every one once one holds table text, and a helper's sends only
			// grow as other functions become fragment functions and helpers, so the fixpoint ends.
			if !w.sends(s) {
				returned, err := w.fragmentReturns(s)
				if err != nil {
					return err
				}
				if len(returned) > len(f.returned) {
					f.fragment, f.returned, changed = true, returned, true
				}
			}
			params, sends, err := w.helperOf(s)
			if err != nil {
				return err
			}
			if len(params) > 0 && (!slices.Equal(params, f.helperParams) || len(sends) != len(f.sends)) {
				f.helperParams, f.sends, changed = params, sends, true
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, f := range w.order {
			if f.ownsFragment {
				continue
			}
			for _, send := range f.sends {
				owns, err := w.sentFragmentful(w.scopeOf(f), send.arg)
				if err != nil {
					return w.atSend(w.scopeOf(f), send.call, "sends", err)
				}
				if owns {
					f.ownsFragment, changed = true, true
					break
				}
			}
		}
	}
	return nil
}

// fragmentReturns is each text a call of s's function takes (resultsAt) where one of them holds
// table text, and none where none does: a function of one string result whose result is named
// gives its name, whose values are every value the function gives it, each return's, bare or not,
// among them; any other gives each return outside its closures, in source order, one that holds no
// table text, as "", among them. A helper's returned rows are not a SQL fragment.
func (w *walker) fragmentReturns(s *scope) ([]ast.Expr, error) {
	if fields := resultFields(s.fn.decl.Type); len(fields) != 1 || !isString(fields[0].typ) {
		return nil, nil
	}
	returned := w.resultsAt(s.fn, 0)
	holds := false
	for _, e := range returned {
		found, err := w.fragmentful(s, e, 0, visited{})
		if err != nil {
			return nil, w.atSend(s, e, "returns", err)
		}
		holds = holds || found
	}
	if !holds {
		return nil, nil
	}
	return returned, nil
}

func (w *walker) sends(s *scope) bool {
	found := false
	ast.Inspect(s.fn.decl.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if _, ok := w.sqlArgument(s, call); ok {
				found = true
			}
		}
		return true
	})
	return found
}

// helperSend is one call a helper makes that sends text its parameters give.
type helperSend struct {
	call *ast.CallExpr
	arg  sent
}

// helperOf is the parameters whose text s's function sends, directly or through a helper, and
// each call that sends them.
func (w *walker) helperOf(s *scope) ([]int, []helperSend, error) {
	var params []int
	var sends []helperSend
	var err error
	ast.Inspect(s.fn.decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || err != nil {
			return err == nil
		}
		var arg sent
		var found bool
		if arg, found, err = w.sentOf(s, call); err != nil || !found {
			return err == nil
		}
		var names []string
		if names, err = w.sentParams(s, arg, 0, visited{}); err != nil {
			err = w.atSend(s, call, "sends", err)
			return false
		}
		// A send of the receiver alone is the method's own (statementTexts), and no helper send.
		sendsParams := false
		for _, name := range names {
			if i := slices.Index(s.fn.params, name); i >= 0 {
				sendsParams = true
				if !slices.Contains(params, i) {
					params = append(params, i)
				}
			}
		}
		if sendsParams {
			sends = append(sends, helperSend{call: call, arg: arg})
		}
		return true
	})
	slices.Sort(params)
	return params, sends, err
}

// templatesOf reads each complete helper send once. Parameters remain placeholders until the
// caller binds them, but string-returning calls inside the helper are expanded. A recursive
// helper chain refuses the walk because its templates cannot be finitely expanded.
func (w *walker) templatesOf(f *function) ([]template, error) {
	if f.templated {
		return f.templates, nil
	}
	f.templating = true
	defer func() { f.templating = false }()
	var templates []template
	for _, send := range f.sends {
		var through []template
		if helper := send.arg.through; helper != nil {
			if helper.templating {
				position := w.files.Position(send.call.Pos())
				return nil, fmt.Errorf("%s %s calls the helper %s %s at %s:%d while the walk reads the texts that helper sends: a helper that sends through itself, directly or through another helper, sends texts without end",
					f.pkg, f.name, helper.pkg, helper.name, position.Filename, position.Line)
			}
			read, err := w.templatesOf(helper)
			if err != nil {
				return nil, err
			}
			through = read
		}
		texts, err := w.readTexts(w.scopeOf(f), send.call, send.arg, through, f)
		if err != nil {
			return nil, err
		}
		templates = append(templates, texts...)
	}
	slices.SortStableFunc(templates, func(a, b template) int { return strings.Compare(a.text, b.text) })
	kept := templates[:0]
	for _, t := range templates {
		if n := len(kept); n > 0 && kept[n-1].text == t.text {
			if kept[n-1].part == nil {
				kept[n-1].part = t.part
			}
			if kept[n-1].beside == nil {
				kept[n-1].beside = t.beside
			}
			continue
		}
		kept = append(kept, t)
	}
	f.templates, f.templated = kept, true
	return kept, nil
}

// sent is a text a call sends as a statement's: a send's statement (expr), or the texts of a
// helper's parameters (through, the helper), each the call's argument for it.
type sent struct {
	expr    ast.Expr
	through *function
	call    *ast.CallExpr
}

// sentOf is the text call, in s's function, sends as a statement's (sent), false where it sends
// none: it is no send and no call of a helper.
func (w *walker) sentOf(s *scope, call *ast.CallExpr) (sent, bool, error) {
	if arg, ok := w.sqlArgument(s, call); ok {
		return sent{expr: arg, call: call}, true, nil
	}
	f, err := w.callee(s, call)
	if err != nil || f == nil || len(f.helperParams) == 0 {
		return sent{}, false, err
	}
	return sent{through: f, call: call}, true, nil
}

// sentParams is the parameters of s's function that arg's text holds (paramsIn), through the
// helper's arguments where it goes through one, each []string parameter's as elements.
func (w *walker) sentParams(s *scope, arg sent, depth int, read visited) ([]string, error) {
	if arg.through == nil {
		return w.paramsIn(s, arg.expr, depth, read)
	}
	f := arg.through
	var names []string
	for _, i := range f.helperParams {
		var more []string
		var err error
		if f.slices[f.params[i]] {
			more, err = w.argCollectionParams(s, arg.call, f, i, depth, read)
		} else if a := w.argument(s, arg.call, i, len(f.params)); a != nil {
			more, err = w.paramsIn(s, a, depth, read)
		}
		if err != nil {
			return nil, err
		}
		names = append(names, more...)
	}
	return names, nil
}

// sentFragmentful reports whether a fragment of table text the walk can see reaches arg
// (fragmentful): its own text, or, through a helper, a helper that sends one of its own or an
// argument for one of its parameters that holds one, as elements for a []string parameter.
func (w *walker) sentFragmentful(s *scope, arg sent) (bool, error) {
	if arg.through == nil {
		return w.fragmentful(s, arg.expr, 0, visited{})
	}
	f := arg.through
	if f.ownsFragment {
		return true, nil
	}
	for _, i := range f.helperParams {
		var found bool
		var err error
		switch {
		case f.slices[f.params[i]] && f.variadic && i == len(f.params)-1 && !arg.call.Ellipsis.IsValid():
			if i < len(arg.call.Args) {
				found, err = w.anyFragmentful(s, 0, visited{}, arg.call.Args[i:]...)
			}
		case f.slices[f.params[i]]:
			if a := w.argument(s, arg.call, i, len(f.params)); a != nil {
				found, err = w.collectionFragmentful(s, a, 0, visited{})
			}
		default:
			if a := w.argument(s, arg.call, i, len(f.params)); a != nil {
				found, err = w.fragmentful(s, a, 0, visited{})
			}
		}
		if found || err != nil {
			return found, err
		}
	}
	return false, nil
}

// argument is the value call, in s's function, gives its callee's parameter i of n: its i-th
// argument, or, where its one argument is a call of several results that gives them all (f(g())),
// that call's result i (resultOf); nil where it gives none.
func (w *walker) argument(s *scope, call *ast.CallExpr, i, n int) ast.Expr {
	if len(call.Args) == 1 && n > 1 {
		if inner, ok := ast.Unparen(call.Args[0]).(*ast.CallExpr); ok {
			if f, err := w.callee(s, inner); err != nil || f == nil || len(resultFields(f.decl.Type)) > 1 {
				return w.resultOf(inner, i)
			}
		}
	}
	if i >= 0 && i < len(call.Args) {
		return call.Args[i]
	}
	return nil
}

// reading is one reading of a sent text: the value each variable it reads takes in each evaluation,
// a parameter's incoming value and a named result's zero value among them, the return each call
// whose result it reads takes, of all its returns (resultsAt), the element each range takes, and the
// template of the helper it goes through; a package-level constant has its one value. Each such
// call reads its function's locals anew.
type reading struct {
	chosen map[choice]int
	order  []choice
	// scopes counts the calls whose returns the reading read so far, each the id of its scope.
	scopes int
	// open is each value the reading is inside, by its scope's id: a value read again inside
	// itself is a cycle, whose text has no end.
	open map[openValue]bool
	// template is the helper whose templates the reading reads, whose own parameters it writes
	// {name} and {name[]} for each call to fill. interpret is whether the reading runs each call
	// whose arguments it knows (interpretCall) before it reads the call's returns (readTexts).
	template  *function
	interpret bool
	// part is the first part of the reading's text the walk cannot read that can hold any text, and
	// beside the first variable it reads that takes an unread value of no text beside a value the
	// walk reads (writable), which fails the send only where it is a statement.
	part   *part
	beside error
	// at is the evaluation the reading is in, instances how many it opened so far (choice), evals
	// the one each value read in an evaluation opens (evaluation), and visits how many reads it made
	// that take a value of their own.
	at, instances, visits int
	evals                 map[evalKey]int
}

// openValue is a value as one scope reads it.
type openValue struct {
	scope int
	value *value
}

// choice is one read a reading takes a value for: the variable name of the scope whose id is
// scope, which can take `of` values there, read in the evaluation instance (each read of it there
// takes one value) or, where visit is set, alone; with name "return", the call whose scope's id is
// scope, which can take `of` returns; or, with scope -1, the helper name whose `of` templates the
// text fills.
type choice struct {
	scope    int
	name     string
	of       int
	instance int
	visit    int
}

// take is the value c takes in r: the one r took where it read c before, else the first.
func (r *reading) take(c choice) int {
	if at, ok := r.chosen[c]; ok {
		return at
	}
	r.chosen[c] = 0
	r.order = append(r.order, c)
	return 0
}

// next moves r to its next combination: the last choice it read that has a value after the one it
// took takes that value, and each choice read after it is dropped, since the new value can lead
// the reading to other reads. It is false once every combination was read.
func (r *reading) next() bool {
	for len(r.order) > 0 {
		last := r.order[len(r.order)-1]
		if r.chosen[last]+1 < last.of {
			r.chosen[last]++
			return true
		}
		delete(r.chosen, last)
		r.order = r.order[:len(r.order)-1]
	}
	return false
}

// cannotRead keeps p as the reading's first part that can hold any text.
func (r *reading) cannotRead(p *part) {
	if r.part == nil {
		r.part = p
	}
}

// evalKey is an evaluation a reading opens: of the value or element node, given in the scope whose id
// is scope, read in the evaluation at, and, by visit, by one read alone where that read takes its
// value alone (choice).
type evalKey struct {
	at, scope, visit int
	node             any
}

// evaluation opens the evaluation key names in r, and is how to close it. A value read twice in one
// evaluation is one evaluation of it, made once where it was given, so its reads take one value
// each in both, as Go computed it once; a value read in two evaluations, or by a read that takes its
// value alone, is two.
func (r *reading) evaluation(key evalKey) func() {
	id, ok := r.evals[key]
	if !ok {
		r.instances++
		id = r.instances
		r.evals[key] = id
	}
	saved := r.at
	r.at = id
	return func() { r.at = saved }
}

// readTexts is each text arg can be (sentTexts), read by the rule of every value a variable is
// given and every return of a call, or, where that reading fails or keeps a part it cannot read,
// by the reading that first runs each call whose arguments it knows (interpretCall), where that
// one reads every text whole: a builder that fills a slice in a loop gives the one text its
// arguments give. Where neither reads every text, the failure is the first reading's.
func (w *walker) readTexts(s *scope, call *ast.CallExpr, arg sent, templates []template, of *function) ([]template, error) {
	partial := func(t template) bool { return t.part != nil || t.beside != nil }
	read, err := w.sentTexts(s, call, arg, templates, of, false)
	if err == nil && !slices.ContainsFunc(read, partial) {
		return read, nil
	}
	if run, runErr := w.sentTexts(s, call, arg, templates, of, true); runErr == nil && !slices.ContainsFunc(run, partial) {
		return run, nil
	}
	return read, err
}

// sentTexts reads the complete alternatives of the SQL text arg, sorted with any unknown parts
// retained for refusal. templates belong to the called helper; of is the helper being expanded;
// interpret is the reading's (reading). Empty ranges yield no text. Depth, cycle and combination
// limits refuse at call's source site.
func (w *walker) sentTexts(s *scope, call *ast.CallExpr, arg sent, templates []template, of *function, interpret bool) ([]template, error) {
	r := &reading{chosen: map[choice]int{}, open: map[openValue]bool{}, template: of, interpret: interpret}
	type kept struct {
		part   *part
		beside error
	}
	texts := map[string]kept{}
	count := 0
	for more := true; more && count < maxCombinations*maxCombinations; more = r.next() {
		count++
		r.scopes, r.at, r.instances, r.visits, r.part, r.beside, r.evals = 0, 0, 0, 0, nil, nil, map[evalKey]int{}
		text, err := w.text(s, arg, templates, r)
		if errors.Is(err, errVoid) {
			continue
		}
		if err != nil {
			return nil, w.atSend(s, call, "sends", err)
		}
		found := texts[text]
		if found.part == nil {
			found.part = r.part
		}
		if found.beside == nil && r.beside != nil {
			found.beside = w.atSend(s, call, "sends", r.beside)
		}
		texts[text] = found
	}
	if count <= maxCombinations {
		out := make([]template, 0, len(texts))
		for _, text := range slices.Sorted(maps.Keys(texts)) {
			out = append(out, template{text: text, part: texts[text].part, beside: texts[text].beside})
		}
		return out, nil
	}
	counted := strconv.Itoa(count)
	if count == maxCombinations*maxCombinations {
		counted = "at least " + counted
	}
	position := w.files.Position(call.Pos())
	return nil, fmt.Errorf("%s %s sends at %s:%d a text read in %s combinations of the values of the variables it reads, the returns of the functions it calls, the elements of its ranges and the templates of the helper it goes through, more than maxCombinations (%d)",
		s.fn.pkg, s.fn.name, position.Filename, position.Line, counted, maxCombinations)
}

// text is arg's text in reading r. Through a helper, r takes one of its templates, and each
// parameter written there takes the call's argument: a string parameter's {name} its text at each
// place, and a []string parameter's {name[]} an element of it at each place, each element taken
// alone.
func (w *walker) text(s *scope, arg sent, templates []template, r *reading) (string, error) {
	if arg.through == nil {
		return w.textOf(s, arg.expr, 0, r)
	}
	if len(templates) == 0 {
		return "", errVoid
	}
	f := arg.through
	chosen := templates[r.take(choice{scope: -1, name: f.pkg + "." + f.name, of: len(templates)})]
	if chosen.part != nil {
		r.cannotRead(chosen.part)
	}
	if chosen.beside != nil && r.beside == nil {
		r.beside = chosen.beside
	}
	filled := chosen.text
	for _, i := range f.helperParams {
		name := f.params[i]
		if f.slices[name] {
			placeholder := "{" + name + "[]}"
			for strings.Contains(filled, placeholder) {
				elements, err := w.argElements(s, arg.call, f, i, name, 0, r, map[openValue]bool{})
				if err != nil {
					return "", err
				}
				r.visits++
				text, err := w.elementText(elements, choice{scope: -2, name: name + "[]", visit: r.visits}, 0, r)
				if err != nil {
					return "", err
				}
				filled = strings.Replace(filled, placeholder, text, 1)
			}
			continue
		}
		a := w.argument(s, arg.call, i, len(f.params))
		if a == nil {
			continue
		}
		inner, err := w.textOf(s, a, 0, r)
		if err != nil {
			return "", err
		}
		filled = strings.ReplaceAll(filled, "{"+name+"}", inner)
	}
	return filled, nil
}

// textOf is e's text in reading r, each expression it visits marked read (unreadUses). Each part it
// cannot read it writes {name}, and keeps the first that can hold any text (part). It fails past
// maxDepth, where a value is read again inside itself, where a local it reads takes a value of a
// form the walk does not read as an expression and cannot be written as one part (writable), and
// where a package-level variable it reads can come from outside the source (packageValueReason)
// or is one the walk's input writes (written).
func (w *walker) textOf(s *scope, e ast.Expr, depth int, r *reading) (string, error) {
	if depth > maxDepth {
		return "", tooDeep
	}
	w.read[e] = true
	switch x := e.(type) {
	case *ast.BasicLit:
		if text, err := strconv.Unquote(x.Value); err == nil {
			return text, nil
		}
		return x.Value, nil
	case *ast.ParenExpr:
		return w.textOf(s, x.X, depth+1, r)
	case *ast.TypeAssertExpr:
		return w.textOf(s, x.X, depth+1, r)
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			left, err := w.textOf(s, x.X, depth+1, r)
			if err != nil {
				return "", err
			}
			right, err := w.textOf(s, x.Y, depth+1, r)
			return left + right, err
		}
		// Only + gives a text; any other operator gives a number or a boolean.
		if err := w.packageInputs(s, x, depth+1, visited{}); err != nil {
			return "", err
		}
		return "{" + exprName(e) + "}", nil
	case *ast.Ident:
		if values, key := s.valuesFor(x); len(values) > 0 {
			c := localChoice(s, x, values, key, r)
			v := values[r.take(c)]
			open := openValue{scope: s.id, value: v}
			if r.open[open] {
				return "", unreadable("that reads the local " + x.Name + " inside one of its own values: the values form a cycle, and the text has no end")
			}
			r.open[open] = true
			defer delete(r.open, open)
			switch value := v.expr.(type) {
			case *unread:
				besideOnly, err := w.writable(s, v)
				if err != nil && !besideOnly {
					return "", err
				}
				if err != nil && r.beside == nil {
					r.beside = err
				}
				return "{" + x.Name + "}", nil
			case *elementOf:
				elements, err := w.elementsOf(s.in(v), value.Expr, x.Name, depth+1, r, map[openValue]bool{})
				if err != nil {
					return "", err
				}
				c.name += "[]"
				return w.elementText(elements, c, depth+1, r)
			}
			defer r.evaluation(evalKey{at: r.at, scope: s.id, visit: c.visit, node: v})()
			return w.textOf(s.in(v), v.expr, depth+1, r)
		}
		if slices.Contains(s.fn.params, x.Name) || (s.fn.recvName != "" && x.Name == s.fn.recvName) {
			if text, ok := s.env[x.Name]; ok {
				return text, nil
			}
			if arg, ok := s.args[x.Name]; ok {
				saved := r.at
				r.at = s.at
				text, err := w.textOf(s.caller, arg, depth+1, r)
				r.at = saved
				if err != nil {
					return "", err
				}
				s.env[x.Name] = text
				return text, nil
			}
			if !(r.template == s.fn && s.caller == nil && s.fn.strings[x.Name] && w.isHelperParam(s.fn, x.Name)) {
				w.unbound(s, x, r)
			}
			return "{" + x.Name + "}", nil
		}
		if err := w.packageValueReason(s.fn.pkg + "." + x.Name); err != nil {
			return "", err
		}
		if key := s.fn.pkg + "." + x.Name; len(w.written[key]) > 0 {
			return w.writtenText(key, x.Name, r)
		}
		if value, ok := w.constants[s.fn.pkg+"."+x.Name]; ok {
			return w.textOf(w.constScope(s.fn.pkg+"."+x.Name), value, depth+1, r)
		}
		if x.Name != "true" && x.Name != "false" && x.Name != "nil" && x.Name != "iota" {
			r.cannotRead(&part{name: "{" + x.Name + "}", form: "a name the walk does not read", at: x})
		}
		return "{" + x.Name + "}", nil
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok && s.fn.declOf[pkg] == nil {
			if key := w.externalConstant(s, x); key != "" {
				return w.textOf(w.constScope(key), w.constants[key], depth+1, r)
			}
			if err := w.packageValueReason(w.packageVariable(s.fn, x)); err != nil {
				return "", err
			}
			if key := w.packageVarShort[pkg.Name+"."+x.Sel.Name]; len(w.written[key]) > 0 {
				return w.writtenText(key, exprName(x), r)
			}
			if value, ok := w.short[pkg.Name+"."+x.Sel.Name]; ok {
				return w.textOf(w.constScope(w.constPkg[pkg.Name+"."+x.Sel.Name]+"."+x.Sel.Name), value, depth+1, r)
			}
		}
		values, err := w.fieldValues(s, x, depth+1, r)
		if err != nil {
			return "", err
		}
		if values != nil {
			// The receiver is read here as the field's value: mark that one use of it, while each
			// field a struct literal gives it that no read consumes stays unread (unreadUses).
			w.read[x.X] = true
			c := choice{scope: s.id, name: exprName(x), instance: r.at}
			if local, ok := x.X.(*ast.Ident); ok && s.fn.unstable[local.Name] {
				r.visits++
				c.visit = r.visits
			}
			return w.elementText(values, c, depth+1, r)
		}
		r.cannotRead(&part{name: "{" + exprName(x) + "}", form: "a field, or a value of another package, that the walk does not read", at: x})
		return "{" + exprName(x) + "}", nil
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "fmt" && sel.Sel.Name == "Sprintf" && len(x.Args) > 0 {
				format, err := w.textOf(s, x.Args[0], depth+1, r)
				if err != nil {
					return "", err
				}
				var values []any
				for _, arg := range x.Args[1:] {
					text, err := w.textOf(s, arg, depth+1, r)
					if err != nil {
						return "", err
					}
					values = append(values, text)
				}
				return fmt.Sprintf(strings.NewReplacer("%d", "%s", "%v", "%s", "%q", "%s").Replace(format), values...), nil
			}
		}
		if inner, ok := w.converted(s, x); ok {
			return w.textOf(s, inner, depth+1, r)
		}
		if r.interpret {
			if text, ok := w.interpretCall(s, x, depth, r); ok {
				return text, nil
			}
		}
		if text, ok, err := w.stdText(s, x, depth, r); ok || err != nil {
			return text, err
		}
		f, err := w.callee(s, x)
		if err != nil {
			return "", err
		}
		if f != nil {
			if fields := resultFields(f.decl.Type); len(fields) == 1 && w.isStringType(f.pkg, fields[0].typ, 0) {
				if returned := w.resultsAt(f, 0); len(returned) > 0 {
					inner := w.callScope(s, f, x, r)
					return w.textOf(inner, returned[r.take(choice{scope: inner.id, name: "return", of: len(returned)})], depth+1, r)
				}
			}
		}
		if !w.nonTextCall(s, x) {
			r.cannotRead(&part{name: "{" + exprName(x.Fun) + "()}", form: "a call whose text the walk does not read", at: x})
		} else if err := w.packageInputs(s, x, depth+1, visited{}); err != nil {
			return "", err
		}
		return "{" + exprName(x.Fun) + "()}", nil
	case *resultOf:
		if x.ofSend(w, s) {
			r.cannotRead(&part{name: "{" + exprName(x.Fun) + "()}", form: "a result of a send", at: x.CallExpr})
			return "{" + exprName(x.Fun) + "()}", nil
		}
		f, err := w.callee(s, x.CallExpr)
		if err != nil {
			return "", err
		}
		if returned := w.resultsAt(f, x.index); len(returned) > 0 {
			inner := w.callScope(s, f, x.CallExpr, r)
			return w.textOf(inner, returned[r.take(choice{scope: inner.id, name: "return", of: len(returned)})], depth+1, r)
		}
		r.cannotRead(&part{name: "{" + exprName(x.Fun) + "()}", form: "a result of a call of a function outside the walk", at: x.CallExpr})
		return "{" + exprName(x.Fun) + "()}", nil
	case *elementOf:
		elements, err := w.elementsOf(s, x.Expr, x.name, depth+1, r, map[openValue]bool{})
		if err != nil {
			return "", err
		}
		r.visits++
		return w.elementText(elements, choice{scope: s.id, name: x.name + "[]", visit: r.visits}, depth+1, r)
	case *unread:
		// A zero value a bare return gives, and any other unread value that is not doubtful, holds
		// no text.
		if !x.doubt {
			return "{" + exprName(e) + "}", nil
		}
	}
	r.cannotRead(&part{name: "{" + exprName(e) + "}", form: formOf(e), at: e})
	return "{" + exprName(e) + "}", nil
}

// formOf names the form of e, an expression the walk does not read, as a refusal names it.
func formOf(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.IndexExpr, *ast.IndexListExpr:
		return "an element of a map or a slice"
	case *ast.UnaryExpr:
		if x.Op == token.ARROW {
			return "a receive from a channel"
		}
	case *ast.StarExpr:
		return "a value read through a pointer"
	case *ast.SliceExpr:
		return "a slice of a text"
	}
	return fmt.Sprintf("an expression the walk does not read (%T)", e)
}

// isHelperParam is whether name is one of f's parameters whose text it sends (helperParams).
func (w *walker) isHelperParam(f *function, name string) bool {
	i := slices.Index(f.params, name)
	return i >= 0 && slices.Contains(f.helperParams, i)
}

// unbound keeps x, a parameter of s's function that no call gives a value in r, as a part that can
// hold any text, unless its type writes no name (nonTextType).
func (w *walker) unbound(s *scope, x *ast.Ident, r *reading) {
	if w.nonTextType(s.fn.pkg, s.fn.paramTypes[x.Name], 0) {
		return
	}
	r.cannotRead(&part{name: "{" + x.Name + "}", form: w.parameterForm(s.fn), at: x})
}

// parameterForm names the form of a parameter of f that no call gives a value where the walk reads
// it, as a refusal names it.
func (w *walker) parameterForm(f *function) string {
	if f.escaped != nil {
		position := w.files.Position(f.escaped.Pos())
		return fmt.Sprintf("a parameter of a function the source names at %s:%d other than in a call the walk reads, so no call gives it a value the walk reads", position.Filename, position.Line)
	}
	return "a parameter whose value the walk reads only where it reads a call of its function"
}

// callScope is the scope in which reading r reads the returns of call, in s's function, of f:
// a scope of its own, whose parameters take call's arguments (argument), read in the evaluation
// the call is in.
func (w *walker) callScope(s *scope, f *function, call *ast.CallExpr, r *reading) *scope {
	r.scopes++
	inner := &scope{fn: f, locals: w.scopeOf(f).locals, caller: s, call: call, args: map[string]ast.Expr{}, env: map[string]string{}, id: r.scopes, at: r.at}
	// A method's receiver takes the value the call is made on.
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && f.recvName != "" {
		inner.args[f.recvName] = sel.X
	}
	for i, name := range f.params {
		if arg := w.argument(s, call, i, len(f.params)); arg != nil {
			inner.args[name] = arg
		}
	}
	return inner
}

// elementText is the text of the element of elements that reading r takes for c, read in an
// evaluation of its own; an element the walk cannot read is its text, kept as a part that can hold
// any text where it is one. A reading where there is no element sends nothing (errVoid).
func (w *walker) elementText(elements []element, c choice, depth int, r *reading) (string, error) {
	if len(elements) == 0 {
		return "", errVoid
	}
	c.of = len(elements)
	e := elements[r.take(c)]
	if e.expr == nil {
		if e.part != nil {
			r.cannotRead(e.part)
		}
		return e.text, nil
	}
	defer r.evaluation(evalKey{at: r.at, scope: e.s.id, visit: c.visit, node: e.expr})()
	return w.textOf(e.s, e.expr, depth, r)
}

// elementsOf is each element the collection x, in s's function, can hold where reading r reads a
// range over it into the variable name (the package's doc): each element of a slice, array or map
// literal, of append's arguments, of the returns of a call of a function of the walk, read in the
// call's scope, of each value of a local, and of a parameter's argument in each call the reading
// reads, or, for a helper's own []string parameter in its templates, the placeholder {name[]}. An
// element the walk cannot read, of a collection whose elements a use can write (collectionWritten)
// or of any other form, is an unread part {name}. seen is each value read so far: a collection
// that reads itself, as append in a loop does, holds no element but those it reads.
func (w *walker) elementsOf(s *scope, x ast.Expr, name string, depth int, r *reading, seen map[openValue]bool) ([]element, error) {
	if depth > maxDepth {
		return nil, tooDeep
	}
	w.read[x] = true
	opaque := func(form string, at ast.Node) []element {
		return []element{{text: "{" + name + "}", part: &part{name: "{" + name + "}", form: form, at: at}}}
	}
	switch c := x.(type) {
	case *ast.ParenExpr:
		return w.elementsOf(s, c.X, name, depth+1, r, seen)
	case *ast.CompositeLit:
		var typ ast.Expr
		switch t := c.Type.(type) {
		case *ast.ArrayType:
			typ = t.Elt
		case *ast.MapType:
			typ = t.Value
		case nil:
		default:
			return opaque("an element of a literal that is no slice, array or map", c), nil
		}
		out := make([]element, 0, len(c.Elts))
		for _, e := range c.Elts {
			if keyed, ok := e.(*ast.KeyValueExpr); ok {
				e = keyed.Value
			}
			out = append(out, element{s: s, expr: e, typ: typ})
		}
		return out, nil
	case *ast.CallExpr:
		if w.isBuiltin(s, c, "append") && len(c.Args) > 0 {
			out, err := w.elementsOf(s, c.Args[0], name, depth+1, r, seen)
			if err != nil {
				return nil, err
			}
			if c.Ellipsis.IsValid() {
				if len(c.Args) == 2 {
					more, err := w.elementsOf(s, c.Args[1], name, depth+1, r, seen)
					if err != nil {
						return nil, err
					}
					out = append(out, more...)
				}
				return out, nil
			}
			for _, e := range c.Args[1:] {
				out = append(out, element{s: s, expr: e})
			}
			return out, nil
		}
		f, err := w.callee(s, c)
		if err != nil {
			return nil, err
		}
		if returned := w.resultsAt(f, 0); len(returned) > 0 {
			inner := w.callScope(s, f, c, r)
			var out []element
			for _, e := range returned {
				more, err := w.elementsOf(inner, e, name, depth+1, r, seen)
				if err != nil {
					return nil, err
				}
				out = append(out, more...)
			}
			return out, nil
		}
		return opaque("an element of what a call gives whose returns the walk does not read", c), nil
	case *elementOf:
		outer, err := w.elementsOf(s, c.Expr, name, depth+1, r, seen)
		if err != nil {
			return nil, err
		}
		var out []element
		for _, e := range outer {
			if e.expr == nil {
				out = append(out, e)
				continue
			}
			more, err := w.elementsOf(e.s, e.expr, name, depth+1, r, seen)
			if err != nil {
				return nil, err
			}
			out = append(out, more...)
		}
		return out, nil
	case *ast.Ident:
		if values, _ := s.valuesFor(c); len(values) > 0 {
			decl := s.fn.declOf[c]
			if decl == nil {
				return opaque("an element of a collection whose declaration the walk does not resolve", c), nil
			}
			if p := w.collectionWritten(s.fn, decl); p != nil {
				return opaque(p.form, p.at), nil
			}
			var out []element
			for _, v := range values {
				key := openValue{scope: s.id, value: v}
				if seen[key] {
					continue
				}
				seen[key] = true
				if u, ok := v.expr.(*unread); ok {
					if u.doubt {
						out = append(out, opaque(u.form, u.Expr)...)
					} else if array, ok := u.typ.(*ast.ArrayType); ok && array.Len != nil {
						// An array's zero value holds its element type's zero values; a slice's or
						// a map's holds none.
						out = append(out, element{s: s, expr: w.zeroOf(s.fn.pkg, array.Elt, u.Expr), typ: array.Elt})
					}
					continue
				}
				more, err := w.elementsOf(s.in(v), v.expr, name, depth+1, r, seen)
				if err != nil {
					return nil, err
				}
				out = append(out, more...)
			}
			return out, nil
		}
		if i := slices.Index(s.fn.params, c.Name); i >= 0 {
			if s.call != nil {
				return w.argElements(s.caller, s.call, s.fn, i, name, depth+1, r, seen)
			}
			if r.template == s.fn && s.caller == nil && s.fn.slices[c.Name] && w.isHelperParam(s.fn, c.Name) {
				return []element{{text: "{" + c.Name + "[]}"}}, nil
			}
			return opaque("an element of "+w.parameterForm(s.fn), c), nil
		}
		if key := w.packageVariable(s.fn, c); key != "" {
			return w.packageElements(key, name, c, depth+1, r, seen)
		}
		return opaque("an element of an unresolved collection", c), nil
	case *ast.SelectorExpr:
		if key := w.packageVariable(s.fn, c); key != "" {
			return w.packageElements(key, name, c, depth+1, r, seen)
		}
	}
	return opaque("an element of a collection the walk does not read", x), nil
}

// argElements is each element call, in s's function, gives f's []string parameter i
// (elementsOf): for f's last ...string parameter each argument from i on, or the slice given after
// `...`; an unread part where a use of the parameter in f can write its elements
// (collectionWritten).
func (w *walker) argElements(s *scope, call *ast.CallExpr, f *function, i int, name string, depth int, r *reading, seen map[openValue]bool) ([]element, error) {
	if p := w.collectionWritten(f, f.paramDecl[f.params[i]]); p != nil {
		return []element{{text: "{" + name + "}", part: &part{name: "{" + name + "}", form: p.form, at: p.at}}}, nil
	}
	if f.variadic && i == len(f.params)-1 && !call.Ellipsis.IsValid() {
		var out []element
		if i < len(call.Args) {
			for _, a := range call.Args[i:] {
				out = append(out, element{s: s, expr: a})
			}
		}
		return out, nil
	}
	arg := w.argument(s, call, i, len(f.params))
	if arg == nil {
		return nil, nil
	}
	return w.elementsOf(s, arg, name, depth+1, r, seen)
}

// fieldValues is each value the field x can hold where reading r reads it, nil where x is no field
// of a local: for each value of the local, a struct literal's field (fieldOf), each element's of a
// range over a collection of struct literals, the field's zero value for the local's zero value, and
// an unread part for any other, a doubtful value among them.
func (w *walker) fieldValues(s *scope, x *ast.SelectorExpr, depth int, r *reading) ([]element, error) {
	local, ok := x.X.(*ast.Ident)
	if !ok {
		return nil, nil
	}
	values, _ := s.valuesFor(local)
	if len(values) == 0 {
		return nil, nil
	}
	name := exprName(x)
	opaque := func(form string, at ast.Node) element {
		return element{text: "{" + name + "}", part: &part{name: "{" + name + "}", form: form, at: at}}
	}
	var out []element
	for _, v := range values {
		switch value := v.expr.(type) {
		case *unread:
			if value.doubt {
				out = append(out, opaque(value.form, value.Expr))
				continue
			}
			fields, pkg := w.structFields(s.fn.pkg, value.typ, 0)
			at := slices.IndexFunc(fields, func(field structField) bool { return field.name == x.Sel.Name })
			if at < 0 {
				out = append(out, opaque("a field of a value the walk does not read", value.Expr))
				continue
			}
			out = append(out, element{s: s, expr: w.zeroOf(pkg, fields[at].typ, x)})
		case *elementOf:
			elements, err := w.elementsOf(s.in(v), value.Expr, name, depth+1, r, map[openValue]bool{})
			if err != nil {
				return nil, err
			}
			for _, e := range elements {
				if e.expr == nil {
					out = append(out, e)
					continue
				}
				out = append(out, w.fieldOf(e, x.Sel.Name, name))
			}
		case *ast.CompositeLit:
			out = append(out, w.fieldOf(element{s: s.in(v), expr: value, typ: s.fn.typeOf[v.decl]}, x.Sel.Name, name))
		default:
			out = append(out, opaque("a field of a value the walk does not read", x))
		}
	}
	return out, nil
}

// fieldOf is the field named field of e, a struct literal, as an element: its keyed value, the value
// at the field's place, or the field's zero value; an unread part {name} where e is no struct
// literal of a type the walk knows.
func (w *walker) fieldOf(e element, field, name string) element {
	opaque := element{text: "{" + name + "}", part: &part{name: "{" + name + "}", form: "a field of a value the walk does not read", at: e.expr}}
	lit, ok := ast.Unparen(e.expr).(*ast.CompositeLit)
	if !ok {
		return opaque
	}
	typ := lit.Type
	if typ == nil {
		typ = e.typ
	}
	fields, pkg := w.structFields(e.s.fn.pkg, typ, 0)
	at := slices.IndexFunc(fields, func(f structField) bool { return f.name == field })
	if at < 0 {
		return opaque
	}
	for i, elt := range lit.Elts {
		if keyed, ok := elt.(*ast.KeyValueExpr); ok {
			if key, ok := keyed.Key.(*ast.Ident); ok && key.Name == field {
				return element{s: e.s, expr: keyed.Value}
			}
			continue
		}
		if i == at {
			return element{s: e.s, expr: elt}
		}
	}
	return element{s: e.s, expr: w.zeroOf(pkg, fields[at].typ, lit)}
}

// packageVariable resolves a package variable by its declaration, including an import alias.
// A local or a field whose name happens to match a package variable does not name that variable.
func (w *walker) packageVariable(f *function, e ast.Expr) string {
	return w.variableIn(f.pkg, f.imports, f.declOf, e)
}

// variableIn is the package-level variable e names, by package and name, read in package pkg in a
// file that imports imports, "" where it names none: an identifier of one of pkg's that declOf
// resolves to no local, or a selector of one of an imported package of the module, through the
// import's name or alias, whose name declOf resolves to no local. With declOf nil it names the
// variable by name alone, whatever local shadows it (findWrites).
func (w *walker) variableIn(pkg string, imports map[string]string, declOf map[*ast.Ident]*ast.Ident, e ast.Expr) string {
	var key string
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		if x.Name != "_" && declOf[x] == nil {
			key = pkg + "." + x.Name
		}
	case *ast.SelectorExpr:
		if p, ok := x.X.(*ast.Ident); ok && declOf[p] == nil {
			path := imports[p.Name]
			if path == w.module {
				key = ".." + x.Sel.Name
			} else if strings.HasPrefix(path, w.module+"/") {
				key = strings.TrimPrefix(path, w.module+"/") + "." + x.Sel.Name
			}
		}
	}
	if w.packageVars[key] {
		return key
	}
	return ""
}

// findWrites keys each write of a package-level variable in the walk's input by the variable
// (written). It visits every node of every function body and package-level value of every file the
// walk reads (eachScope), whatever holds it: a function declaration, an init function, a function
// literal at any depth or a package-level initializer, of the variable's package or of another. It
// finds the variable by name (variableIn with no declarations), whether or not a local shadows it,
// at the root of an expression through its parentheses, selectors, indexes, slices and stars: each
// left side of an assignment by any operator, := among them, and of an x++ or x--, the key and
// value a range gives with =, each & of it, and each selector of it but a method call that gets a
// copy of it (copiesReceiver).
func (w *walker) findWrites() {
	_ = w.eachScope(func(s *scope, root ast.Node) error {
		decls := s.fn.decls
		if decls == nil {
			decls = declarationsIn(root)
		}
		rooted := func(e ast.Expr) string {
			for {
				if key := w.variableIn(s.fn.pkg, s.fn.imports, nil, e); key != "" {
					return key
				}
				switch x := e.(type) {
				case *ast.ParenExpr:
					e = x.X
				case *ast.SelectorExpr:
					e = x.X
				case *ast.IndexExpr:
					e = x.X
				case *ast.IndexListExpr:
					e = x.X
				case *ast.SliceExpr:
					e = x.X
				case *ast.StarExpr:
					e = x.X
				default:
					return ""
				}
			}
		}
		write := func(e ast.Expr, at ast.Node) {
			if key := rooted(e); key != "" {
				w.written[key] = append(w.written[key], packageWrite{fn: s.fn, at: at})
			}
		}
		// called is each selector a call calls, which the inspection meets after its call.
		called := map[*ast.SelectorExpr]bool{}
		ast.Inspect(root, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range x.Lhs {
					write(lhs, lhs)
				}
			case *ast.IncDecStmt:
				write(x.X, x.X)
			case *ast.RangeStmt:
				if x.Tok != token.ASSIGN {
					break
				}
				for _, e := range []ast.Expr{x.Key, x.Value} {
					if e != nil {
						write(e, e)
					}
				}
			case *ast.UnaryExpr:
				if x.Op == token.AND {
					write(x.X, x)
				}
			case *ast.CallExpr:
				if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
					called[sel] = true
				}
			case *ast.SelectorExpr:
				if !called[x] || !w.copiesReceiver(s.fn.pkg, s.fn.imports, decls, x.X, x.Sel.Name) {
					write(x.X, x)
				}
			}
			return true
		})
		return nil
	})
}

// packageElements reads a finite string literal collection only after every use in the walked
// source is proved read-only. String elements do not themselves expose mutable references.
// Other collection shapes remain unread rather than assuming their nested values are immutable.
func (w *walker) packageElements(key, name string, at ast.Expr, depth int, r *reading, seen map[openValue]bool) ([]element, error) {
	if err := w.packageValueReason(key); err != nil {
		return nil, err
	}
	pkg := key[:strings.LastIndex(key, ".")]
	lit, ok := ast.Unparen(w.constants[key]).(*ast.CompositeLit)
	var typ ast.Expr
	complete := true
	if ok {
		switch t := lit.Type.(type) {
		case *ast.ArrayType:
			typ, complete = t.Elt, completeLiteral(lit, t)
		case *ast.MapType:
			typ = t.Value
		}
	}
	p := w.packageCollectionWritten(key)
	if p == nil && (!complete || !w.isStringType(pkg, typ, 0)) {
		p = &part{form: "an element of a package collection whose finite string elements the walk does not read", at: at}
	}
	if p != nil {
		return []element{{text: "{" + name + "}", part: &part{name: "{" + name + "}", form: p.form, at: p.at}}}, nil
	}
	return w.elementsOf(w.constScope(key), lit, name, depth+1, r, seen)
}

// collectionSite is one use of a package-level collection that can write or share its elements
// (collectionUse), and the package the use is in.
type collectionSite struct {
	pkg  string
	part *part
}

// packageCollectionSites is each use, in function bodies and package initializers across every
// walked package, that can share the elements of the package-level collection key, or write them
// through a share: a return, an alias, an address, a method or an unchecked call. It finds the
// collection by name, as findWrites finds its writes, whether or not a local shadows the name, and
// holds a package initializer's use to the same rule as a function's (collectionUse), with the
// parents of its value's nodes.
func (w *walker) packageCollectionSites(key string) []collectionSite {
	if sites, ok := w.packageSites[key]; ok {
		return sites
	}
	w.packageSites[key] = nil
	var sites []collectionSite
	_ = w.eachScope(func(s *scope, root ast.Node) error {
		if s.fn.decl == nil {
			if s.fn.parents == nil {
				s.fn.parents = map[ast.Node]ast.Node{}
			}
			addParents(s.fn.parents, root)
		}
		ast.Inspect(root, func(n ast.Node) bool {
			e, ok := n.(ast.Expr)
			if !ok || w.variableIn(s.fn.pkg, s.fn.imports, nil, e) != key {
				return true
			}
			if id, ok := e.(*ast.Ident); ok {
				if parent, ok := s.fn.parents[id].(*ast.SelectorExpr); ok && parent.Sel == id {
					return true
				}
			}
			if form := w.collectionUse(s, e); form != "" {
				sites = append(sites, collectionSite{pkg: s.fn.pkg, part: &part{form: form, at: e}})
			}
			return false
		})
		return nil
	})
	w.packageSites[key] = sites
	return sites
}

// packageCollectionWritten is why the walk cannot read the elements of the package-level
// collection key at any time, nil where it can: its first write in the walk's input (written),
// else its first use that can share them (packageCollectionSites).
func (w *walker) packageCollectionWritten(key string) *part {
	if writes := w.written[key]; len(writes) > 0 {
		return &part{form: "a write of the package collection", at: writes[0].at}
	}
	if sites := w.packageCollectionSites(key); len(sites) > 0 {
		return sites[0].part
	}
	return nil
}

// heldAt is whether the package-level collection key, which nothing in the walk's input writes
// (global), holds the elements its value gives when reader reads it: at any time, for reader "",
// where no use can share them; or while the package reader gives its package-level values, where
// each such use is in a package that imports reader (dependsOn). Go gives a package its values
// after those of the packages it imports and before it runs any function of a package that imports
// it, so no such use has run by then.
func (w *walker) heldAt(key, reader string) bool {
	for _, site := range w.packageCollectionSites(key) {
		if reader == "" || !w.dependsOn(site.pkg, reader) {
			return false
		}
	}
	return true
}

// dependsOn is whether the package pkg imports the package on, directly or through others.
func (w *walker) dependsOn(pkg, on string) bool {
	seen := map[string]bool{}
	queue := slices.Clone(w.imports[pkg])
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if next == on {
			return true
		}
		if !seen[next] {
			seen[next] = true
			queue = append(queue, w.imports[next]...)
		}
	}
	return false
}

// addParents keys each node under root by its parent in parents.
func addParents(parents map[ast.Node]ast.Node, root ast.Node) {
	var stack []ast.Node
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if len(stack) > 0 {
			parents[n] = stack[len(stack)-1]
		}
		stack = append(stack, n)
		return true
	})
}

// collectionWritten is why the walk cannot read the elements of the collection decl declares in f,
// nil where it can: the first use of it that can write its elements (collectionUse), each made once.
func (w *walker) collectionWritten(f *function, decl *ast.Ident) *part {
	if decl == nil {
		return &part{form: "a collection whose declaration the walk does not resolve", at: f.decl}
	}
	if f.decl.Body == nil {
		return nil
	}
	if p, ok := w.collections[decl]; ok {
		return p
	}
	// A use inside its own check, a parameter its own function passes on, reads none.
	w.collections[decl] = nil
	s := w.scopeOf(f)
	var found *part
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		if found != nil {
			return false
		}
		if id, ok := n.(*ast.Ident); ok && id != decl && f.declOf[id] == decl {
			if form := w.collectionUse(s, id); form != "" {
				found = &part{form: form, at: id}
			}
		}
		return true
	})
	w.collections[decl] = found
	return found
}

// collectionUse reports a use, in s's function or package-level value, that could write or expose
// the collection's elements. Returns expose aliases just like assignments: a function receiving a
// slice is not read-only if it returns that slice. The permitted calls below either inspect or
// copy elements, or pass the collection to a checked parameter of a slice or array type that
// neither writes nor returns it, or that only returns it or a slice of it (returnsOnlyAlias), where
// the call's own use is then held to the same rule.
func (w *walker) collectionUse(s *scope, id ast.Expr) string {
	f := s.fn
	switch parent := f.parents[id].(type) {
	case *ast.AssignStmt:
		if slices.Contains(parent.Lhs, ast.Expr(id)) {
			return ""
		}
		return "a copy into another variable, through which its elements can be written"
	case *ast.RangeStmt:
		return ""
	case *ast.ReturnStmt:
		return "a returned collection, through which its caller can write the original elements"
	case *ast.BinaryExpr:
		return ""
	case *ast.IndexExpr:
		if parent.X != ast.Expr(id) {
			return ""
		}
		switch grand := f.parents[parent].(type) {
		case *ast.AssignStmt:
			if slices.Contains(grand.Lhs, ast.Expr(parent)) {
				return "a write of its element"
			}
		case *ast.IncDecStmt:
			return "a write of its element"
		case *ast.UnaryExpr:
			if grand.Op == token.AND {
				return "its element's address, through which the element can be written"
			}
		case *ast.SelectorExpr:
			return "a method or field of its element, which can expose mutable elements"
		}
		return ""
	case *ast.CallExpr:
		if parent.Fun == ast.Expr(id) {
			return ""
		}
		i := slices.Index(parent.Args, ast.Expr(id))
		if _, send := w.sqlArgument(s, parent); send && i >= 1 {
			return ""
		}
		if fun, ok := parent.Fun.(*ast.Ident); ok && f.declOf[fun] == nil && w.functions[f.pkg+"."+fun.Name] == nil {
			switch fun.Name {
			case "len", "cap":
				return ""
			case "copy":
				if i == 1 {
					return ""
				}
			case "append":
				if i != 0 {
					return ""
				}
				switch grand := f.parents[parent].(type) {
				case *ast.AssignStmt:
					if at := slices.Index(grand.Rhs, ast.Expr(parent)); at >= 0 && at < len(grand.Lhs) {
						if lhs, ok := grand.Lhs[at].(*ast.Ident); ok {
							if used, ok := id.(*ast.Ident); ok && lhs.Name == used.Name && f.declOf[lhs] == f.declOf[used] {
								return ""
							}
						}
					}
				case *ast.RangeStmt:
					return ""
				}
				return "an append whose result can share its elements"
			}
		}
		if sel, ok := parent.Fun.(*ast.SelectorExpr); ok {
			if p, ok := sel.X.(*ast.Ident); ok && f.declOf[p] == nil {
				switch p.Name + "." + sel.Sel.Name {
				case "strings.Join", "slices.Contains", "slices.Index", "slices.Equal", "slices.Clone":
					return ""
				}
				if p.Name == "fmt" {
					return ""
				}
			}
		}
		if g, err := w.callee(s, parent); err == nil && g != nil && g.decl.Body != nil && i >= 0 {
			at := i
			if g.variadic && at >= len(g.params)-1 {
				at = len(g.params) - 1
			}
			if at < len(g.params) && w.plainCollection(g.pkg, g.paramTypes[g.params[at]]) && (!g.variadic || at < len(g.params)-1 || parent.Ellipsis.IsValid()) {
				decl := g.paramDecl[g.params[at]]
				if w.collectionWritten(g, decl) == nil {
					return ""
				}
				if w.returnsOnlyAlias(g, decl) {
					return w.collectionUse(s, parent)
				}
			}
		}
		return "a call that can write its elements"
	case *ast.SelectorExpr:
		return "a method called on it, which can write its elements"
	case *ast.UnaryExpr:
		if parent.Op == token.AND {
			return "a write through its address"
		}
		return ""
	case *ast.SliceExpr:
		// A slice of it shares its elements, so the slice's own use is held to the same rule.
		if parent.X == id {
			return w.collectionUse(s, parent)
		}
		return ""
	case *ast.KeyValueExpr, *ast.CompositeLit:
		return "a place in a literal, through which its elements can be written"
	case *ast.SendStmt:
		return "a send on a channel, whose receiver can write its elements"
	}
	return "a use the walk does not follow, which can write its elements"
}

// plainCollection is whether t, a parameter's declared type in package pkg, is a slice, an array
// or a ...T whose elements hold no reference (plainType), so a function that neither writes nor
// exposes the collection cannot change what an element holds.
func (w *walker) plainCollection(pkg string, t ast.Expr) bool {
	switch x := t.(type) {
	case *ast.ArrayType:
		return w.plainType(pkg, x.Elt, 0)
	case *ast.Ellipsis:
		return w.plainType(pkg, x.Elt, 0)
	}
	return false
}

// plainType is whether a value of type t, in package pkg, holds no reference: a text, a number, a
// truth value, an array of such or a struct of such, or a package-level type declared as one.
func (w *walker) plainType(pkg string, t ast.Expr, depth int) bool {
	if depth > maxDepth {
		return false
	}
	switch x := ast.Unparen(t).(type) {
	case *ast.Ident:
		if x.Name == "string" || x.Name == "bool" || numberTypes[x.Name] {
			return true
		}
		declared, ok := w.types[pkg+"."+x.Name]
		return ok && w.plainType(pkg, declared, depth+1)
	case *ast.SelectorExpr:
		if p, ok := x.X.(*ast.Ident); ok {
			if key, ok := w.typeShort[p.Name+"."+x.Sel.Name]; ok {
				return w.plainType(key[:strings.LastIndex(key, ".")], w.types[key], depth+1)
			}
		}
	case *ast.ArrayType:
		return x.Len != nil && w.plainType(pkg, x.Elt, depth+1)
	case *ast.StructType:
		for _, field := range x.Fields.List {
			if !w.plainType(pkg, field.Type, depth+1) {
				return false
			}
		}
		return true
	}
	return false
}

// returnsOnlyAlias is whether g, a function of one result, uses the collection decl declares only
// as collectionUse permits, or by returning it or a slice of it from g itself (not from a function
// literal inside g): a call of g then gives back an alias of its argument and writes none of it.
// Each is decided once; a decision under way reads as false.
func (w *walker) returnsOnlyAlias(g *function, decl *ast.Ident) bool {
	if decided, ok := w.aliasReturns[decl]; ok {
		return decided
	}
	w.aliasReturns[decl] = false
	only := decl != nil && len(resultFields(g.decl.Type)) == 1
	if only {
		s := w.scopeOf(g)
		ast.Inspect(g.decl.Body, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !only || !ok || id == decl || g.declOf[id] != decl || w.collectionUse(s, id) == "" {
				return only
			}
			use := ast.Node(id)
			if slice, ok := g.parents[id].(*ast.SliceExpr); ok && slice.X == ast.Expr(id) {
				use = slice
			}
			ret, ok := g.parents[use].(*ast.ReturnStmt)
			only = ok && len(ret.Results) == 1
			for p := g.parents[use]; only && p != nil; p = g.parents[p] {
				if _, literal := p.(*ast.FuncLit); literal {
					only = false
				}
			}
			return only
		})
	}
	w.aliasReturns[decl] = only
	return only
}

// writable is nil where the walk can write picked, a value of a form it does not read as an
// expression (unread), as the one part {name} of its local: where every value the variable picked is
// given to takes is of such a form and none can hold table text (cannotHold). Else it is why a
// send cannot read a text that reads the variable: it takes a value the walk reads beside picked,
// or a value that can hold table text, the first of the two in the variable's values. besideOnly is
// whether the variable takes a value the walk reads and no value of it can hold table text: such a
// variable fails only a statement, whose texts would write it two ways, and no send that reads no
// table (readSent).
func (w *walker) writable(s *scope, picked *value) (besideOnly bool, err error) {
	holds := false
	for _, v := range s.locals[picked.local] {
		if v.decl != nil && picked.decl != nil && v.decl != picked.decl {
			continue
		}
		u, ok := v.expr.(*unread)
		if !ok {
			if err == nil {
				err = w.unreadReason(picked.local, picked.expr.(*unread), "beside a value the walk reads")
			}
			continue
		}
		if !w.cannotHold(s, u, 0, visited{}) {
			holds = true
			if err == nil {
				err = w.unreadReason(picked.local, u, "and that value can hold table text")
			}
		}
	}
	return err != nil && !holds, err
}

// unreadReason is why a send cannot read a text that reads the local name, which takes u.
func (w *walker) unreadReason(name string, u *unread, why string) error {
	position := w.files.Position(u.Pos())
	return unreadable(fmt.Sprintf("that reads the local %s, which takes a value the walk does not read (%s) at %s:%d, %s",
		name, u.form, position.Filename, position.Line, why))
}

// writtenReason is why a send cannot read a text that reads the package-level variable name, which
// write writes (findWrites).
func (w *walker) writtenReason(name string, write packageWrite, why string) error {
	position := w.files.Position(write.at.Pos())
	return unreadable(fmt.Sprintf("that reads the package-level variable %s, which %s %s gives a value the walk does not read at %s:%d%s",
		name, write.fn.pkg, write.fn.name, position.Filename, position.Line, why))
}

// packageValueReason refuses any variable with a //go: directive, and a string variable whose
// initializer is not proved beyond linker -X. Existing write diagnostics take precedence over -X.
func (w *walker) packageValueReason(key string) error {
	if directive := w.directives[key]; directive != nil {
		position := w.files.Position(directive.Pos())
		return unreadable(fmt.Sprintf("that reads the package-level variable %s, whose declaration carries %s at %s:%d, so its value can come from outside the source",
			key, directive.Text, position.Filename, position.Line))
	}
	if w.packageVars[key] && len(w.written[key]) == 0 && w.packageString(key, 0) &&
		!w.beyondLinkerX(w.constScope(key), w.constants[key]) {
		position := w.files.Position(w.varDecls[key].Pos())
		return unreadable(fmt.Sprintf("that reads the package-level string variable %s declared at %s:%d, whose initializer is not proved beyond linker -X; use a constant for source-only text",
			key, position.Filename, position.Line))
	}
	return nil
}

// packageString identifies a string or named-string package value without evaluating its text.
// An inferred type follows the initializer; an explicit type takes precedence over its value.
func (w *walker) packageString(key string, depth int) bool {
	if depth > maxDepth {
		return false
	}
	s := w.constScope(key)
	if typ := w.varTypes[key]; typ != nil {
		return w.stringTypeIn(s, typ)
	}
	return w.stringValue(s, w.constants[key], depth+1)
}

// stringTypeIn resolves a named string type using each declaration's imports, including aliases.
func (w *walker) stringTypeIn(s *scope, typ ast.Expr) bool {
	pkg, imports := s.fn.pkg, s.fn.imports
	for depth := 0; depth <= maxDepth; depth++ {
		var key string
		switch x := ast.Unparen(typ).(type) {
		case *ast.Ident:
			if x.Name == "string" {
				return true
			}
			key = pkg + "." + x.Name
		case *ast.SelectorExpr:
			p, ok := x.X.(*ast.Ident)
			if !ok {
				return false
			}
			path := imports[p.Name]
			switch {
			case path == w.module:
				pkg = "."
			case strings.HasPrefix(path, w.module+"/"):
				pkg = strings.TrimPrefix(path, w.module+"/")
			default:
				return false
			}
			key = pkg + "." + x.Sel.Name
		default:
			return false
		}
		typ, imports = w.types[key], w.constImports[key]
	}
	return false
}

// stringValue identifies the string-valued expressions the text readers can evaluate.
func (w *walker) stringValue(s *scope, e ast.Expr, depth int) bool {
	if depth > maxDepth {
		return false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		return x.Kind == token.STRING
	case *ast.Ident:
		return w.packageString(s.fn.pkg+"."+x.Name, depth+1)
	case *ast.SelectorExpr:
		if key := w.externalConstant(s, x); key != "" {
			return w.packageString(key, depth+1)
		}
		if key := w.packageVariable(s.fn, x); key != "" {
			return w.packageString(key, depth+1)
		}
		if pkg, ok := x.X.(*ast.Ident); ok {
			if _, ok := w.short[pkg.Name+"."+x.Sel.Name]; ok {
				return w.packageString(w.constPkg[pkg.Name+"."+x.Sel.Name]+"."+x.Sel.Name, depth+1)
			}
		}
	case *ast.BinaryExpr:
		return x.Op == token.ADD && (w.stringValue(s, x.X, depth+1) || w.stringValue(s, x.Y, depth+1))
	case *ast.TypeAssertExpr:
		return w.stringTypeIn(s, x.Type)
	case *ast.CallExpr:
		if w.stringTypeIn(s, x.Fun) {
			return true
		}
		if literal, ok := ast.Unparen(x.Fun).(*ast.FuncLit); ok {
			fields := resultFields(literal.Type)
			return len(fields) == 1 && w.isStringType(s.fn.pkg, fields[0].typ, 0)
		}
		if found := w.callees(s, x); len(found) == 1 {
			fields := resultFields(found[0].decl.Type)
			return len(fields) == 1 && w.isStringType(found[0].pkg, fields[0].typ, 0)
		}
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if p, ok := sel.X.(*ast.Ident); ok {
				name := s.fn.imports[p.Name] + "." + sel.Sel.Name
				return name == "fmt.Sprintf" || stdFunctions[name] &&
					name != "strings.Contains" && name != "strings.HasPrefix" && name != "strings.HasSuffix"
			}
		}
	case *resultOf:
		if found := w.callees(s, x.CallExpr); len(found) == 1 {
			fields := resultFields(found[0].decl.Type)
			return x.index < len(fields) && w.isStringType(found[0].pkg, fields[x.index].typ, 0)
		}
	}
	return false
}

// beyondLinkerX proves an initializer cannot be replaced by -X only from an actual function
// call declared in the walked source (a literal included), or a read of another package variable.
// Conversions and unclassified expressions prove nothing. Inputs remain subject to their own reads.
func (w *walker) beyondLinkerX(s *scope, e ast.Expr) bool {
	if e == nil {
		return false
	}
	beyond := false
	ast.Inspect(e, func(n ast.Node) bool {
		if beyond {
			return false
		}
		expr, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		if w.packageVariable(s.fn, expr) != "" {
			beyond = true
			return false
		}
		switch x := expr.(type) {
		case *ast.CallExpr:
			_, literal := ast.Unparen(x.Fun).(*ast.FuncLit)
			beyond = literal || len(w.callees(s, x)) > 0
		case *ast.SelectorExpr:
			// Sel is a field or imported name, not a bare name of the current package.
			beyond = w.beyondLinkerX(s, x.X)
			return false
		}
		return !beyond
	})
	return beyond
}

// packageInputs checks dependencies whose numeric or boolean text otherwise stays a placeholder.
// A conversion, comparison or len must not hide a refused package value. Unknown local values
// remain placeholders; only their package inputs are checked, without choosing text alternatives.
func (w *walker) packageInputs(s *scope, e ast.Expr, depth int, seen visited) error {
	if depth > maxDepth {
		return tooDeep
	}
	if e == nil || seen[e] {
		return nil
	}
	seen[e] = true
	switch x := e.(type) {
	case *unread:
		for _, from := range x.from {
			if err := w.packageInputs(s, from, depth+1, seen); err != nil {
				return err
			}
		}
		return nil
	case *elementOf:
		return w.packageInputs(s, x.Expr, depth+1, seen)
	case *resultOf:
		return w.packageInputs(s, x.CallExpr, depth+1, seen)
	}
	var err error
	ast.Inspect(e, func(n ast.Node) bool {
		if err != nil {
			return false
		}
		expr, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		if key := w.packageVariable(s.fn, expr); key != "" {
			err = w.packageValueReason(key)
			if writes := w.written[key]; err == nil && len(writes) > 0 && !w.nonTextVar(key) {
				err = w.writtenReason(key, writes[0], "")
			}
			if err == nil {
				err = w.packageInputs(w.constScope(key), w.constants[key], depth+1, seen)
			}
			return false
		}
		switch x := expr.(type) {
		case *ast.Ident:
			if arg, ok := s.args[x.Name]; ok {
				if err = w.packageInputs(s.caller, arg, depth+1, seen); err != nil {
					return false
				}
			}
			for _, v := range s.valuesOf(x.Name) {
				if err = w.packageInputs(s.in(v), v.expr, depth+1, seen); err != nil {
					break
				}
			}
		case *ast.SelectorExpr:
			err = w.packageInputs(s, x.X, depth+1, seen)
			return false
		case *ast.CallExpr:
			for _, f := range w.callees(s, x) {
				if seen[f] {
					continue
				}
				seen[f] = true
				for i := range resultFields(f.decl.Type) {
					for _, returned := range w.resultsAt(f, i) {
						if err = w.packageInputs(w.scopeOf(f), returned, depth+1, seen); err != nil {
							return false
						}
					}
				}
			}
		}
		return err == nil
	})
	return err
}

// writtenText is the text of the package-level variable key, read as name, which the walk's input
// writes (written): a failure of the send, but where the variable holds no name as text
// (nonTextVar), the one part {name}, which fails only a statement (readSent), as a variable that
// takes such a value beside a value the walk reads does (writable).
func (w *walker) writtenText(key, name string, r *reading) (string, error) {
	err := w.writtenReason(name, w.written[key][0], "")
	if !w.nonTextVar(key) {
		return "", err
	}
	if r.beside == nil {
		r.beside = err
	}
	return "{" + name + "}", nil
}

// nonTextVar is whether the package-level variable key, by package and name, holds no name as
// text: its declared type is a type of numbers or booleans (nonTextType), or, where it declares
// none, its value is a literal that is no string.
func (w *walker) nonTextVar(key string) bool {
	if t := w.varTypes[key]; t != nil {
		return w.nonTextType(key[:strings.LastIndex(key, ".")], t, 0)
	}
	lit, ok := w.constants[key].(*ast.BasicLit)
	return ok && lit.Kind != token.STRING
}

// partReason reports the unknown SQL-capable part p. visible changes only the diagnostic prefix,
// never whether the send is refused.
func (w *walker) partReason(p *part, visible bool) error {
	position := w.files.Position(p.at.Pos())
	prefix := "that holds no table text the walk can see, but holds "
	if visible {
		prefix = "that holds table text and also holds "
	}
	return unreadable(fmt.Sprintf("%s%s, a part it cannot read (%s) at %s:%d, which can hold table text",
		prefix, p.name, p.form, position.Filename, position.Line))
}

// cannotHold is whether the walk can tell that u, a value of a local of s's function, holds no
// table text: u is no doubtful value, and each expression it is drawn from holds none (noTable).
func (w *walker) cannotHold(s *scope, u *unread, depth int, seen visited) bool {
	if u.doubt {
		return false
	}
	for _, from := range u.from {
		if !w.noTable(s, from, depth+1, seen) {
			return false
		}
	}
	return true
}

// noTable is whether the walk can tell that e, in s's function, holds no table text: a literal
// that holds none, a sum, a composite literal or a type assertion of such texts, a call whose text
// comes from such arguments alone (fromArguments), a constant whose value holds none, and a local
// each of whose values holds none (cannotHold for an unread one). A parameter's incoming value, a
// package-level variable the walk's input writes, and each other expression, any other call among
// them, can hold any text.
func (w *walker) noTable(s *scope, e ast.Expr, depth int, seen visited) bool {
	if depth > maxDepth {
		return false
	}
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return true
		}
		text, err := strconv.Unquote(x.Value)
		return err == nil && !w.relation.MatchString(text)
	case *ast.ParenExpr:
		return w.noTable(s, x.X, depth+1, seen)
	case *ast.TypeAssertExpr:
		return w.noTable(s, x.X, depth+1, seen)
	case *ast.BinaryExpr:
		return w.noTable(s, x.X, depth+1, seen) && w.noTable(s, x.Y, depth+1, seen)
	case *ast.CompositeLit:
		_, isMap := x.Type.(*ast.MapType)
		for _, element := range x.Elts {
			if keyed, ok := element.(*ast.KeyValueExpr); ok {
				if _, field := keyed.Key.(*ast.Ident); (isMap || !field) && !w.noTable(s, keyed.Key, depth+1, seen) {
					return false
				}
				element = keyed.Value
			}
			if !w.noTable(s, element, depth+1, seen) {
				return false
			}
		}
		return true
	case *ast.CallExpr:
		if !w.fromArguments(s, x) {
			return false
		}
		for _, arg := range x.Args {
			if !w.noTable(s, arg, depth+1, seen) {
				return false
			}
		}
		return true
	case *unread:
		return w.cannotHold(s, x, depth+1, seen)
	case *ast.Ident:
		if values, _ := s.valuesFor(x); len(values) > 0 {
			for _, v := range values {
				if seen[v] {
					continue
				}
				seen[v] = true
				if !w.noTable(s.in(v), v.expr, depth+1, seen) {
					return false
				}
			}
			return true
		}
		if slices.Contains(s.fn.params, x.Name) {
			return false
		}
		if x.Name == "true" || x.Name == "false" || x.Name == "nil" || x.Name == "iota" {
			return true
		}
		return w.constantHoldsNone(s.fn.pkg+"."+x.Name, depth, seen)
	case *ast.SelectorExpr:
		if key := w.externalConstant(s, x); key != "" {
			return w.constantHoldsNone(key, depth, seen)
		}
		if p, ok := x.X.(*ast.Ident); ok {
			if pkg, ok := w.constPkg[p.Name+"."+x.Sel.Name]; ok {
				return w.constantHoldsNone(pkg+"."+x.Sel.Name, depth, seen)
			}
		}
	}
	return false
}

// constantHoldsNone is whether the package-level constant or variable key, by package and name,
// holds no table text: it has a value, which holds none, and nothing in the walk's input writes it.
func (w *walker) constantHoldsNone(key string, depth int, seen visited) bool {
	value, ok := w.constants[key]
	if !ok || len(w.written[key]) > 0 {
		return false
	}
	if seen[key] {
		return true
	}
	seen[key] = true
	return w.noTable(w.constScope(key), value, depth+1, seen)
}

// fromArguments is whether call, in s's function, makes its text from its arguments alone: a call
// of the builtin append, string, min or max, or of a function of the packages fmt, strings, strconv
// or slices, where no local and no function of the walk takes that name.
func (w *walker) fromArguments(s *scope, call *ast.CallExpr) bool {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		switch fun.Name {
		case "append", "string", "min", "max":
			return s.fn.declOf[fun] == nil && w.functions[s.fn.pkg+"."+fun.Name] == nil
		}
	case *ast.SelectorExpr:
		if p, ok := fun.X.(*ast.Ident); ok && s.fn.declOf[p] == nil {
			switch p.Name {
			case "fmt", "strings", "strconv", "slices":
				return true
			}
		}
	}
	return false
}

func exprName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprName(x.X) + "." + x.Sel.Name
	}
	return fmt.Sprintf("%T", e)
}

// result lists the statements of every function and of each package-level value, in source order,
// each call once for each distinct text it can send (readSent), through each value its function
// gives each variable the text reads (the package's doc), each return of each call whose result it
// reads, each element of each range, each template of the helper it goes through, and package-level
// constants; and each send of a migration's SQL (migrationSent). It lists the named calls and the
// methods too. It fails naming a send whose text it cannot read or that holds an unknown SQL-capable
// part, and a call two methods could answer.
func (w *walker) result() (Result, error) {
	var out Result
	for _, f := range w.order {
		if f.decl.Recv != nil {
			out.Declarations = append(out.Declarations, Declaration{Package: f.pkg, Receiver: f.recv, Name: f.decl.Name.Name})
		}
		if f.decl.Body == nil {
			continue
		}
		order := 0
		if err := w.sendsIn(w.scopeOf(f), f.decl.Body, &order, &out); err != nil {
			return Result{}, err
		}
	}
	for _, file := range w.parsed {
		for _, decl := range file.tree.Decls {
			d, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range d.Specs {
				v, ok := spec.(*ast.ValueSpec)
				if !ok || len(v.Values) == 0 {
					continue
				}
				s := packageScope(file.pkg)
				s.fn.imports = file.imports
				var names []string
				for _, name := range v.Names {
					names = append(names, name.Name)
				}
				s.fn.name = "declaration " + strings.Join(names, ", ")
				order := 0
				for _, value := range v.Values {
					if err := w.sendsIn(s, value, &order, &out); err != nil {
						return Result{}, err
					}
				}
			}
		}
	}
	for _, statements := range [][]Statement{out.Statements, out.Migrations} {
		sort.SliceStable(statements, func(i, j int) bool {
			if statements[i].Package != statements[j].Package {
				return statements[i].Package < statements[j].Package
			}
			if statements[i].Function != statements[j].Function {
				return statements[i].Function < statements[j].Function
			}
			return statements[i].Order < statements[j].Order
		})
	}
	return out, nil
}

// sendsIn lists each statement and migration a call in root, read in s, sends, counting them in
// order, and each call of a named method.
func (w *walker) sendsIn(s *scope, root ast.Node, order *int, out *Result) error {
	var err error
	ast.Inspect(root, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || err != nil {
			return err == nil
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && slices.Contains(w.methods, sel.Sel.Name) {
			position := w.files.Position(call.Pos())
			out.Calls = append(out.Calls, Call{Package: s.fn.pkg, Function: s.fn.name, Method: sel.Sel.Name, File: position.Filename, Line: position.Line})
		}
		var texts []string
		var migration bool
		if texts, migration, err = w.statementTexts(s, call); err != nil || (texts == nil && !migration) {
			return err == nil
		}
		*order++
		position := w.files.Position(call.Pos())
		if migration {
			arg, _ := w.sqlArgument(s, call)
			out.Migrations = append(out.Migrations, Statement{
				Package: s.fn.pkg, Function: s.fn.name, Order: *order, Text: "{" + exprName(ast.Unparen(arg)) + "}",
				File: position.Filename, Line: position.Line,
			})
			return true
		}
		for _, text := range texts {
			out.Statements = append(out.Statements, Statement{
				Package: s.fn.pkg, Function: s.fn.name, Order: *order, Text: text,
				File: position.Filename, Line: position.Line,
			})
		}
		return true
	})
	return err
}

// statementTexts is what call, in s's function, sends: each distinct flattened text of a statement,
// sorted (readSent); or true where it sends a migration's SQL (migrationSent); or neither, where it
// sends no statement: it is no send, or every text it can send is fully read and names no table
// relation, or it sends a text its function's parameters give and every place the source names
// that function is a call the walk reads, whose callers send its texts.
func (w *walker) statementTexts(s *scope, call *ast.CallExpr) ([]string, bool, error) {
	if w.migrationSent(s, call) {
		return nil, true, nil
	}
	arg, found, err := w.sentOf(s, call)
	if err != nil || !found {
		return nil, false, err
	}
	params, err := w.sentParams(s, arg, 0, visited{})
	if err != nil {
		return nil, false, w.atSend(s, call, "sends", err)
	}
	// A send of the function's own parameters is its callers' to read; one of its receiver's is read
	// here, the receiver a part the walk cannot read.
	if s.fn.escaped == nil && slices.ContainsFunc(params, func(p string) bool { return slices.Contains(s.fn.params, p) }) {
		return nil, false, nil
	}
	texts, err := w.readSent(s, call, arg)
	return texts, false, err
}

// readSent reads every source alternative before classifying a runtime send. Any remaining
// SQL-capable part refuses it, whether or not the table is visible. Every readable string helper
// return is emitted as text: even a clause with no table name can remove or broaden a bound.
// Once every alternative is fully read, those that name no table relation are another table's
// statements and are dropped; an alternative with an unread SQL-capable part is never dropped.
func (w *walker) readSent(s *scope, call *ast.CallExpr, arg sent) ([]string, error) {
	var templates []template
	if arg.through != nil {
		var err error
		templates, err = w.templatesOf(arg.through)
		if err != nil {
			return nil, err
		}
	}
	read, err := w.readTexts(s, call, arg, templates, nil)
	if err != nil {
		return nil, err
	}
	visible := false
	for _, t := range read {
		visible = visible || w.relation.MatchString(t.text)
	}
	for _, t := range read {
		if t.part != nil {
			return nil, w.atSend(s, call, "sends", w.partReason(t.part, visible))
		}
	}
	if !visible {
		return nil, nil
	}
	texts := make([]string, 0, len(read))
	for _, t := range read {
		if t.beside != nil {
			return nil, t.beside
		}
		if w.relation.MatchString(t.text) {
			texts = append(texts, flatten(t.text))
		}
	}
	slices.Sort(texts)
	return slices.Compact(texts), nil
}

// migrationSent is whether call, in s's function, sends the SQL of a migration: a send whose text is
// the field SQL of a parameter whose declared type is migrations.Migration of
// internal/store/migrations, a struct type with a string field SQL, and which the function gives no
// other value. The send is recognized by that type and field alone, whatever its function's name.
func (w *walker) migrationSent(s *scope, call *ast.CallExpr) bool {
	arg, ok := w.sqlArgument(s, call)
	if !ok || s.fn.decl == nil {
		return false
	}
	sel, ok := ast.Unparen(arg).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != migrationField {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	decl := s.fn.paramDecl[x.Name]
	if decl == nil || s.fn.declOf[x] != decl {
		return false
	}
	values := 0
	for _, v := range s.locals[x.Name] {
		if v.decl == decl {
			values++
		}
	}
	return values == 1 && w.isMigrationType(s.fn, s.fn.paramTypes[x.Name])
}

// isMigrationType is whether t, written in f, is migrations.Migration of internal/store/migrations
// (migrationPackage, migrationType), and that type a struct whose field SQL is a string.
func (w *walker) isMigrationType(f *function, t ast.Expr) bool {
	var pkg, name string
	switch x := ast.Unparen(t).(type) {
	case *ast.Ident:
		pkg, name = f.pkg, x.Name
	case *ast.SelectorExpr:
		p, ok := x.X.(*ast.Ident)
		if !ok {
			return false
		}
		path, ok := f.imports[p.Name]
		if !ok || !strings.HasPrefix(path, w.module+"/") {
			return false
		}
		pkg, name = strings.TrimPrefix(path, w.module+"/"), x.Sel.Name
	default:
		return false
	}
	if pkg != migrationPackage || name != migrationType {
		return false
	}
	declared, ok := w.types[pkg+"."+name].(*ast.StructType)
	if !ok {
		return false
	}
	for _, field := range declared.Fields.List {
		for _, fieldName := range field.Names {
			if fieldName.Name == migrationField && isString(field.Type) {
				return true
			}
		}
	}
	return false
}

// references sets each helper's escaped (function): the first place the source names it other than
// as the function of a call the walk reads. A function is named by its name in its package and by
// its package's name and its own elsewhere; a call of it there is read where the walk resolves it to
// the function (callees). A source-declared struct field is not a method reference. Other selectors
// of a helper method's name may name it in its package, or in any package where it is exported.
// Sends, calls whose arguments its parameters cannot take, and calls of its package that the walk
// resolves are read; an unresolved call from another package is not.
func (w *walker) references() {
	_ = w.eachScope(func(s *scope, root ast.Node) error {
		callOf := map[ast.Expr]*ast.CallExpr{}
		excluded := map[ast.Node]bool{}
		escape := func(f *function, at ast.Node) {
			if f.escaped == nil && len(f.helperParams) > 0 {
				f.escaped = at
			}
		}
		ast.Inspect(root, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncType, *ast.StructType, *ast.InterfaceType, *ast.TypeSpec:
				return false
			case *ast.CallExpr:
				callOf[x.Fun] = x
			case *ast.CompositeLit:
				excluded[x.Type] = true
				if _, isMap := x.Type.(*ast.MapType); !isMap {
					for _, element := range x.Elts {
						if keyed, ok := element.(*ast.KeyValueExpr); ok {
							if key, ok := keyed.Key.(*ast.Ident); ok {
								excluded[key] = true
							}
						}
					}
				}
			case *ast.LabeledStmt:
				excluded[x.Label] = true
			case *ast.BranchStmt:
				if x.Label != nil {
					excluded[x.Label] = true
				}
			case *ast.SelectorExpr:
				excluded[x.Sel] = true
				if excluded[x] {
					return false
				}
				w.selectorReference(s, x, callOf[x], escape)
			case *ast.Ident:
				if excluded[x] || s.fn.declOf[x] != nil {
					return true
				}
				if f := w.functions[s.fn.pkg+"."+x.Name]; f != nil && callOf[x] == nil {
					escape(f, x)
				}
			}
			return true
		})
		return nil
	})
}

// selectorReference is references for the selector x, read in s, which is call's function where
// call is not nil.
func (w *walker) selectorReference(s *scope, x *ast.SelectorExpr, call *ast.CallExpr, escape func(*function, ast.Node)) {
	// A field selected from a source-declared struct type is not a method value, even when
	// an unrelated helper method has the same name.
	if p, ok := ast.Unparen(x.X).(*ast.Ident); ok && w.hasField(s.fn.pkg, s.fn.typeOf[s.fn.declOf[p]], x.Sel.Name) {
		return
	}
	if p, ok := x.X.(*ast.Ident); ok && s.fn.declOf[p] == nil {
		if path, imported := s.fn.imports[p.Name]; imported {
			if !strings.HasPrefix(path, w.module+"/") {
				return
			}
			if f := w.functions[strings.TrimPrefix(path, w.module+"/")+"."+x.Sel.Name]; f != nil && (call == nil || !slices.Contains(w.callees(s, call), f)) {
				escape(f, x)
			}
			return
		}
	}
	name := x.Sel.Name
	for _, m := range w.methodsByName[name] {
		if len(m.helperParams) == 0 || (m.pkg != s.fn.pkg && !token.IsExported(name)) {
			continue
		}
		if call != nil {
			if _, send := w.sqlArgument(s, call); send {
				continue
			}
			if !takes(m, call) {
				continue
			}
			// A call of the method's own package the walk resolves (callees): to it, or, by the
			// receiver's or the variable's written type or by its name, to another it alone can be.
			if m.pkg == s.fn.pkg {
				continue
			}
		}
		escape(m, x)
	}
}

// takes is whether f's parameters can take call's arguments: as many, at least all but the last
// for a ...T parameter, or one call of several results.
func takes(f *function, call *ast.CallExpr) bool {
	if len(call.Args) == 1 {
		if _, ok := ast.Unparen(call.Args[0]).(*ast.CallExpr); ok {
			return true
		}
	}
	if f.variadic {
		return len(call.Args) >= len(f.params)-1
	}
	return len(call.Args) == len(f.params)
}

// UnreadUses is Walk's failure at each use of table text it cannot read into a Statement's text
// (textOf): a relation literal, a name whose values can hold such text, or a fragment function's
// call. Names include parameters given table text through any chain of calls, and their dependent
// locals. Each entry names the function or package-level declaration, the use's file:line and its
// name or literal's start. Reads are tracked per use, so a readable use elsewhere hides none.
// Beside this error alone Walk's Result is whole, so a dump of another commit's tree still lists
// every statement the walk read.
type UnreadUses struct {
	Uses []string
}

func (u *UnreadUses) Error() string {
	return fmt.Sprintf("the walk cannot read %d uses of table text into any statement's text, so it cannot list the statements that send them:\n\t%s",
		len(u.Uses), strings.Join(u.Uses, "\n\t"))
}

// fragmentParameters propagates table text from arguments to string parameters, including
// through other calls, until no parameter changes. Only parameters actually given table text
// become fragmentful; an unrelated helper's string parameters remain unknown.
func (w *walker) fragmentParameters() error {
	for changed := true; changed; {
		changed = false
		err := w.eachScope(func(s *scope, root ast.Node) error {
			var err error
			ast.Inspect(root, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || err != nil {
					return err == nil
				}
				if _, send := w.sqlArgument(s, call); send {
					return true
				}
				var f *function
				f, err = w.callee(s, call)
				if err != nil || f == nil {
					return err == nil
				}
				for i, name := range f.params {
					arg := w.argument(s, call, i, len(f.params))
					if arg == nil || !f.strings[name] || f.fragmentParams[name] {
						continue
					}
					var found bool
					found, err = w.fragmentful(s, arg, 0, visited{})
					if err != nil {
						err = w.atSend(s, call, "passes", err)
						return false
					}
					if found {
						if f.fragmentParams == nil {
							f.fragmentParams = map[string]bool{}
						}
						f.fragmentParams[name], changed = true, true
					}
				}
				return true
			})
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// unreadUses finds each use of table text that textOf did not visit, including uses in closures
// and package-level values. Definition names are not uses, even where a local or constant of the
// same name holds table text.
func (w *walker) unreadUses() (*UnreadUses, error) {
	var uses []string
	scan := func(s *scope, root ast.Node) error {
		var err error
		excluded := map[ast.Node]bool{}
		ast.Inspect(root, func(n ast.Node) bool {
			if n == nil || excluded[n] || err != nil {
				return false
			}
			switch x := n.(type) {
			case *ast.FuncType, *ast.TypeSpec, *ast.StructType, *ast.InterfaceType:
				return false
			case *ast.AssignStmt:
				for _, target := range x.Lhs {
					excluded[target] = true
				}
			case *ast.RangeStmt:
				excluded[x.Key], excluded[x.Value] = true, true
			case *ast.ValueSpec:
				for _, name := range x.Names {
					excluded[name] = true
				}
				excluded[x.Type] = true
			case *ast.CompositeLit:
				excluded[x.Type] = true
				if _, isMap := x.Type.(*ast.MapType); !isMap {
					for _, element := range x.Elts {
						if keyed, ok := element.(*ast.KeyValueExpr); ok {
							if key, ok := keyed.Key.(*ast.Ident); ok {
								excluded[key] = true
							}
						}
					}
				}
			case *ast.SelectorExpr:
				excluded[x.Sel] = true
			case *ast.CallExpr:
				excluded[x.Fun] = true
			case *ast.BranchStmt:
				excluded[x.Label] = true
			case *ast.LabeledStmt:
				excluded[x.Label] = true
			}
			e, ok := n.(ast.Expr)
			if !ok || w.read[e] {
				return true
			}
			switch x := e.(type) {
			case *ast.BasicLit, *ast.Ident, *ast.SelectorExpr:
			case *ast.CallExpr:
				if _, send := w.sqlArgument(s, x); send {
					return true
				}
				var f *function
				f, err = w.callee(s, x)
				if err != nil || f == nil || !f.fragment {
					return err == nil
				}
			default:
				return true
			}
			var found bool
			found, err = w.fragmentful(s, e, 0, visited{})
			if err != nil {
				err = w.atSend(s, e, "uses", err)
				return false
			}
			if found {
				name := exprName(e)
				switch x := e.(type) {
				case *ast.BasicLit:
					text, _ := strconv.Unquote(x.Value)
					start := []rune(flatten(text))
					if len(start) > 60 {
						start = append(start[:60], '…')
					}
					name = strconv.Quote(string(start))
				case *ast.CallExpr:
					name = exprName(x.Fun) + "()"
				}
				position := w.files.Position(e.Pos())
				uses = append(uses, fmt.Sprintf("%s %s %s:%d: %s",
					s.fn.pkg, s.fn.name, position.Filename, position.Line, name))
			}
			return true
		})
		return err
	}
	if err := w.eachScope(scan); err != nil {
		return nil, err
	}
	if len(uses) == 0 {
		return nil, nil
	}
	return &UnreadUses{Uses: uses}, nil
}

// eachScope visits function bodies, including their closures, and package-level values with the
// scope and declaration name that their expressions are read in.
func (w *walker) eachScope(visit func(*scope, ast.Node) error) error {
	for _, f := range w.order {
		if f.decl.Body != nil {
			if err := visit(w.scopeOf(f), f.decl.Body); err != nil {
				return err
			}
		}
	}
	for _, file := range w.parsed {
		for _, decl := range file.tree.Decls {
			d, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range d.Specs {
				v, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				s := packageScope(file.pkg)
				s.fn.imports = file.imports
				var names []string
				for _, name := range v.Names {
					names = append(names, name.Name)
				}
				s.fn.name = "declaration " + strings.Join(names, ", ")
				for _, expr := range v.Values {
					if err := visit(s, expr); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// localChoice is the choice a read of the local x, in s, takes among values, keyed by key
// (valuesFor): its group's key where it is correlated, and a visit of its own where it is
// unstable.
func localChoice(s *scope, x *ast.Ident, values []*value, key string, r *reading) choice {
	name := key
	// Locals given values together take one statement's values in one evaluation.
	if group := s.fn.correlated[x.Name]; group != "" && key == x.Name && len(values) == len(s.locals[x.Name]) {
		name = group
	}
	c := choice{scope: s.id, name: name, of: len(values), instance: r.at}
	if s.fn.unstable[x.Name] {
		r.visits++
		c.visit = r.visits
	}
	return c
}

// completeLiteral is whether lit, a literal of the slice or array type array, writes each of its
// elements in order: no element is keyed, and an array's length is its count of elements.
func completeLiteral(lit *ast.CompositeLit, array *ast.ArrayType) bool {
	for _, e := range lit.Elts {
		if _, keyed := e.(*ast.KeyValueExpr); keyed {
			return false
		}
	}
	switch length := ast.Unparen(array.Len).(type) {
	case nil, *ast.Ellipsis:
		return true
	case *ast.BasicLit:
		n, err := strconv.ParseInt(length.Value, 0, 64)
		return err == nil && n == int64(len(lit.Elts))
	}
	return false
}

// stdFunctions are the functions of Go's strings and strconv packages whose result the walk
// computes from its arguments' values (stdValue).
var stdFunctions = map[string]bool{
	"strings.Join": true, "strings.ReplaceAll": true, "strings.Replace": true, "strings.ToLower": true,
	"strings.ToUpper": true, "strings.TrimSpace": true, "strings.Repeat": true, "strings.Contains": true,
	"strings.HasPrefix": true, "strings.HasSuffix": true, "strconv.Itoa": true, "strconv.Quote": true,
}

// stdValue is what the function name of stdFunctions gives args, false where an argument is not of
// the kind the function takes or a count is out of its bounds.
func stdValue(name string, args []ivalue) (ivalue, bool) {
	texts := func(n, of int) ([]string, bool) {
		if len(args) != of {
			return nil, false
		}
		out := make([]string, n)
		for i := range n {
			if args[i].kind != iText {
				return nil, false
			}
			out[i] = args[i].text
		}
		return out, true
	}
	last := ivalue{}
	if len(args) > 0 {
		last = args[len(args)-1]
	}
	switch name {
	case "strings.Join":
		if len(args) != 2 || args[0].kind != iList || args[1].kind != iText {
			return ivalue{}, false
		}
		parts := make([]string, len(args[0].list))
		for i, e := range args[0].list {
			if e.kind != iText {
				return ivalue{}, false
			}
			parts[i] = e.text
		}
		return textValue(strings.Join(parts, args[1].text)), true
	case "strings.ReplaceAll":
		if t, ok := texts(3, 3); ok {
			return textValue(strings.ReplaceAll(t[0], t[1], t[2])), true
		}
	case "strings.Replace":
		if t, ok := texts(3, 4); ok && last.kind == iNumber {
			return textValue(strings.Replace(t[0], t[1], t[2], int(last.number))), true
		}
	case "strings.ToLower", "strings.ToUpper", "strings.TrimSpace", "strconv.Quote":
		if t, ok := texts(1, 1); ok {
			switch name {
			case "strings.ToLower":
				return textValue(strings.ToLower(t[0])), true
			case "strings.ToUpper":
				return textValue(strings.ToUpper(t[0])), true
			case "strings.TrimSpace":
				return textValue(strings.TrimSpace(t[0])), true
			}
			return textValue(strconv.Quote(t[0])), true
		}
	case "strings.Repeat":
		if t, ok := texts(1, 2); ok && last.kind == iNumber && last.number >= 0 && int64(len(t[0]))*last.number <= maxSteps {
			return textValue(strings.Repeat(t[0], int(last.number))), true
		}
	case "strings.Contains", "strings.HasPrefix", "strings.HasSuffix":
		if t, ok := texts(2, 2); ok {
			switch name {
			case "strings.Contains":
				return truthValue(strings.Contains(t[0], t[1])), true
			case "strings.HasPrefix":
				return truthValue(strings.HasPrefix(t[0], t[1])), true
			}
			return truthValue(strings.HasSuffix(t[0], t[1])), true
		}
	case "strconv.Itoa":
		if len(args) == 1 && last.kind == iNumber {
			return textValue(strconv.Itoa(int(last.number))), true
		}
	}
	return ivalue{}, false
}

// stdText is the text of call, in s's function, true where it calls strings.Join,
// strings.ReplaceAll, strings.ToLower, strings.ToUpper or strings.TrimSpace. Join reads the one
// sequence of its collection that the reading r takes (sequenceOf), not a set of elements, so an
// element one branch appends is in one text and not in the other; it only places parts side by
// side, so an unread part of an element stays one. Each other function reads its arguments' texts.
// A collection the walk cannot read as one sequence, and an argument text with an unread part
// (Unread), which the function could change, is a part the walk cannot read.
func (w *walker) stdText(s *scope, call *ast.CallExpr, depth int, r *reading) (string, bool, error) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false, nil
	}
	p, ok := sel.X.(*ast.Ident)
	if !ok || s.fn.declOf[p] != nil || s.fn.imports[p.Name] != "strings" {
		return "", false, nil
	}
	switch sel.Sel.Name {
	case "Join", "ReplaceAll", "ToLower", "ToUpper", "TrimSpace":
	default:
		return "", false, nil
	}
	name := "strings." + sel.Sel.Name
	placeholder := "{" + exprName(call.Fun) + "()}"
	opaque := func(form string) (string, bool, error) {
		r.cannotRead(&part{name: placeholder, form: form, at: call})
		return placeholder, true, nil
	}
	if call.Ellipsis.IsValid() {
		return opaque("a call whose arguments the walk does not read")
	}
	args := make([]ivalue, len(call.Args))
	for i, arg := range call.Args {
		if name == "strings.Join" && i == 0 {
			sequence, ok, err := w.sequenceOf(s, arg, depth+1, r)
			if err != nil {
				return "", true, err
			}
			if !ok {
				return opaque("a join of a collection the walk cannot read as one sequence of texts")
			}
			list := make([]ivalue, len(sequence))
			for j, text := range sequence {
				list[j] = textValue(text)
			}
			args[i] = ivalue{kind: iList, list: list}
			continue
		}
		text, err := w.textOf(s, arg, depth+1, r)
		if err != nil {
			return "", true, err
		}
		if name != "strings.Join" && Unread.MatchString(text) {
			return opaque("a call that can change a part of its argument the walk cannot read")
		}
		args[i] = textValue(text)
	}
	value, ok := stdValue(name, args)
	if !ok || value.kind != iText {
		return opaque("a call whose arguments the walk does not read")
	}
	return value.text, true, nil
}

// sequenceOf is the one sequence of texts the collection e, in s's function, holds in reading r,
// true where the walk reads it: each element of a slice or array literal that writes them all in
// order (completeLiteral); the value r takes of a local, as textOf takes one, where no use can
// write its elements (collectionWritten), a slice's zero value holding none; append's first
// argument's sequence, then each later argument or the sequence after ...; a parameter's argument
// in the call r reads; a package-level collection no use can write (packageCollectionWritten);
// and the return r takes of a call of a function of the walk. Each element's text is textOf's. A
// local that appends to itself in a loop reads itself inside its own value, which fails the send.
func (w *walker) sequenceOf(s *scope, e ast.Expr, depth int, r *reading) ([]string, bool, error) {
	if depth > maxDepth {
		return nil, false, tooDeep
	}
	w.read[e] = true
	texts := func(exprs []ast.Expr) ([]string, bool, error) {
		out := make([]string, 0, len(exprs))
		for _, element := range exprs {
			text, err := w.textOf(s, element, depth+1, r)
			if err != nil {
				return nil, false, err
			}
			out = append(out, text)
		}
		return out, true, nil
	}
	packaged := func(key string) ([]string, bool, error) {
		if err := w.packageValueReason(key); err != nil {
			return nil, false, err
		}
		value, ok := w.constants[key]
		if !ok || w.packageCollectionWritten(key) != nil {
			return nil, false, nil
		}
		return w.sequenceOf(w.constScope(key), value, depth+1, r)
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return w.sequenceOf(s, x.X, depth+1, r)
	case *ast.CompositeLit:
		if array, ok := x.Type.(*ast.ArrayType); ok && completeLiteral(x, array) {
			return texts(x.Elts)
		}
	case *ast.CallExpr:
		if w.isBuiltin(s, x, "append") && len(x.Args) > 0 {
			base, ok, err := w.sequenceOf(s, x.Args[0], depth+1, r)
			if err != nil || !ok {
				return nil, ok, err
			}
			var more []string
			switch {
			case !x.Ellipsis.IsValid():
				more, ok, err = texts(x.Args[1:])
			case len(x.Args) == 2:
				more, ok, err = w.sequenceOf(s, x.Args[1], depth+1, r)
			default:
				ok = false
			}
			if err != nil || !ok {
				return nil, ok, err
			}
			return append(base, more...), true, nil
		}
		f, err := w.callee(s, x)
		if err != nil {
			return nil, false, err
		}
		if f != nil && len(resultFields(f.decl.Type)) == 1 {
			if returned := w.resultsAt(f, 0); len(returned) > 0 {
				inner := w.callScope(s, f, x, r)
				return w.sequenceOf(inner, returned[r.take(choice{scope: inner.id, name: "return", of: len(returned)})], depth+1, r)
			}
		}
	case *ast.SelectorExpr:
		if key := w.packageVariable(s.fn, x); key != "" {
			return packaged(key)
		}
	case *ast.Ident:
		if values, key := s.valuesFor(x); len(values) > 0 {
			if w.collectionWritten(s.fn, s.fn.declOf[x]) != nil {
				return nil, false, nil
			}
			c := localChoice(s, x, values, key, r)
			v := values[r.take(c)]
			open := openValue{scope: s.id, value: v}
			if r.open[open] {
				return nil, false, unreadable("that reads the local " + x.Name + " inside one of its own values: the values form a cycle, and the text has no end")
			}
			r.open[open] = true
			defer delete(r.open, open)
			switch value := v.expr.(type) {
			case *unread:
				array, ok := value.typ.(*ast.ArrayType)
				return nil, ok && array.Len == nil && !value.doubt && value.from == nil, nil
			case *elementOf:
				return nil, false, nil
			}
			defer r.evaluation(evalKey{at: r.at, scope: s.id, visit: c.visit, node: v})()
			return w.sequenceOf(s.in(v), v.expr, depth+1, r)
		}
		if i := slices.Index(s.fn.params, x.Name); i >= 0 {
			if s.call == nil || s.fn.variadic || w.collectionWritten(s.fn, s.fn.paramDecl[x.Name]) != nil {
				return nil, false, nil
			}
			arg := w.argument(s.caller, s.call, i, len(s.fn.params))
			if arg == nil {
				return nil, false, nil
			}
			saved := r.at
			r.at = s.at
			defer func() { r.at = saved }()
			return w.sequenceOf(s.caller, arg, depth+1, r)
		}
		if key := w.packageVariable(s.fn, x); key != "" {
			return packaged(key)
		}
	}
	return nil, false, nil
}

// The interpreter runs the body of a function whose arguments are all known (interpretCall) as Go
// runs it, so the text a finite builder makes is the one text those arguments give: a loop over a
// finite slice that appends under a condition, a slice an index loop fills, strings.Join of either,
// a conversion, a call of another such function. It runs only the forms below, exactly, and stops
// (ibail) at any other, where the reading reads the call by its returns instead.

// ivalue is a value the interpreter computes: a text, a whole number, a truth value, a slice or
// array of values in order, or a struct value by field name. A struct holds only texts, numbers
// and truth values, and a slice holds no slice, so no value holds a reference to another. wide
// marks a number Go types int (a length, a slice's index, a conversion to int), which is exact
// inside an int32; any other number may be of a type as narrow as 8 bits (arith).
type ivalue struct {
	kind   ikind
	text   string
	number int64
	wide   bool
	truth  bool
	list   []ivalue
	fields map[string]ivalue
}

type ikind int

const (
	iText ikind = iota + 1
	iNumber
	iTruth
	iList
	iStruct
)

func textValue(text string) ivalue { return ivalue{kind: iText, text: text} }

func numberValue(n int64) ivalue { return ivalue{kind: iNumber, number: n} }

func truthValue(truth bool) ivalue { return ivalue{kind: iTruth, truth: truth} }

// maxSteps bounds the statements and expressions one interpretation runs, and a slice it makes.
const maxSteps = 100000

// ibail is the interpreter's stop at a form it does not run exactly.
type ibail struct{}

// interpreter is one interpretation: the steps it ran, the depth of calls it is in, the expressions
// it read, which interpretCall marks read only where it ends with a text, how many elements its
// last append added (given), and the package whose package-level values Go is giving while the
// code it runs runs (giving), "" for code a function runs at any time (heldAt).
type interpreter struct {
	w        *walker
	steps    int
	depth    int
	read     []ast.Expr
	appended int
	giving   string
}

// iframe is one function the interpreter runs, or a package-level value it reads (declOf nil): its
// package, its file's imports, the declaration of each identifier of its body (resolve), the slot
// of each local by its declaring identifier, the type the source writes for its receiver, each
// parameter and each local a var declaration types, and the value its return gave.
type iframe struct {
	pkg     string
	imports map[string]string
	declOf  map[*ast.Ident]*ast.Ident
	vars    map[*ast.Ident]*islot
	types   map[*ast.Ident]ast.Expr
	result  *ivalue
}

// islot is a local's value. For a slice, owned is whether no other variable can reach its elements,
// so that a write of an element changes this local alone, and tight whether its capacity is its
// length, so that an append makes a new array rather than writing the spare room of a shared one.
type islot struct {
	v            ivalue
	owned, tight bool
}

// iflow is how a statement ends: on to the next, or by break, continue or return.
type iflow int

const (
	iNext iflow = iota
	iBreak
	iContinue
	iReturn
)

// interpretCall is the text call gives, in s's function, true where the interpreter runs the
// function it calls to a text: a function of the walk with no receiver, a method with a value
// receiver called on a value whose type the source declares (receiverMethod), or a function
// literal a package-level value calls, which captures no local; each with no type parameter, no ...
// parameter and one unnamed result of a string type, and one argument for each parameter, the
// value a method is called on first. Each argument is a value the interpreter reads without s's
// locals (a literal, a constant, a package-level value nothing writes) or, for a parameter of
// a string type, a text the reading r gives that holds no unread part (Unread). It marks each
// expression it ran read.
func (w *walker) interpretCall(s *scope, call *ast.CallExpr, depth int, r *reading) (string, bool) {
	if call.Ellipsis.IsValid() {
		return "", false
	}
	var decl *ast.FuncDecl
	var recv ast.Expr
	pkg, imports := s.fn.pkg, s.fn.imports
	fun := ast.Unparen(call.Fun)
	var method *function
	if sel, ok := fun.(*ast.SelectorExpr); ok {
		if method = w.receiverMethod(s, sel); method != nil {
			recv = sel.X
		}
	}
	switch lit, isLit := fun.(*ast.FuncLit); {
	case isLit:
		if s.fn.decl != nil {
			return "", false
		}
		decl = &ast.FuncDecl{Name: ast.NewIdent("func"), Type: lit.Type, Body: lit.Body}
	case method != nil:
		decl, pkg, imports = method.decl, method.pkg, method.imports
	default:
		found := w.callees(s, call)
		if len(found) != 1 || found[0].decl.Recv != nil || found[0].decl.Body == nil {
			return "", false
		}
		decl, pkg, imports = found[0].decl, found[0].pkg, found[0].imports
	}
	fields := resultFields(decl.Type)
	if decl.Type.TypeParams != nil || len(fields) != 1 || fields[0].name != nil || !w.isStringType(pkg, fields[0].typ, 0) {
		return "", false
	}
	var types []ast.Expr
	exprs := call.Args
	if recv != nil {
		types, exprs = []ast.Expr{decl.Recv.List[0].Type}, append([]ast.Expr{recv}, call.Args...)
	}
	for _, field := range decl.Type.Params.List {
		if _, variadic := field.Type.(*ast.Ellipsis); variadic || len(field.Names) == 0 {
			return "", false
		}
		for range field.Names {
			types = append(types, field.Type)
		}
	}
	if len(types) != len(exprs) {
		return "", false
	}
	// A package-level value's code runs while Go gives its package its values.
	top := ""
	if s.fn.decl == nil {
		top = s.fn.pkg
	}
	in := &interpreter{w: w, giving: top}
	caller := &iframe{pkg: s.fn.pkg, imports: s.fn.imports, declOf: s.fn.declOf, vars: map[*ast.Ident]*islot{}}
	args := make([]islot, len(exprs))
	for i, arg := range exprs {
		if in.try(func() { args[i] = in.argument(caller, arg) }) {
			continue
		}
		if !w.isStringType(pkg, types[i], 0) {
			return "", false
		}
		// A part of an argument the reading then reads again is no part of this call's text.
		part, beside := r.part, r.beside
		text, err := w.textOf(s, arg, depth+1, r)
		if err != nil || Unread.MatchString(text) {
			r.part, r.beside = part, beside
			return "", false
		}
		args[i] = islot{v: textValue(text)}
	}
	var result ivalue
	if !in.try(func() { result = in.run(decl, pkg, imports, args) }) || result.kind != iText {
		return "", false
	}
	for _, e := range in.read {
		w.read[e] = true
	}
	return result.text, true
}

// try runs run, false where it stops (ibail), dropping what it read.
func (in *interpreter) try(run func()) (ok bool) {
	read, giving := len(in.read), in.giving
	defer func() {
		if recovered := recover(); recovered != nil {
			if _, stopped := recovered.(ibail); !stopped {
				panic(recovered)
			}
			in.read, in.giving, ok = in.read[:read], giving, false
		}
	}()
	run()
	return true
}

func (in *interpreter) stop() { panic(ibail{}) }

func (in *interpreter) step() {
	if in.steps++; in.steps > maxSteps {
		in.stop()
	}
}

// resolvedBody is resolve's declarations of decl, made once for its body.
func (w *walker) resolvedBody(decl *ast.FuncDecl) map[*ast.Ident]*ast.Ident {
	if declOf, ok := w.resolved[decl.Body]; ok {
		return declOf
	}
	declOf := resolve(decl)
	w.resolved[decl.Body] = declOf
	return declOf
}

// run runs decl, a function or a method of one unnamed result and no type parameter, of package
// pkg in a file that imports imports, with its receiver, where it has one, and its parameters
// given args in order, to the value its return gives. A receiver must be a value of its type, a
// copy, and no parameter owns a slice.
func (in *interpreter) run(decl *ast.FuncDecl, pkg string, imports map[string]string, args []islot) ivalue {
	if in.depth++; in.depth > maxDepth {
		in.stop()
	}
	defer func() { in.depth-- }()
	fields := resultFields(decl.Type)
	if decl.Type.TypeParams != nil || decl.Body == nil || len(fields) != 1 || fields[0].name != nil {
		in.stop()
	}
	fr := &iframe{pkg: pkg, imports: imports, declOf: in.w.resolvedBody(decl), vars: map[*ast.Ident]*islot{}, types: map[*ast.Ident]ast.Expr{}}
	lists := []*ast.FieldList{decl.Type.Params}
	if decl.Recv != nil {
		if len(decl.Recv.List) != 1 {
			in.stop()
		}
		if _, plain := decl.Recv.List[0].Type.(*ast.Ident); !plain {
			in.stop()
		}
		lists = []*ast.FieldList{decl.Recv, decl.Type.Params}
	}
	i := 0
	for at, list := range lists {
		for _, field := range list.List {
			if _, variadic := field.Type.(*ast.Ellipsis); variadic {
				in.stop()
			}
			names := field.Names
			if len(names) == 0 {
				if at+1 < len(lists) {
					// A receiver with no name takes its value and names none.
					i++
					continue
				}
				in.stop()
			}
			for _, name := range names {
				if i >= len(args) {
					in.stop()
				}
				slot := args[i]
				slot.owned = false
				fr.vars[name], fr.types[name] = &slot, field.Type
				i++
			}
		}
	}
	if i != len(args) || in.block(fr, decl.Body.List) != iReturn || fr.result == nil {
		in.stop()
	}
	return *fr.result
}

// argument is the slot a parameter takes for the argument e, read in fr: a slice must be tight,
// since a callee's append to one that is not could write the spare room another slice shares.
func (in *interpreter) argument(fr *iframe, e ast.Expr) islot {
	tight := in.tight(fr, e)
	v := in.eval(fr, e)
	if v.kind == iList && !tight {
		in.stop()
	}
	return islot{v: v, tight: tight}
}

// arguments is the slot each parameter takes for each of call's arguments, read in fr.
func (in *interpreter) arguments(fr *iframe, call *ast.CallExpr) []islot {
	if call.Ellipsis.IsValid() {
		in.stop()
	}
	args := make([]islot, len(call.Args))
	for i, arg := range call.Args {
		args[i] = in.argument(fr, arg)
	}
	return args
}

func (in *interpreter) block(fr *iframe, list []ast.Stmt) iflow {
	for _, statement := range list {
		if flow := in.stmt(fr, statement); flow != iNext {
			return flow
		}
	}
	return iNext
}

// stmt runs one statement: a block, an assignment, a var declaration, ++ or --, an if, a range, a
// return of one value, and break or continue with no label.
func (in *interpreter) stmt(fr *iframe, statement ast.Stmt) iflow {
	in.step()
	switch x := statement.(type) {
	case *ast.BlockStmt:
		return in.block(fr, x.List)
	case *ast.AssignStmt:
		in.assign(fr, x)
		return iNext
	case *ast.DeclStmt:
		gen, ok := x.Decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			in.stop()
		}
		for _, spec := range gen.Specs {
			v, ok := spec.(*ast.ValueSpec)
			if !ok {
				in.stop()
			}
			switch {
			case len(v.Values) == len(v.Names):
				for i, name := range v.Names {
					in.store(fr, name, in.given(fr, v.Values[i], name))
					if v.Type != nil {
						fr.types[name] = v.Type
					}
				}
			case len(v.Values) == 0 && v.Type != nil:
				for _, name := range v.Names {
					in.store(fr, name, islot{v: in.zero(fr.pkg, v.Type), owned: true, tight: true})
					fr.types[name] = v.Type
				}
			default:
				in.stop()
			}
		}
		return iNext
	case *ast.IncDecStmt:
		id, ok := x.X.(*ast.Ident)
		if !ok {
			in.stop()
		}
		slot := in.slot(fr, id)
		slot.v = in.arith(slot.v, numberValue(1), x.Tok == token.DEC)
		return iNext
	case *ast.IfStmt:
		if x.Init != nil && in.stmt(fr, x.Init) != iNext {
			in.stop()
		}
		cond := in.eval(fr, x.Cond)
		if cond.kind != iTruth {
			in.stop()
		}
		if cond.truth {
			return in.block(fr, x.Body.List)
		}
		if x.Else != nil {
			return in.stmt(fr, x.Else)
		}
		return iNext
	case *ast.RangeStmt:
		return in.rangeLoop(fr, x)
	case *ast.ReturnStmt:
		if len(x.Results) != 1 {
			in.stop()
		}
		v := in.eval(fr, x.Results[0])
		fr.result = &v
		return iReturn
	case *ast.BranchStmt:
		if x.Label == nil {
			switch x.Tok {
			case token.BREAK:
				return iBreak
			case token.CONTINUE:
				return iContinue
			}
		}
	}
	in.stop()
	return iNext
}

// rangeLoop runs a range over a slice the loop's body does not assign, or over a count, with the
// body run once for each element in order. Go reads the slice it started with, so a body that
// assigns the ranged local stops the interpretation.
func (in *interpreter) rangeLoop(fr *iframe, x *ast.RangeStmt) iflow {
	if x.Tok == token.ASSIGN {
		in.stop()
	}
	if id, ok := ast.Unparen(x.X).(*ast.Ident); ok && fr.declOf[id] != nil && assigns(fr.declOf, x.Body, fr.declOf[id]) {
		in.stop()
	}
	over := in.peek(fr, x.X)
	count := 0
	switch over.kind {
	case iList:
		count = len(over.list)
	case iNumber:
		if x.Value != nil || over.number < 0 || over.number > maxSteps {
			in.stop()
		}
		count = int(over.number)
	default:
		in.stop()
	}
	for i := range count {
		in.step()
		if key, ok := x.Key.(*ast.Ident); ok && key.Name != "_" {
			fr.vars[key] = &islot{v: ivalue{kind: iNumber, number: int64(i), wide: over.kind == iList || over.wide}}
		}
		if value, ok := x.Value.(*ast.Ident); ok && value.Name != "_" {
			fr.vars[value] = &islot{v: over.list[i]}
		}
		switch in.block(fr, x.Body.List) {
		case iBreak:
			return iNext
		case iReturn:
			return iReturn
		}
	}
	return iNext
}

// assigns is whether body gives the variable decl declares a value, writes an element of it or
// takes its address.
func assigns(declOf map[*ast.Ident]*ast.Ident, body ast.Node, decl *ast.Ident) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		var targets []ast.Expr
		switch x := n.(type) {
		case *ast.AssignStmt:
			targets = x.Lhs
		case *ast.IncDecStmt:
			targets = []ast.Expr{x.X}
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				targets = []ast.Expr{x.X}
			}
		}
		for _, target := range targets {
			for {
				index, ok := ast.Unparen(target).(*ast.IndexExpr)
				if !ok {
					break
				}
				target = index.X
			}
			if id, ok := ast.Unparen(target).(*ast.Ident); ok && declOf[id] == decl {
				found = true
			}
		}
		return !found
	})
	return found
}

// assign runs `=` and `:=` of as many values as variables, each value read before any is given,
// and `+=`.
func (in *interpreter) assign(fr *iframe, x *ast.AssignStmt) {
	switch x.Tok {
	case token.DEFINE, token.ASSIGN:
		if len(x.Lhs) != len(x.Rhs) {
			in.stop()
		}
		slots := make([]islot, len(x.Rhs))
		for i, rhs := range x.Rhs {
			var target *ast.Ident
			if id, ok := x.Lhs[i].(*ast.Ident); ok {
				target = fr.declOf[id]
			}
			slots[i] = in.given(fr, rhs, target)
		}
		for i, lhs := range x.Lhs {
			in.store(fr, lhs, slots[i])
		}
	case token.ADD_ASSIGN:
		if len(x.Lhs) != 1 || len(x.Rhs) != 1 {
			in.stop()
		}
		id, ok := x.Lhs[0].(*ast.Ident)
		if !ok {
			in.stop()
		}
		slot := in.slot(fr, id)
		slot.v = in.plus(slot.v, in.eval(fr, x.Rhs[0]))
	default:
		in.stop()
	}
}

// given is the slot the local target, nil for none, takes for the value rhs gives in fr: the
// value, whether the local owns the slice it then holds, and whether that slice is tight (islot).
// A literal, a make and nil are owned. An append that adds an element makes a new array, which
// its local owns, where the slice it appends to is tight, or is the local's own and owned, or is
// such a new value; it stops at any other, which could write the spare room another slice shares.
// An append that adds none gives back the slice it was given, which the two then share.
func (in *interpreter) given(fr *iframe, rhs ast.Expr, target *ast.Ident) islot {
	call, ok := ast.Unparen(rhs).(*ast.CallExpr)
	if !ok || !in.builtin(fr, call, "append") || len(call.Args) == 0 {
		owned, tight := in.fresh(fr, rhs), in.tight(fr, rhs)
		return islot{v: in.eval(fr, rhs), owned: owned, tight: tight}
	}
	first := ast.Unparen(call.Args[0])
	before := islot{owned: in.fresh(fr, first), tight: in.tight(fr, first)}
	var base *islot
	own := false
	if id, ok := first.(*ast.Ident); ok && fr.declOf[id] != nil {
		if base = fr.vars[fr.declOf[id]]; base == nil {
			in.stop()
		}
		before, own = *base, target != nil && fr.declOf[id] == target
	}
	v := in.eval(fr, rhs)
	switch {
	case in.appended > 0 && (before.tight || (before.owned && (own || base == nil))):
		return islot{v: v, owned: true}
	case in.appended > 0:
		in.stop()
	case base != nil && !own:
		base.owned = false
		return islot{v: v, tight: before.tight}
	}
	return islot{v: v, owned: before.owned, tight: before.tight}
}

// fresh is whether e, read in fr, makes a slice no variable holds yet: a literal, a make or nil.
func (in *interpreter) fresh(fr *iframe, e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.CompositeLit:
		return true
	case *ast.CallExpr:
		return in.builtin(fr, x, "make")
	case *ast.Ident:
		return x.Name == "nil" && fr.declOf[x] == nil
	}
	return false
}

// tight is whether the slice e, read in fr, has its length for its capacity: a literal, a make of
// a length alone, nil, a tight local, and a package-level value of the module that is a literal.
func (in *interpreter) tight(fr *iframe, e ast.Expr) bool {
	literal := func(key string) bool {
		_, ok := ast.Unparen(in.w.constants[key]).(*ast.CompositeLit)
		return ok
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.CompositeLit:
		return true
	case *ast.CallExpr:
		return in.builtin(fr, x, "make") && len(x.Args) == 2
	case *ast.Ident:
		if decl := fr.declOf[x]; decl != nil {
			slot, ok := fr.vars[decl]
			return ok && slot.tight
		}
		return x.Name == "nil" || literal(fr.pkg+"."+x.Name)
	case *ast.SelectorExpr:
		if p, ok := x.X.(*ast.Ident); ok && fr.declOf[p] == nil {
			if path, imported := fr.imports[p.Name]; imported && (path == in.w.module || strings.HasPrefix(path, in.w.module+"/")) {
				return literal(in.importedKey(path, x.Sel.Name))
			}
		}
	}
	return false
}

// store gives lhs, in fr, slot: a local, declared there or before, or an element of a slice the
// local owns. A package-level variable takes no value from the interpreter.
func (in *interpreter) store(fr *iframe, lhs ast.Expr, slot islot) {
	switch x := ast.Unparen(lhs).(type) {
	case *ast.Ident:
		if x.Name == "_" {
			return
		}
		decl := fr.declOf[x]
		if decl == nil {
			in.stop()
		}
		if decl == x {
			fr.vars[decl] = &slot
			return
		}
		existing, ok := fr.vars[decl]
		if !ok {
			in.stop()
		}
		*existing = slot
	case *ast.IndexExpr:
		id, ok := ast.Unparen(x.X).(*ast.Ident)
		if !ok || fr.declOf[id] == nil {
			in.stop()
		}
		target, ok := fr.vars[fr.declOf[id]]
		if !ok || target.v.kind != iList || !target.owned || slot.v.kind == iList {
			in.stop()
		}
		index := in.eval(fr, x.Index)
		if index.kind != iNumber || index.number < 0 || index.number >= int64(len(target.v.list)) {
			in.stop()
		}
		list := slices.Clone(target.v.list)
		list[index.number] = slot.v
		target.v.list = list
	default:
		in.stop()
	}
}

// slot is the slot of the local id, in fr.
func (in *interpreter) slot(fr *iframe, id *ast.Ident) *islot {
	slot, ok := fr.vars[fr.declOf[id]]
	if fr.declOf[id] == nil || !ok {
		in.stop()
	}
	return slot
}

// plus is a + b for two texts or two numbers (arith).
func (in *interpreter) plus(a, b ivalue) ivalue {
	if a.kind == iText && b.kind == iText {
		return textValue(a.text + b.text)
	}
	return in.arith(a, b, false)
}

// arith is a + b, or a - b for minus, as Go computes it in whatever type the two have. Where one
// is an int (wide), both are, and the sum is exact inside an int32. Else the type can be as narrow
// as 8 bits and unsigned, so both and the sum must be from -128 to 127, and a negative sum needs a
// negative operand, which only a signed type holds. It stops at any other.
func (in *interpreter) arith(a, b ivalue, minus bool) ivalue {
	if a.kind != iNumber || b.kind != iNumber {
		in.stop()
	}
	sum := a.number + b.number
	if minus {
		sum = a.number - b.number
	}
	if a.wide || b.wide {
		if sum >= 1<<31 || sum < -(1<<31) {
			in.stop()
		}
		return ivalue{kind: iNumber, number: sum, wide: true}
	}
	small := func(n int64) bool { return n >= -128 && n <= 127 }
	if !small(a.number) || !small(b.number) || !small(sum) || (sum < 0 && a.number >= 0 && b.number >= 0) {
		in.stop()
	}
	return numberValue(sum)
}

// builtin is whether call, in fr, calls Go's builtin name.
func (in *interpreter) builtin(fr *iframe, call *ast.CallExpr, name string) bool {
	fun, ok := call.Fun.(*ast.Ident)
	if !ok || fun.Name != name || fr.declOf[fun] != nil {
		return false
	}
	return !in.declared(fr.pkg + "." + name)
}

// declared is whether a package-level function, type, constant or variable takes the name key.
func (in *interpreter) declared(key string) bool {
	w := in.w
	_, typed := w.types[key]
	_, valued := w.constants[key]
	return typed || valued || w.packageVars[key] || w.functions[key] != nil
}

func (in *interpreter) eval(fr *iframe, e ast.Expr) ivalue { return in.value(fr, e, false) }

func (in *interpreter) peek(fr *iframe, e ast.Expr) ivalue { return in.value(fr, e, true) }

// value is e's value in fr. A read of a local slice other than a peek (a range, len, an index, a
// string function, an append's source) lets another variable reach its elements, so the local no
// longer owns them.
func (in *interpreter) value(fr *iframe, e ast.Expr, peek bool) ivalue {
	in.step()
	in.read = append(in.read, e)
	switch x := e.(type) {
	case *ast.ParenExpr:
		return in.value(fr, x.X, peek)
	case *ast.BasicLit:
		switch x.Kind {
		case token.STRING:
			if text, err := strconv.Unquote(x.Value); err == nil {
				return textValue(text)
			}
		case token.INT:
			if n, err := strconv.ParseInt(x.Value, 0, 64); err == nil && n < 1<<31 {
				return numberValue(n)
			}
		}
	case *ast.Ident:
		if decl := fr.declOf[x]; decl != nil {
			slot, ok := fr.vars[decl]
			if !ok {
				in.stop()
			}
			if slot.v.kind == iList && !peek {
				slot.owned = false
			}
			return slot.v
		}
		if key := fr.pkg + "." + x.Name; in.declared(key) {
			return in.global(key)
		}
		switch x.Name {
		case "true", "false":
			return truthValue(x.Name == "true")
		case "nil":
			return ivalue{kind: iList}
		}
	case *ast.SelectorExpr:
		if p, ok := x.X.(*ast.Ident); ok && fr.declOf[p] == nil {
			if path, imported := fr.imports[p.Name]; imported {
				return in.global(in.importedKey(path, x.Sel.Name))
			}
		}
		if v := in.eval(fr, x.X); v.kind == iStruct {
			if field, ok := v.fields[x.Sel.Name]; ok {
				return field
			}
		}
	case *ast.BinaryExpr:
		return in.binary(fr, x)
	case *ast.UnaryExpr:
		switch x.Op {
		case token.NOT:
			if v := in.eval(fr, x.X); v.kind == iTruth {
				return truthValue(!v.truth)
			}
		case token.SUB:
			// The negation of a literal is a constant, which Go holds to its type's range.
			if lit, ok := ast.Unparen(x.X).(*ast.BasicLit); ok && lit.Kind == token.INT {
				if v := in.eval(fr, x.X); v.kind == iNumber {
					return numberValue(-v.number)
				}
			}
		}
	case *ast.CompositeLit:
		return in.composite(fr, x, nil)
	case *ast.IndexExpr:
		list, index := in.peek(fr, x.X), in.eval(fr, x.Index)
		if list.kind == iList && index.kind == iNumber && index.number >= 0 && index.number < int64(len(list.list)) {
			return list.list[index.number]
		}
	case *ast.CallExpr:
		return in.call(fr, x)
	}
	in.stop()
	return ivalue{}
}

// global is the value of the package-level constant or variable key: its value, read in its
// package with its file's imports, as Go gives it while it gives that package its values. It is a
// variable nothing in the walk's input writes (written), and, where it is a slice or an array, one
// that still holds those elements where the code the interpreter runs reads it (heldAt).
func (in *interpreter) global(key string) ivalue {
	w := in.w
	value, ok := w.constants[key]
	if !ok || w.packageValueReason(key) != nil || len(w.written[key]) > 0 || w.functions[key] != nil {
		in.stop()
	}
	pkg, reader := key[:strings.LastIndex(key, ".")], in.giving
	in.giving = pkg
	v := in.eval(&iframe{pkg: pkg, imports: w.constImports[key], vars: map[*ast.Ident]*islot{}}, value)
	in.giving = reader
	// A value the interpreter proves to be a string meets the same -X rule, even where its
	// inferred type was not known to the source reader.
	if v.kind == iText && w.packageVars[key] && !w.beyondLinkerX(w.constScope(key), value) {
		in.stop()
	}
	if v.kind == iList && w.packageVars[key] && !w.heldAt(key, reader) {
		in.stop()
	}
	return v
}

// importedKey is the key of the package-level name of the package at import path: of the module,
// by its directory, or a constant of a package a local replacement holds (externalConstant).
func (in *interpreter) importedKey(path, name string) string {
	w := in.w
	switch {
	case path == w.module:
		return ".." + name
	case strings.HasPrefix(path, w.module+"/"):
		return strings.TrimPrefix(path, w.module+"/") + "." + name
	}
	w.loadExternal(path)
	if key := path + "." + name; w.externals[key] == 1 {
		return key
	}
	in.stop()
	return ""
}

// binary is && and || in Go's order, + of texts or numbers, - of numbers (arith), and the
// comparisons of two texts, two numbers or two truth values.
func (in *interpreter) binary(fr *iframe, x *ast.BinaryExpr) ivalue {
	if x.Op == token.LAND || x.Op == token.LOR {
		left := in.eval(fr, x.X)
		if left.kind != iTruth {
			in.stop()
		}
		if left.truth == (x.Op == token.LOR) {
			return left
		}
		right := in.eval(fr, x.Y)
		if right.kind != iTruth {
			in.stop()
		}
		return right
	}
	left, right := in.eval(fr, x.X), in.eval(fr, x.Y)
	if left.kind != right.kind {
		in.stop()
	}
	ordered := x.Op == token.EQL || x.Op == token.NEQ || x.Op == token.LSS || x.Op == token.GTR || x.Op == token.LEQ || x.Op == token.GEQ
	switch {
	case x.Op == token.ADD:
		return in.plus(left, right)
	case x.Op == token.SUB:
		return in.arith(left, right, true)
	case ordered && left.kind == iText:
		return truthValue(compared(x.Op, strings.Compare(left.text, right.text)))
	case ordered && left.kind == iNumber:
		order := 0
		if left.number < right.number {
			order = -1
		} else if left.number > right.number {
			order = 1
		}
		return truthValue(compared(x.Op, order))
	case x.Op == token.EQL && left.kind == iTruth:
		return truthValue(left.truth == right.truth)
	case x.Op == token.NEQ && left.kind == iTruth:
		return truthValue(left.truth != right.truth)
	}
	in.stop()
	return ivalue{}
}

// compared is whether a comparison op holds of two values whose order is order (-1, 0 or 1).
func compared(op token.Token, order int) bool {
	switch op {
	case token.EQL:
		return order == 0
	case token.NEQ:
		return order != 0
	case token.LSS:
		return order < 0
	case token.GTR:
		return order > 0
	case token.LEQ:
		return order <= 0
	}
	return order >= 0
}

// composite is a slice or array literal that writes each element in order (completeLiteral), of
// no slice, or a struct literal of a struct type the walk knows whose fields are texts, numbers or
// truth values, each field it does not write its zero value. elided is the type an enclosing slice
// literal gives a literal that writes none.
func (in *interpreter) composite(fr *iframe, lit *ast.CompositeLit, elided ast.Expr) ivalue {
	t := lit.Type
	if t == nil {
		t = elided
	}
	if t == nil {
		in.stop()
	}
	t = ast.Unparen(t)
	if array, ok := t.(*ast.ArrayType); ok {
		if !completeLiteral(lit, array) {
			in.stop()
		}
		list := make([]ivalue, 0, len(lit.Elts))
		for _, element := range lit.Elts {
			var v ivalue
			if inner, ok := element.(*ast.CompositeLit); ok && inner.Type == nil {
				in.read = append(in.read, inner)
				v = in.composite(fr, inner, array.Elt)
			} else {
				v = in.eval(fr, element)
			}
			if v.kind == iList {
				in.stop()
			}
			list = append(list, v)
		}
		return ivalue{kind: iList, list: list}
	}
	if _, pointer := t.(*ast.StarExpr); pointer {
		in.stop()
	}
	fields, pkg := in.w.structFields(fr.pkg, t, 0)
	if len(fields) == 0 {
		in.stop()
	}
	values := map[string]ivalue{}
	for i, element := range lit.Elts {
		name := ""
		if keyed, ok := element.(*ast.KeyValueExpr); ok {
			key, ok := keyed.Key.(*ast.Ident)
			if !ok {
				in.stop()
			}
			name, element = key.Name, keyed.Value
		} else if i < len(fields) {
			name = fields[i].name
		} else {
			in.stop()
		}
		values[name] = in.eval(fr, element)
	}
	for _, field := range fields {
		v, ok := values[field.name]
		if !ok {
			v = in.zero(pkg, field.typ)
		}
		if v.kind == iList || v.kind == iStruct {
			in.stop()
		}
		values[field.name] = v
	}
	if len(values) != len(fields) {
		in.stop()
	}
	return ivalue{kind: iStruct, fields: values}
}

// zero is the zero value of t, in package pkg: "" for a string type, 0 for a type of numbers, false
// for a boolean type, and a slice with no element for a slice type.
func (in *interpreter) zero(pkg string, t ast.Expr) ivalue {
	switch in.w.basicKind(pkg, t, 0) {
	case "string":
		return textValue("")
	case "number":
		return numberValue(0)
	case "bool":
		return truthValue(false)
	}
	if array, ok := ast.Unparen(t).(*ast.ArrayType); ok && array.Len == nil {
		return ivalue{kind: iList}
	}
	in.stop()
	return ivalue{}
}

// basicKind is "string", "number" or "bool" where t, in package pkg, is such a type of Go's or a
// package-level type declared as one, "" for any other.
func (w *walker) basicKind(pkg string, t ast.Expr, depth int) string {
	if depth > maxDepth || t == nil {
		return ""
	}
	switch x := ast.Unparen(t).(type) {
	case *ast.Ident:
		if declared, ok := w.types[pkg+"."+x.Name]; ok {
			return w.basicKind(pkg, declared, depth+1)
		}
		switch {
		case x.Name == "string":
			return "string"
		case x.Name == "bool":
			return "bool"
		case numberTypes[x.Name]:
			return "number"
		}
	case *ast.SelectorExpr:
		if p, ok := x.X.(*ast.Ident); ok {
			if key, ok := w.typeShort[p.Name+"."+x.Sel.Name]; ok {
				return w.basicKind(key[:strings.LastIndex(key, ".")], w.types[key], depth+1)
			}
		}
	}
	return ""
}

// call is the value of a call, in fr: of a function of the walk (callFunction), a method with a
// value receiver (method), a conversion to a type of texts, numbers or truth values (convert), len,
// make of a slice, append, a function of stdFunctions, or, read in a package-level value, a
// function literal, which captures no local.
func (in *interpreter) call(fr *iframe, x *ast.CallExpr) ivalue {
	switch fun := ast.Unparen(x.Fun).(type) {
	case *ast.FuncLit:
		if fr.declOf != nil {
			in.stop()
		}
		return in.run(&ast.FuncDecl{Name: ast.NewIdent("func"), Type: fun.Type, Body: fun.Body}, fr.pkg, fr.imports, in.arguments(fr, x))
	case *ast.Ident:
		if fr.declOf[fun] != nil {
			in.stop()
		}
		key := fr.pkg + "." + fun.Name
		if f := in.w.functions[key]; f != nil {
			return in.callFunction(fr, f, x)
		}
		if _, typed := in.w.types[key]; typed {
			return in.convert(fr, fr.pkg, fun, x)
		}
		if in.declared(key) {
			in.stop()
		}
		if fun.Name == "string" || fun.Name == "bool" || numberTypes[fun.Name] {
			return in.convert(fr, fr.pkg, fun, x)
		}
		return in.builtinCall(fr, fun.Name, x)
	case *ast.SelectorExpr:
		p, ok := fun.X.(*ast.Ident)
		path, imported := "", false
		if ok && fr.declOf[p] == nil {
			path, imported = fr.imports[p.Name]
		}
		if !imported {
			return in.method(fr, fun, x)
		}
		if name := path + "." + fun.Sel.Name; stdFunctions[name] {
			if x.Ellipsis.IsValid() {
				in.stop()
			}
			args := make([]ivalue, len(x.Args))
			for i, arg := range x.Args {
				args[i] = in.peek(fr, arg)
			}
			v, ok := stdValue(name, args)
			if !ok {
				in.stop()
			}
			return v
		}
		if path != in.w.module && !strings.HasPrefix(path, in.w.module+"/") {
			in.stop()
		}
		key := in.importedKey(path, fun.Sel.Name)
		if f := in.w.functions[key]; f != nil {
			return in.callFunction(fr, f, x)
		}
		if _, typed := in.w.types[key]; typed {
			return in.convert(fr, key[:strings.LastIndex(key, ".")], ast.NewIdent(fun.Sel.Name), x)
		}
	}
	in.stop()
	return ivalue{}
}

// callFunction runs f, a function of the walk with no receiver, for call's arguments read in fr.
func (in *interpreter) callFunction(fr *iframe, f *function, call *ast.CallExpr) ivalue {
	if f.decl.Recv != nil {
		in.stop()
	}
	return in.run(f.decl, f.pkg, f.imports, in.arguments(fr, call))
}

// method runs the method sel calls, read in fr, where its receiver is a value of the type the
// source declares for the value it is called on (valueMethod): a receiver's, a parameter's or a
// typed local's type, a package-level constant's or variable's (declaredType), or a conversion's.
// That value, a copy, is its first argument, as Go gives it.
func (in *interpreter) method(fr *iframe, sel *ast.SelectorExpr, call *ast.CallExpr) ivalue {
	var t ast.Expr
	switch x := ast.Unparen(sel.X).(type) {
	case *ast.Ident:
		if decl := fr.declOf[x]; decl != nil {
			t = fr.types[decl]
		} else {
			t = in.w.declaredType(fr.pkg, x.Name)
		}
	case *ast.CallExpr:
		if fun, ok := x.Fun.(*ast.Ident); ok && fr.declOf[fun] == nil {
			t = in.w.conversionType(fr.pkg, x)
		}
	}
	m := in.w.valueMethod(fr.pkg, t, sel.Sel.Name)
	if m == nil {
		in.stop()
	}
	args := append([]islot{in.argument(fr, sel.X)}, in.arguments(fr, call)...)
	return in.run(m.decl, m.pkg, m.imports, args)
}

// convert is call's one argument, read in fr, converted to typ of package pkg: a text to a type of
// texts, a truth value to a boolean type, and a number to int, which holds it whole, or, from 0 to
// 127, to any other type of numbers, each of which holds those.
func (in *interpreter) convert(fr *iframe, pkg string, typ *ast.Ident, call *ast.CallExpr) ivalue {
	if len(call.Args) != 1 || call.Ellipsis.IsValid() {
		in.stop()
	}
	v := in.eval(fr, call.Args[0])
	switch in.w.basicKind(pkg, typ, 0) {
	case "string":
		if v.kind == iText {
			return v
		}
	case "bool":
		if v.kind == iTruth {
			return v
		}
	case "number":
		if _, typed := in.w.types[pkg+"."+typ.Name]; v.kind == iNumber && typ.Name == "int" && !typed {
			return ivalue{kind: iNumber, number: v.number, wide: true}
		}
		if v.kind == iNumber && v.number >= 0 && v.number <= 127 {
			return numberValue(v.number)
		}
	}
	in.stop()
	return ivalue{}
}

// builtinCall is len of a slice or a text, make of a slice of a length (and a capacity no smaller)
// whose element type has a zero value (zero), and append of values or of the elements after ...,
// each to a slice of its own.
func (in *interpreter) builtinCall(fr *iframe, name string, x *ast.CallExpr) ivalue {
	switch name {
	case "len":
		if len(x.Args) == 1 {
			switch v := in.peek(fr, x.Args[0]); v.kind {
			case iList:
				return ivalue{kind: iNumber, number: int64(len(v.list)), wide: true}
			case iText:
				return ivalue{kind: iNumber, number: int64(len(v.text)), wide: true}
			}
		}
	case "make":
		if len(x.Args) < 2 || len(x.Args) > 3 {
			break
		}
		array, ok := x.Args[0].(*ast.ArrayType)
		if !ok || array.Len != nil {
			break
		}
		n := in.eval(fr, x.Args[1])
		if n.kind != iNumber || n.number < 0 || n.number > maxSteps {
			break
		}
		if len(x.Args) == 3 {
			if c := in.eval(fr, x.Args[2]); c.kind != iNumber || c.number < n.number {
				break
			}
		}
		zero := in.zero(fr.pkg, array.Elt)
		if zero.kind == iList {
			break
		}
		list := make([]ivalue, n.number)
		for i := range list {
			list[i] = zero
		}
		return ivalue{kind: iList, list: list}
	case "append":
		if len(x.Args) == 0 {
			break
		}
		base := in.peek(fr, x.Args[0])
		if base.kind != iList {
			break
		}
		list := slices.Clip(base.list)
		if x.Ellipsis.IsValid() {
			if len(x.Args) != 2 {
				break
			}
			more := in.peek(fr, x.Args[1])
			if more.kind != iList {
				break
			}
			list = append(list, more.list...)
		} else {
			for _, arg := range x.Args[1:] {
				v := in.eval(fr, arg)
				if v.kind == iList {
					in.stop()
				}
				list = append(list, v)
			}
		}
		in.appended = len(list) - len(base.list)
		return ivalue{kind: iList, list: list}
	}
	in.stop()
	return ivalue{}
}

// flatten is a statement's text on one line: each `--` comment dropped to its line's end, so the
// line still runs as the statement it was, and every run of white space one space.
func flatten(text string) string {
	var kept []string
	for line := range strings.SplitSeq(text, "\n") {
		if comment := commentStart(line); comment >= 0 {
			line = line[:comment]
		}
		kept = append(kept, line)
	}
	return strings.Join(strings.Fields(strings.Join(kept, "\n")), " ")
}

// commentStart is where line's `--` comment begins outside a quoted literal, -1 where none does.
func commentStart(line string) int {
	quoted := false
	for i := range len(line) {
		switch {
		case line[i] == '\'':
			quoted = !quoted
		case !quoted && strings.HasPrefix(line[i:], "--"):
			return i
		}
	}
	return -1
}
