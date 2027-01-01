package join

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

var checkNames = []string{"C0 takes", "C1 server", "C2 literal", "C3 winner", "C4 also", "C5 dropped", "C6 handler", "C7 name", "N1 reader", "N2 subject", "V1 via", "P1 program", "A1 rows"}

// Report is the whole-file checks' result.
type Report struct {
	Rule   string                       `json:"rule"`
	Read   map[string]int               `json:"read"`
	Faults map[string][]json.RawMessage `json:"faults"`
	Open   []map[string]any             `json:"open_call_rows"`
}

// FaultCount is the number of faults found.
func (r *Report) FaultCount() int {
	n := 0
	for _, f := range r.Faults {
		n += len(f)
	}
	return n
}

// Print writes one line per check: its faults, or "no known fault class" with what it read, or
// UNKNOWN when it read nothing.
func (r *Report) Print(w io.Writer) {
	for _, k := range checkNames {
		switch {
		case len(r.Faults[k]) > 0:
			fmt.Fprintf(w, "%-11s %d faults (read %d)\n", k, len(r.Faults[k]), r.Read[k])
			for _, f := range r.Faults[k][:min(3, len(r.Faults[k]))] {
				s := string(f)
				fmt.Fprintf(w, "    %s\n", s[:min(300, len(s))])
			}
		case r.Read[k] == 0:
			fmt.Fprintf(w, "%-11s UNKNOWN: read nothing it checks\n", k)
		default:
			fmt.Fprintf(w, "%-11s no known fault class (read %d)\n", k, r.Read[k])
		}
	}
}

type route struct {
	name, server string
	resolved     bool
	handler      string
}

