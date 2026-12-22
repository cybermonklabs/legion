package main

import (
	"fmt"
	"go/ast"
	"go/types"
	"path/filepath"
	"slices"
	"strconv"
)

// callee is the function call names, with the expression of its receiver for a method.
func (p *writerProgram) callee(call *ast.CallExpr) (*types.Func, ast.Expr) {
	fun := ast.Unparen(call.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = generic.X
	case *ast.IndexListExpr:
		fun = generic.X
	}
	switch f := fun.(type) {
	case *ast.Ident:
		if fn, ok := p.info.Uses[f].(*types.Func); ok {
			return fn.Origin(), nil
		}
	case *ast.SelectorExpr:
		if selection, ok := p.info.Selections[f]; ok {
			if fn, ok := selection.Obj().(*types.Func); ok && selection.Kind() == types.MethodVal {
				return fn.Origin(), f.X
			}
			return nil, nil
		}
		if fn, ok := p.info.Uses[f.Sel].(*types.Func); ok {
			return fn.Origin(), nil
		}
	}
	return nil, nil
}

// receiverTypeIs reports whether fn is a method of the type named name in the package at path.
func receiverTypeIs(fn *types.Func, path, name string) bool {
	receiver := fn.Signature().Recv()
	if receiver == nil {
		return false
	}
	recv := receiver.Type()
	if pointer, ok := recv.(*types.Pointer); ok {
		recv = pointer.Elem()
	}
	named, ok := recv.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == path && named.Obj().Name() == name
}

// writeHandle is the handle a call writes a bucket through, and whether the call is such a write.
// bus.KeyValue's writes include the forms that send under a context (CreateWithin, UpdateWithin,
// PutWithin, DeleteWithin).
func (p *writerProgram) writeHandle(call *ast.CallExpr) (ast.Expr, bool) {
	fn, recv := p.callee(call)
	if fn == nil || fn.Pkg() == nil {
		return nil, false
	}
	switch fn.Pkg().Path() {
	case writerBusPackage:
		switch fn.Name() {
		case "Put", "PutString", "Create", "Update", "Delete", "Purge", "DeleteAtRead", "DeleteAt",
			"CreateWithin", "UpdateWithin", "UpdateWithMsgID", "PutWithin", "DeleteWithin":
			return recv, receiverTypeIs(fn, writerBusPackage, "KeyValue")
		}
	case writerKVChunkPackage:
		switch fn.Name() {
		case "Write", "Delete", "Collect":
			if fn.Signature().Recv() == nil && len(call.Args) > 1 {
				return call.Args[1], true
			}
		}
	case "github.com/nats-io/nats.go", "github.com/nats-io/nats.go/jetstream":
		switch fn.Name() {
		case "Put", "PutString", "Create", "Update", "Delete", "Purge":
			return recv, receiverTypeIs(fn, fn.Pkg().Path(), "KeyValue")
		}
	}
	return nil, false
}

// handleOrigin is where a handle comes from: a bucket, a parameter of the function being walked,
// or neither, which why describes.
type handleOrigin struct {
	bucket string
	param  int
	why    string
}

