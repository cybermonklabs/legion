package main

import (
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func (w *world) guardedPath(p *ssa.Parameter) ([]urlPart, bool) {
	refs := p.Referrers()
	if refs == nil {
		return nil, false
	}
	for _, ref := range *refs {
		check, ok := ref.(*ssa.Call)
		if !ok {
			continue
		}
		g := check.Common().StaticCallee()
		i := slicesIndex(check.Common().Args, ssa.Value(p))
		if g == nil || len(g.Blocks) == 0 || i < 0 || !returnsOnlyError(g) {
			continue
		}
		pass := passBlock(check)
		if pass == nil || !usesPast(p, check, pass) {
			continue
		}
		scheme, path, port, refusals, ok := w.validatorFixes(g, i)
		if !ok {
			continue
		}
		form := scheme + "<host>" + path
		if port != "" {
			form = scheme + "<host>:<port>" + path + ", with an explicit nonzero port (" + port + ")"
		}
		if len(refusals) > 0 {
			form += ", " + strings.Join(refusals, ", ")
		}
		hole := holePart("the host of parameter " + p.Name() + " of " + p.Parent().String() + ", which " + g.String() + " requires to be " + form)
		return []urlPart{hole, textPart(path)}, true
	}
	return nil, false
}

func slicesIndex(values []ssa.Value, v ssa.Value) int {
	for i, x := range values {
		if x == v {
			return i
		}
	}
	return -1
}

func returnsOnlyError(g *ssa.Function) bool {
	results := g.Signature.Results()
	return results.Len() == 1 && types.TypeString(results.At(0).Type(), nil) == "error"
}

func passBlock(check *ssa.Call) *ssa.BasicBlock {
	for _, ref := range *check.Referrers() {
		cmp, ok := ref.(*ssa.BinOp)
		if !ok || (cmp.Op != token.NEQ && cmp.Op != token.EQL) || !isNilConst(cmp.X) && !isNilConst(cmp.Y) {
			continue
		}
		for _, use := range *cmp.Referrers() {
			branch, ok := use.(*ssa.If)
			if !ok {
				continue
			}
			block := branch.Block()
			fail, pass := block.Succs[0], block.Succs[1]
			if cmp.Op == token.EQL {
				fail, pass = pass, fail
			}
			if _, returns := fail.Instrs[len(fail.Instrs)-1].(*ssa.Return); returns && len(pass.Preds) == 1 {
				return pass
			}
		}
	}
	return nil
}

func isNilConst(v ssa.Value) bool {
	c, ok := v.(*ssa.Const)
	return ok && c.Value == nil
}

func usesPast(p *ssa.Parameter, check *ssa.Call, pass *ssa.BasicBlock) bool {
	for _, ref := range *p.Referrers() {
		if ref == check {
			continue
		}
		if _, debug := ref.(*ssa.DebugRef); debug {
			continue
		}
		if !pass.Dominates(ref.Block()) {
			return false
		}
	}
	return true
}

func (w *world) validatorFixes(g *ssa.Function, i int) (string, string, string, []string, bool) {
	param := g.Params[i]
	path, scheme, port, found := "", "", "", false
	var refusals []string
	for _, b := range g.Blocks {
		ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return)
		if !ok || len(ret.Results) != 1 || !isNilConst(ret.Results[0]) {
			continue
		}
		p, s, n := "", "", ""
		var user, chars string
		for d := b; d != nil; d = d.Idom() {
			branch, ok := d.Instrs[len(d.Instrs)-1].(*ssa.If)
			if !ok || d == b {
				continue
			}
			if d.Succs[1].Dominates(b) && !d.Succs[0].Dominates(b) {
				if refused, ok := httpRefusedChars(branch.Cond, param); ok {
					chars = "without " + refused + " (checked at " + w.httpAt(branch.Cond.Pos()) + ")"
				}
				continue
			}
			if !d.Succs[0].Dominates(b) {
				continue
			}
			if c, ok := parsedPathIs(branch.Cond, param); ok {
				p = c
			}
			if c, ok := prefixIs(branch.Cond, param); ok {
				s = c
			}
			if nonzeroPortIs(branch.Cond, param) {
				n = "checked at " + w.httpAt(branch.Cond.Pos())
			}
			if httpNoUserIs(branch.Cond, param) {
				user = "without credentials (checked at " + w.httpAt(branch.Cond.Pos()) + ")"
			}
		}
		var these []string
		for _, r := range []string{user, chars} {
			if r != "" {
				these = append(these, r)
			}
		}
		if p == "" || found && (p != path || s != scheme || (n == "") != (port == "") || !slices.Equal(these, refusals)) {
			return "", "", "", nil, false
		}
		path, scheme, port, refusals, found = p, s, n, these, true
	}
	return scheme, path, port, refusals, found
}

func httpNoUserIs(cond ssa.Value, param *ssa.Parameter) bool {
	cmp, ok := cond.(*ssa.BinOp)
	if !ok || cmp.Op != token.EQL {
		return false
	}
	side := cmp.X
	if isNilConst(side) {
		side = cmp.Y
	} else if !isNilConst(cmp.Y) {
		return false
	}
	load, ok := side.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return false
	}
	fa, ok := load.X.(*ssa.FieldAddr)
	return ok && httpFieldName(fa) == "net/url.URL.User" && httpParsedFrom(fa.X, param)
}

