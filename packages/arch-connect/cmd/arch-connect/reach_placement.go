package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/types"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

var reachPlacementOut string

var reachArchivePaths = []string{".github/workflows", ".github/scripts", "tools"}

const reachGroupWhy = "its runner only prints usage or help text (cobra Usage, UsageString or Help) and runs no Legion code"

var reachTypeScriptNotes = map[string]string{
	"legion working-copy": "TypeScript code also starts it: packages/claude-envoy/src/legion/codex-working-copy.ts:93 (the Codex worker plugin); the TypeScript lane's placement.ts.json records that start",
}

type reachProduction struct {
	StartedBy string      `json:"started_by"`
	Why       string      `json:"why"`
	File      string      `json:"file"`
	Line      int         `json:"line"`
	Also      []reachSite `json:"also,omitempty"`
	Note      string      `json:"note,omitempty"`
}

type reachNotLoaded struct {
	Name string `json:"name"`
	Why  string `json:"why"`
	File string `json:"file"`
	Line int    `json:"line"`
}

type reachProgramEntry struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Symbol string `json:"symbol"`
}

type reachProgram struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Kind       string            `json:"kind"`
	Entry      reachProgramEntry `json:"entry"`
	Production reachProduction   `json:"production"`
	BuiltBy    []string          `json:"built_by,omitempty"`
}

type reachNotProduction struct {
	Name string `json:"name"`
	ID   string `json:"id"`
	Why  string `json:"why"`
}

type reachPlacementCounts struct {
	Programs      int `json:"programs"`
	GoMains       int `json:"go_mains"`
	Commands      int `json:"legion_commands"`
	NotProduction int `json:"not_production"`
	Functions     int `json:"functions"`
	InNone        int `json:"in_no_program"`
	InOne         int `json:"in_one_program"`
	InSeveral     int `json:"in_several_programs"`
	TestOnly      int `json:"test_only"`
	StartedByCode int `json:"started_by_code"`
	Pruned        int `json:"pruned_placements"`
	PrunedSites   int `json:"pruned_site_marks"`
}

type reachPlacement struct {
	Format             string                               `json:"format"`
	Commit             string                               `json:"commit"`
	Generator          generator                            `json:"generator"`
	Programs           []reachProgram                       `json:"programs"`
	ByFunction         map[string][]string                  `json:"by_function"`
	ByFile             map[string][]string                  `json:"by_file"`
	NotProduction      []reachNotProduction                 `json:"not_production"`
	TestOnlyByFunction map[string][]string                  `json:"test_only_by_function"`
	NotLoaded          []reachNotLoaded                     `json:"not_loaded"`
	Pruned             map[string]map[string]reachUnsettled `json:"pruned,omitempty"`
	Counts             reachPlacementCounts                 `json:"counts"`
	starts             []reachStartRow
}

type reachProgramOf struct {
	entry     entryRoot
	id        string
	name      string
	kind      string
	dir       string
	set       map[*ssa.Function]bool
	unsettled map[*ssa.Function]*reachWhy
	blocks    reachBlocks
	group     bool
}

func (p *reachProgramOf) runs(fn *ssa.Function) bool {
	return p.set[fn] && p.unsettled[fn] == nil
}

type reachStartOf struct {
	target string
	site   reachSite
	holder *ssa.Function
	steps  []reachStep
	script int
	also   []reachSite
}

func reachProgramID(name string) string { return "prog:" + name }

func reachShortSymbol(fn *ssa.Function) string {
	text := fn.String()
	if fn.Pkg != nil {
		p := fn.Pkg.Pkg.Path()
		text = strings.ReplaceAll(text, p, path.Base(p))
	}
	return text
}

func (r *reachResult) reachSymbols(fn *ssa.Function) []string {
	key := functionKey(fn)
	symbols := []string{fn.String(), key}
	if obj, ok := fn.Object().(*types.Func); ok {
		symbols = append(symbols, obj.FullName())
	}
	for symbol := range r.aliases[key] {
		symbols = append(symbols, symbol)
	}
	slices.Sort(symbols)
	return slices.Compact(symbols)
}

