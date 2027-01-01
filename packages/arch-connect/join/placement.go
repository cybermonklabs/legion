package join

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
)

// Program is one process image as it is started: a part of the picture.
type Program struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Entry struct {
		File   string `json:"file"`
		Line   int    `json:"line"`
		Symbol string `json:"symbol,omitempty"`
	} `json:"entry"`
	Production *Production `json:"production"`
	Outputs    []string    `json:"outputs,omitempty"`
	BuiltBy    []string    `json:"built_by,omitempty"`
}

// Production is the evidence that a program runs in production: who starts it (started_by: code,
// image, person, release), the site that shows it, and further evidence under also.
type Production struct {
	StartedBy string     `json:"started_by,omitempty"`
	Why       string     `json:"why"`
	File      string     `json:"file,omitempty"`
	Line      int        `json:"line,omitempty"`
	Note      string     `json:"note,omitempty"`
	Also      []Evidence `json:"also,omitempty"`
}

// Evidence is one more site that shows a program runs in production.
type Evidence struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Why  string `json:"why"`
}

// Placement says which programs run each code end (legion-placement/1).
type Placement struct {
	Format              string                           `json:"format"`
	Commit              string                           `json:"commit"`
	Programs            []Program                        `json:"programs"`
	ByFunction          map[string][]string              `json:"by_function"`
	ByFile              map[string][]string              `json:"by_file"`
	NotProduction       []NotProduced                    `json:"not_production"`
	Provisional         bool                             `json:"provisional,omitempty"`
	ProvisionalWhy      string                           `json:"provisional_why,omitempty"`
	Sources             []string                         `json:"sources,omitempty"`
	Unsettled           map[string]map[string]*Unsettled `json:"unsettled,omitempty"`
	Pruned              map[string]map[string]*Unsettled `json:"pruned,omitempty"`
	PrunedRecords       int                              `json:"-"`
	PrunedNotProduction int                              `json:"-"`

	byID     map[string]*Program
	notOut   map[string]string
	byOutput map[string]string
}

// NotProduced is a program, or a group of usage-only programs, the placement shows is not
// production: by its name (a folder, the legion words) and, when the placement gives it, its id.
type NotProduced struct {
	Name string `json:"name"`
	ID   string `json:"id,omitempty"`
	Why  string `json:"why"`
}

// Unsettled is why a program by_function lists for a function is not settled: the reason in plain
// words, the branch (or the call that takes the callback back out) and, when there is one, the
// call that binds the argument. Lines, when given, narrows the mark to the function's sites at
// those lines (a branch inside the function that chooses between its row ends).
type Unsettled struct {
	ProgramSettled *bool   `json:"program_settled"`
	SettledWhy     string  `json:"settled_why"`
	Branch         *SiteAt `json:"branch"`
	SetAt          *SiteAt `json:"set_at,omitempty"`
	Lines          []int   `json:"lines,omitempty"`
}

func (u *Unsettled) covers(line int) bool {
	return u.Lines == nil || line == 0 || slices.Contains(u.Lines, line)
}

func (u *Unsettled) prunes(line int) bool {
	return u.Lines == nil || slices.Contains(u.Lines, line)
}

func (u *Unsettled) notRun() string {
	w := u.SettledWhy
	if at := fmt.Sprintf("%s:%d", path.Base(u.Branch.File), u.Branch.Line); !strings.Contains(u.SettledWhy, at) {
		w += fmt.Sprintf(" (%s:%d)", u.Branch.File, u.Branch.Line)
	}
	return w
}

// SiteAt is a file and a line.
type SiteAt struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

// Words: the reason the page shows, "program not settled: <settled_why>", with the branch's site
// when the reason does not already name it.
func (u *Unsettled) Words() string {
	w := "program not settled: " + u.SettledWhy
	if at := fmt.Sprintf("%s:%d", path.Base(u.Branch.File), u.Branch.Line); !strings.Contains(u.SettledWhy, at) {
		w += fmt.Sprintf(" (%s:%d)", u.Branch.File, u.Branch.Line)
	}
	return w
}

