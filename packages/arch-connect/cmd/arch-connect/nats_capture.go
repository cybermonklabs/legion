package main

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type natsCapture struct {
	subjects []string
	at       []string
	open     []string
}

func natsStreamCaptures(rows []row) map[string]*natsCapture {
	out := map[string]*natsCapture{}
	for _, r := range rows {
		if len(r.From) == 0 {
			continue
		}
		at := fmt.Sprintf("%s:%d", r.From[0].File, r.From[0].Line)
		for _, v := range r.Via {
			if v.Medium != "jetstream" || v.Defines != "stream" || v.Store == "" || v.Role == "delete" {
				continue
			}
			c := out[v.Store]
			if c == nil {
				c = &natsCapture{}
				out[v.Store] = c
			}
			c.at = append(c.at, at)
			if v.Name == "" || v.Open != "" {
				c.open = append(c.open, at)
				continue
			}
			c.subjects = append(c.subjects, v.Name)
		}
	}
	for _, c := range out {
		c.subjects, c.at, c.open = natsUniqueSorted(c.subjects), natsUniqueSorted(c.at), natsUniqueSorted(c.open)
	}
	return out
}

func (c *natsCapture) decides() bool {
	return c != nil && len(c.subjects) > 0 && len(c.open) == 0
}

func (c *natsCapture) takes(subject string) bool {
	return slices.ContainsFunc(c.subjects, func(s string) bool { return natsPatternCovers(s, subject) })
}

func (c *natsCapture) shares(p string) bool {
	return slices.ContainsFunc(c.subjects, func(s string) bool { return natsPatternsMeet(s, p) })
}

func (c *natsCapture) missing(stream, subject string) string {
	return fmt.Sprintf("stream %s's declared subjects (%s, at %s) do not capture %s", stream, strings.Join(c.subjects, ", "), strings.Join(c.at, ", "), subject)
}

func natsPatternsMeet(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(x) && i < len(y); i++ {
		switch {
		case x[i] == ">" || y[i] == ">":
			return true
		case x[i] == "*" || y[i] == "*" || x[i] == y[i]:
		default:
			return false
		}
	}
	return len(x) == len(y)
}

func natsUncapturedFilters(rows []row, captures map[string]*natsCapture) map[int][]via {
	opened := map[int][]via{}
	for i := range rows {
		for j := range rows[i].Via {
			v := &rows[i].Via[j]
			if v.Medium != "jetstream" || v.Role != "subscribe" || v.Store == "" || v.Name == "" || v.Open != "" {
				continue
			}
			c := captures[v.Store]
			if !c.decides() || c.shares(v.Name) {
				continue
			}
			opened[i] = append(opened[i], *v)
			v.How += "; filter " + v.Name
			v.Open = c.missing(v.Store, "filter "+v.Name) + ", so the consumer reads nothing through it"
			v.Name, v.Pattern = "", false
		}
	}
	return opened
}

const natsSenderRefusalOpen = "bus.Sender refuses a subject no stream captures"

func (w *world) natsSenderRefusal(prog *ssa.Program, f *types.Func) string {
	if prog == nil || f == nil || f.Pkg() == nil {
		return ""
	}
	window, ok := f.Pkg().Scope().Lookup("window").(*types.TypeName)
	if !ok {
		return ""
	}
	selection := prog.MethodSets.MethodSet(types.NewPointer(window.Type())).Lookup(f.Pkg(), "sendMessage")
	if selection == nil {
		return ""
	}
	fn := prog.MethodValue(selection)
	if fn == nil {
		return ""
	}
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			call, ok := instr.(*ssa.Call)
			if !ok {
				continue
			}
			callee := call.Call.StaticCallee()
			if callee == nil || callee.Name() != "StreamCaptures" || callee.Pkg == nil || callee.Pkg.Pkg != f.Pkg() {
				continue
			}
			if natsTestsValue(call) {
				return w.subjectAt(call.Pos())
			}
		}
	}
	return ""
}

func natsTestsValue(v ssa.Value) bool {
	for _, ref := range *v.Referrers() {
		switch x := ref.(type) {
		case *ssa.If:
			return true
		case *ssa.UnOp:
			if x.Op == token.NOT && natsTestsValue(x) {
				return true
			}
		}
	}
	return false
}

func natsSenderRefusals(rows []row, refusing map[int]string, captures map[string]*natsCapture) {
	for i, at := range refusing {
		r := &rows[i]
		var reasons []string
		named := false
		for j := range r.Via {
			v := &r.Via[j]
			if v.Medium != "jetstream" || v.Role != "publish" || v.Name == "" || v.Open != "" {
				named = named || (v.Name != "" && v.Open == "")
				continue
			}
			c := captures[v.Store]
			if !c.decides() || c.shares(v.Name) {
				named = true
				continue
			}
			v.How += "; subject " + v.Name
			v.Open = fmt.Sprintf("%s (its window's StreamCaptures test at %s): %s", natsSenderRefusalOpen, at, c.missing(v.Store, v.Name))
			v.Name, v.Pattern, v.Group = "", false, ""
			reasons = append(reasons, v.Open)
		}
		if _, open := r.To.(openEnd); open && !named && len(reasons) > 0 {
			r.To = openEnd{strings.Join(natsUniqueSorted(reasons), "; ")}
		}
	}
}

func natsRefused(v via) bool {
	return strings.HasPrefix(v.Open, natsSenderRefusalOpen)
}
