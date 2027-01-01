package main

import (
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const (
	agentStoreOpenedBy = "shimwire connection opened by "
	agentStoreStdio    = "shimwire over a child process's stdin and stdout"
	agentBackLimit     = 4000
	agentBackDepth     = 14
	agentHelloLevels   = 2
	agentStdioDepth    = 12
)

type agentWire struct {
	w          *world
	fx         *frameIndex
	ix         *agentIndex
	allocs     map[*types.Named][]*ssa.Alloc
	endpoint   map[*types.Named][]string
	hellos     map[string]bool
	cobraStdin *bool
}

func (w *world) agentWireFor(fx *frameIndex) *agentWire {
	aw := &agentWire{w: w, fx: fx, ix: w.agentIndex(), allocs: map[*types.Named][]*ssa.Alloc{}, endpoint: map[*types.Named][]string{}, hellos: map[string]bool{}}
	for _, fn := range aw.ix.funcs {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				if a, ok := ins.(*ssa.Alloc); ok {
					if n := namedOf(a.Type()); n != nil {
						aw.allocs[n] = append(aw.allocs[n], a)
					}
				}
			}
		}
	}
	for _, t := range aw.endpointTypes() {
		for _, name := range aw.endpointHellos(t) {
			aw.hellos[name] = true
		}
	}
	return aw
}

func (aw *agentWire) protocolOf(t types.Type) *frameProtocol {
	for _, p := range aw.fx.protocols {
		if p.isFrameValue(t) {
			return p
		}
	}
	return nil
}

func (aw *agentWire) frameNameOf(t types.Type) string {
	if t == nil || types.IsInterface(t) || aw.protocolOf(t) == nil {
		return ""
	}
	return aw.w.frameName(aw.fx, t)
}

func (aw *agentWire) isWriter(t types.Type) bool {
	n := namedOf(t)
	if n == nil || n.Obj().Name() != "Writer" || n.Obj().Pkg() == nil {
		return false
	}
	for _, p := range aw.fx.protocols {
		if n.Obj().Pkg().Path() == p.pkg {
			return true
		}
	}
	return false
}

func (aw *agentWire) protocolCall(c *ssa.CallCommon) string {
	f, _ := callTarget(c)
	if f == nil {
		return ""
	}
	for _, p := range aw.fx.protocols {
		if packagePath(f) == p.pkg {
			if r := receiver(f); r != "" {
				return r + "." + f.Name()
			}
			return f.Name()
		}
	}
	return ""
}