// ReadPlacement reads placement files of the same shape (the Go placement, the TypeScript
// placement) and merges them: programs by id, by_function and by_file by key.
func ReadPlacement(paths ...string) (*Placement, error) {
	out := &Placement{Format: "legion-placement/1", ByFunction: map[string][]string{}, ByFile: map[string][]string{}, Unsettled: map[string]map[string]*Unsettled{},
		Pruned: map[string]map[string]*Unsettled{}}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		var one Placement
		if err := json.Unmarshal(data, &one); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		if one.Format != "legion-placement/1" {
			return nil, fmt.Errorf("%s: format %q, want legion-placement/1", p, one.Format)
		}
		if err := out.merge(&one); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		out.Sources = append(out.Sources, path.Base(p))
	}
	out.index()
	seen := map[string]string{}
	for _, prog := range out.Programs {
		for _, o := range prog.Outputs {
			if other, ok := seen[o]; ok && other != prog.ID {
				return nil, fmt.Errorf("the bundle %s is the output of both %s and %s", o, other, prog.ID)
			}
			seen[o] = prog.ID
		}
	}
	return out, nil
}

func (p *Placement) merge(one *Placement) error {
	if p.Commit != "" && one.Commit != "" && !sameCommit(p.Commit, one.Commit) {
		return fmt.Errorf("commit %s, the other placement is at %s", one.Commit, p.Commit)
	}
	if p.Commit == "" || len(one.Commit) > len(p.Commit) {
		p.Commit = one.Commit
	}
	p.Programs = append(p.Programs, one.Programs...)
	for k, v := range one.ByFunction {
		p.ByFunction[k] = union(p.ByFunction[k], v)
	}
	for k, v := range one.ByFile {
		p.ByFile[k] = union(p.ByFile[k], v)
	}
	p.NotProduction = append(p.NotProduction, one.NotProduction...)
	known := map[string]bool{}
	for _, prog := range one.Programs {
		known[prog.ID] = true
	}
	notProd := map[string]bool{}
	for _, np := range one.NotProduction {
		if np.ID != "" {
			notProd[np.ID], known[np.ID] = true, true
		}
	}
	for _, marks := range []struct {
		name    string
		settled bool
		in      map[string]map[string]*Unsettled
		out     map[string]map[string]*Unsettled
	}{{"unsettled", false, one.Unsettled, p.Unsettled}, {"pruned", true, one.Pruned, p.Pruned}} {
		for _, k := range sortedMapKeys(marks.in) {
			for _, prog := range sortedMapKeys(marks.in[k]) {
				u := marks.in[k][prog]
				listed := slices.Contains(one.ByFunction[k], prog)
				record := marks.settled && !listed && known[prog] && u != nil && u.ProgramSettled != nil && !*u.ProgramSettled && u.Lines == nil
				switch {
				case !listed && !record && !(marks.settled && notProd[prog]):
					return fmt.Errorf("%s names function %s in program %s, which its by_function does not list", marks.name, k, prog)
				case u == nil || u.ProgramSettled == nil || (*u.ProgramSettled != marks.settled && !record):
					return fmt.Errorf("%s %s in %s: program_settled must be %v", marks.name, k, prog, marks.settled)
				case strings.TrimSpace(u.SettledWhy) == "":
					return fmt.Errorf("%s %s in %s: no settled_why", marks.name, k, prog)
				case u.Branch == nil || u.Branch.File == "" || u.Branch.Line <= 0:
					return fmt.Errorf("%s %s in %s: no branch site", marks.name, k, prog)
				case u.SetAt != nil && (u.SetAt.File == "" || u.SetAt.Line <= 0):
					return fmt.Errorf("%s %s in %s: set_at has no file or line", marks.name, k, prog)
				case u.Lines != nil && (len(u.Lines) == 0 || slices.Min(u.Lines) <= 0):
					return fmt.Errorf("%s %s in %s: lines must list positive line numbers", marks.name, k, prog)
				}
				switch {
				case record:
					p.PrunedRecords++
					continue
				case !listed:
					p.PrunedNotProduction++
					continue
				}
				if marks.out[k] == nil {
					marks.out[k] = map[string]*Unsettled{}
				}
				if _, dup := marks.out[k][prog]; !dup {
					marks.out[k][prog] = u
				}
			}
		}
	}
	p.Provisional = p.Provisional || one.Provisional
	if one.ProvisionalWhy != "" {
		p.ProvisionalWhy = strings.TrimSpace(p.ProvisionalWhy + " " + one.ProvisionalWhy)
	}
	return nil
}

