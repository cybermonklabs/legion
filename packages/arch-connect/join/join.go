package join

import (
	"cmp"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Cite is one code end of a line: where it is, which program runs it, and its own via.
type Cite struct {
	File      string     `json:"file"`
	Line      int        `json:"line"`
	Col       int        `json:"col"`
	Symbol    string     `json:"symbol"`
	Expr      string     `json:"expr,omitempty"`
	Side      string     `json:"side"`
	Program   string     `json:"program"`
	Node      string     `json:"node"`
	PlacedBy  string     `json:"placed_by"`
	Via       Via        `json:"via"`
	Row       string     `json:"row"`
	Unsettled *Unsettled `json:"unsettled,omitempty"`
	row       *Row
}

// Line is one crossing: one thing between a producer program and a consumer program, or between
// a program and a thing outside the programs.
type Line struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	Name        string   `json:"name"`
	From        string   `json:"from"`
	To          string   `json:"to"`
	FromProgram string   `json:"from_program"`
	ToProgram   string   `json:"to_program"`
	Through     string   `json:"through,omitempty"`
	Coupling    string   `json:"coupling,omitempty"`
	Gates       []string `json:"gates"`
	Ends        struct {
		From []Cite `json:"from"`
		To   []Cite `json:"to"`
	} `json:"ends"`
	Rows        []string   `json:"rows"`
	How         []string   `json:"how"`
	AlsoLiteral []string   `json:"also_when_the_value_is_literal,omitempty"`
	AlsoSlashed []string   `json:"also_when_the_value_holds_a_slash,omitempty"`
	Provisional bool       `json:"provisional,omitempty"`
	Held        string     `json:"held,omitempty"`
	NotSettled  *Unsettled `json:"not_settled,omitempty"`
}

// RowStatus is where one row read ended: in at least one line, or held with a reason.
type RowStatus struct {
	ID        string   `json:"id"`
	Source    string   `json:"source"`
	Index     int      `json:"index"`
	Kind      string   `json:"kind"`
	Key       string   `json:"key"`
	Lines     []string `json:"lines,omitempty"`
	HeldLines []string `json:"held_lines,omitempty"`
	Category  string   `json:"category,omitempty"`
	Why       string   `json:"why,omitempty"`
	Node      string   `json:"node,omitempty"`
	End       *Site    `json:"end,omitempty"`
	Program   string   `json:"program,omitempty"`
	Programs  []string `json:"programs,omitempty"`
	Side      string   `json:"side,omitempty"`
	Thing     string   `json:"thing,omitempty"`
	stage     int
	inLine    bool
	keys      []lineKey
	unsettled string
	heldKeys  []lineKey
}

// Thing is a thing outside the programs that a line or a held row names.
type Thing struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Parent string `json:"parent,omitempty"`
	Code   *Site  `json:"code,omitempty"`
}

// Joined is the join's output.
type Joined struct {
	Format    string `json:"format"`
	Commit    string `json:"commit"`
	Placement struct {
		Sources     []string `json:"sources"`
		Provisional bool     `json:"provisional"`
		Why         string   `json:"why,omitempty"`
	} `json:"placement"`
	Inputs []struct {
		File   string   `json:"file"`
		SHA256 string   `json:"sha256"`
		Kinds  []string `json:"kinds,omitempty"`
		Rows   int      `json:"rows"`
	} `json:"inputs"`
	Programs  []Program              `json:"programs"`
	Functions map[string]Declaration `json:"functions"`
	Things    []Thing                `json:"things"`
	Lines     []*Line                `json:"lines"`
	Rows      []*RowStatus           `json:"rows"`
	Counts    map[string]int         `json:"counts"`
	TSByFile  int                    `json:"ts_rows_placed_by_file"`
	TSRows    int                    `json:"ts_rows"`
	Refused   []string               `json:"refused,omitempty"`
	HeldLines []*Line                `json:"held_lines,omitempty"`
	Uncalled  *RoutesWithoutCaller   `json:"-"`
}

func keyOf(medium string) string {
	switch medium {
	case "http", "github":
		return "http"
	case "websocket":
		return "websocket"
	case "nats", "jetstream":
		return "nats"
	case "nats-kv":
		return "nats-kv"
	}
	return medium
}

// KeyOutsideStarter is the gate key of a process line that a thing outside the repository's
// programs starts (a release job's step, an image's container runtime, a path shim): its evidence
// is a workflow, an image or a script, not a program's code, so its review is its own.
const KeyOutsideStarter = "process [outside starter]"

// GateKey is a line's gate key: its kind, except that a process line whose from node is a thing
// has KeyOutsideStarter.
func GateKey(kind, fromProgram string) string {
	if kind == "process" && strings.HasPrefix(fromProgram, "thing:") {
		return KeyOutsideStarter
	}
	return kind
}

func familyOf(medium string) string {
	switch medium {
	case "nats", "jetstream":
		return "nats"
	case "http", "websocket":
		return "http"
	}
	return medium
}

var producerRoles = map[string]bool{"call": true, "publish": true, "request": true, "write": true, "create": true, "update": true, "delete": true, "start": true, "send": true}
var consumerRoles = map[string]bool{"serve": true, "subscribe": true, "reply": true, "read": true, "watch": true, "receive": true}

type item struct {
	row        *Row
	via        Via
	end        End
	placed     placed
	unresolved string
	server     string
	callers    []*item
}

type lineKey struct{ kind, name, from, to string }

type joiner struct {
	pl       *Placement
	rows     []*Row
	status   map[*Row]*RowStatus
	lines    map[lineKey]*Line
	order    []lineKey
	things   map[string]*Thing
	owners   map[string]string
	refused  []string
	served   []*item
	held     []lineKey
	heldMark map[lineKey]*Unsettled
}

var storeWords = map[string]string{
	"broker":   "prog:packages/envoy/cmd/cipherd",
	"daemon":   "prog:packages/daemon/cmd/legiond",
	"dispatch": "prog:packages/envoy/cmd/dispatch",
	"listener": "prog:packages/envoy/cmd/listener",
}

