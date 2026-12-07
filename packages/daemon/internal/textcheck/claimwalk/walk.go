// Package claimwalk lists the texts of statements that read a named table in
// the daemon's source. It does not run the analyzed program or open a database.
//
// The input is the non-test Go source of packages in root's module reached by
// non-test imports from a main package. go/packages loads syntax and go/types
// information for those packages; dependencies supply export types, not bodies.
// The walk builds SSA for the input on linux and darwin, unions their statements,
// and refuses any input non-test Go file that both targets ignore. It does not
// read every package under root: test-only tooling, for example, is outside this
// source boundary. A root with no go.mod or no main package fails.
//
// Sends are typed calls of Exec, Query or QueryRow with string as the second
// parameter, and Queue with string as the first. Static methods, interface
// dispatch, bound methods and method expressions use this same rule. Driver
// calls in pgx/v5 (including its subpackages), database/sql and
// database/sql/driver are also sends unless the closed driver policy below
// says otherwise. Known SQL parameters, including Prepare's sql, are read;
// other string-taking driver calls refuse at their source location. A driver
// call with no string parameter cannot carry SQL text and is not refused.
//
// Function values resolve through input functions, closures, fields, globals,
// parameters and static returns. An unresolved function call refuses when its
// complete underlying function type is identical to an entry point's type,
// including results and the variadic flag. The set includes bound-method and
// method-expression types. Other function types cannot hold those entry
// points. A wrapper adapting a type is still an input function: an escaping
// wrapper's unbound parameter refuses the inner send. No name-based exception
// for a shadowed package function or an atomic function-pointer load is used.
//
// Values are read from the closed SSA set: constants and string concatenation;
// correlated phi/control-flow choices; statically called input returns;
// parameters whose complete incoming caller set is static and does not escape;
// closure bindings; inspected local/global memory; and string-type conversions.
// A proved empty ordinary-text caller set contributes no incoming text; an
// unbound string receiver still refuses. Finite input value builders can use
// local aggregates, loops, closures and defers within maxDepth, maxCombinations
// and maxSteps. Unknown text and reads outside this set refuse at the send,
// even beside a known table prefix. Numeric/boolean formatter placeholders
// cannot supply a table identifier. Equal reads of immutable fields share a
// control choice; they are not independent choices on every use.
//
// A scalar package variable is readable only with a defined, non-alias string
// type declared in the input, through the one value its package initializer
// stores, or through its type's zero value, "", where nothing stores it: the
// linker's -X sets only plain string variables. Plain string variables,
// including constant-initialized strings that -X can replace, refuse, as does
// a write outside its package initializer and any use of its address but a
// load; the refusal names the variable and the write or use. A //go: directive
// refuses its variable; //go:linkname in any input comment refuses package
// variables named by either operand.
//
// Collection memory is read only under a proof over every value that may hold
// it. The proof starts at the memory's root: a local allocation, make or append
// result, or a package collection with each allocation its initializer stores
// in it, append bases and results included. It follows index and range reads,
// len and cap, slicing, phis and conversions, and every argument position and
// result of an input function whose every call is static. Each append result
// is a new root that may share its base's array, so no value that held that
// array before the append may be used after it: two appends on one base refuse,
// and so does a later read of a slice the append can overwrite, or an append
// on a parameter, a load or any memory whose other holders the proof cannot
// list. Every other use refuses: an outside call other than the closed readers
// below, a go or defer statement, a store or capture of an alias, an interface
// conversion, a write in another function, and a write after construction on
// memory that crosses functions. Finite execution runs a write after
// construction in the root's own function in order. Memory whose proof refuses
// is unread: a text that reads it refuses at its send, and a condition that
// reads it selects both choices. Outside calls read a collection argument
// only where they retain nothing of it, also after it crosses functions:
// strings.Join, slices.Contains, slices.Index and slices.Equal read it;
// slices.Clone reads it and returns new memory, no alias of it; fmt.Sprintf
// reads its argument slice and formats only basic-typed values, so no method
// of an argument runs there.
//
// Package collections refuse runtime writes and escaping aliases. An
// initializer in P may snapshot a collection declared in Q only when Q has one
// readable initialization, and every later use either belongs to a package
// importing P or cannot be reached from the init functions of P, Q and every
// transitive import of P. Go calls count as call edges. Dependencies initialize
// before their importing packages; this is an initialization-order proof, not
// a package-name exception. A proof this order admits is kept only for that
// initialization's read, never for a runtime read.
//
// Calls outside the input are closed to the following result readers:
//   - strconv.Itoa and strconv.FormatInt: retain {strconv.Itoa()} or
//     {strconv.FormatInt()}; integer digits, a sign and bases 2 through 10 cannot
//     spell a table name. The integer is still read, so a value the walk refuses
//     refuses the send. FormatInt requires a readable base in that interval.
//   - strings.Join: join readable elements with a readable separator.
//   - strings.ReplaceAll: replace readable text with readable text.
//   - strings.ToLower, strings.ToUpper and strings.TrimSpace: compute the named
//     transformation of readable text.
//   - fmt.Sprintf: format with fmt itself when every argument holds a readable
//     value of a predeclared string, integer or boolean type, keeping each
//     value's Go type, so every verb, %T included, gives the program's text.
//     A defined type of those kinds without methods is read only under its
//     kind's verbs, whose text omits the type name; an unread integer or
//     boolean keeps a named part under a plain %d, %t or %v. Both need one
//     directive per argument in order, with no argument index or '*'. Other
//     arguments, directives and formats refuse at the send: an unread string,
//     any other type, and a type with methods, whose String, Error, Format or
//     GoString can supply the text.
//
// These are value readers, not permissions to ignore calls that can send SQL.
//
// The driver policy shared with ompsessions names handle teardown, transaction
// completion, handle inspection and reading existing rows in
// AllowedDriverMethods. DriverConstructors parse connection settings or open a
// connection with its startup packet, without SQL. The walk additionally knows
// these string-taking non-statement calls (checked against pgx v5.13.0):
//   - pgxpool.ParseConfig parses a connection URL without opening a connection.
//   - pgconn.PgConn.ParameterStatus reads cached startup parameters.
//   - pgtype.Map.TypeForName looks up a local registered codec.
//   - pgconn.Pipeline.SendDeallocate sends protocol Close for a prepared
//     statement's name, not SQL text.
//   - internal/stmtcache.Cache.Invalidate and LRUCache.Invalidate only remove
//     client-side statement descriptions; LRUCache also unlinks its cache node.
//   - internal/sanitize.Query.init lexes SQL into parts without sending SQL or
//     protocol messages.
//
// A driver update must recheck these bodies. Excluding one method excludes only
// that method, not other sends with the same function signature.
//
// The unchanged SQL field of a value parameter of type migrations.Migration
// from internal/store/migrations is a Migrations entry, not runtime text.
// Pointer parameters and writes to that field do not receive this exemption.
// The migration's separate checks govern its SQL, not a runtime-read inventory.
//
// Every folded string constant expression that names the table as a relation
// must reach a listed statement's text. Equal literals at separate source uses
// remain separate uses; a read elsewhere does not excuse an unread use. The
// walk also checks unused fragment calls and table-text arguments of unconsumed
// calls. UnreadUses returns the whole Result beside its error; other errors
// return an empty Result. A listed call's alternatives share one order, but
// distinct calls on the same source line retain distinct orders.
package claimwalk