func sameCommit(a, b string) bool { return strings.HasPrefix(a, b) || strings.HasPrefix(b, a) }

func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, x := range b {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	slices.Sort(out)
	return out
}

func (p *Placement) index() {
	p.byID = map[string]*Program{}
	for i := range p.Programs {
		p.byID[p.Programs[i].ID] = &p.Programs[i]
	}
	p.notOut = map[string]string{}
	for _, n := range p.NotProduction {
		p.notOut[n.Name] = n.Why
		if n.ID != "" {
			p.notOut[n.ID] = n.Why
		}
	}
	p.byOutput = map[string]string{}
	for _, prog := range p.Programs {
		for _, o := range prog.Outputs {
			p.byOutput[o] = prog.ID
		}
	}
}

// Program returns the program with this id, or nil.
func (p *Placement) Program(id string) *Program { return p.byID[id] }

type status int

const (
	unknown status = iota
	production
	notProduction
)

func (p *Placement) status(id string) status {
	prog := p.byID[id]
	if prog == nil {
		return unknown
	}
	if prog.Production != nil {
		return production
	}
	if _, ok := p.notOut[prog.ID]; ok {
		return notProduction
	}
	if _, ok := p.notOut[prog.Name]; ok {
		return notProduction
	}
	return unknown
}

func (p *Placement) shownNotProduction(id string) bool {
	if p.status(id) == notProduction {
		return true
	}
	_, listed := p.notOut[id]
	return p.byID[id] == nil && listed
}

type held struct {
	Category string
	Detail   string
}

func (h held) String() string { return h.Category + ": " + h.Detail }

const (
	heldOpen       = "open end"
	heldTestOnly   = "test-only"
	heldSame       = "both ends in one program"
	heldUnplaced   = "end not placed"
	heldNotCross   = "not a crossing"
	heldNotPassed  = "kind not passed"
	heldUnsettled  = "program not settled"
	heldNotRun     = "not run"
	heldFoundWrong = "a check found this line wrong"
)

type placed struct {
	programs      []string
	fromPlacement bool
	why           *held
	actorBy       string
	unsettled     map[string]*Unsettled
}

func (p *Placement) placeEnd(e End) placed {
	key := e.Symbol
	if !strings.HasSuffix(e.File, ".go") {
		key = TSFunctionKey(e.File, e.Symbol)
	}
	ids, known := p.ByFunction[key]
	switch {
	case !known && strings.HasSuffix(e.File, ".go"):
		return placed{why: &held{heldUnplaced, "the placement does not name function " + e.Symbol}}
	case !known:
		if ids, known = p.ByFile[e.File]; !known {
			return placed{why: &held{heldUnplaced, "the placement names neither function " + key + " nor file " + e.File}}
		}
		return p.keepProduction(ids, true)
	}
	var pruned *Unsettled
	ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		u := p.Pruned[key][id]
		if u != nil && u.prunes(e.Line) {
			pruned = cmp.Or(pruned, u)
			return true
		}
		return false
	})
	if len(ids) == 0 && pruned != nil {
		return placed{why: &held{heldNotRun, pruned.notRun()}}
	}
	pl := p.keepProduction(ids, true)
	for _, id := range pl.programs {
		if u := p.Unsettled[key][id]; u != nil && u.covers(e.Line) {
			if pl.unsettled == nil {
				pl.unsettled = map[string]*Unsettled{}
			}
			pl.unsettled[id] = u
		}
	}
	return pl
}