// Check runs the whole-file checks.
func Check(pl *Placement, files []*RowFile, j *Joined) *Report {
	rep := &Report{Rule: "a check with no faults found no known fault class; it is not a pass", Read: map[string]int{}, Faults: map[string][]json.RawMessage{}}
	add := func(k string, v map[string]any) {
		data, _ := json.Marshal(v)
		rep.Faults[k] = append(rep.Faults[k], data)
	}
	jn := &joiner{pl: pl}
	rows := map[string][]*Row{}
	var all []*Row
	for _, f := range files {
		for i := range f.Rows {
			r := &f.Rows[i]
			rows[r.ID] = append(rows[r.ID], r)
			all = append(all, r)
		}
	}
	routes := map[string][]route{}
	for _, r := range all {
		for _, v := range r.Via {
			if (v.Medium != "http" && v.Medium != "websocket") || v.Role != "serve" || v.Name == "" || strings.HasPrefix(v.Store, "in-process:") {
				continue
			}
			end := r.From[0]
			if r.Resolved {
				end = r.To[0]
			}
			server := jn.storeProgram(v.Store)
			if server == "" {
				if p := pl.placeEnd(end); len(p.programs) == 1 {
					server = p.programs[0]
				}
			}
			if server == "" {
				continue
			}
			rt := route{name: v.Name, server: server, resolved: r.Resolved}
			if r.Resolved {
				rt.handler = r.To[0].site()
			}
			routes[server] = append(routes[server], rt)
		}
	}
	exactTakers := func(call string) []string {
		var out []string
		for s, rs := range routes {
			for _, rt := range rs {
				if takes(call, rt.name, false) && exactRoute(rt.name) {
					out = append(out, s)
					break
				}
			}
		}
		slices.Sort(out)
		return out
	}
	lines := append(slices.Clone(j.Lines), j.HeldLines...)
	inLine := map[string]bool{}
	for _, s := range j.Rows {
		if len(s.Lines) > 0 || len(s.HeldLines) > 0 {
			inLine[s.ID] = true
		}
	}
	status := map[string]*RowStatus{}
	for _, s := range j.Rows {
		status[s.ID] = s
	}
	for _, l := range lines {
		if l.Kind != "http" && l.Kind != "websocket" || strings.HasPrefix(l.FromProgram, "thing:") || strings.HasPrefix(l.ToProgram, "thing:") {
			continue
		}
		for _, name := range []string{"C0 takes", "C1 server", "C2 literal", "C3 winner", "C4 also", "C6 handler", "C7 name"} {
			rep.Read[name]++
		}
		chosen := l.Name
		if len(l.Ends.To) > 0 {
			chosen = l.Ends.To[0].Via.Name
		}
		handlers := map[string]bool{}
		for _, rt := range routes[l.ToProgram] {
			if rt.name == chosen && rt.handler != "" {
				handlers[rt.handler] = true
			}
		}
		for _, c := range l.Ends.To {
			if c.Program != l.ToProgram {
				add("C1 server", map[string]any{"line": l.ID, "consumer": c.File, "program": c.Program, "to": l.ToProgram})
			}
			if c.Via.Name != chosen || !handlers[fmt.Sprintf("%s:%d:%d", c.File, c.Line, c.Col)] {
				add("C6 handler", map[string]any{"line": l.ID, "route": chosen, "serves": c.Via.Name, "consumer": fmt.Sprintf("%s:%d", c.File, c.Line), "server": l.ToProgram})
			}
		}
		for _, p := range l.Ends.From {
			call := p.Via.Name
			where := map[string]any{"line": l.ID, "call": call, "chosen": chosen, "to": l.ToProgram, "producer": fmt.Sprintf("%s:%d", p.File, p.Line)}
			if !takes(call, chosen, false) {
				add("C0 takes", where)
			}
			if !nameFits(call, chosen, l.Name) {
				add("C7 name", map[string]any{"line": l.ID, "call": call, "chosen": chosen, "name": l.Name, "producer": fmt.Sprintf("%s:%d", p.File, p.Line)})
			}
			if p.Via.Store != "" {
				if got := jn.storeProgram(p.Via.Store); got != l.ToProgram {
					add("C1 server", map[string]any{"line": l.ID, "store": p.Via.Store, "store_program": got, "to": l.ToProgram})
				}
			} else if t := exactTakers(call); len(t) != 1 || t[0] != l.ToProgram {
				add("C1 server", map[string]any{"line": l.ID, "call": call, "exact_route_servers": t, "to": l.ToProgram})
			}
			_, cs, _ := split(call)
			_, ss, _ := split(chosen)
			for i := range min(len(cs), len(ss)) {
				if varSeg.MatchString(cs[i]) && !varSeg.MatchString(ss[i]) && !restSeg.MatchString(ss[i]) {
					add("C2 literal", map[string]any{"line": l.ID, "call": call, "chosen": chosen, "segment": i})
					break
				}
			}
			var better, want []string
			for _, rt := range routes[l.ToProgram] {
				if takes(call, rt.name, false) && moreSpecific(rt.name, chosen) && !slices.Contains(better, rt.name) {
					better = append(better, rt.name)
				}
				if takes(call, rt.name, true) && !takes(call, rt.name, false) && rt.name != chosen && !slices.Contains(want, rt.name) {
					want = append(want, rt.name)
				}
			}
			if len(better) > 0 {
				add("C3 winner", map[string]any{"line": l.ID, "call": call, "chosen": chosen, "more_specific": better})
			}
			slices.Sort(want)
			var missing []string
			for _, w := range want {
				if !slices.Contains(l.AlsoLiteral, w) {
					missing = append(missing, w)
				}
			}
			if len(missing) > 0 {
				add("C4 also", map[string]any{"line": l.ID, "call": call, "missing": missing})
			}
		}
	}
	for _, r := range all {
		for _, v := range r.Via {
			if v.Role != "call" || (v.Medium != "http" && v.Medium != "websocket") || v.Name == "" {
				continue
			}
			caller := pl.placeEnd(r.From[0])
			if caller.why != nil {
				continue
			}
			var server string
			var cands []route
			if v.Store != "" {
				server = jn.storeProgram(v.Store)
				for _, rt := range routes[server] {
					if takes(v.Name, rt.name, false) {
						cands = append(cands, rt)
					}
				}
			} else if t := exactTakers(v.Name); len(t) == 1 {
				server = t[0]
				for _, rt := range routes[server] {
					if takes(v.Name, rt.name, false) && exactRoute(rt.name) {
						cands = append(cands, rt)
					}
				}
			}
			if server == "" || len(cands) == 0 {
				continue
			}
			var top []route
			for _, x := range cands {
				dominated := false
				for _, y := range cands {
					if moreSpecific(y.name, x.name) {
						dominated = true
					}
				}
				if !dominated {
					top = append(top, x)
				}
			}
			names := map[string]bool{}
			resolved := false
			for _, x := range top {
				names[x.name] = true
				resolved = resolved || x.resolved
			}
			if len(names) != 1 || !resolved {
				continue
			}
			rep.Read["C5 dropped"]++
			s := status[r.ID]
			if inLine[r.ID] || s != nil && (s.Category == heldSame || s.Category == heldTestOnly || s.Category == heldUnplaced || s.Category == heldUnsettled || s.Category == heldNotRun) {
				continue
			}
			add("C5 dropped", map[string]any{"row": r.ID, "source": r.Source, "index": r.Index, "call": v.Name, "server": server, "route": top[0].name, "held": s})
		}
	}
	for _, l := range lines {
		if l.Kind != "nats" || l.Through == "" {
			continue
		}
		rep.Read["N1 reader"]++
		rep.Read["N2 subject"]++
		for _, c := range l.Ends.To {
			ok := false
			for _, r := range rows[c.Row] {
				for _, t := range r.To {
					if t.File == c.File && t.Line == c.Line && t.Col == c.Col {
						ok = true
					}
				}
				for _, e := range r.From {
					if c.PlacedBy == "subscriber" && e.Subscriber == c.Program && e.File == c.File && e.Line == c.Line && e.Col == c.Col {
						ok = true
					}
				}
			}
			if !ok {
				add("N1 reader", map[string]any{"line": l.ID, "consumer": fmt.Sprintf("%s:%d", c.File, c.Line)})
			}
		}
		for _, p := range l.Ends.From {
			fits := false
			for _, c := range l.Ends.To {
				if subjectFits(p.Via.Name, c.Via.Name) {
					fits = true
				}
			}
			if !fits {
				add("N2 subject", map[string]any{"line": l.ID, "published": p.Via.Name, "line_name": l.Name})
			}
		}
	}
	for _, l := range lines {
		thingLine := strings.HasPrefix(l.FromProgram, "thing:") || strings.HasPrefix(l.ToProgram, "thing:")
		for _, c := range append(slices.Clone(l.Ends.From), l.Ends.To...) {
			if c.Side == "thing" {
				continue
			}
			if c.Row == "" && c.Side == "consumer" && c.Via.Role == "runs" {
				rep.Read["V1 via"]++
				rep.Read["P1 program"]++
				if p := pl.Program(c.Program); p == nil || p.Entry.File != c.File || p.Entry.Line != c.Line || !slices.Contains(p.Outputs, c.Via.Name) {
					add("P1 program", map[string]any{"line": l.ID, "end": fmt.Sprintf("%s:%d", c.File, c.Line), "program": c.Program,
						"why": "the end is not the entry of a program whose outputs list " + c.Via.Name})
				}
				continue
			}
			rep.Read["V1 via"]++
			rep.Read["P1 program"]++
			if !thingLine {
				if c.Side == "consumer" && !consumerRoles[c.Via.Role] || c.Side == "producer" && !producerRoles[c.Via.Role] {
					add("V1 via", map[string]any{"line": l.ID, "side": c.Side, "role": c.Via.Role, "end": fmt.Sprintf("%s:%d", c.File, c.Line)})
				}
			}
			own := false
			for _, r := range rows[c.Row] {
				for _, v := range r.Via {
					if v == c.Via {
						own = true
					}
				}
				if len(r.Via) == 0 && r.Kind == "github-webhook" {
					own = true
				}
			}
			if !own {
				add("V1 via", map[string]any{"line": l.ID, "side": c.Side, "end": fmt.Sprintf("%s:%d", c.File, c.Line), "why": "the end's via is not one of its own row's vias"})
			}
			var runs []string
			switch c.PlacedBy {
			case "placement":
				e := End{File: c.File, Symbol: c.Symbol}
				for _, r := range rows[c.Row] {
					for _, f := range r.From {
						if f.File == c.File && f.Line == c.Line && f.Col == c.Col && f.Symbol == c.Symbol && (len(f.StoreFrom) > 0 || len(f.MadeAt) > 0) {
							e.StoreFrom, e.MadeAt = f.StoreFrom, f.MadeAt
						}
					}
				}
				runs = pl.placeFrom(e).programs
			case "starter", "caller", "subscriber":
				for _, r := range rows[c.Row] {
					for _, e := range r.From {
						if e.File == c.File && e.Line == c.Line && e.Col == c.Col && e.actorField() == c.PlacedBy {
							runs = append(runs, e.actor())
						}
					}
				}
			default:
				runs = rowNamedPrograms(jn, c)
			}
			if o := c.Via.Opened; c.Via.Medium == "nats-kv" && o != nil {
				opens := pl.placeEnd(End{File: o.File, Line: o.Line, Col: o.Col, Symbol: o.Symbol}).programs
				runs = slices.DeleteFunc(runs, func(p string) bool { return !slices.Contains(opens, p) })
			}
			if !slices.Contains(runs, c.Program) {
				add("P1 program", map[string]any{"line": l.ID, "end": fmt.Sprintf("%s:%d", c.File, c.Line), "program": c.Program, "runs_it": runs, "placed_by": c.PlacedBy})
			}
		}
	}
	rep.Read["A1 rows"] = len(all)
	counted := 0
	for _, s := range j.Rows {
		if (len(s.Lines) > 0) == (s.Category != "") {
			add("A1 rows", map[string]any{"row": s.ID, "lines": len(s.Lines), "category": s.Category})
		}
		counted++
	}
	if counted != len(all) || j.Counts["rows read"] != len(all) {
		add("A1 rows", map[string]any{"rows_read": len(all), "statuses": counted, "counted": j.Counts["rows read"]})
	}
	for _, s := range j.Rows {
		if s.Category == heldOpen && (s.Key == "http" || s.Key == "websocket") {
			rep.Open = append(rep.Open, map[string]any{"row": s.ID, "source": s.Source, "index": s.Index, "why": s.Why})
		}
	}
	return rep
}

