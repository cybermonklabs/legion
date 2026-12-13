package claimwalk

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ast/astutil"
	"golang.org/x/tools/go/ssa"
)

// sourceFile is an input file's syntax with its package's type information.
type sourceFile struct {
	syntax *ast.File
	info   *types.Info
}

// unorderedRead is why the walk leaves the value of load unread, or "" where
// the evaluation order rule of the package documentation does not apply. Go
// leaves unspecified whether an operand reads a variable before or after a
// call in the same expression or statement; where that call can write the
// variable, the walk takes neither order.
func (p *sourceProgram) unorderedRead(load *ssa.UnOp) string {
	if reason, done := p.unordered[load]; done {
		return reason
	}
	reason := p.orderRefusal(load)
	p.unordered[load] = reason
	return reason
}

func (p *sourceProgram) orderRefusal(load *ssa.UnOp) string {
	writer := p.callWriter(load.X, map[ssa.Value]bool{})
	if writer == "" {
		return ""
	}
	position := load.Pos()
	if !position.IsValid() {
		if orderedImplicitLoad(load) {
			return ""
		}
		if position = implicitLoadPosition(load); !position.IsValid() {
			return "a read with no source position of memory " + writer +
				": the walk cannot find the calls of its expression, and Go leaves unspecified whether they run before the read"
		}
	}
	unit, kind, info := p.evaluationUnit(position)
	if unit == nil {
		return fmt.Sprintf("a read at %s of memory %s, outside any statement the walk finds: it cannot find the calls Go may run before the read", p.line(position), writer)
	}
	call := siblingCall(unit, position, info)
	if call == nil {
		return ""
	}
	return fmt.Sprintf("a read at %s of memory %s, and the call %s() at %s in the same %s: Go leaves unspecified which of the two runs first",
		p.line(position), writer, types.ExprString(call.Fun), p.line(call.Pos()), kind)
}

// callWriter describes code that can write the memory at address while an
// expression that reads it runs, or is "" where no call can. A local
// allocation can be written by a call where a closure that writes it captures
// it or where its address escapes; a closure capture as each binding of it
// is; a package variable where code outside its package initializer stores
// it or uses its address other than by a load; a field or element address
// as the address it is taken from, and a slice element as the variable the
// slice is loaded from. Any other address, a pointer parameter or a call
// result among them, can be written by any call.
func (p *sourceProgram) callWriter(address ssa.Value, seen map[ssa.Value]bool) string {
	if seen[address] {
		return ""
	}
	seen[address] = true
	switch address := address.(type) {
	case *ssa.Alloc:
		if use := p.escapingUse(address, map[ssa.Value]bool{}); use != nil {
			if use.Parent() != address.Parent() {
				return fmt.Sprintf("that %s can write at %s", use.Parent(), p.at(use))
			}
			return fmt.Sprintf("whose address escapes at %s, where a call can write it", p.at(use))
		}
		return ""
	case *ssa.FreeVar:
		index := slices.Index(address.Parent().FreeVars, address)
		closures := p.flow.closures[address.Parent()]
		if len(closures) == 0 {
			return fmt.Sprintf("that %s captures from a closure the walk does not find", address.Parent())
		}
		for _, closure := range closures {
			switch binding := closure.Bindings[index].(type) {
			case *ssa.Alloc, *ssa.FreeVar:
				if writer := p.callWriter(binding, seen); writer != "" {
					return writer
				}
			default:
				return fmt.Sprintf("that the closure at %s binds to %s, which the walk does not trace to a variable, so any call can write it", p.at(closure), unknownSSAData(binding, "").label)
			}
		}
		return ""
	case *ssa.Global:
		return p.globalWriter(address)
	case *ssa.FieldAddr:
		if addressRootSSA(address.X) {
			return p.callWriter(address.X, seen)
		}
	case *ssa.IndexAddr:
		if addressRootSSA(address.X) {
			return p.callWriter(address.X, seen)
		}
		if load, ok := address.X.(*ssa.UnOp); ok && load.Op == token.MUL && addressRootSSA(load.X) {
			if _, slice := load.Type().Underlying().(*types.Slice); slice {
				return p.callWriter(load.X, seen)
			}
		}
	}
	return fmt.Sprintf("behind %s, which the walk does not trace to a variable, so any call can write it", unknownSSAData(address, "").label)
}

