// Package claimwalk lists the texts of statements that read a named table in
// the daemon's source. It does not run the analyzed program or open a database.
// For each send it lists a superset of the texts the send can carry: every
// text the code can send, perhaps beside texts it cannot, or it refuses the
// send at its source location.
//
// The input is the non-test Go source of packages in root's module reached by
// non-test imports from a main package. go/packages loads syntax and go/types
// information for those packages; dependencies supply export types, not bodies.
// The walk builds SSA for the input on linux and darwin, unions their statements,
// and refuses any input non-test Go file that both targets ignore. It also
// fails, naming the file, on any non-test Go file of root's module, reached
// by a main package or not, whose directory holds no package that either
// target builds: a main package all of whose files a build constraint
// excludes is no main package to either target. It reads the directories and
// files the go command's ./... pattern reads. It does not read every package
// under root: test-only tooling, for example, is outside this source
// boundary. A root with no go.mod or no main package fails.
//
// Sends are typed calls of Exec, Query or QueryRow with string as the second
// parameter, and Queue with string as the first. Static methods, interface
// dispatch, bound methods and method expressions use this same rule. Driver
// calls in pgx/v5 (including its subpackages), database/sql and
// database/sql/driver are also sends unless the closed driver policy below
// says otherwise. Known SQL parameters, including Prepare's sql, are read;
// other string-taking driver calls refuse at their source location, naming
// the called function. A driver call with no string parameter is no send.
// pgx also sends SQL text that a caller writes into a field of a struct type
// a driver package declares. The walk reads the fields of a closed list,
// checked against pgx v5.13.0's source, each named here with the file and
// function where pgx sends its text:
//   - pgx.QueuedQuery.SQL: conn.go, Conn.SendBatch, through
//     sendBatchQueryExecModeSimpleProtocol, sendBatchQueryExecModeExec and
//     sendBatchExtendedWithDescription.
//   - pgx.Batch.QueuedQueries: conn.go, Conn.SendBatch sends the SQL of each
//     query it holds.
//   - pgx.TxOptions.IsoLevel, AccessMode and DeferrableMode: tx.go,
//     TxOptions.beginSQL writes each into the BEGIN that Conn.BeginTx sends
//     and Batch.BeginTx (batch.go) queues.
//   - pgx.TxOptions.BeginQuery: tx.go, TxOptions.beginSQL gives it as that
//     BEGIN.
//   - pgx.TxOptions.CommitQuery: tx.go, Conn.BeginTx, and conn.go's
//     Conn.SendBatch for a batch that Batch.BeginTx begins, keep it as the
//     transaction's commit, which dbTx.Commit sends.
//   - pgproto3.Query.String: pgproto3/query.go, Query.Encode writes it as a
//     simple query's text, which Frontend.Send and Frontend.SendQuery send.
//   - pgproto3.Parse.Query: pgproto3/parse.go, Parse.Encode writes it as a
//     prepared statement's text, which Frontend.Send and Frontend.SendParse
//     send.
//
// The list holds each exported struct field of pgx v5.13.0's public packages
// (pgx, pgxpool, pgconn, pgproto3, pgtype and the others) whose text pgx sends
// as SQL; database/sql and database/sql/driver have none. A pgx update must
// recheck it. The walk reads each store the input makes of a listed field of
// string kind, a composite literal's included: since it lists no statement
// for the store, the store refuses at its line where a text it can store is
// unread, reads the table by the listing rule below, or is refused by that
// rule; a store of pgx.TxOptions.IsoLevel, AccessMode or DeferrableMode
// refuses where a text it can store is none of pgx's standard values for its
// field, as below. Any other use of a listed field's address, a write of
// pgx.Batch.QueuedQueries, a use of its value other than len, cap and the
// read of an element, and a conversion to a struct type with a listed field
// from one whose fields the input declares refuse at their lines. A write of
// any other driver field is no send: pgtype.Type.Name, for one, names a
// codec in the connection's type map. A write that code outside the input
// makes, through reflection for one, is not read.
//
// pgx also sends the SQL a query rewriter gives (conn.go of pgx v5.13.0):
// Conn.exec, which Conn.Exec calls, and Conn.Query read the leading
// arguments after the SQL, and Conn.SendBatch those of each queued query, by
// a type switch on each, an interface value; where one holds a
// pgx.QueryRewriter, pgx sends the SQL its RewriteQuery returns, which the
// walk does not read. A value is an interface value only once it is
// converted to an interface type, so the walk refuses, at its line, each
// conversion in the input to an interface type, a MakeInterface or a
// ChangeInterface, of a value whose type implements pgx.QueryRewriter:
// pgx.NamedArgs and pgx.StrictNamedArgs, the QueryRewriter pgx.StructArgs
// gives, and any input type with a RewriteQuery of that signature. A
// rewriter that code outside the input converts to an interface type that
// does not implement pgx.QueryRewriter, any for one, is not read.
//
// A call in a go or defer statement is a send as a plain call is: its
// argument is read where the statement evaluates it, before the call runs.
//
// Function values resolve through input functions, closures, fields, globals,
// parameters and input-call returns. A field resolves to what the input stores in
// it through any struct type identical to its own but for tags, since a
// conversion makes one the other; a field no input code stores, a function
// field whose address has a use other than a load or a store, and a field of
// a struct converted to or from a type declared outside the input are
// unresolved. An unresolved function call refuses when its complete
// underlying function type is identical to an entry point's type,
// including results and the variadic flag. The set includes bound-method and
// method-expression types. Other function types cannot hold those entry
// points. A parameter resolves to what each call of its function's complete
// caller set gives it: the calls of the function, those of a closure or a
// bound method of it, the interface calls that can run it, and, where a
// call of an input function takes the function's value as an argument, each
// call that callee makes through the parameter that receives the value,
// followed on through each such call that takes that parameter as an argument.
// An indirect call qualifies only where every callee resolves to an input
// body; a recursive dependency in that caller proof refuses. A phi, a captured
// function and a load of a local function variable call it where their own uses
// do. A nil comparison makes no call. The local's address must have only loads,
// stores to that local and closure bindings, whose uses are followed too. A
// function returned by an interface call resolves only where the existing
// input-interface proof excludes outside implementations; every possible
// input method's returns are read. Any other use, a store outside a local, a
// return, a conversion, or an argument of an interface call or of a call outside
// the input among them, lets the value escape: the function has no complete
// caller set, and the reason names that use. A wrapper adapting a type is still
// an input function: an escaping wrapper's unbound parameter refuses the inner
// send. A shadowed package function has no name-based exception.
// A sync/atomic.Pointer[T] in an unexported, non-embedded input struct field,
// unexported input package variable or local Alloc is a cell holding nil and
// every pointer the input gives its Store, Swap or CompareAndSwap's new
// argument. Exported variables and exported or anonymous fields remain
// unresolved: code outside the input can write them without a cell-address
// use in the input. Corresponding fields of struct types identical but for
// tags share a cell, as function fields do. Load and Swap's result give any of those
// pointers; a function read through one resolves through every function stored
// in the Alloc it points to, a parameter's complete caller set included.
// The cell's address has only static receiver calls of those four methods and
// DebugRef uses. A non-nil stored pointer is an Alloc or its closure binding, with
// only stores into it, loads from it, closure bindings, new-value arguments
// of modeled cells and DebugRef uses. A loaded pointer, or a phi of such
// pointers, has only dereferences, comparisons with nil and DebugRef uses.
// Any other origin or use leaves the cell unresolved, naming the use and its
// source line; a field's outside-struct-conversion refusal still applies.
//
// Values are read from the closed SSA set: constants and string concatenation;
// phis, each a free choice of all its edges, tied to no branch condition and
// to no other choice; every value the returns of a statically called input
// function can give; parameters whose function has a complete caller set, as
// above, each any argument a caller gives; closure bindings; inspected
// local/global memory; and string-type conversions. The values one
// expression reads combine freely, and a text that joins values several
// callers give is listed at the call of the first. A proved empty
// ordinary-text caller set contributes no incoming text; an unbound string
// receiver still refuses. A parameter of a function whose caller set is
// proved empty, with no static, interface, callback or outside caller and a
// value that escapes no call the walk follows, receives no function either:
// it resolves to no function, and a field or a variable that only such
// parameters are stored into holds only nil. A call of a function value that
// resolves to no function runs no code, so its arguments reach nothing there
// and give no callers; the walk counts a resolution as empty only where it
// starts at the call, not where a cycle cuts one short. A function value that
// does not resolve still lets the arguments of its calls escape and refuses
// as above. Finite input value builders can use local aggregates, loops,
// closures, defers and recursive calls within maxDepth, maxCombinations,
// maxBranches and maxSteps: since the reader takes every return, it executes a
// call of a function whose returns it is reading. Over maxCombinations,
// alternatives that give one value at one caller count once. Unknown text and
// reads outside this set refuse at the send, even beside a known table prefix.
// Numeric/boolean formatter placeholders cannot supply a table identifier.
//
// A method that code outside the input can call has no complete caller set,
// since the walk reads no body outside the input. That code can call each
// exported method of the dynamic type of an interface value that reaches it,
// and of each type reflection reaches from that type through exported or
// embedded fields, pointers, elements, keys and channels, and each method that
// a type argument of a generic call outside the input gives its constraint. An
// interface value reaches that code where it is an argument of a call outside
// the input, of a call of a function value the walk does not resolve, or of a
// builtin other than print and println; where it is an argument of an
// interface call that a type declared outside the input can serve; where it
// is stored other than in a field of an input struct, a local, a package
// variable of the input or an element of a container, below; where it is
// returned by a function whose value escapes its calls or that such code can
// call; where such code can read, through reflection, the input struct field
// that holds it or a container of it; and at any other use the walk does not
// follow. A call of a function of a closed list of outside functions that call
// no method of a value they are given is no such call where each use of its
// result is a comparison or the receiver of a call of a method whose results
// are all of basic type: such a result gives no code a way to make a value of
// the value's type or to call its methods, as reflect.New or a Method's Func
// would. The list holds reflect.TypeOf alone, which gives the value's dynamic
// type and keeps no reference to the value, so no method of it runs through
// that call. The walk follows the value through interface conversions, phis,
// type assertions to an interface, closure bindings, the parameters of the
// input functions a call runs and the results of those calls, the loads of
// the memory that holds it, and the containers that hold it. Only input types
// serve an interface with an unexported method the input declares. Otherwise
// a named type of a package outside the input that the walk's type
// information holds, other than an interface, can serve it where the type or
// its pointer has the interface's methods, and a generic one where it
// declares or promotes a method of each of the interface's names, since Go
// embeds no type parameter and so every instance has its generic type's
// method names; but where the interface names a type the input declares, a
// generic type can serve it only through an instance with the interface's
// methods that the input writes or makes an interface value of.
//
// A container holds the value in an element: it is an array, a pointer to an
// array or a slice. A store of the value into an element makes a container of
// each value that allocates an array the store can write: a MakeSlice, an
// Alloc of an array or an append, which the walk reads back from the
// element's array through slicing, phis, ChangeTypes, the base of an append
// and the loads of a local, a closure's capture of one or a package variable
// of the input whose address has only loads, stores into it, closure
// captures and DebugRefs. A store into an element of any other array, a
// parameter's or a field's among them, is a use the walk does not follow,
// since it does not read that array's other aliases. The walk follows a
// container from each such allocation through its closed uses: the address
// of an element, whose loads give the value and a store into which writes
// another value; an Index of an array, which gives the value; a slice of it,
// a phi, a ChangeType and the load of an array through a pointer to it, each
// a container; len and cap, which read no element; append, whose result is a
// container, and copy, which writes into its destination, where an append
// spreads the container into its base, or a copy copies it, only into an
// array that reads back to allocations as above, each then a container; an
// argument of a call that the walk follows an interface value into, the
// callee's parameter a container, and a slice spread into a variadic call
// its last parameter; a return, where the walk reads every call of the
// function, each call's result a container; a store into a local, a package
// variable of the input or a closure's capture of a local, each load of
// which is a container, where memory that holds an array is a container
// itself; a store into a field of an input struct, of slice or array type,
// each read of which is a container, as for an interface field, and which
// reflection can read where the field is exported; and a DebugRef. Any other
// use of a container is one the walk does not follow: a call outside the
// input, a conversion of the container to an interface, a store of it into a
// map or an element, a channel send, and a use of an element's address other
// than a load and a store into it among them. The walk keeps apart the
// interface value, memory that holds it, a container and memory that holds a
// container, so it reads no slice as the address of an element.
//
// A load reads each value that a store in the input gives its memory, field by
// field and element by element, and the zero value where no store to that
// memory, or to memory that encloses it, precedes the load on every path of
// the load's function: the load can then run before the first store. A load
// in a closure counts from where the closure is made, and a load in a called
// function from the call. A package collection's initializer runs to its end
// before any other code reads it, so each of its stores precedes the load.
//
// Memory that a call can write, and that the walk does not follow into the
// call, is unread: a text that reads it refuses at its send. Such a call is a
// call outside the input other than the closed readers below, an interface
// call or a call of a function value the walk does not resolve. The reader
// leaves a local unread wherever its address escapes to a call. Finite
// execution, which does not run such a call, makes unread on that path each
// memory cell that the call's arguments, receiver or function value reach,
// and so it does after a send, after a builtin other than len, cap and append,
// and after an fmt.Sprintf whose text the walk does not compute, since fmt
// can run a method of an argument it does not format.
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
// result of an input function whose every call is static or made through a
// parameter that receives its value, as above. Each append result
// is a new root that may share its base's array, so no value that held that
// array before the append may be used after it: two appends on one base refuse,
// and so does a later read of a slice the append can overwrite, or an append
// on a parameter, a load or any memory whose other holders the proof cannot
// list. Every other use refuses: an outside call other than the closed readers
// below, a go or defer statement, a store or capture of an alias, an interface
// conversion, a write in another function, and a write after construction on
// memory that crosses functions. Finite execution runs a write after
// construction in the root's own function in order. Memory whose proof refuses
// is unread: a text that reads it refuses at its send, and finite execution
// takes both branches of a condition that reads it. Outside calls read a
// collection argument only where they retain nothing of it, also after it
// crosses functions: strings.Join, slices.Contains, slices.Index and
// slices.Equal read it; slices.Clone reads it and returns new memory, no alias
// of it; fmt.Sprintf reads its argument slice and formats only basic-typed
// values, so no method of an argument runs there.
//
// Package collections refuse runtime writes and escaping aliases. An
// initializer in P may snapshot a collection declared in Q only when Q has one
// readable initialization, and every later use either belongs to a package
// importing P or cannot be reached from the init functions of P, Q and every
// transitive import of P. Go calls count as call edges, and so does each
// method that code outside the input can call (above), at each instruction
// where the value that gives it to that code reaches it. Dependencies initialize
// before their importing packages; this is an initialization-order proof, not
// a package-name exception. A proof this order admits is kept only for that
// initialization's read, never for a runtime read.
//
// Calls outside the input are closed to the following ordinary-value readers
// and atomic-cell operations. Ordinary-value readers use one table shared by
// the reader and finite execution; each reads a call as one result for each
// combination of its arguments' values:
//   - strconv.Itoa and strconv.FormatInt: give a span whose value can start
//     with '-' (markSpan), shown as {strconv.Itoa()} or {strconv.FormatInt()};
//     integer digits, a sign and bases 2 through 10 cannot spell a table name.
//     The integer is still read, so a value the walk refuses refuses the send.
//     FormatInt's result is unread where a value its base can take is unread
//     or outside 2 through 10.
//   - strings.Join: join readable elements with a readable separator.
//   - strings.ReplaceAll: replace readable text with readable text; an
//     operand that holds a span gives an unread value.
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
//   - sync/atomic.Pointer[T].Load: the closed function-cell reader above
//     takes every pointer the cell can hold, including nil; it calls no
//     function held there.
//   - sync/atomic.Pointer[T].Store: the cell reader includes its pointer
//     argument without reading or calling the pointed-to function.
//   - sync/atomic.Pointer[T].Swap: the cell reader includes its new pointer
//     and reads the result as any pointer the cell can hold, so it needs no
//     ordering proof and calls no pointed-to function.
//   - sync/atomic.Pointer[T].CompareAndSwap: the cell reader includes its new
//     pointer whether the comparison succeeds or not, a superset, and calls
//     no pointed-to function. These four calls have no ordinary-text result
//     reader or finite-execution rule.
//
// These are value and cell readers, not permissions to ignore calls that can send SQL.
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
// from internal/store/migrations is a Migrations entry, not runtime text,
// where every value that reaches the parameter is an element of the embedded
// migration list: the result of a static call of migrations.All that no
// input code writes or lets code the walk does not follow hold, traced back
// through static callers, phis and local variables. The send reads the field
// of the parameter or of a local variable, a closure's capture of it
// included, whose one store gives it the parameter; the way back reads a
// local variable, a range loop's for one, whose one store gives it such an
// element. Such a variable holds that value only where every other use of it,
// a closure's included, only reads it; a load before the store reads the zero
// value, whose SQL is empty. Any other value, a pointer parameter and a write
// to that field or variable make the field a runtime text, which the walk
// reads as any send's. The migration's separate checks govern its SQL, not a
// runtime-read inventory.
//
// A text a send can carry is judged by its parse tree alone, in its one
// reading: the text the server reads. Where the walk inserts into a text a
// part it could not read, a number or a boolean that strconv.Itoa,
// strconv.FormatInt or fmt's %d, %v or %t formats, it writes a span: the
// part's label between two marks, characters of Unicode's private use area,
// U+E002 before a value that can start with '-' (a signed integer's) or
// U+E000 before one that cannot (an unsigned integer's or a boolean's), and
// U+E001 after either. The reading is the text with each such span, and only
// those, replaced by a numeric literal set apart by spaces, so that a span,
// which stands for digits, a sign, true or false, neither hides a name beside
// it nor forms one. Braces of SQL's own, in a string literal or a comment,
// are read as written. A NUL byte is a space in the reading: libpg_query
// reads a C string, which ends at it, and PostgreSQL reads no statement text
// past it. The reading must parse as whole SQL: where pg_query_go's Parse
// (libpg_query 17-6.2.5) does not read it with no error, the walk refuses the
// send at its line, naming the text. No text a send carries is read by its
// tokens, so a spelling that the server reads and the bundled parser refuses
// cannot hide the table: a string literal continued across a comment, which
// PostgreSQL 18 joins, or an escaped string where a relation stands, among
// them. A span whose value can start with '-' right after '-' refuses the
// send too: the server reads the two as "--", a line comment, where the
// reading holds a number.
//
// Where the walk shows a text, in Statement.Text and in a refusal, it writes
// each mark back as a brace, so a span shows as its label in braces
// ({limit}, {strconv.Itoa()}), which Unread matches. The source cannot write
// a span: a string constant of the input that holds U+E000, U+E001 or
// U+E002, or bytes that are not UTF-8, which could join another into a mark,
// is unread; fmt.Sprintf of an unread value whose label holds a mark, or of
// a read integer equal to one of those code points, which %c would write as
// a mark, gives an unread text under any directive; and a text that reads
// either refuses at its send. A string that holds a span is read only
// through operations that copy it whole, since its characters there are a
// label's, not the value's: concatenation, a conversion between string
// types, %s and %v with no flag, width or precision, strings.Join,
// strings.ToLower, strings.ToUpper and strings.TrimSpace, a store, a pass
// and the send. Any other operation on it gives an unread value: a
// comparison, a switch on it, len, an index, a slice, a range, a conversion
// to bytes or runes, a map lookup, strings.ReplaceAll, another verb, and its
// use as a format. An index of any string is unread too. A read string with
// no span is cut by its bytes at read bounds, and a cut that is not UTF-8 is
// unread, since the bytes of two such cuts could join into a mark.
//
// The walk judges the reading by its tree. A DO statement anywhere in the
// tree refuses the send, even where no constant names the table: its body
// can construct and execute SQL that no constant names. ON CONFLICT DO is no
// DO statement, and neither is a DO in a comment, a string or a quoted name.
// Otherwise the text reads the table where the tree holds a RangeVar whose
// relname, the name as the parser folds and decodes it, is the table's,
// whatever its schema. The walk reaches every node of the tree, each
// set field of message kind and each element of a list of messages, so the
// relation counts wherever it stands: a FROM list, a JOIN, a subquery, a
// CTE's body, a sublink, a LATERAL item, the target of an INSERT, UPDATE,
// DELETE or MERGE, a USING list, a COPY, a LOCK or a TRUNCATE. A reference to
// a CTE named as the table is such a RangeVar too, and counts: that
// over-counts, which lists more and drops nothing. A column, alias, type or
// function of the table's name alone is no relation.
//
// The text also reads the table where a string constant of the reading,
// decoded, reads it as an inner string. An inner string need not be SQL, so
// the walk reads it by the tokens that PostgreSQL's
// scanner, which pg_query_go's Scan runs, gives of it, whether it parses or
// not. It reads the table where such a token names the table:
// an identifier or a key word whose name is the table's, or is a name longer
// than the 63 bytes PostgreSQL keeps that begins with the table's; or a
// Unicode-escaped quoted name (U&"..."), whose escapes the walk does not
// decode. A quoted name loses its quotes, each doubled quote is one and its
// case stays; any other name has each ASCII capital letter small, as
// PostgreSQL folds a name in UTF-8. Every such token counts, wherever it
// stands and whatever schema comes before it, a column, an alias or a JSON
// key of the table's name too. A comment names nothing. Each string constant
// of an inner string is read again by this same rule. E strings holding a
// backslash, U& strings and UESCAPE count conservatively as possibly naming
// the table, so an escape cannot hide a name. An inner string that the
// scanner refuses reads the table where it may name it, and never refuses
// the send. An inner string whose reading does not parse as whole SQL reads
// the table wherever it holds a single quote: its tokens can split a literal
// that the server reads whole, a piece continued across a comment for one. A
// reading with no possible table name or escape and no single quote holds no
// string constant that can read the table, so the walk does not scan it.
//
// pgx joins the texts of the three pgx.TxOptions fields IsoLevel, AccessMode
// and DeferrableMode into one BEGIN (TxOptions.beginSQL and renderBeginSQL in
// tx.go of pgx v5.13.0), where a comment that one field opens changes how
// the next one reads, so the walk judges no such field's text alone. Each
// write of one must hold one of pgx's standard values for its field, of the
// lists txIsoLevels (empty, serializable, repeatable read, read committed,
// read uncommitted), txAccessModes (empty, read write, read only) and
// txDeferrableModes (empty, deferrable, not deferrable), for which pgx sends
// a fixed BEGIN of beginSQLs that reads no table, or it refuses at its line.
// The text of every other listed driver field is judged as a send's text is.
//
// A statement can also read the table through a view, a function or a trigger
// that reads it, and its tree names only the view, the function or the table
// the trigger is on, so the walk does not see that read. No view exists, and
// no function or trigger that stays after its migration reads claims; a
// migration that adds one must teach the walk its name. SQL that a statement
// builds at run time and executes is read only through the constants it is
// built from. For example, query_to_xml('select token from ' || 'cla' || 'ims',
// ...) builds a table name that no constant names.
//
// The walk calls libpg_query one call at a time: each call points the process's
// standard error at a pipe of its own until it returns. pg_query_go builds
// libpg_query only with cgo, so the walk runs only where cgo is on; a build
// with cgo off, such as a cross build for another platform, compiles the
// package and Walk refuses before it loads any source.
//
// Every folded string constant expression that names the table as a relation
// must reach the text of a send the walk reads. The walk reads the whole text
// such a constant goes into and judges it by the rules above, so the constant
// is accounted for whether the walk lists that text or not; a constant that
// reaches no such text is an unread use. Equal literals at separate source
// uses remain separate uses; a read elsewhere does not excuse an unread use.
// The walk also checks unused fragment calls and table-text arguments of
// unconsumed calls; a send whose text the walk reads is consumed, listed or
// not. UnreadUses returns the whole Result beside its error; other errors
// return an empty Result. A listed call's alternatives share one order, but
// distinct calls on the same source line retain distinct orders.
//
// That unread-use audit names the table as a relation by a rule of its own,
// not the listing's: it reads every string constant of the input, prose
// among them, and prose such as an error message or a route path holds the
// table's name as a word, which the listing's rule counts in an inner
// string. A constant, and a text the audit reads from constants, names the
// table as a relation where, in its reading as above, the scanner gives
// a token that names the table right after FROM, JOIN, UPDATE, INTO, USING,
// TABLE, ONLY, TRUNCATE, COPY, LOCK, ANALYZE (or ANALYSE), VACUUM or a comma,
// comments aside, a schema, or a catalog and a schema, before the name
// aside, and a parenthesis after ONLY aside; or where pg_query_go's Parse
// reads the reading as whole SQL, with no error, and its tree holds a
// RangeVar whose name is the table's, a relation of a FROM list, of a GRANT
// or of a CREATE INDEX among them, whatever word comes before it. It reads
// every string constant recursively by this same relation rule, once it has
// joined adjacent single-quoted tokens that only whitespace or comments part:
// a superset of PostgreSQL's newline continuations, even where the bundled
// parser rejects them, nested strings included, with an initial E prefix
// whose escapes apply to later pieces. Prose does not parse and often holds
// an apostrophe, so the audit, unlike the listing's reading of inner strings,
// takes no single quote as a name. Where the scanner refuses a reading, which
// can be a fragment that opens or closes a string literal, a quoted name or
// a comment that another fragment ends, an E string with a backslash in it
// names the table, since a split could part the E prefix from a continued
// piece's escape; otherwise the audit reads the text before the refused
// token and the text after that token's first byte, each alone, by the word
// rule. A string constant of the input that holds U+E000, U+E001 or U+E002
// names the table, since its reading would replace a span that the walk did
// not write.
//
// Each type go/ssa defines that implements ssa.Value or ssa.Instruction is
// handled as listed. "Read" is the value reader's rule; "execution" is finite
// execution's. An unread value refuses a text that reads it at its send, and
// execution takes both branches of an unread condition; an instruction
// execution refuses makes the execution, and so the send that needs it,
// refuse. The reader and execution leave a value outside these cases unread,
// and execution refuses any other instruction outside them.
//   - Alloc: read, field by field and element by element, as each value a
//     store gives it, and its zero value where no store precedes the load, as
//     above; a variable element address or a closure that writes it needs
//     execution, and a stored or escaping address is unread. Execution
//     allocates the zero value. Collections are read under the proof above.
//   - BinOp: read and executed for comparisons, +, -, *, /, %, << and >> of
//     read constants, string concatenation included, where the result is
//     Go's exact value. An integer result is kept only where its type holds
//     it: the type is a typed integer type, signed or unsigned up to
//     uint64's whole range, with int, uint and uintptr as wide as on the
//     input's architecture; / and % truncate toward zero as Go's do. A
//     result the type cannot hold (255+1 of a uint8, an int64 overflow, a
//     left shift past the type's width, the least integer divided by -1), a
//     division by zero and a negative shift count are unread: the walk does
//     not model Go's wrap, and an unread condition makes execution take
//     each branch. An operation on a floating-point or complex operand or
//     result, a comparison among them, is unread, since Go rounds it, and
//     the walk judges it by the types, never by the kind of a constant. Any
//     other operator, an unread operand, or a comparison of a text that
//     holds a span, as above, gives an unread value.
//   - Builtin: a callee, never a send and never a text. len and cap of a read
//     value other than a text that holds a span, and append of read
//     sequences, are read and executed; len or cap of a text that holds a
//     span or of a migration's SQL field, whose text the walk does not read
//     (above), an append of that field's bytes, and other builtins, give
//     unread results.
//   - Call: a send where its callee takes SQL, as above. Its result is read
//     from an input callee's returns (executed where they need it), from the
//     closed outside readers above, or is unread. Execution runs an input
//     callee, len, cap, append and an outside reader; after any other call,
//     the memory that the call's operands reach is unread, as above.
//   - ChangeInterface: unread: a conversion between interface types is not
//     followed; one of a value whose type implements pgx.QueryRewriter
//     refuses, as above.
//   - ChangeType: read and executed as its operand; a conversion to a driver
//     struct type from one whose fields the input declares refuses, as above.
//   - Const: read as its constant; a nil constant as its type's zero value.
//     A string constant that holds a mark, or bytes that are not UTF-8, is
//     unread, as above.
//   - Convert: read and executed between string types; execution also
//     converts a read integer to an integer type, keeping it only where the
//     target type holds it, so uint8(300) and uint32(-1) are unread. Any
//     other conversion, one to or from a floating-point or complex type
//     among them, is unread.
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
//   - If: the reader does not read the condition: a phi after it takes each
//     edge. Execution takes the branch a read condition selects, and each
//     branch for an unread one.
//   - Index: read as an element of a read array: the one each read index
//     value selects, or each one for an unread index; execution leaves it
//     unread. A string's byte is unread.
//   - IndexAddr: an address: a load through it reads that element of the read
//     memory. Execution takes the element's address for a read index.
//   - Jump: the reader follows the control flow it makes; execution follows
//     it.
//   - Lookup: read as the element, or comma-ok result, of a read map for a
//     read key that holds no span; a key that holds one gives an unread
//     value, and execution leaves it unread.
//   - MakeChan: unread; a value sent on a channel reaches a text only through
//     a receive, which is unread.
//   - MakeClosure: a function value whose calls resolve to its function, with
//     its bindings as that function's free variables; execution keeps the
//     captures.
//   - MakeInterface: read and executed as the value it holds, with that
//     value's dynamic type; where the value reaches code outside the input,
//     that code can call the methods the type exposes, as above. A
//     MakeInterface of a value whose type implements pgx.QueryRewriter
//     refuses, as above.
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
//   - Parameter: read from its binding at a call or from its function's
//     complete caller set, as above; execution takes the value given for it.
//   - Phi: read as any of its incoming values, a free choice tied to no
//     branch; execution takes the value of the edge it came by.
//   - Range: read only through Next; as a value it is unread.
//   - Return: gives an input callee's results to its call, which reads each
//     return's results or executes them; execution ends the function there.
//   - RunDefers: execution runs the recorded deferred calls, last first.
//   - Select: unread: which case runs is not in the source.
//   - Send: cannot carry a send's text: what it sends reaches a text only
//     through a receive, which is unread. Execution refuses it.
//   - Slice: read and executed as the part of a read sequence that read
//     bounds select. The reader also cuts a read string by its bytes at its
//     bounds, a nil low bound being 0 and a nil high bound its length, as Go
//     does, so "claims"[:0] is the empty string; execution leaves a slice of
//     an ordinary string unread. A slice of migration SQL keeps its Migrations
//     entry only with no high bound and an absent or read-zero low bound;
//     every other slice of it is unread. Unread bounds, bounds outside the
//     string, a cut that splits a character (its bytes are not UTF-8, and two
//     such cuts could join into a mark) and a text that holds a span give an
//     unread value.
//   - SliceToArrayPointer: unread.
//   - Store: read as a value of the memory it writes, as Alloc says; a store
//     of a listed driver field of string kind is read as above. Execution
//     writes it and refuses a store through an unread address.
//   - TypeAssert: read and executed by the dynamic type of its read operand:
//     a comma-ok assertion that fails gives the zero value and false, another
//     failing one no value (execution: an unread one); an unread dynamic type
//     gives an unread value.
//   - UnOp: a load (*) reads the memory of its address unless the order rule
//     above leaves it unread; ! computes a read constant; - and ^ compute a
//     read integer constant of a typed integer type, ^ of an unsigned one
//     within the type's width, and are unread where the result does not fit
//     the type (-x of an unsigned x other than 0, -x of a signed type's
//     least integer) or the type is a floating-point or complex one; a
//     receive (<-) is unread.
package claimwalk

