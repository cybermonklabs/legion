package claimwalk

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"

	"golang.org/x/tools/go/ssa"
)

func mergeSSAOrigins(a, b []ssa.Value) []ssa.Value {
	if len(b) == 0 {
		return a
	}
	out := slices.Clone(a)
	for _, value := range b {
		if !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	return out
}

func dataOriginsSSA(data ssaData) []ssa.Value {
	origins := data.origins
	for _, element := range data.elements {
		origins = mergeSSAOrigins(origins, dataOriginsSSA(element))
	}
	return origins
}

// SSA constants intentionally have no source position. These associations use
// instruction/debug positions and go/types values, not a second value reader.
// In particular, equal literals at different source uses remain different uses.
type ssaSourceUses struct {
	program     *sourceProgram
	types       map[ast.Expr]types.TypeAndValue
	objects     map[*ast.Ident]types.Object
	definitions map[types.Object]ast.Expr
	parents     map[ast.Node]ast.Node
	nodes       map[token.Pos]ast.Node
	assigned    map[token.Pos]ast.Expr
	origins     map[ssa.Value][]ast.Expr
	read        map[ast.Expr]bool
	calls       map[ssa.CallInstruction]bool
}

func newSSASourceUses(program *sourceProgram) *ssaSourceUses {
	u := &ssaSourceUses{
		program: program, types: map[ast.Expr]types.TypeAndValue{}, objects: map[*ast.Ident]types.Object{},
		definitions: map[types.Object]ast.Expr{}, parents: map[ast.Node]ast.Node{}, nodes: map[token.Pos]ast.Node{},
		assigned: map[token.Pos]ast.Expr{}, origins: map[ssa.Value][]ast.Expr{}, read: map[ast.Expr]bool{}, calls: map[ssa.CallInstruction]bool{},
	}
	for _, pkg := range program.packages {
		for expression, value := range pkg.TypesInfo.Types {
			u.types[expression] = value
		}
		for identifier, object := range pkg.TypesInfo.Uses {
			u.objects[identifier] = object
		}
		for identifier, object := range pkg.TypesInfo.Defs {
			u.objects[identifier] = object
		}
		for _, file := range pkg.Syntax {
			var stack []ast.Node
			ast.Inspect(file, func(node ast.Node) bool {
				if node == nil {
					stack = stack[:len(stack)-1]
					return false
				}
				if len(stack) > 0 {
					u.parents[node] = stack[len(stack)-1]
				}
				stack = append(stack, node)
				u.nodes[node.Pos()] = node
				switch node := node.(type) {
				case *ast.BinaryExpr:
					u.nodes[node.OpPos] = node
				case *ast.KeyValueExpr:
					u.assigned[node.Colon] = node.Value
					u.nodes[node.Colon] = node
				case *ast.ValueSpec:
					if len(node.Names) == len(node.Values) {
						for i, name := range node.Names {
							u.assigned[name.Pos()] = node.Values[i]
							if object, ok := pkg.TypesInfo.Defs[name].(*types.Const); ok {
								u.definitions[object] = node.Values[i]
							}
						}
					}
				case *ast.AssignStmt:
					if len(node.Lhs) == len(node.Rhs) {
						for i, left := range node.Lhs {
							// SSA stores a field at its selector and an
							// element at its bracket.
							u.assigned[left.Pos()] = node.Rhs[i]
							switch left := ast.Unparen(left).(type) {
							case *ast.SelectorExpr:
								u.assigned[left.Sel.Pos()] = node.Rhs[i]
							case *ast.IndexExpr:
								u.assigned[left.Lbrack] = node.Rhs[i]
							}
						}
					}
				}
				return true
			})
		}
	}
	returned := map[*ast.ReturnStmt]int{}
	for _, function := range program.functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instrs {
				switch instruction := instruction.(type) {
				case *ssa.DebugRef:
					u.associate(instruction.X, instruction.Expr)
					if expression := u.assigned[instruction.Expr.Pos()]; expression != nil {
						u.associate(instruction.X, expression)
					}
				case *ssa.BinOp:
					if expression, ok := u.nodes[instruction.Pos()].(*ast.BinaryExpr); ok {
						u.associate(instruction.X, expression.X)
						u.associate(instruction.Y, expression.Y)
					}
				case *ssa.Store:
					expression := u.assigned[instruction.Pos()]
					if expression == nil {
						switch node := u.nodes[instruction.Pos()].(type) {
						case ast.Expr:
							expression = node
						case *ast.ReturnStmt:
							// A result variable a defer can read takes each
							// returned value in a store, in result order.
							if index := returned[node]; index < len(node.Results) {
								expression = node.Results[index]
							}
							returned[node]++
						}
					}
					u.associate(instruction.Val, expression)
				case *ssa.MapUpdate:
					if source, ok := u.nodes[instruction.Pos()].(*ast.KeyValueExpr); ok {
						u.associate(instruction.Key, source.Key)
						u.associate(instruction.Value, source.Value)
					} else {
						u.associate(instruction.Value, u.assigned[instruction.Pos()])
					}
				case *ssa.Return:
					if source, ok := u.nodes[instruction.Pos()].(*ast.ReturnStmt); ok && len(source.Results) == len(instruction.Results) {
						for i, result := range instruction.Results {
							u.associate(result, source.Results[i])
						}
					}
				case ssa.CallInstruction:
					source := program.calls[instruction.Pos()]
					if source == nil {
						continue
					}
					for i, argument := range instruction.Common().Args {
						if expression := u.callArgument(instruction, source, i); expression != nil {
							u.associate(argument, expression)
						}
					}
					u.associateVariadic(instruction, source)
				}
			}
		}
	}
	return u
}