func (r *reachResult) reachRepoFunction(fn *ssa.Function) bool {
	origin := functionOrigin(fn)
	if origin.Pkg == nil || !r.graph.repo[origin.Pkg.Pkg.Path()] {
		return false
	}
	return fn.Synthetic == "" || fn.Origin() != nil
}

func (r *reachResult) reachGroup(entry entryRoot) bool {
	if len(entry.runners) == 0 {
		return false
	}
	usage := false
	for _, fn := range entry.runners {
		if len(fn.AnonFuncs) > 0 {
			return false
		}
		for _, block := range fn.Blocks {
			for _, ins := range block.Instrs {
				call, ok := ins.(ssa.CallInstruction)
				if !ok || call.Common().IsInvoke() {
					continue
				}
				if _, builtin := call.Common().Value.(*ssa.Builtin); builtin {
					continue
				}
				callee := call.Common().StaticCallee()
				if callee == nil || r.reachRepoFunction(callee) {
					return false
				}
				if callee.Signature.Recv() != nil && commandType(callee.Signature.Recv().Type()) {
					switch callee.Name() {
					case "Usage", "UsageString", "Help":
						usage = true
					}
				}
			}
		}
	}
	return usage
}

func reachOwnRoot(entry entryRoot, shared map[*ssa.Function]int) *ssa.Function {
	for _, fn := range entry.roots {
		if shared[fn] == 1 {
			return fn
		}
	}
	if len(entry.roots) > 0 {
		return entry.roots[0]
	}
	return nil
}

func reachLegionWords(call reachShellCall) []string {
	words, fixed := call.words, call.fixed
	i := 0
prefix:
	for i < len(words) && fixed[i] {
		switch words[i] {
		case "exec", "command":
			i++
		case "env":
			i++
			for i < len(words) && fixed[i] && strings.Contains(words[i], "=") {
				i++
			}
		default:
			break prefix
		}
	}
	var out []string
	for ; i < len(words) && fixed[i]; i++ {
		out = append(out, words[i])
	}
	return out
}

func (r *reachResult) placement(root string) (reachPlacement, error) {
	release, err := reachReleases(root)
	if err != nil {
		return reachPlacement{}, err
	}
	have := map[string]bool{}
	for _, entry := range r.entries {
		have[path.Dir(entry.File)] = true
	}
	modules := map[string]bool{}
	for _, main := range release.mains {
		if have[main.dir] {
			continue
		}
		for dir := main.dir; dir != "." && dir != "/" && dir != ""; dir = path.Dir(dir) {
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(dir), "go.mod")); err == nil {
				if !slices.Contains(modulePaths, dir) {
					modules[dir] = true
				}
				break
			}
		}
	}
	var failed []reachNotLoaded
	worlds := r.worlds
	for _, module := range slices.Sorted(maps.Keys(modules)) {
		w, err := load(root, filepath.Join(root, filepath.FromSlash(module)))
		if err != nil {
			failed = append(failed, reachNotLoaded{Name: module, Why: "the module does not load: " + strings.ReplaceAll(err.Error(), root+string(filepath.Separator), "")})
			continue
		}
		worlds = append(slices.Clone(worlds), w)
	}
	if len(worlds) > len(r.worlds) {
		r = reachCompute(r.doc, worlds...)
	}
	return r.placementWith(root, release, failed)
}

