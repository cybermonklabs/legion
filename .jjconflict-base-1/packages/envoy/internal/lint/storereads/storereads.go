// Package storereads holds the source half of the visibility census of package
// internal/dispatch/refs (TestEveryNodeKindAnswersAVisibilityPredicate,
// internal/dispatch/refs/visibility_census_test.go): every exported read of the store the package
// declares is either a read of the graph for a viewer, which the census calls, or a read that
// takes no acting person, which readsWithoutAViewer names with the reason it binds no visibility
// predicate.
//
// A read of the store is an exported function or method of a non-test file of refs that takes the
// store.Queryer it reads on, or the *pgx.Batch it queues its statement in. One that takes a
// model.Actor beside it, or a *model.Actor where nil is no person, reads the graph for a viewer,
// unless writerSigned names it: the census runs a viewer read against Postgres and holds every
// statement it issues to the predicates of the visibility registry (visibility.go), so a viewer
// read the census never calls has no statement checked, and answers every node to everyone
// unnoticed. A read that takes no acting person can bind no predicate, since the predicate binds
// the acting credential, so it must say why it answers no reader; a read writerSigned names takes
// the writer that signs what it answers, not a viewer, and is held as one that takes no acting
// person. The rule reports:
//
//   - a viewer read that no record("<name>", ...) call of graphReads names;
//   - a read that takes no acting person, or that writerSigned names, that readsWithoutAViewer
//     does not name;
//   - an entry of readsWithoutAViewer, in its literal or in a readsWithoutAViewer[<name>] =
//     <reason> assignment of an init of a test file, that names no read that takes no acting
//     person;
//   - an entry of readsOfStoredCounts, the viewer reads the census holds to the rule of a read of
//     a stored count rather than to the registry's predicates, that names no viewer read;
//   - a name of writerSigned, or of a record call, it cannot read as a string constant;
//   - a package that declares no viewer read at all, since the census then checks none;
//   - a Node that is no viewer read, at its declaration, or a package with no Node, so no read of
//     a node learns its reader from anywhere but its argument.
//
// A parameter's type is read as it is written (model.Actor, *model.Actor, store.Queryer,
// *pgx.Batch), and a method is named by its receiver's type and its own name. The censuses are a
// test file's, so the rule is judged in the pass of package refs whose files hold its test files,
// and reads the package's non-test files as the source; the package's plain pass reports nothing.
// The Postgres half of the census, which runs each viewer read and reads its statements, stays a
// test.
package storereads

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each exported read of the store in a non-test file of package refs that
// neither the census's viewer reads call nor readsWithoutAViewer names, each entry of
// readsWithoutAViewer that names no read taking no acting person, each entry of
// readsOfStoredCounts that names no viewer read, and a package with no viewer read.
var Analyzer = &analysis.Analyzer{
	Name: "storereads",
	Doc:  "reports, in internal/dispatch/refs, an exported read of the store in a non-test file that takes a viewer and that no record call of graphReads names, one that takes no acting person or that writerSigned names and that readsWithoutAViewer does not name, an entry of readsWithoutAViewer that names no such read, an entry of readsOfStoredCounts that names no read for a viewer, a package with no read for a viewer, and a read Node that takes no acting person or is missing",
	Run:  run,
}

const (
	// refsPackage is the package whose source and test files the rule reads.
	refsPackage = "github.com/sjawhar/envoy/internal/dispatch/refs"
	// census is the test files' variable that names each read taking no acting person.
	census = "readsWithoutAViewer"
	// signers is the test files' variable that names each read whose model.Actor is the writer
	// that signs what it answers.
	signers = "writerSigned"
	// storedCounts is the test files' variable that names each viewer read that answers a count
	// stored for its readers and binds no predicate, which the census holds to a rule of its own.
	storedCounts = "readsOfStoredCounts"
	// families is the test files' function whose record calls name the viewer reads the census
	// runs, and record the name of the function each of its calls is made through.
	families = "graphReads"
	record   = "record"
)