func (u *ssaSourceUses) callArgument(call ssa.CallInstruction, source *ast.CallExpr, index int) ast.Expr {
	index -= u.receiverOffset(call, source)
	if index < 0 || index >= len(source.Args) {
		return nil
	}
	return source.Args[index]
}

// receiverOffset is how many of the call's SSA arguments, its receiver, the
// source call writes before its parentheses.
func (u *ssaSourceUses) receiverOffset(call ssa.CallInstruction, source *ast.CallExpr) int {
	callee := call.Common().StaticCallee()
	if callee == nil || callee.Signature.Recv() == nil {
		return 0
	}
	if selector, ok := ast.Unparen(source.Fun).(*ast.SelectorExpr); ok {
		for _, pkg := range u.program.packages {
			if selection := pkg.TypesInfo.Selections[selector]; selection != nil && selection.Kind() == types.MethodExpr {
				return 0
			}
		}
	}
	return 1
}

// associateVariadic pairs each element of an implicit variadic slice with the
// source argument it is built from. SSA stores those elements with no
// position of their own.
func (u *ssaSourceUses) associateVariadic(call ssa.CallInstruction, source *ast.CallExpr) {
	common := call.Common()
	if !common.Signature().Variadic() || source.Ellipsis.IsValid() || len(common.Args) == 0 {
		return
	}
	last := len(common.Args) - 1
	slice, ok := common.Args[last].(*ssa.Slice)
	if !ok {
		return
	}
	array, ok := slice.X.(*ssa.Alloc)
	if !ok || array.Referrers() == nil {
		return
	}
	first := last - u.receiverOffset(call, source)
	for _, reference := range *array.Referrers() {
		element, ok := reference.(*ssa.IndexAddr)
		if !ok || element.Referrers() == nil {
			continue
		}
		index, ok := element.Index.(*ssa.Const)
		if !ok || index.Value == nil {
			continue
		}
		position, exact := constant.Int64Val(index.Value)
		if !exact || position < 0 || first+int(position) >= len(source.Args) {
			continue
		}
		for _, use := range *element.Referrers() {
			if store, ok := use.(*ssa.Store); ok && store.Addr == element {
				u.associate(store.Val, source.Args[first+int(position)])
			}
		}
	}
}