// resolveHandle is where expr, a handle or the watcher that holds one in in's body, comes from,
// reading the result index of it where it answers several. A handle's copy that counts its sends
// (bus.KeyValue.CountingSends) is of the handle's bucket. A parameter of in is that parameter,
// whose handle the walk reads from the argument at each call of in, and each value in's body sets
// it to. The handle parameter of a function literal kvchunk.Write alone calls (heads: it reaches
// Write's head argument and is used nowhere but as such an argument) is the handle that Write call
// was handed, whose write the walk reads at the call, and each value the literal sets it to: it
// comes from nowhere of its own until the literal sets it. A parameter of any other function
// literal is unknown: whoever calls that literal chooses its handle, and that holds for a literal
// Write is handed that is also called, passed or kept anywhere else.
func (p *writerProgram) resolveHandle(expr ast.Expr, in *writerFunction, index int, seen map[ast.Expr]bool) []handleOrigin {
	expr = ast.Unparen(expr)
	if seen[expr] {
		return nil
	}
	seen[expr] = true
	unknown := func(why string) []handleOrigin {
		return []handleOrigin{{param: -1, why: why + " " + types.ExprString(expr)}}
	}
	switch e := expr.(type) {
	case *ast.Ident:
		object := p.info.Uses[e]
		if object == nil {
			object = p.info.Defs[e]
		}
		if _, ok := object.(*types.Nil); ok {
			// A nil handle or watcher writes nothing: a store with no bucket open answers before
			// any write.
			return nil
		}
		variable, ok := object.(*types.Var)
		if !ok {
			return unknown("the value")
		}
		// A parameter is also each value its function sets it to, which recordSets records as it
		// does a local variable's.
		var origins []handleOrigin
		if param, ok := p.params[variable]; ok {
			if param.in != in {
				return unknown("a parameter of " + param.in.name + ",")
			}
			origins = append(origins, handleOrigin{param: param.index})
		} else if lit := p.literalParams[variable]; lit != nil {
			// kvchunk.Write calls a head with the handle Write was handed (writeHandle reads it as
			// call.Args[1]), and the head writes through that handle or one it sets the parameter
			// to; a literal no Write is handed, or one also called or held anywhere else, may be
			// called with any handle.
			if !p.heads[lit] {
				return unknown("a parameter of a function literal,")
			}
		} else if len(p.assigned[variable]) == 0 {
			return unknown("the variable")
		}
		for _, value := range p.assigned[variable] {
			origins = append(origins, p.resolveHandle(value.value, value.in, value.index, seen)...)
		}
		return origins
	case *ast.SelectorExpr:
		selection, ok := p.info.Selections[e]
		if !ok || selection.Kind() != types.FieldVal {
			return unknown("the selection")
		}
		if bucket, ok := writerHandleFields[writerFieldName(selection)]; ok {
			return []handleOrigin{{bucket: bucket, param: -1}}
		}
		return unknown("the field " + writerFieldName(selection) + ",")
	case *ast.CallExpr:
		fn, recv := p.callee(e)
		switch {
		case fn == nil:
		case receiverTypeIs(fn, writerKVWatchPackage, "Watcher") && (fn.Name() == "Handle" || fn.Name() == "KV"),
			receiverTypeIs(fn, writerBusPackage, "KeyValue") && (fn.Name() == "Legacy" || fn.Name() == "WatchHandle" || fn.Name() == "CountingSends"):
			return p.resolveHandle(recv, in, 0, seen)
		case p.functions[fn] != nil:
			return p.returnOrigins(p.functions[fn], index, e, in, seen)
		}
		return unknown("the call")
	}
	return unknown("the expression")
}

// returnOrigins is where the result index of call, a call in in's body of the accessor fn, comes
// from: what fn returns there, with a parameter of fn read from call's argument.
func (p *writerProgram) returnOrigins(fn *writerFunction, index int, call *ast.CallExpr, in *writerFunction, seen map[ast.Expr]bool) []handleOrigin {
	var origins []handleOrigin
	ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if index >= len(x.Results) {
				return false
			}
			for _, origin := range p.resolveHandle(x.Results[index], fn, 0, seen) {
				if origin.param >= 0 {
					if origin.param < len(call.Args) {
						origins = append(origins, p.resolveHandle(call.Args[origin.param], in, 0, seen)...)
					}
					continue
				}
				origins = append(origins, origin)
			}
		}
		return true
	})
	return origins
}

// where is node's position as file:line from packages/envoy.
func (p *writerProgram) where(node ast.Node) string {
	position := p.fset.Position(node.Pos())
	path, err := filepath.Rel(p.root, position.Filename)
	if err != nil {
		path = position.Filename
	}
	return filepath.ToSlash(path) + ":" + strconv.Itoa(position.Line)
}

// writerReach is what a function reaches: each bucket it writes, with where one such write is, and
// each of its parameters a handle it writes through comes from.
type writerReach struct {
	buckets map[string]string
	params  map[int]string
}

// writerStep is one write or call of a function of internal/session or internal/store, its
// function literals included: a write's handle origins, or the function a call or a function value
// reaches and the call (nil for a value).
type writerStep struct {
	where   string
	origins []handleOrigin
	callee  *writerFunction
	call    *ast.CallExpr
}

