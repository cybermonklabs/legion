package main

import "testing"

func TestLeanParserQuotationCategory(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, command string
		raw, rewrites bool
		count         uint32
	}{
		{"named category", "def sample := `(Lean.Parser.Tactic.simpLemma| $lemmaName:ident)", false, false, 0},
		{"escaped and rooted category", "def sample := `(_root_.Lean.«Parser».Term.app| g y)", false, false, 0},
		{"nested category", "def sample := `(term| $(← `(Lean.Parser.Term.app| g y)))", false, false, 0},
		{"prechecked category", "def sample := ``(Lean.Parser.Term.app| g y)", false, false, 0},
		{"comment before separator", "def sample := `(Lean.Parser.Term.app/- left -/ | g y)", false, false, 0},
		{"sorry in quotation body", "def sample : Lean.MacroM Lean.Syntax := do\n  let node ← `(Lean.Parser.Term.paren| (sorry))\n  pure node.raw", false, true, 1},
		{"admit in quotation body", "def sample : Lean.MacroM Lean.Syntax := do\n  let node ← `(Lean.Parser.Term.paren| (by admit))\n  pure node.raw", false, true, 1},
		{"repository parser category", "def sample : Lean.MacroM Lean.Syntax := do\n  let node ← `(Lean.Parser.Tactic.ownerControl| owner_control)\n  pure node.raw", true, false, 0},
		{"term placeholder category", "def sample := `(Lean.Parser.Term.sorry| x)", true, true, 0},
		{"tactic sorry category", "def sample := `(Lean.Parser.Tactic.tacticSorry| x)", true, true, 0},
		{"tactic admit category", "def sample := `(Lean.Parser.Tactic.tacticAdmit| x)", true, true, 0},
		{"grind sorry category", "def sample := `(Lean.Parser.Tactic.Grind.sorry| x)", true, true, 0},
		{"grind admit category", "def sample := `(Lean.Parser.Tactic.Grind.grindAdmit| x)", true, true, 0},
		{"parser as value", "def sample := id Lean.Parser.Tactic.simpLemma", true, false, 0},
		{"earlier parser value", "def sample := (Lean.Parser.Tactic.simpLemma, `(Lean.Parser.Term.app| g y))", true, false, 0},
		{"non-reserved symbol call", `def sample := Lean.Parser.nonReservedSymbol "plum"`, true, false, 0},
		{"quotation with no separator", "def sample := `(Lean.Parser.Term.app)", true, false, 0},
		{"ordinary parenthesis", "def sample := (Lean.Parser.Term.app | x)", true, false, 0},
		{"inside quotation body", "def sample := `(term| $(id Lean.Parser.Tactic.simpLemma))", true, false, 0},
		{"compound operator", "def sample := `(Lean.Parser.Term.app || x)", true, false, 0},
		{"pipe operator", "def sample := `(Lean.Parser.Term.app |> x)", true, false, 0},
		{"other grammar category", "def sample := `(Html.Node.item| x)", true, false, 0},
		{"separate backtick", "def sample := ` (Lean.Parser.Term.app| x)", true, false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := readLean([]byte("import Lean\n"+row.command+"\n"), nil)
			if got.count != row.count || len(got.declarations) != 1 || got.declarations[0].Count != row.count {
				t.Errorf("count = %d, declarations = %+v, want one declaration with count %d", got.count, got.declarations, row.count)
			}
			if row.count > 0 {
				t.Logf("file and declaration count = %d", got.count)
			}
			if got.raw != row.raw || got.rewrites != row.rewrites || got.certain != !(row.raw || row.rewrites) {
				t.Errorf("raw = %t, rewrites = %t, certain = %t, want %t, %t, %t", got.raw, got.rewrites, got.certain, row.raw, row.rewrites, !(row.raw || row.rewrites))
			}
		})
	}
}

func TestGitFactsCountsFileImportingAParserQuotation(t *testing.T) {
	t.Parallel()
	const path = "Linux/UseQuotedShape.lean"
	h := newProofHistory(t, proofRepo, map[string]string{
		"Linux/QuotedShape.lean": "import Lean\ndef sample := `(Lean.Parser.Term.app| g y)\n",
	})
	sha := h.landed("Add a statement after importing a quotation", map[string]string{
		path: "import Linux.QuotedShape\ntheorem fact : True := by trivial\n",
	})
	wantProofs(t, h.only(3, sha), "declarations_complete", proofFile{NewPath: path, Status: "added", After: countOf(0), Complete: 1})
}

func TestGitFactsCountsFileImportingAParserQuotationWithShadow(t *testing.T) {
	t.Parallel()
	const path = "Linux/UseQuotedShape.lean"
	h := newProofHistory(t, proofRepo, map[string]string{
		"Linux/QuotedShape.lean": "import Lean\nnamespace Toy.Lean.Parser.Term\nsyntax (name := paren) \"toy_leaf\" : term\nend Toy.Lean.Parser.Term\n",
		"Linux/Bridge.lean":      "import Linux.QuotedShape\n",
	})
	sha := h.landed("Quote a parser defined in an imported namespace", map[string]string{
		path: "import Linux.Bridge\nnamespace Toy\ndef quoted : _root_.Lean.MacroM _root_.Lean.Syntax := do\n  let node ← `(Lean.Parser.Term.paren| toy_leaf)\n  pure node.raw\nend Toy\n",
	})
	wantProofs(t, h.only(3, sha), "declarations_incomplete", proofFile{NewPath: path, Status: "added"})
}
