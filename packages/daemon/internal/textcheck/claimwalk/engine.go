package claimwalk

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"regexp"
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
	relation := regexp.MustCompile(`(?is)(?:\bfrom|\bjoin|\busing|\bupdate|\binto|,)\s+` + regexp.QuoteMeta(table) + `\b`)
	var output Result
	var found []ssaStatement
	var unreadUses []string
	err := eachSourceTarget(root, func(program *sourceProgram) error {
		reader := newSSAValueReader(program)
		reader.relation = relation
		reader.findDirectives()
		uses := newSSASourceUses(program)
		for _, declaration := range program.methodDeclarations() {
			if !slices.Contains(output.Declarations, declaration) {
				output.Declarations = append(output.Declarations, declaration)
			}
		}
		for _, call := range program.namedCalls(methods) {
			if !slices.Contains(output.Calls, call) {
				output.Calls = append(output.Calls, call)
			}
		}
		for _, send := range program.sends() {
			if send.reason != "" {
				return program.sendError(send.call, send.reason)
			}
			if name, ok := reader.migration(send.argument, map[ssa.Value]bool{}); ok {
				statement := program.statementAt(send.call)
				statement.Text = "{" + name + ".SQL}"
				found = append(found, ssaStatement{statement, program.program.Fset.Position(send.syntax.Pos()), true})
				continue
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
					found = append(found, ssaStatement{statement, program.program.Fset.Position(program.callPosition(call)), true})
					continue
				}
				text, known := alternative.data.string()
				if !known {
					return program.sendError(call, "a text that reads {"+alternative.data.label+"}: "+alternative.data.reason)
				}
				if !relation.MatchString(text) {
					continue
				}
				uses.calls[send.call] = true
				uses.calls[call] = true
				uses.consume(alternative.data)
				uses.consumePassed(alternative.passed)
				statement := program.statementAt(call)
				statement.Text = flatten(text)
				position := program.callPosition(call)
				found = append(found, ssaStatement{statement, program.program.Fset.Position(position), false})
			}
		}
		unreadUses = append(unreadUses, uses.unread(relation, reader)...)
		return nil
	})
	if err != nil {
		return Result{}, err
	}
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
	if len(unreadUses) > 0 {
		slices.Sort(unreadUses)
		return output, &UnreadUses{Uses: slices.Compact(unreadUses)}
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
		if receiverType, _ := receiver(declaration); receiverType != "" {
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
	statement := p.statementAt(call)
	return fmt.Errorf("%s %s sends at %s:%d %s", statement.Package, statement.Function, statement.File, statement.Line, reason)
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
				receiverType, _ := receiver(method)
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

func (r *ssaValueReader) migrationParameter(value ssa.Value, open map[ssa.Value]bool) (string, bool) {
	if open[value] {
		return "", false
	}
	open[value] = true
	defer delete(open, value)
	switch value := value.(type) {
	case *ssa.Parameter:
		named, ok := types.Unalias(value.Type()).(*types.Named)
		if ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == r.program.module+"/"+migrationPackage && named.Obj().Name() == migrationType {
			return value.Name(), true
		}
	case *ssa.UnOp:
		if value.Op == token.MUL {
			return r.migrationParameter(value.X, open)
		}
	case *ssa.Alloc:
		var initial ssa.Value
		for _, reference := range r.program.references(value) {
			switch reference := reference.(type) {
			case *ssa.Store:
				if reference.Addr != value || initial != nil {
					return "", false
				}
				initial = reference.Val
			case *ssa.FieldAddr:
				typ := value.Type().Underlying().(*types.Pointer).Elem().Underlying().(*types.Struct)
				if typ.Field(reference.Field).Name() == migrationField && !r.readOnlyAddress(reference, map[ssa.Value]bool{}) {
					return "", false
				}
			case *ssa.UnOp, *ssa.DebugRef:
			case *ssa.MakeClosure:
				for i, binding := range reference.Bindings {
					if binding == value && !r.readOnlyAddress(reference.Fn.(*ssa.Function).FreeVars[i], map[ssa.Value]bool{}) {
						return "", false
					}
				}
			default:
				return "", false
			}
		}
		if initial != nil {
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
