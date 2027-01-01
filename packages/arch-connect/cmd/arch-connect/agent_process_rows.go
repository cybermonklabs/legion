package main

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const corev1Pkg = "k8s.io/api/core/v1"

type startSite struct {
	w     *world
	fn    *ssa.Function
	at    end
	api   string
	reads []reading
	waits bool
	fixed bool
	words []ssa.Value
}

func (w *world) startReadings() []startSite {
	var out []startSite
	for _, call := range w.calls {
		f, args := callTarget(call.Common())
		api, ok := startAPI(f)
		if !ok || api.program >= len(args) || api.argv >= len(args) {
			continue
		}
		at, ok := w.callSite(call)
		if !ok {
			continue
		}
		program, list := args[api.program], args[api.argv]
		ownWord := agentWordZeroOf(program, list) && !api.argv0
		reads := w.lifted(call.Parent(), func(r *reader, e *env) ([]started, []*hole) {
			if ownWord {
				return agentFormStarts(r.list(vb{peel(list).(*ssa.Slice).X, e}))
			}
			programs := r.str(vb{program, e})
			r.budget = readBudget
			full, dropped := r.list(vb{list, e}), 0
			if cut, ok := peel(list).(*ssa.Slice); ok && cut.High == nil && !api.argv0 {
				if c, isConst := cut.Low.(*ssa.Const); isConst && c.Value != nil && c.Value.ExactString() == "1" {
					full, dropped = r.list(vb{cut.X, e}), 1
				}
			}
			if api.argv0 {
				dropped = 1
			}
			var lists []words
			name := ""
			var names []string
			for _, ws := range full {
				cut, ok := dropWords(ws, dropped)
				if !ok {
					cut = words{{spread: cutHole(ws, "an argument list whose first word is a run-time value")}}
				}
				lists = append(lists, cut)
				if dropped == 1 && len(ws) > 0 && ws[0].spread == nil {
					if s, ok := ws[0].word.constant(); ok && s != "" {
						names = append(names, s)
					}
				}
			}
			slices.Sort(names)
			if names = slices.Compact(names); len(names) == 1 {
				name = names[0]
			}
			return startsOf(programs, r.unionWords(lists), name)
		})
		out = append(out, startSite{w: w, fn: call.Parent(), at: at, api: fmt.Sprintf("argument %d of %s", api.program+1, api.api), reads: reads,
			waits: agentCommandWaits(w, call), words: []ssa.Value{list}})
	}
	return out
}

func agentWordZeroOf(program, list ssa.Value) bool {
	cut, ok := peel(list).(*ssa.Slice)
	if !ok || cut.High != nil {
		return false
	}
	if c, isConst := cut.Low.(*ssa.Const); !isConst || c.Value == nil || c.Value.ExactString() != "1" {
		return false
	}
	load, ok := peel(program).(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return false
	}
	ia, ok := load.X.(*ssa.IndexAddr)
	if !ok || !agentSameList(ia.X, cut.X) {
		return false
	}
	c, ok := ia.Index.(*ssa.Const)
	return ok && c.Value != nil && c.Value.ExactString() == "0"
}

func agentSameList(a, b ssa.Value) bool {
	if a == b {
		return true
	}
	switch x := a.(type) {
	case *ssa.Field:
		y, ok := b.(*ssa.Field)
		return ok && x.X == y.X && x.Field == y.Field
	case *ssa.UnOp:
		y, ok := b.(*ssa.UnOp)
		if !ok || x.Op != token.MUL || y.Op != token.MUL {
			return false
		}
		fx, okx := x.X.(*ssa.FieldAddr)
		fy, oky := y.X.(*ssa.FieldAddr)
		return okx && oky && fx.X == fy.X && fx.Field == fy.Field && x.Block() == y.Block()
	}
	return false
}

func agentFormStarts(forms []words) ([]started, []*hole) {
	var found []started
	var consumed []*hole
	for _, ws := range forms {
		if len(ws) == 0 {
			continue
		}
		program, rest := ws[0].word, words(slices.Clone(ws[1:]))
		if s := ws[0].spread; s != nil {
			h := &hole{what: fmt.Sprintf("word 0 of a list built at run time (%s)", s.what), param: s.param}
			if s.agentFrom() {
				h.entry, h.frame, h.from, h.entryWord = s.entry, s.frame, s.from, s.entryWord
			}
			program = phrase{{hole: h}}
			rest = words{{spread: cutHole(ws, "an argument list whose first word is a run-time value")}}
		}
		s, c := startsOf([]phrase{program}, []words{rest}, "")
		found = append(found, s...)
		consumed = append(consumed, c...)
	}
	return found, consumed
}