// read is one exported read of the store the package declares: its name, as the census names it,
// where it is declared, and whether it takes an acting person.
type read struct {
	name   string
	at     token.Pos
	viewer bool
}

// entry is one name readsWithoutAViewer holds, and where it holds it.
type entry struct {
	name string
	at   token.Pos
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != refsPackage {
		return nil, nil
	}
	var source, tests []*ast.File
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			tests = append(tests, file)
		} else {
			source = append(source, file)
		}
	}
	if len(tests) == 0 {
		return nil, nil
	}
	listed, ok := censusEntries(pass, tests)
	if !ok {
		return nil, nil
	}
	recorded := recordedReads(pass, tests)

	reads := storeReads(source, writerSigned(pass))
	if !slices.ContainsFunc(reads, func(r read) bool { return r.viewer }) {
		report.Absence(pass, token.NoPos, "the package's source holds no read of the graph that takes a viewer, so the census could check none")
	}
	judgeNode(pass, source, reads)
	var without []string
	for _, r := range reads {
		if r.viewer {
			if !recorded[r.name] {
				report.Reportf(pass, r.at, "%s reads the graph for a viewer and the census records no call of it (a record call of %s), so no statement it issues is checked", r.name, families)
			}
			continue
		}
		without = append(without, r.name)
		if !slices.ContainsFunc(listed, func(e entry) bool { return e.name == r.name }) {
			report.Reportf(pass, r.at, "%s reads the store and takes no acting person, so it can bind no visibility predicate: give it the acting person and bind the registry's predicate of each kind it answers, or name it in %s with the reason it answers no reader",
				r.name, census)
		}
	}
	for _, e := range listed {
		if !slices.Contains(without, e.name) {
			report.Reportf(pass, e.at, "%s names %s, which is no exported read of this package that takes no acting person: a read that takes one is held to the predicates of the registry, and a read that is gone needs no reason",
				census, e.name)
		}
	}
	for _, key := range storedCountReads(pass) {
		if !slices.ContainsFunc(reads, func(r read) bool { return r.viewer && r.name == key.Name }) {
			report.Reportf(pass, key.At, "%s names %s, which is no exported read of this package that takes a viewer", storedCounts, key.Name)
		}
	}
	return nil, nil
}

// nodeRead is the read of one node, which must take the acting person, so no read of a node
// learns its reader from anywhere else.
const nodeRead = "Node"

// judgeNode reports a package whose Node is no viewer read, at Node's declaration, or at the
// package clause where the non-test files declare no function Node, naming the viewer reads.
func judgeNode(pass *analysis.Pass, source []*ast.File, reads []read) {
	var viewing []string
	for _, r := range reads {
		if r.viewer {
			if r.name == nodeRead {
				return
			}
			viewing = append(viewing, r.name)
		}
	}
	slices.Sort(viewing)
	at := token.NoPos
	for _, file := range source {
		for _, declaration := range file.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok && function.Recv == nil && function.Name.Name == nodeRead {
				at = function.Pos()
			}
		}
	}
	report.Absence(pass, at, "%s is no read of the graph that takes the acting person as an argument, so a read of a node could learn its reader from elsewhere: the reads that do are %v", nodeRead, viewing)
}

// storeReads is every exported function and method of the non-test files that takes a
// store.Queryer or a *pgx.Batch, each a viewer read where it also takes a model.Actor or a
// *model.Actor and signed does not name it.
func storeReads(source []*ast.File, signed []string) []read {
	var reads []read
	for _, file := range source {
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || !function.Name.IsExported() {
				continue
			}
			var viewer, queries bool
			for _, parameter := range function.Type.Params.List {
				switch types.ExprString(parameter.Type) {
				case "model.Actor", "*model.Actor":
					viewer = true
				case "store.Queryer", "*pgx.Batch":
					queries = true
				}
			}
			if !queries {
				continue
			}
			name := astread.FuncName(function)
			reads = append(reads, read{name: name, at: function.Pos(), viewer: viewer && !slices.Contains(signed, name)})
		}
	}
	return reads
}