func (j *joiner) storeProgram(store string) string {
	if id, ok := storeWords[store]; ok {
		return id
	}
	if strings.Contains(store, "/") && !strings.Contains(store, ":") {
		if j.pl.Program("prog:"+strings.TrimSuffix(store, "/")) != nil {
			return "prog:" + strings.TrimSuffix(store, "/")
		}
	}
	return ""
}

func (j *joiner) serverNotProduction(c *item) bool {
	id := cmp.Or(j.storeProgram(c.via.Store), c.server)
	if id == "" && strings.Contains(c.via.Store, "/") && !strings.Contains(c.via.Store, ":") {
		id = "prog:" + strings.TrimSuffix(c.via.Store, "/")
	}
	return id != "" && j.pl.shownNotProduction(id)
}

func (j *joiner) sameStore(a, b string) bool {
	if a == "" || b == "" || a == b {
		return true
	}
	pa, pb := j.storeProgram(a), j.storeProgram(b)
	return pa != "" && pa == pb
}

func (j *joiner) note(r *Row, stage int, h held) {
	s := j.status[r]
	if s.inLine {
		return
	}
	if stage > s.stage {
		s.stage, s.Category, s.Why = stage, h.Category, h.Detail
	}
}

func (j *joiner) thing(id, name, parent string) *Thing {
	t := j.things[id]
	if t == nil {
		t = &Thing{ID: id, Name: name, Parent: parent}
		j.things[id] = t
		if parent != "" && j.things[parent] == nil {
			switch {
			case parent == "thing:nats":
				j.thing(parent, "NATS", "")
			case strings.HasPrefix(parent, "thing:postgres:"):
				j.thing(parent, "PostgreSQL "+strings.TrimPrefix(parent, "thing:postgres:"), "")
			}
		}
	}
	return t
}

// Join joins rows through a placement.
func Join(pl *Placement, files []*RowFile) *Joined {
	j := &joiner{pl: pl, status: map[*Row]*RowStatus{}, lines: map[lineKey]*Line{}, things: map[string]*Thing{}, owners: map[string]string{},
		heldMark: map[lineKey]*Unsettled{}}
	out := &Joined{Format: "legion-join/1", Functions: map[string]Declaration{}}
	out.Placement.Sources, out.Placement.Provisional, out.Placement.Why = pl.Sources, pl.Provisional, pl.ProvisionalWhy
	for _, f := range files {
		if out.Commit == "" || len(f.Commit) > len(out.Commit) {
			out.Commit = f.Commit
		}
		out.Inputs = append(out.Inputs, struct {
			File   string   `json:"file"`
			SHA256 string   `json:"sha256"`
			Kinds  []string `json:"kinds,omitempty"`
			Rows   int      `json:"rows"`
		}{f.Label, f.SHA256, f.Took, len(f.Rows)})
		for k, v := range f.Functions {
			out.Functions[k] = v
		}
		for i := range f.Rows {
			r := &f.Rows[i]
			j.rows = append(j.rows, r)
			j.status[r] = &RowStatus{ID: r.ID, Source: r.Source, Index: r.Index, Kind: r.Kind, stage: -1}
		}
	}
	j.run()
	j.settle()
	out.Refused = j.refused
	out.Programs = pl.Programs
	for _, k := range j.order {
		l := j.lines[k]
		l.finish(pl.Provisional)
		out.Lines = append(out.Lines, l)
	}
	for _, k := range j.held {
		l := j.lines[k]
		l.finish(pl.Provisional)
		l.NotSettled = j.heldMark[k]
		l.Held = l.NotSettled.Words()
		out.HeldLines = append(out.HeldLines, l)
	}
	byKind := func(a, b *Line) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.FromProgram, b.FromProgram), cmp.Compare(a.ToProgram, b.ToProgram), cmp.Compare(a.Name, b.Name))
	}
	slices.SortFunc(out.Lines, byKind)
	slices.SortFunc(out.HeldLines, byKind)
	out.Counts = map[string]int{"rows read": len(j.rows)}
	for _, r := range j.rows {
		ts, byFile := false, false
		for _, e := range append(slices.Clone(r.From), r.To...) {
			if scriptFile(e.File) {
				ts = true
				byFile = byFile || pl.placedByFile(e)
			}
		}
		if ts {
			out.TSRows++
		}
		if byFile {
			out.TSByFile++
		}
	}
	for _, r := range j.rows {
		s := j.status[r]
		for _, k := range s.keys {
			s.Lines = append(s.Lines, j.lines[k].ID)
		}
		for _, k := range s.heldKeys {
			s.HeldLines = append(s.HeldLines, j.lines[k].ID)
		}
		slices.Sort(s.HeldLines)
		s.HeldLines = slices.Compact(s.HeldLines)
		if len(s.Lines) == 0 && s.unsettled != "" {
			s.Category, s.Why = heldUnsettled, s.unsettled
		}
		if len(s.Lines) == 0 && s.Category == "" {
			s.Category, s.Why = heldOpen, "nothing joins it"
		}
		if len(s.Lines) > 0 {
			s.Category, s.Why = "", ""
		}
		slices.Sort(s.Lines)
		s.Lines = slices.Compact(s.Lines)
		slices.Sort(s.Programs)
		out.Rows = append(out.Rows, s)
		if len(s.Lines) > 0 {
			out.Counts["in a line"]++
		} else {
			out.Counts["held: "+s.Category]++
		}
	}
	for _, t := range j.things {
		out.Things = append(out.Things, *t)
	}
	slices.SortFunc(out.Things, func(a, b Thing) int { return cmp.Compare(a.ID, b.ID) })
	out.Uncalled = buildUncalled(out.Commit, j.served, j.status)
	return out
}