// steps are the writes and calls of each function of internal/session and internal/store, with
// each write through a handle the field table does not hold in problems.
func (p *writerProgram) steps() (map[*writerFunction][]writerStep, []string) {
	steps := map[*writerFunction][]writerStep{}
	var problems []string
	for _, fn := range p.functions {
		if fn.pkg != writerSessionPackage && fn.pkg != writerStorePackage {
			continue
		}
		var stack []ast.Node
		ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			switch x := n.(type) {
			case *ast.CallExpr:
				if handle, ok := p.writeHandle(x); ok {
					origins := p.resolveHandle(handle, fn, 0, map[ast.Expr]bool{})
					for _, origin := range origins {
						if origin.bucket == "" && origin.param < 0 {
							problems = append(problems, fmt.Sprintf("%s in %s writes through %s, a handle the inventory's table of handles does not hold", p.where(x), fn.name, origin.why))
						}
					}
					steps[fn] = append(steps[fn], writerStep{where: p.where(x), origins: origins})
				}
				if target := p.walkedFunction(p.calleeObject(x)); target != nil {
					steps[fn] = append(steps[fn], writerStep{where: p.where(x), callee: target, call: x})
				}
			case *ast.SelectorExpr:
				if !referencedNotCalled(stack) {
					break
				}
				if selection, ok := p.info.Selections[x]; ok && selection.Kind() == types.MethodVal {
					if target := p.walkedFunction(selection.Obj()); target != nil {
						steps[fn] = append(steps[fn], writerStep{where: p.where(x), callee: target})
					}
				}
			case *ast.Ident:
				if _, selected := stack[len(stack)-2].(*ast.SelectorExpr); selected || !referencedNotCalled(stack) {
					break
				}
				if target := p.walkedFunction(p.info.Uses[x]); target != nil {
					steps[fn] = append(steps[fn], writerStep{where: p.where(x), callee: target})
				}
			}
			return true
		})
	}
	return steps, problems
}

// calleeObject is the function call names, or nil.
func (p *writerProgram) calleeObject(call *ast.CallExpr) types.Object {
	if fn, _ := p.callee(call); fn != nil {
		return fn
	}
	return nil
}

// walkedFunction is the function of internal/session or internal/store object is, or nil.
func (p *writerProgram) walkedFunction(object types.Object) *writerFunction {
	fn, ok := object.(*types.Func)
	if !ok {
		return nil
	}
	target := p.functions[fn.Origin()]
	if target == nil || (target.pkg != writerSessionPackage && target.pkg != writerStorePackage) {
		return nil
	}
	return target
}

// referencedNotCalled reports whether the last node of stack, a function's name or selector, is
// taken as a value rather than called (or instantiated for a call) by its parent.
func referencedNotCalled(stack []ast.Node) bool {
	if len(stack) < 2 {
		return false
	}
	node := stack[len(stack)-1]
	switch parent := stack[len(stack)-2].(type) {
	case *ast.CallExpr:
		return ast.Unparen(parent.Fun) != node
	case *ast.IndexExpr, *ast.IndexListExpr:
		return false
	}
	return true
}

// reach is what each function of internal/session and internal/store reaches through its writes
// and calls; stopAt names the functions whose writes are not followed (the members).
func (p *writerProgram) reach(steps map[*writerFunction][]writerStep, stopAt map[string]bool) (map[*writerFunction]*writerReach, []string) {
	reach := map[*writerFunction]*writerReach{}
	for fn := range steps {
		reach[fn] = &writerReach{buckets: map[string]string{}, params: map[int]string{}}
	}
	for _, fn := range p.functions {
		if reach[fn] == nil {
			reach[fn] = &writerReach{buckets: map[string]string{}, params: map[int]string{}}
		}
	}
	problems := map[string]bool{}
	add := func(r *writerReach, origin handleOrigin, where string) bool {
		switch {
		case origin.bucket != "":
			if _, ok := r.buckets[origin.bucket]; !ok {
				r.buckets[origin.bucket] = where
				return true
			}
		case origin.param >= 0:
			if _, ok := r.params[origin.param]; !ok {
				r.params[origin.param] = where
				return true
			}
		}
		return false
	}
	for changed := true; changed; {
		changed = false
		for fn, list := range steps {
			r := reach[fn]
			for _, step := range list {
				if step.callee == nil {
					for _, origin := range step.origins {
						changed = add(r, origin, step.where) || changed
					}
					continue
				}
				if stopAt[step.callee.name] {
					continue
				}
				callee := reach[step.callee]
				for bucket, where := range callee.buckets {
					changed = add(r, handleOrigin{bucket: bucket, param: -1}, where) || changed
				}
				for param, where := range callee.params {
					if step.call == nil {
						problems[fmt.Sprintf("%s in %s takes %s as a value, whose writes go through its parameter %d (%s), so no handle can be read for them", step.where, fn.name, step.callee.name, param, where)] = true
						continue
					}
					if param >= len(step.call.Args) {
						continue
					}
					for _, origin := range p.resolveHandle(step.call.Args[param], fn, 0, map[ast.Expr]bool{}) {
						if origin.bucket == "" && origin.param < 0 {
							problems[fmt.Sprintf("%s in %s passes %s %s, a handle the inventory's table of handles does not hold, and %s writes through it at %s", step.where, fn.name, step.callee.name, origin.why, step.callee.name, where)] = true
							continue
						}
						changed = add(r, origin, where) || changed
					}
				}
			}
		}
	}
	return reach, slices.Sorted(func(yield func(string) bool) {
		for problem := range problems {
			if !yield(problem) {
				return
			}
		}
	})
}