func (p *Placement) runsAt(fn string, line int, id string) bool {
	u := p.Pruned[fn][id]
	return slices.Contains(p.ByFunction[fn], id) && (u == nil || !u.prunes(line))
}

type giver struct {
	fn   string
	line int
}

func (p *Placement) unsettledBy(pl *placed, id string, givers []giver) {
	var first *Unsettled
	for _, g := range givers {
		if !p.runsAt(g.fn, g.line, id) {
			continue
		}
		u := p.Unsettled[g.fn][id]
		if u == nil || !u.covers(g.line) {
			return
		}
		first = cmp.Or(first, u)
	}
	if first != nil && pl.unsettled[id] == nil {
		if pl.unsettled == nil {
			pl.unsettled = map[string]*Unsettled{}
		}
		pl.unsettled[id] = first
	}
}

func (p *Placement) placeFrom(e End) placed {
	pl := p.placeEnd(e)
	if pl.why == nil && len(e.StoreFrom) > 0 {
		pl = p.storeFrom(e, pl)
	}
	if pl.why == nil && len(e.MadeAt) > 0 {
		pl = p.madeAt(e, pl)
	}
	return pl
}

func (p *Placement) storeFrom(e End, pl placed) placed {
	var ids []string
	var known bool
	for _, f := range e.StoreFrom {
		got, ok := p.ByFunction[f]
		got = slices.DeleteFunc(slices.Clone(got), func(id string) bool { return !p.runsAt(f, 0, id) })
		ids, known = append(ids, got...), known || ok
	}
	fn, givers := ShortSymbol(e.Symbol), make([]string, len(e.StoreFrom))
	for i, f := range e.StoreFrom {
		givers[i] = ShortSymbol(f)
	}
	if !known {
		return placed{why: &held{heldUnplaced, "the placement names none of the functions that give " + fn + " its store: " + strings.Join(givers, ", ")}}
	}
	gp := p.keepProduction(ids, true)
	if gp.why != nil {
		return placed{why: &held{gp.why.Category, "the functions that give " + fn + " its store (" + strings.Join(givers, ", ") + "): " + gp.why.Detail}}
	}
	keep := slices.DeleteFunc(slices.Clone(pl.programs), func(id string) bool { return !slices.Contains(gp.programs, id) })
	if len(keep) == 0 {
		return placed{why: &held{heldOpen, fmt.Sprintf("no program runs both %s and a function that gives it its store (%s)", fn, strings.Join(givers, ", "))}}
	}
	pl.programs = keep
	gs := make([]giver, len(e.StoreFrom))
	for i, f := range e.StoreFrom {
		gs[i] = giver{f, 0}
	}
	for _, id := range keep {
		p.unsettledBy(&pl, id, gs)
	}
	return pl
}