func (j *joiner) settle() {
	var drawn []lineKey
	for _, k := range j.order {
		l := j.lines[k]
		from, fromMarks := settledCites(l.Ends.From)
		to, toMarks := settledCites(l.Ends.To)
		var holds []*Unsettled
		if len(from) == 0 {
			holds = append(holds, fromMarks...)
		}
		if len(to) == 0 {
			holds = append(holds, toMarks...)
		}
		if len(holds) > 0 {
			slices.SortFunc(holds, func(a, b *Unsettled) int { return cmp.Compare(a.Words(), b.Words()) })
			j.held = append(j.held, k)
			j.heldMark[k] = holds[0]
			for _, c := range append(slices.Clone(l.Ends.From), l.Ends.To...) {
				if s := j.status[c.row]; c.row != nil {
					s.keys = slices.DeleteFunc(s.keys, func(x lineKey) bool { return x == k })
					if !slices.Contains(s.heldKeys, k) {
						s.heldKeys = append(s.heldKeys, k)
					}
					s.unsettled = cmp.Or(s.unsettled, holds[0].Words())
				}
			}
			continue
		}
		drawn = append(drawn, k)
		if len(fromMarks) == 0 && len(toMarks) == 0 {
			continue
		}
		left := append(slices.Clone(l.Ends.From), l.Ends.To...)
		l.Ends.From, l.Ends.To = from, to
		l.Rows = nil
		for _, c := range append(slices.Clone(from), to...) {
			l.Rows = append(l.Rows, c.Row)
		}
		for _, c := range left {
			if c.Unsettled == nil || c.row == nil || slices.Contains(l.Rows, c.Row) {
				continue
			}
			s := j.status[c.row]
			s.keys = slices.DeleteFunc(s.keys, func(x lineKey) bool { return x == k })
			s.unsettled = cmp.Or(s.unsettled, c.Unsettled.Words())
		}
	}
	j.order = drawn
}

func settledCites(cs []Cite) ([]Cite, []*Unsettled) {
	var settled []Cite
	var marks []*Unsettled
	for _, c := range cs {
		if c.Unsettled == nil {
			settled = append(settled, c)
		} else {
			marks = append(marks, c.Unsettled)
		}
	}
	return settled, marks
}

func (pl placed) settledSomewhere() bool {
	return pl.why == nil && slices.ContainsFunc(pl.programs, func(id string) bool { return pl.unsettled[id] == nil })
}

func scriptFile(f string) bool {
	switch path.Ext(f) {
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
		return true
	}
	return false
}

func (j *joiner) run() {
	var producers, consumers []*item
	j.tableOwners()
	for _, r := range j.rows {
		for _, v := range r.Via {
			if v.Medium == "postgres" && len(r.From) > 0 && !strings.HasSuffix(r.From[0].File, ".go") && v.Name != "" && v.Store != "" && v.Role == "create" {
				t := j.thing(tableID(v.Store, v.Name), "table "+v.Name, j.tableParent(v.Store, v.Name))
				if t.Code == nil {
					t.Code = &Site{File: r.From[0].File, Line: r.From[0].Line, Col: r.From[0].Col}
				}
			}
		}
	}
	for _, r := range j.rows {
		for _, v := range r.Via {
			if isBundleStart(r, v) && len(r.From) > 0 {
				j.bundleStartedByCode(r, v)
			}
		}
	}
	for _, r := range j.rows {
		for _, v := range r.Via {
			if v.Medium == "jetstream" && v.Defines == "stream" && v.Role != "delete" && v.Store != "" && len(r.From) > 0 && j.pl.placeFrom(r.From[0]).settledSomewhere() {
				t := j.thing("thing:nats|stream:"+v.Store, "stream "+v.Store, "thing:nats")
				if t.Code == nil {
					t.Code = &Site{File: r.From[0].File, Line: r.From[0].Line, Col: r.From[0].Col}
				}
			}
		}
	}
	for _, r := range j.rows {
		st := j.status[r]
		if len(r.From) == 0 {
			j.note(r, 0, held{heldOpen, "the row has no code end"})
			continue
		}
		if r.Kind == "github-webhook" {
			j.webhook(r)
			continue
		}
		if len(r.Via) == 0 {
			j.note(r, 0, held{heldOpen, "the row has no via, so nothing says what it sends or serves"})
			continue
		}
		for _, v := range r.Via {
			st.Key = keyOf(v.Medium)
			it := &item{row: r, via: v, end: r.From[0]}
			switch {
			case r.ToThing != "":
				j.thingLine(it)
			case v.Medium == "postgres" && !strings.HasSuffix(r.From[0].File, ".go"):
				j.note(r, 0, held{heldNotCross, fmt.Sprintf("a migration statement (%s): it is the code of table %s's node", v.Role, cmp.Or(v.Name, "(not named)"))})
			case v.Medium == "postgres" && v.Role == "serve":
				it.placed = j.pl.placeEnd(it.end)
				consumers = append(consumers, it)
			case v.Medium == "postgres" && v.Role == "call" && v.Name != "" && v.Store != "":
				it.placed = j.placeCode(it)
				producers = append(producers, it)
			case v.Medium == "postgres", v.Medium == "kubernetes", v.Medium == "nats-kv", v.Medium == "github",
				v.Medium == "jetstream" && (v.Role == "create" || v.Role == "update" || v.Role == "delete"):
				j.thingLine(it)
			case (v.Medium == "http" || v.Medium == "websocket") && v.Role == "call":
				it.placed = j.placeCode(it)
				producers = append(producers, it)
			case (v.Medium == "http" || v.Medium == "websocket") && v.Role == "serve":
				if strings.HasPrefix(v.Store, "in-process:") {
					j.note(r, 0, held{heldNotCross, "a call inside one process through an in-process mux (" + v.Store + ")"})
					continue
				}
				if r.Resolved {
					it.end = r.To[0]
				} else {
					it.unresolved = cmp.Or(r.ToOpen, "the handler is not resolved")
				}
				if id := j.storeProgram(v.Store); id != "" {
					it.placed = j.pl.keepProduction([]string{id}, false)
					it.server = id
				} else {
					it.placed = j.pl.placeEnd(it.end)
					if len(it.placed.programs) == 1 {
						it.server = it.placed.programs[0]
					}
				}
				if v.OnlyWhen != "" && it.placed.why == nil {
					it.placed.why = &held{heldTestOnly, "the server serves the route only when " + v.OnlyWhen}
				}
				consumers = append(consumers, it)
			case familyOf(v.Medium) == "nats" && (v.Role == "publish" || v.Role == "request"):
				it.placed = j.pl.placeEnd(it.end)
				producers = append(producers, it)
			case familyOf(v.Medium) == "nats" && (v.Role == "subscribe" || v.Role == "reply"):
				switch {
				case it.end.Subscriber != "":
					it.placed = j.placeCode(it)
				case !r.Resolved:
					j.note(r, 2, held{heldOpen, "the reader is not resolved: " + cmp.Or(r.ToOpen, v.Open)})
					continue
				default:
					it.end = r.To[0]
					it.placed = j.pl.placeEnd(it.end)
				}
				if v.Name == "" {
					j.citeAll(it, "consumer")
					j.note(r, 2, held{heldOpen, "the subscription's subject filter is not resolved: " + cmp.Or(v.Open, r.ToOpen)})
					continue
				}
				consumers = append(consumers, it)
			case isBundleStart(r, v):
				j.bundleLine(it)
			case v.Medium == "process" && v.Role == "start", v.Medium == "stream" && v.Role == "send":
				it.placed = j.placeCode(it)
				producers = append(producers, it)
			case v.Medium == "process" && v.Role == "receive":
				end := r.From[0]
				if r.Resolved {
					end = r.To[0]
				}
				it.end = end
				id := "prog:" + v.Name
				if !strings.HasPrefix(v.Name, "legion") || j.pl.Program(id) == nil {
					id = "prog:" + path.Dir(end.File)
				}
				if j.pl.Program(id) != nil {
					it.placed = j.pl.keepProduction([]string{id}, false)
				} else {
					it.placed = j.pl.placeEnd(end)
				}
				consumers = append(consumers, it)
			case v.Medium == "stream" && v.Role == "receive":
				it.placed = j.pl.placeEnd(it.end)
				consumers = append(consumers, it)
			default:
				j.note(r, 0, held{heldNotCross, fmt.Sprintf("a %s via with role %s, which no crossing rule reads", v.Medium, v.Role)})
			}
		}
	}
	for _, c := range consumers {
		if c.placed.why != nil {
			j.note(c.row, 1, *c.placed.why)
		}
	}
	j.joinHTTP(producers, consumers)
	j.joinNATS(producers, consumers)
	j.joinDirect(producers, consumers)
	j.joinByName(producers, consumers)
	for _, c := range consumers {
		if c.placed.why == nil && c.via.Role == "serve" && familyOf(c.via.Medium) == "http" && len(c.placed.programs) > 0 {
			j.served = append(j.served, c)
		}
		if c.placed.why == nil {
			what := "no producer in the rows reaches it"
			if c.unresolved != "" {
				what = "its handler is not resolved: " + c.unresolved
			}
			j.note(c.row, 2, held{heldOpen, what})
		}
	}
	for _, it := range producers {
		j.citeAll(it, "producer")
	}
	for _, it := range consumers {
		j.citeAll(it, "consumer")
	}
}