func (aw *agentWire) endpointTypes() []*types.Named {
	var out []*types.Named
	seen := map[*types.Named]bool{}
	add := func(n *types.Named) {
		if n != nil && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for n := range aw.allocs {
		st, ok := n.Underlying().(*types.Struct)
		if !ok {
			continue
		}
		for i := range st.NumFields() {
			if aw.isWriter(st.Field(i).Type()) {
				add(n)
			}
		}
	}
	for _, fn := range aw.ix.funcs {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				if ta, ok := ins.(*ssa.TypeAssert); ok && aw.protocolOf(ta.X.Type()) != nil && types.IsInterface(ta.X.Type()) {
					add(agentReceiverType(fn))
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b *types.Named) int { return strings.Compare(a.String(), b.String()) })
	return out
}

func agentReceiverType(fn *ssa.Function) *types.Named {
	for fn.Parent() != nil {
		fn = fn.Parent()
	}
	if recv := fn.Signature.Recv(); recv != nil {
		return namedOf(recv.Type())
	}
	return nil
}

func (aw *agentWire) endpointHellos(t *types.Named) []string {
	if names, ok := aw.endpoint[t]; ok {
		return names
	}
	aw.endpoint[t] = nil
	var names []string
	seen := map[*ssa.Function]bool{}
	var look func(fn *ssa.Function, level int)
	look = func(fn *ssa.Function, level int) {
		if fn == nil || seen[fn] || level > agentHelloLevels {
			return
		}
		seen[fn] = true
		for _, p := range fn.Params {
			if name := aw.frameNameOf(p.Type()); name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			return
		}
		for _, site := range aw.ix.callers(fn) {
			look(site.Parent(), level+1)
		}
	}
	for _, a := range aw.allocs[t] {
		fn := a.Parent()
		for fn.Parent() != nil {
			fn = fn.Parent()
		}
		look(fn, 0)
	}
	slices.Sort(names)
	aw.endpoint[t] = names
	return names
}

func (aw *agentWire) endpointStore(t *types.Named) (string, string) {
	if t == nil {
		return "", ""
	}
	names := aw.endpointHellos(t)
	if len(names) != 1 || !aw.hellos[names[0]] {
		return "", ""
	}
	return agentStoreOpenedBy + names[0], "the " + types.TypeString(t, shortQualifier) + " endpoint is made for a connection whose " + names[0] + " frame its maker takes"
}

func (r *reader) agentBack(b vb, depth int, seen map[vb]bool, visit func(vb) bool) {
	if b.v == nil || seen[b] || depth < 0 || len(seen) > agentBackLimit {
		return
	}
	seen[b] = true
	if x, ok := b.e.lookup(b.v); ok {
		r.agentBack(x, depth, seen, visit)
		return
	}
	if !visit(b) {
		return
	}
	switch x := b.v.(type) {
	case *ssa.MakeInterface:
		r.agentBack(vb{x.X, b.e}, depth, seen, visit)
		return
	case *ssa.ChangeInterface:
		r.agentBack(vb{x.X, b.e}, depth, seen, visit)
		return
	case *ssa.ChangeType:
		r.agentBack(vb{x.X, b.e}, depth, seen, visit)
		return
	case *ssa.Extract:
		if ta, ok := x.Tuple.(*ssa.TypeAssert); ok && x.Index == 0 {
			r.agentBack(vb{ta.X, b.e}, depth-1, seen, visit)
			return
		}
	case *ssa.Call:
		if c := x.Common(); agentCopies(c) {
			r.agentBack(vb{c.Args[0], b.e}, depth-1, seen, visit)
			return
		}
	}
	leave, ok := r.enter(b)
	if !ok {
		return
	}
	defer leave()
	from, _, ok := r.flow(b)
	if !ok {
		return
	}
	for _, f := range from {
		r.agentBack(f, depth-1, seen, visit)
	}
}

func agentCopies(c *ssa.CallCommon) bool {
	f := c.StaticCallee()
	return f != nil && f.Pkg != nil && f.Pkg.Pkg.Path() == "bytes" && (f.Name() == "Clone" || f.Name() == "TrimSpace") && len(c.Args) == 1
}

func (aw *agentWire) frameChannel(v ssa.Value) bool {
	elemIsFrame := func(ch ssa.Value) bool {
		c, ok := ch.Type().Underlying().(*types.Chan)
		return ok && types.IsInterface(c.Elem()) && aw.protocolOf(c.Elem()) != nil
	}
	switch x := v.(type) {
	case *ssa.UnOp:
		return x.Op == token.ARROW && elemIsFrame(x.X)
	case *ssa.Extract:
		switch t := x.Tuple.(type) {
		case *ssa.UnOp:
			return t.Op == token.ARROW && x.Index == 0 && elemIsFrame(t.X)
		case *ssa.Select:
			if ch := agentSelectChannel(t, x.Index); ch != nil {
				return elemIsFrame(ch)
			}
		}
	}
	return false
}

func agentSelectChannel(sel *ssa.Select, index int) ssa.Value {
	k := index - 2
	for _, st := range sel.States {
		if st.Dir != types.RecvOnly {
			continue
		}
		if k == 0 {
			return st.Chan
		}
		k--
	}
	return nil
}

func (aw *agentWire) fromProtocol(v ssa.Value) bool {
	call, ok := v.(*ssa.Call)
	if !ok {
		if x, isExtract := v.(*ssa.Extract); isExtract {
			call, ok = x.Tuple.(*ssa.Call)
		}
	}
	return ok && aw.protocolCall(call.Common()) != ""
}

func (aw *agentWire) isReceive(ta *ssa.TypeAssert) (bool, string) {
	r := aw.w.reader(nil)
	why := ""
	r.agentBack(vb{ta.X, nil}, agentBackDepth, map[vb]bool{}, func(b vb) bool {
		if why != "" {
			return false
		}
		v := b.v
		if mi, ok := v.(*ssa.MakeInterface); ok && !types.IsInterface(mi.X.Type()) && aw.protocolOf(mi.X.Type()) != nil {
			why = "the tested frame is one this program builds or already took"
			return false
		}
		if aw.frameChannel(v) {
			why = "the tested frame is a local waiter's answer from a channel of frames"
			return false
		}
		for _, ref := range referrers(v) {
			other, ok := ref.(*ssa.TypeAssert)
			if !ok || other == ta || !types.Identical(other.AssertedType, ta.AssertedType) {
				continue
			}
			if v == ta.X && !agentBefore(other, ta) {
				continue
			}
			why = "a type test for the same frame type took the frame first, at " + aw.w.fset.Position(other.Pos()).String()
			return false
		}
		return !aw.fromProtocol(v)
	})
	return why == "", agentTrimRepo(why)
}

func agentBefore(a, b ssa.Instruction) bool {
	if a.Block() == b.Block() {
		return slices.Index(a.Block().Instrs, a) < slices.Index(b.Block().Instrs, b)
	}
	return a.Block().Dominates(b.Block())
}

func agentTrimRepo(s string) string {
	if i := strings.Index(s, "packages/"); i >= 0 {
		if j := strings.LastIndex(s[:i], " "); j >= 0 {
			return s[:j+1] + s[i:]
		}
		if strings.HasPrefix(s, "/") {
			return s[i:]
		}
	}
	return s
}

func agentStdio(v ssa.Value) bool {
	switch x := v.(type) {
	case *ssa.UnOp:
		if g, ok := x.X.(*ssa.Global); ok && x.Op == token.MUL && g.Pkg != nil && g.Pkg.Pkg.Path() == "os" && (g.Name() == "Stdin" || g.Name() == "Stdout") {
			return true
		}
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			f, _ := callTarget(call.Common())
			if f == nil {
				return false
			}
			switch packagePath(f) + "." + receiver(f) + "." + f.Name() {
			case "os/exec.Cmd.StdinPipe", "os/exec.Cmd.StdoutPipe", "os..Pipe":
				return true
			}
		}
	}
	return false
}

