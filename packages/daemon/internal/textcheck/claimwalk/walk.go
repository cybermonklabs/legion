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
// A call in a go or defer statement is a send as a plain call is: its
// argument is read where the statement evaluates it, before the call runs.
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
// Go leaves unspecified when an operand reads a variable relative to a call
// in the same expression: gc may make the call first, while go/ssa, which the
// walk follows, reads in source order. So where the operands of one
// statement, one condition, tag, range or case expression of a statement
// header, or one package-level variable's initializer read memory that a
// call among them can write, the walk takes neither order: the read is
// unread, and a text that reads it refuses at its send, naming the read, the
// call and what can write the memory. A call whose arguments or receiver hold
// the read runs after it and does not count, nor do a conversion and a call
// of len, cap, min, max, new, make, complex, real, imag, panic, print,
// println, recover or an unsafe function. A call can write a local variable
// that a writing closure captures or whose address escapes, a package
// variable that code outside its initializer stores or whose address is used
// other than by a load, a field or element of either, an element of a slice
// loaded from either, and any other memory behind a pointer, which the walk
// does not trace to a variable. Reads that go/ssa makes outside any
// expression keep their order: a range element, a per-iteration copy of a
// loop variable, the named results a return reloads after its deferred
// calls, and a synthetic wrapper's body. An implicit dereference counts at
// the call or selection that uses it; any other read of such memory with no
// source position is unread.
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
//
// Each type go/ssa defines that implements ssa.Value or ssa.Instruction is
// handled as listed. "Read" is the value reader's rule; "execution" is finite
// execution's. An unread value refuses a text that reads it at its send and
// takes both choices of a condition; an instruction execution refuses makes
// the execution, and so the send that needs it, refuse. The reader and
// execution leave a value outside these cases unread, and execution refuses
// any other instruction outside them.
//   - Alloc: read as the value its one store gives, field by field and
//     element by element, or the zero value; several stores, a variable
//     element address or a closure that writes it need execution, and a
//     stored or escaping address is unread. Execution allocates the zero
//     value. Collections are read under the proof above.
//   - BinOp: read and executed for comparisons and +, -, *, / and % of read
//     constants, string concatenation included; any other operator, or an
//     unread operand, gives an unread value.
//   - Builtin: a callee, never a send and never a text. len and cap of a read
//     value and append of read sequences are read and executed; other
//     builtins give unread results.
//   - Call: a send where its callee takes SQL, as above. Its result is read
//     from an input callee's returns (executed where they need it), from the
//     closed outside readers above, or is unread.
//   - ChangeInterface: unread: a conversion between interface types is not
//     followed.
//   - ChangeType: read and executed as its operand.
//   - Const: read as its constant; a nil constant as its type's zero value.
//   - Convert: read and executed between string types; execution also
//     converts a read integer to an integer type. Any other conversion is
//     unread.
//   - DebugRef: computes nothing: it names the source expression of an unread
//     part and ties constants to their source uses.
//   - Defer: a send as its call is, read at the statement. Execution records
//     the call with its arguments and runs it at RunDefers; a deferred call
//     whose function it does not read refuses.
//   - Extract: read as the chosen result of a read call, map lookup, map
//     iteration or type assertion; a receive's results are unread. Execution
//     takes the result from its tuple.
//   - Field: read and executed as the field of a read aggregate.
//   - FieldAddr: an address: a load through it reads that field of the read
//     memory. Execution takes the field's address.
//   - FreeVar: read through the binding of each closure that makes its
//     function; a value with no such closure is unread. Execution takes the
//     closure's capture.
//   - Function: a callee or function value, which calls resolve as above, and
//     which execution keeps as a callee. It is no string, so it cannot be a
//     text; the reader leaves it unread as a value.
//   - Global: a package variable, read under the rules above. Execution takes
//     its one readable value and refuses a variable with several.
//   - Go: a send as its call is, read at the statement. Execution refuses any
//     other go statement, whose call runs on another goroutine.
//   - If: the reader takes the branch a read condition selects, and each
//     branch, tied to the condition, for an unread one; execution branches
//     the same way.
//   - Index: read as an element of a read array, the one a read index selects
//     or each one; execution leaves it unread. A string's byte is no text,
//     and converting it to a string is unread.
//   - IndexAddr: an address: a load through it reads that element of the read
//     memory. Execution takes the element's address for a read index.
//   - Jump: the reader follows the control flow it makes; execution follows
//     it.
//   - Lookup: read as the element, or comma-ok result, of a read map for a
//     read key; execution leaves it unread.
//   - MakeChan: unread; a value sent on a channel reaches a text only through
//     a receive, which is unread.
//   - MakeClosure: a function value whose calls resolve to its function, with
//     its bindings as that function's free variables; execution keeps the
//     captures.
//   - MakeInterface: read and executed as the value it holds, with that
//     value's dynamic type.
//   - MakeMap: read as the entries its literal's map updates give, under the
//     collection proof; execution leaves it unread.
//   - MakeSlice: executed for a read length and capacity, under the
//     collection proof; the reader reads it only by executing its function.
//   - MapUpdate: read only as an entry of a map literal (MakeMap); execution
//     refuses it.
//   - MultiConvert: unread: a conversion over a type parameter's type set.
//   - Next: read as the entries of a read map's range; a string's range is
//     unread, and execution leaves it unread.
//   - Panic: ends its path, which gives no value and sends nothing.
//   - Parameter: read from its binding at a call or from its complete static
//     caller set, as above; execution takes the value given for it.
//   - Phi: read as each incoming value, tied to the branch that chooses it;
//     execution takes the value of the edge it came by.
//   - Range: read only through Next; as a value it is unread.
//   - Return: gives an input callee's results to its call, read under the
//     conditions that reach it or executed; execution ends the function there.
//   - RunDefers: execution runs the recorded deferred calls, last first.
//   - Select: unread: which case runs is not in the source.
//   - Send: cannot carry a send's text: what it sends reaches a text only
//     through a receive, which is unread. Execution refuses it.
//   - Slice: read and executed as the part of a read sequence that read
//     bounds select; unread bounds give an unread value.
//   - SliceToArrayPointer: unread.
//   - Store: read as the value of the memory it writes; execution writes it
//     and refuses a store through an unread address.
//   - TypeAssert: read and executed by the dynamic type of its read operand:
//     a comma-ok assertion that fails gives the zero value and false, another
//     failing one no value (execution: an unread one); an unread dynamic type
//     gives an unread value.
//   - UnOp: a load (*) reads the memory of its address unless the order rule
//     above leaves it unread; ! and - compute a read constant; a receive (<-)
//     and ^ are unread.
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
