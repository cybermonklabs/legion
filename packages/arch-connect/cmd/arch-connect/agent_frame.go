package main

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

func agentFrameField(v ssa.Value) *types.Var {
	var base ssa.Value
	var index int
	switch x := v.(type) {
	case *ssa.Field:
		base, index = x.X, x.Field
	case *ssa.UnOp:
		fa, ok := x.X.(*ssa.FieldAddr)
		if !ok || x.Op != token.MUL {
			return nil
		}
		base, index = fa.X, fa.Field
	default:
		return nil
	}
	if !agentIsFrame(base.Type()) {
		return nil
	}
	_, isPointer := base.Type().Underlying().(*types.Pointer)
	_, field := structField(base.Type(), index, isPointer)
	if field == nil {
		return nil
	}
	if s, ok := field.Type().Underlying().(*types.Slice); !ok || !isString(s.Elem()) {
		return nil
	}
	return field
}

func agentFieldOwner(v ssa.Value) string {
	var t types.Type
	switch x := v.(type) {
	case *ssa.Field:
		t = x.X.Type()
	case *ssa.UnOp:
		t = x.X.(*ssa.FieldAddr).X.Type()
	}
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	return typeWords(t)
}

func agentFromAt(ws words) int {
	for j, e := range ws {
		if e.spread != nil {
			if e.spread.agentFrom() {
				return j
			}
			return -1
		}
	}
	return -1
}

func agentFrameKey(field *types.Var) string {
	pkg := ""
	if field.Pkg() != nil {
		pkg = field.Pkg().Path()
	}
	return fmt.Sprintf("frame %s %s", pkg, field.Name())
}

func agentFrameParents(w *world, field *types.Var) []agentParent {
	ix := w.agentIndex()
	var out []agentParent
	for _, st := range ix.fieldStoreAt[field] {
		fn := st.Parent()
		at, ok := w.nodeSite(fn, st.Pos(), fn.String())
		if !ok {
			at, ok = w.nodeSite(fn, fn.Pos(), fn.String())
		}
		if !ok {
			continue
		}
		value := st.Val
		for _, rd := range liftRead(w, fn, func(r *reader, e *env) ([]words, []*hole) {
			lists := r.list(vb{value, e})
			var consumed []*hole
			for _, ws := range lists {
				for _, x := range ws {
					if x.spread != nil {
						consumed = append(consumed, x.spread)
					} else {
						consumed = append(consumed, x.word.holes()...)
					}
				}
			}
			return lists, consumed
		}) {
			for _, ws := range rd.found {
				out = append(out, agentParent{at: at, child: ws, store: "the frame it builds"})
			}
		}
	}
	return agentRewrittenParents(out, field)
}

func agentRewrittenParents(parents []agentParent, field *types.Var) []agentParent {
	var senders, rewrites []agentParent
	for _, p := range parents {
		if agentHasFrameWords(p.child, field) {
			rewrites = append(rewrites, p)
		} else {
			senders = append(senders, p)
		}
	}
	out := slices.Clone(senders)
	for _, rw := range rewrites {
		for _, s := range senders {
			child, ok := agentPutFrameWords(rw.child, field, s.child)
			if !ok {
				continue
			}
			out = append(out, agentParent{at: rw.at, child: child,
				store: fmt.Sprintf("the frame built at %s:%d, as it rewrites it", s.at.File, s.at.Line)})
		}
	}
	return out
}

func agentHasFrameWords(ws words, field *types.Var) bool {
	for _, e := range ws {
		if e.spread != nil && e.spread.frame == field {
			return true
		}
		if len(e.word) == 1 && e.word[0].hole != nil && e.word[0].hole.frame == field {
			return true
		}
	}
	return false
}

func agentPutFrameWords(ws words, field *types.Var, sent words) (words, bool) {
	var out words
	for _, e := range ws {
		switch {
		case e.spread != nil && e.spread.frame == field:
			rest, ok := dropWords(sent, e.spread.entryWord)
			if !ok {
				return nil, false
			}
			out = append(out, rest...)
		case len(e.word) == 1 && e.word[0].hole != nil && e.word[0].hole.frame == field:
			rest, ok := dropWords(sent, e.word[0].hole.entryWord)
			if !ok || len(rest) == 0 || rest[0].spread != nil {
				return nil, false
			}
			out = append(out, rest[0])
		default:
			out = append(out, e)
		}
	}
	return out, true
}