func (aw *agentWire) agentCobraStdin(r *reader, v ssa.Value) bool {
	call, ok := v.(*ssa.Call)
	if !ok {
		return false
	}
	f, _ := callTarget(call.Common())
	if packagePath(f) != "github.com/spf13/cobra" || receiver(f) != "Command" || f.Name() != "InOrStdin" {
		return false
	}
	if aw.cobraStdin != nil {
		return *aw.cobraStdin
	}
	all := true
	for _, c := range aw.w.calls {
		g, args := callTarget(c.Common())
		if packagePath(g) != "github.com/spf13/cobra" || receiver(g) != "Command" || g.Name() != "SetIn" || len(args) != 1 {
			continue
		}
		stdio := false
		r.agentBack(vb{args[0], nil}, agentStdioDepth, map[vb]bool{}, func(b vb) bool {
			if agentStdio(b.v) {
				stdio = true
			}
			return !stdio
		})
		if !stdio {
			all = false
			break
		}
	}
	aw.cobraStdin = &all
	return all
}

func (aw *agentWire) streamOf(r *reader, x ssa.Value, fn *ssa.Function) (string, string) {
	if aw.agentReachesStdio(r, x) {
		return agentStoreStdio, "the frames go over a process's standard input or output"
	}
	if store, how, ok := aw.agentRelayStore(r, x); ok {
		return store, how
	}
	var first *ssa.Call
	var firstFrame ssa.Value
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			nw, ok := ins.(*ssa.Call)
			if !ok || aw.protocolCall(nw.Common()) != "NewWriter" || len(nw.Common().Args) == 0 || agentStreamKey(nw.Common().Args[0]) != agentStreamKey(x) {
				continue
			}
			writers := []ssa.Value{nw}
			for _, ref := range referrers(nw) {
				if st, ok := ref.(*ssa.Store); ok && st.Val == nw {
					if a, ok := st.Addr.(*ssa.Alloc); ok {
						for _, use := range referrers(a) {
							if u, ok := use.(*ssa.UnOp); ok && u.Op == token.MUL {
								writers = append(writers, u)
							}
						}
					}
				}
			}
			for _, wv := range writers {
				for _, ref := range referrers(wv) {
					wf, ok := ref.(*ssa.Call)
					if !ok || len(wf.Common().Args) < 2 || wf.Common().Args[0] != wv || !strings.HasPrefix(aw.protocolCall(wf.Common()), "Writer.WriteFrame") {
						continue
					}
					if first == nil || wf.Pos() < first.Pos() {
						first, firstFrame = wf, wf.Common().Args[len(wf.Common().Args)-1]
					}
				}
			}
		}
	}
	if first == nil {
		return "", "no frame written first on the byte stream in " + shortFunc(fn)
	}
	var names []string
	r.agentBack(vb{firstFrame, nil}, 4, map[vb]bool{}, func(b vb) bool {
		if mi, ok := b.v.(*ssa.MakeInterface); ok {
			if name := aw.frameNameOf(mi.X.Type()); name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
			return false
		}
		if name := aw.frameNameOf(b.v.Type()); name != "" && !slices.Contains(names, name) {
			names = append(names, name)
			return false
		}
		return true
	})
	if len(names) == 1 && aw.hellos[names[0]] {
		return agentStoreOpenedBy + names[0], shortFunc(fn) + " writes the " + names[0] + " frame first on the connection"
	}
	return "", "the frame " + shortFunc(fn) + " writes first on the byte stream is not a hello (" + strings.Join(names, ", ") + ")"
}