// addressRootSSA is whether value is the address of a variable, or of a
// field or element of one, whose writers callWriter can list.
func addressRootSSA(value ssa.Value) bool {
	switch value.(type) {
	case *ssa.Alloc, *ssa.FreeVar, *ssa.Global, *ssa.FieldAddr, *ssa.IndexAddr:
		return true
	}
	return false
}

// escapingUse is a use of the memory at address, a local allocation or an
// address taken from it, through which code other than its own function's
// loads and stores can write it: a closure binding whose closure does not
// only load it, or any use other than a load, a store to it, a debug
// reference, len or cap of a slice of it, and a field, element or slice
// address of it whose own uses follow the same rule.
func (p *sourceProgram) escapingUse(address ssa.Value, seen map[ssa.Value]bool) ssa.Instruction {
	if seen[address] {
		return nil
	}
	seen[address] = true
	for _, reference := range p.references(address) {
		switch reference := reference.(type) {
		case *ssa.UnOp:
			if reference.Op == token.MUL {
				continue
			}
		case *ssa.Store:
			if reference.Addr == address && reference.Val != address {
				continue
			}
		case *ssa.DebugRef:
			continue
		case *ssa.FieldAddr, *ssa.IndexAddr, *ssa.Slice:
			if use := p.escapingUse(reference.(ssa.Value), seen); use != nil {
				return use
			}
			continue
		case *ssa.MakeClosure:
			for i, binding := range reference.Bindings {
				if binding != address {
					continue
				}
				if use := p.writingUse(reference.Fn.(*ssa.Function).FreeVars[i], map[ssa.Value]bool{}); use != nil {
					return use
				}
			}
			continue
		case *ssa.Call:
			if builtin, ok := reference.Call.Value.(*ssa.Builtin); ok && (builtin.Name() == "len" || builtin.Name() == "cap") {
				continue
			}
		}
		return reference
	}
	return nil
}

// globalWriter describes code that can write a package variable after its
// package initializer ran, or is "" where none can.
func (p *sourceProgram) globalWriter(global *ssa.Global) string {
	if !p.flow.input[global.Pkg.Pkg] {
		return fmt.Sprintf("of %s, a package variable outside the input, which its own package can write", global)
	}
	initializer := global.Pkg.Func("init")
	for _, reference := range p.references(global) {
		switch reference := reference.(type) {
		case *ssa.Store:
			if reference.Addr == global && reference.Val != global {
				if reference.Parent() == initializer {
					continue
				}
				return fmt.Sprintf("that %s writes at %s, outside its package initializer", reference.Parent(), p.at(reference))
			}
		case *ssa.UnOp:
			if reference.Op == token.MUL {
				continue
			}
		case *ssa.DebugRef:
			continue
		}
		return fmt.Sprintf("whose address %s uses at %s, where a call can write it", reference.Parent(), p.at(reference))
	}
	return ""
}

// orderedImplicitLoad is whether load, which go/ssa emits with no source
// position, is no operand of an expression: it runs in the body of a
// synthetic wrapper, which runs when its call does; it reads a range element
// or copies a per-iteration loop variable, which the loop does as an
// assignment of its own; or it reloads the named results of a return after
// the deferred calls ran, the values Go returns.
func orderedImplicitLoad(load *ssa.UnOp) bool {
	if function := load.Parent(); function.Synthetic != "" && function.Syntax() == nil {
		return true
	}
	switch load.X.(type) {
	case *ssa.IndexAddr, *ssa.Phi:
		return true
	}
	references := load.Referrers()
	if references == nil || len(*references) == 0 {
		return false
	}
	for _, reference := range *references {
		if _, ok := reference.(*ssa.Return); !ok {
			return false
		}
	}
	return true
}

// implicitLoadPosition places a load go/ssa emits with no source position
// of its own, such as the implicit dereference of a pointer receiver or of an
// embedded pointer field, at the first use of its value that has one: the
// call or selection of the expression the load belongs to.
func implicitLoadPosition(load *ssa.UnOp) token.Pos {
	if references := load.Referrers(); references != nil {
		for _, reference := range *references {
			if _, debug := reference.(*ssa.DebugRef); !debug && reference.Pos().IsValid() {
				return reference.Pos()
			}
		}
	}
	return token.NoPos
}

