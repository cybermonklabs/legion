package main

import (
	"bytes"
	"strings"
)

var leanPlaceholderKinds = []string{
	"Lean.Parser.Term.sorry", "Lean.Parser.Tactic.tacticSorry", "Lean.Parser.Tactic.tacticAdmit",
	"Lean.Parser.Tactic.Grind.sorry", "Lean.Parser.Tactic.Grind.grindAdmit",
	"Lean.Elab.Term.elabSorry",
}

func (g *leanGrammar) rewritesPlaceholder(token leanToken) bool {
	written := string(token.text)
	if written == "sorry" || written == "admit" {
		return g.parsers.quoted > 0
	}
	name := bytes.TrimLeft(token.text, "`")
	if width, _ := leanNameWidth(name); width == 0 || width != len(name) {
		return false
	}
	named := strings.TrimPrefix(string(leanPlainName(name)), "_root_.")
	for _, kind := range leanPlaceholderKinds {
		if kind == named || strings.HasSuffix(kind, "."+named) {
			isKind := token.inAttribute || g.parsers.inAttribute || len(g.parsers.opened) > 0
			return named != "sorry" || isKind
		}
	}
	return false
}