func agentStreamKey(v ssa.Value) ssa.Value {
	v = peel(v)
	if u, ok := v.(*ssa.UnOp); ok && u.Op == token.MUL {
		if a, ok := u.X.(*ssa.Alloc); ok {
			return a
		}
	}
	return v
}

func (aw *agentWire) helloBranch(ins ssa.Instruction) string {
	for _, b := range ins.Parent().Blocks {
		for _, other := range b.Instrs {
			ta, ok := other.(*ssa.TypeAssert)
			if !ok || !ta.CommaOk {
				continue
			}
			name := aw.frameNameOf(ta.AssertedType)
			if !aw.hellos[name] {
				continue
			}
			for _, ref := range referrers(ta) {
				x, ok := ref.(*ssa.Extract)
				if !ok || x.Index != 1 {
					continue
				}
				for _, use := range referrers(x) {
					if iff, ok := use.(*ssa.If); ok && iff.Cond == x && len(iff.Block().Succs) == 2 {
						then := iff.Block().Succs[0]
						if then.Dominates(ins.Block()) {
							return name
						}
					}
				}
			}
		}
	}
	return ""
}

func (aw *agentWire) writerStore(starts []vb, at ssa.Instruction) (string, string) {
	r := aw.w.reader(nil)
	var stores, hows, whys []string
	add := func(store, how string) {
		if store != "" && !slices.Contains(stores, store) {
			stores, hows = append(stores, store), append(hows, how)
		}
	}
	for _, start := range starts {
		r.agentBack(start, agentBackDepth, map[vb]bool{}, func(b vb) bool {
			switch x := b.v.(type) {
			case *ssa.UnOp:
				if fa, ok := x.X.(*ssa.FieldAddr); ok && x.Op == token.MUL && aw.isWriter(x.Type()) {
					if store, how := aw.endpointStore(namedOf(fa.X.Type())); store != "" {
						add(store, how)
						return false
					}
				}
			case *ssa.Field:
				if aw.isWriter(x.Type()) {
					if store, how := aw.endpointStore(namedOf(x.X.Type())); store != "" {
						add(store, how)
						return false
					}
				}
			case *ssa.Call:
				if aw.protocolCall(x.Common()) == "NewWriter" && len(x.Common().Args) > 0 {
					store, how := aw.streamOf(r, x.Common().Args[0], x.Parent())
					if store != "" {
						add(store, how)
					} else {
						whys = append(whys, how)
					}
					return false
				}
			}
			return true
		})
	}
	if len(stores) == 0 && at != nil {
		if name := aw.helloBranch(at); name != "" {
			return agentStoreOpenedBy + name, "the write runs only after a type test took the connection's " + name + " frame"
		}
	}
	switch len(stores) {
	case 1:
		return stores[0], hows[0]
	case 0:
		slices.Sort(whys)
		return "", strings.Join(slices.Compact(whys), "; ")
	}
	return "", "the writer can be on several connections: " + strings.Join(stores, ", ")
}

