package main

import (
	"fmt"
	"go/constant"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

var agentInterpreters = []string{"bun", "node"}

var agentScriptSuffixes = []string{".js", ".mjs", ".cjs"}

func (ix *agentIndex) agentScripts() []string {
	if ix.scripts != nil || len(ix.funcs) == 0 {
		return ix.scripts
	}
	ix.scripts = []string{}
	for _, pkg := range ix.funcs[0].Prog.AllPackages() {
		for _, m := range pkg.Members {
			nc, ok := m.(*ssa.NamedConst)
			if !ok || nc.Value == nil || nc.Value.Value == nil || nc.Value.Value.Kind() != constant.String {
				continue
			}
			s := constant.StringVal(nc.Value.Value)
			if s == "" || strings.HasPrefix(s, "/") || strings.ContainsAny(s, " \t\n") ||
				!slices.ContainsFunc(agentScriptSuffixes, func(x string) bool { return strings.HasSuffix(s, x) }) {
				continue
			}
			ix.scripts = append(ix.scripts, s)
		}
	}
	slices.Sort(ix.scripts)
	ix.scripts = slices.Compact(ix.scripts)
	return ix.scripts
}

func agentBundleStart(s started, scripts []string) (namedStart, bool) {
	name, _ := programName(s.program)
	if !slices.Contains(agentInterpreters, name) {
		return namedStart{}, false
	}
	for _, e := range s.args {
		if e.spread != nil {
			return namedStart{}, false
		}
		if w, ok := e.word.constant(); ok && strings.HasPrefix(w, "-") {
			continue
		}
		tail := ""
		if n := len(e.word); n > 0 && e.word[n-1].hole == nil {
			tail = e.word[n-1].text
		}
		best := ""
		for _, v := range scripts {
			if (tail == v || strings.HasSuffix(tail, "/"+v)) && len(v) > len(best) {
				best = v
			}
		}
		if best == "" {
			return namedStart{}, false
		}
		store := s.store
		if store == "" {
			store = agentChildProcess
		}
		how := append(slices.Clone(s.how), fmt.Sprintf("%s runs the script %s, whose path ends with %q, a script path the code declares as a constant", name, agentPhraseText(e.word), best))
		return namedStart{via: via{Medium: "process", Store: store, Name: best, Role: "start", How: strings.Join(how, "; ")}, ends: []end{{File: best}}}, true
	}
	return namedStart{}, false
}

func agentNameStart(ix *agentIndex, s started, self []string, receivers map[string][]entryPoint) []namedStart {
	if n, ok := agentBundleStart(s, ix.agentScripts()); ok {
		return []namedStart{n}
	}
	if len(s.program) > 0 {
		if h := s.program[len(s.program)-1].hole; h != nil && h.self && h.selfIn != nil {
			if in := ix.agentBinariesOf(h.selfIn); len(in) > 0 {
				self = in
			}
		}
	}
	return nameStart(s, self, receivers)
}

func (ix *agentIndex) agentBinariesOf(fn *ssa.Function) []string {
	ix.reachBinaries(map[*ssa.Function]bool{fn: true})
	return ix.binaries[fn]
}

func agentPhraseText(p phrase) string {
	var b strings.Builder
	for _, x := range p {
		if x.hole != nil {
			b.WriteString("{" + x.hole.what + "}")
			continue
		}
		b.WriteString(x.text)
	}
	return b.String()
}