func tableID(store, table string) string { return "thing:postgres:" + store + "|table:" + table }

func tableVia(v Via) bool {
	return v.Medium == "postgres" && v.Store != "" && v.Name != "" && v.Role != "serve" && v.Role != "call"
}

func (j *joiner) tableOwners() {
	byOwner := map[string]map[string][]string{}
	var tables []string
	for _, r := range j.rows {
		for _, v := range r.Via {
			if !tableVia(v) {
				continue
			}
			id := tableID(v.Store, v.Name)
			if byOwner[id] == nil {
				byOwner[id] = map[string][]string{}
				tables = append(tables, id)
			}
			if at := fmt.Sprintf("%s#%d", r.Source, r.Index); !slices.Contains(byOwner[id][v.Owner], at) {
				byOwner[id][v.Owner] = append(byOwner[id][v.Owner], at)
			}
		}
	}
	for _, id := range tables {
		own := byOwner[id]
		if len(own) > 1 {
			var parts []string
			for _, o := range sortedMapKeys(own) {
				parts = append(parts, cmp.Or(o, "no owner")+": "+strings.Join(own[o], ", "))
			}
			j.refused = append(j.refused, fmt.Sprintf("table %s: its rows name two owners, or an owner on some rows only (%s)", id, strings.Join(parts, "; ")))
			continue
		}
		for o := range own {
			j.owners[id] = o
		}
	}
}

func (j *joiner) tableParent(store, table string) string {
	db := "thing:postgres:" + store
	o := j.owners[tableID(store, table)]
	if o == "" {
		return db
	}
	id := db + "|owner:" + o
	j.thing(id, o, db)
	return id
}

func (j *joiner) webhook(r *Row) {
	end := r.From[0]
	if r.Resolved {
		end = r.To[0]
	}
	v := Via{Medium: "http", Name: r.Name, Role: "serve", How: r.Join.Detail}
	if len(r.Via) == 1 && r.Via[0].Medium == "http" && r.Via[0].Role == "serve" && r.Via[0].Name == r.Name {
		v = r.Via[0]
	}
	it := &item{row: r, via: v, end: end, placed: j.pl.placeEnd(end)}
	j.status[r].Key = "http"
	if it.placed.why != nil {
		j.note(r, 1, *it.placed.why)
		return
	}
	j.thing("thing:github", "GitHub", "")
	for _, b := range it.placed.programs {
		j.addLine("http", r.Name, "thing:github", b, nil, j.cite(it, b, "consumer"), "", "the GitHub webhook route the row names")
	}
}