func (aw *agentWire) readStore(ta *ssa.TypeAssert, name string) (string, string) {
	if aw.hellos[name] {
		return agentStoreOpenedBy + name, "the " + name + " frame opens the connection"
	}
	if store, how := aw.endpointStore(agentReceiverType(ta.Parent())); store != "" {
		return store, how
	}
	if name := aw.helloBranch(ta); name != "" {
		return agentStoreOpenedBy + name, "the test runs only after a type test took the connection's " + name + " frame"
	}
	r := aw.w.reader(nil)
	var stores, hows, whys []string
	r.agentBack(vb{ta.X, nil}, agentBackDepth, map[vb]bool{}, func(b vb) bool {
		call, ok := b.v.(*ssa.Call)
		if !ok {
			if x, isExtract := b.v.(*ssa.Extract); isExtract {
				call, ok = x.Tuple.(*ssa.Call)
			}
		}
		if !ok || aw.protocolCall(call.Common()) != "Decode" || len(call.Common().Args) == 0 {
			return true
		}
		r.agentBack(vb{call.Common().Args[0], b.e}, agentBackDepth, map[vb]bool{}, func(l vb) bool {
			var read *ssa.Call
			switch x := l.v.(type) {
			case *ssa.Extract:
				read, _ = x.Tuple.(*ssa.Call)
			case *ssa.Call:
				read = x
			}
			if read == nil || !(strings.HasPrefix(aw.protocolCall(read.Common()), "Reader.ReadLine") || agentBufioRead(read.Common())) || len(read.Common().Args) == 0 {
				return true
			}
			r.agentBack(vb{read.Common().Args[0], l.e}, agentBackDepth, map[vb]bool{}, func(rd vb) bool {
				nr, ok := rd.v.(*ssa.Call)
				if !ok || !(aw.protocolCall(nr.Common()) == "NewReader" || agentBufioReader(nr.Common())) || len(nr.Common().Args) == 0 {
					return true
				}
				store, how := aw.streamOf(r, nr.Common().Args[0], nr.Parent())
				if store != "" && !slices.Contains(stores, store) {
					stores, hows = append(stores, store), append(hows, how)
				} else if store == "" {
					whys = append(whys, how)
				}
				return false
			})
			return false
		})
		return false
	})
	switch len(stores) {
	case 1:
		return stores[0], hows[0]
	case 0:
		slices.Sort(whys)
		if len(whys) == 0 {
			return "", "the reading does not find the reader the frame was read with"
		}
		return "", strings.Join(slices.Compact(whys), "; ")
	}
	return "", "the frame can come from several connections: " + strings.Join(stores, ", ")
}

func agentBufioRead(c *ssa.CallCommon) bool {
	f, _ := callTarget(c)
	return packagePath(f) == "bufio" && receiver(f) == "Reader" && (f.Name() == "ReadBytes" || f.Name() == "ReadSlice")
}

func agentBufioReader(c *ssa.CallCommon) bool {
	f, _ := callTarget(c)
	return packagePath(f) == "bufio" && receiver(f) == "" && (f.Name() == "NewReader" || f.Name() == "NewReaderSize")
}

