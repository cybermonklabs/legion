package main

import (
	"fmt"
	"slices"

	"mvdan.cc/sh/v3/syntax"
)

type agentShellArgs struct {
	from   int
	prefix bool
	keeper string
}

type agentShellVariant struct {
	ws    words
	steps []string
}

func agentShellVariants(call *syntax.CallExpr, top bool, alts []agentShellArgs, positional words, holes []*hole, how []string) []agentShellVariant {
	uses := false
	for _, word := range call.Args {
		uses = uses || agentShellAllArgs(word)
	}
	if !uses || !top {
		alts = []agentShellArgs{{from: -1}}
	}
	var out []agentShellVariant
	for _, alt := range alts {
		var ws words
		steps := how
		for _, word := range call.Args {
			if agentShellAllArgs(word) && alt.from >= 0 && alt.from <= len(positional) {
				ws = append(ws, positional[alt.from:]...)
				if alt.prefix {
					steps = append(slices.Clone(how), fmt.Sprintf(`"$@" is the first words after the shell string's name, less the %d that the shifts before drop, as many as %s keeps`, alt.from-1, alt.keeper))
				} else {
					steps = append(slices.Clone(how), fmt.Sprintf(`"$@" is the words after the shell string's name, less the %d that its top-level shifts drop`, alt.from-1))
				}
				continue
			}
			ws = append(ws, entry{word: shellWord(word, holes)})
		}
		out = append(out, agentShellVariant{ws, steps})
	}
	return out
}

func agentShellStep(stmt *syntax.Stmt, alts []agentShellArgs, exits map[string]bool) []agentShellArgs {
	plain := stmt.Redirs == nil && !stmt.Negated && !stmt.Background
	top, _ := stmt.Cmd.(*syntax.CallExpr)
	if n, isShift := agentTopShift(top); isShift && plain {
		out := slices.Clone(alts)
		for i := range out {
			switch {
			case out[i].from < 0:
			case n < 0:
				out[i] = agentShellArgs{from: -1}
			default:
				out[i].from += n
			}
		}
		return agentDedupeArgs(out)
	}
	if plain {
		switch c := stmt.Cmd.(type) {
		case *syntax.IfClause:
			if out, ok := agentShellIf(c, alts, exits); ok {
				return out
			}
		case *syntax.ForClause:
			if keeper, ok := agentPrefixLoop(c); ok {
				out := slices.Clone(alts)
				for i := range out {
					if out[i].from >= 0 {
						out[i].prefix, out[i].keeper = true, keeper
					}
				}
				return agentDedupeArgs(out)
			}
		}
	}
	if agentShellResets(stmt) {
		return []agentShellArgs{{from: -1}}
	}
	return alts
}

func agentShellIf(c *syntax.IfClause, alts []agentShellArgs, exits map[string]bool) ([]agentShellArgs, bool) {
	var out []agentShellArgs
	for clause := c; clause != nil; clause = clause.Else {
		for _, s := range clause.Cond {
			if agentShellResets(s) {
				return nil, false
			}
		}
		out = append(out, agentShellBlock(clause.Then, alts, exits)...)
		if clause.Else == nil && len(clause.Cond) > 0 {
			out = append(out, alts...)
		}
	}
	if len(out) == 0 {
		return []agentShellArgs{{from: -1}}, true
	}
	return agentDedupeArgs(out), true
}

func agentShellBlock(stmts []*syntax.Stmt, alts []agentShellArgs, exits map[string]bool) []agentShellArgs {
	for _, s := range stmts {
		if call, ok := s.Cmd.(*syntax.CallExpr); ok && len(call.Args) > 0 && (call.Args[0].Lit() == "exit" || exits[call.Args[0].Lit()]) {
			return nil
		}
		alts = agentShellStep(s, alts, exits)
	}
	return alts
}

func agentShellExits(file *syntax.File) map[string]bool {
	exits := map[string]bool{}
	syntax.Walk(file, func(node syntax.Node) bool {
		fd, ok := node.(*syntax.FuncDecl)
		if !ok || fd.Name == nil || fd.Body == nil {
			return true
		}
		block, ok := fd.Body.Cmd.(*syntax.Block)
		if !ok || len(block.Stmts) == 0 {
			return true
		}
		if call, ok := block.Stmts[len(block.Stmts)-1].Cmd.(*syntax.CallExpr); ok && len(call.Args) > 0 && call.Args[0].Lit() == "exit" {
			exits[fd.Name.Value] = true
		}
		return true
	})
	return exits
}

func agentPrefixLoop(c *syntax.ForClause) (string, bool) {
	it, ok := c.Loop.(*syntax.WordIter)
	if !ok || c.Select || it.Name == nil || it.InPos.IsValid() || it.Lparen.IsValid() || len(it.Items) > 0 || len(c.Do) == 0 {
		return "", false
	}
	guard, ok := c.Do[0].Cmd.(*syntax.IfClause)
	if !ok || guard.Else != nil || len(guard.Then) != 1 || !agentSetEmpty(guard.Then[0]) {
		return "", false
	}
	for _, s := range guard.Cond {
		if agentShellResets(s) {
			return "", false
		}
	}
	appends := 0
	for _, s := range c.Do[1:] {
		switch {
		case agentSetAppend(s, it.Name.Value):
			appends++
		case agentShellResets(s):
			return "", false
		}
	}
	if appends == 0 {
		return "", false
	}
	return fmt.Sprintf("the for loop at line %d of the shell string", c.ForPos.Line()), true
}

func agentSetEmpty(s *syntax.Stmt) bool {
	call, ok := s.Cmd.(*syntax.CallExpr)
	return ok && len(call.Assigns) == 0 && len(call.Args) == 2 && call.Args[0].Lit() == "set" && call.Args[1].Lit() == "--"
}

func agentSetAppend(s *syntax.Stmt, name string) bool {
	call, ok := s.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) > 0 || len(call.Args) != 4 || call.Args[0].Lit() != "set" || call.Args[1].Lit() != "--" || !agentShellAllArgs(call.Args[2]) {
		return false
	}
	parts := call.Args[3].Parts
	if len(parts) == 1 {
		if q, ok := parts[0].(*syntax.DblQuoted); ok {
			parts = q.Parts
		}
	}
	if len(parts) != 1 {
		return false
	}
	pe, ok := parts[0].(*syntax.ParamExp)
	return ok && pe.Param != nil && pe.Param.Value == name && !pe.Length && !pe.Excl && pe.Index == nil && pe.Slice == nil && pe.Repl == nil && pe.Exp == nil
}

func agentDedupeArgs(in []agentShellArgs) []agentShellArgs {
	var out []agentShellArgs
	for _, a := range in {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}