func (j *joiner) thingLine(it *item) {
	r, v := it.row, it.via
	it.placed = j.placeCode(it)
	var kvHeld *held
	if v.Medium == "nats-kv" && r.ToThing == "" && v.Store != "" {
		kvHeld = j.kvOpeners(it)
	}
	j.citeAll(it, "program")
	var id, name, parent string
	switch {
	case r.ToThing != "":
		id, name = "thing:"+r.ToThing, thingName("thing:"+r.ToThing)
		if strings.HasPrefix(r.ToThing, "nats|stream:") {
			parent = "thing:nats"
		}
	case v.Medium == "postgres":
		if v.Role == "call" || v.Name == "" {
			j.note(r, 2, held{heldOpen, cmp.Or(v.Open, "the statement's tables are not resolved")})
			return
		}
		if v.Store == "" {
			j.note(r, 2, held{heldOpen, "the store is not resolved for table " + v.Name})
			return
		}
		id, name, parent = tableID(v.Store, v.Name), "table "+v.Name, j.tableParent(v.Store, v.Name)
	case v.Medium == "kubernetes":
		kid, words, ok := kubernetesThing(v.Name)
		if !ok {
			j.note(r, 2, held{heldOpen, cmp.Or(v.Open, fmt.Sprintf("the Kubernetes kind or resource is not resolved (%q)", v.Name))})
			return
		}
		id, name, parent = kid, words, ""
	case v.Medium == "nats-kv":
		if v.Store == "" {
			j.note(r, 2, held{heldOpen, "the bucket is not resolved, so its keys join nothing"})
			return
		}
		if kvHeld != nil {
			j.note(r, 2, *kvHeld)
			return
		}
		id, name, parent = "thing:nats|kv:"+v.Store, "bucket "+v.Store, "thing:nats"
	case v.Medium == "jetstream":
		if v.Store == "" {
			j.note(r, 2, held{heldOpen, "the stream is not resolved: " + cmp.Or(v.Open, v.How)})
			return
		}
		id, name, parent = "thing:nats|stream:"+v.Store, "stream "+v.Store, "thing:nats"
	case v.Medium == "github":
		id, name = "thing:github", "GitHub"
	}
	if it.placed.why != nil {
		j.note(r, 1, *it.placed.why)
		return
	}
	t := j.thing(id, name, parent)
	what := v.Name
	switch {
	case v.Medium == "jetstream" && (r.ToThing == "" || v.Name == "" && strings.HasPrefix(r.ToThing, "nats|stream:")):
		op := v.Role
		if v.Defines != "" {
			op = "defines " + v.Defines
		}
		what = name + ": " + op
	case r.ToThing != "", v.Medium == "github":
		what = cmp.Or(v.Name, name)
	case v.Medium == "postgres" || v.Medium == "nats-kv":
		what = name
	}
	thingSends := r.ToThing != "" && thingSenderRoles[v.Role]
	j.status[r].Thing = id
	for _, a := range it.placed.programs {
		var thingEnd *Cite
		if t.Code != nil {
			thingEnd = &Cite{File: t.Code.File, Line: t.Code.Line, Col: t.Code.Col, Side: "thing", Node: id, Program: id, PlacedBy: "row",
				Via: Via{Medium: v.Medium, Name: name, Role: "defines", How: "where the code defines " + name}}
		}
		if thingSends {
			j.addLine(keyOf(v.Medium), what, id, a, thingEnd, j.cite(it, a, "program"), "", fmt.Sprintf("%s sends to the row's end, which %ss", name, v.Role))
			continue
		}
		j.addLine(keyOf(v.Medium), what, a, id, j.cite(it, a, "program"), thingEnd, "", "the row's via names "+name)
	}
}

func (j *joiner) kvOpeners(it *item) *held {
	if it.placed.why != nil || it.placed.actorBy != "" {
		return nil
	}
	v, fn := it.via, ShortSymbol(it.end.Symbol)
	if v.Opened == nil {
		if n := len(it.placed.programs); n > 1 {
			return &held{heldOpen, fmt.Sprintf("the bucket's opener is not traced, and %s runs in %d programs", fn, n)}
		}
		return nil
	}
	op := j.pl.placeEnd(End{File: v.Opened.File, Line: v.Opened.Line, Col: v.Opened.Col, Symbol: v.Opened.Symbol})
	if op.why != nil {
		return &held{op.why.Category, "the bucket's opener " + ShortSymbol(v.Opened.Symbol) + ": " + op.why.Detail}
	}
	var keep []string
	for _, p := range it.placed.programs {
		if slices.Contains(op.programs, p) {
			keep = append(keep, p)
		}
	}
	if len(keep) == 0 {
		return &held{heldOpen, fmt.Sprintf("no program runs both %s and the bucket's opener %s", fn, ShortSymbol(v.Opened.Symbol))}
	}
	it.placed.programs = keep
	for _, p := range keep {
		if u := op.unsettled[p]; u != nil && it.placed.unsettled[p] == nil {
			if it.placed.unsettled == nil {
				it.placed.unsettled = map[string]*Unsettled{}
			}
			it.placed.unsettled[p] = u
		}
	}
	return nil
}

func thingName(id string) string {
	rest := strings.TrimPrefix(id, "thing:")
	switch {
	case strings.HasPrefix(rest, "outside|"):
		return strings.TrimPrefix(rest, "outside|")
	case strings.HasPrefix(rest, "kubernetes|"):
		if words, ok := kubernetesWords(id); ok {
			return words
		}
	case rest == "github":
		return "GitHub"
	case rest == "nats":
		return "NATS"
	case strings.HasPrefix(rest, "nats|stream:"):
		return "stream " + strings.TrimPrefix(rest, "nats|stream:")
	}
	return rest
}

func kubernetesThing(name string) (id, words string, ok bool) {
	f := strings.Fields(name)
	if len(f) == 1 && !strings.ContainsAny(f[0], ":/|") {
		return "thing:kubernetes|kind:" + f[0], "Kubernetes " + f[0], true
	}
	if len(f) != 2 || strings.ContainsAny(f[0], ":|") || strings.Contains(f[1], "|") {
		return "", "", false
	}
	gv, what := f[0], f[1]
	if r, ok := strings.CutPrefix(what, "resource:"); ok {
		if r == "" || strings.Contains(r, "/") {
			return "", "", false
		}
		return "thing:kubernetes|" + gv + "|resource:" + r, "the " + r + " resource (" + gv + ")", true
	}
	if r, ok := strings.CutPrefix(what, "subresource:"); ok {
		if res, sub, _ := strings.Cut(r, "/"); res == "" || sub == "" {
			return "", "", false
		}
		return "thing:kubernetes|" + gv + "|subresource:" + r, "the " + r + " subresource (" + gv + ")", true
	}
	if strings.ContainsAny(what, ":/") {
		return "", "", false
	}
	return "thing:kubernetes|" + gv + "|kind:" + what, "Kubernetes " + what + " (" + gv + ")", true
}

func kubernetesWords(id string) (string, bool) {
	rest, ok := strings.CutPrefix(id, "thing:kubernetes|")
	if !ok {
		return "", false
	}
	name := strings.TrimPrefix(rest, "kind:")
	if name == rest {
		gv, what, _ := strings.Cut(rest, "|")
		name = gv + " " + strings.TrimPrefix(what, "kind:")
	}
	kid, words, ok := kubernetesThing(name)
	return words, ok && kid == id
}