// evaluationUnit is the syntax whose operands Go evaluates together with a
// read at position, and what it is: the whole statement for an assignment,
// expression, return, increment, send, go, defer or declaration statement;
// the condition, tag or range expression of a statement header; one
// expression of a case list; and a package-level variable specification,
// which the package initializer evaluates. The walk never looks past the
// function literal that holds the read.
func (p *sourceProgram) evaluationUnit(position token.Pos) (ast.Node, string, *types.Info) {
	file, ok := p.files[p.program.Fset.File(position)]
	if !ok {
		return nil, "", nil
	}
	path, _ := astutil.PathEnclosingInterval(file.syntax, position, position)
	for i, node := range path {
		var inner ast.Node
		if i > 0 {
			inner = path[i-1]
		}
		switch node := node.(type) {
		case *ast.FuncLit, *ast.FuncDecl:
			return nil, "", nil
		case *ast.AssignStmt, *ast.ExprStmt, *ast.ReturnStmt, *ast.IncDecStmt, *ast.SendStmt, *ast.GoStmt, *ast.DeferStmt, *ast.DeclStmt:
			return node, "statement", file.info
		case *ast.IfStmt:
			if inner == node.Cond {
				return node.Cond, "condition", file.info
			}
		case *ast.ForStmt:
			if inner == node.Cond {
				return node.Cond, "condition", file.info
			}
		case *ast.SwitchStmt:
			if inner == node.Tag {
				return node.Tag, "switch tag", file.info
			}
		case *ast.RangeStmt:
			if inner == node.X || inner == node.Key || inner == node.Value {
				return inner, "range clause", file.info
			}
		case *ast.CaseClause:
			for _, expression := range node.List {
				if inner == expression {
					return expression, "case expression", file.info
				}
			}
		case *ast.ValueSpec:
			if i+2 < len(path) {
				if _, packageLevel := path[i+2].(*ast.File); packageLevel {
					return node, "declaration", file.info
				}
			}
		}
	}
	return nil, "", nil
}

// siblingCall is a call of unit that Go may run before or after the read at
// position: a call outside every function literal body whose span does not
// hold the read (a call whose arguments or receiver hold it runs after it),
// that is no conversion and no call of a builtin that writes no variable.
func siblingCall(unit ast.Node, position token.Pos, info *types.Info) *ast.CallExpr {
	var sibling *ast.CallExpr
	ast.Inspect(unit, func(node ast.Node) bool {
		if sibling != nil {
			return false
		}
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if (position < node.Pos() || position >= node.End()) && countedCall(node, info) {
				sibling = node
				return false
			}
		}
		return true
	})
	return sibling
}

// nonWritingBuiltins are the universe builtins whose calls write no
// variable. unsafe's functions write none either; append, copy, clear,
// delete, close and every other call can.
var nonWritingBuiltins = map[string]bool{
	"len": true, "cap": true, "min": true, "max": true, "new": true, "make": true, "complex": true,
	"real": true, "imag": true, "panic": true, "print": true, "println": true, "recover": true,
}

// countedCall is whether call is a call the order rule counts: not a
// conversion, and not a builtin that writes no variable.
func countedCall(call *ast.CallExpr, info *types.Info) bool {
	function := ast.Unparen(call.Fun)
	if info.Types[function].IsType() {
		return false
	}
	var name *ast.Ident
	switch function := function.(type) {
	case *ast.Ident:
		name = function
	case *ast.SelectorExpr:
		name = function.Sel
	}
	if name == nil {
		return true
	}
	builtin, ok := info.Uses[name].(*types.Builtin)
	if !ok {
		return true
	}
	return builtin.Pkg() != types.Unsafe && !nonWritingBuiltins[builtin.Name()]
}

// line is the path:line of position.
func (p *sourceProgram) line(position token.Pos) string {
	at := p.program.Fset.Position(position)
	return fmt.Sprintf("%s:%d", at.Filename, at.Line)
}