func httpRefusedChars(cond ssa.Value, param *ssa.Parameter) (string, bool) {
	call, ok := cond.(*ssa.Call)
	if !ok {
		return "", false
	}
	f, args := callTarget(call.Common())
	if f == nil || packagePath(f) != "strings" || f.Name() != "ContainsAny" || len(args) != 2 || args[0] != param {
		return "", false
	}
	chars := httpConstText(args[1])
	if chars == "" {
		return "", false
	}
	var names []string
	for _, r := range chars {
		switch r {
		case '?':
			names = append(names, "a query")
		case '#':
			names = append(names, "a fragment")
		default:
			names = append(names, strconv.QuoteRune(r))
		}
	}
	return strings.Join(names, " or "), true
}

func nonzeroPortIs(cond ssa.Value, param *ssa.Parameter) bool {
	cmp, ok := cond.(*ssa.BinOp)
	if !ok || cmp.Op != token.NEQ {
		return false
	}
	side, value := cmp.X, cmp.Y
	if _, ok := side.(*ssa.Const); ok {
		side, value = value, side
	}
	c, ok := value.(*ssa.Const)
	if !ok || c.Value == nil || c.Value.Kind() != constant.Int || constant.Sign(c.Value) != 0 {
		return false
	}
	parsed, ok := side.(*ssa.Extract)
	if !ok || parsed.Index != 0 {
		return false
	}
	call, ok := parsed.Tuple.(*ssa.Call)
	if !ok {
		return false
	}
	f, args := callTarget(call.Common())
	if f == nil || packagePath(f) != "strconv" || !slices.Contains([]string{"ParseUint", "ParseInt", "Atoi"}, f.Name()) || len(args) == 0 {
		return false
	}
	portCall, ok := args[0].(*ssa.Call)
	if !ok {
		return false
	}
	pf, _ := callTarget(portCall.Common())
	if pf == nil || pf.FullName() != "(*net/url.URL).Port" || len(portCall.Common().Args) != 1 {
		return false
	}
	return httpParsedFrom(portCall.Common().Args[0], param)
}

func httpParsedFrom(u ssa.Value, param *ssa.Parameter) bool {
	parsed, ok := u.(*ssa.Extract)
	if !ok || parsed.Index != 0 {
		return false
	}
	call, ok := parsed.Tuple.(*ssa.Call)
	if !ok {
		return false
	}
	f, args := callTarget(call.Common())
	return f != nil && packagePath(f) == "net/url" && f.Name() == "Parse" && len(args) == 1 && args[0] == param
}

func parsedPathIs(cond ssa.Value, param *ssa.Parameter) (string, bool) {
	cmp, ok := cond.(*ssa.BinOp)
	if !ok || cmp.Op != token.EQL {
		return "", false
	}
	side, value := cmp.X, cmp.Y
	if _, ok := side.(*ssa.Const); ok {
		side, value = value, side
	}
	c, ok := value.(*ssa.Const)
	if !ok || c.Value == nil || c.Value.Kind() != constant.String {
		return "", false
	}
	var u ssa.Value
	switch x := side.(type) {
	case *ssa.Call:
		f, _ := callTarget(x.Common())
		if f == nil || packagePath(f) != "net/url" || f.Name() != "EscapedPath" || len(x.Common().Args) != 1 {
			return "", false
		}
		u = x.Common().Args[0]
	case *ssa.UnOp:
		fa, ok := x.X.(*ssa.FieldAddr)
		if !ok || x.Op != token.MUL || fa.Field != urlPathField(fa.X.Type()) {
			return "", false
		}
		u = fa.X
	default:
		return "", false
	}
	parsed, ok := u.(*ssa.Extract)
	if !ok || parsed.Index != 0 {
		return "", false
	}
	call, ok := parsed.Tuple.(*ssa.Call)
	if !ok {
		return "", false
	}
	f, args := callTarget(call.Common())
	if f == nil || packagePath(f) != "net/url" || f.Name() != "Parse" || len(args) != 1 || args[0] != param {
		return "", false
	}
	return constant.StringVal(c.Value), true
}

func urlPathField(t types.Type) int {
	ptr, ok := t.Underlying().(*types.Pointer)
	if !ok {
		return -1
	}
	st, ok := ptr.Elem().Underlying().(*types.Struct)
	if !ok {
		return -1
	}
	for i := range st.NumFields() {
		if st.Field(i).Name() == "Path" {
			return i
		}
	}
	return -1
}

func prefixIs(cond ssa.Value, param *ssa.Parameter) (string, bool) {
	call, ok := cond.(*ssa.Call)
	if !ok {
		return "", false
	}
	f, args := callTarget(call.Common())
	if f == nil || packagePath(f) != "strings" || f.Name() != "HasPrefix" || len(args) != 2 || args[0] != param {
		return "", false
	}
	c, ok := args[1].(*ssa.Const)
	if !ok || c.Value == nil || c.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(c.Value), true
}