func startsOf(programs []phrase, lists []words, dropped string) ([]started, []*hole) {
	var found []started
	var consumed []*hole
	for _, p := range programs {
		if s, ok := p.constant(); ok && s == "" {
			continue
		}
		var how []string
		if name, _ := programName(p); name == "*" && dropped != "" {
			how = []string{"the program path is a run-time value (" + programHole(p) + "); the first word of the argument list the call cuts it from names it " + dropped}
			consumed = append(consumed, p.holes()...)
			p = textPhrase(dropped)
		}
		for _, ws := range lists {
			s, c := interpret(append(words{{word: p}}, ws...), "", how, 0)
			found = append(found, s...)
			consumed = append(consumed, c...)
		}
	}
	return found, consumed
}

func isContainer(t types.Type) bool {
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == corev1Pkg && named.Obj().Name() == "Container"
}

func localField(a *ssa.Alloc, index int) []ssa.Value {
	var out []ssa.Value
	for _, ptr := range localAliases(a) {
		for _, ref := range referrers(ptr) {
			fa, ok := ref.(*ssa.FieldAddr)
			if !ok || fa.Field != index {
				continue
			}
			for _, use := range referrers(fa) {
				if st, ok := use.(*ssa.Store); ok && st.Addr == fa {
					out = append(out, st.Val)
				}
			}
		}
	}
	return out
}

func localAliases(a *ssa.Alloc) []ssa.Value {
	out := []ssa.Value{a}
	for _, ref := range referrers(a) {
		st, ok := ref.(*ssa.Store)
		if !ok || st.Val != a {
			continue
		}
		cell, ok := st.Addr.(*ssa.Alloc)
		if !ok {
			continue
		}
		cells := []ssa.Value{cell}
		for _, use := range referrers(cell) {
			mc, ok := use.(*ssa.MakeClosure)
			if !ok {
				continue
			}
			fn, _ := mc.Fn.(*ssa.Function)
			for i, b := range mc.Bindings {
				if b == cell && fn != nil && i < len(fn.FreeVars) {
					cells = append(cells, fn.FreeVars[i])
				}
			}
		}
		for _, c := range cells {
			for _, use := range referrers(c) {
				if load, ok := use.(*ssa.UnOp); ok && load.Op == token.MUL {
					out = append(out, load)
				}
			}
		}
	}
	return out
}

func (w *world) containerReadings() []startSite {
	ix := w.agentIndex()
	var out []startSite
	for _, fn := range ix.funcs {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				a, ok := ins.(*ssa.Alloc)
				if !ok || !isContainer(a.Type()) {
					continue
				}
				commands := localField(a, fieldIndex(a.Type(), "Command"))
				if len(commands) == 0 {
					continue
				}
				at, ok := w.nodeSite(fn, a.Pos(), fn.String())
				if !ok {
					continue
				}
				argsValues := localField(a, fieldIndex(a.Type(), "Args"))
				names := localField(a, fieldIndex(a.Type(), "Name"))
				slot, api := agentContainerSlot(w, a), "the Command of a "+corev1Pkg+" Container"
				if slot == "" {
					slot, api = "container", api+"; the generator found no pod spec field (InitContainers or Containers) that this container reaches"
				}
				reads := w.lifted(fn, func(r *reader, e *env) ([]started, []*hole) {
					var consumed []*hole
					var stores []string
					for _, n := range names {
						for _, p := range r.str(vb{n, e}) {
							if s, ok := p.constant(); ok {
								stores = append(stores, s)
							} else {
								consumed = append(consumed, p.holes()...)
							}
						}
					}
					slices.Sort(stores)
					store := "Kubernetes " + slot
					if stores = slices.Compact(stores); len(stores) == 1 {
						store += " " + stores[0]
					}
					var lists []words
					for _, c := range commands {
						for _, ws := range r.list(vb{c, e}) {
							if len(argsValues) == 0 {
								lists = append(lists, ws)
								continue
							}
							for _, av := range argsValues {
								for _, more := range r.list(vb{av, e}) {
									lists = append(lists, append(slices.Clone(ws), more...))
								}
							}
						}
					}
					var found []started
					for _, ws := range lists {
						s, c := interpret(ws, store, []string{"the container's Command"}, 0)
						found = append(found, s...)
						consumed = append(consumed, c...)
					}
					return found, consumed
				})
				out = append(out, startSite{w: w, fn: fn, at: at, api: api, reads: reads, fixed: true, words: append(slices.Clone(commands), argsValues...)})
			}
		}
	}
	return out
}

