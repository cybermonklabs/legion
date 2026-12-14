package claimwalk

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type ssaStatement struct {
	statement Statement
	position  token.Position
	migration bool
}

func walkSSA(root, table string, methods ...string) (Result, error) {
	walks, err := walkTablesSSA(root, []string{table}, methods...)
	if err != nil {
		return Result{}, err
	}
	return walks[0].result()
}

// tableWalk is what a walk found of one table: its relation, the source calls and declarations
// the walk records whatever the table, the statements that read the table and the unread uses of
// its text.
type tableWalk struct {
	table      string
	relation   *tableRelation
	output     Result
	found      []ssaStatement
	unreadUses []string
}

// walkTablesSSA walks the source once for every table: it loads each target and reads each send's
// texts once, which no table changes, and judges each text against each table's relation. A
// refusal refuses every table, as it refuses the walk of each alone.
func walkTablesSSA(root string, tables []string, methods ...string) ([]*tableWalk, error) {
	if err := libpgQueryMissing(); err != nil {
		return nil, err
	}
	walks := make([]*tableWalk, len(tables))
	relations := make([]*tableRelation, len(tables))
	readings := newLibpgReadings()
	for i, table := range tables {
		relations[i] = newTableRelation(table, readings)
		walks[i] = &tableWalk{table: table, relation: relations[i]}
	}
	var declarations []Declaration
	var calls []Call
	err := eachSourceTarget(root, func(program *sourceProgram) error {
		reader := newSSAValueReader(program)
		reader.relations = relations
		reader.findDirectives()
		uses := newSSASourceUses(program)
		for _, declaration := range program.methodDeclarations() {
			if !slices.Contains(declarations, declaration) {
				declarations = append(declarations, declaration)
			}
		}
		for _, call := range program.namedCalls(methods) {
			if !slices.Contains(calls, call) {
				calls = append(calls, call)
			}
		}
		for _, send := range program.sends() {
			if send.reason != "" {
				return program.sendError(send.call, send.reason)
			}
			alternatives, err := reader.read(send.argument, reader.root(send.function))
			if errors.Is(err, needSSAExecution) {
				alternatives, err = reader.executeValue(send.function, reader.root(send.function), 0, send.call, send.argument)
			}
			if err != nil {
				refused := send.call
				var caller *ssaCallerRefusal
				if errors.As(err, &caller) {
					refused = caller.call
				}
				return program.sendError(refused, err.Error())
			}
			for _, alternative := range alternatives {
				call := send.call
				if alternative.caller != nil {
					call = alternative.caller
				}
				if alternative.data.migration != "" {
					statement := program.statementAt(call)
					statement.Text = "{" + alternative.data.migration + ".SQL}"
					migration := ssaStatement{statement, program.program.Fset.Position(program.callPosition(call)), true}
					for _, walk := range walks {
						walk.found = append(walk.found, migration)
					}
					continue
				}
				text, known := alternative.data.string()
				if !known {
					return program.sendError(call, "a text that reads {"+alternative.data.label+"}: "+alternative.data.reason)
				}
				var reading []*tableWalk
				for _, walk := range walks {
					reads, err := walk.relation.readsTable(text)
					if err != nil {
						return program.sendError(call, err.Error())
					}
					if reads {
						reading = append(reading, walk)
					}
				}
				// The walk read the whole text and judged it, so each constant and
				// argument that went into it is accounted for, listed or not.
				uses.calls[send.call] = true
				uses.calls[call] = true
				uses.consume(alternative.data)
				uses.consumePassed(alternative.passed)
				if len(reading) == 0 {
					continue
				}
				statement := program.statementAt(call)
				statement.Text = flatten(rendered(text))
				read := ssaStatement{statement, program.program.Fset.Position(program.callPosition(call)), false}
				for _, walk := range reading {
					walk.found = append(walk.found, read)
				}
			}
		}
		for _, write := range program.driverWrites() {
			if write.reason != "" {
				return program.refusalAt(write.function, instructionPosition(write.instruction), write.reason)
			}
			for _, walk := range walks {
				if reason := reader.driverText(write, walk.relation); reason != "" {
					return program.refusalAt(write.function, instructionPosition(write.instruction), reason)
				}
			}
		}
		if err := program.queryRewriterConversions(); err != nil {
			return err
		}
		// Each table's audit observes only its own relation, so the reads one table's audit makes
		// mark no value for another's: each table's unread uses are those its walk alone lists.
		for _, walk := range walks {
			reader.relations = []*tableRelation{walk.relation}
			walk.unreadUses = append(walk.unreadUses, uses.unread(walk.relation, reader)...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, walk := range walks {
		walk.output.Declarations = slices.Clone(declarations)
		walk.output.Calls = slices.Clone(calls)
	}
	return walks, nil
}

// result is the walk's Result for its table, with its unread uses as an *UnreadUses beside it.
func (w *tableWalk) result() (Result, error) {
	output := w.output
	found := slices.Clone(w.found)
	// Orders count distinct listed source calls, not target-specific SSA copies.
	// A helper call with several texts is one source call and keeps one key.
	slices.SortFunc(found, func(a, b ssaStatement) int {
		if order := strings.Compare(a.statement.Package, b.statement.Package); order != 0 {
			return order
		}
		if order := strings.Compare(a.statement.Function, b.statement.Function); order != 0 {
			return order
		}
		if order := strings.Compare(a.statement.File, b.statement.File); order != 0 {
			return order
		}
		if a.position.Offset != b.position.Offset {
			return a.position.Offset - b.position.Offset
		}
		return strings.Compare(a.statement.Text, b.statement.Text)
	})
	orders := map[string]int{}
	type sourceSite struct {
		function string
		file     string
		offset   int
	}
	var lastSite sourceSite
	for _, result := range found {
		statement := result.statement
		function := statement.Package + " " + statement.Function
		site := sourceSite{function, statement.File, result.position.Offset}
		if site != lastSite {
			orders[function]++
			lastSite = site
		}
		statement.Order = orders[function]
		if result.migration {
			if !slices.Contains(output.Migrations, statement) {
				output.Migrations = append(output.Migrations, statement)
			}
		} else if !slices.Contains(output.Statements, statement) {
			output.Statements = append(output.Statements, statement)
		}
	}
	if len(w.unreadUses) > 0 {
		unread := slices.Clone(w.unreadUses)
		slices.Sort(unread)
		return output, &UnreadUses{Uses: slices.Compact(unread)}
	}
	return output, nil
}

func (p *sourceProgram) sourceOwner(function *ssa.Function, position token.Pos) (pkg, name string) {
	owner := function
	for owner.Parent() != nil {
		owner = owner.Parent()
	}
	if origin := owner.Origin(); origin != nil {
		owner = origin
	}
	pkg = strings.TrimPrefix(functionPackage(owner).Path(), p.module+"/")
	if pkg == p.module {
		pkg = "."
	}
	name = owner.Name()
	if declaration, ok := owner.Syntax().(*ast.FuncDecl); ok {
		name = declaration.Name.Name
		if receiverType := receiver(declaration); receiverType != "" {
			name = receiverType + "." + name
		}
		return pkg, name
	}
	if owner.Name() == "init" {
		for _, source := range p.packages {
			if source.Types != functionPackage(owner) {
				continue
			}
			for _, file := range source.Syntax {
				for _, declaration := range file.Decls {
					if position < declaration.Pos() || position > declaration.End() {
						continue
					}
					if general, ok := declaration.(*ast.GenDecl); ok {
						for _, spec := range general.Specs {
							if value, ok := spec.(*ast.ValueSpec); ok && value.Pos() <= position && position < value.End() {
								var names []string
								for _, name := range value.Names {
									names = append(names, name.Name)
								}
								return pkg, "declaration " + strings.Join(names, ", ")
							}
						}
					}
				}
			}
		}
	}
	return pkg, name
}

func (p *sourceProgram) callPosition(call ssa.CallInstruction) token.Pos {
	if syntax := p.calls[call.Pos()]; syntax != nil {
		return syntax.Pos()
	}
	return call.Pos()
}

func (p *sourceProgram) statementAt(call ssa.CallInstruction) Statement {
	position := p.callPosition(call)
	pkg, name := p.sourceOwner(call.Parent(), position)
	at := p.program.Fset.Position(position)
	return Statement{Package: pkg, Function: name, File: at.Filename, Line: at.Line}
}

func (p *sourceProgram) sendError(call ssa.CallInstruction, reason string) error {
	return p.refusalAt(call.Parent(), p.callPosition(call), reason)
}

// refusalAt refuses the source text at position, in function.
func (p *sourceProgram) refusalAt(function *ssa.Function, position token.Pos, reason string) error {
	pkg, name := p.sourceOwner(function, position)
	at := p.program.Fset.Position(position)
	return fmt.Errorf("%s %s sends at %s:%d %s", pkg, name, at.Filename, at.Line, reason)
}

// instructionPosition is the source position of instruction: its own, a
// store's address's, or else its function's.
func instructionPosition(instruction ssa.Instruction) token.Pos {
	if position := instruction.Pos(); position.IsValid() {
		return position
	}
	if store, ok := instruction.(*ssa.Store); ok && store.Addr.Pos().IsValid() {
		return store.Addr.Pos()
	}
	return instruction.Parent().Pos()
}

// driverText refuses an unread SQL field, a text that reads the table by
// the shared relation rule, or a text that rule refuses. Driver fields can
// reach pgx without a send the walk lists. A write of a TxOptions field,
// which txOptionsValues lists under the write's key, refuses where it holds
// no standard value of that field.
func (r *ssaValueReader) driverText(write driverWrite, relation *tableRelation) string {
	alternatives, err := r.read(write.value, r.root(write.function))
	if err != nil {
		return "a write of the driver field " + write.field + ", whose text pgx can send as SQL, of a text the walk cannot read: " + err.Error()
	}
	standard, closed := txOptionsValues[write.key]
	for _, alternative := range alternatives {
		text, known := alternative.data.string()
		if !known {
			return "a write of the driver field " + write.field + ", whose text pgx can send as SQL, of a text that reads {" + alternative.data.label + "}: " + alternative.data.reason
		}
		if closed {
			if !slices.Contains(standard, text) {
				return fmt.Sprintf("a write of the driver field %s, whose text pgx joins with the other TxOptions fields into one BEGIN, of a text that is none of pgx's standard values %q: %q", write.field, standard, rendered(text))
			}
			continue
		}
		reads, err := relation.readsTable(text)
		if err != nil {
			return "a write of the driver field " + write.field + ", whose text pgx can send as SQL, of " + err.Error()
		}
		if reads {
			return fmt.Sprintf("a write of the driver field %s, whose text pgx can send as SQL, of a text that reads %s: %q", write.field, relation.table, rendered(text))
		}
	}
	return ""
}

// txOptionsValues are the standard values of the three pgx.TxOptions fields
// whose texts pgx v5.13.0 joins into one BEGIN, each field by its key of
// driverTextFields: tx.go's txIsoLevels, txAccessModes and
// txDeferrableModes, an unset field's empty text first. For these values
// TxOptions.beginSQL sends a BEGIN of beginSQLs, which renderBeginSQL built
// from them, each a fixed BEGIN that reads no table. For any other value it
// sends what renderBeginSQL joins from the three texts, where a comment that
// one field opens changes how the next field reads, so no field's text can
// be judged alone.
var txOptionsValues = map[string][]string{
	"github.com/jackc/pgx/v5.TxOptions.IsoLevel":       {"", "serializable", "repeatable read", "read committed", "read uncommitted"},
	"github.com/jackc/pgx/v5.TxOptions.AccessMode":     {"", "read write", "read only"},
	"github.com/jackc/pgx/v5.TxOptions.DeferrableMode": {"", "deferrable", "not deferrable"},
}

func (p *sourceProgram) methodDeclarations() []Declaration {
	var declarations []Declaration
	for _, pkg := range p.packages {
		for _, file := range pkg.Syntax {
			for _, declaration := range file.Decls {
				method, ok := declaration.(*ast.FuncDecl)
				if !ok || method.Recv == nil {
					continue
				}
				receiverType := receiver(method)
				directory, err := filepath.Rel(p.root, filepath.Dir(p.program.Fset.Position(method.Pos()).Filename))
				if err == nil {
					declarations = append(declarations, Declaration{filepath.ToSlash(directory), receiverType, method.Name.Name})
				}
			}
		}
	}
	return declarations
}

func (p *sourceProgram) namedCalls(methods []string) []Call {
	var calls []Call
	if len(methods) == 0 {
		return nil
	}
	for _, function := range p.functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instrs {
				call, ok := instruction.(ssa.CallInstruction)
				if !ok || p.calls[call.Pos()] == nil {
					continue
				}
				var method *types.Func
				if call.Common().IsInvoke() {
					method = call.Common().Method
				} else if function := call.Common().StaticCallee(); function != nil {
					method, _ = function.Object().(*types.Func)
				}
				if method == nil || method.Type().(*types.Signature).Recv() == nil || !slices.Contains(methods, method.Name()) {
					continue
				}
				statement := p.statementAt(call)
				calls = append(calls, Call{statement.Package, statement.Function, method.Name(), statement.File, statement.Line})
			}
		}
	}
	return calls
}

func (r *ssaValueReader) findDirectives() {
	byName := map[string]*types.Var{}
	for _, pkg := range r.program.packages {
		for _, name := range pkg.Types.Scope().Names() {
			if variable, ok := pkg.Types.Scope().Lookup(name).(*types.Var); ok {
				byName[pkg.PkgPath+"."+name] = variable
			}
		}
	}
	for _, pkg := range r.program.packages {
		for _, file := range pkg.Syntax {
			for _, declaration := range file.Decls {
				general, ok := declaration.(*ast.GenDecl)
				if !ok || general.Tok != token.VAR {
					continue
				}
				for _, spec := range general.Specs {
					value := spec.(*ast.ValueSpec)
					for _, group := range []*ast.CommentGroup{general.Doc, value.Doc, value.Comment} {
						if group == nil {
							continue
						}
						for _, comment := range group.List {
							if strings.HasPrefix(comment.Text, "//go:") {
								for _, name := range value.Names {
									if variable := byName[pkg.PkgPath+"."+name.Name]; variable != nil {
										r.directives[variable] = "a package variable with " + comment.Text
									}
								}
							}
						}
					}
				}
			}
			for _, group := range file.Comments {
				for _, comment := range group.List {
					words := strings.Fields(comment.Text)
					if len(words) < 2 || words[0] != "//go:linkname" {
						continue
					}
					for i, name := range words[1:] {
						if i == 0 {
							name = pkg.PkgPath + "." + name
						}
						if variable := byName[name]; variable != nil {
							r.directives[variable] = "a package variable named by " + comment.Text
						}
					}
				}
			}
		}
	}
}

func (r *ssaValueReader) migration(value ssa.Value, open map[ssa.Value]bool) (string, bool) {
	if open[value] {
		return "", false
	}
	open[value] = true
	defer delete(open, value)
	var object ssa.Value
	var field int
	switch value := value.(type) {
	case *ssa.Field:
		object, field = value.X, value.Field
	case *ssa.UnOp:
		address, ok := value.X.(*ssa.FieldAddr)
		if value.Op != token.MUL || !ok {
			return "", false
		}
		object, field = address.X, address.Field
	default:
		return "", false
	}
	typ := object.Type()
	if pointer, ok := typ.Underlying().(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	named, ok := typ.(*types.Named)
	if !ok || named.Obj().Name() != migrationType || named.Obj().Pkg().Path() != r.program.module+"/"+migrationPackage {
		return "", false
	}
	structure, ok := named.Underlying().(*types.Struct)
	if !ok || field >= structure.NumFields() || structure.Field(field).Name() != migrationField || !isSQLString(structure.Field(field).Type()) {
		return "", false
	}
	return r.migrationParameter(object, open)
}

// migrationParameter names the migrations.Migration parameter that value,
// the object of a send's SQL field, holds unchanged, where every value that
// reaches that parameter is an element of the embedded list (embeddedMigration).
// value is the parameter, a load of the memory that holds it, or that memory:
// a local variable whose one store gives it the parameter and whose other
// uses, closures' included, only read it (storedOnce), or the capture of such
// a variable by the one closure that makes its function.
func (r *ssaValueReader) migrationParameter(value ssa.Value, open map[ssa.Value]bool) (string, bool) {
	if open[value] {
		return "", false
	}
	open[value] = true
	defer delete(open, value)
	switch value := value.(type) {
	case *ssa.Parameter:
		named, ok := types.Unalias(value.Type()).(*types.Named)
		if ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == r.program.module+"/"+migrationPackage && named.Obj().Name() == migrationType &&
			r.embeddedMigration(value, map[ssa.Value]bool{}) {
			return value.Name(), true
		}
	case *ssa.UnOp:
		if value.Op == token.MUL {
			return r.migrationParameter(value.X, open)
		}
	case *ssa.Alloc:
		if initial := r.program.storedOnce(value); initial != nil {
			return r.migrationParameter(initial, open)
		}
	case *ssa.FreeVar:
		index := slices.Index(value.Parent().FreeVars, value)
		closures := r.program.flow.closures[value.Parent()]
		if len(closures) == 1 {
			return r.migrationParameter(closures[0].Bindings[index], open)
		}
	}
	return "", false
}

// embeddedMigration says whether every value that reaches value, a
// migrations.Migration, is an element of the embedded migration list: the
// list a static call of migrations.All gives (embeddedMigrationList), traced
// back through the static callers of parameters, through phis and through the
// loads of a local variable whose one store gives it such a value and whose
// other uses only read it (storedOnce), a loop's variable for one.
func (r *ssaValueReader) embeddedMigration(value ssa.Value, open map[ssa.Value]bool) bool {
	if open[value] {
		return true
	}
	open[value] = true
	switch value := value.(type) {
	case *ssa.Parameter:
		function := value.Parent()
		callers, reason := r.program.staticCallers(function)
		if reason != "" {
			return false
		}
		index := slices.Index(function.Params, value)
		for _, caller := range callers {
			if !r.embeddedMigration(sourceCallArgument(caller, function, index), open) {
				return false
			}
		}
		return true
	case *ssa.Phi:
		for _, edge := range value.Edges {
			if !r.embeddedMigration(edge, open) {
				return false
			}
		}
		return true
	case *ssa.UnOp:
		if value.Op != token.MUL {
			return false
		}
		switch address := value.X.(type) {
		case *ssa.IndexAddr:
			return r.embeddedMigrationList(address.X, open)
		case *ssa.Alloc:
			stored := r.program.storedOnce(address)
			return stored != nil && r.embeddedMigration(stored, open)
		}
	}
	return false
}

// embeddedMigrationList says whether value, a slice of migrations, is the
// result of a static call of migrations.All that no input code can write
// (writingListUse), a part of it, or a parameter every static caller gives
// such a list.
func (r *ssaValueReader) embeddedMigrationList(value ssa.Value, open map[ssa.Value]bool) bool {
	if open[value] {
		return true
	}
	open[value] = true
	switch value := value.(type) {
	case *ssa.Extract:
		call, ok := value.Tuple.(*ssa.Call)
		if !ok || value.Index != 0 {
			return false
		}
		all := call.Call.StaticCallee()
		if all == nil || all.Parent() != nil || all.Signature.Recv() != nil || all.Name() != "All" {
			return false
		}
		pkg := functionPackage(all)
		return pkg != nil && pkg.Path() == r.program.module+"/"+migrationPackage && r.program.writingListUse(value, map[ssa.Value]bool{}) == nil
	case *ssa.Slice:
		return r.embeddedMigrationList(value.X, open)
	case *ssa.Parameter:
		function := value.Parent()
		callers, reason := r.program.staticCallers(function)
		if reason != "" {
			return false
		}
		index := slices.Index(function.Params, value)
		for _, caller := range callers {
			if !r.embeddedMigrationList(sourceCallArgument(caller, function, index), open) {
				return false
			}
		}
		return true
	}
	return false
}

// writingListUse is a use of the slice value that can write its elements or
// lets code the walk does not follow hold it, or nil where every use reads
// it: an element read, len and cap, slicing, phis, conversions, and the
// parameters of the static input calls it is given.
func (p *sourceProgram) writingListUse(value ssa.Value, seen map[ssa.Value]bool) ssa.Instruction {
	if seen[value] {
		return nil
	}
	seen[value] = true
	for _, use := range p.references(value) {
		switch use := use.(type) {
		case *ssa.DebugRef:
			continue
		case *ssa.IndexAddr:
			if writing := p.writingUse(use, map[ssa.Value]bool{}); writing != nil {
				return writing
			}
			continue
		case *ssa.Slice, *ssa.Phi, *ssa.ChangeType:
			if writing := p.writingListUse(use.(ssa.Value), seen); writing != nil {
				return writing
			}
			continue
		case ssa.CallInstruction:
			common := use.Common()
			if builtin, ok := common.Value.(*ssa.Builtin); ok && (builtin.Name() == "len" || builtin.Name() == "cap") {
				continue
			}
			callee := common.StaticCallee()
			if callee == nil || len(callee.Blocks) == 0 || !p.flow.input[functionPackage(callee)] {
				return use
			}
			for i, argument := range common.Args {
				if argument != value {
					continue
				}
				if i >= len(callee.Params) {
					return use
				}
				if writing := p.writingListUse(callee.Params[i], seen); writing != nil {
					return writing
				}
			}
			continue
		}
		return use
	}
	return nil
}
