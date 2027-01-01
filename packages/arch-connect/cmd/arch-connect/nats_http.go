package main

import (
	"cmp"
	"fmt"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const daemonNotifyPkg = "github.com/sjawhar/legion/daemon/internal/notify"

type natsHTTPPost struct {
	wire, path string
	value      ssa.Value
	at         end
	topics     []via
	fixed      map[string]string
}

func natsHTTPResult(v ssa.Value, pkg, name string) (*ssa.Call, []ssa.Value) {
	v = peel(v)
	if x, ok := v.(*ssa.Extract); ok && x.Index == 0 {
		v = x.Tuple
	}
	c, ok := v.(*ssa.Call)
	if !ok {
		return nil, nil
	}
	f, args := callTarget(c.Common())
	if packagePath(f) != pkg || f.Name() != name {
		return nil, nil
	}
	return c, args
}

func natsHTTPWire(v ssa.Value) string {
	u := types.Unalias(peel(v).Type())
	if p, ok := u.(*types.Pointer); ok {
		u = types.Unalias(p.Elem())
	}
	n, ok := u.(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return ""
	}
	if i, ok := subjectFieldIndex(u, "Topic"); !ok || !subjectIsString(u.Underlying().(*types.Struct).Field(i).Type()) {
		return ""
	}
	for _, name := range []string{"MarshalJSON", "UnmarshalJSON", "MarshalText", "UnmarshalText"} {
		if types.NewMethodSet(types.NewPointer(n)).Lookup(nil, name) != nil {
			return ""
		}
	}
	return n.Obj().Pkg().Path() + "." + n.Obj().Name()
}

func (w *world) natsHTTPPost(call ssa.CallInstruction) (natsHTTPPost, bool) {
	f, args := callTarget(call.Common())
	if packagePath(f) != "net/http" || receiver(f) != "Client" || f.Name() != "Do" || len(args) != 1 {
		return natsHTTPPost{}, false
	}
	_, req := natsHTTPResult(args[0], "net/http", "NewRequestWithContext")
	if len(req) == 4 {
		req = req[1:]
	} else {
		_, req = natsHTTPResult(args[0], "net/http", "NewRequest")
	}
	if len(req) != 3 {
		return natsHTTPPost{}, false
	}
	method, _ := w.text(req[0])
	if method != "POST" {
		return natsHTTPPost{}, false
	}
	path, _ := w.text(req[1])
	if add, ok := req[1].(*ssa.BinOp); path == "" && ok && add.Op == token.ADD {
		path, _ = w.text(add.Y)
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#") {
		return natsHTTPPost{}, false
	}
	_, reader := natsHTTPResult(req[2], "bytes", "NewReader")
	if len(reader) != 1 {
		return natsHTTPPost{}, false
	}
	_, marshal := natsHTTPResult(reader[0], "encoding/json", "Marshal")
	if len(marshal) != 1 {
		return natsHTTPPost{}, false
	}
	wire := natsHTTPWire(marshal[0])
	at, ok := w.callSite(call)
	value := peel(marshal[0])
	fixed := make(map[string]string)
	if wire != "" {
		for _, name := range natsHTTPStringFields(value.Type()) {
			field, index, _ := types.LookupFieldOrMethod(value.Type(), false, nil, name)
			if field == nil {
				continue
			}
			e := &subjectEval{evaluator: w.evaluator()}
			if shape, ok := e.shape(binding{value: value}, index); ok {
				if text, fixedValue := shape.literal(); fixedValue {
					fixed[name] = text
				}
			}
		}
	}
	return natsHTTPPost{wire: wire, path: path, value: value, at: at, fixed: fixed}, ok && wire != ""
}

func natsHTTPStringFields(ty types.Type) []string {
	st, ok := ty.Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	var names []string
	for i := range st.NumFields() {
		field := st.Field(i)
		if field.Embedded() {
			names = append(names, natsHTTPStringFields(field.Type())...)
		}
		if field.Name() != "Topic" && field.Exported() && subjectIsString(field.Type()) {
			names = append(names, field.Name())
		}
	}
	return names
}

func (w *world) natsHTTPPostTopics(post natsHTTPPost, fn *ssa.Function) []via {
	field, _ := subjectFieldIndex(post.value.Type(), "Topic")
	type step struct {
		fn   *ssa.Function
		call ssa.CallInstruction
	}
	var result []via
	t := w.natsTracer()
	var trace func(*ssa.Function, []step)
	trace = func(fn *ssa.Function, path []step) {
		var fr *frame
		var proof []string
		for _, hop := range slices.Backward(path) {
			c := hop.call.Common()
			args := c.Args
			if c.IsInvoke() {
				args = append([]ssa.Value{c.Value}, args...)
			}
			if len(args) != len(hop.fn.Params) {
				return
			}
			if at, ok := w.callSite(hop.call); ok {
				target := hop.fn.String()
				if c.IsInvoke() {
					target = c.Method.FullName()
				}
				proof = append(proof, fmt.Sprintf("%s:%d:%d calls %s", at.File, at.Line, at.Col, target))
			}
			values := make(map[ssa.Value]binding, len(hop.fn.Params))
			for i, p := range hop.fn.Params {
				values[p] = binding{args[i], fr}
			}
			fr = &frame{params: values}
		}
		s := &subjectEval{evaluator: w.evaluator(), refine: t.natsHTTPToken}
		shape, ok := s.shape(binding{post.value, fr}, []int{field})
		if ok {
			if names, open := shape.renderAll(); len(names) > 0 && len(open) == 0 {
				lead := strings.Join(proof, "; ")
				for _, n := range names {
					how := n.how
					if lead != "" && how != "" {
						how = lead + "; " + how
					} else if lead != "" {
						how = lead
					}
					result = append(result, via{Name: n.name, Pattern: natsPattern(n.name), Group: n.group, How: how})
				}
				return
			}
		}
		if len(path) >= 4 {
			return
		}
		for _, caller := range w.natsHTTPPostCallers(fn) {
			trace(caller.Parent(), append(path, step{fn, caller}))
		}
	}
	trace(fn, nil)
	return natsMergeVias(result)
}

func (t *natsTracer) natsHTTPToken(b binding) (subjectShape, bool) {
	switch b.value.(type) {
	case *ssa.Field, *ssa.UnOp:
	default:
		return subjectShape{}, false
	}
	leaves := t.stringLeaves(natsLeaf{at: b})
	if len(leaves) == 0 {
		return subjectShape{}, false
	}
	var proof []string
	for _, leaf := range leaves {
		if leaf.at == b {
			return subjectShape{}, false
		}
		s := &subjectEval{evaluator: t.w.evaluator()}
		if shape, ok := s.shape(leaf.at, nil); ok && len(shape.pieces) == 1 && shape.pieces[0].token {
			proof = append(proof, shape.facts...)
			continue
		}
		x, ok := leaf.at.value.(*ssa.Extract)
		if !ok || x.Index != 0 {
			return subjectShape{}, false
		}
		c, ok := x.Tuple.(*ssa.Call)
		if !ok {
			return subjectShape{}, false
		}
		f, _ := callTarget(c.Common())
		if packagePath(f) != "github.com/sjawhar/legion/daemon/internal/claim" || f.Name() != "ProjectToken" {
			return subjectShape{}, false
		}
		proof = append(proof, "claim.ProjectToken invokes the generated listenerwire.LegionProjectToken, which returns one alphanumeric token"+t.w.natsAt(c.Pos()))
	}
	result := subjectHole("token", "every traced assignment supplies one subject token", true)
	result.facts = append(result.facts, natsUniqueSorted(proof)...)
	return result, true
}

func (w *world) natsHTTPPostCallers(fn *ssa.Function) []ssa.CallInstruction {
	var calls []ssa.CallInstruction
	if n := w.graph.Nodes[fn]; n != nil {
		for _, edge := range n.In {
			calls = append(calls, edge.Site)
		}
	}
	if obj, ok := fn.Object().(*types.Func); ok && packagePath(obj) == daemonNotifyPkg && receiver(obj) == "HTTPPublisher" {
		for _, call := range w.natsIndex().invokes[obj.Name()] {
			c := call.Common()
			if packagePath(c.Method) == daemonNotifyPkg && receiver(c.Method) == "Roles" {
				calls = append(calls, call)
			}
		}
	}
	return calls
}

func natsHTTPRelays(worlds []*world) map[ssa.CallInstruction][]via {
	posts := map[string][]natsHTTPPost{}
	for _, w := range worlds {
		for _, call := range w.calls {
			if post, ok := w.natsHTTPPost(call); ok {
				post.topics = w.natsHTTPPostTopics(post, call.Parent())
				if len(post.topics) > 0 {
					posts[post.path] = append(posts[post.path], post)
				}
			}
		}
	}
	out := map[ssa.CallInstruction][]via{}
	if len(posts) == 0 {
		return out
	}
	for _, w := range worlds {
		for _, route := range w.routes() {
			if len(posts[route.path]) == 0 || (route.method != "POST" && route.method != "*") || route.handler == nil || route.factory == nil {
				continue
			}
			fn := route.factory
			if fn.String() != route.handler.Symbol {
				values := returned(fn)
				if len(values) != 1 {
					continue
				}
				fn = function(values[0])
			}
			if fn != nil {
				w.natsHTTPRelay(fn, route, posts[route.path], out)
			}
		}
	}
	return out
}

func (w *world) natsHTTPRelay(fn *ssa.Function, route route, posts []natsHTTPPost, out map[ssa.CallInstruction][]via) {
	if len(fn.Params) != 2 {
		return
	}
	t := w.natsTracer()
	request := fn.Params[1]
	type decode struct {
		wire string
		at   ssa.CallInstruction
	}
	decoded := map[ssa.Value]decode{}
	t.natsHTTPWalk(fn, nil, func(call, entry ssa.CallInstruction, fr *frame) {
		c := call.Common()
		f, args := callTarget(c)
		if packagePath(f) != "encoding/json" || receiver(f) != "Decoder" || f.Name() != "Decode" || len(args) != 1 {
			return
		}
		recv := natsResolve(binding{natsReceiver(c), fr})
		_, init := natsHTTPResult(recv.value, "encoding/json", "NewDecoder")
		if len(init) != 1 {
			return
		}
		body := natsResolve(binding{init[0], recv.frame})
		if _, limited := natsHTTPResult(body.value, "net/http", "MaxBytesReader"); len(limited) == 3 {
			body = natsResolve(binding{limited[1], body.frame})
		}
		if !natsRelayField(t, body, nil, request, "Body", 18) {
			return
		}
		dest := natsResolve(binding{args[0], fr})
		if slot, ok := dest.value.(*ssa.Alloc); ok {
			decoded[slot] = decode{natsHTTPWire(slot), entry}
		}
	})
	slots := slices.SortedFunc(maps.Keys(decoded), func(a, b ssa.Value) int {
		pa, pb := w.fset.Position(a.Pos()), w.fset.Position(b.Pos())
		return cmp.Or(strings.Compare(pa.Filename, pb.Filename), cmp.Compare(pa.Offset, pb.Offset), strings.Compare(a.Name(), b.Name()))
	})
	for _, decodedSlot := range slots {
		d := decoded[decodedSlot]
		for _, post := range posts {
			if d.wire == "" || post.wire != d.wire {
				continue
			}
			for _, v := range post.topics {
				t.natsHTTPRelayTopic(fn, route, post, decodedSlot, d.at, v, out)
			}
		}
	}
}

func (t *natsTracer) natsHTTPRelayTopic(fn *ssa.Function, route route, post natsHTTPPost, decoded ssa.Value, decodeAt ssa.CallInstruction, v via, out map[ssa.CallInstruction][]via) {
	condition := func(b binding) (bool, bool) {
		return t.natsHTTPBranch(b, decoded, post.fixed, v)
	}
	t.natsHTTPWalk(fn, condition, func(call, entry ssa.CallInstruction, fr *frame) {
		if !natsHTTPBefore(decodeAt, entry) {
			return
		}
		site, ok := t.w.natsCall(call)
		if !ok || site.crossing.Role != "publish" || site.subject == nil {
			return
		}
		var fields []int
		if site.subjectField != "" {
			i, ok := subjectFieldIndex(site.subject.Type(), site.subjectField)
			if !ok {
				return
			}
			fields = []int{i}
		}
		if !natsRelayField(t, binding{site.subject, fr}, fields, decoded, "Topic", 24) {
			return
		}
		evidence := v
		evidence.Role, evidence.Medium, evidence.Store = "publish", site.crossing.Medium, site.crossing.Store
		evidence.How = fmt.Sprintf("POST %s at %s:%d:%d encodes %s.Topic, decoded by the handler registered at %s:%d:%d and forwarded to %s; %s",
			route.path, post.at.File, post.at.Line, post.at.Col, post.wire, route.registration.File, route.registration.Line, route.registration.Col, site.api, v.How)
		out[call] = append(out[call], evidence)
	})
}

func natsHTTPBefore(first, second ssa.CallInstruction) bool {
	if first.Block() != second.Block() {
		return first.Block().Dominates(second.Block())
	}
	if first == second {
		return false
	}
	instructions := first.Block().Instrs
	return slices.Index(instructions, ssa.Instruction(first)) < slices.Index(instructions, ssa.Instruction(second))
}

func (t *natsTracer) natsHTTPBranch(b binding, decoded ssa.Value, fixed map[string]string, topic via) (bool, bool) {
	b = natsResolve(b)
	e := t.w.evaluator()
	switch v := b.value.(type) {
	case *ssa.BinOp:
		if v.Op != token.EQL && v.Op != token.NEQ {
			return false, false
		}
		text := func(x ssa.Value) (string, bool) {
			if s, ok := e.text(binding{x, b.frame}, nil); ok {
				return s, true
			}
			for _, field := range slices.Sorted(maps.Keys(fixed)) {
				if natsRelayField(t, binding{x, b.frame}, nil, decoded, field, 16) {
					return fixed[field], true
				}
			}
			return "", false
		}
		left, lOK := text(v.X)
		right, rOK := text(v.Y)
		return (left == right) == (v.Op == token.EQL), lOK && rOK
	case *ssa.Extract:
		call, ok := v.Tuple.(*ssa.Call)
		if !ok || v.Index != 1 {
			return false, false
		}
		f, args := callTarget(call.Common())
		if packagePath(f) != "strings" || f.Name() != "CutPrefix" || len(args) != 2 ||
			!natsRelayField(t, binding{args[0], b.frame}, nil, decoded, "Topic", 16) {
			return false, false
		}
		want, ok := e.text(binding{args[1], b.frame}, nil)
		if !ok {
			return false, false
		}
		leading, _, _ := strings.Cut(topic.Name, "*")
		leading, _, _ = strings.Cut(leading, ">")
		if strings.HasPrefix(leading, want) {
			return true, true
		}
		if !topic.Pattern || !strings.HasPrefix(want, leading) {
			return false, true
		}
	}
	return false, false
}

func (t *natsTracer) natsHTTPWalk(root *ssa.Function, condition func(binding) (bool, bool), visit func(ssa.CallInstruction, ssa.CallInstruction, *frame)) {
	active := map[*ssa.Function]bool{}
	budget := 3000
	var walk func(*ssa.Function, *frame, ssa.CallInstruction, int)
	walk = func(fn *ssa.Function, fr *frame, entry ssa.CallInstruction, depth int) {
		if depth == 0 || active[fn] {
			return
		}
		active[fn] = true
		defer delete(active, fn)
		queue := []*ssa.BasicBlock{fn.Blocks[0]}
		seen := make(map[*ssa.BasicBlock]bool)
		for i := 0; i < len(queue); i++ {
			block := queue[i]
			if seen[block] {
				continue
			}
			seen[block] = true
			succ := block.Succs
			if branch, ok := block.Instrs[len(block.Instrs)-1].(*ssa.If); ok && condition != nil {
				if value, known := condition(binding{branch.Cond, fr}); known {
					if value {
						succ = succ[:1]
					} else {
						succ = succ[1:]
					}
				}
			}
			queue = append(queue, succ...)
			for _, instr := range block.Instrs {
				call, ok := instr.(ssa.CallInstruction)
				if !ok || budget <= 0 {
					continue
				}
				budget--
				rootCall := entry
				if rootCall == nil {
					rootCall = call
				}
				visit(call, rootCall, fr)
				c := call.Common()
				if c.IsInvoke() || (c.StaticCallee() != nil && natsPackageOf(c.StaticCallee()) != natsPackageOf(root)) {
					continue
				}
				if !slices.ContainsFunc(c.Args, natsHTTPRelayArgument) && c.StaticCallee() != nil {
					continue
				}
				callees, _ := t.callees(c, fr)
				for _, callee := range callees {
					walk(callee.fn, callee.frame, rootCall, depth-1)
				}
			}
		}
	}
	walk(root, nil, nil, 9)
}

func natsHTTPRelayArgument(v ssa.Value) bool {
	v = peel(v)
	if _, ok := v.Type().Underlying().(*types.Signature); ok {
		return true
	}
	if _, ok := subjectFieldIndex(v.Type(), "Topic"); ok {
		return true
	}
	return types.TypeString(v.Type(), func(p *types.Package) string { return p.Path() }) == "*net/http.Request"
}

func natsRelayField(t *natsTracer, b binding, fields []int, source ssa.Value, field string, depth int) bool {
	b = natsResolve(b)
	if b.value == nil || depth == 0 {
		return false
	}
	if b.value == source {
		obj, index, _ := types.LookupFieldOrMethod(source.Type(), true, nil, field)
		_, ok := obj.(*types.Var)
		return ok && slices.Equal(fields, index)
	}
	follow := func(v ssa.Value, selected []int) bool {
		return natsRelayField(t, binding{v, b.frame}, selected, source, field, depth-1)
	}
	var values []binding
	switch v := b.value.(type) {
	case *ssa.Field:
		return follow(v.X, append([]int{v.Field}, fields...))
	case *ssa.FieldAddr:
		return follow(v.X, append([]int{v.Field}, fields...))
	case *ssa.UnOp:
		return v.Op == token.MUL && follow(v.X, fields)
	case *ssa.Alloc:
		for _, ref := range natsReferrers(v) {
			if store, ok := ref.(*ssa.Store); ok && store.Addr == v {
				values = append(values, binding{store.Val, b.frame})
			}
			if addr, ok := ref.(*ssa.FieldAddr); ok && addr.X == v && len(fields) > 0 && addr.Field == fields[0] {
				for _, ref := range natsReferrers(addr) {
					if store, ok := ref.(*ssa.Store); ok && store.Addr == addr {
						if !follow(store.Val, fields[1:]) {
							return false
						}
						values = append(values, b)
					}
				}
			}
		}
	case *ssa.Call:
		callees, _ := t.callees(v.Common(), b.frame)
		for _, c := range callees {
			values = append(values, natsReturns(c.fn, c.frame, 0)...)
		}
	case *ssa.Phi:
		for _, edge := range v.Edges {
			values = append(values, binding{edge, b.frame})
		}
	}
	return len(values) > 0 && !slices.ContainsFunc(values, func(val binding) bool {
		return val != b && !natsRelayField(t, val, fields, source, field, depth-1)
	})
}