var thingSenderRoles = map[string]bool{"receive": true, "serve": true, "subscribe": true, "reply": true}

func (j *joiner) placeCode(it *item) placed {
	id := it.end.actor()
	if id == "" {
		return j.pl.placeFrom(it.end)
	}
	by := it.end.actorField()
	if strings.HasPrefix(id, "thing:") {
		j.thing(id, thingName(id), "")
		return placed{programs: []string{id}, actorBy: by}
	}
	p := j.pl.keepProduction([]string{id}, false)
	p.actorBy = by
	return p
}

func (j *joiner) cite(it *item, program, side string) *Cite {
	by := "row"
	switch {
	case it.placed.actorBy != "":
		by = it.placed.actorBy
	case it.placed.fromPlacement:
		by = "placement"
	}
	e := it.end
	c := &Cite{File: e.File, Line: e.Line, Col: e.Col, Symbol: e.Symbol, Expr: e.Expr, Side: side, Program: program,
		Node: FunctionNode(program, e.File, e.Symbol), PlacedBy: by, Via: it.via, Row: it.row.ID, row: it.row, Unsettled: it.placed.unsettled[program]}
	if s := j.status[it.row]; s.Node == "" {
		s.Node, s.Program, s.Side = c.Node, program, side
		s.End = &Site{File: e.File, Line: e.Line, Col: e.Col, Symbol: e.Symbol}
	}
	if s := j.status[it.row]; s.Side == side && !slices.Contains(s.Programs, program) {
		s.Programs = append(s.Programs, program)
	}
	return c
}

func (j *joiner) citeAll(it *item, side string) {
	for _, p := range it.placed.programs {
		j.cite(it, p, side)
	}
}

func (j *joiner) addLine(kind, name, from, to string, p, c *Cite, through, how string) {
	k := lineKey{kind, name, from, to}
	l := j.lines[k]
	if l == nil {
		l = &Line{Kind: kind, Name: name, FromProgram: from, ToProgram: to, Through: through}
		j.lines[k] = l
		j.order = append(j.order, k)
	}
	if p != nil {
		l.Ends.From = appendCite(l.Ends.From, *p)
		l.Rows = append(l.Rows, p.Row)
	}
	if c != nil {
		l.Ends.To = appendCite(l.Ends.To, *c)
		if c.Row != "" {
			l.Rows = append(l.Rows, c.Row)
		}
	}
	if how != "" && !slices.Contains(l.How, how) {
		l.How = append(l.How, how)
	}
	for _, x := range []*Cite{p, c} {
		if x == nil || x.row == nil {
			continue
		}
		s := j.status[x.row]
		s.inLine = true
		if !slices.Contains(s.keys, k) {
			s.keys = append(s.keys, k)
		}
	}
}

func appendCite(cs []Cite, c Cite) []Cite {
	for _, x := range cs {
		if x.File == c.File && x.Line == c.Line && x.Col == c.Col && x.Program == c.Program && x.Row == c.Row && x.Via == c.Via {
			return cs
		}
	}
	return append(cs, c)
}