func (p *Placement) madeAt(e End, pl placed) placed {
	fn := ShortSymbol(e.Symbol)
	var calls, ids []string
	known := false
	for _, m := range e.MadeAt {
		at := fmt.Sprintf("%s:%d", m.File, m.Line)
		calls = append(calls, at+" in "+ShortSymbol(m.Symbol))
		got, ok := p.ByFunction[m.Symbol]
		known = known || ok
		for _, id := range got {
			if prog := p.byID[id]; prog != nil && prog.Kind == "legion-command" && !slices.Contains(prog.BuiltBy, at) {
				continue
			}
			if !p.runsAt(m.Symbol, m.Line, id) {
				continue
			}
			ids = append(ids, id)
		}
	}
	if !known {
		return placed{why: &held{heldUnplaced, "the placement names none of the functions that hold the calls that give " + fn + " this row's value: " + strings.Join(calls, ", ")}}
	}
	keep := slices.DeleteFunc(slices.Clone(pl.programs), func(id string) bool { return !slices.Contains(ids, id) })
	if len(keep) == 0 {
		return placed{why: &held{heldOpen, fmt.Sprintf("no program runs both %s and a call that gives it this row's value (%s)", fn, strings.Join(calls, ", "))}}
	}
	pl.programs = keep
	for _, id := range keep {
		var givers []giver
		for _, m := range e.MadeAt {
			if prog := p.byID[id]; prog != nil && prog.Kind == "legion-command" && !slices.Contains(prog.BuiltBy, fmt.Sprintf("%s:%d", m.File, m.Line)) {
				continue
			}
			givers = append(givers, giver{m.Symbol, m.Line})
		}
		p.unsettledBy(&pl, id, givers)
	}
	return pl
}

// TSFunctionKey is a TypeScript function's by_function key: its file and its symbol as the row's
// end writes them ("packages/pi-shared/src/daemon-client.ts#DaemonClient.retry"). A bare symbol
// repeats across files ("publish" in seven), and Go keys never hold "#".
func TSFunctionKey(file, symbol string) string { return file + "#" + symbol }

func (p *Placement) placedByFile(e End) bool {
	if e.File == "" || strings.HasSuffix(e.File, ".go") {
		return false
	}
	_, byFn := p.ByFunction[TSFunctionKey(e.File, e.Symbol)]
	_, byFile := p.ByFile[e.File]
	return !byFn && byFile
}

func (p *Placement) keepProduction(ids []string, fromPlacement bool) placed {
	var prod, unsure, others []string
	for _, id := range ids {
		switch p.status(id) {
		case production:
			prod = append(prod, id)
		case unknown:
			unsure = append(unsure, id)
		default:
			others = append(others, id)
		}
	}
	if len(prod) > 0 {
		sort.Strings(prod)
		return placed{programs: prod, fromPlacement: fromPlacement}
	}
	if len(unsure) > 0 {
		return placed{why: &held{heldUnplaced, "only programs not shown to be production or not reach it: " + strings.Join(unsure, ", ")}}
	}
	if len(others) > 0 {
		return placed{why: &held{heldTestOnly, "no production program reaches it; only " + strings.Join(others, ", ")}}
	}
	return placed{why: &held{heldTestOnly, "no program's entry reaches it"}}
}

// ProgramID is the contract's id of a reach entry: a `legion` command by its words, a Go main by
// the repository folder of its main package.
func ProgramID(entryName, entryFile string) string {
	if entryName == "legion" || strings.HasPrefix(entryName, "legion ") {
		return "prog:" + entryName
	}
	return "prog:" + path.Dir(entryFile)
}

// ProgramName is how the program is started: the `legion` words, or a Go main's binary (its
// folder's name; "parent/cmd" when the folder is only called cmd).
func ProgramName(id string) string {
	name := strings.TrimPrefix(id, "prog:")
	if strings.HasPrefix(name, "legion") && !strings.Contains(name, "/") {
		return name
	}
	if strings.HasPrefix(name, "ts:") {
		return strings.TrimPrefix(name, "ts:")
	}
	base := path.Base(name)
	if base == "cmd" {
		return path.Base(path.Dir(name)) + "/cmd"
	}
	return base
}