func (r *reachResult) placementWith(root string, release reachRelease, failed []reachNotLoaded) (reachPlacement, error) {
	result := reachPlacement{
		Format: "legion-placement/1", Commit: r.doc.Commit, Generator: r.doc.Generator,
		ByFunction: map[string][]string{}, ByFile: map[string][]string{}, TestOnlyByFunction: map[string][]string{},
		Programs: []reachProgram{}, NotProduction: []reachNotProduction{},
	}
	shipped := map[string][]reachShipped{}
	for _, main := range release.mains {
		shipped[main.dir] = append(shipped[main.dir], main)
	}
	for dir, list := range shipped {
		slices.SortFunc(list, func(a, b reachShipped) int {
			return cmp.Or(cmp.Compare(a.site.File, b.site.File), cmp.Compare(a.site.Line, b.site.Line))
		})
		shipped[dir] = slices.CompactFunc(list, func(a, b reachShipped) bool { return a.site == b.site })
	}

	shared := map[*ssa.Function]int{}
	legionDir := ""
	for _, entry := range r.entries {
		if entry.command {
			for _, fn := range entry.roots {
				shared[fn]++
			}
		}
		if len(entry.startup) > 0 {
			legionDir = path.Dir(entry.world.files[entry.world.fset.File(entry.startup[0].Pos())].name)
		}
	}
	var programs []*reachProgramOf
	byName := map[string]*reachProgramOf{}
	for _, entry := range r.entries {
		p := &reachProgramOf{entry: entry, set: r.sets[entry.Name], unsettled: r.unsettled[entry.Name], blocks: r.blocks[entry.Name]}
		if entry.command {
			p.name, p.kind = entry.Name, "legion-command"
			p.group = r.reachGroup(entry)
			set := map[*ssa.Function]bool{}
			for fn := range r.sets[entry.Name] {
				set[fn] = true
			}
			for fn := range r.startup {
				set[fn] = true
			}
			p.set = set
		} else {
			p.dir = path.Dir(entry.File)
			p.name, p.kind = p.dir, "go-main"
		}
		p.id = reachProgramID(p.name)
		programs = append(programs, p)
		byName[entry.Name] = p
	}
	receive := map[string]end{}
	for _, p := range programs {
		fn := reachOwnRoot(p.entry, shared)
		if p.kind == "go-main" && len(p.entry.roots) > 0 {
			fn = p.entry.roots[0]
		}
		if fn == nil {
			continue
		}
		if e, ok := p.entry.world.site(fn.Pos(), fn.String()); ok {
			receive[p.entry.Name] = e
			if p.kind == "go-main" {
				receive[p.dir] = e
			}
		}
	}

	commands := reachStartCommands(r.entries)
	scripts := release.scripts
	scriptCalls := make([][]reachShellCall, len(scripts))
	var starts []reachStartOf
	for k, script := range scripts {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(script.file)))
		if err != nil {
			return result, err
		}
		calls, err := reachShellCalls(string(data), path.Dir(script.file))
		if err != nil {
			continue
		}
		scriptCalls[k] = calls
		scripts[k].text = string(data)
		for _, call := range calls {
			words := reachLegionWords(call)
			if target := reachStartTarget(commands, words); target != "" {
				why := fmt.Sprintf("%s runs `%s`", script.file, strings.Join(append([]string{path.Base(words[0])}, words[1:]...), " "))
				starts = append(starts, reachStartOf{target: target, site: reachSite{File: script.file, Line: call.line, Why: why}, script: k + 1})
			}
		}
	}
	type scriptExec struct {
		script int
		site   reachSite
		holder *ssa.Function
		steps  []reachStep
	}
	var execs []scriptExec
	for _, w := range r.worlds {
		w.constantStarts(func(words []string, start entryStart, holder *ssa.Function, steps []reachStep) {
			if holder == nil || len(words) == 0 {
				return
			}
			if target := reachStartTarget(commands, words); target != "" {
				why := fmt.Sprintf("%s starts `%s`", reachShortSymbol(holder), strings.Join(append([]string{path.Base(words[0])}, words[1:]...), " "))
				starts = append(starts, reachStartOf{target: target, site: reachSite{File: start.File, Line: start.Line, Why: why}, holder: holder, steps: steps})
			}
			for k, script := range scripts {
				if words[0] == script.dest {
					why := fmt.Sprintf("%s:%d: %s runs %s", start.File, start.Line, reachShortSymbol(holder), script.dest)
					execs = append(execs, scriptExec{k, reachSite{File: start.File, Line: start.Line, Why: why}, holder, steps})
				}
			}
		})
	}
	slices.SortFunc(starts, func(a, b reachStartOf) int {
		return cmp.Or(cmp.Compare(a.site.File, b.site.File), cmp.Compare(a.site.Line, b.site.Line), cmp.Compare(a.target, b.target), cmp.Compare(a.script, b.script))
	})
	starts = slices.CompactFunc(starts, func(a, b reachStartOf) bool { return a.target == b.target && a.site == b.site && a.script == b.script })

	proof := make([]*reachSite, len(scripts))
	for k := range scripts {
		proof[k] = scripts[k].runs
	}
	production := map[string]bool{}
	prove := func() bool {
		changed := false
		for k, script := range scripts {
			if proof[k] != nil {
				continue
			}
			for _, e := range execs {
				if e.script == k && reachStartRuns(programs, production, e.holder, e.steps) {
					site := e.site
					proof[k] = &site
					scripts[k].holder = e.holder
					break
				}
			}
			for j, by := range scripts {
				if proof[k] != nil {
					break
				}
				if j == k || proof[j] == nil || by.image != script.image {
					continue
				}
				for _, call := range scriptCalls[j] {
					site := reachSite{File: by.file, Line: call.line}
					if dir, ok := reachHookSetting(call, true); ok && dir == path.Dir(script.dest) && reachGitHooks[path.Base(script.dest)] {
						site.Why = fmt.Sprintf("%s:%d makes %s git's hook path, so git runs it as its %s hook", by.file, call.line, dir, path.Base(script.dest))
						scripts[k].starter = "thing:outside|git"
					} else if words := reachLegionWords(call); len(words) > 0 && words[0] == script.dest {
						site.Why = fmt.Sprintf("%s:%d runs %s", by.file, call.line, script.dest)
						scripts[k].from = j + 1
					} else {
						continue
					}
					proof[k] = &site
					break
				}
			}
			if proof[k] != nil {
				changed = true
			}
		}
		return changed
	}

	for _, p := range programs {
		switch {
		case p.kind == "go-main" && len(shipped[p.dir]) > 0:
			production[p.entry.Name] = true
		case p.kind == "legion-command" && !p.group && len(shipped[legionDir]) > 0:
			production[p.entry.Name] = true
		}
	}
	placed := map[string]bool{}
	for {
		for _, p := range programs {
			if production[p.entry.Name] {
				for fn := range p.set {
					if p.runs(fn) {
						placed[functionKey(fn)] = true
					}
				}
			}
		}
		changed := prove()
		for _, start := range starts {
			p := byName[start.target]
			if p == nil || production[start.target] || p.group || start.script > 0 && proof[start.script-1] == nil {
				continue
			}
			if start.holder == nil || reachStartRuns(programs, production, start.holder, start.steps) {
				production[start.target] = true
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	var live []reachStartOf
	for _, start := range starts {
		if start.script > 0 {
			k := start.script - 1
			if proof[k] == nil {
				continue
			}
			start.site.Why += "; " + scripts[k].by.Why + "; " + proof[k].Why
			start.also = []reachSite{scripts[k].by, *proof[k]}
			start.script = 0
		}
		live = append(live, start)
	}
	starts = slices.CompactFunc(live, func(a, b reachStartOf) bool {
		return a.target == b.target && a.site.File == b.site.File && a.site.Line == b.site.Line
	})

	startRuns := func(start reachStartOf) bool {
		return start.holder == nil || reachStartRuns(programs, production, start.holder, start.steps)
	}
	for _, p := range programs {
		entry := reachProgramEntry{File: p.entry.File, Line: p.entry.Line}
		if p.kind == "go-main" {
			entry.Symbol = p.entry.roots[0].String()
		} else if own := reachOwnRoot(p.entry, shared); own != nil {
			at := p.entry.world.fset.PositionFor(own.Pos(), false)
			entry = reachProgramEntry{File: p.entry.world.files[p.entry.world.fset.File(own.Pos())].name, Line: at.Line, Symbol: own.String()}
		}
		if !production[p.entry.Name] {
			result.NotProduction = append(result.NotProduction, reachNotProduction{Name: p.name, ID: p.id, Why: r.reachNotProductionWhy(p, starts, placed, legionDir, shipped, startRuns)})
			continue
		}
		var code []reachSite
		for _, start := range starts {
			if start.target == p.entry.Name && startRuns(start) {
				for _, site := range append([]reachSite{start.site}, start.also...) {
					if !slices.ContainsFunc(code, func(s reachSite) bool { return s.File == site.File && s.Line == site.Line }) {
						code = append(code, site)
					}
				}
			}
		}
		var made []reachSite
		how := ""
		dir := p.dir
		if p.kind == "legion-command" {
			dir = legionDir
		}
		ordered := slices.Clone(shipped[dir])
		slices.SortStableFunc(ordered, func(a, b reachShipped) int {
			return cmp.Compare(reachBoolRank(a.how != "image"), reachBoolRank(b.how != "image"))
		})
		for _, main := range ordered {
			site := main.site
			if main.by != main.site {
				site.Why = main.site.Why + "; " + main.by.Why
			}
			made = append(made, site)
			if how == "" {
				how = main.how
			}
		}
		var production reachProduction
		switch {
		case len(code) > 0:
			production = reachProduction{StartedBy: "code", Why: code[0].Why, File: code[0].File, Line: code[0].Line, Also: append(code[1:], made...)}
		case p.kind == "legion-command":
			production = reachProduction{StartedBy: "person", File: made[0].File, Line: made[0].Line,
				Why:  fmt.Sprintf("a person or agent runs `%s`; no Legion code, shipped script or hook starts it; the legion binary is built here: %s", p.name, made[0].Why),
				Also: made[1:]}
		default:
			production = reachProduction{StartedBy: how, Why: made[0].Why, File: made[0].File, Line: made[0].Line, Also: made[1:]}
		}
		if len(production.Also) == 0 {
			production.Also = nil
		}
		production.Note = reachTypeScriptNotes[p.name]
		program := reachProgram{ID: p.id, Name: p.name, Kind: p.kind, Entry: entry, Production: production}
		if p.kind == "legion-command" {
			program.BuiltBy = p.entry.builtBy
		}
		result.Programs = append(result.Programs, program)
		if production.StartedBy == "code" {
			result.Counts.StartedByCode++
		}
		if p.kind == "go-main" {
			result.Counts.GoMains++
		} else {
			result.Counts.Commands++
		}
	}
	slices.SortFunc(result.Programs, func(a, b reachProgram) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(result.NotProduction, func(a, b reachNotProduction) int { return cmp.Compare(a.ID, b.ID) })
	result.Counts.Programs = len(result.Programs)
	result.Counts.NotProduction = len(result.NotProduction)
	result.NotLoaded = append([]reachNotLoaded{}, failed...)
	loadedDirs := map[string]bool{legionDir: true}
	for _, p := range programs {
		loadedDirs[p.dir] = true
	}
	for _, dir := range slices.Sorted(maps.Keys(shipped)) {
		if loadedDirs[dir] {
			continue
		}
		site := shipped[dir][0].site
		result.NotLoaded = append(result.NotLoaded, reachNotLoaded{Name: dir, File: site.File, Line: site.Line,
			Why: fmt.Sprintf("a release builds it (%s), but its package is outside the modules the generator loads (%s), so its functions are not placed", site.Why, strings.Join(modulePaths, ", "))})
	}

	in := map[string]map[string]bool{}
	testOnly := map[string]map[string]bool{}
	functions := map[string][]*ssa.Function{}
	note := func(fn *ssa.Function) string {
		key := functionKey(fn)
		if !slices.Contains(functions[key], fn) {
			functions[key] = append(functions[key], fn)
		}
		return key
	}
	for _, fn := range r.graph.bodies {
		if r.reachRepoFunction(fn) {
			note(fn)
			for _, anon := range reachAnonymous(fn) {
				note(anon)
			}
		}
	}
	symbolsIn := map[string]map[string]bool{}
	symbolsTestOnly := map[string]map[string]bool{}
	marks := map[string]map[string][]*reachWhy{}
	for _, p := range programs {
		for fn := range p.set {
			if !r.reachRepoFunction(fn) {
				continue
			}
			key := note(fn)
			if why := p.unsettled[fn]; why != nil {
				for _, symbol := range r.reachSymbols(fn) {
					if marks[symbol] == nil {
						marks[symbol] = map[string][]*reachWhy{}
					}
					marks[symbol][p.id] = append(marks[symbol][p.id], why)
				}
				continue
			}
			target, symbols := in, symbolsIn
			if !production[p.entry.Name] {
				target, symbols = testOnly, symbolsTestOnly
			}
			if target[key] == nil {
				target[key] = map[string]bool{}
			}
			target[key][p.id] = true
			for _, symbol := range r.reachSymbols(fn) {
				if symbols[symbol] == nil {
					symbols[symbol] = map[string]bool{}
				}
				symbols[symbol][p.id] = true
			}
		}
	}
	for key, fns := range functions {
		result.Counts.Functions++
		switch len(in[key]) {
		case 0:
			result.Counts.InNone++
			if len(testOnly[key]) > 0 {
				result.Counts.TestOnly++
			}
		case 1:
			result.Counts.InOne++
		default:
			result.Counts.InSeveral++
		}
		for _, fn := range fns {
			for _, symbol := range r.reachSymbols(fn) {
				if _, ok := result.ByFunction[symbol]; !ok {
					result.ByFunction[symbol] = []string{}
				}
			}
		}
	}
	for symbol, ids := range symbolsIn {
		result.ByFunction[symbol] = slices.Sorted(func(yield func(string) bool) {
			for id := range ids {
				if !yield(id) {
					return
				}
			}
		})
	}
	for symbol, ids := range symbolsTestOnly {
		if len(result.ByFunction[symbol]) > 0 {
			continue
		}
		list := make([]string, 0, len(ids))
		for id := range ids {
			list = append(list, id)
		}
		slices.Sort(list)
		result.TestOnlyByFunction[symbol] = list
	}
	texts := map[*reachWhy]reachUnsettled{}
	for symbol, ids := range marks {
		for id, whys := range ids {
			if symbolsIn[symbol][id] || symbolsTestOnly[symbol][id] {
				continue
			}
			var pick reachUnsettled
			for i, why := range whys {
				mark, ok := texts[why]
				if !ok {
					mark = r.reachUnsettledOf(why)
					texts[why] = mark
				}
				if i == 0 || mark.SettledWhy < pick.SettledWhy {
					pick = mark
				}
			}
			if result.Pruned == nil {
				result.Pruned = map[string]map[string]reachUnsettled{}
			}
			if result.Pruned[symbol] == nil {
				result.Pruned[symbol] = map[string]reachUnsettled{}
			}
			result.Pruned[symbol][id] = pick
			result.Counts.Pruned++
		}
	}
	sites := r.reachSiteBlocks()
	for _, p := range programs {
		for symbol, dead := range r.deadSites(p, sites) {
			if !symbolsIn[symbol][p.id] && !symbolsTestOnly[symbol][p.id] {
				continue
			}
			if _, ok := result.Pruned[symbol][p.id]; ok {
				continue
			}
			if result.Pruned == nil {
				result.Pruned = map[string]map[string]reachUnsettled{}
			}
			if result.Pruned[symbol] == nil {
				result.Pruned[symbol] = map[string]reachUnsettled{}
			}
			result.Pruned[symbol][p.id] = r.reachSiteMark(dead)
			result.Counts.Pruned++
			result.Counts.PrunedSites++
		}
	}

	shells := slices.Clone(release.starts)
	dests := map[string]map[string]bool{}
	for k, script := range scripts {
		if dests[script.image] == nil {
			dests[script.image] = map[string]bool{}
		}
		dests[script.image][script.dest] = true
		if proof[k] == nil {
			continue
		}
		for _, starter := range reachScriptStarters(scripts, k, in, map[int]bool{}) {
			for _, call := range scriptCalls[k] {
				shells = append(shells, reachShellStart{call: call, file: script.file, line: call.line, col: call.col, expr: script.text[call.offset:call.end],
					starter: starter, image: script.image, why: script.by.Why + "; " + proof[k].Why})
			}
		}
	}
	for _, w := range r.worlds {
		shells = append(shells, w.reachGoShells()...)
	}
	result.starts = reachShellRows(shells, commands, receive, dests)
	return result, nil
}

func reachBoolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}

func reachAnonymous(fn *ssa.Function) []*ssa.Function {
	var out []*ssa.Function
	for _, anon := range fn.AnonFuncs {
		out = append(out, anon)
		out = append(out, reachAnonymous(anon)...)
	}
	return out
}

func (r *reachResult) reachNotProductionWhy(p *reachProgramOf, starts []reachStartOf, placed map[string]bool, legionDir string, shipped map[string][]reachShipped, runs func(reachStartOf) bool) string {
	if p.group {
		return reachGroupWhy
	}
	if p.kind == "legion-command" && len(shipped[legionDir]) == 0 {
		return "no release workflow or release image builds the legion binary"
	}
	var by, sides []string
	for _, start := range starts {
		if start.target != p.entry.Name || start.holder == nil {
			continue
		}
		at := fmt.Sprintf("%s:%d", start.site.File, start.site.Line)
		switch {
		case !placed[functionKey(start.holder)]:
			by = append(by, at)
		case !runs(start):
			sides = append(sides, at)
		}
	}
	if len(sides) > 0 {
		words := "no release workflow or release image builds it, and production code starts it only in a side of an if that no path in production takes (" + strings.Join(sides, ", ") + ")"
		if len(by) > 0 {
			words += ", and code outside production (" + strings.Join(by, ", ") + ")"
		}
		return words
	}
	if len(by) > 0 {
		return fmt.Sprintf("no release workflow or release image builds it, and only code outside production starts it (%s)", strings.Join(by, ", "))
	}
	return "no release workflow or release image builds it, and no shipped script or production program starts it"
}

func (r *reachResult) writePlacement(root string) error {
	if reachPlacementOut == "" {
		return nil
	}
	placement, err := r.placement(root)
	if err != nil {
		return err
	}
	if err := reachWriteJSON(reachPlacementOut, placement); err != nil {
		return err
	}
	open := 0
	for _, row := range placement.starts {
		if _, ok := row.To.(openEnd); ok {
			open++
		}
	}
	return reachWriteJSON(filepath.Join(filepath.Dir(reachPlacementOut), "legion.generated.json"), struct {
		Format    string               `json:"format"`
		Commit    string               `json:"commit"`
		Generator generator            `json:"generator"`
		Kinds     map[string]kindCount `json:"kinds"`
		Rows      []reachStartRow      `json:"rows"`
	}{"legion-connections/2", placement.Commit, placement.Generator, map[string]kindCount{"process": {Rows: len(placement.starts), Open: open, How: reachStartsHow}}, placement.starts})
}

func reachWriteJSON(file string, value any) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".arch-connect-placement-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0644); err != nil {
		tmp.Close()
		return err
	}
	enc := json.NewEncoder(tmp)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := errors.Join(enc.Encode(value), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}
