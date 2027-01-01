package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const agentDryRunDepth = 4

func (r *reader) agentDryRun(call ssa.CallInstruction, e *env) []string {
	var out []string
	for _, arg := range call.Common().Args {
		load, ok := peel(arg).(*ssa.UnOp)
		if !ok || load.Op != token.MUL {
			continue
		}
		for _, ref := range referrers(load.X) {
			fa, ok := ref.(*ssa.FieldAddr)
			if !ok || agentFieldName(fa) != "DryRun" {
				continue
			}
			for _, use := range referrers(fa) {
				if st, ok := use.(*ssa.Store); ok && st.Addr == fa {
					out = append(out, r.agentDryRunWhen(st, e))
				}
			}
		}
	}
	return out
}

func (r *reader) agentDryRunWhen(st *ssa.Store, e *env) string {
	where := r.agentWhere(st.Parent(), st.Pos())
	b := st.Block()
	if len(b.Preds) == 1 {
		pred := b.Preds[0]
		if branch, ok := pred.Instrs[len(pred.Instrs)-1].(*ssa.If); ok {
			value := r.agentBoolWords(vb{branch.Cond, e}, 0)
			if pred.Succs[0] == b {
				return fmt.Sprintf("the request is a dry run, which changes nothing, when %s is true: the options set DryRun at %s", value, where)
			}
			return fmt.Sprintf("the request is a dry run, which changes nothing, unless %s is true: the options set DryRun at %s when it is false", value, where)
		}
	}
	return "the request is a dry run, which changes nothing: the options set DryRun at " + where
}

func (r *reader) agentBoolWords(b vb, depth int) string {
	v := peel(b.v)
	if x, ok := b.e.lookup(v); ok {
		return r.agentBoolWords(x, depth)
	}
	var field *types.Var
	var owner string
	switch v := v.(type) {
	case *ssa.Const:
		if v.Value != nil && v.Value.Kind() == constant.Bool {
			return fmt.Sprint(constant.BoolVal(v.Value))
		}
	case *ssa.UnOp:
		if fa, ok := v.X.(*ssa.FieldAddr); ok && v.Op == token.MUL {
			_, field = structField(fa.X.Type(), fa.Field, true)
			owner = structName(fa.X.Type(), true)
		}
	case *ssa.Extract:
		if call, ok := v.Tuple.(*ssa.Call); ok && v.Index == 0 {
			if f, args := callTarget(call.Common()); packagePath(f) == "strconv" && f.Name() == "ParseBool" && len(args) == 1 {
				var texts []string
				for _, p := range r.str(vb{args[0], b.e}) {
					texts = append(texts, agentPhraseText(p))
				}
				return "strconv.ParseBool of " + strings.Join(texts, " or ")
			}
		}
	}
	if field == nil {
		return "a run-time value"
	}
	words := "field " + owner + "." + field.Name()
	stores := r.ix.fieldStoreAt[field]
	if depth >= agentDryRunDepth || len(stores) == 0 || len(stores) > fieldStoreLimit {
		return words
	}
	var sets []string
	for _, st := range stores {
		sets = append(sets, fmt.Sprintf("set at %s to %s", r.agentWhere(st.Parent(), st.Pos()), r.agentBoolWords(vb{st.Val, nil}, depth+1)))
	}
	return words + " (" + strings.Join(sets, "; ") + ", and false where no store runs)"
}
