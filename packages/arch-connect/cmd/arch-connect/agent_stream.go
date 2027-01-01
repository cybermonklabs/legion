package main

import (
	"fmt"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type frameProtocol struct {
	iface *types.Named
	pkg   string
	store string
}

type frameIndex struct {
	protocols []*frameProtocol
	names     map[string]string
}

const (
	frameSendMethods = "WriteFrame WriteFrameContext"
	frameTraceDepth  = 12
)

func (w *world) frameProtocols() []*frameProtocol {
	ix := w.agentIndex()
	seen := map[*ssa.Package]bool{}
	var out []*frameProtocol
	for _, fn := range ix.funcs {
		if fn.Pkg == nil || seen[fn.Pkg] {
			continue
		}
		seen[fn.Pkg] = true
		for _, m := range fn.Pkg.Members {
			t, ok := m.(*ssa.Type)
			if !ok {
				continue
			}
			named, ok := types.Unalias(t.Type()).(*types.Named)
			if !ok {
				continue
			}
			iface, ok := named.Underlying().(*types.Interface)
			if !ok || iface.NumMethods() != 1 || iface.Method(0).Name() != "FrameType" {
				continue
			}
			sig := iface.Method(0).Type().(*types.Signature)
			if sig.Params().Len() != 0 || sig.Results().Len() != 1 || !isString(sig.Results().At(0).Type()) {
				continue
			}
			out = append(out, &frameProtocol{iface: named, pkg: fn.Pkg.Pkg.Path(), store: fn.Pkg.Pkg.Name()})
		}
	}
	slices.SortFunc(out, func(a, b *frameProtocol) int { return strings.Compare(a.pkg, b.pkg) })
	return out
}

func (p *frameProtocol) implementedBy(t types.Type) bool {
	if t == nil || types.IsInterface(t) {
		return false
	}
	return types.Implements(t, p.iface.Underlying().(*types.Interface))
}

func (p *frameProtocol) isFrameValue(t types.Type) bool {
	return types.Identical(t, p.iface) || p.implementedBy(t)
}

func (w *world) frameName(fx *frameIndex, t types.Type) string {
	key := types.TypeString(t, nil)
	if name, ok := fx.names[key]; ok {
		return name
	}
	fx.names[key] = ""
	ix := w.agentIndex()
	if len(ix.funcs) == 0 {
		return ""
	}
	prog := ix.funcs[0].Prog
	sel := prog.MethodSets.MethodSet(t).Lookup(nil, "FrameType")
	if sel == nil {
		if obj, _, _ := types.LookupFieldOrMethod(t, true, nil, "FrameType"); obj != nil {
			sel = prog.MethodSets.MethodSet(t).Lookup(obj.Pkg(), "FrameType")
		}
	}
	if sel == nil {
		return ""
	}
	fn := prog.MethodValue(sel)
	if fn == nil {
		return ""
	}
	r := w.reader(nil)
	var names []string
	for _, ret := range r.returns(fn, nil) {
		if len(ret.Results) != 1 {
			continue
		}
		for _, p := range r.str(vb{ret.Results[0], nil}) {
			s, ok := p.constant()
			if !ok {
				return ""
			}
			names = append(names, s)
		}
	}
	slices.Sort(names)
	if names = slices.Compact(names); len(names) == 1 {
		fx.names[key] = names[0]
	}
	return fx.names[key]
}

type frameOrigin struct {
	typ types.Type
	why string
}

func (r *reader) frameOrigins(b vb, p *frameProtocol, consumed *[]*hole, depth int) []frameOrigin {
	v := b.v
	if x, ok := b.e.lookup(v); ok {
		return r.frameOrigins(x, p, consumed, depth)
	}
	switch x := v.(type) {
	case *ssa.MakeInterface:
		if p.implementedBy(x.X.Type()) {
			return []frameOrigin{{typ: x.X.Type()}}
		}
		return r.frameOrigins(vb{x.X, b.e}, p, consumed, depth)
	case *ssa.ChangeInterface:
		return r.frameOrigins(vb{x.X, b.e}, p, consumed, depth)
	case *ssa.ChangeType:
		return r.frameOrigins(vb{x.X, b.e}, p, consumed, depth)
	case *ssa.Parameter:
		if x.Parent() == r.root {
			*consumed = append(*consumed, &hole{what: "parameter " + x.Name() + " of " + shortFunc(x.Parent()), param: x})
			return []frameOrigin{{why: fmt.Sprintf("parameter %s of %s", x.Name(), shortFunc(x.Parent()))}}
		}
	}
	if p.implementedBy(v.Type()) {
		return []frameOrigin{{typ: v.Type()}}
	}
	if depth == 0 {
		return []frameOrigin{{why: "a frame value past the reading depth"}}
	}
	leave, ok := r.enter(vb{v, b.e})
	if !ok {
		return []frameOrigin{{why: "a frame value that depends on itself"}}
	}
	defer leave()
	from, why, ok := r.flow(vb{v, b.e})
	if !ok {
		return []frameOrigin{{why: "a frame value computed at run time (" + strings.TrimPrefix(fmt.Sprintf("%T", v), "*ssa.") + ")"}}
	}
	if len(from) == 0 {
		return []frameOrigin{{why: why}}
	}
	var out []frameOrigin
	for _, f := range from {
		for _, o := range r.frameOrigins(f, p, consumed, depth-1) {
			if !slices.Contains(out, o) {
				out = append(out, o)
			}
		}
	}
	return out
}

type frameSend struct {
	call    ssa.CallInstruction
	frame   ssa.Value
	p       *frameProtocol
	api     string
	writers []vb
}

func frameSendOf(call ssa.CallInstruction, protocols []*frameProtocol, aw *agentWire) (frameSend, bool) {
	fn := call.Parent()
	if fn.Pkg == nil {
		return frameSend{}, false
	}
	f, args := callTarget(call.Common())
	if f == nil {
		return frameSend{}, false
	}
	for _, p := range protocols {
		if fn.Pkg.Pkg.Path() == p.pkg {
			continue
		}
		switch {
		case packagePath(f) == p.pkg && slices.Contains(strings.Fields(frameSendMethods), f.Name()):
			for _, a := range args {
				if types.Identical(a.Type(), p.iface) || p.implementedBy(a.Type()) {
					return frameSend{call, a, p, p.store + "." + receiver(f) + "." + f.Name(), []vb{{call.Common().Args[0], nil}}}, true
				}
			}
		case packagePath(f) == "encoding/json" && (f.Name() == "Marshal" || f.Name() == "Encode" && receiver(f) == "Encoder"):
			if len(args) == 0 {
				continue
			}
			a := args[0]
			mi, ok := a.(*ssa.MakeInterface)
			if !ok || !p.isFrameValue(mi.X.Type()) {
				continue
			}
			writers, toWire := aw.marshalSink(call)
			if !toWire {
				continue
			}
			return frameSend{call, a, p, "json." + f.Name() + " of a " + p.store + " frame, whose bytes go to a frame writer", writers}, true
		}
	}
	return frameSend{}, false
}

type frameReceive struct {
	w     *world
	name  string
	p     *frameProtocol
	at    end
	to    end
	fn    *ssa.Function
	typ   types.Type
	store string
	how   string
}

func (w *world) frameReceives(fx *frameIndex, aw *agentWire) []frameReceive {
	ix := w.agentIndex()
	var out []frameReceive
	for _, fn := range ix.funcs {
		if fn.Pkg == nil {
			continue
		}
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				ta, ok := ins.(*ssa.TypeAssert)
				if !ok {
					continue
				}
				for _, p := range fx.protocols {
					if fn.Pkg.Pkg.Path() == p.pkg || !types.Identical(ta.X.Type(), p.iface) || !p.implementedBy(ta.AssertedType) {
						continue
					}
					name := w.frameName(fx, ta.AssertedType)
					if name == "" {
						continue
					}
					if ok, _ := aw.isReceive(ta); !ok {
						continue
					}
					at, ok := w.nodeSite(fn, ta.Pos(), fn.String())
					if !ok {
						continue
					}
					to, ok := w.functionSite(fn.Pos(), fn.String(), fn)
					if !ok {
						to = at
					}
					store, how := aw.readStore(ta, name)
					out = append(out, frameReceive{w: w, name: name, p: p, at: at, to: to, fn: fn, typ: ta.AssertedType, store: store, how: how})
				}
			}
		}
	}
	return out
}