// consumePassed counts each argument an alternative flowed through as read.
// It marks the argument expression alone: constants inside it are uses of
// their own, which the alternative's origins mark where they reach the text.
func (u *ssaSourceUses) consumePassed(passed []ssaPassedArgument) {
	for _, argument := range passed {
		source := u.program.calls[argument.call.Pos()]
		if source == nil {
			continue
		}
		if expression := u.callArgument(argument.call, source, argument.index); expression != nil {
			u.read[expression] = true
		}
	}
}

// associate links a string constant to a source expression of the same
// constant value. Interface and defined-type conversions keep the constant.
func (u *ssaSourceUses) associate(value ssa.Value, expression ast.Expr) {
	for converted := true; converted; {
		switch wrapper := value.(type) {
		case *ssa.MakeInterface:
			value = wrapper.X
		case *ssa.ChangeType:
			value = wrapper.X
		default:
			converted = false
		}
	}
	literal, ok := value.(*ssa.Const)
	if !ok || expression == nil || literal.Value == nil || literal.Value.Kind() != constant.String {
		return
	}
	if typed := u.types[expression]; typed.Value != nil && typed.Value.Kind() == constant.String && constant.StringVal(typed.Value) == constant.StringVal(literal.Value) {
		if !slices.Contains(u.origins[literal], expression) {
			u.origins[literal] = append(u.origins[literal], expression)
		}
	}
}

func (u *ssaSourceUses) mark(expression ast.Expr) {
	if expression == nil || u.read[expression] {
		return
	}
	ast.Inspect(expression, func(node ast.Node) bool {
		if expression, ok := node.(ast.Expr); ok {
			u.read[expression] = true
		}
		if identifier, ok := node.(*ast.Ident); ok {
			if object, ok := u.objects[identifier].(*types.Const); ok {
				u.mark(u.definitions[object])
			}
		}
		return true
	})
}

func (u *ssaSourceUses) consume(data ssaData) {
	for _, origin := range dataOriginsSSA(data) {
		for _, expression := range u.origins[origin] {
			u.mark(expression)
		}
		if call, ok := origin.(*ssa.Call); ok {
			u.calls[call] = true
		}
	}
}

func (u *ssaSourceUses) describe(expression ast.Expr) string {
	position := u.program.program.Fset.Position(expression.Pos())
	pkg, name := "", ""
	for _, function := range u.program.functions {
		if syntax := function.Syntax(); syntax != nil && syntax.Pos() <= expression.Pos() && expression.End() <= syntax.End() {
			pkg, name = u.program.sourceOwner(function, expression.Pos())
			break
		}
	}
	if pkg == "" {
		directory, _ := filepath.Rel(u.program.root, filepath.Dir(position.Filename))
		pkg, name = filepath.ToSlash(directory), "declaration"
	}
	label := "constant table text"
	if identifier, ok := expression.(*ast.Ident); ok {
		label = identifier.Name
	}
	return fmt.Sprintf("%s %s %s:%d: %s", pkg, name, position.Filename, position.Line, label)
}