func rowNamedPrograms(jn *joiner, c Cite) []string {
	switch {
	case c.Via.Role == "serve":
		if id := jn.storeProgram(c.Via.Store); id != "" {
			return []string{id}
		}
	case c.Via.Medium == "process" && c.Via.Role == "receive":
		return []string{"prog:" + c.Via.Name, "prog:" + strings.TrimSuffix(c.File[:strings.LastIndex(c.File, "/")+1], "/")}
	}
	return nil
}

func subjectFits(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i, t := range y {
		if t == ">" {
			return len(x) > i
		}
		if i >= len(x) || x[i] == ">" {
			return false
		}
		if t == "*" || x[i] == "*" || x[i] == t {
			continue
		}
		return false
	}
	return len(x) == len(y)
}

func nameFits(call, route, name string) bool {
	mc, cs, _ := split(call)
	mr, rs, _ := split(route)
	if mr != "*" || mc == "*" {
		return name == route
	}
	mn, ns, _ := split(name)
	if mn != mc || len(ns) != len(cs) || !takes(name, route, false) || !takes(call, name, false) {
		return false
	}
	for i, seg := range ns {
		want := cs[i]
		if i < len(rs) && varSeg.MatchString(rs[i]) {
			want = rs[i]
		}
		if seg != want {
			return false
		}
	}
	return true
}