func (s startSite) anchor(rd reading) (end, *ssa.Function) {
	for k := len(rd.chain) - 1; k >= 0 && !s.fixed; k-- {
		if at, ok := s.w.callSite(rd.chain[k]); ok {
			return at, rd.chain[k].Parent()
		}
	}
	return s.at, s.fn
}

type namedStart struct {
	via      via
	ends     []end
	outside  string
	children []words
}

type agentOutsideEnd struct {
	Thing string `json:"thing"`
}

const agentChildProcess = "child process"

func nameStart(s started, self []string, receivers map[string][]entryPoint) []namedStart {
	program, isSelf := programName(s.program)
	programs := []string{program}
	selfWhy := ""
	if isSelf {
		programs = self
		selfWhy = "the program is this executable, which " + runsIn(self)
		if len(self) == 0 {
			programs = []string{"*"}
		}
	}
	store := s.store
	if store == "" {
		store = agentChildProcess
	}
	var out []namedStart
	for _, prog := range programs {
		if prog == "" || prog == "." || strings.HasPrefix(prog, "-") {
			continue
		}
		tokens := append([]string{prog}, s.words...)
		var matched []entryPoint
		k := len(tokens)
		least := 1
		if prog == "*" {
			least = 2
		}
		bareSkipped := ""
		for ; k >= least && len(matched) == 0; k-- {
			for name, rs := range receivers {
				parts := strings.Fields(name)
				if len(parts) != k || !(prog == "*" || parts[0] == prog) || !slices.Equal(parts[1:], tokens[1:k]) {
					continue
				}
				for _, rc := range rs {
					if rc.bare && len(tokens) > k {
						bareSkipped = rc.binary
						continue
					}
					matched = append(matched, rc)
				}
			}
		}
		k++
		ambiguous := ""
		if prog == "*" && len(matched) > 0 {
			var binaries []string
			for _, m := range matched {
				binaries = append(binaries, m.binary)
			}
			slices.Sort(binaries)
			if binaries = slices.Compact(binaries); len(binaries) > 1 {
				ambiguous = strings.Join(binaries, ", ")
				matched = nil
			}
		}
		var how []string
		if selfWhy != "" {
			how = append(how, selfWhy)
		}
		how = append(how, s.how...)
		if len(matched) > 0 {
			byProg := map[string][]end{}
			for _, m := range matched {
				if !slices.Contains(byProg[m.prog], m.to) {
					byProg[m.prog] = append(byProg[m.prog], m.to)
				}
			}
			progs := make([]string, 0, len(byProg))
			for p := range byProg {
				progs = append(progs, p)
			}
			slices.Sort(progs)
			words := strings.Join(tokens[:k], " ")
			for _, p := range progs {
				h := slices.Clone(how)
				if prog == "*" {
					h = append(h, "the program path is a run-time value ("+programHole(s.program)+"); the words "+strings.Join(s.words[:k-1], " ")+" name a command of only one loaded binary")
				} else if words != p {
					h = append(h, "the words "+words+" start the program "+p)
				}
				ends := byProg[p]
				slices.SortFunc(ends, func(a, b end) int { return strings.Compare(a.File+a.Symbol, b.File+b.Symbol) })
				out = append(out, namedStart{via: via{Medium: "process", Store: store, Name: p, Role: "start", How: strings.Join(h, "; ")}, ends: ends, children: agentChildren(s)})
			}
			continue
		}
		v := via{Medium: "process", Store: store, Role: "start", Name: strings.Join(tokens[:min(len(tokens), 2)], " ")}
		loaded := false
		for name := range receivers {
			if prog != "*" && strings.Fields(name)[0] == prog {
				loaded = true
			}
		}
		switch {
		case s.open != "":
			v.Open = s.open
		case prog == "*" && ambiguous != "":
			v.Open = "the program is a run-time value (" + programHole(s.program) + ") and the words " + strings.Join(s.words, " ") + " name a command of several binaries (" + ambiguous + ")"
		case prog == "*" && len(s.words) == 0:
			v.Open = "the program is a run-time value: " + programHole(s.program)
		case prog == "*":
			v.Open = "the program is a run-time value (" + programHole(s.program) + ") and no command of a loaded binary takes the words " + strings.Join(s.words, " ")
		case bareSkipped != "":
			v.Open = "the binary " + bareSkipped + " runs no cobra command, so which code takes the words " + strings.Join(s.words, " ") + " is not in the data"
		case loaded && len(s.words) == 0:
			v.Open = "the start gives " + prog + " no constant command words (the words after it are run-time values, or none), so which of its commands runs is not in the data"
		case loaded:
			v.Open = "no command of the loaded binary " + prog + " takes the words " + strings.Join(s.words, " ")
		default:
			v.Name = prog
			how = append(how, "the words "+strings.Join(tokens, " ")+" start "+prog+", a program that no main package in the loaded Go modules builds")
			v.How = strings.Join(how, "; ")
			out = append(out, namedStart{via: v, outside: prog})
			continue
		}
		if prog == "*" {
			v.Name = ""
		}
		v.How = strings.Join(how, "; ")
		out = append(out, namedStart{via: v})
	}
	return out
}