// unread lists the source uses of table text that reached no listed
// statement: each string constant expression that names the table as a
// relation (tableRelation.namesRelationInConstant) and no listed text reads,
// the arguments of unconsumed calls the reader read such a text for, and the
// unconsumed calls of input functions whose result can be such a text.
func (u *ssaSourceUses) unread(relation *tableRelation, reader *ssaValueReader) []string {
	unread := map[ast.Expr]bool{}
	for expression, value := range u.types {
		if value.Value == nil || value.Value.Kind() != constant.String || u.read[expression] || !relation.namesRelationInConstant(constant.StringVal(value.Value)) {
			continue
		}
		covered := false
		for parent := u.parents[expression]; parent != nil; parent = u.parents[parent] {
			outer, ok := parent.(ast.Expr)
			if !ok {
				break
			}
			if value := u.types[outer].Value; value != nil && value.Kind() == constant.String && !u.read[outer] && relation.namesRelationInConstant(constant.StringVal(value)) {
				covered = true
				break
			}
		}
		if !covered {
			unread[expression] = true
		}
	}
	for _, function := range u.program.functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instrs {
				call, ok := instruction.(ssa.CallInstruction)
				if !ok || u.calls[call] {
					continue
				}
				source := u.program.calls[call.Pos()]
				if source == nil {
					continue
				}
				for i, argument := range call.Common().Args {
					if !isStringTypeSSA(argument.Type()) {
						continue
					}
					expression := u.callArgument(call, source, i)
					if expression != nil && !u.read[expression] && u.types[expression].Value == nil && reader.observed[relation][argument] {
						unread[expression] = true
					}
				}
				callee := call.Common().StaticCallee()
				if callee == nil || !u.program.flow.input[functionPackage(callee)] {
					continue
				}
				if value, ok := call.(*ssa.Call); ok && isStringTypeSSA(value.Type()) && u.mayNameRelation(value, relation, map[ssa.Value]bool{}) {
					values, err := reader.read(value, reader.root(function))
					if err == nil && slices.ContainsFunc(values, func(value ssaAlternative) bool {
						text, known := value.data.string()
						return known && relation.namesRelation(text)
					}) {
						unread[source] = true
					}
				}
			}
		}
	}
	var uses []string
	for expression := range unread {
		uses = append(uses, u.describe(expression))
	}
	slices.Sort(uses)
	return slices.Compact(uses)
}

// This is only a conservative prefilter for the unused-call audit. The value
// reader still decides the text. It avoids evaluating unrelated command-line,
// logging and configuration arguments throughout the input.
func (u *ssaSourceUses) mayNameRelation(value ssa.Value, relation *tableRelation, seen map[ssa.Value]bool) bool {
	if value == nil || seen[value] {
		return false
	}
	seen[value] = true
	if literal, ok := value.(*ssa.Const); ok {
		return literal.Value != nil && literal.Value.Kind() == constant.String && relation.namesRelation(constant.StringVal(literal.Value))
	}
	switch value := value.(type) {
	case *ssa.Parameter:
		// Argument uses are audited at their call sites. Pulling every
		// unrelated caller into a result probe loses that call's bindings.
		return false
	case *ssa.FreeVar:
		index := slices.Index(value.Parent().FreeVars, value)
		for _, closure := range u.program.flow.closures[value.Parent()] {
			if u.mayNameRelation(closure.Bindings[index], relation, seen) {
				return true
			}
		}
	case *ssa.Call:
		if function := value.Call.StaticCallee(); function != nil && u.program.flow.input[functionPackage(function)] {
			for _, block := range function.Blocks {
				for _, instruction := range block.Instrs {
					if returned, ok := instruction.(*ssa.Return); ok {
						for _, result := range returned.Results {
							if u.mayNameRelation(result, relation, seen) {
								return true
							}
						}
					}
				}
			}
		}
		return false
	}
	for _, reference := range u.program.references(value) {
		switch reference := reference.(type) {
		case *ssa.Store:
			if reference.Addr == value && u.mayNameRelation(reference.Val, relation, seen) {
				return true
			}
		case *ssa.FieldAddr, *ssa.IndexAddr:
			if u.mayNameRelation(reference.(ssa.Value), relation, seen) {
				return true
			}
		}
	}
	if instruction, ok := value.(ssa.Instruction); ok {
		for _, operand := range instruction.Operands(nil) {
			if operand != nil && u.mayNameRelation(*operand, relation, seen) {
				return true
			}
		}
	}
	return false
}