// writerSigned is each name writerSigned holds, a slice literal of string constants. A census or
// a name in a form the rule cannot read is reported where it is.
func writerSigned(pass *analysis.Pass) []string {
	value := astread.Value(pass.Files, signers)
	if value == nil {
		return nil
	}
	literal, ok := astread.Composite(pass, value, signers, "the reads it names")
	if !ok {
		return nil
	}
	var signed []string
	for _, element := range literal.Elts {
		name, ok := astread.StringValue(pass, element)
		if !ok {
			report.Reportf(pass, element.Pos(), "a name of %s the rule cannot read as a string constant", signers)
			continue
		}
		signed = append(signed, name)
	}
	return signed
}

// storedCountReads is each entry of readsOfStoredCounts, a map literal keyed by string constants.
// A census or a key in a form the rule cannot read is reported where it is.
func storedCountReads(pass *analysis.Pass) []astread.Key {
	value := astread.Value(pass.Files, storedCounts)
	if value == nil {
		return nil
	}
	literal, ok := astread.Composite(pass, value, storedCounts, "the reads it names")
	if !ok {
		return nil
	}
	return astread.Keys(pass, literal, storedCounts, "a read's name and its reason")
}

// censusEntries is each name readsWithoutAViewer holds: each key of its literal, and the key of
// each readsWithoutAViewer[<name>] = <reason> assignment of an init function of a test file. A
// census or a key in a form the rule cannot read is reported where it is, never passed over, and
// ok is false when the census itself is such.
func censusEntries(pass *analysis.Pass, tests []*ast.File) (listed []entry, ok bool) {
	variable, _ := pass.Pkg.Scope().Lookup(census).(*types.Var)
	if variable == nil {
		return nil, true
	}
	key := func(expression ast.Expr) {
		name, ok := astread.StringValue(pass, expression)
		if !ok {
			report.Reportf(pass, expression.Pos(), "a name of %s the rule cannot read as a string constant", census)
			return
		}
		listed = append(listed, entry{name: name, at: expression.Pos()})
	}
	if value := astread.Value(pass.Files, census); value != nil {
		literal, isLiteral := astread.Composite(pass, value, census, "the reads it names")
		if !isLiteral {
			return nil, false
		}
		for _, element := range literal.Elts {
			pair, isPair := element.(*ast.KeyValueExpr)
			if !isPair {
				report.Reportf(pass, element.Pos(), "an entry of %s the rule cannot read as a read's name and its reason", census)
				continue
			}
			key(pair.Key)
		}
	}
	for _, file := range tests {
		for _, declaration := range file.Decls {
			function, isFunction := declaration.(*ast.FuncDecl)
			if !isFunction || function.Recv != nil || function.Name.Name != "init" || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				assignment, isAssignment := node.(*ast.AssignStmt)
				if !isAssignment || assignment.Tok != token.ASSIGN {
					return true
				}
				for _, left := range assignment.Lhs {
					index, isIndex := left.(*ast.IndexExpr)
					if !isIndex {
						continue
					}
					if name, isName := index.X.(*ast.Ident); isName && pass.TypesInfo.Uses[name] == variable {
						key(index.Index)
					}
				}
				return true
			})
		}
	}
	return listed, true
}

// recordedReads is the name each record("<name>", ...) call of graphReads gives the read it
// records: the viewer reads the census runs. A call whose name the rule cannot read as a string
// constant is reported where it is.
func recordedReads(pass *analysis.Pass, tests []*ast.File) map[string]bool {
	recorded := map[string]bool{}
	for _, file := range tests {
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Recv != nil || function.Name.Name != families || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				if name, ok := call.Fun.(*ast.Ident); !ok || name.Name != record || len(call.Args) == 0 {
					return true
				}
				name, ok := astread.StringValue(pass, call.Args[0])
				if !ok {
					report.Reportf(pass, call.Args[0].Pos(), "a %s call of %s whose read the rule cannot read as a string constant", record, families)
					return true
				}
				recorded[name] = true
				return true
			})
		}
	}
	return recorded
}