import (
	"fmt"
	"go/ast"
	"regexp"
	"strconv"
	"strings"
)

// Statement is one flattened text that a source send can carry. Alternative
// texts of one call share its package, function and order. Package is a directory
// under root; Function is Name or Type.Method. File and Line locate the send.
type Statement struct {
	Package, Function string
	Order             int
	Text              string
	File              string
	Line              int
}

// Key is the inventory name: package, function and one-based source-call order.
func (s Statement) Key() string {
	return s.Package + " " + s.Function + " " + strconv.Itoa(s.Order)
}

// Call is one call of a named method requested by Walk.
type Call struct {
	Package, Function, Method string
	File                      string
	Line                      int
}

// Declaration is one method declaration in the input.
type Declaration struct {
	Package, Receiver, Name string
}

// Result separates runtime statements from migration sends and records the
// requested method calls and every method declaration.
type Result struct {
	Statements   []Statement
	Migrations   []Statement
	Calls        []Call
	Declarations []Declaration
}

// Matcher names the listed statements that can match a runtime SQL text.
type Matcher struct {
	statements []Statement
	patterns   []*regexp.Regexp
}

// Unread matches a placeholder, the braced label of a part the walk could
// not read: a source expression ({*limit}) or a call's name
// ({strconv.Itoa()}). A label always holds a character other than a digit or
// a comma, since digits and commas alone are a readable constant or no Go
// expression. Braces around digits and commas alone are SQL's own, a regular
// expression's repeat count ({40}, {2,4}, {2,}) among them, and so is the
// empty array literal '{}'; the text keeps each literally.
var Unread = regexp.MustCompile(`\{[^{}]*[^{}0-9,][^{}]*\}`)

// Matcher compiles this result's runtime text alternatives, not its migrations.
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

// Match flattens sql and returns each whole-text match. Placeholders stand for
// arbitrary parts; every alternative is matched against its own complete text.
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

// Walk reads the source boundary and closed value set described in the package
// documentation. On UnreadUses alone its Result is whole; other errors return
// an empty Result. It does not build an executable or run analyzed code.
func Walk(root, table string, methods ...string) (Result, error) {
	return walkSSA(root, table, methods...)
}

// UnreadUses lists source uses of table text that reached no listed statement.
// Walk preserves its complete Result beside this error for source-text dumps.
type UnreadUses struct {
	Uses []string
}

func (u *UnreadUses) Error() string {
	return fmt.Sprintf("the walk cannot read %d uses of table text into any statement's text, so it cannot list the statements that send them:\n\t%s", len(u.Uses), strings.Join(u.Uses, "\n\t"))
}

const (
	maxDepth        = 64
	maxCombinations = 64
	maxSteps        = 100000

	migrationPackage = "internal/store/migrations"
	migrationType    = "Migration"
	migrationField   = "SQL"
)

var tooDeep = fmt.Errorf("whose read descends past maxDepth (%d) expressions and values", maxDepth)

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