// ProvisionalPlacement builds a placement from entry reach (a legion-connections/2 file with
// entries and reach_by_function) until the placement lane delivers one. Every program it names is
// marked provisional. Production: the seed programs (repository folders of Go mains), every
// `legion` command (the legion binary is a seed), and, repeatedly, every entry that a production
// program's code starts (each start cites its file and line). Every other program is listed as not
// shown to be production.
func ProvisionalPlacement(reach *RowFile, seeds []string, why string) *Placement {
	p := &Placement{Format: "legion-placement/1", Commit: reach.Commit, ByFunction: map[string][]string{}, ByFile: map[string][]string{},
		Provisional: true, ProvisionalWhy: why, Sources: []string{reach.Label}}
	ids := map[string]string{}
	for _, e := range reach.Entries {
		id := ProgramID(e.Name, e.File)
		ids[e.Name] = id
		if p.byID == nil {
			p.byID = map[string]*Program{}
		}
		if _, dup := p.byID[id]; dup {
			continue
		}
		kind := "go-main"
		if strings.HasPrefix(id, "prog:legion") {
			kind = "legion-command"
		}
		prog := Program{ID: id, Name: ProgramName(id), Kind: kind}
		prog.Entry.File, prog.Entry.Line = e.File, e.Line
		p.Programs = append(p.Programs, prog)
		p.byID[id] = &p.Programs[len(p.Programs)-1]
	}
	add := func(symbol string, names []string) {
		for _, n := range names {
			if id, ok := ids[n]; ok {
				if !slices.Contains(p.ByFunction[symbol], id) {
					p.ByFunction[symbol] = append(p.ByFunction[symbol], id)
				}
			}
		}
		if _, ok := p.ByFunction[symbol]; !ok {
			p.ByFunction[symbol] = []string{}
		}
	}
	for symbol, names := range reach.ReachByFunction {
		add(symbol, names)
	}
	for _, r := range reach.Rows {
		for _, e := range append(slices.Clone(r.From), r.To...) {
			if e.Reach != nil && strings.HasSuffix(e.File, ".go") {
				add(e.Symbol, *e.Reach)
			}
		}
	}
	for k := range p.ByFunction {
		sort.Strings(p.ByFunction[k])
	}
	p.index()
	setProduction := func(id, why, file string, line int) {
		p.byID[id].Production = &Production{Why: why, File: file, Line: line}
	}
	for i := range p.Programs {
		prog := &p.Programs[i]
		dir := strings.TrimPrefix(prog.ID, "prog:")
		if prog.Kind == "legion-command" {
			setProduction(prog.ID, "provisional: a command of the legion binary, a seed program", "", 0)
		} else if slices.Contains(seeds, dir) {
			setProduction(prog.ID, "provisional: a seed program", "", 0)
		}
	}
	at := map[string]string{}
	for _, r := range reach.Rows {
		for _, e := range r.From {
			at[fmt.Sprintf("%s:%d", e.File, e.Line)] = e.Symbol
		}
	}
	rowsByIndex := map[int]*Row{}
	for i := range reach.Rows {
		rowsByIndex[reach.Rows[i].Index] = &reach.Rows[i]
	}
	for changed := true; changed; {
		changed = false
		for _, e := range reach.Entries {
			id := ids[e.Name]
			if p.byID[id].Production != nil {
				continue
			}
			for _, st := range e.Starts {
				symbol := at[fmt.Sprintf("%s:%d", st.File, st.Line)]
				if st.Row != nil && rowsByIndex[*st.Row] != nil && len(rowsByIndex[*st.Row].From) > 0 {
					symbol = rowsByIndex[*st.Row].From[0].Symbol
				}
				starter := p.keepProduction(p.ByFunction[symbol], true)
				if symbol == "" || len(starter.programs) == 0 {
					continue
				}
				setProduction(id, fmt.Sprintf("provisional: started by %s at %s:%d", strings.Join(starter.programs, ", "), st.File, st.Line), st.File, st.Line)
				changed = true
				break
			}
		}
	}
	for _, prog := range p.Programs {
		if prog.Production == nil {
			p.NotProduction = append(p.NotProduction, NotProduced{Name: prog.ID, ID: prog.ID,
				Why: "provisional: not shown to be started by a release, an image, a deployment or Legion's own code"})
		}
	}
	p.index()
	return p
}