func streamRows(worlds ...*world) []row {
	var rows []row
	type receiveKey struct{ store, name string }
	receives := map[receiveKey][]frameReceive{}
	type sendAt struct {
		w     *world
		aw    *agentWire
		send  frameSend
		store string
		how   string
		reads []lift[frameOrigin]
	}
	var sends []sendAt
	indexes := map[*world]*frameIndex{}
	wires := map[*world]*agentWire{}
	byEndpoint := map[*types.Named][]string{}
	for _, w := range worlds {
		fx := &frameIndex{protocols: w.frameProtocols(), names: map[string]string{}}
		indexes[w] = fx
		if len(fx.protocols) == 0 {
			continue
		}
		aw := w.agentWireFor(fx)
		wires[w] = aw
		for _, rc := range w.frameReceives(fx, aw) {
			k := receiveKey{rc.store, rc.name}
			receives[k] = append(receives[k], rc)
			if t := agentReceiverType(rc.fn); t != nil && rc.store != "" && !slices.Contains(byEndpoint[t], rc.store) {
				byEndpoint[t] = append(byEndpoint[t], rc.store)
			}
		}
		for _, call := range w.calls {
			s, ok := frameSendOf(call, fx.protocols, aw)
			if !ok {
				continue
			}
			store, how := aw.writerStore(s.writers, call)
			reads := liftRead(w, call.Parent(), func(r *reader, e *env) ([]frameOrigin, []*hole) {
				var consumed []*hole
				return r.frameOrigins(vb{s.frame, e}, s.p, &consumed, frameTraceDepth), consumed
			})
			sends = append(sends, sendAt{w, aw, s, store, how, reads})
		}
	}
	for i, s := range sends {
		if s.store != "" {
			continue
		}
		t := agentReceiverType(s.send.call.Parent())
		if stores := byEndpoint[t]; t != nil && len(stores) == 1 {
			sends[i].store = stores[0]
			sends[i].how = "the writer is not traced to its connection (" + s.how + "); the " + types.TypeString(t, shortQualifier) + " endpoint that writes it takes frames only on the " + stores[0]
		}
	}
	for _, w := range worlds {
		ix := w.agentIndex()
		interest := map[*ssa.Function]bool{}
		for _, list := range receives {
			for _, rc := range list {
				interest[rc.fn] = true
			}
		}
		for _, s := range sends {
			if s.w != w {
				continue
			}
			for _, rd := range s.reads {
				interest[anchorOf(w, s.send.call, rd.chain).fn] = true
			}
		}
		ix.reachBinaries(interest)
	}
	keys := make([]receiveKey, 0, len(receives))
	for k := range receives {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b receiveKey) int { return strings.Compare(a.store+" "+a.name, b.store+" "+b.name) })
	for _, k := range keys {
		for _, rc := range receives[k] {
			how := "a type switch case or type assertion on a " + rc.p.store + "." + rc.p.iface.Obj().Name() + " value that came from the connection takes the " + types.TypeString(rc.typ, shortQualifier) + " frame"
			if rc.store == "" {
				how += "; the connection is not found: " + rc.how
			} else {
				how += "; " + rc.how
			}
			how += "; " + runsIn(rc.w.agentIndex().binaries[rc.fn])
			rows = append(rows, row{Kind: kindStream, Name: rc.name, From: []end{rc.at}, To: []end{rc.to},
				Join: join{"call", "the case's function handles the frame"},
				Via:  []via{{Medium: "stream", Store: rc.store, Name: rc.name, Role: "receive", How: how}}})
		}
	}
	type pendingTo struct {
		i     int
		key   receiveKey
		pkg   *ssa.Package
		guard agentGuard
	}
	var pending []pendingTo
	sent := map[*world]map[string]map[string]agentSent{}
	for _, s := range sends {
		fx := indexes[s.w]
		ix := s.w.agentIndex()
		for _, rd := range s.reads {
			a := anchorOf(s.w, s.send.call, rd.chain)
			if !a.ok {
				continue
			}
			byName := map[string][]frameOrigin{}
			var names []string
			for _, o := range rd.found {
				name := ""
				if o.typ != nil {
					name = s.w.frameName(fx, o.typ)
				}
				if _, ok := byName[name]; !ok {
					names = append(names, name)
				}
				byName[name] = append(byName[name], o)
			}
			slices.Sort(names)
			for _, name := range names {
				var how []string
				how = append(how, s.send.api)
				var open string
				for _, o := range byName[name] {
					if o.typ != nil {
						how = append(how, "the frame is a "+types.TypeString(o.typ, shortQualifier))
					} else if open == "" {
						open = "the frame type is not a constant the reading finds: " + o.why
					}
				}
				if name == "" && open == "" {
					open = "the frame's FrameType returns a run-time value"
				}
				if s.store != "" {
					how = append(how, s.how)
				}
				how = append(how, rd.notes...)
				if c := chainWords(rd.chain); c != "" {
					how = append(how, strings.TrimPrefix(c, "; "))
				}
				how = append(how, runsIn(ix.binaries[a.fn]))
				v := via{Medium: "stream", Store: s.store, Role: "send", Name: name, How: strings.Join(slices.Compact(how), "; ")}
				v.Waits = name != "" && s.aw.sendWaits(s.send.call, rd.chain, name)
				r := row{Kind: kindStream, Name: name, From: []end{a.at}, Join: join{"name", "frame type " + name + " on the " + s.store}, Via: []via{v}}
				switch {
				case name == "":
					v.Name, v.Open = "*", open
					r.Name, r.Via = "*", []via{v}
					r.To = openEnd{open}
					r.Join.By = "call"
					rows = append(rows, r)
					continue
				case s.store == "":
					v.Open = "the connection the frame is written on is not found: " + s.how
					r.Via = []via{v}
					r.To = openEnd{v.Open}
					r.Join.By = "call"
					rows = append(rows, r)
					continue
				}
				guard := ix.agentGuards().at(a.ins, 0)
				pending = append(pending, pendingTo{len(rows), receiveKey{s.store, name}, a.fn.Pkg, guard})
				rows = append(rows, r)
				if sent[s.w] == nil {
					sent[s.w] = map[string]map[string]agentSent{}
				}
				if sent[s.w][s.store] == nil {
					sent[s.w][s.store] = map[string]agentSent{}
				}
				one := sent[s.w][s.store][name]
				one.typ = byName[name][0].typ
				if !slices.Contains(one.pkgs, a.fn.Pkg) {
					one.pkgs = append(one.pkgs, a.fn.Pkg)
				}
				one.guards = append(one.guards, guard)
				sent[s.w][s.store][name] = one
			}
		}
	}
	var passes []agentPass
	for _, w := range worlds {
		if aw := wires[w]; aw != nil {
			passes = append(passes, aw.agentPasses(sent[w])...)
		}
	}
	for _, p := range passes {
		ix := p.w.agentIndex()
		ix.reachBinaries(map[*ssa.Function]bool{p.fn: true})
		receives[receiveKey{p.in, p.name}] = append(receives[receiveKey{p.in, p.name}], frameReceive{w: p.w, name: p.name, at: p.at, to: p.to, fn: p.fn, store: p.in, how: p.how})
		rows = append(rows, row{Kind: kindStream, Name: p.name, From: []end{p.at}, To: []end{p.to},
			Join: join{"call", "the relay's function takes the frame and passes it on"},
			Via:  []via{{Medium: "stream", Store: p.in, Name: p.name, Role: "receive", How: p.how + "; " + runsIn(ix.binaries[p.fn])}}})
	}
	for _, p := range passes {
		for _, o := range p.outs {
			pending = append(pending, pendingTo{len(rows), receiveKey{o.store, p.name}, p.fn.Pkg, p.guard})
			rows = append(rows, row{Kind: kindStream, Name: p.name, From: []end{o.sent}, Join: join{"name", "frame type " + p.name + " on the " + o.store},
				Via: []via{{Medium: "stream", Store: o.store, Name: p.name, Role: "send", How: o.how + "; " + runsIn(p.w.agentIndex().binaries[p.fn])}}})
		}
	}
	for _, pd := range pending {
		rows[pd.i].To = openEnd{"no package other than the sender's takes the " + pd.key.name + " frame on the " + pd.key.store}
		ends, notes := agentTakers(receives[pd.key], pd.pkg, pd.guard)
		if len(notes) > 0 {
			rows[pd.i].Via[0].How += "; " + strings.Join(notes, "; ")
		}
		switch {
		case len(ends) > 0:
			rows[pd.i].To = ends
		case len(notes) > 0:
			rows[pd.i].To = openEnd{"no taker of the " + pd.key.name + " frame on the " + pd.key.store + " runs where it is sent: " + strings.Join(notes, "; ")}
		}
	}
	return rows
}

