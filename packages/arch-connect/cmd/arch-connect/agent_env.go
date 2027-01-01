package main

import (
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type agentEnvSet struct {
	text string
	v    ssa.Value
}

func agentEnvName(prefix string) (string, bool) {
	if len(prefix) < 2 || prefix[len(prefix)-1] != '=' {
		return "", false
	}
	name := prefix[:len(prefix)-1]
	for i, c := range name {
		letter := c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		if !letter && (i == 0 || c < '0' || c > '9') {
			return "", false
		}
	}
	return name, true
}

func agentEnvEntry(c *ssa.Const) (string, string, bool) {
	if c == nil || c.Value == nil || c.Value.Kind() != constant.String {
		return "", "", false
	}
	s := constant.StringVal(c.Value)
	i := strings.IndexByte(s, '=')
	if i < 0 {
		return "", "", false
	}
	name, ok := agentEnvName(s[:i+1])
	return name, s[i+1:], ok
}

func (ix *agentIndex) agentEnvSets() map[string][]agentEnvSet {
	if ix.envSets != nil {
		return ix.envSets
	}
	ix.envSets = map[string][]agentEnvSet{}
	var operands []*ssa.Value
	for _, fn := range ix.funcs {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				var joined *ssa.Const
				if op, ok := ins.(*ssa.BinOp); ok && op.Op == token.ADD {
					if c, ok := op.X.(*ssa.Const); ok {
						if name, text, ok := agentEnvEntry(c); ok {
							ix.envSets[name] = append(ix.envSets[name], agentEnvSet{text: text, v: op.Y})
							joined = c
						}
					}
				}
				if call, ok := ins.(ssa.CallInstruction); ok {
					if f, _ := callTarget(call.Common()); f != nil && packagePath(f) == "strings" {
						continue
					}
					if agentFormatCall(call.Common()) {
						continue
					}
				}
				if op, ok := ins.(*ssa.BinOp); ok && (op.Op == token.EQL || op.Op == token.NEQ) {
					continue
				}
				for _, p := range ins.Operands(operands[:0]) {
					c, ok := (*p).(*ssa.Const)
					if !ok || c == joined {
						continue
					}
					if name, text, ok := agentEnvEntry(c); ok {
						ix.envSets[name] = append(ix.envSets[name], agentEnvSet{text: text})
					}
				}
			}
		}
	}
	return ix.envSets
}

func agentFormatCall(c *ssa.CallCommon) bool {
	sig := c.Signature()
	if sig == nil || !sig.Variadic() || sig.Params().Len() < 2 {
		return false
	}
	last, ok := sig.Params().At(sig.Params().Len() - 1).Type().(*types.Slice)
	if !ok {
		return false
	}
	in, ok := last.Elem().Underlying().(*types.Interface)
	return ok && in.Empty() && isString(sig.Params().At(sig.Params().Len()-2).Type())
}

func (r *reader) agentEnvValues(name string) []phrase {
	sets := r.ix.agentEnvSets()[name]
	switch {
	case len(sets) == 0:
		return []phrase{holePhrase("environment variable %s", name)}
	case len(sets) > fieldStoreLimit:
		return []phrase{holePhrase("environment variable %s, set at %d places", name, len(sets))}
	}
	r.note("environment variable %s read at the %d places the loaded code sets it (%s=...)", name, len(sets), name)
	var parts [][]phrase
	for _, s := range sets {
		if s.v == nil {
			parts = append(parts, []phrase{textPhrase(s.text)})
			continue
		}
		parts = append(parts, r.product([]phrase{textPhrase(s.text)}, r.str(vb{s.v, nil})))
	}
	return r.union(parts...)
}