import (
	"errors"
	"fmt"
	"go/ast"
	"maps"
	"regexp"
	"slices"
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

// Unread matches a placeholder in a text as the walk shows it
// (Statement.Text): the braced label of a span the walk wrote for a part it
// could not read, a source expression ({*limit}) or a call's name
// ({strconv.Itoa()}). The Matcher reads it there; the walk itself finds its
// spans by their marks (markSpan), never by this pattern. A label always
// holds a character other than a digit or a comma, since digits and commas
// alone are a readable constant or no Go expression, and never a brace.
// Braces around digits and commas alone are SQL's own, a regular expression's
// repeat count ({40}, {2,4}, {2,}) among them, and so is the empty array
// literal '{}'; the text keeps each literally.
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

// WalkTables is Walk of each of tables, with the source loaded and each send's texts read once for
// all of them: those are most of a walk's cost and no table changes them. Its Result for each
// table is the one Walk answers for that table. An error other than unread uses refuses every
// table and returns no results. Where unread uses are the only error, every table's Result is
// whole and the error is an *UnreadTables holding each table's.
func WalkTables(root string, tables []string, methods ...string) (map[string]Result, error) {
	walks, err := walkTablesSSA(root, tables, methods...)
	if err != nil {
		return nil, err
	}
	results := make(map[string]Result, len(walks))
	unread := &UnreadTables{Tables: map[string]*UnreadUses{}}
	for _, walk := range walks {
		result, err := walk.result()
		results[walk.table] = result
		var uses *UnreadUses
		if errors.As(err, &uses) {
			unread.Tables[walk.table] = uses
		}
	}
	if len(unread.Tables) > 0 {
		return results, unread
	}
	return results, nil
}

// UnreadTables is the unread uses of each table of a WalkTables that has any.
type UnreadTables struct {
	Tables map[string]*UnreadUses
}

func (u *UnreadTables) Error() string {
	var parts []string
	for _, table := range slices.Sorted(maps.Keys(u.Tables)) {
		parts = append(parts, table+": "+u.Tables[table].Error())
	}
	return strings.Join(parts, "\n")
}

const (
	maxDepth = 64
	// maxCombinations bounds the texts one send can carry. A free choice at each phi multiplies
	// the texts of a send whose function chooses its parts by several independent conditions;
	// the daemon's record package holds sends of more than a hundred such texts.
	maxCombinations = 1024
	// maxBranches bounds the paths finite execution forks into at conditions it cannot read.
	maxBranches = 4096
	maxSteps    = 100000

	migrationPackage = "internal/store/migrations"
	migrationType    = "Migration"
	migrationField   = "SQL"
)

var tooDeep = fmt.Errorf("whose read descends past maxDepth (%d) expressions and values", maxDepth)

// receiver names the type of d's receiver: its base type's name, with no
// pointer or type arguments, or "" for a function with no receiver.
func receiver(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return ""
	}
	t := d.Recv.List[0].Type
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
		return ident.Name
	}
	return ""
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