func (j *joiner) joinHTTP(producers, consumers []*item) {
	var served []*item
	for _, c := range consumers {
		testOnly := c.via.OnlyWhen != "" || c.via.Store == "" && c.placed.why != nil && c.placed.why.Category == heldTestOnly
		if familyOf(c.via.Medium) == "http" && !testOnly && !j.serverNotProduction(c) {
			served = append(served, c)
		}
	}
	serverOf := func(c *item) string { return cmp.Or(c.via.Store, c.server) }
	for _, p := range producers {
		if familyOf(p.via.Medium) != "http" {
			continue
		}
		r, v := p.row, p.via
		if v.Name != "" {
			for _, c := range consumers {
				if familyOf(c.via.Medium) == "http" && j.sameStore(v.Store, c.via.Store) && routeMatch(v.Name, c.via.Name) && (v.Store != "" || routeExact(c.via.Name)) {
					c.callers = append(c.callers, p)
				}
			}
		}
		if p.placed.why != nil {
			j.note(r, 1, *p.placed.why)
			continue
		}
		if v.Name == "" {
			j.note(r, 2, held{heldOpen, cmp.Or(v.Open, r.ToOpen, "the route is not resolved")})
			continue
		}
		var found []*item
		for _, c := range served {
			if j.sameStore(v.Store, c.via.Store) && routeMatch(v.Name, c.via.Name) && (v.Store != "" || routeExact(c.via.Name)) {
				found = append(found, c)
			}
		}
		if len(found) == 0 {
			var loose, hooks []string
			for _, c := range served {
				if j.sameStore(v.Store, c.via.Store) && routeMatch(v.Name, c.via.Name) {
					loose = append(loose, serverOf(c))
				}
			}
			for _, c := range consumers {
				if familyOf(c.via.Medium) == "http" && c.via.OnlyWhen != "" && j.sameStore(v.Store, c.via.Store) && routeMatch(v.Name, c.via.Name) {
					hooks = append(hooks, c.via.Name+" (only when "+c.via.OnlyWhen+")")
				}
			}
			slices.Sort(loose)
			slices.Sort(hooks)
			switch {
			case len(hooks) > 0:
				j.note(r, 2, held{heldTestOnly, "only routes a server serves with a test setting take the call: " + strings.Join(slices.Compact(hooks), ", ")})
			case len(loose) > 0:
				j.note(r, 2, held{heldOpen, "the client names no server, and only prefix routes take the call: " + strings.Join(slices.Compact(loose), ", ")})
			case v.Store != "":
				j.note(r, 2, held{heldOpen, fmt.Sprintf("no route read takes the call (named server %s)", v.Store)})
			default:
				j.note(r, 2, held{heldOpen, "no route read takes the call " + v.Name})
			}
			continue
		}
		if v.Store != "" {
			want := j.storeProgram(v.Store)
			var keep []*item
			for _, c := range found {
				if cmp.Or(j.storeProgram(c.via.Store), c.server) == want && want != "" {
					keep = append(keep, c)
				}
			}
			if len(keep) == 0 {
				j.note(r, 2, held{heldOpen, fmt.Sprintf("no route of the named server (%s) matches", v.Store)})
				continue
			}
			found = keep
		}
		best := routeSpecificity(found[0].via.Name)
		for _, c := range found[1:] {
			if s := routeSpecificity(c.via.Name); lessSpec(best, s) {
				best = s
			}
		}
		var top []*item
		servers := map[string]bool{}
		for _, c := range found {
			if routeSpecificity(c.via.Name) == best {
				top = append(top, c)
				servers[serverOf(c)] = true
			}
		}
		if len(servers) > 1 {
			j.note(r, 2, held{heldOpen, "the call matches routes in several servers: " + strings.Join(sortedKeys(servers), ", ")})
			continue
		}
		var resolved []*item
		catchAll := ""
		for _, c := range top {
			switch {
			case c.via.Answers == "not found":
				catchAll = c.via.Name
			case c.unresolved == "":
				resolved = append(resolved, c)
			}
		}
		if len(resolved) == 0 && catchAll != "" {
			j.note(r, 2, held{heldOpen, "the server answers not found: only its catch-all " + catchAll + " takes the call"})
			continue
		}
		if len(resolved) == 0 {
			j.note(r, 2, held{heldOpen, "the route that serves it has no resolved handler"})
			continue
		}
		var literal, slashed []string
		for _, c := range served {
			if servers[serverOf(c)] && !slices.Contains(top, c) && routeMatchLiteral(v.Name, c.via.Name) && !slices.Contains(literal, c.via.Name) {
				literal = append(literal, c.via.Name)
			}
		}
		if v.Escaped != nil && !*v.Escaped {
			for _, c := range served {
				if servers[serverOf(c)] && !slices.Contains(top, c) && !slices.Contains(literal, c.via.Name) &&
					routeMatchSlashed(v.Name, c.via.Name) && lessSpec(best, routeSpecificity(c.via.Name)) && !slices.Contains(slashed, c.via.Name) {
					slashed = append(slashed, c.via.Name)
				}
			}
		}
		slices.Sort(literal)
		slices.Sort(slashed)
		for _, c := range resolved {
			if c.placed.why != nil {
				j.note(r, 2, held{c.placed.why.Category, "the route's handler: " + c.placed.why.Detail})
				continue
			}
			name := requestName(v.Name, c.via.Name)
			for _, a := range p.placed.programs {
				for _, b := range c.placed.programs {
					if a == b {
						j.note(r, 3, held{heldSame, fmt.Sprintf("%s calls %s in its own process", a, c.via.Name)})
						j.note(c.row, 3, held{heldSame, fmt.Sprintf("only %s calls %s", a, c.via.Name)})
						continue
					}
					j.addLine(keyOf(v.Medium), name, a, b, j.cite(p, a, "producer"), j.cite(c, b, "consumer"), "", "a call reaches the most specific route of its server")
					l := j.lines[lineKey{keyOf(v.Medium), name, a, b}]
					l.AlsoLiteral = union(l.AlsoLiteral, literal)
					l.AlsoSlashed = union(l.AlsoSlashed, slashed)
				}
			}
		}
	}
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (j *joiner) joinNATS(producers, consumers []*item) {
	var subs []*item
	for _, c := range consumers {
		if familyOf(c.via.Medium) == "nats" {
			subs = append(subs, c)
		}
	}
	for _, p := range producers {
		if familyOf(p.via.Medium) != "nats" {
			continue
		}
		r, v := p.row, p.via
		if p.placed.why != nil {
			j.note(r, 1, *p.placed.why)
			continue
		}
		if v.Name == "" {
			j.note(r, 2, held{heldOpen, "the subject is not resolved: " + cmp.Or(v.Open, r.ToOpen)})
			continue
		}
		var found []*item
		for _, c := range subs {
			bound := r.Resolved && c.row.Source == r.Source
			if bound && !endIn(c.end, r.To) {
				continue
			}
			if !bound && !(v.Store == "" || c.via.Store == "" || v.Store == c.via.Store) {
				continue
			}
			if !namesMatch("nats", v.Name, c.via.Name) {
				continue
			}
			found = append(found, c)
		}
		if len(found) == 0 {
			j.note(r, 2, held{heldOpen, "no subscriber in the rows reads subject " + v.Name})
			continue
		}
		for _, c := range found {
			if c.placed.why != nil {
				j.note(r, 2, held{c.placed.why.Category, "its reader: " + c.placed.why.Detail})
				continue
			}
			through := "thing:nats"
			if store := cmp.Or(v.Store, c.via.Store); store != "" && (v.Medium == "jetstream" || c.via.Medium == "jetstream") {
				through = "thing:nats|stream:" + store
				j.thing(through, "stream "+store, "thing:nats")
			} else {
				j.thing(through, "NATS", "")
			}
			name := c.via.Name
			for _, a := range p.placed.programs {
				for _, b := range c.placed.programs {
					if a == b {
						j.note(r, 3, held{heldSame, fmt.Sprintf("%s publishes %s to its own subscriber", a, v.Name)})
						j.note(c.row, 3, held{heldSame, fmt.Sprintf("only %s publishes to %s", a, name)})
						continue
					}
					j.addLine("nats", name, a, b, j.cite(p, a, "producer"), j.cite(c, b, "consumer"), through, "a subject fits the subscriber's filter")
				}
			}
		}
	}
}

func endIn(e End, ends []End) bool {
	for _, x := range ends {
		if x.File == e.File && x.Line == e.Line && x.Col == e.Col {
			return true
		}
	}
	return false
}

func (j *joiner) joinDirect(producers, consumers []*item) {
	receivers := map[string][]*item{}
	for _, c := range consumers {
		if c.via.Medium != "process" && c.via.Medium != "stream" {
			continue
		}
		seen := map[string]bool{}
		for _, e := range append([]End{c.row.From[0]}, c.row.To...) {
			k := c.via.Medium + " " + e.site()
			if !seen[k] {
				receivers[k] = append(receivers[k], c)
				seen[k] = true
			}
		}
	}
	for _, p := range producers {
		v := p.via
		if v.Medium != "process" && v.Medium != "stream" {
			continue
		}
		r := p.row
		if p.placed.why != nil {
			j.note(r, 1, *p.placed.why)
			continue
		}
		if !r.Resolved {
			j.note(r, 2, held{heldOpen, cmp.Or(v.Open, r.ToOpen, "the receiver is not resolved")})
			continue
		}
		joined := false
		for _, e := range r.To {
			for _, c := range receivers[v.Medium+" "+e.site()] {
				if v.Medium == "stream" && v.Name != "" && c.via.Name != "" && v.Name != c.via.Name {
					continue
				}
				if c.placed.why != nil {
					j.note(r, 2, held{c.placed.why.Category, "its receiver: " + c.placed.why.Detail})
					continue
				}
				joined = true
				name := c.via.Name
				if v.Medium == "process" {
					name = ProgramName(c.placed.programs[0])
				}
				for _, a := range p.placed.programs {
					for _, b := range c.placed.programs {
						if a == b {
							j.note(r, 3, held{heldSame, fmt.Sprintf("%s %ss to itself", a, v.Role)})
							continue
						}
						what := "a start reaches the command its row resolved"
						if v.Medium == "stream" {
							what = "a frame reaches the receive case its row resolved"
						}
						j.addLine(v.Medium, name, a, b, j.cite(p, a, "producer"), j.cite(c, b, "consumer"), "", what)
					}
				}
			}
		}
		if !joined {
			j.note(r, 2, held{heldOpen, "the resolved receiver has no receive row of its own"})
		}
	}
}

func (j *joiner) joinByName(producers, consumers []*item) {
	servers := map[[2]string][]*item{}
	for _, c := range consumers {
		if c.via.Medium == "postgres" && c.via.Role == "serve" {
			k := [2]string{c.via.Store, c.via.Name}
			servers[k] = append(servers[k], c)
		}
	}
	for _, p := range producers {
		v, r := p.via, p.row
		if v.Medium != "postgres" {
			continue
		}
		if p.placed.why != nil {
			j.note(r, 1, *p.placed.why)
			continue
		}
		matched := servers[[2]string{v.Store, v.Name}]
		if len(matched) == 0 {
			j.note(r, 2, held{heldOpen, fmt.Sprintf("no row serves %s in %s", v.Name, v.Store)})
			continue
		}
		for _, c := range matched {
			if c.placed.why != nil {
				j.note(r, 2, held{c.placed.why.Category, "its server: " + c.placed.why.Detail})
				continue
			}
			for _, a := range p.placed.programs {
				for _, b := range c.placed.programs {
					if a == b {
						j.note(r, 3, held{heldSame, fmt.Sprintf("%s %ss itself", a, v.Role)})
						continue
					}
					j.addLine("postgres", v.Name, a, b, j.cite(p, a, "producer"), j.cite(c, b, "consumer"), "", "a call reaches the row that serves the same name in the same store")
				}
			}
		}
	}
}

// FunctionNode is the contract's node id of a function inside a program.
func FunctionNode(program, file, symbol string) string {
	if strings.HasPrefix(program, "thing:") {
		return program
	}
	return PackageNode(program, file) + "|fn:" + ShortSymbol(symbol)
}

// PackageNode is the node id of the package (a Go package's folder, a TypeScript file's folder).
func PackageNode(program, file string) string { return program + "|pkg:" + path.Dir(file) }

var importPath = regexp.MustCompile(`[A-Za-z0-9_.\-~]*(/[A-Za-z0-9_.\-~]+)+\.`)

// ShortSymbol removes import paths from a Go symbol: (*github.com/x/y/stream.Conn).AckTurnEnd
// becomes (*Conn).AckTurnEnd.
func ShortSymbol(symbol string) string { return importPath.ReplaceAllString(symbol, "") }

func (l *Line) finish(provisional bool) {
	sortCites := func(cs []Cite) {
		slices.SortFunc(cs, func(a, b Cite) int {
			return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Col, b.Col), cmp.Compare(a.Row, b.Row))
		})
	}
	sortCites(l.Ends.From)
	sortCites(l.Ends.To)
	l.From = commonNode(l.FromProgram, l.Ends.From)
	l.To = commonNode(l.ToProgram, l.Ends.To)
	slices.Sort(l.Rows)
	l.Rows = slices.Compact(l.Rows)
	slices.Sort(l.How)
	l.Gates = []string{GateKey(l.Kind, l.FromProgram)}
	for _, c := range append(slices.Clone(l.Ends.From), l.Ends.To...) {
		if c.PlacedBy == "placement" && !slices.Contains(l.Gates, "placement") {
			l.Gates = append(l.Gates, "placement")
		}
	}
	l.Provisional = provisional && slices.Contains(l.Gates, "placement")
	l.Coupling = coupling(l)
	l.ID = HashJSON(map[string]any{"kind": l.Kind, "name": l.Name, "from": l.From, "to": l.To, "from_program": l.FromProgram,
		"to_program": l.ToProgram, "through": l.Through, "gates": l.Gates, "ends": l.Ends, "also_literal": l.AlsoLiteral, "also_slashed": l.AlsoSlashed})
}

func commonNode(program string, cs []Cite) string {
	if strings.HasPrefix(program, "thing:") || len(cs) == 0 {
		return program
	}
	fn, pkg := cs[0].Node, PackageNode(program, cs[0].File)
	for _, c := range cs[1:] {
		if c.Node != fn {
			fn = ""
		}
		if PackageNode(program, c.File) != pkg {
			pkg = ""
		}
	}
	return cmp.Or(fn, pkg, program)
}

func coupling(l *Line) string {
	media := map[string]bool{}
	waits := false
	for _, c := range append(slices.Clone(l.Ends.From), l.Ends.To...) {
		media[c.Via.Medium] = true
		waits = waits || c.Via.Waits
	}
	switch {
	case waits:
		return "waits"
	case media["http"] || media["websocket"]:
		return ""
	case media["process"]:
		return "starts"
	case media["jetstream"] || media["nats-kv"] || media["postgres"] || media["kubernetes"]:
		return "kept"
	case media["nats"]:
		return "lost"
	}
	return ""
}