func agentTakers(list []frameReceive, sender *ssa.Package, sent agentGuard) ([]end, []string) {
	var ends []end
	var notes []string
	for _, rc := range list {
		if rc.fn.Pkg == sender {
			continue
		}
		if len(sent) > 0 {
			started, progs := rc.w.agentIndex().agentGuards().programOf(rc.fn)
			if tn, ok := agentDisjoint(sent, started); ok {
				notes = append(notes, fmt.Sprintf("the case at %s:%d does not take it: the frame is sent only when %s, and %s starts only when %s",
					rc.at.File, rc.at.Line, agentGuardWords(sent, tn), strings.Join(progs, " and "), agentGuardWords(started, tn)))
				continue
			}
		}
		ends = append(ends, rc.at)
	}
	return ends, notes
}

type anchored struct {
	at  end
	fn  *ssa.Function
	ins ssa.CallInstruction
	ok  bool
}

func anchorOf(w *world, call ssa.CallInstruction, chain []ssa.CallInstruction) anchored {
	for k := len(chain) - 1; k >= 0; k-- {
		if at, ok := w.callSite(chain[k]); ok {
			return anchored{at, chain[k].Parent(), chain[k], true}
		}
	}
	at, ok := w.callSite(call)
	return anchored{at, call.Parent(), call, ok}
}

func shortQualifier(p *types.Package) string { return p.Name() }
