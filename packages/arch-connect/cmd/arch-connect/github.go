package main

import (
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type eventValue struct {
	value ssa.Value
	field int
}

func (w *world) github(routes []route) []row {
	var rows []row
	for _, r := range routes {
		if r.factory == nil || r.handler == nil || r.path == "" {
			continue
		}
		branches := w.eventBranches(r.factory)
		signature, signed := w.httpSignatureCheck(r)
		if len(branches) == 0 && !signed {
			continue
		}
		method := r.method
		if method == "*" && (postOnly(r.factory) || signed && signature.post) {
			method = "POST"
		}
		detail := r.detail
		if len(branches) > 0 {
			var details []string
			for name := range branches {
				details = append(details, name)
			}
			slices.Sort(details)
			detail += "; X-GitHub-Event branches: " + strings.Join(details, ", ")
		}
		if signed {
			detail += "; " + signature.how
		}
		how := detail + "; GitHub delivers each event as an HTTP request to " + method + " " + r.path + " and records the HTTP status the handler answers for that delivery attempt"
		if at := w.httpAnswerSite(r); at != "" {
			how += "; the handler answers 200 at " + at
		}
		rows = append(rows, row{
			Kind: "github-webhook", Name: method + " " + r.path, From: []end{r.registration}, To: []end{*r.handler},
			Join: join{"router-table", detail},
			Via:  []via{{Medium: "http", Name: method + " " + r.path, Role: "serve", Waits: true, How: how}},
		})
	}
	return rows
}

func (w *world) eventBranches(root *ssa.Function) map[string]bool {
	branches := map[string]bool{}
	const entireValue = -1
	var pending []eventValue
	seen := map[eventValue]bool{}
	for _, c := range w.calls {
		call, ok := c.(*ssa.Call)
		if !ok {
			continue
		}
		parent := call.Parent()
		if parent != root && parent.Parent() != root {
			continue
		}
		f, args := callTarget(call.Common())
		if packagePath(f) == "net/http" && receiver(f) == "Header" && f.Name() == "Get" && len(args) == 1 {
			if key, ok := w.text(args[0]); ok && strings.EqualFold(key, "X-GitHub-Event") {
				pending = append(pending, eventValue{call, entireValue})
			}
		}
	}
	push := func(v ssa.Value, field int) {
		if v != nil {
			pending = append(pending, eventValue{v, field})
		}
	}
	for len(pending) > 0 {
		current := pending[0]
		pending = pending[1:]
		if seen[current] {
			continue
		}
		seen[current] = true
		v, field := current.value, current.field
		if v.Referrers() == nil {
			continue
		}
		for _, use := range *v.Referrers() {
			switch x := use.(type) {
			case *ssa.BinOp:
				if field != entireValue || (x.Op != token.EQL && x.Op != token.NEQ) {
					continue
				}
				other := x.Y
				if other == v {
					other = x.X
				}
				if s, ok := w.text(other); ok && s != "" {
					branches[s] = true
				}
			case *ssa.FieldAddr:
				if field == x.Field {
					push(x, entireValue)
				}
			case *ssa.Field:
				if field == x.Field {
					push(x, entireValue)
				}
			case *ssa.UnOp:
				if x.Op == token.MUL {
					push(x, field)
				}
			case *ssa.Store:
				if x.Val != v {
					continue
				}
				switch addr := x.Addr.(type) {
				case *ssa.Alloc:
					push(addr, field)
				case *ssa.FieldAddr:
					if field == entireValue {
						if a, ok := addr.X.(*ssa.Alloc); ok {
							push(a, addr.Field)
						}
					}
				}
			case *ssa.Phi:
				push(x, field)
			case *ssa.ChangeType:
				push(x, field)
			case *ssa.MakeClosure:
				fn := function(x)
				if fn == nil {
					continue
				}
				for i, b := range x.Bindings {
					if b == v {
						push(fn.FreeVars[i], field)
					}
				}
			case ssa.CallInstruction:
				c := x.Common()
				fn := c.StaticCallee()
				if fn == nil || len(fn.Blocks) == 0 || len(fn.Params) != len(c.Args) {
					continue
				}
				for i, arg := range c.Args {
					if arg == v {
						push(fn.Params[i], field)
					}
				}
			case *ssa.Lookup:
				if x.Index != v || field != entireValue {
					continue
				}
				if load, ok := x.X.(*ssa.UnOp); ok && load.Op == token.MUL {
					if stores := w.globals[load.X]; len(stores) == 1 && stores[0].Parent().Name() == "init" {
						if m, ok := stores[0].Val.(*ssa.MakeMap); ok {
							for _, ref := range *m.Referrers() {
								if u, ok := ref.(*ssa.MapUpdate); ok {
									if name, ok := w.text(u.Key); ok && name != "" {
										branches[name] = true
									}
								}
							}
						}
					}
				}
			}
		}
	}
	return branches
}

func postOnly(root *ssa.Function) bool {
	for _, fn := range append([]*ssa.Function{root}, root.AnonFuncs...) {
		if len(fn.Blocks) < 2 {
			continue
		}
		entry := fn.Blocks[0]
		branch, ok := entry.Instrs[len(entry.Instrs)-1].(*ssa.If)
		if !ok {
			continue
		}
		cmp, ok := branch.Cond.(*ssa.BinOp)
		if !ok || cmp.Op != token.NEQ {
			continue
		}
		var st *types.Struct
		var field int
		switch f := unaddress(cmp.X).(type) {
		case *ssa.FieldAddr:
			if !isHTTPRequest(f.X.Type()) {
				continue
			}
			st = f.X.Type().Underlying().(*types.Pointer).Elem().Underlying().(*types.Struct)
			field = f.Field
		case *ssa.Field:
			if !isHTTPRequest(f.X.Type()) {
				continue
			}
			st = f.X.Type().Underlying().(*types.Struct)
			field = f.Field
		default:
			continue
		}
		if st.Field(field).Name() != "Method" {
			continue
		}
		c, ok := cmp.Y.(*ssa.Const)
		if !ok || c.Value == nil || c.Value.String() != strconv.Quote("POST") {
			continue
		}
		reject := entry.Succs[0]
		if _, ok := reject.Instrs[len(reject.Instrs)-1].(*ssa.Return); ok {
			return true
		}
	}
	return false
}

func isHTTPRequest(t types.Type) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := t.(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "net/http" && n.Obj().Name() == "Request"
}