func processRows(worlds ...*world) []row {
	rows, _ := agentProcess(worlds...)
	return rows
}

func agentProcess(worlds ...*world) ([]row, []startSite) {
	receivers := map[string][]entryPoint{}
	var rows []row
	var sites []startSite
	for _, w := range worlds {
		for _, rc := range w.receivers() {
			receivers[rc.name] = append(receivers[rc.name], rc)
			how := rc.how
			if rc.from != rc.to {
				how += fmt.Sprintf("; the command is declared at %s:%d", rc.from.File, rc.from.Line)
			}
			rows = append(rows, row{Kind: kindProcess, Name: rc.prog, From: []end{rc.to}, To: []end{rc.to},
				Join: join{"call", how},
				Via:  []via{{Medium: "process", Name: rc.prog, Role: "receive", How: how + "; " + runsIn([]string{rc.binary})}}})
		}
		sites = append(sites, w.startReadings()...)
		sites = append(sites, w.containerReadings()...)
	}
	interest := map[*world]map[*ssa.Function]bool{}
	for _, s := range sites {
		if interest[s.w] == nil {
			interest[s.w] = map[*ssa.Function]bool{}
		}
		for _, rd := range s.reads {
			_, fn := s.anchor(rd)
			interest[s.w][fn] = true
			interest[s.w][s.fn] = true
		}
	}
	for w, fns := range interest {
		w.agentIndex().reachBinaries(fns)
	}
	parents := map[string][]agentParent{}
	var pending []agentPendingStart
	for _, s := range sites {
		ix := s.w.agentIndex()
		for _, rd := range s.reads {
			at, fn := s.anchor(rd)
			binaries := ix.binaries[fn]
			var named []namedStart
			emptied := agentEmptiedPrograms(rd.found)
			waiting := map[string]bool{}
			for _, st := range rd.found {
				if name, _ := programName(st.program); emptied[name] {
					continue
				}
				if h := agentEntryHole(st.program); h != nil {
					if !waiting[h.key()] {
						waiting[h.key()] = true
						pending = append(pending, agentPendingStart{site: s, rd: rd, at: at, binaries: binaries, st: st, hole: h})
					}
					continue
				}
				named = agentAddNamed(named, s, rd, binaries, agentNameStart(ix, st, ix.binaries[s.fn], receivers))
			}
			rows = append(rows, agentStartRows(s, rd, at, named, parents)...)
		}
	}
	read := map[string]bool{}
	for _, p := range pending {
		if p.hole.frame == nil {
			continue
		}
		if key := agentFrameKey(p.hole.frame); !read[key] {
			read[key] = true
			parents[key] = append(parents[key], agentFrameParents(p.site.w, p.hole.frame)...)
		}
	}
	return append(rows, agentChildRows(pending, parents, receivers)...), sites
}