func (aw *agentWire) marshalSink(call ssa.CallInstruction) ([]vb, bool) {
	res := call.Value()
	if res == nil {
		return nil, false
	}
	var starts []vb
	found := false
	seen := map[ssa.Value]bool{}
	var walk func(v ssa.Value, depth int)
	walk = func(v ssa.Value, depth int) {
		if v == nil || seen[v] || depth > 4 || len(seen) > 4000 {
			return
		}
		seen[v] = true
		for _, ref := range referrers(v) {
			switch ins := ref.(type) {
			case *ssa.Extract:
				if ins.Index == 0 {
					walk(ins, depth)
				}
			case *ssa.Store:
				if ins.Val != v {
					continue
				}
				switch addr := ins.Addr.(type) {
				case *ssa.IndexAddr:
					walk(addr.X, depth)
				case *ssa.Alloc:
					walk(addr, depth)
				}
			case *ssa.UnOp:
				if ins.Op == token.MUL {
					walk(ins, depth)
				}
			case *ssa.Slice, *ssa.Phi, *ssa.MakeInterface, *ssa.ChangeType, *ssa.Convert:
				walk(ins.(ssa.Value), depth)
			case *ssa.Return:
				index := slices.Index(ins.Results, v)
				if index < 0 {
					continue
				}
				for _, site := range aw.ix.callers(ins.Parent()) {
					if r := site.Value(); r != nil {
						if len(ins.Results) == 1 {
							walk(r, depth+1)
						}
						for _, use := range referrers(r) {
							if x, ok := use.(*ssa.Extract); ok && x.Index == index && len(ins.Results) > 1 {
								walk(x, depth+1)
							}
						}
					}
				}
			case ssa.CallInstruction:
				c := ins.Common()
				if b, ok := c.Value.(*ssa.Builtin); ok && b.Name() == "append" {
					if v, ok := ins.(ssa.Value); ok {
						walk(v, depth)
					}
					continue
				}
				if strings.HasPrefix(aw.protocolCall(c), "Writer.") {
					found = true
					if len(c.Args) > 0 {
						starts = append(starts, vb{c.Args[0], nil})
					}
					continue
				}
				recv := c.Value
				if !c.IsInvoke() {
					if callee := c.StaticCallee(); callee != nil && callee.Signature.Recv() != nil && len(c.Args) > 0 {
						recv = c.Args[0]
					} else {
						recv = nil
					}
				}
				if recv != nil && slices.Contains(c.Args, v) {
					if n := namedOf(recv.Type()); n != nil {
						if st, ok := n.Underlying().(*types.Struct); ok {
							for i := range st.NumFields() {
								if aw.isWriter(st.Field(i).Type()) {
									found = true
									for _, s := range aw.ix.fieldStores[st.Field(i).Origin()] {
										starts = append(starts, vb{s, nil})
									}
								}
							}
						}
					}
				}
				if callee := c.StaticCallee(); callee != nil && len(callee.Blocks) > 0 && len(callee.Params) == len(c.Args) {
					for i, arg := range c.Args {
						if arg == v {
							walk(callee.Params[i], depth+1)
						}
					}
				}
			}
		}
	}
	walk(res, 0)
	return starts, found
}

func (aw *agentWire) sendWaits(send ssa.CallInstruction, chain []ssa.CallInstruction, name string) bool {
	steps := append([]ssa.CallInstruction{send}, chain...)
	for _, at := range steps {
		if aw.waitsAfter(at, aw.hellos[name]) {
			return true
		}
	}
	return false
}

func (aw *agentWire) waitsAfter(at ssa.Instruction, hello bool) bool {
	waits := func(ins ssa.Instruction) bool {
		switch x := ins.(type) {
		case *ssa.UnOp:
			if x.Op == token.ARROW {
				return aw.frameElem(x.X)
			}
		case *ssa.Select:
			for _, st := range x.States {
				if st.Dir == types.RecvOnly && aw.frameElem(st.Chan) {
					return true
				}
			}
		case ssa.CallInstruction:
			if hello {
				return aw.reads(x.Common(), 1)
			}
		}
		return false
	}
	block := at.Block()
	for _, ins := range block.Instrs[slices.Index(block.Instrs, at)+1:] {
		if waits(ins) {
			return true
		}
	}
	seen := map[*ssa.BasicBlock]bool{block: true}
	queue := slices.Clone(block.Succs)
	for len(queue) > 0 {
		b := queue[0]
		queue = queue[1:]
		if seen[b] || b.Dominates(block) {
			continue
		}
		seen[b] = true
		for _, ins := range b.Instrs {
			if waits(ins) {
				return true
			}
		}
		queue = append(queue, b.Succs...)
	}
	return false
}

func (aw *agentWire) frameElem(ch ssa.Value) bool {
	c, ok := ch.Type().Underlying().(*types.Chan)
	return ok && aw.protocolOf(c.Elem()) != nil
}

func (aw *agentWire) reads(c *ssa.CallCommon, depth int) bool {
	switch aw.protocolCall(c) {
	case "Decode", "Reader.ReadLine":
		return true
	}
	callee := c.StaticCallee()
	if depth == 0 || callee == nil {
		return false
	}
	for _, b := range callee.Blocks {
		for _, ins := range b.Instrs {
			if call, ok := ins.(ssa.CallInstruction); ok && aw.reads(call.Common(), depth-1) {
				return true
			}
		}
	}
	return false
}