func agentAddNamed(named []namedStart, s startSite, rd reading, binaries []string, found []namedStart) []namedStart {
	for _, n := range found {
		n.via.How = startHow(s, rd, n.via.How, binaries)
		n.via.Waits = s.waits && n.via.Store == agentChildProcess
		i := slices.IndexFunc(named, func(x namedStart) bool {
			return x.via == n.via && x.outside == n.outside && slices.Equal(x.ends, n.ends)
		})
		if i < 0 {
			named = append(named, n)
			continue
		}
		for _, c := range n.children {
			if !slices.ContainsFunc(named[i].children, func(x words) bool { return x.key() == c.key() }) {
				named[i].children = append(named[i].children, c)
			}
		}
	}
	return named
}

func agentStartRows(s startSite, rd reading, at end, named []namedStart, parents map[string][]agentParent) []row {
	var rows []row
	for _, n := range named {
		r := row{Kind: kindProcess, Name: n.via.Name, From: []end{at}, Via: []via{n.via}, Join: join{"call", s.api + chainWords(rd.chain)}}
		switch {
		case len(n.ends) > 0:
			r.To = n.ends
			r.Join.By = "name"
			for _, c := range n.children {
				parents[n.via.Name] = append(parents[n.via.Name], agentParent{at: at, child: c, store: n.via.Store})
			}
		case n.outside != "":
			r.To = agentOutsideEnd{Thing: "outside|" + n.outside}
			r.Join.By = "name"
		default:
			r.To = openEnd{startOpen(n.via)}
		}
		rows = append(rows, r)
	}
	return rows
}

type agentParent struct {
	at    end
	child words
	store string
}

func (p agentParent) key() string {
	return fmt.Sprintf("%s:%d:%d\x03%s", p.at.File, p.at.Line, p.at.Col, p.child.key())
}

type agentPendingStart struct {
	site     startSite
	rd       reading
	at       end
	binaries []string
	st       started
	hole     *hole
}

const agentChildRounds = 6

func agentChildRows(pending []agentPendingStart, parents map[string][]agentParent, receivers map[string][]entryPoint) []row {
	var rows []row
	derived := map[string][]agentParent{}
	for range agentChildRounds {
		all := map[string][]agentParent{}
		for k, v := range parents {
			all[k] = slices.Clone(v)
		}
		for k, v := range derived {
			all[k] = append(all[k], v...)
		}
		next := map[string][]agentParent{}
		rows = nil
		for _, p := range pending {
			rows = append(rows, agentStartRows(p.site, p.rd, p.at, agentResolve(p, all[agentParentKey(p.hole)], receivers), next)...)
		}
		if agentSameParents(next, derived) {
			break
		}
		derived = next
	}
	return rows
}

func agentSameParents(a, b map[string][]agentParent) bool {
	keys := func(m map[string][]agentParent) []string {
		var out []string
		for k, ps := range m {
			for _, p := range ps {
				out = append(out, k+"\x04"+p.key())
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(keys(a), keys(b))
}

func agentResolve(p agentPendingStart, parents []agentParent, receivers map[string][]entryPoint) []namedStart {
	ix := p.site.w.agentIndex()
	self := ix.binaries[p.site.fn]
	parents = slices.DeleteFunc(slices.Clone(parents), func(parent agentParent) bool {
		child, ok := dropWords(parent.child, p.hole.entryWord)
		return ok && len(child) > 0 && agentGivesItsOwn(child[0], agentParentKey(p.hole))
	})
	if len(parents) == 0 {
		st := p.st
		if p.hole.frame != nil {
			st.open = fmt.Sprintf("the program is word %d of %s, and no code in the loaded packages builds the frame", p.hole.entryWord, p.hole.from)
		} else {
			st.open = fmt.Sprintf("the program is word %d of the arguments of the command %s, and no start of %s in the loaded code gives it constant words after --", p.hole.entryWord, p.hole.entry, p.hole.entry)
		}
		return agentAddNamed(nil, p.site, p.rd, p.binaries, nameStart(st, self, receivers))
	}
	type group struct {
		n     namedStart
		where []string
	}
	var groups []group
	for _, parent := range parents {
		where := fmt.Sprintf("%s:%d (%s)", parent.at.File, parent.at.Line, parent.store)
		child, ok := dropWords(parent.child, p.hole.entryWord)
		var found []started
		if ok && len(child) > 0 {
			found, _ = interpret(child, "", nil, 0)
		}
		if len(found) == 0 {
			st := p.st
			if p.hole.frame != nil {
				st.open = fmt.Sprintf("the program is word %d of %s, which the frame built at %s does not hold as a constant word", p.hole.entryWord, p.hole.from, where)
			} else {
				st.open = fmt.Sprintf("the program is word %d of the arguments of the command %s, which its start at %s does not give as a constant word after --", p.hole.entryWord, p.hole.entry, where)
			}
			found = []started{st}
		}
		emptied := agentEmptiedPrograms(found)
		for _, st := range found {
			if name, _ := programName(st.program); emptied[name] {
				continue
			}
			for _, n := range agentNameStart(ix, st, self, receivers) {
				detail := where
				if n.via.How != "" {
					detail += ": " + n.via.How
				}
				if n.via.Open != "" && st.open == "" {
					if p.hole.frame != nil {
						n.via.Open = fmt.Sprintf("the program is word %d of %s, which the frame built at %s holds, and %s", p.hole.entryWord, p.hole.from, where, n.via.Open)
					} else {
						n.via.Open = fmt.Sprintf("the program is word %d of the arguments of the command %s, which its start at %s gives after --, and %s", p.hole.entryWord, p.hole.entry, where, n.via.Open)
					}
				}
				n.via.How = ""
				i := slices.IndexFunc(groups, func(g group) bool {
					return g.n.via == n.via && g.n.outside == n.outside && slices.Equal(g.n.ends, n.ends)
				})
				if i < 0 {
					groups = append(groups, group{n: n})
					i = len(groups) - 1
				}
				if !slices.Contains(groups[i].where, detail) {
					groups[i].where = append(groups[i].where, detail)
				}
				for _, c := range n.children {
					if !slices.ContainsFunc(groups[i].n.children, func(x words) bool { return x.key() == c.key() }) {
						groups[i].n.children = append(groups[i].n.children, c)
					}
				}
			}
		}
	}
	var out []namedStart
	for _, g := range groups {
		n := g.n
		n.via.How = fmt.Sprintf("the program is word %d of %s: at %s", p.hole.entryWord, p.hole.from, strings.Join(g.where, "; at "))
		out = agentAddNamed(out, p.site, p.rd, p.binaries, []namedStart{n})
	}
	return out
}

func agentGivesItsOwn(e entry, key string) bool {
	h := e.spread
	if h == nil && len(e.word) == 1 {
		h = e.word[0].hole
	}
	return h != nil && h.agentFrom() && agentParentKey(h) == key
}

func agentEntryHole(p phrase) *hole {
	if len(p) == 1 && p[0].hole != nil && p[0].hole.agentFrom() {
		return p[0].hole
	}
	return nil
}

func agentParentKey(h *hole) string {
	if h.frame != nil {
		return agentFrameKey(h.frame)
	}
	return h.entry
}

func agentChildren(s started) []words {
	if len(s.child) == 0 {
		return nil
	}
	return []words{s.child}
}

func startHow(s startSite, rd reading, steps string, binaries []string) string {
	parts := []string{s.api}
	if steps != "" {
		parts = append(parts, steps)
	}
	parts = append(parts, rd.notes...)
	if rd.elided > 0 {
		parts = append(parts, fmt.Sprintf("%d alternative values past the reading limit left out", rd.elided))
	}
	if c := chainWords(rd.chain); c != "" {
		parts = append(parts, strings.TrimPrefix(c, "; "))
	}
	parts = append(parts, runsIn(binaries))
	return strings.Join(parts, "; ")
}

func startOpen(v via) string {
	if v.Open != "" {
		return v.Open
	}
	program := ""
	if f := strings.Fields(v.Name); len(f) > 0 {
		program = f[0]
	}
	return "no main package in the loaded Go modules builds " + program + ", so the started program's code is not in the data"
}

func agentEmptiedPrograms(found []started) map[string]bool {
	out := map[string]bool{}
	for _, st := range found {
		if name, self := programName(st.program); name == "*" && !self && len(st.words) > 0 {
			out[st.words[0]] = true
		}
	}
	return out
}
