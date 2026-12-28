package main

import (
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	proofRepo   = "example-org/linux-exp-example"
	proofRepoID = uint64(4001)
)

func proofText(name string, placeholders int) string {
	var text strings.Builder
	fmt.Fprintf(&text, "import Lean\n\n%s\n", lines("-- "+name, 1, 20))
	for n := range placeholders {
		fmt.Fprintf(&text, "theorem %s_%d : spec := by\n  sorry\n", name, n)
	}
	if placeholders == 0 {
		fmt.Fprintf(&text, "theorem %s_0 : spec := by\n  decide\n", name)
	}
	return text.String()
}

func countOf(n uint32) *uint32 { return &n }

const auditedToolchain = "theorem-labs/lean4:v4.36-r24-2a14131aee"

func leanRepository(files map[string]string) map[string]string {
	all := map[string]string{"lean-toolchain": auditedToolchain + "\n", "lake-manifest.json": `{"version": "1.1.0", "packages": []}`,
		"lakefile.toml": "name = \"a\"\n\n[[lean_lib]]\nname = \"Linux\"\n"}
	maps.Copy(all, files)
	maps.DeleteFunc(all, func(_, text string) bool { return text == "" })
	return all
}

type proofHistory struct {
	*factsFixture
	base string
}

func newProofHistory(t *testing.T, repository string, files map[string]string) *proofHistory {
	t.Helper()
	h := &proofHistory{factsFixture: newFactsFixtureOf(t, repository)}
	h.base = h.remote.commit(factsAt(-20), "base", leanRepository(files))
	return h
}

func (h *proofHistory) landed(message string, files map[string]string) string {
	h.t.Helper()
	sha := h.remote.commitOn(h.base, factsAt(1), message, files)
	h.remote.push(sha)
	return sha
}

func (h *proofHistory) only(days float64, sha string) gitMergeProofRow {
	h.t.Helper()
	h.run(days)
	if len(h.store.proofs) != 1 || h.store.proofs[0].SHA != sha {
		h.t.Fatalf("git_merge_proofs = %s, want one row, of %s", describeProofs(h.store.proofs), sha)
	}
	return h.store.proofs[0]
}

func TestLeanRecordsDeclarationCountsAndNames(t *testing.T) {
	t.Parallel()
	source := readLean([]byte(`import Lean
namespace A.B
section Proofs
/-- sorry -/
@[simp] private theorem «first» : True := by sorry
set_option linter.unusedVariables false in
open Nat in noncomputable def model : Nat := sorry
theorem _root_.outside : True := by sorry
mutual
  protected lemma one : True := by sorry
  lemma two : True := by sorry
end
def withHelper : Nat := helper where
  helper : Nat := sorry
#check sorry
  #check sorry
instance (priority := high) named : Inhabited Nat := sorry
instance (α : Type) : Inhabited (Option α) := sorry
example : True := by admit
end Proofs
end A.B
`), nil)
	var got []string
	for _, d := range source.declarations {
		got = append(got, fmt.Sprintf("%s %s %d", d.Kind, describeDeclarationName(d.Name), d.Count))
	}
	want := []string{
		"theorem A.B.first 1", "def A.B.model 1", "theorem outside 1",
		"lemma A.B.one 1", "lemma A.B.two 1", "def A.B.withHelper 1",
		"instance A.B.named 1", "instance <unnamed> 1", "example <unnamed> 1",
	}
	if !source.certain || source.count != 11 || !slices.Equal(got, want) {
		t.Errorf("Lean declarations = %v, count = %d, certain = %t; want %v, count 11 and certainty", got, source.count, source.certain, want)
	}
}

func TestLeanRecognizesCommandBoundaries(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		"variable (x : Nat)", "omit x", "include x", "attribute [local simp] Nat.add_zero",
		"open Nat", "set_option pp.universes true", "#guard_msgs", "#guard_msgs (drop warning)",
		"namespace N\n  theorem first : True := True.intro\n  open Nat",
		"open Nat in set_option pp.universes true",
	} {
		t.Run(command, func(t *testing.T) {
			source := readLean([]byte(command+" in theorem second : True := sorry\n"), nil)
			want := "second"
			if strings.HasPrefix(command, "namespace") {
				want = "N.second"
			}
			if n := len(source.declarations); !source.certain || source.count != 1 || n == 0 ||
				describeDeclarationName(source.declarations[n-1].Name) != want || source.declarations[n-1].Count != 1 {
				t.Fatalf("want a certain placeholder in %s, got %+v", want, source)
			}
		})
	}
	for _, row := range []struct{ text, kind, name string }{
		{"def x := 1 theorem second : True := sorry", "theorem", "second"},
		{"theorem first : True := True.intro\n  namespace N\n  theorem second : True := sorry", "theorem", "N.second"},
		{"namespace N section theorem second : True := sorry end end N", "theorem", "N.second"},
		{"unlock_limits in theorem second : True := sorry", "theorem", "second"},
		{"theorem first : True := True.intro section theorem second : True := sorry end", "theorem", "second"},
	} {
		t.Run(row.text, func(t *testing.T) {
			source := readLean([]byte(row.text+"\n"), nil)
			if n := len(source.declarations); !source.certain || source.count != 1 || n == 0 ||
				describeDeclarationName(source.declarations[n-1].Name) != row.name ||
				source.declarations[n-1].Kind != row.kind || source.declarations[n-1].Count != 1 {
				t.Fatalf("want a certain %s %s with one placeholder, got %+v", row.kind, row.name, source)
			}
		})
	}
}

func TestLeanRecognizesALemmaAfterAGenericCommandWrapper(t *testing.T) {
	t.Parallel()
	source := readLean([]byte("import Batteries\nvariable (x : Nat) in lemma second : True := sorry\n"), nil)
	if !source.certain || source.count != 1 || len(source.declarations) != 1 ||
		source.declarations[0].Kind != "lemma" || describeDeclarationName(source.declarations[0].Name) != "second" ||
		source.declarations[0].Count != 1 {
		t.Fatalf("want one certain placeholder in lemma second, got %+v", source)
	}
}

func TestLeanKeepsOrdinaryWordsInsideProofs(t *testing.T) {
	t.Parallel()
	for _, word := range []string{"constant", "local", "scoped", "lemma", "universes"} {
		t.Run(word, func(t *testing.T) {
			text := fmt.Sprintf("theorem t (%[1]s : Nat) : %[1]s = %[1]s := by\n  show\n    %[1]s = %[1]s\n  sorry\n", word)
			source := readLean([]byte(text), nil)
			if !source.certain || source.count != 1 || len(source.declarations) != 1 || source.declarations[0].Count != 1 {
				t.Fatalf("want one certain placeholder in theorem t, got %+v", source)
			}
		})
	}
}

func TestLeanRefusesAPlaceholderInAnUnrecognizedCommand(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"custom_command sorry\n",
		"theorem t : True := True.intro\ncustom_command sorry\n",
		"theorem t : True := trivial\nalias u := sorry\n",
		"with_weak_namespace N theorem t : True := sorry\n",
	} {
		t.Run(text, func(t *testing.T) {
			source := readLean([]byte(text), nil)
			if source.certain || source.count != 1 {
				t.Fatalf("want uncertain attribution of one placeholder, got %+v", source)
			}
		})
	}
}

func TestLeanKeepsAPlaceholderOutsideKnownDeclarations(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"#check let x := 0 in (sorry : x = 0)\n",
		"theorem t : True := trivial\nregister_error_explanation FixtureErr.missingWitness sorry\n",
	} {
		t.Run(text, func(t *testing.T) {
			source := readLean([]byte(text), nil)
			if !source.certain || source.count != 1 {
				t.Fatalf("want one certain placeholder outside a declaration, got %+v", source)
			}
			for _, declaration := range source.declarations {
				if declaration.Count != 0 {
					t.Fatalf("the placeholder was assigned to %s", describeDeclarationName(declaration.Name))
				}
			}
		})
	}
}

func TestLeanTreatsAHashCommandAsASafeGrammarAtom(t *testing.T) {
	t.Parallel()
	source := scanLean([]byte("elab \"#verify_fixture \" key:ident : command => pure ()\n"), nil, nil)
	if source.raw || !source.certain {
		t.Fatalf("a hash command with an identifier argument left the grammar uncertain: %+v", source)
	}
}

func TestLeanKeepsATermScopedOpenInsideADeclaration(t *testing.T) {
	t.Parallel()
	source := readLean([]byte("theorem t : True :=\n  open Nat in\n  sorry\n"), nil)
	if !source.certain || source.count != 1 || len(source.declarations) != 1 || source.declarations[0].Count != 1 {
		t.Fatalf("want one certain placeholder in theorem t, got %+v", source)
	}
}

func TestLeanUsesACommandWrapperAfterAnIndentedDeclaration(t *testing.T) {
	t.Parallel()
	source := readLean([]byte("namespace N\n  theorem t : True := True.intro\n  local notation \"foo\" => True\n  set_option pp.universes true in theorem u : foo := sorry\nend N\n"), nil)
	if !source.certain || source.count != 1 || len(source.declarations) != 2 || source.declarations[1].Count != 1 ||
		describeDeclarationName(source.declarations[1].Name) != "N.u" {
		t.Fatalf("want one certain placeholder in theorem N.u, got %+v", source)
	}
}

func TestLeanRejectsUnreadableProofNamesAndScopes(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"theorem needs a name": "theorem : True := sorry\n",
		"lemma needs a name":   "lemma\nexample : True := sorry\n",
		"wrong end":            "namespace A\nlemma x : True := sorry\nend B\n",
		"missing mutual end":   "mutual\n  theorem x : True := sorry\n",
		"extra end":            "lemma x : True := sorry\nend A\n",
	} {
		t.Run(name, func(t *testing.T) {
			if got := readLean([]byte(text), nil); got.certain || got.count != 1 {
				t.Errorf("count = %d, certain = %t; want the file total 1 with uncertain declarations", got.count, got.certain)
			}
		})
	}
}

func TestLeanKeepsTheNamespaceAcrossUnnamedSections(t *testing.T) {
	t.Parallel()
	source := readLean([]byte(`noncomputable section
namespace A.B
theorem first : True := sorry
  theorem second : True := True.intro
namespace C
theorem third : True := sorry
end C
end A.B
end
namespace D
theorem fourth : True := True.intro
end D
`), nil)
	var got []string
	for _, d := range source.declarations {
		got = append(got, fmt.Sprintf("%s %d", describeDeclarationName(d.Name), d.Count))
	}
	if want := []string{"A.B.first 1", "A.B.second 0", "A.B.C.third 1", "D.fourth 0"}; !source.certain || source.count != 2 || !slices.Equal(got, want) {
		t.Errorf("declarations = %v, count = %d, certain = %t; want %v and a certain count of 2", got, source.count, source.certain, want)
	}
}

func TestLeanAllowsASectionToRunToEndOfFile(t *testing.T) {
	t.Parallel()
	text := "import Lean\nnoncomputable section\nnamespace A.B\nnamespace C\ntheorem done : True := True.intro\nend C\nend A.B\n"
	source := readLean([]byte(text), nil)
	if !source.certain || source.count != 0 || len(source.declarations) != 1 ||
		describeDeclarationName(source.declarations[0].Name) != "A.B.C.done" {
		t.Errorf("want one certain declaration A.B.C.done, got %+v", source)
	}
}

func TestLeanAllowsANamespaceToRunToEndOfFile(t *testing.T) {
	t.Parallel()
	text := "import Lean\nset_option pp.universes true\n\nnamespace Fixtures.Lookup\n\nprivate theorem neighborKnown : 2 = 2 := sorry\n"
	source := readLean([]byte(text), nil)
	if !source.certain || source.count != 1 || len(source.declarations) != 1 ||
		describeDeclarationName(source.declarations[0].Name) != "Fixtures.Lookup.neighborKnown" || source.declarations[0].Count != 1 {
		t.Errorf("want one certain placeholder in Fixtures.Lookup.neighborKnown, got %+v", source)
	}
}

func describeDeclarationName(name *string) string {
	if name == nil {
		return "<unnamed>"
	}
	return *name
}

func TestLeanFlagsRulesAndElaboratorsThatRewritePlaceholders(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"tactic quotation":          "macro_rules | `(tactic| sorry) => `(tactic| rfl)\n",
		"term quotation":            "macro_rules\n  | `(term| sorry) => `(term| True.intro)\n",
		"admit quotation":           "elab_rules : tactic\n  | `(tactic| admit) => pure ()\n",
		"annotated term quotation":  "macro_rules | `(term| (sorry : True)) => `(True.intro)\n",
		"by term quotation":         "macro_rules | `(by sorry) => `(True.intro)\n",
		"exact tactic quotation":    "macro_rules | `(tactic| exact sorry) => `(tactic| rfl)\n",
		"tactic sequence quotation": "macro_rules | `(tactic| sorry; done) => `(tactic| done)\n",
		"first tactic quotation":    "macro_rules | `(tactic| first | sorry | rfl) => `(tactic| done)\n",
		"grind quotation":           "macro_rules | `(grind| sorry) => `(grind| done)\n",
		"grind kind":                "@[macro Lean.Parser.Tactic.Grind.sorry] def e := x\n",
		"grind admit kind":          "def name := ``Lean.Parser.Tactic.Grind.grindAdmit\n",
		"output quotation":          "macro_rules | `(tactic| rfl) => `(tactic| sorry)\n",
		"unqualified quotation":     "macro_rules\n| `(sorry) => `(True.intro)\n",
		"rule kind":                 "macro_rules (kind := Parser.Tactic.«tacticSorry»)\n  | stx => pure stx\n",
		"elaborator attribute":      "@[term_elab Lean.«Parser».Term.«sorry»] def e := x\n",
		"tactic attribute":          "@[simp, tactic Tactic.«tacticAdmit»] def e := x\n",
		"code action attribute":     "@[tactic_code_action Parser.Tactic.tacticSorry] def action := x\n",
		"syntax name in code":       "def kind := ``Lean.Parser.Tactic.tacticAdmit\n",
		"elaborator name in code":   "def elabName := ``Elab.Term.elabSorry\n",
	} {
		t.Run(name, func(t *testing.T) {
			if got := readLean([]byte(text), nil); !got.rewrites || got.certain {
				t.Errorf("rewrites = %t, certain = %t; want a rewrite visible to the import closure", got.rewrites, got.certain)
			}
		})
	}
	for name, text := range map[string]string{
		"plain placeholder": "theorem t : True := sorry\n",
		"comment":           "-- @[term_elab Lean.Parser.Term.sorry]\ntheorem t : True := sorry\n",
		"string":            "def text := \"macro_rules | `(tactic| sorry)\"\ntheorem t : True := sorry\n",
	} {
		t.Run(name, func(t *testing.T) {
			got := readLean([]byte(text), nil)
			if got.rewrites || !got.certain || got.count != 1 {
				t.Errorf("raw = %t, count = %d, certain = %t; the snippet does not rewrite a placeholder", got.raw, got.count, got.certain)
			}
		})
	}
}

func TestGitFactsRejectsPlaceholderRewritesInTheImportClosure(t *testing.T) {
	t.Parallel()
	const direct = "Linux/Direct.lean"
	const transitive = "Linux/Transitive.lean"
	const outside = "Linux/Unrelated.lean"
	const own = "Linux/Own.lean"
	h := newProofHistory(t, proofRepo, map[string]string{
		"Linux/Rewrite.lean": "macro_rules | `(term| (sorry : True)) => `(True.intro)\n",
		"Linux/Transit.lean": "import Linux.Rewrite\n",
		direct:               "theorem direct : True := by sorry\n",
		transitive:           "theorem transitive : True := sorry\n",
		outside:              "theorem unrelated : True := sorry\n",
		own:                  "theorem own : True := sorry\n",
	})
	sha := h.landed("Use rewrites", map[string]string{
		direct:     "import Linux.Rewrite\ntheorem direct : True := by rfl\n",
		transitive: "import Linux.Transit\ntheorem transitive : True := True.intro\n",
		outside:    "theorem unrelated : True := True.intro\n",
		own:        "macro_rules | `(term| sorry) => `(term| True.intro)\ntheorem own : True := True.intro\n",
	})
	row := h.only(3, sha)
	wantProofs(t, row, "declarations_incomplete",
		proofFile{OldPath: direct, NewPath: direct, Status: "modified", Before: countOf(1)},
		proofFile{OldPath: own, NewPath: own, Status: "modified", Before: countOf(1)},
		proofFile{OldPath: transitive, NewPath: transitive, Status: "modified", Before: countOf(1)},
		proofFile{OldPath: outside, NewPath: outside, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1})
	names := []string{"direct", "own", "transitive", "unrelated"}
	for i, file := range row.Files {
		if i >= len(names) {
			break
		}
		name := names[i]
		want := []sideDeclaration{{Side: "before", sourceDeclaration: sourceDeclaration{Kind: "theorem", Name: &name, Count: 1}}}
		if name == "unrelated" {
			want = append(want, sideDeclaration{Side: "after", sourceDeclaration: sourceDeclaration{Kind: "theorem", Name: &name}})
		}
		if !reflect.DeepEqual(file.Declarations, want) {
			t.Errorf("%s declarations = %+v, want %+v", file.NewPath, file.Declarations, want)
		}
	}
}

func TestLeanAttributeRegistrationInImportClosure(t *testing.T) {
	t.Parallel()
	const path = "Linux/Proof.lean"
	for _, row := range []struct {
		name, registration string
		certain            bool
	}{
		{"no registration", "", true},
		{"plain name", "register_simp_attr normalize_pairs\n", true},
		{"multiple registrations", "register_simp_attr normalize_pairs\nregister_simp_attr fold_steps\nregister_simp_attr unfold_cases\nregister_simp_attr reduce_shapes\n", true},
		{"qualified name", "register_simp_attr FixtureSupport.Attr.normalize_pairs\n", true},
		{"qualified ParserFn name", "register_simp_attr FixtureSupport.ParserFn\n", true},
		{"same-line comment", "register_simp_attr /- attribute name -/ normalize_pairs\n", true},
		{"symbolic simp", "register_sym_simp_attr sym_facts\n", true},
		{"grind", "register_grind_attr grind_facts\n", true},
		{"label", "register_label_attr proof_label\n", true},
		{"escaped name", "register_simp_attr «a--b»\n", false},
		{"escaped component", "register_simp_attr FixtureSupport.«normalize_pairs»\n", false},
		{"next line", "register_simp_attr\n  normalize_pairs\n", false},
		{"comment crosses lines", "register_simp_attr /- attribute\nname -/ normalize_pairs\n", false},
		{"no name", "register_simp_attr", false},
		{"string instead of a name", "register_simp_attr \"normalize_pairs\"\n", false},
		{"sorry atom", "register_simp_attr sorry\n", false},
		{"admit atom", "register_sym_simp_attr admit\n", false},
		{"by atom", "register_label_attr by\n", false},
		{"generated grind atom", "register_grind_attr reportIssue\n", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newProofHistory(t, proofRepo, map[string]string{"Linux/Attr.lean": "import Lean\n\n" + row.registration})
			sha := h.landed("Add a theorem", map[string]string{path: "import Linux.Attr\n\ntheorem t : True := sorry\n"})
			got := h.only(3, sha)
			file := proofFile{NewPath: path, Status: "added"}
			evidence := "declarations_incomplete"
			declarations := []sideDeclaration{}
			if row.certain {
				evidence, file.After, file.Complete = "declarations_complete", countOf(1), 1
				name := "t"
				declarations = []sideDeclaration{{Side: "after", sourceDeclaration: sourceDeclaration{Kind: "theorem", Name: &name, Count: 1}}}
			}
			wantProofs(t, got, evidence, file)
			if len(got.Files) == 1 && !reflect.DeepEqual(got.Files[0].Declarations, declarations) {
				t.Errorf("declarations = %+v, want %+v", got.Files[0].Declarations, declarations)
			}
		})
	}
}

func describeProof(row gitMergeProofRow) string {
	text := row.SHA + " " + row.Evidence
	for _, file := range row.Files {
		text += fmt.Sprintf(" [%s %q -> %q %s -> %s complete=%d]", file.Status, file.OldPath, file.NewPath,
			describeCount(file.Before), describeCount(file.After), file.Complete)
	}
	return text
}

func describeProofs(rows []gitMergeProofRow) string {
	var texts []string
	for _, row := range rows {
		texts = append(texts, describeProof(row))
	}
	return "{" + strings.Join(texts, "; ") + "}"
}

func describeCount(n *uint32) string {
	if n == nil {
		return "null"
	}
	return fmt.Sprint(*n)
}

func wantProofs(t *testing.T, row gitMergeProofRow, evidence string, files ...proofFile) {
	t.Helper()
	want := gitMergeProofRow{SHA: row.SHA, Evidence: evidence, Files: append([]proofFile{}, files...)}
	got := slices.Clone(row.Files)
	for i, file := range got {
		if file.Declarations == nil {
			t.Errorf("%q -> %q: expected a declarations array", file.OldPath, file.NewPath)
		}
		for _, d := range file.Declarations {
			if d.Side == "before" && file.Before == nil || d.Side == "after" && file.After == nil {
				t.Errorf("%q -> %q: declaration for the uncounted %s side", file.OldPath, file.NewPath, d.Side)
			}
		}
		got[i].Declarations = nil
	}
	if row.Evidence != evidence || !reflect.DeepEqual(got, want.Files) {
		t.Errorf("proof evidence = %s\nwant %s", describeProof(row), describeProof(want))
	}
}

func TestGitFactsRecordsADeletedProofFileWithNoAfterCount(t *testing.T) {
	t.Parallel()
	const path = "Linux/lib/a/A/Proof.lean"
	h := newProofHistory(t, proofRepo, map[string]string{path: proofText("A", 2), "README.md": "readme\n"})
	sha := h.landed("Drop A (#5)", map[string]string{path: ""})
	wantProofs(t, h.only(3, sha), "declarations_complete", proofFile{OldPath: path, Status: "deleted", Before: countOf(2), Complete: 1})
}

func TestGitFactsPairsARenamedProofFile(t *testing.T) {
	t.Parallel()
	const from, to = "Linux/lib/a/A/Proof.lean", "Linux/lib/b/A/Proof.lean"
	for _, row := range []struct {
		name  string
		text  string
		after uint32
	}{
		{"same content", proofText("A", 1), 1},
		{"with edits", proofText("A", 0), 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newProofHistory(t, proofRepo, map[string]string{from: proofText("A", 1), "README.md": "readme\n"})
			sha := h.landed("Move A (#5)", map[string]string{from: "", to: row.text})
			wantProofs(t, h.only(3, sha), "declarations_complete",
				proofFile{OldPath: from, NewPath: to, Status: "renamed", Before: countOf(1), After: countOf(row.after), Complete: 1})
		})
	}
}

func TestGitFactsPairsARenameAcrossTheProofBoundary(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, from, to string }{
		{"into the proof files", "Linux/lib/a/Helper.lean", "Linux/lib/a/A/Proof.lean"},
		{"out of the proof files", "Linux/lib/a/A/Proof.lean", "Linux/lib/a/Helper.lean"},
		{"out of LinuxProof", "LinuxProof/lib/a/A/Proof.lean", "Linux/lib/a/A/Proof.lean"},
		{"into LinuxProof", "Linux/lib/a/A/Proof.lean", "LinuxProof/lib/a/A/Proof.lean"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newProofHistory(t, proofRepo, map[string]string{row.from: proofText("A", 2), "README.md": "readme\n"})
			sha := h.landed("Move A (#5)", map[string]string{row.from: "", row.to: proofText("A", 1)})
			wantProofs(t, h.only(3, sha), "declarations_complete",
				proofFile{OldPath: row.from, NewPath: row.to, Status: "renamed", Before: countOf(2), After: countOf(1), Complete: 1})
		})
	}
}

func TestGitFactsPairsARenameInADiffPastGitsRenameLimit(t *testing.T) {
	t.Parallel()
	const from, to = "Linux/lib/a/Helper.lean", "Linux/lib/b/A/Proof.lean"
	before := map[string]string{from: proofText("A", 1)}
	after := map[string]string{from: "", to: proofText("A", 0)}
	for n := range 40 {
		before[fmt.Sprintf("old/%d.txt", n)] = lines(fmt.Sprintf("old-%d", n), 1, 5)
		after[fmt.Sprintf("old/%d.txt", n)] = ""
		after[fmt.Sprintf("new/%d.txt", n)] = lines(fmt.Sprintf("new-%d", n), 1, 5)
	}
	h := newProofHistory(t, proofRepo, before)
	sha := h.landed("Move everything (#5)", after)
	h.git = gitWrapper(t, `if [ "$1" = diff-tree ]; then set -- -c diff.renameLimit=10 "$@"; fi`)
	if names := h.remote.git(h.remote.work, nil, "-c", "diff.renameLimit=10", "diff", "--name-status", "-M", h.base, sha); !strings.Contains(names, "D\t"+from) {
		t.Fatalf("control: git pairs the move under the limit: %q", names)
	}
	wantProofs(t, h.only(3, sha), "declarations_complete",
		proofFile{OldPath: from, NewPath: to, Status: "renamed", Before: countOf(1), After: countOf(0), Complete: 1})
}

func TestGitFactsRecordsAnAddedProofFileWithNoBeforeCount(t *testing.T) {
	t.Parallel()
	const path = "Linux/lib/a/A/Proof.lean"
	h := newProofHistory(t, proofRepo, map[string]string{"README.md": "readme\n"})
	sha := h.landed("Prove A (#5)", map[string]string{path: proofText("A", 0)})
	wantProofs(t, h.only(3, sha), "declarations_complete", proofFile{NewPath: path, Status: "added", After: countOf(0), Complete: 1})
}

func TestGitFactsCountsPlaceholdersInTheCodeOfTheBlobsAlone(t *testing.T) {
	t.Parallel()
	const path = "Linux/lib/a/A/Proof.lean"
	const hidden = "-- sorry in a line comment\n/- sorry /- admit /- sorry -/ sorry -/ admit -/\n" +
		"/-- a doc comment: sorry -/\ndef message := \"sorry, \\\" admit\"\n"
	h := newProofHistory(t, proofRepo, map[string]string{path: hidden + "theorem a : p := by\n  admit\ntheorem b : q := sorry\n"})
	sha := h.landed("Prove b (#5)", map[string]string{path: hidden + "theorem a : p := by\n  admit\ntheorem b : q := trivial\n"})
	wantProofs(t, h.only(3, sha), "declarations_complete",
		proofFile{OldPath: path, NewPath: path, Status: "modified", Before: countOf(2), After: countOf(1), Complete: 1})
}

func leanPlaceholders(text []byte) (count uint32, certain bool) {
	source := scanLean(text, nil, nil)
	return source.count, source.certain
}

func TestLeanPlaceholdersCountsStandaloneTokensInCode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		text string
		want uint32
	}{
		{"empty", "", 0},
		{"a term and a tactic", "theorem a : p := sorry\ntheorem b : q := by admit", 2},
		{"each place where admit is a tactic", "by admit (by\n  admit) (by /- a -/ admit) by simp <;> admit", 4},
		{"against punctuation", "exact ⟨sorry, (by admit), ·sorry⟩;sorry", 4},
		{"a line comment ends at its line", "-- sorry\nsorry -- sorry", 1},
		{"a line comment opens no block comment", "-- /- open\nsorry", 1},
		{"a block comment nests", "/- /- sorry -/ sorry -/ sorry", 1},
		{"a block comment nested twice", "/- /- /- -/ -/ sorry -/ by admit", 1},
		{"a line comment inside a block comment ends nothing", "/- -- -/ sorry", 1},
		{"a quote inside a comment opens no string", "/- \" -/ sorry -- \"\nsorry", 2},
		{"a doc and a module comment", "/-- sorry -/ /-! sorry -/ def a := 1", 0},
		{"a doc comment that starts with a slash", "/--/ sorry -/ def a := sorry", 1},
		{"a header of plain imports", "/- a -/\nimport Lean.Elab.Tactic\nimport Linux.A.Spec -- b\nimport «A-b».C\n\n/-! c -/\ntheorem a : p := sorry", 1},
		{"two imports on one line", "import Std import Lean\ntheorem a : p := sorry", 1},
		{"a header's words in code", "def module := sorry\ndef prelude := module", 1},
		{"a grammar command's word in an attribute", "@[macro a, simp] def b := c\ntheorem a : p := sorry", 1},
		{"tokens that Lean has of its own", "macro \"f \" x:term \" // \" y:term \" <- \" z:term : term => g\ntheorem a : p := sorry", 1},
		{"a file's own macros after attributes and modifiers", "@[simp] elab \"a\" : tactic => b\n@[inherit_doc] private infixl:65 \" ⊎ \" => g\nprotected notation \"c\" => d\ntheorem a : p := sorry", 1},
		{"a file's own macros and notations", "local macro \"swap_regs \" \"[\" hs:term,* \"]\" : tactic => `(tactic| simp [$hs,*])\nlocal notation \"Idx\" => f\ninfixl:65 \" ⊎ \" => g\n" +
			"notation:max (priority := low) \"●{\" a \"}\" => h a\nsyntax (name := b) \"b \" term:max (\" using \" term)? : term\nscoped elab \"c\" x:term : tactic => do\n  run x\n" +
			"syntax pair := \"(\" term \"\\\\\" term \")\"\nmacro_rules | `(b $x) => `($x)\n/-- d -/\n@[simp] private theorem a : p := by sorry", 1},
		{"a block comment left open", "/- sorry", 0},
		{"a string", `"sorry" ++ s!"admit" ++ "-- /-" ++ sorry`, 1},
		{"a string with escapes", `"\" sorry \\" sorry`, 1},
		{"a string over lines", "\"a\nsorry\nb\" (by admit)", 1},
		{"a raw string", `r"\" sorry r#"a " sorry "# (by admit)`, 2},
		{"a byte string", `b"\" sorry " sorry throwErrorAt x "{sorry}" b"{sorry}"`, 2},
		{"a character that is a quote", `'"' sorry '\"' sorry '\'' sorry '\x41' sorry 'λ' sorry`, 5},
		{"an escape that ends no character", `'\u03b1' sorry a '\ sorry b' sorry`, 3},
		{"a primed name before a string", `h' "sorry" h'' sorry`, 1},
		{"an image of a set", `f '' s "sorry" sorry`, 1},
		{"part of a longer name", "sorryAx admitted my_sorry sorry' sorry! sorry₁ sorry_1 αsorry", 0},
		{"part of a dotted name", "Foo.sorry sorry.foo Foo.admit.bar", 0},
		{"a dot that ends no name", "exact sorry.\nexact h.1 sorry", 2},
		{"a field", `(goal).admit h.1.sorry f x'.«a».sorry a[0].admit a[0]!.sorry ⟨a⟩.sorry "a".admit {a}.sorry s!"{a}".sorry`, 0},
		{"a dot that is a bullet", "by\n  . sorry\n  . sorry", 2},
		{"a dot before a modifier's name", "exact .private sorry (x).private sorry", 2},
		{"a dot before a name that is no placeholder", "by\n  .simp\n  exact .inl sorry", 1},
		{"a dot that ends a range", "[a..sorry]", 1},
		{"three dots that end a range", "a...sorry", 1},
		{"a field after a pipe", "x |>.sorry (x |>.1.sorry)", 0},
		{"each operator that holds a bar", "f <| sorry || sorry ||| sorry <|> sorry |> sorry <||> sorry", 6},
		{"a match arm", "match x with\n  | a => sorry\n  | _ => sorry", 2},
		{"a minus that is no erased attribute's", "x - sorry (-sorry) [x - sorry]", 3},
		{"a declaration after its modifiers", "@[simp, a [b]] private theorem c : p := d[0] sorry", 1},
		{"an escaped or quoted name", "«sorry» Foo.«sorry» `sorry ``admit", 0},
		{"names that open no raw text", "raw html % (html, raw) ⟦sorry⟧", 1},
		{"another case", "Sorry ADMIT", 0},
		{"a string inside an interpolation", `s!"{("sorry" : String)}" m!"{("admit" : String)}"`, 0},
		{"code after a string inside an interpolation", `s!"{("sorry" : String)} sorry" sorry`, 1},
		{"a bare token inside an interpolation is code", `s!"sorry {sorry} admit {f (by admit)} sorry"`, 2},
		{"braces inside an interpolation", `s!"{f { a := "sorry" } sorry} admit" (by admit)`, 2},
		{"braces that close inside an interpolation", `s!"{f {a}} admit admit" sorry`, 1},
		{"an interpolation inside an interpolation", `s!"{m!"{"sorry"} admit {sorry}"} sorry"`, 1},
		{"an escaped brace opens no interpolation", `s!"\{sorry}" sorry (by admit)`, 2},
		{"a comment inside an interpolation", `s!"{/- sorry } " -/ x} admit" sorry`, 1},
		{"a brace character inside an interpolation", `s!"{'}'} sorry" (by admit)`, 1},
		{"an interpolation left open", `s!"{sorry`, 1},
		{"braces in a plain string", `"{" ++ sorry ++ "}" ++ "{sorry}" ++ panic! "{" ++ sorry`, 2},
		{"each name that takes an interpolated string", `f!"{"sorry"}" v!"{"sorry"}" println! "{"sorry"}" throwError "{"sorry"}" dbg_trace "{"sorry"}"
reportIssue! "{"sorry"}" reportDbgIssue! "{"sorry"}" reportEMatchIssue! "{"sorry"}"`, 0},
		{"a trace's interpolated string", `trace[Meta.a] "{"sorry"}" trace_goal[a] "{"sorry"}" Macro.trace[a] "{"sorry"}" sorry`, 1},
		{"arguments before an interpolated string", `throwErrorAt x "{"sorry"}" throwNamedError a.b "{"sorry"}" throwNamedErrorAt x a.b "{"sorry"}"
logNamedError a.b "{"sorry"}" logNamedErrorAt x a.b "{"sorry"}" logNamedWarning a.b "{"sorry"}" logNamedWarningAt x a.b "{"sorry"}"`, 0},
		{"a bare token in each message that is certain", `throwError "{sorry}" trace[Meta.a] "{sorry}" throwErrorAt x "{sorry}" throwNamedErrorAt x a.b "{sorry}"`, 4},
		{"a second string after the interpolated one", `throwErrorAt x "{sorry}" "{" sorry`, 2},
		{"a comment before an interpolated string", `throwError /- " -/ "{"sorry"}"`, 0},
		{"a space before a prefixed string", `s! "{sorry} {sorry}"`, 2},
		{"a line's end before a prefixed string", "s! -- \"\n  \"{\"sorry\"} {sorry}\"", 1},
		{"an unclear message with no brace in any later string", "throwNamedError missingProof\n  \"sorry\"\nthrowErrorAt (mkIdentFrom ref \"x\") \"admit\"\nexample := { a := sorry }", 1},
		{"a prefixed string after an unclear message", "throwErrorAt (f \"x\")\n  m!\"{sorry} {(\"admit\" : String)}\"", 1},
		{"a raw string after an unclear message", "throwErrorAt ref\n  r\"{sorry}\" sorry", 1},
		{"a form in the braces of a clear message", `throwError "{throwErrorAt x "{sorry}"} {sorry}" s!"{throwError "{sorry}"}"`, 3},
		{"a field named as a form", `(m).throwError "{sorry}" (m).throwErrorAt x "{sorry}" sorry`, 1},
		{"code in the brackets of a name that is no trace form", "trace[f sorry] + trace[sorry]", 2},
		{"a letter-like neighbour", "sorry℘ ℘admit", 0},
		{"each range of letter-like neighbours", "sorryé Āadmit sorryΩ ωsorry sorryϕ ἀsorry sorryℕ 𝒜sorry sorry𝔸 ÿadmit", 0},
		{"a subscript after a name", "sorry₉ sorryₐ sorryᵢ sorryⱼ", 0},
		{"a letter Lean leaves out of names", "λsorry Πsorry Σsorry ×sorry÷ sorryᵀ sorryª sorry²", 7},
		{"an escaped name", "«sorry» x.«admit» «a sorry b» «admit».y", 0},
		{"code after an escaped name", "«a»sorry", 1},
		{"a bracket in a trace's escaped name", `trace[«x] sorry»] "x"`, 0},
		{"a bracket in a trace_goal's escaped name", `trace_goal[«x] admit»] "x"`, 0},
		{"a bracket in a Macro.trace's escaped name", `Macro.trace[«x] sorry»] "x"`, 0},
		{"a message after a bracket in a trace's escaped name", `trace[a.«x] sorry».b ] "{sorry}"`, 1},
		{"an escaped name that ends at the next closing mark", "«a sorry\n«b» sorry", 1},
		{"an opening mark in a string, a comment and a character", "\"«\" sorry /- « -/ sorry -- «\n'«' sorry", 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got, certain := leanPlaceholders([]byte(row.text)); got != row.want || !certain {
				t.Errorf("placeholders of %q = %d, certain %v; want %d, certain", row.text, got, certain, row.want)
			}
		})
	}
}

func TestLeanPlaceholdersAreUncertainWhenTheMessageIsUnclear(t *testing.T) {
	t.Parallel()
	texts := map[string]string{
		"a line's end before the message of throwNamedError": "throwNamedError missingProof\n  \"{sorry}\"",
		"a line's end before the message of throwErrorAt":    "throwErrorAt ref\n  \"{sorry}\"",
		"a string in the argument of throwErrorAt":           "throwErrorAt (mkIdentFrom ref \"x\") \"{sorry}\"",
		"a string in the argument of throwNamedErrorAt":      "throwNamedErrorAt (mkIdentFrom ref \"x\") missingProof \"{sorry}\"",
		"a string as the argument":                           `throwErrorAt "x" "{sorry}"`,
		"a prefixed string as the argument":                  `throwErrorAt s!"x" "{sorry}"`,
		"an argument that is no plain name":                  `throwErrorAt x.1 "{sorry}"`,
		"more names than arguments":                          `throwErrorAt x f "{sorry}"`,
		"fewer names than arguments":                         `throwNamedErrorAt x "{sorry}"`,
		"a comment that ends the line":                       "throwErrorAt x -- why\n  \"{sorry}\"",
		"a comment over lines":                               "throwErrorAt x /- why\n -/ \"{sorry}\"",
		"a brace in a later string":                          "throwErrorAt x e\nexample := \"{\" ++ sorry",
		"an escaped brace in a later string":                 "throwErrorAt x e\n  \"\\{sorry}\"",
		"an unclear message inside an interpolation":         "s!\"{throwErrorAt x\n \"{sorry}\"}\"",
		"a form as an argument":                              `throwErrorAt throwError "x" "{sorry}"`,
		"a form with an argument as an argument":             `throwNamedErrorAt throwNamedError missingProof "x" missingProof "{sorry}"`,
		"a trace form as an argument":                        `throwErrorAt Macro.trace[a] "x" "{sorry}"`,
		"a form as an argument inside an interpolation":      `s!"{throwErrorAt throwError "x" "{sorry}"}"`,
		"a name where the form takes none":                   `throwError e "{sorry}"`,
		"a placeholder as the argument":                      `throwErrorAt sorry "{sorry}"`,
		"a number as the argument":                           `throwErrorAt 1 "{sorry}"`,
		"a quoted name as the argument":                      "throwErrorAt `a \"{sorry}\"",
		"a character as the argument":                        `throwErrorAt 'a' "{sorry}"`,
		"a raw string as the argument":                       `throwErrorAt r"a" "{sorry}"`,
		"a byte string as the argument":                      `throwErrorAt b"a" "{sorry}"`,
		"braces as the arguments":                            `throwNamedErrorAt {} "{sorry}"`,
		"a clear message after an unclear one":               `throwErrorAt x e throwError "{sorry}"`,
		"an unclear message in braces that have closed":      `s!"{throwErrorAt x e}" "{sorry}"`,
		"an unclear message in a message's closed braces":    `throwError "{throwErrorAt x e}" "{sorry}"`,
		"braces that close on a form with no message":        `s!"{throwErrorAt x}" "{sorry}"`,
		"a string in braces after an unclear message":        `throwErrorAt x e s!"{f "{"}"`,
		"brackets that hold more than a trace's name":        `trace[f x] "{sorry}"`,
		"a line's end in an argument's escaped name":         "throwErrorAt «a\nb» \"{sorry}\"",
		"a line's end in a trace's escaped name":             "trace[«a\nb»] \"{sorry}\"",
		"a line's end before a trace's name":                 "trace[\n  a] \"{sorry}\"",
		"a placeholder after a dot that opens a line":        "by\n  .sorry",
		"a placeholder after a dot that follows a blank":     "by .sorry",
		"a placeholder after a dot that follows a comment":   "h/- a -/.sorry",
		"a placeholder after a dot that follows a line":      "h -- a\n.admit",
		"a placeholder after a dot that opens a bracket":     "by (.sorry)",
		"a placeholder after a dot that follows an operator": "constructor <;>.admit",
		"a placeholder after a dot that opens a file":        ".sorry",
		"a placeholder after a dot in an interpolation":      `s!"{.sorry}"`,
		"a form after a dot that follows a blank":            `by .throwError "{sorry}"`,
		"a trace form after a dot that follows a blank":      `by .trace[a] "x"`,
		"a dot after a pipe's dot":                           "x |>..sorry",
		"a dot after three dots":                             "(*....sorry).size",
		"a declaration named admit":                          "def admit := 1",
		"a variable named admit":                             "fun admit => x",
		"admit in a term":                                    "x + admit",
		"admit in parentheses":                               "(admit)",
		"admit as an argument":                               "f x\n  admit",
		"admit on a later line of a tactic":                  "by\n  simp\n  admit",
		"admit after a semicolon":                            "by simp; admit",
		"admit after a bullet":                               "by\n  · admit",
		"admit after a dot and a space":                      "(. admit)",
		"admit after a tactic's arrow":                       "by cases h with | a => admit",
		"admit in an interpolation":                          `s!"{admit}"`,
		"admit after a field named by":                       "(x).by admit",
		"admit after a constructor named by":                 "(.by admit)",
		"admit after an escaped by":                          "«by» admit",
		"admit after a longer name":                          "termination_by admit",
		"a constructor":                                      "inductive T where\n| sorry : T",
		"a constructor named by":                             "inductive T : Type 1 where\n| by admit : («admit» = Nat) → T",
		"a constructor named by after a modifier":            "inductive T where\n| protected by admit : T",
		"a constructor named by after an attribute":          "inductive T where\n| @[simp] by admit : T",
		"an erased attribute named by":                       "attribute [-by] a",
		"a constructor with a binder":                        "inductive T where\n| sorry (n : Nat) : T",
		"a constructor with no type":                         "inductive T | a | sorry",
		"a constructor after its comment":                    "inductive T where\n| /-- a -/ sorry : T",
		"a constructor after its attributes":                 "inductive T where\n| @[simp, a [b], c (d := e[0])] sorry : T",
		"a constructor after an attribute with a trace":      "inductive T where\n| @[a (by trace[b] \"c\")] sorry : T",
		"a constructor after an attribute and modifiers":     "inductive T where\n| @[simp] private noncomputable sorry : T",
		"the first alternative of a tactic":                  "by first | sorry | simp",
		"the last alternative of a tactic":                   "by first | simp | sorry",
		"a pattern":                                          "match x with | sorry => y",
		"a placeholder between bars":                         "|sorry|",
		"an erased attribute":                                "attribute [-sorry] a",
		"an erased attribute after another":                  "attribute [-simp, - /- a -/ sorry] b",
		"a placeholder inside a syntax quotation":            "`(tactic| exact sorry)",
		"the start of a syntax quotation":                    "`(tactic| sorry)",
		"an erased attribute in a syntax quotation":          "`(eraseAttr| -sorry)",
		"raw text":                                          "raw⟦ sorry ⟧",
		"raw text in a markup literal":                      "html%{<p>sorry</p>}",
		"syntax that takes a raw identifier":                "syntax \"a \" rawIdent : command\na sorry",
		"a parser that takes a raw identifier":              "def a := leading_parser \"a \" >> Lean.Parser.rawIdent",
		"an escaped name left open":                         "sorry «a sorry",
		"an escaped name left open after a dot":             "a.«b sorry",
		"a quoted escaped name left open":                   "`«a sorry",
		"an escaped name left open inside an interpolation": `s!"{«a"} sorry`,
	}
	const code = "\ntheorem a : p := sorry"
	for _, header := range []string{"prelude", "module", "module\n\nprelude", "module\nimport Std", "prelude\nimport Std", "public import Std", "meta import Std",
		"public meta import Std", "import all Std", "module\npublic import all Std", "import runtime Std", "import Std\npublic import Lean", "import", "import Std,", "import Std, Lean",
		"import Std.", "import Std as S", "import Std (a)", "import Std\nmodule", "import Std\nprelude", "prelude\nmodule", "import \"Std\"", "import `Std", "import «Std", "import /-- a -/ Std", "/-! a -/\nimport Std", "import Std\n/-- a -/\nimport Lean",
		"def a := 1\nimport Std", "\ufeffimport Std"} {
		texts["the header "+header] = header + code
	}
	for _, declaration := range []string{"syntax \"a \" rawIdent : command", "elab \"a \" x:Parser.rawIdent : command => b", "macro \"a \" rawIdentNoAntiquot : term => b",
		"def a := leading_parser \"a\"", "def a := trailing_parser \"a\"", "register_parser_alias a", "@[term_parser] def a := b", "@[simp, command_parser 10] def a := b",
		"attribute [tactic_parser] a", "def a : Parser := b", "def a : Lean.Parser.Parser\n  | b => c", "abbrev P := Parser", "axiom a : Parser\ntheorem b : c := d", "def a (p : Parser) := p",
		"def a : ParserFn := b", "def a : TokenFn := b", "def a := addParserTokens b", "def a := Lean.Html.Syntax.content", "declare_simp_like_tactic a b \"c\"", "register_simp_attr «a--b»",
		"syntax \"a\" $x : term", "macro \"a\" x:str : command => `(syntax $x : term)", "syntax \"a\" term", "syntax \"a\" : term :", "macro \"a\" : term\ntheorem b : c := d", "notation \"a\"",
		"notation \"by\" => a", "macro \"sorry\" : tactic => a", "syntax \"admit\" : tactic", "macro \"throwError\" : term => a", "infixl:65 \" <;> \" => a", "notation \"private\" => a",
		"elab \"by\" : tactic => a", "infix:65 \" by \" => a", "infixr:65 \" by \" => a", "prefix:65 \"by\" => a", "postfix:65 \"by\" => a", "binder_predicate x \" by \" y:term => a",
		"infixl:65 \" ∗--∗ \" => a", "notation \"/-\" => a", "notation \"a\\\"\" => b", "notation \"'a\" => b", "notation \"`a\" => b", "notation \"«a»\" => b", "notation \"|-\" => b", "notation \"a.\" => b",
		"notation \"@[a\" => b", "notation \"\" => b", "syntax \"a! \" interpolatedStr(term) : term", "x := (syntax)"} {
		texts["the declaration "+declaration] = "import Std" + code + "\n" + declaration
		texts["the declaration local "+declaration] = "import Std\n" + declaration + code
	}
	for _, form := range []string{"println!", "throwError", "dbg_trace", "reportIssue!", "reportDbgIssue!", "reportEMatchIssue!",
		"trace[a]", "trace_goal[a]", "Macro.trace[a]", "throwErrorAt x", "throwNamedError a.b", "throwNamedErrorAt x a.b", "logNamedError a.b",
		"logNamedErrorAt x a.b", "logNamedWarning a.b", "logNamedWarningAt x a.b"} {
		texts["a line's end after "+form] = form + "\n  \"{sorry}\""
	}
	for _, modifier := range []string{"private", "public", "protected", "meta", "noncomputable", "unsafe", "partial", "nonrec"} {
		texts["a constructor after "+modifier] = "inductive T where\n| " + modifier + " sorry : T"
	}
	for name, text := range texts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, certain := leanPlaceholders([]byte(text)); certain {
				t.Errorf("placeholders of %q = %d, certain; want an uncertain count", text, got)
			}
		})
	}
}

func TestLeanPlaceholdersAreUncertainWhereverOneFormSitsInAnother(t *testing.T) {
	t.Parallel()
	forms := map[string][]string{
		"println!": nil, "throwError": nil, "dbg_trace": nil, "reportIssue!": nil, "reportDbgIssue!": nil, "reportEMatchIssue!": nil,
		"trace[a.b]": nil, "trace_goal[a]": nil, "Macro.trace[a]": nil, "throwErrorAt": {"x"}, "throwNamedError": {"a.b"},
		"throwNamedErrorAt": {"x", "a.b"}, "logNamedError": {"a.b"}, "logNamedErrorAt": {"x", "a.b"}, "logNamedWarning": {"a.b"},
		"logNamedWarningAt": {"x", "a.b"},
	}
	call := func(form string, arguments []string, message string) string {
		return strings.Join(append(append([]string{form}, arguments...), message), " ")
	}
	check := func(text string, want uint32, wantCertain bool) {
		t.Helper()
		for _, wrap := range []struct{ before, after string }{{"", ""}, {`s!"{`, `}"`}} {
			whole := wrap.before + text + wrap.after
			got, certain := leanPlaceholders([]byte(whole))
			if certain != wantCertain || (certain && got != want) {
				t.Errorf("placeholders of %q = %d, certain %v; want %d, certain %v", whole, got, certain, want, wantCertain)
			}
		}
	}
	for outer, arguments := range forms {
		check(call(outer, arguments, `"{sorry}"`), 1, true)
		for inner, innerArguments := range forms {
			nested := call(inner, innerArguments, `"x"`)
			for position := range len(arguments) + 1 {
				placed := slices.Insert(slices.Clone(arguments), position, nested)
				check(call(outer, placed, `"{sorry}"`), 0, false)
				check(call(outer, placed, `"y"`), 0, true)
			}
			check(call(outer, arguments, `"{`+call(inner, innerArguments, `"{sorry}"`)+`} {sorry}"`), 2, true)
			check(call(outer, arguments, `"{`+call(inner, append(slices.Clone(innerArguments), "e"), `"{sorry}"`)+`}"`), 0, false)
		}
	}
}

func TestLeanPlaceholdersNeverReadTheTextOfAnEscapedName(t *testing.T) {
	t.Parallel()
	pieces := []string{"]", "[", `"`, "{", "}", "--", "/-", "-/", "\n", "sorry", "admit"}
	const onOneLine = true
	type place struct {
		text      string
		want      uint32
		onOneLine bool
	}
	places := map[string]place{
		"code":                        {`exact @ sorry`, 1, false},
		"part of a dotted name":       {`exact a.@.b sorry`, 1, false},
		"a field":                     {`(m).@ sorry`, 1, false},
		"a quoted name":               {"`@ sorry", 1, false},
		"before a string":             {`@ "{sorry}" sorry`, 1, false},
		"a part after a form's name":  {`throwError.@ "{sorry}" sorry`, 1, false},
		"a part before a form's name": {`@.throwError "{sorry}" sorry`, 1, false},
		"in a message":                {`throwError "{f @ sorry} {by admit}"`, 2, false},
		"after a prefix":              {`s! @ "{sorry}" sorry`, 1, false},
	}
	for _, trace := range []string{"trace", "trace_goal", "Macro.trace"} {
		places["the name of "+trace] = place{trace + `[@] "{sorry}" sorry`, 2, onOneLine}
		places["the name of "+trace+" with no brace in its message"] = place{trace + `[@] "x" sorry`, 1, false}
	}
	for form, arguments := range map[string][]string{"throwErrorAt": {"@"}, "throwNamedError": {"@"}, "logNamedError": {"@"}, "logNamedWarning": {"@"},
		"throwNamedErrorAt": {"@ b", "a @", "@ @"}, "logNamedErrorAt": {"@ b", "a @", "@ @"}, "logNamedWarningAt": {"@ b", "a @", "@ @"}} {
		for _, argument := range arguments {
			places["an argument, "+form+" "+argument] = place{form + " " + argument + ` "{sorry}" sorry`, 2, onOneLine}
		}
	}
	for name, place := range places {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, start := range []string{"x", "throwErrorAt", "trace[a", "s!", "sorry"} {
				for _, first := range pieces {
					for _, second := range pieces {
						open := "«" + start + first + " sorry " + second + " admit"
						for _, wrap := range []string{"%", `s!"{%}"`, `throwError "{%}"`} {
							text := strings.ReplaceAll(wrap, "%", place.text)
							wantCertain := !place.onOneLine || (first != "\n" && second != "\n")
							whole := strings.ReplaceAll(text, "@", open+"»")
							if got, certain := leanPlaceholders([]byte(whole)); certain != wantCertain || (certain && got != place.want) {
								t.Errorf("placeholders of %q = %d, certain %v; want %d, certain %v", whole, got, certain, place.want, wantCertain)
							}
							whole = strings.ReplaceAll(text, "@", open)
							if got, certain := leanPlaceholders([]byte(whole)); certain {
								t.Errorf("placeholders of %q, which leaves a name open, = %d, certain; want an uncertain count", whole, got)
							}
						}
					}
				}
			}
		})
	}
}

func TestGitFactsRecordsNoFallingCountFromTheTextOfAName(t *testing.T) {
	t.Parallel()
	const a, b = "Linux/lib/a/A/Proof.lean", "Linux/lib/b/B/Proof.lean"
	trace := func(name string) string {
		return proofText("A", 0) + "def a := trace[" + name + "] \"x\"\n"
	}
	h := newProofHistory(t, proofRepo, map[string]string{a: trace("«x] sorry»"), b: proofText("B", 1)})
	sha := h.landed("Rename a trace and prove B (#5)", map[string]string{a: trace("«x] done»"), b: proofText("B", 0)})
	wantProofs(t, h.only(3, sha), "declarations_complete",
		proofFile{OldPath: a, NewPath: a, Status: "modified", Before: countOf(0), After: countOf(0), Complete: 1},
		proofFile{OldPath: b, NewPath: b, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1})
}

func TestLeanPlaceholdersNeverCountARawIdentifier(t *testing.T) {
	t.Parallel()
	for _, context := range []struct{ name, asName, asCode string }{
		{"a constructor", "inductive T where\n|~@ : T", "match x with\n|~_ => by @"},
		{"a constructor after a modifier", "inductive T where\n| protected~@ : T", "protected~theorem a : p := by @"},
		{"a constructor after an attribute", "inductive T where\n| @[simp]~@ : T", "@[simp]~theorem a : p := by @"},
		{"an erased attribute", "attribute [-~@] a", "[a -~(by @)]"},
		{"an erased attribute after another", "attribute [-simp, -~@] a", "[a, b -~(by @)]"},
		{"a field", "(f x).@", "(f x).a~(by @)"},
		{"a field after a pipe", "x |>.@", "x |>.a~(by @)"},
		{"a name after a dot", "(.@ : T)", "(.a~(by @) : T)"},
		{"documentation", "/--~@ -/ def a := 1", "/-- a -/~def a := by @"},
		{"syntax that takes a raw identifier", "syntax \"a \" rawIdent : command\na~@", "def a := ident\na~b := by @"},
	} {
		t.Run(context.name, func(t *testing.T) {
			t.Parallel()
			for _, word := range []string{"sorry", "admit"} {
				for _, blank := range []string{" ", "\n  ", " /- a -/ ", " -- | sorry\n"} {
					for _, wrap := range []string{"%", "%\ntheorem b : q := by trivial", "theorem b : q := by trivial\n%", `s!"{%}"`} {
						fill := strings.NewReplacer("@[", "@[", "@", word, "~", blank)
						text := strings.Replace(wrap, "%", fill.Replace(context.asName), 1)
						if got, certain := leanPlaceholders([]byte(text)); certain && got != 0 {
							t.Errorf("placeholders of %q, where it is a name, = %d, certain; want 0 or an uncertain count", text, got)
						}
						text = strings.Replace(wrap, "%", fill.Replace(context.asCode), 1)
						if got, certain := leanPlaceholders([]byte(text)); got != 1 || !certain {
							t.Errorf("placeholders of %q = %d, certain %v; want 1, certain", text, got, certain)
						}
					}
				}
			}
		})
	}
}

func TestLeanPlaceholdersNeverReadOnFromAWordInANamesPlace(t *testing.T) {
	t.Parallel()
	// In the audited Lean grammar, rawIdent accepts keywords (Parser/Basic.lean:1085).
	// Constructors parse modifiers before rawIdent (Parser/Command.lean:114,239), and attribute erasure also uses rawIdent (line 739).
	words := map[string]struct {
		uncertainInName, uncertainAfterField bool
	}{
		"<;>":                      {true, true},
		"admit":                    {true, false},
		"at":                       {false, false},
		"binder_predicate":         {true, false},
		"by":                       {true, false},
		"dbg_trace":                {true, false},
		"declare_simp_like_tactic": {true, true},
		"do":                       {false, false},
		"elab":                     {true, false},
		"f!":                       {true, false},
		"fun":                      {false, false},
		"html%":                    {true, true},
		"if":                       {false, false},
		"import":                   {true, false},
		"infix":                    {true, false},
		"infixl":                   {true, false},
		"infixr":                   {true, false},
		"leading_parser":           {true, true},
		"let":                      {false, false},
		"logNamedError":            {true, false},
		"logNamedErrorAt":          {true, false},
		"logNamedWarning":          {true, false},
		"logNamedWarningAt":        {true, false},
		"m!":                       {true, false},
		"macro":                    {true, false},
		"Macro.trace[":             {true, false},
		"match":                    {false, false},
		"noncomputable":            {false, false},
		"nonrec":                   {false, false},
		"notation":                 {true, false},
		"meta":                     {false, false},
		"partial":                  {false, false},
		"postfix":                  {true, false},
		"prefix":                   {true, false},
		"println!":                 {true, false},
		"private":                  {false, false},
		"protected":                {false, false},
		"public":                   {false, false},
		"raw⟦":                     {true, true},
		"register_grind_attr":      {true, true},
		"register_label_attr":      {true, true},
		"register_parser_alias":    {true, true},
		"register_simp_attr":       {true, true},
		"register_sym_simp_attr":   {true, true},
		"reportDbgIssue!":          {true, false},
		"reportEMatchIssue!":       {true, false},
		"reportIssue!":             {true, false},
		"s!":                       {true, false},
		"sorry":                    {true, false},
		"syntax":                   {true, false},
		"throwError":               {true, false},
		"throwErrorAt":             {true, false},
		"throwNamedError":          {true, false},
		"throwNamedErrorAt":        {true, false},
		"trace[":                   {true, false},
		"trace_goal[":              {true, false},
		"trailing_parser":          {true, true},
		"unsafe":                   {false, false},
		"v!":                       {true, false},
		"with":                     {false, false},
	}
	for _, word := range slices.AppendSeq(slices.Collect(maps.Keys(leanNameKinds)), maps.Keys(leanFormArguments)) {
		if _, covered := words[word]; !covered {
			t.Errorf("missing literal expectations for %q", word)
		}
	}
	for _, place := range []struct {
		text, close string
		field       bool
	}{
		{"inductive T where\n| ", "", false},
		{"inductive T where\n| /-- a -/ ", "", false},
		{"inductive T where\n| protected ", "", false},
		{"inductive T where\n| @[simp] ", "", false},
		{"attribute [-", "", false},
		{"attribute [-simp, -", "", false},
		{"`(eraseAttr| -", ") ", false},
		{"(f x).", "", true},
		{"x |>.", "", true},
		{"(.", "", false},
	} {
		t.Run(place.text, func(t *testing.T) {
			t.Parallel()
			for word, want := range words {
				wantUncertain := want.uncertainInName
				if place.field {
					wantUncertain = want.uncertainAfterField
				}
				for _, blank := range []string{" ", "\n  ", " /- a -/ "} {
					text := place.text + word + blank + "admit : T"
					if got, certain := leanPlaceholders([]byte(text)); certain && got != 0 {
						t.Errorf("placeholders of %q, where admit is a name, = %d, certain; want 0 or an uncertain count", text, got)
					}
					text = place.text + word + blank + place.close + "x := by simp; exact sorry"
					got, certain := leanPlaceholders([]byte(text))
					if certain == wantUncertain || certain && got != 1 {
						t.Errorf("placeholders of %q = %d, certain = %t, want certain = %t and 1 placeholder if certain", text, got, certain, !wantUncertain)
					}
					text = place.text + word + blank + `"{sorry}"`
					if got, certain := leanPlaceholders([]byte(text)); certain && got != 0 {
						t.Errorf("placeholders of %q, where the string may hold no code, = %d, certain; want 0 or an uncertain count", text, got)
					}
				}
			}
		})
	}
}

func TestGitFactsRecordsNoFallingCountFromADeclaredName(t *testing.T) {
	t.Parallel()
	const a, b = "Linux/lib/a/A/Proof.lean", "Linux/lib/b/B/Proof.lean"
	for name, declaration := range map[string]struct {
		text, word string
		after      *uint32
	}{
		"a constructor":                      {"inductive T where\n  | @ : T\n", "sorry", countOf(0)},
		"a definition":                       {"def @ := 1\n", "admit", countOf(0)},
		"a binder of a constructor named by": {"inductive T : Type 1 where\n| by @ : («@» = Nat) → T\n", "admit", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			declared := func(name string) string {
				return proofText("A", 0) + strings.ReplaceAll(declaration.text, "@", name)
			}
			h := newProofHistory(t, proofRepo, map[string]string{a: declared(declaration.word), b: proofText("B", 1)})
			sha := h.landed("Rename a declaration and prove B (#5)", map[string]string{a: declared("done"), b: proofText("B", 0)})
			wantProofs(t, h.only(3, sha), "declarations_incomplete",
				proofFile{OldPath: a, NewPath: a, Status: "modified", After: declaration.after},
				proofFile{OldPath: b, NewPath: b, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1})
		})
	}
}

func TestGitFactsCountsAProofFileWhoseImportsReadNoNameRaw(t *testing.T) {
	t.Parallel()
	const path, raw = "Linux/lib/a/A/Proof.lean", "import Lean\nelab \"observe \" rawIdent : command => pure ()\n"
	const plain, manifest = "import Lean\nelab \"observe \" ident : command => pure ()\n", "lake-manifest.json"
	const packages = `{"packages": [{"type": "path", "name": "b", "dir": "model/b", "configFile": "lakefile.toml"}]}`
	const library, linux = "[[lean_lib]]\nname = \"B\"\nsrcDir = \"src\"\n", "[[lean_lib]]\nname = \"Linux\"\n"
	counted := proofFile{OldPath: path, NewPath: path, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1}
	unknown := proofFile{OldPath: path, NewPath: path, Status: "modified"}
	importing := func(module string, placeholders int) string {
		return strings.Replace(proofText("A", placeholders), "import Lean", "import "+module, 1)
	}
	inPackage := func(b, c string) map[string]string {
		return map[string]string{manifest: packages, "model/b/lakefile.toml": library, "model/b/src/B/B.lean": "module\n\npublic import B.C\n" + b, "model/b/src/B/C.lean": c}
	}
	named := func(library, file, text string) map[string]string {
		files := inPackage("", plain)
		files["model/b/lakefile.toml"] = "[[lean_lib]]\nname = \"" + library + "\"\nsrcDir = \"src\"\n"
		files["model/b/src/"+file] = text
		return files
	}
	for _, row := range []struct {
		name, module string
		files, after map[string]string
		want         proofFile
	}{
		{"core alone", "Std.Data.HashMap", nil, nil, counted},
		{"a module of the repository", "Linux.B", map[string]string{"Linux/B.lean": plain}, nil, counted},
		{"a module that reads a name raw", "Linux.B", map[string]string{"Linux/B.lean": raw}, nil, unknown},
		{"a module that imports one that reads a name raw", "Linux.B", map[string]string{"Linux/B.lean": "import Linux.C\n", "Linux/C.lean": raw}, nil, unknown},
		{"a package", "B.B", inPackage("", plain), nil, counted},
		{"a package that reads a name raw", "B.B", inPackage("syntax \"a \" rawIdent : term\n", plain), nil, unknown},
		{"a package that imports a module that reads a name raw", "B.B", inPackage("", raw), nil, unknown},
		{"a package's module that nothing here imports", "Linux.B", func() map[string]string {
			files := inPackage("", raw)
			files["Linux/B.lean"] = plain
			return files
		}(), nil, counted},
		{"a module that is missing", "Linux.B", nil, nil, unknown},
		{"a module that imports a missing one", "Linux.B", map[string]string{"Linux/B.lean": "import Linux.C\n"}, nil, unknown},
		{"a module of no library", "C", map[string]string{"C.lean": plain}, nil, unknown},
		{"modules that import each other", "Linux.B", map[string]string{"Linux/B.lean": "import Linux.C\n", "Linux/C.lean": "import Linux.B\n"}, nil, unknown},
		{"a module that two libraries provide", "B.B", func() map[string]string {
			files := inPackage("", plain)
			files["lakefile.toml"] = "[[lean_lib]]\nname = \"Linux\"\n[[lean_lib]]\nname = \"B\"\n"
			files["B/B.lean"] = plain
			return files
		}(), nil, unknown},
		{"a module whose header is broken", "Linux.B", map[string]string{"Linux/B.lean": "import Std as S\n"}, nil, unknown},
		{"a module with an escaped name", "Linux.«b-c.d»", map[string]string{"Linux/b-c.d.lean": plain}, nil, counted},
		{"a module with a name that needs no escape", "«Linux».«B»", map[string]string{"Linux/B.lean": "import Linux.«C»\n", "Linux/C.lean": plain}, nil, counted},
		{"a raw name behind a name that needs no escape", "«Linux».«B»", map[string]string{"Linux/B.lean": "import Linux.«C»\n", "Linux/C.lean": raw}, nil, unknown},
		{"a module with an empty last name", "Linux.«»", map[string]string{"Linux.lean": plain}, nil, unknown},
		{"a module with a name that leads out of its directory", "Linux.«..».Linux.B", map[string]string{"Linux/B.lean": plain}, nil, unknown},
		{"a toolchain's module with a name that needs no escape", "Std.«Data».HashMap", nil, nil, counted},
		{"a raw name after a string that has two readings", "Linux.B", map[string]string{"Linux/B.lean": "def a := throwErrorAt (b c) \"{d \"/-\"}\"\n" + raw + "/- -/\n"}, nil, unknown},
		{"a raw name in a quotation", "Linux.B", map[string]string{"Linux/B.lean": "def a := `(stx| rawIdent)\n"}, nil, unknown},
		{"a parser type of the repository's own", "Linux.B", map[string]string{"Linux/B.lean": "inductive Parser (a : Type) | b\ndef c : Parser Head := d\ntheorem e (p : Parser (a × b)) : f := g\n"}, nil, counted},
		{"a string after an unclear message with one reading", "Linux.B", map[string]string{"Linux/B.lean": "def a := throwErrorAt (b c) \"{d}\"\n"}, nil, counted},
		{"a token with a brace after an unclear message", "Linux.B", map[string]string{"Linux/B.lean": "def a := throwErrorAt (b c) \"d\"\nnotation \"●{\" a \"}\" => f a\n"}, nil, counted},
		{"a module that is a link", "Linux.B", map[string]string{"Linux/B.lean": linkTo + "C.lean"}, nil, unknown},
		{"a git package", "Lean", map[string]string{manifest: `{"packages": [{"type": "git", "name": "std", "url": "https://example.com/std4", "rev": "a"}]}`}, nil, unknown},
		{"a git package whose files are in the tree", "Lean", func() map[string]string {
			files := inPackage("", plain)
			files[manifest] = strings.Replace(packages, `"path"`, `"git"`, 1)
			return files
		}(), nil, unknown},
		{"a manifest whose packages are null", "Lean", map[string]string{manifest: `{"packages": null}`}, nil, unknown},
		{"a package that is not in the tree", "Lean", map[string]string{manifest: packages}, nil, unknown},
		{"a package outside the repository", "Lean", map[string]string{manifest: `{"packages": [{"type": "path", "name": "b", "dir": "../b", "configFile": "lakefile.toml"}]}`}, nil, unknown},
		{"a manifest that is no JSON", "Lean", map[string]string{manifest: "{"}, nil, unknown},
		{"a manifest with no packages field", "Lean", map[string]string{manifest: `{"Packages": []}`}, nil, unknown},
		{"no manifest", "Lean", map[string]string{manifest: ""}, nil, unknown},
		{"another toolchain", "Lean", map[string]string{"lean-toolchain": "leanprover/lean4:v4.37.1\n"}, nil, unknown},
		{"no toolchain", "Lean", map[string]string{"lean-toolchain": ""}, nil, unknown},
		{"no lakefile", "Lean", map[string]string{"lakefile.toml": ""}, nil, unknown},
		{"two lakefiles", "Lean", map[string]string{"lakefile.lean": "package a\n"}, nil, unknown},
		{"a lakefile that cannot be parsed", "Lean", map[string]string{"lakefile.toml": "[[lean_lib]]\nname = Linux\n"}, nil, unknown},
		{"a package's lakefile that cannot be parsed", "Lean", map[string]string{manifest: packages, "model/b/lakefile.toml": "[[lean_lib]]\n"}, nil, unknown},
		{"a toolchain's module that nobody has", "Lean.X", nil, nil, unknown},
		{"a module that imports a toolchain's one that nobody has", "Linux.B", map[string]string{"Linux/B.lean": "import Std.X\n"}, nil, unknown},
		{"a toolchain's name on a file of no library", "Lean.X", map[string]string{"Lean/X.lean": plain}, nil, unknown},
		{"a toolchain's name that it lacks, on a file that nothing imports", "Lean", map[string]string{"Lean/X.lean": raw}, nil, counted},
		{"a toolchain's name that it lacks, on the repository's module", "Lean.X", map[string]string{"lakefile.toml": linux + "[[lean_lib]]\nname = \"Lean.X\"\n", "Lean/X.lean": plain}, nil, counted},
		{"a toolchain's name that it lacks, on the repository's module that reads a name raw", "Lean.X", map[string]string{"lakefile.toml": linux + "[[lean_lib]]\nname = \"Lean.X\"\n", "Lean/X.lean": raw}, nil, unknown},
		{"a toolchain's name that it lacks, on a package's module", "Std.X.Y", named("Std.X", "Std/X/Y.lean", plain), nil, counted},
		{"a toolchain's name that it lacks, on a package's module that reads a name raw", "Std.X.Y", named("Std.X", "Std/X/Y.lean", raw), nil, unknown},
		{"a module that the toolchain and the repository have", "Std.Data.HashMap", map[string]string{"lakefile.toml": linux + "[[lean_lib]]\nname = \"Std.Data.HashMap\"\n", "Std/Data/HashMap.lean": plain}, nil, unknown},
		{"a module that the toolchain and a package have", "Lake.Toml.Load", named("Lake.Toml", "Lake/Toml/Load.lean", plain), nil, unknown},
		{"a module that the toolchain and the repository have, and another import", "Lean", map[string]string{"Std/Data/HashMap.lean": plain}, nil, unknown},
		{"a module that the toolchain and a package have, and another import", "Lean", named("B", "Std.lean", plain), nil, unknown},
		{"a toolchain's module that a library claims and lacks", "Std.Data.HashMap", map[string]string{"lakefile.toml": linux + "[[lean_lib]]\nname = \"Std\"\nsrcDir = \"a\"\n"}, nil, unknown},
		{"a toolchain's module beside a library that claims others", "Lean", map[string]string{"lakefile.toml": linux + "[[lean_lib]]\nname = \"Std\"\nsrcDir = \"a\"\n"}, nil, counted},
		{"a link with a name of the toolchain's", "Lean", map[string]string{"Init": linkTo + "Linux"}, nil, unknown},
		{"a link to a file with a name of the toolchain's", "Lean", map[string]string{"Std.lean": linkTo + "Linux.lean"}, nil, unknown},
		{"a link with a name of the toolchain's in a directory that no library reads", "Lean", map[string]string{"doc/Init": linkTo + "Linux"}, nil, counted},
		{"a module of the toolchain's in a directory that no library reads", "Lean", map[string]string{"doc/Std/Data/HashMap.lean": plain, "Lean/README.md": "a\n"}, nil, counted},
		{"a toolchain that the merge changes", "Lean", nil, map[string]string{"lean-toolchain": "a\n"}, proofFile{OldPath: path, NewPath: path, Status: "modified", Before: countOf(1)}},
		{"a raw name that the merge adds below", "Linux.B", map[string]string{"Linux/B.lean": plain}, map[string]string{"Linux/B.lean": raw},
			proofFile{OldPath: path, NewPath: path, Status: "modified", Before: countOf(1)}},
		{"a raw name that the merge removes below", "Linux.B", map[string]string{"Linux/B.lean": raw}, map[string]string{"Linux/B.lean": plain},
			proofFile{OldPath: path, NewPath: path, Status: "modified", After: countOf(0)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			before, after := map[string]string{path: importing(row.module, 1)}, map[string]string{path: importing(row.module, 0)}
			maps.Copy(before, row.files)
			maps.Copy(after, row.after)
			h := newProofHistory(t, proofRepo, before)
			evidence := "declarations_incomplete"
			if row.want.Complete == 1 {
				evidence = "declarations_complete"
			}
			files := []proofFile{row.want}
			if text, changed := row.after["Linux/B.lean"]; changed {
				module := proofFile{OldPath: "Linux/B.lean", NewPath: "Linux/B.lean", Status: "modified"}
				if text == raw {
					module.Before = countOf(0)
				} else {
					module.After = countOf(0)
				}
				files = append([]proofFile{module}, files...)
			}
			wantProofs(t, h.only(3, h.landed("Prove A (#5)", after)), evidence, files...)
		})
	}
}

func TestGitFactsRecordsNoFallingCountFromAnImportedCommandsName(t *testing.T) {
	t.Parallel()
	const path, added = "Linux/lib/a/A/Proof.lean", "Linux/lib/b/B/Proof.lean"
	for grammar, certain := range map[string]bool{"rawIdent": false, "«rawIdent»": false, "Lean.Parser.«rawIdent»": false, "Lean.«Parser».rawIdent": false, "«Lean».«Parser».«rawIdent»": false,
		"ident": true, "«ident»": true, "Lean.Parser.«a.rawIdent»": true} {
		for module, files := range map[string]map[string]string{"Linux.Observe": {}, "Linux.Top": {"Linux/Top.lean": "import Linux.Middle\n", "Linux/Middle.lean": "import Linux.Observe\n"}} {
			for name, count := range map[string]uint32{"sorry": 1, "«sorry»": 0} {
				t.Run(grammar+" through "+module+" of "+name, func(t *testing.T) {
					t.Parallel()
					before := map[string]string{path: "import " + module + "\nobserve " + name + "\n", "Linux/Observe.lean": "import Lean\nopen Lean Parser\nelab \"observe \" " + grammar + " : command => pure ()\n"}
					maps.Copy(before, files)
					h := newProofHistory(t, proofRepo, before)
					sha := h.landed("Rename a name (#5)", map[string]string{path: "import " + module + "\nobserve done\n", added: "import " + module + "\ntheorem b : q := trivial\n"})
					evidence, files := "declarations_incomplete", []proofFile{{OldPath: path, NewPath: path, Status: "modified"}, {NewPath: added, Status: "added"}}
					if certain {
						files[0].After, files[1].After, files[1].Complete = countOf(0), countOf(0), 1
						if count == 0 {
							evidence = "declarations_complete"
							files[0].Before, files[0].Complete = countOf(0), 1
						}
					}
					wantProofs(t, h.only(3, sha), evidence, files...)
				})
			}
		}
	}
}

func TestGitFactsRecordsNoFallingCountFromAParserInTheClosure(t *testing.T) {
	t.Parallel()
	const path = "Linux/lib/a/A/Proof.lean"
	const reader = "fun c s => Lean.Parser.identFnAux s.pos none .anonymous c s"
	const observe = "syntax \"observe \" observeArg : command\n"
	typed := func(name string) string {
		return "import Lean\nopen Lean Parser\ndef observeArg : " + name + " := { fn := " + reader + " }\n" + observe
	}
	for _, row := range []struct {
		name, module string
		files        map[string]string
		certain      bool
	}{
		{"a type", typed("Lean.Parser.Parser"), nil, false},
		{"a type in parentheses", typed("(Lean.Parser.Parser)"), nil, false},
		{"an escaped type in parentheses", typed("(Lean.«Parser».«Parser»)"), nil, false},
		{"a type in three parentheses", typed("(((Lean.Parser.Parser)))"), nil, false},
		{"a constructor and no type", "import Lean\ndef observeArg := Lean.Parser.Parser.mk {} (" + reader + ")\n" + observe, nil, false},
		{"another parser's record and no type", "import Lean\ndef observeArg := { Lean.Parser.identNoAntiquot with fn := " + reader + " }\n" + observe, nil, false},
		{"a function of its own and no type", "import Lean\ndef p := " + reader + "\ndef observeArg := Lean.Parser.Parser.mk {} p\n" + observe, nil, false},
		{"a type inside the record", "import Lean\ndef observeArg := { fn := " + reader + " : Lean.Parser.Parser }\n" + observe, nil, false},
		{"another module's name for the type", "import Linux.Alias\ndef observeArg : P := { fn := f }\n" + observe,
			map[string]string{"Linux/Alias.lean": "import Lean\nabbrev P := Lean.Parser.Parser\n"}, false},
		{"another module's name for another's name for the type", "import Linux.Alias\ndef observeArg : Q := { fn := f }\n" + observe,
			map[string]string{"Linux/Alias.lean": "import Linux.Type\nabbrev Q := P\n", "Linux/Type.lean": "import Lean\nabbrev P := Lean.Parser.Parser\n"}, false},
		{"a namespace that is open for one definition", "import Lean\nopen Lean.Parser in\ndef observeArg : Parser := { fn := " + reader + " }\n" + observe, nil, false},
		{"an exported type", "import Lean\nexport Lean.Parser (Parser)\ndef observeArg : Parser := { fn := " + reader + " }\n" + observe, nil, false},
		{"another module's exported type", "import Linux.Alias\ndef observeArg : Parser := { fn := f }\n" + observe,
			map[string]string{"Linux/Alias.lean": "import Lean\nexport Lean.Parser (Parser)\n"}, false},
		{"another module's macro that opens the namespace", "import Linux.Alias\nreaders\ndef observeArg : Parser := { fn := f }\n" + observe,
			map[string]string{"Linux/Alias.lean": "import Lean\nmacro \"readers\" : command => `(open Lean Parser)\n"}, false},
		{"a part of the toolchain's grammar that takes a raw name", "import Lean\nsyntax \"observe \" Lean.Parser.Command.eraseAttr : command\n", nil, false},
		{"a part of the toolchain's grammar that reads the text of a comment", "import Lean\nsyntax \"observe \" Lean.Parser.Command.commentBody : command\n", nil, false},
		{"a private part of the toolchain's grammar", "import Lean\nopen private skipUntilWs from Lean.Parser.Command\nsyntax \"observe \" skipUntilWs : command\n", nil, false},
		{"a reserved placeholder", "import Lean\nsyntax \"observe \" \"sorry\" : command\n", nil, false},
		{"a placeholder that is not reserved", "import Lean\nsyntax \"observe \" &\"sorry\" : command\n", nil, false},
		{"a plain name", "import Lean\nsyntax \"observe \" ident : command\n", nil, true},
		{"a plain name in a file that opens the namespace and parses a text", "import Lean\nopen Lean Parser Elab\nsyntax \"observe \" ident : command\ndef a := Parser.runParserCategory b `term c\n", nil, true},
		{"a parser type of the repository's own", "import Linux.Alias\ndef a : (Parser Head) := Parser.mk b\nsyntax \"observe \" ident : command\n",
			map[string]string{"Linux/Alias.lean": "import Lean\nstructure Parser (a : Type) where\n  run : a\n"}, true},
		{"a type in a comment and a string", "import Lean\nopen Lean\n/- : Lean.Parser.Parser -/ def a := \"Lean.Parser.identFnAux\" -- rawIdent\nsyntax \"observe \" ident : command\n", nil, true},
		{"a module named as the type", "import Lean.Parser\nimport Linux.Parser.Parser\nsyntax \"observe \" ident : command\n", map[string]string{"Linux/Parser/Parser.lean": "import Lean\n"}, true},
	} {
		for module, between := range map[string]map[string]string{"Linux.Observe": nil, "Linux.Top": {"Linux/Top.lean": "import Linux.Middle\n", "Linux/Middle.lean": "import Linux.Observe\n"}} {
			t.Run(row.name+" through "+module, func(t *testing.T) {
				t.Parallel()
				before := map[string]string{path: "import " + module + "\nobserve sorry\n", "Linux/Observe.lean": row.module}
				maps.Copy(before, row.files)
				maps.Copy(before, between)
				h := newProofHistory(t, proofRepo, before)
				sha := h.landed("Rename a name (#5)", map[string]string{path: "import " + module + "\nobserve done\n"})
				evidence, want := "declarations_incomplete", proofFile{OldPath: path, NewPath: path, Status: "modified"}
				if row.certain {
					want.After = countOf(0)
				}
				wantProofs(t, h.only(3, sha), evidence, want)
			})
		}
	}
}

const exampleParser = "inductive Parser\n  | empty\n  | payload (n : Nat)\n"
const exampleParserWidth = "def Parser.width : Parser → Nat\n  | .empty => 0\n  | .payload n => n\n"

func TestLeanParserTypeInItsOwnNamespace(t *testing.T) {
	t.Parallel()
	const prefix = "import Lean\nnamespace Demo.Src\n"
	const parser, entry = exampleParser, exampleParserWidth
	for _, row := range []struct {
		name, text, declaration string
	}{
		{"repository_inductive", parser + entry, "Demo.Src.Parser.width"},
		{"repository_structure", "structure Parser where\n  value : Nat\ndef read : Parser := sorry\n", "Demo.Src.read"},
		{"repository_class", "class Parser where\n  value : Nat\ndef read : Parser := sorry\n", "Demo.Src.read"},
		{"nested_namespace", "namespace Nested\n" + parser + entry + "end Nested\n", "Demo.Src.Nested.Parser.width"},
		{"earlier_open_Lean", parser + "section\nopen Lean\nend\n" + entry, ""},
		{"open_Lean_Parser", parser + "open Lean.Parser\n" + entry, ""},
		{"open_Lean", parser + "open Lean\n" + entry, ""},
		{"wrapped_open_Lean", parser + "open Lean in\n" + entry, ""},
		{"wrapped_open_Lean_Parser", parser + "open Lean.Parser in\n" + entry, ""},
		{"selective_open_Lean", parser + "open Lean (Parser)\n" + entry, ""},
		{"renamed_open_Lean_Parser", parser + "open Lean.Parser renaming Parser → Engine\n" + entry, ""},
		{"export", "export Lean.Parser (Parser)\n" + entry, ""},
		{"export_with_a_declaration", parser + "export Lean.Parser (Parser)\n" + entry, ""},
		{"abbrev", "abbrev Parser := Lean.Parser.Parser\n" + entry, ""},
		{"def_alias", "def Parser := Lean.Parser.Parser\n" + entry, ""},
		{"fully_qualified", parser + "def parse : Lean.Parser.Parser := sorry\n", ""},
		{"rooted_Lean", parser + "def parse : _root_.Lean.Parser.Parser := sorry\n", ""},
		{"parenthesized", parser + "def parse : (((Lean.«Parser».«Parser»))) := sorry\n", ""},
		{"bare_unknown", entry, ""},
		{"applied_repository_type", "inductive Parser (α : Type) where\n  | item (value : α)\nnamespace Reader\ndef read : Parser Nat := .item 1\nend Reader\n", "Demo.Src.Reader.read"},
		{"unknown_applied_type", "def read : Other.Parser Nat := sorry\n", "Demo.Src.read"},
		{"local_name", parser + "def read (Parser : Type) : Parser := sorry\n", ""},
		{"forward_declaration", entry + parser, ""},
		{"enclosing_namespace_only", parser + "namespace Nested\n" + entry + "end Nested\n", ""},
		{"closed_namespace", "namespace Nested\n" + parser + "end Nested\n" + entry, ""},
		{"private_type", "private " + parser + entry, ""},
		{"inline_private_type", "namespace Nested private " + parser + entry + "end Nested\n", ""},
		{"command_quotation", parser + "def quoted := `(command| def read : Parser := .empty)\n", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := readLean([]byte(prefix+row.text+"end Demo.Src\n"), nil)
			if row.declaration == "" {
				if !got.raw || got.certain {
					t.Fatalf("raw = %t, certain = %t; want raw and uncertain", got.raw, got.certain)
				}
				return
			}
			if got.raw || !got.certain || len(got.declarations) == 0 {
				t.Fatalf("raw = %t, certain = %t, declarations = %v; want a certain %s", got.raw, got.certain, got.declarations, row.declaration)
			}
			decl := got.declarations[len(got.declarations)-1]
			if decl.Kind != "def" || describeDeclarationName(decl.Name) != row.declaration {
				t.Errorf("last declaration = %s %s; want def %s", decl.Kind, describeDeclarationName(decl.Name), row.declaration)
			}
		})
	}
}

func TestLeanParserTypeInLeanNamespace(t *testing.T) {
	t.Parallel()
	for namespace, annotation := range map[string]string{"Lean": "Parser.Parser", "Lean.Parser": "Parser"} {
		t.Run(namespace, func(t *testing.T) {
			text := "import Lean\nnamespace " + namespace + "\ndef chosen : " + annotation + " := sorry\nend " + namespace + "\n"
			if got := readLean([]byte(text), nil); !got.raw || got.certain {
				t.Errorf("raw = %t, certain = %t; want raw and uncertain", got.raw, got.certain)
			}
		})
	}
}

func TestLeanParserTypeThroughRepositoryImports(t *testing.T) {
	t.Parallel()
	const source = "Demo/Definition.lean"
	const mounted = "Demo/Consumer.lean"
	const sourceName = "Demo.Definition"
	const mountedName = "Demo.Consumer"
	const namespace = "Demo.Src"
	const parser = "namespace " + namespace + "\n" + exampleParser
	const closeSource = "end " + namespace + "\n"
	const parse = "namespace Demo.Init\nopen Std Demo.Core Demo.Core.Bits\n\ndef run (k : Nat) : Config → Src.Parser\n  | .ready _ n => .payload (n + k)\n  | .idle .. | .pending => .empty\n\nend Demo.Init\n"
	for _, row := range []struct {
		name, imports, source, parse string
		certain                      bool
	}{
		{"relative_repository_type", sourceName, parser + exampleParserWidth + closeSource, parse, true},
		{"transitive_import", "Demo.Middle", parser + exampleParserWidth + closeSource, parse, true},
		{"rooted_repository_type", sourceName, parser + closeSource, strings.Replace(parse, "Src.Parser", "_root_."+namespace+".Parser", 1), true},
		{"rooted_reference_with_only_a_relative_match", sourceName, parser + closeSource, strings.Replace(parse, "Src.Parser", "_root_.Src.Parser", 1), false},
		{"unimported_type", "Lean", parser + closeSource, parse, false},
		{"no_Parser_in_namespace", sourceName, "namespace " + namespace + "\ninductive Other | sample\n" + closeSource, parse, false},
		{"export_in_consumer", sourceName, parser + closeSource, strings.Replace(parse, "open Std", "export Lean.Parser (Parser)\nopen Std", 1), false},
		{"export_in_import", sourceName, "namespace " + namespace + "\nexport Lean.Parser (Parser)\n" + closeSource, parse, false},
		{"export_collides_with_declaration", sourceName + " Demo.Alias", parser + closeSource, parse, false},
		{"closer_export", sourceName + " Demo.Closer", parser + closeSource, parse, false},
		{"another_export_collides", sourceName + " Demo.OtherExport", parser + closeSource, parse, false},
		{"closer_definition", sourceName + " Demo.CloserDef", parser + closeSource, parse, false},
		{"local_prefix", sourceName, parser + closeSource, strings.Replace(parse, "(k : Nat)", "(Src : Config) (k : Nat)", 1), false},
		{"abbrev_in_import", sourceName, "namespace " + namespace + "\nabbrev Parser := Lean.Parser.Parser\n" + closeSource, parse, false},
		{"def_in_import", sourceName, "namespace " + namespace + "\ndef Parser := Lean.Parser.Parser\n" + closeSource, parse, false},
		{"export_in_transitive_import", "Demo.Middle", "namespace " + namespace + "\nexport Lean.Parser (Parser)\n" + closeSource, parse, false},
		{"private_type_in_import", sourceName, strings.Replace(parser, "inductive", "private inductive", 1) + closeSource, parse, false},
		{"non_plain_module", sourceName, parser + closeSource, parse, false},
		{"pinned_package", "Iris", parser + closeSource, strings.Replace(parse, "Src.Parser", "Iris.Parser", 1), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := map[string]string{
				source:             "import Lean\n" + row.source,
				mounted:            "import " + strings.Join(strings.Fields(row.imports), "\nimport ") + "\n" + row.parse,
				"Demo/Middle.lean": "import " + sourceName + "\n",
				"Demo/Alias.lean":  "import Lean\nnamespace " + namespace + "\nexport Lean.Parser (Parser)\n" + closeSource,
				"Demo/Closer.lean": "import Lean\nnamespace Demo.Init.Src\nexport Lean.Parser (Parser)\n",
				"Demo/OtherExport.lean": "namespace AliasType\ninductive Parser | other\nend AliasType\nnamespace " +
					namespace + "\nexport AliasType\n  (Parser)\n" + closeSource,
				"Demo/CloserDef.lean": "namespace Demo.Init.Src\ndef Parser := Nat\n",
			}
			m := &leanModules{
				files:     map[string]string{},
				libraries: []lakeLibrary{{dir: ".", module: "Demo"}},
				toolchain: map[string]bool{"Lean": true},
				audited:   map[string]leanScope{"Iris": {}},
				sources:   map[string]*leanModule{},
				scopes:    map[string]*leanScope{},
				read: func(names, _ []string) ([][]byte, error) {
					texts := make([][]byte, len(names))
					for i, name := range names {
						texts[i] = []byte(files[name])
					}
					return texts, nil
				},
			}
			for file := range files {
				m.files[file] = file
			}
			if row.name == "non_plain_module" {
				files[source] = "module\npublic import Lean\n" + row.source
			}
			if err := m.load(); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(m.sources[m.files[mounted]].imports, " "); got != row.imports {
				t.Fatalf("mounted module imports %q, want %q", got, row.imports)
			}
			if got := m.scope(mountedName).unknown; (got == "") != row.certain {
				t.Errorf("import closure reports %q; want certain = %t", got, row.certain)
			}
			if row.name == "relative_repository_type" {
				t.Run("auditing_pinned_packages", func(t *testing.T) {
					m.auditPackages = true
					clear(m.scopes)
					if got := m.scope(mountedName).unknown; got == "" {
						t.Error("pinned package declarations should leave qualified Parser annotations raw")
					}
				})
			}
		})
	}
}

func TestGitFactsReadsRepositoryParserDefinitionsOnChangedSide(t *testing.T) {
	t.Parallel()
	const parser = "Linux/ParserType.lean"
	const path = "Linux/UseParser.lean"
	h := newProofHistory(t, proofRepo, map[string]string{
		parser: "namespace Linux.LibraryTypes\ninductive Parser | start\nend Linux.LibraryTypes\n",
		path:   "import Linux.ParserType\nnamespace Linux.Use\ndef parse : LibraryTypes.Parser := sorry\nend Linux.Use\n",
	})
	sha := h.landed("Implement parse", map[string]string{
		path: "import Linux.ParserType\nnamespace Linux.Use\ndef parse : LibraryTypes.Parser := .start\nend Linux.Use\n",
	})
	row := h.only(3, sha)
	wantProofs(t, row, "declarations_complete", proofFile{OldPath: path, NewPath: path, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1})
	name := "Linux.Use.parse"
	want := []sideDeclaration{
		{Side: "before", sourceDeclaration: sourceDeclaration{Kind: "def", Name: &name, Count: 1}},
		{Side: "after", sourceDeclaration: sourceDeclaration{Kind: "def", Name: &name}},
	}
	if len(row.Files) == 1 && !reflect.DeepEqual(row.Files[0].Declarations, want) {
		t.Errorf("declarations = %+v; want %+v", row.Files[0].Declarations, want)
	}
}

func TestLeanGrammarReadsAParserWhereverItIsNamed(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		"def a : (Lean.Parser.Parser) := b":                                              true,
		"def a : Array Lean.Parser.Parser := b":                                          true,
		"def a (b : Nat × Lean.Parser.Parser) := c":                                      true,
		"structure A extends Lean.Parser.Parser":                                         true,
		"def a := (b : _root_.Lean.Parser.Parser)":                                       true,
		"def a := Lean.Parser.Parser.mk {} b":                                            true,
		"def a := @Lean.Parser.Parser.fn b":                                              true,
		"open Lean\ndef a : Parser.Parser := b":                                          true,
		"open Lean\ndef a := Parser.Parser.mk {} b":                                      true,
		"open Lean Parser\ndef a := [(b : Parser)]":                                      true,
		"open Lean Parser\ndef a := Parser.mk {} b":                                      true,
		"open Lean Parser def a : Parser := b":                                           true,
		"open Lean Parser in def a : Parser := b":                                        true,
		"def a : open Lean.Parser in Parser := b":                                        true,
		"open «Lean» «Parser»\ndef a : («Parser») := b":                                  true,
		"open Lean\n  Parser\ndef a : Parser := b":                                       true,
		"open Lean.Parser renaming Parser → P\ndef a : P := b":                           true,
		"open Lean.Parser hiding Parser":                                                 true,
		"open Lean.Parser (Parser)":                                                      true,
		"open Lean.Parser.Parser\ndef a := mk {} b":                                      true,
		"open Lean Parser Parser\ndef a := mk {} b":                                      true,
		"open Lean.Parser\nopen Parser\ndef a := mk {} b":                                true,
		"namespace Lean.Parser\ndef a : Parser := b":                                     true,
		"namespace Lean\nnamespace Parser\ndef a : (Parser) := b":                        true,
		"namespace A\nexport Lean.Parser (Parser)\nend A":                                true,
		"def Lean.Parser.a : (Parser) := b":                                              true,
		"def a := `(open Lean.Parser)":                                                   true,
		"def a := mkConst ``Lean.Parser.Parser":                                          true,
		"def a := mkConst `Lean.Parser.identFnAux":                                       true,
		"def a := (b : ParserFn)":                                                        true,
		"def a := ParserFn.run b":                                                        true,
		"def a (b : ParserState) := c":                                                   true,
		"def a := b >> (takeWhileFn c)":                                                  true,
		"def a := Lean.Parser.satisfyFn b":                                               true,
		"def a := Lean.Parser.many ⟨{}, b⟩":                                              true,
		"open Lean\ndef a := Parser.withAntiquot ⟨{}, b⟩ c":                              true,
		"open Lean Parser\ndef a := many ⟨{}, b⟩":                                        true,
		"namespace Lean.Parser.A\ndef a := many ⟨{}, b⟩":                                 true,
		"def Lean.Parser.a := many ⟨{}, b⟩":                                              true,
		"def a := Lean.Parser.Term.matchAlts ⟨{}, b⟩":                                    true,
		"open Lean Parser\ndef a := { ident with fn := b }":                              true,
		"def a := { Lean.Parser.Term.hole with fn := b }":                                true,
		"def a := { Lean.Parser.Term.hole with fn c s := b }":                            true,
		"def a := { b with «fn» := c }":                                                  true,
		"def a := { b with 2 := c }":                                                     true,
		"def a := { b with 1 := c, 12 := d }":                                            true,
		"def a := { b with c := 2, d := 1 }":                                             false,
		"def a := { b := 2 }\ndef c : 2 = 1 := by decide":                                false,
		"initialize Lean.Parser.categoryParserFnRef.set a":                               true,
		"open Lean Parser\ninitialize categoryParserFnRef.set a":                         true,
		"def a := builtinParserCategoriesRef.modify b":                                   true,
		"def a := { Lean.Parser.Term.hole with\n  info := {}\n  fn := b }":               true,
		"def a := { Lean.Parser.Term.hole with info := {}, fn := b }":                    true,
		"open Lean.Parser.Command\nsyntax \"a \" eraseAttr : command":                    true,
		"attribute [command_parser] a":                                                   true,
		"attribute [local command_parser] a":                                             true,
		"attribute [simp, scoped «term_parser» 100] a":                                   true,
		"initialize registerBuiltinDynamicParserAttribute `a_parser `a":                  true,
		"syntax \"a \" Lake.Toml.keyval : command":                                       true,
		"open Lean Parser":                                                               false,
		"open Lean Parser Elab\nopen Lean.Meta\ndef a := Parser.parseHeader b":           false,
		"open Lean Parser.Tactic in\nsyntax \"a \" many1(ident) (location)? : b":         false,
		"open Lean Parser\nsyntax \"a \" many1(ident) : term":                            false,
		"open Lean Parser\ndef a | .node _ b => b":                                       false,
		"open Lean\ndef many := 1\ndef a := many":                                        false,
		"open Lean\ndef a := b.isOfKind ``Lean.Parser.Term.matchAlts":                    false,
		"open Lean\ndef a (fn : Nat → Nat) := (fn 1)":                                    false,
		"structure Parser (a : Type) where\n  fn : a\ndef b : (Parser c) := { fn := d }": false,
		"def a : X.Parser b := X.Parser.mk c\nopen Lean":                                 false,
		"def a := many (b.next c) error":                                                 false,
		"open Lean Parser" + strings.Repeat(" A Term", 40) + "\ndef a := matchAlts":      true,
		"open Lean.Parser.Tactic\ndef a := f many ctor":                                  false,
		"open Lean Parser\nopen Command\nsyntax \"a \" eraseAttr : command":              true,
		"open Lean Parser\ndef a | `(tactic| f $x:ident $y:many) => b":                   false,
		"open Lean Parser\ndef a | `(tactic| f $x:ident) => x many":                      true,
		"open Lean Parser.Term\ndef a := { hole with fn := b }":                          true,
		"open Lean Parser.Term\ndef a : type_of% hole := ⟨b, c⟩":                         true,
		"def a | `(term| f $x:Lean.Parser.Term.hole) => b":                               false,
		"def a := `(def b : Lean.Parser.Parser := c)":                                    true,
		"open Lean Parser\ndef a := `(def b : Parser := c)":                              true,
		"@[tactic Lean.Parser.Tactic.exact] def a := b":                                  false,
		"attribute [local tactic Lean.Parser.Term.proj] a\ndef b := c":                   false,
		"@[a Lean.Parser.many] def a := b":                                               true,
		"@[a Lean.Parser.Parser] def a := b":                                             true,
		"attribute [simp] a\ndef b := [Lean.Parser.Term.hole]":                           true,
		"def a := (Lean.Parser.ident.fn)":                                                true,
		"def a := Lean.Parser.Term.hole.info":                                            true,
		"namespace A.Parser\ndef a : Parser B := Parser.run b\nend A.Parser":             false,
		"def a : (Parser) := b":                                                          true,
		"def a : ((Parser b)) := c":                                                      false,
		"instance : Monad (Parser) := b":                                                 false,
		"namespace Lean.Parser.Term\ndef a := matchAlts b":                               true,
		"namespace Lean\nnamespace Parser\ndef a := b":                                   false,
		"open _root_.Lean.Parser\ndef a := many b":                                       true,
		"open Lean\ndef a := [Parser]":                                                   true,
		"def a := open Lean in Parser":                                                   true,
		"def a := `(open Lean)":                                                          true,
		"def a := `(open Foo)":                                                           false,
		"open Lean Parser\ndef a (b : many c = d) := e":                                  true,
		"def a := identFnAux b":                                                          true,
		"def a := Lean.Parser.identNoAntiquot":                                           true,
		"syntax \"a \" (Lean.Parser.Tactic.location)? : tactic":                          false,
		"section\nend\nnamespace Lean.Parser.Term\ndef a := matchAlts b":                 true,
		"def a := f (b).end Lean.Parser.many":                                            true,
		"namespace Lean.Parser.Term\nend Lean.Parser.Term":                               false,
		"namespace Lean.Parser.Tactic.A\ndef a := (b)\nend Lean.Parser.Tactic.A":         false,
		"def a := { b with toC.fn := c }":                                                true,
		"syntax \"a\" Lean.Parser.Command.commentBody : b":                               true,
		"syntax \"a\" Lean.Parser.Command.versoCommentBody : b":                          true,
		"syntax \"a\" Lean.Parser.Command.docCommentOpen : b":                            true,
		"open Lean.Parser.Command\nsyntax \"a\" skipUntilWs : b":                         true,
		"open Lean Parser Command\nsyntax \"a\" skipUntilWsOrDelim : b":                  true,
		"open Lean.Parser\ndef a := Command.skipUntil b":                                 true,
		"syntax (Lean.Parser.Command.docComment)? \"a\" : b":                             false,
		"open private a from B":                                                          true,
		"open /- b -/ private a in b":                                                    true,
		"export private a from B":                                                        true,
		"open «private» A":                                                               false,
		"open Lean\nprivate def a := b":                                                  false,
		"export Lean (Name)\nprivate def a := b":                                         false,
		"/- open private a -/ def a := \"open private a\"":                               false,
		"def a : type_of% b := c":                                                        false,
		"def a := { b with c := d }\ndef e (fn : F) := fn":                               false,
		"def a := «Lean.Parser.Parser»":                                                  false,
	} {
		if got := readLean([]byte("import Lean\n"+text+"\n"), nil); got.raw != want || got.certain == want {
			t.Errorf("%q reads raw text = %v, certain = %v; want %v, %v", text, got.raw, got.certain, want, !want)
		}
	}
}

func TestGitFactsRecordsNoFallingCountWhereAModuleCanRewriteThePlaceholder(t *testing.T) {
	t.Parallel()
	const path = "Linux/lib/a/A/Proof.lean"
	const byTactic, byTerm = "theorem a : True := by sorry\n", "theorem a : True := sorry\n"
	const tacticMacro = "macro_rules | `(tactic| sorry) => `(tactic| rfl)\n"
	for _, row := range []struct {
		name, module, before, after string
		certain                     bool
	}{
		{"a macro over the tactic", tacticMacro, byTactic, "theorem a : True := by rfl\n", false},
		{"a macro over the term", "macro_rules | `(term| sorry) => `(term| True.intro)\n", byTerm, "theorem a : True := True.intro\n", false},
		{"a macro over the other tactic", "macro_rules | `(tactic| admit) => `(tactic| rfl)\n", "theorem a : True := by admit\n", "theorem a : True := by rfl\n", false},
		{"an elaborator over the tactic", "elab_rules : tactic | `(tactic| sorry) => return\n", byTactic, "theorem a : True := by rfl\n", false},
		{"an elaborator over the term", "elab_rules : term | `(sorry) => return b\n", byTerm, "theorem a : True := True.intro\n", false},
		{"a macro over the term, resolved early", "macro_rules | ``(sorry) => ``(True.intro)\n", byTerm, "theorem a : True := True.intro\n", false},
		{"a macro that gives a placeholder, resolved early", "macro \"replacement\" : term => ``(sorry)\n", byTerm, "theorem a : True := True.intro\n", false},
		{"a quotation, resolved early", "def b := ``(sorry)\n", byTerm, "theorem a : True := True.intro\n", false},
		{"a quotation of a command", "def b := `(theorem c : True := sorry)\n", byTerm, "theorem a : True := True.intro\n", false},
		{"a quotation of two tactics", "def b := `(tactic| skip; sorry)\n", byTactic, "theorem a : True := by rfl\n", false},
		{"a quotation of a category of its own", "declare_syntax_cat step\ndef b := `(step| sorry)\n", byTactic, "theorem a : True := by rfl\n", false},
		{"a quotation in another", "def b := `(f $(← ``(g sorry)))\n", byTerm, "theorem a : True := True.intro\n", false},
		{"a node of the kind", "def b := mkNode ``Lean.Parser.Term.sorry #[c]\n", byTerm, "theorem a : True := True.intro\n", false},
		{"a node of the kind, by a plain name", "def b := mkNode `Lean.Parser.Term.sorry #[c]\n", byTerm, "theorem a : True := True.intro\n", false},
		{"a macro of the kind, in backticks", "@[macro ``Lean.Parser.Tactic.tacticSorry] def b : Macro := c\n", byTactic, "theorem a : True := by rfl\n", false},
		{"a tactic of the kind", "@[tactic Lean.Parser.Tactic.tacticSorry] def b : Tactic := c\n", byTactic, "theorem a : True := by rfl\n", false},
		{"a term elaborator of the kind", "@[term_elab Lean.Parser.Term.sorry] def b : TermElab := c\n", byTerm, "theorem a : True := True.intro\n", false},
		{"a tactic of the kind, given later", "attribute [tactic Lean.Parser.Tactic.tacticSorry] b\n", byTactic, "theorem a : True := by rfl\n", false},
		{"a macro over another tactic", "macro_rules | `(tactic| trivial) => `(tactic| rfl)\n@[tactic Lean.Parser.Tactic.exact] def b : Tactic := c\n", byTactic, "theorem a : True := by rfl\n", true},
		{"the text in a comment and a string", "/- " + tacticMacro + " -/\ndef b := \"`(tactic| sorry) ``(sorry) Lean.Parser.Tactic.tacticSorry\" -- ``(sorry) ``Lean.Parser.Term.sorry\n", byTactic, "theorem a : True := by rfl\n", true},
	} {
		for _, where := range []string{"imported", "imported through another", "in the file", "not imported"} {
			t.Run(row.name+", "+where, func(t *testing.T) {
				t.Parallel()
				header, before := "import Linux.Rules\n", map[string]string{"Linux/Rules.lean": "import Lean\n" + row.module}
				certain := row.certain
				switch where {
				case "imported through another":
					header, before["Linux/Top.lean"] = "import Linux.Top\n", "import Linux.Rules\n"
				case "in the file":
					header, before = "import Lean\n"+row.module, map[string]string{}
				case "not imported":
					header, certain = "import Lean\n", true
				}
				before[path] = header + row.before
				h := newProofHistory(t, proofRepo, before)
				sha := h.landed("Prove A (#5)", map[string]string{path: header + row.after})
				evidence, want := "declarations_incomplete", proofFile{OldPath: path, NewPath: path, Status: "modified"}
				if certain {
					evidence, want = "declarations_complete", proofFile{OldPath: path, NewPath: path, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1}
				}
				wantProofs(t, h.only(3, sha), evidence, want)
			})
		}
	}
}

func TestGitFactsKeepsTheCountOfTheSideThatNoModuleCanRewrite(t *testing.T) {
	t.Parallel()
	const path, rules = "Linux/lib/a/A/Proof.lean", "Linux/Rules.lean"
	const plain, rewriting = "import Lean\n", "import Lean\nmacro_rules | `(tactic| sorry) => `(tactic| rfl)\n"
	const early = "import Lean\nmacro_rules | ``(sorry) => ``(True.intro)\n"
	const sorry, proved = "import Linux.Rules\ntheorem a : True := by sorry\n", "import Linux.Rules\ntheorem a : True := by trivial\n"
	const through, throughProved = "import Linux.Top\ntheorem a : True := sorry\n", "import Linux.Top\ntheorem a : True := True.intro\n"
	const top, imports = "Linux/Top.lean", "import Linux.Rules\n"
	for _, row := range []struct {
		name            string
		before, after   map[string]string
		want, wantRules proofFile
	}{
		{"the merge adds the macro", map[string]string{path: sorry, rules: plain}, map[string]string{path: proved, rules: rewriting}, proofFile{Before: countOf(1)}, proofFile{Before: countOf(0)}},
		{"the merge removes the macro", map[string]string{path: sorry, rules: rewriting}, map[string]string{path: proved, rules: plain}, proofFile{After: countOf(0)}, proofFile{After: countOf(0)}},
		{"the merge adds a macro, resolved early, two imports away", map[string]string{path: through, top: imports, rules: plain}, map[string]string{path: throughProved, rules: early}, proofFile{Before: countOf(1)}, proofFile{Before: countOf(0)}},
		{"the merge removes a macro, resolved early, two imports away", map[string]string{path: through, top: imports, rules: early}, map[string]string{path: throughProved, rules: plain}, proofFile{After: countOf(0)}, proofFile{After: countOf(0)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newProofHistory(t, proofRepo, row.before)
			sha := h.landed("Prove A (#5)", row.after)
			row.want.OldPath, row.want.NewPath, row.want.Status = path, path, "modified"
			row.wantRules.OldPath, row.wantRules.NewPath, row.wantRules.Status = rules, rules, "modified"
			wantProofs(t, h.only(3, sha), "declarations_incomplete", row.wantRules, row.want)
		})
	}
}

func TestLeanFindsWhatCanRewriteAPlaceholder(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		"macro_rules | `(sorry) => `(True.intro)":                                    true,
		"macro_rules | `(conv| admit) => b":                                          true,
		"macro_rules\n  | `(tactic| · sorry) => b":                                   true,
		"def a := `(tactic| (first | exact b | sorry))":                              true,
		"def a := `(tacticSeq| skip; sorry)":                                         true,
		"def a := `(command| theorem b : c := by\n  sorry)":                          true,
		"def a := `(f $(b) sorry)":                                                   true,
		"def a | `(tactic| $b:tactic) => c":                                          false,
		"def a := `(tactic| exact b)\ntheorem c : d := sorry":                        false,
		"def a := ``(sorry)":                                                         true,
		"def a := ``(by admit)":                                                      true,
		"def a := ` `(sorry)":                                                        true,
		"def a := f`(sorry)":                                                         true,
		"def a := ``(f (b) (c $(d)) sorry)":                                          true,
		"def a := `(f $(← ``(g (h sorry))))":                                         true,
		"def a := ``(f $(← `(tactic| exact (h sorry))))":                             true,
		"def a := s!\"{b} {``(sorry)}\"":                                             true,
		"def a := ``(s!\"{sorry}\")":                                                 true,
		"macro_rules | ``(sorry%$b) => c":                                            true,
		"@[macro ``Lean.Parser.Tactic.tacticSorry] def a := b":                       true,
		"@[macro `Lean.Parser.Tactic.tacticAdmit] def a := b":                        true,
		"def a := mkNode ``Lean.Parser.Term.sorry #[b]":                              true,
		"def a := mkNode `Lean.Parser.Term.«sorry» #[b]":                             true,
		"def a := ``b (sorry)":                                                       false,
		"def a := ``(b)\ntheorem c : d := (sorry)":                                   false,
		"def a := ``(f (b) c) (sorry)":                                               false,
		"def a := ``sorryAx":                                                         false,
		"def a := '`' (sorry)":                                                       false,
		"/- ``(sorry) -/ def a := \"``(sorry)\" -- ``(sorry)":                        false,
		"def a := `b (sorry)":                                                        false,
		"def a := `(f b.sorry «sorry»)":                                              false,
		"def a := b.isOfKind ``Lean.Parser.Tactic.tacticSorry":                       true,
		"def a := b.isOfKind `Lean.Parser.Tactic.tacticAdmit":                        true,
		"open Lean\ndef a := b.isOfKind ``Parser.Tactic.tacticSorry":                 true,
		"open Lean.Parser.Tactic\ndef a := b.isOfKind ``tacticAdmit":                 true,
		"def a := b.isOfKind ``Lean.Parser.Term.«sorry»":                             true,
		"open Lean.Parser.Term\ndef a := b.isOfKind ``«sorry»":                       true,
		"def a := b.isOfKind ``Lean.«Parser».Term.sorry":                             true,
		"open Lean Parser.Tactic\ndef a := b.isOfKind ``Grind.sorry":                 true,
		"def a := b.isOfKind ``Lean.Parser.Tactic.Grind.grindAdmit":                  true,
		"@[term_elab «sorry»] def a := b":                                            true,
		"@[simp, macro «sorry»] def a := b":                                          true,
		"attribute [term_elab «sorry»] a":                                            true,
		"attribute [local macro tacticAdmit] a":                                      true,
		"theorem a : True := by sorry\ntheorem b : True := by admit":                 false,
		"def «sorry» := a\ndef b := f «sorry» x.sorry":                               false,
		"attribute [simp] a\ndef «sorry» := b":                                       false,
		"def a := b.isOfKind ``Lean.Parser.Tactic.exact":                             false,
		"def a := b.isOfKind ``My.Term.sorryLike":                                    false,
		"/- `(tactic| sorry) ``Lean.Parser.Term.sorry -/ def a := \"`(sorry)\" -- b": false,
	} {
		if got := readLean([]byte("import Lean\n"+text+"\n"), nil); got.rewrites != want || want && got.certain {
			t.Errorf("%q can rewrite a placeholder = %v, certain = %v; want %v", text, got.rewrites, got.certain, want)
		}
	}
}

func TestLeanFindsAPlaceholderInEachFormOfQuotation(t *testing.T) {
	t.Parallel()
	bodies := map[string]bool{"sorry": true, "by admit": true, "f (b) (c (d) sorry)": true, "$(← f (sorry))": true, "f (b)": false, "f «sorry» \"sorry\"": false}
	openings := []string{"`("}
	for _, category := range []string{
		"term", "command", "tactic", "tacticSeq", "level", "doElem", "stx", "prec", "prio", "attr", "structInstFieldDecl", "conv", "grind",
		"Lean.Parser.Tactic.tacticSeq", "termParser", "step", "«a step»",
	} {
		openings = append(openings, "`("+category+"| ", "`("+category+"|", "`("+category+"|\n  ")
	}
	for _, opening := range openings {
		for body, want := range bodies {
			for _, quoted := range []string{opening + body + ")", "`" + opening + body + ")", "`(g $(← " + opening + body + ")))", "``(g $(← " + opening + body + ")))"} {
				if got := readLean([]byte("import Lean\ndef a := "+quoted+"\ndef b := f (c)\n"), nil); got.rewrites != want {
					t.Errorf("%q can rewrite a placeholder = %v, want %v", quoted, got.rewrites, want)
				}
			}
		}
	}
}

func TestLeanModulesNameTheOneThatCanRewriteThePlaceholder(t *testing.T) {
	t.Parallel()
	m := &leanModules{
		files:     map[string]string{"A.lean": "a", "A/B.lean": "b"},
		libraries: []lakeLibrary{{dir: ".", module: "A"}},
		sources:   map[string]*leanModule{"a": {imports: []string{"A.B"}}, "b": {rewrites: true}},
		scopes:    map[string]*leanScope{},
	}
	if got, want := m.scopeOf([]string{"A"}).unknown, "module A.B can rewrite the placeholder"; got != want {
		t.Errorf("the reason for no count = %q, want %q", got, want)
	}
}

func TestLeanGrammarReadsAnEscapedNameAsThePlainOne(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, context string
		spellings     []string
		raw, certain  bool
		interpolators []string
	}{
		{"raw parser", `def p := NAME 'a'`, []string{"Lean.Parser.rawCh", "Lean.Parser.«rawCh»", "«Lean».«Parser».«rawCh»"}, true, false, nil},
		{"parser type", "def p := (NAME.mk {} f)", []string{"Lean.Parser.Parser", "Lean.«Parser».«Parser»", "«Lean».«Parser».«Parser»"}, true, false, nil},
		{"registry", "initialize NAME p", []string{"Lean.Parser.addParser", "Lean.Parser.«addParser»", "«Lean».«Parser».«addParser»"}, true, false, nil},
		{"parser attribute", "@[NAME] def p := f", []string{"term_parser", "«term_parser»"}, true, false, nil},
		{"interpolator", `syntax "note " NAME(term) : term`, []string{"interpolatedStr", "«interpolatedStr»", "Lean.«Parser».«interpolatedStr»"}, false, false, []string{"note"}},
		{"ordinary name", "def p := NAME", []string{"Library.value", "Library.«value»", "«Library».«value»", "«a rawCh»"}, false, true, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, spelling := range test.spellings {
				text := "import Lean\n" + strings.Replace(test.context, "NAME", spelling, 1) + "\n"
				got := readLean([]byte(text), nil)
				if got.raw != test.raw || got.certain != test.certain || !slices.Equal(got.interpolators, test.interpolators) {
					t.Errorf("%q: raw = %t, certain = %t, interpolators = %q, want %t, %t, %q",
						spelling, got.raw, got.certain, got.interpolators, test.raw, test.certain, test.interpolators)
				}
			}
		})
	}
}

func TestGitFactsCountsAProofFileThatHoldsNoInterpolatingWord(t *testing.T) {
	t.Parallel()
	const path, forms = "Linux/lib/a/A/Proof.lean", "syntax:max \"throwIPMError \" (interpolatedStr(term) <|> term) : term\nsyntax:max (name := a) \"throwIPMErrorAt \" term:max interpolatedStr(term) : term\n"
	for _, row := range []struct {
		name, declarations, use string
		certain                 bool
	}{
		{"no use", forms, "", true},
		{"a brace", forms, "def a := throwIPMError \"{sorry}\"\n", false},
		{"no brace", forms, "def a := throwIPMErrorAt x \"a\"\n", false},
		{"the word in a comment, a string and longer names", forms, "/- throwIPMError -/ def a := \"throwIPMError\" ++ throwIPMError' ++ x.throwIPMError ++ «throwIPMError» -- throwIPMErrorAt\n", true},
		{"no word to start the form", "syntax term interpolatedStr(term) : term\n", "", false},
		{"a name before the first word", "macro x:term \" a! \" interpolatedStr(term) : term => b\n", "", false},
		{"a word that is no name", "syntax \"⟪\" interpolatedStr(term) : term\n", "", false},
		{"a form with a name of its own", "syntax message := \"a! \" interpolatedStr(term)\n", "", false},
		{"a parser", "@[term_parser] def a := leading_parser \"a! \" >> interpolatedStr termParser\n", "", false},
		{"a macro that makes the form", "macro \"make \" x:str : command => `(\n  syntax $x interpolatedStr(term) : term)\n", "", false},
		{"a form after an attribute", "@[inherit_doc a] syntax \"throwIPMError \" interpolatedStr(term) : term\n", "def a := throwIPMError \"a\"\n", false},
		{"a form after a modifier, and no use", "private syntax \"throwIPMError \" interpolatedStr(term) : term\n", "", true},
		{"a form after a scope", "open A in\nscoped macro \"throwIPMError \" x:interpolatedStr(term) : term => `(b)\n", "def a := throwIPMError \"a\"\n", false},
		{"a quoted command that makes the form", "def a := `(command| syntax \"throwIPMError \" interpolatedStr(term) : term)\n", "", false},
		{"a pattern alone", "macro_rules | `(a $x:interpolatedStr) => `(b)\n", "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			text := func(placeholders int) string {
				return strings.Replace(proofText("A", placeholders), "import Lean", "import Linux.B", 1) + row.use
			}
			h := newProofHistory(t, proofRepo, map[string]string{path: text(1), "Linux/B.lean": "import Linux.C\n", "Linux/C.lean": "import Lean\n" + row.declarations})
			sha := h.landed("Prove A (#5)", map[string]string{path: text(0)})
			evidence, want := "declarations_incomplete", proofFile{OldPath: path, NewPath: path, Status: "modified"}
			if row.certain {
				evidence, want = "declarations_complete", proofFile{OldPath: path, NewPath: path, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1}
			}
			wantProofs(t, h.only(3, sha), evidence, want)
		})
	}
}

func TestGitFactsTakesTheAuditOfTheKeyedFilesAlone(t *testing.T) {
	t.Parallel()
	const path, script, manifest = "Linux/lib/a/A/Proof.lean", "vendor/fetch-packages.sh", "lake-manifest.json"
	const packages = `{"packages": [{"type": "path", "name": "iris", "dir": "vendor/packages/iris", "configFile": "lakefile.toml"}]}`
	for _, row := range []struct {
		name, module, use string
		files             map[string]string
		dir, also         string
		certain           bool
	}{
		{name: "the keyed files", module: "Iris.A", certain: true},
		{name: "a module that imports the package", module: "Linux.B", files: map[string]string{"Linux/B.lean": "import Iris.A\n"}, certain: true},
		{name: "another script", module: "Iris.A", files: map[string]string{script: "fetch b\n"}},
		{name: "another comment in the script, and the same pins", module: "Iris.A", files: map[string]string{script: "# b\nfetch a\n"}},
		{name: "another blank in the script, and the same pins", module: "Linux.B", files: map[string]string{script: "fetch a \n", "Linux/B.lean": "import Iris.A\n"}},
		{name: "another script and core alone", module: "Lean", files: map[string]string{script: "fetch b\n"}},
		{name: "another manifest", module: "Iris.A", files: map[string]string{manifest: packages + "\n"}, certain: true},
		{name: "no script", module: "Iris.A", files: map[string]string{script: ""}},
		{name: "another directory", module: "Iris.A", dir: "vendor/iris"},
		{name: "a module that the audit does not list", module: "Iris.D"},
		{name: "a module that reads raw text", module: "Iris.B"},
		{name: "a module with a name that needs no escape", module: "«Iris».A", certain: true},
		{name: "a module with a name that needs no escape that reads raw text", module: "Iris.«B»"},
		{name: "a module that interpolates", module: "Iris.C", certain: true},
		{name: "a module under a root of the toolchain's that the toolchain lacks", module: "Lean.Y", certain: true},
		{name: "a module that the toolchain and the package have", module: "Std.Data.HashMap", also: "Std.Data.HashMap"},
		{name: "a module that the toolchain and the package have, and another import", module: "Lean", also: "Std.Data.HashMap"},
		{name: "a module that interpolates, and its word", module: "Iris.C", use: "def a := throwIPMError \"a\"\n"},
		{name: "the repository's own library of that name", module: "Iris.A", files: map[string]string{"lakefile.toml": "[[lean_lib]]\nname = \"Iris\"\n", "Iris/A.lean": "import Lean\n"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			text := func(placeholders int) string {
				return strings.Replace(proofText("A", placeholders), "import Lean", "import "+row.module, 1) + row.use
			}
			files := map[string]string{path: text(1), script: "fetch a\n", manifest: packages}
			maps.Copy(files, row.files)
			h := newProofHistory(t, proofRepo, files)
			blob := func(text string) string {
				return fmt.Sprintf("%x", sha1.Sum(fmt.Appendf(nil, "blob %d\x00%s", len(text), text)))
			}
			h.leanAudit = &leanAudit{toolchains: []string{auditedToolchain}, toolchainModules: linuxExperimentAudit().toolchainModules, keyedBlobs: map[string]string{script: blob("fetch a\n")},
				packageDirs: map[string]string{"iris": cmp.Or(row.dir, "vendor/packages/iris")},
				modules: func() map[string]leanScope {
					return map[string]leanScope{cmp.Or(row.also, "Iris.A"): {}, "Iris.A": {}, "Iris.B": {unknown: "raw"}, "Iris.C": {interpolators: map[string]bool{"throwIPMError": true}}, "Lean.Y": {}}
				}}
			sha := h.landed("Prove A (#5)", map[string]string{path: text(0)})
			evidence, want := "declarations_incomplete", proofFile{OldPath: path, NewPath: path, Status: "modified"}
			if row.certain {
				evidence, want = "declarations_complete", proofFile{OldPath: path, NewPath: path, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1}
			}
			wantProofs(t, h.only(3, sha), evidence, want)
		})
	}
}

func TestGitFactsUsesAuditedPackagesWithAnExtendedManifest(t *testing.T) {
	t.Parallel()
	const proof = "Linux/Proof.lean"
	const script = "vendor/fetch-packages.sh"
	const manifest = `{"version":"1.3.0","packages":[
		{"type":"path","name":"iris","dir":"vendor/packages/iris-lean/Iris","configFile":"lakefile.toml"},
		{"type":"path","name":"Qq","dir":"vendor/packages/quote4","configFile":"lakefile.toml"},
		{"type":"path","name":"batteries","dir":"vendor/packages/batteries","configFile":"lakefile.toml"},
		{"type":"path","name":"extra","dir":"model/extra","configFile":"lakefile.toml"}
	]}`
	const pins = "fetch the pinned packages\n"
	for _, tc := range []struct{ name, manifest, script, reason string }{
		{"audited dirs and an in-tree package", manifest, pins, ""},
		{"another Iris dir", strings.Replace(manifest, "vendor/packages/iris-lean/Iris", "vendor/iris", 1), pins,
			"the package iris is neither in the repository nor audited"},
		{"another fetch script", manifest, pins + "# changed\n",
			"the package iris is neither in the repository nor audited"},
		{"a git package", strings.Replace(manifest, `"type":"path"`, `"type":"git"`, 1), pins,
			"the package iris is not one of the repository"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const imports = "import Iris.Std.DelabRule\nimport Extra.A\n"
			h := newProofHistory(t, proofRepo, map[string]string{
				proof:                       imports + "theorem a : True := sorry\n",
				script:                      pins,
				"lake-manifest.json":        tc.manifest,
				"model/extra/lakefile.toml": "[[lean_lib]]\nname = \"Extra\"\n",
				"model/extra/Extra/A.lean":  "import Lean\n",
			})
			audit := linuxExperimentAudit()
			audit.keyedBlobs[script] = h.remote.git(h.remote.work, nil, "rev-parse", h.base+":"+script)
			h.leanAudit = &audit
			sha := h.landed("Prove A", map[string]string{proof: imports + "theorem a : True := True.intro\n", script: tc.script})
			modules, err := h.job(factsAt(3)).leanModulesAt(t.Context(), &repoRead{dir: h.remote.bare}, sha)
			if err != nil {
				t.Fatal(err)
			}
			if got := modules.scopeOf([]string{"Iris.Std.DelabRule", "Extra.A"}).unknown; got != tc.reason {
				t.Errorf("scope uncertainty = %q, want %q", got, tc.reason)
			}
			row := h.only(3, sha)
			want := proofFile{OldPath: proof, NewPath: proof, Status: "modified"}
			if tc.reason == "" {
				want.Before, want.After, want.Complete = countOf(1), countOf(0), 1
				wantProofs(t, row, "declarations_complete", want)
			} else {
				if tc.script != pins {
					want.Before = countOf(1)
				}
				wantProofs(t, row, "declarations_incomplete", want)
			}
		})
	}
}

func TestGitFactsUsesTheSharedToolchainModuleListForR26(t *testing.T) {
	t.Parallel()
	_, rest, _ := strings.Cut(leanToolchainList, "\n")
	releases, _, _ := strings.Cut(rest, "\n")
	var r24, r26 string
	if _, err := fmt.Sscanf(strings.TrimSuffix(releases, "."), "# %s and %s", &r24, &r26); err != nil {
		t.Fatalf("read the releases from leantoolchain.txt: %v", err)
	}
	const toolchainRepo = "theorem-labs/lean4:"
	wantTags := []string{toolchainRepo + r24, toolchainRepo + r26}
	audit := linuxExperimentAudit()
	if got := slices.Sorted(slices.Values(audit.toolchains)); !slices.Equal(got, wantTags) {
		t.Errorf("accepted toolchains = %q, want the audited releases %q", got, wantTags)
	}
	wantModules := map[string]bool{}
	for line := range strings.Lines(leanToolchainList) {
		if module := strings.TrimSpace(line); module != "" && !strings.HasPrefix(module, "#") {
			wantModules[module] = true
		}
	}
	// The r26 source tree contains 2,610 modules under the paths named in leantoolchain.txt.
	const auditedModuleCount = 2610
	if got := audit.toolchainModules(); len(got) != auditedModuleCount || !maps.Equal(got, wantModules) {
		t.Errorf("loaded %d toolchain modules, want the %d audited modules in leantoolchain.txt", len(got), auditedModuleCount)
	}
	const proof = "examples/IndexedWitness.lean"
	const text = `import Std.Data.TreeMap
namespace FixtureProofs
set_option maxHeartbeats 120000 in
set_option maxRecDepth 2048 in
private theorem zeroIsSelf : (0 : Nat) = 0 := rfl
theorem sampleCertificate : (0 : Nat) = 0 := zeroIsSelf
end FixtureProofs
`
	for _, tc := range []struct {
		tag     string
		counted bool
	}{
		{toolchainRepo + r26, true},
		{"theorem-labs/lean4:v4.36-r26-507b0038b8", false},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			t.Parallel()
			h := newProofHistory(t, proofRepo, nil)
			sha := h.landed("Prove A", map[string]string{
				proof:            text,
				"lean-toolchain": tc.tag + "\n",
			})
			want := proofFile{NewPath: proof, Status: "added"}
			evidence := "declarations_incomplete"
			if tc.counted {
				evidence = "declarations_complete"
				want.After, want.Complete = countOf(0), 1
			}
			got := h.only(3, sha)
			wantProofs(t, got, evidence, want)
			declarations := []sideDeclaration{}
			if tc.counted {
				reflexivity, certificate := "FixtureProofs.zeroIsSelf", "FixtureProofs.sampleCertificate"
				declarations = append(declarations,
					sideDeclaration{Side: "after", sourceDeclaration: sourceDeclaration{Kind: "theorem", Name: &reflexivity}},
					sideDeclaration{Side: "after", sourceDeclaration: sourceDeclaration{Kind: "theorem", Name: &certificate}},
				)
			}
			if len(got.Files) == 1 && !reflect.DeepEqual(got.Files[0].Declarations, declarations) {
				t.Errorf("declarations = %+v, want %+v", got.Files[0].Declarations, declarations)
			}
		})
	}
}

func TestGitFactsCountsNoProofFileOfATreeItCannotRead(t *testing.T) {
	t.Parallel()
	const path = "Linux/lib/a/A/Proof.lean"
	for object, module := range map[string]string{":other": "Lean", ":lake-manifest.json": "Lean", ":lean-toolchain": "Lean", ":lakefile.toml": "Lean", ":Linux/B.lean": "Linux.B"} {
		t.Run(object, func(t *testing.T) {
			t.Parallel()
			text := func(placeholders int) string {
				return strings.Replace(proofText("A", placeholders), "import Lean", "import "+module, 1)
			}
			h := newProofHistory(t, proofRepo, map[string]string{path: text(1), "other/a.txt": "a\n", "Linux/B.lean": "import Lean\n"})
			sha := h.landed("Prove A (#5)", map[string]string{path: text(0)})
			h.losing(h.remote.git(h.remote.work, nil, "rev-parse", sha+object))
			wantProofs(t, h.only(3, sha), "declarations_incomplete", proofFile{OldPath: path, NewPath: path, Status: "modified"})
		})
	}
}

func TestLakeLibrariesOfALakefile(t *testing.T) {
	t.Parallel()
	const linux = "[[lean_lib]]\nname = \"Linux\"\n"
	for _, row := range []struct {
		name, file, text string
		want             []lakeLibrary
	}{
		{"a table for each target", "lakefile.toml", "name = \"a-b\" # c\ndefaultTargets = [\"X\", 'Y',\n  \"Z\", # d\n]\nleanOptions = { autoImplicit = false, n = [1, 2] }\n\n[[require]]\nname = \"r\"\npath = \"../r\"\n\n" +
			linux + "globs = [\"Linux.*\"]\n\n[[lean_lib]]\nname = \"Y\"\nsrcDir = \"../y\"\nglobs = \"Q.+\"\n\n[[lean_lib]]\nname = \"Z\"\nroots = [\"R.S\", \"T\"]\n[[lean_exe]]\nname = \"e\"\nroot = \"Main\"\n[a.b]\nc.d = 1\n",
			[]lakeLibrary{{"p", "Linux"}, {"y", "Q"}, {"y", "Y"}, {"p", "R.S"}, {"p", "T"}, {"p", "Main"}}},
		{"a source directory for the package", "lakefile.toml", "srcDir = \"s\"\n" + linux + "srcDir = \"t\"\n", []lakeLibrary{{"p/s/t", "Linux"}}},
		{"a name with no quotes", "lakefile.toml", "[[lean_lib]]\nname = Linux\n", nil},
		{"a library with no name", "lakefile.toml", "[[lean_lib]]\nsrcDir = \"a\"\n", nil},
		{"a key that is set twice", "lakefile.toml", linux + "name = \"B\"\n", nil},
		{"a dotted library", "lakefile.toml", "lean_lib.name = \"A\"\n", nil},
		{"a single table", "lakefile.toml", "[lean_lib]\nname = \"A\"\n", nil},
		{"an escape", "lakefile.toml", "[[lean_lib]]\nname = \"\\u0041\"\n", nil},
		{"a string over lines", "lakefile.toml", "[[lean_lib]]\nname = \"\"\"A\"\"\"\n", nil},
		{"globs that are tables", "lakefile.toml", linux + "globs = [{ a = 1 }]\n", nil},
		{"a list that is left open", "lakefile.toml", linux + "roots = [\"A\"\n", nil},
		{"text after a value", "lakefile.toml", linux + "srcDir = \"a\" b\n", nil},
		{"two keys on a line", "lakefile.toml", linux + "srcDir = \"a\" n = 1\n", nil},
		{"an empty name", "lakefile.toml", "[[lean_lib]]\nname = \"\"\n", nil},
		{"a quoted key", "lakefile.toml", linux + "\"srcDir\" = \"a\"\n", nil},
		{"a directory outside the repository", "lakefile.toml", linux + "srcDir = \"../../a\"\n", nil},
		{"an absolute directory", "lakefile.toml", linux + "srcDir = \"/a\"\n", nil},
		{"a declaration for each target", "lakefile.lean", "-- a\nimport Lake\nopen Lake DSL\n\n/-! b -/\npackage «a-b» where\n  leanOptions := #[\n    ⟨`c, .ofBool false⟩\n  ]\n\nrequire x from \"../x\"\n\n" +
			"@[default_target]\nlean_lib Linux\n\nlean_lib Y where\n  srcDir := \"../y\"\n  globs := #[.submodules `Q, `R.S]\n\nlean_exe e where\n  root := `Main\n  supportInterpreter := true\n",
			[]lakeLibrary{{"p", "Linux"}, {"y", "Q"}, {"y", "R.S"}, {"y", "Y"}, {"p", "Main"}}},
		{"a source directory for the package in Lean", "lakefile.lean", "package a where\n  srcDir := \"s\"\nlean_lib B\n", []lakeLibrary{{"p/s", "B"}}},
		{"names that need no escape", "lakefile.lean", "package a where\n  «srcDir» := \"s\"\nlean_lib «B».«C» where\n  «srcDir» := \"t\"\nlean_lib D where\n  «roots» := #[`«E».F]\nlean_lib G where\n  «globs» := #[`H]\nlean_exe e where\n  «root» := `I\n",
			[]lakeLibrary{{"p/s/t", "B.C"}, {"p/s", "«E».F"}, {"p/s", "H"}, {"p/s", "G"}, {"p/s", "I"}}},
		{"a condition", "lakefile.lean", "package a\nmeta if b then\nlean_lib C\n", nil},
		{"a definition", "lakefile.lean", "package a\ndef b := 1\nlean_lib C\n", nil},
		{"a source directory that is computed", "lakefile.lean", "package a\nlean_lib C where\n  srcDir := d ++ \"e\"\n", nil},
		{"a source directory that starts as a string", "lakefile.lean", "package a\nlean_lib C where\n  srcDir := \"e\" ++ d\n", nil},
		{"a word after the name", "lakefile.lean", "package a\nlean_lib C d\n", nil},
		{"roots that are computed", "lakefile.lean", "package a\nlean_lib C where\n  roots := d\n", nil},
		{"braces", "lakefile.lean", "package a\nlean_lib C { srcDir := \"d\" }\n", nil},
		{"a target on its attribute's line", "lakefile.lean", "package a\n@[default_target] lean_lib C\n", nil},
		{"a name that is a string", "lakefile.lean", "package a\nlean_lib \"C\"\n", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, known := lakeLibraries("p", row.file, []byte(row.text))
			if known != (row.want != nil) || !slices.Equal(got, row.want) {
				t.Errorf("libraries = %v, known %v; want %v", got, known, row.want)
			}
		})
	}
}

func TestTheAuditOfTheLeanPackages(t *testing.T) {
	t.Parallel()
	modules := linuxExperimentAudit().modules()
	for module, want := range map[string]leanScope{"Iris.Algebra.Agree": {}, "Iris.ProofMode": {interpolators: map[string]bool{"throwIPMError": true, "throwIPMErrorAt": true}},
		"Batteries.Tactic.HelpCmd": {unknown: "module Batteries.Tactic.HelpCmd reads raw text or can rewrite the placeholder, by the audit of its package"}, "Qq": {}} {
		if got, ok := modules[module]; !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("the audit says %+v of %s, want %+v", got, module, want)
		}
	}
	checkout := t.TempDir()
	for name, text := range map[string]string{
		"iris-lean/Iris/lakefile.toml": "[[lean_lib]]\nname = \"Iris\"\n", "iris-lean/Iris/Iris/A.lean": "import Batteries.B\nimport Qq.C\n",
		"iris-lean/Iris/Iris/Std/DelabRule.lean": "def a := leading_parser b\n", "iris-lean/Iris/IrisX/D.lean": "import Lean\n",
		"batteries/lakefile.toml": "[[lean_lib]]\nname = \"Batteries\"\n", "batteries/Batteries/B.lean": "import Lean\nsyntax \"b! \" interpolatedStr(term) : term\n",
		"batteries/Batteries/E.lean": "syntax \"e \" rawIdent : term\n", "quote4/lakefile.toml": "[[lean_lib]]\nname = \"Qq\"\n", "quote4/Qq/C.lean": "import Batteries.E\n", "quote4/Qq/F.lean": "import Mathlib\n", "quote4/Qq/G.lean": "import Lean.X\n",
	} {
		file := filepath.Join(checkout, "vendor", "packages", filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	if err := auditLeanPackages(&out, checkout); err != nil {
		t.Fatal(err)
	}
	const rows = "Batteries.B b!\nBatteries.E raw\nIris.A b! raw\nIris.Std.DelabRule\nQq.C raw\nQq.F raw\nQq.G raw\n"
	if want := leanAuditMark + leanAuditDigest(rows) + "\n" + rows; out.String() != want {
		t.Errorf("audit = %q, want %q", out.String(), want)
	}
}

func TestTheAuditOfTheLeanPackagesIsOfThisScan(t *testing.T) {
	t.Parallel()
	_, audit, _ := strings.Cut(leanPackageAudit, leanAuditMark)
	digest, rows, _ := strings.Cut(audit, "\n")
	if digest != leanAuditDigest(rows) {
		t.Error("leanpackages.txt was not written by this version of the scan (lean*.go, leanparsers.txt and leantoolchain.txt), or its lines were changed by hand. " +
			"Run the audit again: vendor/fetch-packages.sh in a checkout of the audited repository, then event-jobs audit-lean-packages <checkout>, " +
			"and put all it prints in place of the lines under the header of leanpackages.txt")
	}
	for _, file := range []string{"lean.go", "leangrammar.go", "leanlake.go", "leanmodules.go", "leanpackages.go", "leanparsers.go", "leanparsers.txt", "leanplaceholders.go", "leantoolchain.txt"} {
		if text, err := leanScanSources.ReadFile(file); err != nil || len(text) == 0 {
			t.Errorf("the digest does not cover %s: %v", file, err)
		}
	}
	if leanAuditDigest(rows) == leanAuditDigest(rows+"A raw\n") {
		t.Error("the digest does not cover the audit's lines")
	}
}

func TestGitFactsKeepsTheClearCountsBesideAnUnclearSide(t *testing.T) {
	t.Parallel()
	const a, b = "Linux/lib/a/A/Proof.lean", "Linux/lib/b/B/Proof.lean"
	h := newProofHistory(t, proofRepo, map[string]string{a: proofText("A", 1), b: proofText("B", 1)})
	sha := h.landed("Prove A and B (#5)", map[string]string{a: proofText("A", 0) + "def a := throwErrorAt throwError \"x\" \"{sorry}\"\n",
		b: proofText("B", 0)})
	wantProofs(t, h.only(3, sha), "declarations_incomplete",
		proofFile{OldPath: a, NewPath: a, Status: "modified", Before: countOf(1)},
		proofFile{OldPath: b, NewPath: b, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1})
}

func TestGitFactsMarksAProofFileItCannotCountIncomplete(t *testing.T) {
	t.Parallel()
	const unclear, clear, plain = "Linux/lib/a/A/Proof.lean", "Linux/lib/b/B/Proof.lean", "Linux/lib/c/C/Proof.lean"
	const message = "def a := throwNamedErrorAt (mkIdentFrom ref \"x\") missingProof \"{sorry}\"\n"
	h := newProofHistory(t, proofRepo, map[string]string{unclear: proofText("A", 1) + message, clear: proofText("B", 1),
		plain: proofText("C", 1) + "def c := throwErrorAt ref\n  \"no brace\"\n"})
	sha := h.landed("Prove A, B and C (#5)", map[string]string{unclear: proofText("A", 0), clear: proofText("B", 0),
		plain: proofText("C", 0) + "def c := throwErrorAt ref\n  \"no brace\"\n"})
	wantProofs(t, h.only(3, sha), "declarations_incomplete",
		proofFile{OldPath: unclear, NewPath: unclear, Status: "modified", After: countOf(0)},
		proofFile{OldPath: clear, NewPath: clear, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1},
		proofFile{OldPath: plain, NewPath: plain, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1})
}

func TestGitFactsRecordsLeanAndRocqAtAnyPath(t *testing.T) {
	t.Parallel()
	const lean = "LinuxProof/Helpers.lean"
	const rocq = "src/Example.v"
	h := newProofHistory(t, proofRepo, map[string]string{
		lean:             "namespace A\nlemma x : True := sorry\nend A\n",
		rocq:             "Module B. Lemma y : True. Admitted. End B.\n",
		"Proof.lean.bak": "theorem x : True := sorry\n",
	})
	sha := h.landed("Add proofs", map[string]string{
		lean:             "namespace A\nlemma x : True := True.intro\nend A\n",
		rocq:             "Module B. Lemma y : True. Proof. exact I. Qed. End B.\n",
		"Proof.lean.bak": "theorem x : True := True.intro\n",
	})
	row := h.only(3, sha)
	if row.Evidence != "declarations_complete" || len(row.Files) != 2 {
		t.Fatalf("want exactly the two Lean and Rocq files, got %s", describeProof(row))
	}
	want := []string{
		`{"old_path":"LinuxProof/Helpers.lean","new_path":"LinuxProof/Helpers.lean","status":"modified","before_count":1,"after_count":0,"complete":1,"declarations":[{"side":"before","kind":"lemma","name":"A.x","count":1},{"side":"after","kind":"lemma","name":"A.x","count":0}]}`,
		`{"old_path":"src/Example.v","new_path":"src/Example.v","status":"modified","before_count":1,"after_count":0,"complete":1,"declarations":[{"side":"before","kind":"Lemma","name":"B.y","count":1},{"side":"after","kind":"Lemma","name":"B.y","count":0}]}`,
	}
	for i, file := range row.Files {
		requireProofFileJSON(t, file, want[i])
	}
}

func TestGitFactsRecordsDeclarationChanges(t *testing.T) {
	t.Parallel()
	const spec = "Linux/Spec.lean"
	const theorem = "LinuxProof/SampleCertificate.lean"
	const from, to = "old/Proof.lean", "new/Proof.lean"
	const decoys = "Linux/Text.lean"
	const letFile, recordFile = "src/Let.v", "src/Record.v"
	const movedProofs = "theorem ready : True := True.intro\ntheorem pending : True := sorry\n"
	const letStatement = "Lemma let_ok : let n := 0 in n = 0.\n"
	const recordStatement = "Record sample := { a : nat }.\nLemma record_ok : {| a := 0 |} = {| a := 0 |}.\n"
	h := newProofHistory(t, proofRepo, map[string]string{
		spec:       "def spec : Prop := sorry\n",
		theorem:    "namespace SampleCertificate\ntheorem propertyHolds : True := sorry\nend SampleCertificate\n",
		from:       movedProofs,
		decoys:     "def label := \"sorry\"\ntheorem finished : True := sorry -- sorry\n",
		letFile:    letStatement + "Admitted.\n",
		recordFile: recordStatement + "Admitted.\n",
	})
	sha := h.landed("Update declarations", map[string]string{
		spec:       "def spec : Prop := True\n",
		theorem:    "namespace SampleCertificate\ntheorem propertyHolds : True := True.intro\nend SampleCertificate\n",
		from:       "",
		to:         movedProofs,
		decoys:     "def label := \"sorry\"\ntheorem finished : True := True.intro -- sorry\n",
		letFile:    letStatement + "Proof. reflexivity. Qed.\n",
		recordFile: recordStatement + "Proof. reflexivity. Qed.\n",
	})
	row := h.only(3, sha)
	cases := []struct {
		name, path, want string
	}{
		{"definition", spec, `{
			"old_path":"Linux/Spec.lean", "new_path":"Linux/Spec.lean", "status":"modified",
			"before_count":1, "after_count":0, "complete":1, "declarations":[
				{"side":"before", "kind":"def", "name":"spec", "count":1},
				{"side":"after", "kind":"def", "name":"spec", "count":0}
			]
		}`},
		{"theorem_in_LinuxProof", theorem, `{
			"old_path":"LinuxProof/SampleCertificate.lean", "new_path":"LinuxProof/SampleCertificate.lean", "status":"modified",
			"before_count":1, "after_count":0, "complete":1, "declarations":[
				{"side":"before", "kind":"theorem", "name":"SampleCertificate.propertyHolds", "count":1},
				{"side":"after", "kind":"theorem", "name":"SampleCertificate.propertyHolds", "count":0}
			]
		}`},
		{"unchanged_rename", to, `{
			"old_path":"old/Proof.lean", "new_path":"new/Proof.lean", "status":"renamed",
			"before_count":1, "after_count":1, "complete":1, "declarations":[
				{"side":"before", "kind":"theorem", "name":"ready", "count":0},
				{"side":"before", "kind":"theorem", "name":"pending", "count":1},
				{"side":"after", "kind":"theorem", "name":"ready", "count":0},
				{"side":"after", "kind":"theorem", "name":"pending", "count":1}
			]
		}`},
		{"comment_and_string", decoys, `{
			"old_path":"Linux/Text.lean", "new_path":"Linux/Text.lean", "status":"modified",
			"before_count":1, "after_count":0, "complete":1, "declarations":[
				{"side":"before", "kind":"def", "name":"label", "count":0},
				{"side":"before", "kind":"theorem", "name":"finished", "count":1},
				{"side":"after", "kind":"def", "name":"label", "count":0},
				{"side":"after", "kind":"theorem", "name":"finished", "count":0}
			]
		}`},
		{"Rocq_let_in_statement", letFile, `{
			"old_path":"src/Let.v", "new_path":"src/Let.v", "status":"modified",
			"before_count":1, "after_count":0, "complete":1, "declarations":[
				{"side":"before", "kind":"Lemma", "name":"let_ok", "count":1},
				{"side":"after", "kind":"Lemma", "name":"let_ok", "count":0}
			]
		}`},
		{"Rocq_record_in_statement", recordFile, `{
			"old_path":"src/Record.v", "new_path":"src/Record.v", "status":"modified",
			"before_count":1, "after_count":0, "complete":1, "declarations":[
				{"side":"before", "kind":"Record", "name":"sample", "count":0},
				{"side":"before", "kind":"Lemma", "name":"record_ok", "count":1},
				{"side":"after", "kind":"Record", "name":"sample", "count":0},
				{"side":"after", "kind":"Lemma", "name":"record_ok", "count":0}
			]
		}`},
	}
	if row.Evidence != "declarations_complete" || len(row.Files) != len(cases) {
		t.Errorf("want declarations_complete with %d files, got %s", len(cases), describeProof(row))
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			i := slices.IndexFunc(row.Files, func(file proofFile) bool { return file.NewPath == test.path })
			if i < 0 {
				t.Fatalf("missing proof file %q", test.path)
			}
			requireProofFileJSON(t, row.Files[i], test.want)
		})
	}
}

func TestGitFactsPairsARenameAcrossLanguageExtensions(t *testing.T) {
	t.Parallel()
	const text = "example : True := sorry\n"
	for _, pair := range [][2]string{{"Notes.txt", "Notes.lean"}, {"Notes.lean", "Notes.txt"}} {
		t.Run(pair[0], func(t *testing.T) {
			h := newProofHistory(t, proofRepo, map[string]string{pair[0]: text})
			sha := h.landed("Rename notes", map[string]string{pair[0]: "", pair[1]: text})
			row := h.only(3, sha)
			if row.Evidence != "declarations_complete" || len(row.Files) != 1 {
				t.Fatalf("want one rename with complete evidence, got %s", describeProof(row))
			}
			side, before, after := "after", "null", "1"
			if pair[0] == "Notes.lean" {
				side, before, after = "before", "1", "null"
			}
			requireProofFileJSON(t, row.Files[0], fmt.Sprintf(
				`{"old_path":%q,"new_path":%q,"status":"renamed","before_count":%s,"after_count":%s,"complete":1,"declarations":[{"side":%q,"kind":"example","name":null,"count":1}]}`,
				pair[0], pair[1], before, after, side))
		})
	}
}

func TestGitFactsRecordsNoLeanOrRocqFile(t *testing.T) {
	t.Parallel()
	h := newProofHistory(t, proofRepo, map[string]string{"Proof.lean.bak": "sorry"})
	sha := h.landed("Edit backup", map[string]string{"Proof.lean.bak": "done"})
	wantProofs(t, h.only(3, sha), "no_lean_or_rocq_file")
}

func requireProofFileJSON(t *testing.T, file proofFile, want string) {
	t.Helper()
	got, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	var actual, expected any
	if err := json.Unmarshal(got, &actual); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Errorf("file = %s\nwant = %s", got, want)
	}
}

func (h *proofHistory) losing(objects ...string) {
	script := `if [ "$1" = diff-tree ]; then`
	for _, object := range objects {
		script += fmt.Sprintf(" rm -f objects/%s/%s;", object[:2], object[2:])
	}
	h.git = gitWrapper(h.t, script+" fi")
}

func TestGitFactsMarksEvidenceItCannotReadIncomplete(t *testing.T) {
	t.Parallel()
	const kept, moved, to = "Linux/lib/a/A/Proof.lean", "Linux/lib/a/Helper.lean", "Linux/lib/b/Helper.lean"
	build := func(t *testing.T) (*proofHistory, string) {
		h := newProofHistory(t, proofRepo, map[string]string{kept: proofText("A", 1), moved: lines("helper", 1, 20)})
		return h, h.landed("Prove A (#5)", map[string]string{kept: proofText("A", 0), moved: "", to: lines("helper", 1, 19)})
	}
	object := func(h *proofHistory, name string) string { return h.remote.git(h.remote.work, nil, "rev-parse", name) }
	entry := proofFile{OldPath: kept, NewPath: kept, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1}
	renamed := proofFile{OldPath: moved, NewPath: to, Status: "renamed", Before: countOf(0), After: countOf(0), Complete: 1}

	t.Run("control: every object readable", func(t *testing.T) {
		t.Parallel()
		h, sha := build(t)
		wantProofs(t, h.only(3, sha), "declarations_complete", entry, renamed)
	})
	t.Run("the before blob is missing", func(t *testing.T) {
		t.Parallel()
		h, sha := build(t)
		h.losing(object(h, h.base+":"+kept))
		want := entry
		want.Before, want.Complete = nil, 0
		wantProofs(t, h.only(3, sha), "declarations_incomplete", want, renamed)
	})
	t.Run("the after blob is missing", func(t *testing.T) {
		t.Parallel()
		h, sha := build(t)
		h.losing(object(h, sha+":"+kept))
		want := entry
		want.After, want.Complete = nil, 0
		wantProofs(t, h.only(3, sha), "declarations_incomplete", want, renamed)
	})
	t.Run("a blob the rename detection needs is missing", func(t *testing.T) {
		t.Parallel()
		h, sha := build(t)
		h.losing(object(h, h.base+":"+moved))
		wantProofs(t, h.only(3, sha), "declarations_incomplete")
	})
	t.Run("the first parent is missing", func(t *testing.T) {
		t.Parallel()
		h, sha := build(t)
		h.losing(h.base)
		wantProofs(t, h.only(3, sha), "declarations_incomplete")
	})
	t.Run("the commit has no first parent", func(t *testing.T) {
		t.Parallel()
		h := &proofHistory{factsFixture: newFactsFixtureOf(t, proofRepo)}
		sha := h.remote.commit(factsAt(1), "root", map[string]string{kept: proofText("A", 0)})
		h.remote.push(sha)
		got := h.only(3, sha)
		wantProofs(t, got, "declarations_incomplete")
		if got.FirstParent != "" {
			t.Errorf("first parent = %q, want none", got.FirstParent)
		}
	})
	t.Run("a side is a symbolic link", func(t *testing.T) {
		t.Parallel()
		h := newProofHistory(t, proofRepo, map[string]string{kept: proofText("A", 1), "README.md": "readme\n"})
		link := h.remote.work + "/" + kept
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("Other.lean", link); err != nil {
			t.Fatal(err)
		}
		sha := h.remote.commit(factsAt(1), "Link A (#5)", nil)
		h.remote.push(sha)
		want := entry
		want.After, want.Complete = nil, 0
		wantProofs(t, h.only(3, sha), "declarations_incomplete", want)
	})
	t.Run("one commit's loss leaves the next commit complete", func(t *testing.T) {
		t.Parallel()
		h, sha := build(t)
		next := h.remote.commitOn(sha, factsAt(2), "Notes (#6)", map[string]string{"NOTES.md": "notes\n"})
		h.remote.push(next)
		h.losing(object(h, h.base+":"+moved))
		h.run(3)
		final := h.store.proofsFinal(proofRepo)
		wantProofs(t, final[sha], "declarations_incomplete")
		wantProofs(t, final[next], "no_lean_or_rocq_file")
	})
}

func TestGitFactsFailsTheRepositoryWhenGitIsKilledUnderTheProofRead(t *testing.T) {
	t.Parallel()
	h := newProofHistory(t, proofRepo, map[string]string{"README.md": "readme\n"})
	h.landed("Notes (#5)", map[string]string{"README.md": "notes\n"})
	h.git = gitWrapper(t, `if [ "$1" = diff-tree ]; then kill -9 $$; fi`)
	err := h.job(factsAt(3)).run(context.Background())
	if err == nil || len(h.store.proofs) != 0 || len(h.store.runs) != 1 || h.store.runs[0].OK != 0 {
		t.Fatalf("run = %v with proofs %s and runs %+v, want a failed run and no evidence", err, describeProofs(h.store.proofs), h.store.runs)
	}
}

func TestGitFactsRecordsEveryProofFileOfOneMergeAgainstItsFirstParent(t *testing.T) {
	t.Parallel()
	const a, b, c, d = "Linux/lib/a/A/Proof.lean", "Linux/lib/b/B/Proof.lean", "Linux/lib/c/C/Proof.lean", "Linux/lib/d/D/Proof.lean"
	h := newProofHistory(t, proofRepo, map[string]string{a: proofText("A", 1), b: proofText("B", 3), d: proofText("D", 1), "README.md": "readme\n"})
	r := h.remote
	head := r.commitOn(h.base, factsAt(0.5), "work", map[string]string{a: proofText("A", 0), b: proofText("B", 1), c: proofText("C", 0), "README.md": "more\n"})
	main := r.commitOn(h.base, factsAt(1), "Prove D (#4)", map[string]string{d: proofText("D", 0)})
	merge := r.forwardMerge(factsAt(2), main, head)
	r.push(merge)
	h.run(3)
	final := h.store.proofsFinal(proofRepo)
	if got := slices.Sorted(maps.Keys(final)); !slices.Equal(got, slices.Sorted(slices.Values([]string{main, merge}))) {
		t.Fatalf("git_merge_proofs = %s, want the two first-parent commits, not the branch's own", describeProofs(h.store.proofs))
	}
	wantProofs(t, final[merge], "declarations_complete",
		proofFile{OldPath: a, NewPath: a, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1},
		proofFile{OldPath: b, NewPath: b, Status: "modified", Before: countOf(3), After: countOf(1), Complete: 1},
		proofFile{NewPath: c, Status: "added", After: countOf(0), Complete: 1})
	wantProofs(t, final[main], "declarations_complete",
		proofFile{OldPath: d, NewPath: d, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1})
	if final[main].FirstParent != h.base || final[merge].FirstParent != main {
		t.Errorf("first parents = %q and %q, want %q and %q", final[main].FirstParent, final[merge].FirstParent, h.base, main)
	}
}

func TestGitFactsRecordsProofPathsExactly(t *testing.T) {
	t.Parallel()
	const path = "Linux/odd \"quoted\" back\\slash\ttab\nline/Proof.lean"
	h := newProofHistory(t, proofRepo, map[string]string{path: proofText("A", 1)})
	sha := h.landed("Prove A (#5)", map[string]string{path: proofText("A", 0)})
	wantProofs(t, h.only(3, sha), "declarations_complete",
		proofFile{OldPath: path, NewPath: path, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1})
}

func mergedItem(number, repositoryID uint64, sha string, mergedAt time.Time) storedItem {
	item := prItem(number, "merged", mergedAt.Add(5*time.Minute))
	item.repositoryID, item.mergeSHA, item.mergedAt = repositoryID, sha, mergedAt
	return item
}

type joinedPull struct {
	state  string
	id, pr uint64
	at     string
}

func joinOf(row gitMergeProofRow) joinedPull {
	got := joinedPull{state: row.PRState}
	if row.RepositoryID != nil {
		got.id = *row.RepositoryID
	}
	if row.PR != nil {
		got.pr = *row.PR
	}
	if row.MergedAt != nil {
		got.at = *row.MergedAt
	}
	return got
}

func wantPull(t *testing.T, row gitMergeProofRow, state string, repositoryID, number uint64, mergedAt string) {
	t.Helper()
	if got, want := joinOf(row), (joinedPull{state, repositoryID, number, mergedAt}); got != want {
		t.Errorf("%s joins %+v, want %+v (0 and \"\" are null)", row.SHA, got, want)
	}
}

func TestGitFactsJoinsAMergeToItsPullRequestByRepositoryIDAndSHA(t *testing.T) {
	t.Parallel()
	merged := factsAt(1).Add(90 * time.Second)
	stamp := merged.Format(millisLayout)
	edited := func(item storedItem, edit func(*storedItem)) storedItem {
		edit(&item)
		return item
	}
	for _, row := range []struct {
		name   string
		items  func(sha string) []storedItem
		state  string
		id, pr uint64
		at     string
	}{
		{"the exact ID and SHA", func(sha string) []storedItem {
			return []storedItem{mergedItem(5, proofRepoID, sha, merged)}
		}, "matched", proofRepoID, 5, stamp},
		{"no stored item", func(string) []storedItem { return nil }, "none", 0, 0, ""},
		{"no item of the SHA, whatever the subject says", func(string) []storedItem {
			return []storedItem{mergedItem(5, proofRepoID, strings.Repeat("a", 40), merged)}
		}, "none", proofRepoID, 0, ""},
		{"a SHA that is not on the chain, beside the one that is", func(sha string) []storedItem {
			return []storedItem{mergedItem(5, proofRepoID, sha, merged), mergedItem(6, proofRepoID, strings.Repeat("b", 40), merged)}
		}, "matched", proofRepoID, 5, stamp},
		{"two pull requests of the SHA", func(sha string) []storedItem {
			return []storedItem{mergedItem(5, proofRepoID, sha, merged), mergedItem(6, proofRepoID, sha, merged)}
		}, "conflict", proofRepoID, 0, ""},
		{"three pull requests of the SHA", func(sha string) []storedItem {
			return []storedItem{mergedItem(5, proofRepoID, sha, merged), mergedItem(6, proofRepoID, sha, merged), mergedItem(7, proofRepoID, sha, merged)}
		}, "conflict", proofRepoID, 0, ""},
		{"a redelivery of the same close", func(sha string) []storedItem {
			return []storedItem{mergedItem(5, proofRepoID, sha, merged), mergedItem(5, proofRepoID, sha, merged)}
		}, "matched", proofRepoID, 5, stamp},
		{"two closes that disagree on the SHA", func(sha string) []storedItem {
			return []storedItem{mergedItem(5, proofRepoID, sha, merged), mergedItem(5, proofRepoID, strings.Repeat("c", 40), merged)}
		}, "conflict", proofRepoID, 0, ""},
		{"two closes that disagree on the merge time", func(sha string) []storedItem {
			return []storedItem{mergedItem(5, proofRepoID, sha, merged), mergedItem(5, proofRepoID, sha, merged.Add(time.Second))}
		}, "conflict", proofRepoID, 0, ""},
		{"a missing repository ID", func(sha string) []storedItem {
			return []storedItem{mergedItem(5, 0, sha, merged)}
		}, "none", 0, 0, ""},
		{"a missing repository ID beside another pull request's", func(sha string) []storedItem {
			return []storedItem{mergedItem(5, 0, sha, merged), mergedItem(6, proofRepoID, strings.Repeat("d", 40), merged)}
		}, "none", proofRepoID, 0, ""},
		{"another repository's ID", func(sha string) []storedItem {
			return []storedItem{mergedItem(5, 7007, sha, merged), mergedItem(6, proofRepoID, strings.Repeat("e", 40), merged.Add(time.Hour))}
		}, "none", proofRepoID, 0, ""},
		{"a missing merge time", func(sha string) []storedItem {
			return []storedItem{edited(mergedItem(5, proofRepoID, sha, merged), func(item *storedItem) { item.mergedAt = time.Time{} })}
		}, "matched", proofRepoID, 5, ""},
		{"a close without the merge time beside the complete one", func(sha string) []storedItem {
			return []storedItem{edited(mergedItem(5, proofRepoID, sha, merged), func(item *storedItem) { item.mergedAt = time.Time{} }),
				mergedItem(5, proofRepoID, sha, merged)}
		}, "matched", proofRepoID, 5, stamp},
		{"a pull request closed, reopened, merged and edited", func(sha string) []storedItem {
			closed := edited(prItem(5, "closed", factsAt(0.5)), func(item *storedItem) {
				item.repositoryID, item.mergeSHA = proofRepoID, strings.Repeat("f", 40)
			})
			reopened := edited(prItem(5, "reopened", factsAt(0.6)), func(item *storedItem) {
				item.state, item.repositoryID, item.mergeSHA = "open", proofRepoID, strings.Repeat("f", 40)
			})
			late := edited(mergedItem(5, proofRepoID, sha, merged.Add(time.Hour)), func(item *storedItem) { item.action = "edited" })
			return []storedItem{closed, reopened, mergedItem(5, proofRepoID, sha, merged), late}
		}, "matched", proofRepoID, 5, stamp},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newProofHistory(t, proofRepo, map[string]string{"README.md": "readme\n"})
			sha := h.landed("Prove A (#99)", map[string]string{"Linux/lib/a/A/Proof.lean": proofText("A", 0)})
			h.store.items = row.items(sha)
			got := h.only(3, sha)
			wantPull(t, got, row.state, row.id, row.pr, row.at)
			wantProofs(t, got, "declarations_complete", proofFile{NewPath: "Linux/lib/a/A/Proof.lean", Status: "added", After: countOf(0), Complete: 1})
		})
	}
}

func TestGitFactsJoinsAMergeAgainWhenItsStoredCloseChanges(t *testing.T) {
	t.Parallel()
	h := newProofHistory(t, proofRepo, map[string]string{"README.md": "readme\n"})
	sha := h.landed("Prove A (#5)", map[string]string{"Linux/lib/a/A/Proof.lean": proofText("A", 0)})
	h.remote.pull(5, sha)
	h.remote.pull(6, sha)
	merged := factsAt(1).Add(time.Minute)
	added := proofFile{NewPath: "Linux/lib/a/A/Proof.lean", Status: "added", After: countOf(0), Complete: 1}
	for _, step := range []struct {
		name  string
		days  float64
		items []storedItem
		rows  int
		state string
		id    uint64
		pr    uint64
		at    string
	}{
		{"before the close is stored", 3, nil, 1, "none", 0, 0, ""},
		{"once it is stored", 4, []storedItem{mergedItem(5, proofRepoID, sha, merged)}, 2, "matched", proofRepoID, 5, merged.Format(millisLayout)},
		{"with nothing new", 5, []storedItem{mergedItem(5, proofRepoID, sha, merged)}, 2, "matched", proofRepoID, 5, merged.Format(millisLayout)},
		{"once the store no longer holds it", 6, nil, 2, "matched", proofRepoID, 5, merged.Format(millisLayout)},
		{"once a second pull request claims the SHA", 7, []storedItem{mergedItem(5, proofRepoID, sha, merged), mergedItem(6, proofRepoID, sha, merged)}, 3, "conflict", proofRepoID, 0, ""},
		{"once the store holds the second alone", 8, []storedItem{mergedItem(6, proofRepoID, sha, merged)}, 3, "conflict", proofRepoID, 0, ""},
	} {
		h.store.items = step.items
		h.run(step.days)
		if len(h.store.proofs) != step.rows {
			t.Fatalf("%s: %d rows written, want %d: %s", step.name, len(h.store.proofs), step.rows, describeProofs(h.store.proofs))
		}
		got := h.store.proofsFinal(proofRepo)[sha]
		wantPull(t, got, step.state, step.id, step.pr, step.at)
		wantProofs(t, got, "declarations_complete", added)
	}
}

type joinStep struct {
	name  string
	items []storedItem
	rows  int
	want  map[string]joinedPull
}

func (h *proofHistory) joins(steps []joinStep) {
	h.t.Helper()
	for i, step := range steps {
		h.store.items = step.items
		h.run(float64(3 + i))
		if len(h.store.proofs) != step.rows {
			h.t.Errorf("%s: %d rows written in all, want %d: %s", step.name, len(h.store.proofs), step.rows, describeProofs(h.store.proofs))
		}
		final := h.store.proofsFinal(proofRepo)
		if len(final) != len(step.want) {
			h.t.Errorf("%s: rows of %d commits, want %d", step.name, len(final), len(step.want))
		}
		for sha, want := range step.want {
			if got := joinOf(final[sha]); got != want {
				h.t.Errorf("%s: %s joins %+v, want %+v", step.name, sha, got, want)
			}
		}
	}
}

func newTwoMergeHistory(t *testing.T) (h *proofHistory, a, b string) {
	t.Helper()
	h = newProofHistory(t, proofRepo, map[string]string{"README.md": "readme\n"})
	a = h.remote.commitOn(h.base, factsAt(1), "Prove A", map[string]string{"Linux/lib/a/A/Proof.lean": proofText("A", 0)})
	b = h.remote.commitOn(a, factsAt(2), "Prove B", map[string]string{"Linux/lib/b/B/Proof.lean": proofText("B", 0)})
	h.remote.push(b)
	for number, sha := range map[int]string{5: b, 6: b} {
		h.remote.pull(number, sha)
	}
	return h, a, b
}

func untimed(item storedItem) storedItem {
	item.mergedAt = time.Time{}
	return item
}

func TestGitFactsClearsEveryMergeOfAPullRequestClosedOnTwoCommits(t *testing.T) {
	t.Parallel()
	at := factsAt(2).Add(time.Minute)
	stamp := at.Format(millisLayout)
	none, conflict := joinedPull{state: "none", id: proofRepoID}, joinedPull{state: "conflict", id: proofRepoID}
	for _, row := range []struct {
		name          string
		first, second func(a, b string) []storedItem
		matched       string
	}{
		{"an untimed close, then a timed one", func(a, _ string) []storedItem {
			return []storedItem{untimed(mergedItem(5, proofRepoID, a, at))}
		}, func(a, b string) []storedItem {
			return []storedItem{untimed(mergedItem(5, proofRepoID, a, at)), mergedItem(5, proofRepoID, b, at)}
		}, ""},
		{"the timed close listed first", func(a, _ string) []storedItem {
			return []storedItem{untimed(mergedItem(5, proofRepoID, a, at))}
		}, func(a, b string) []storedItem {
			return []storedItem{mergedItem(5, proofRepoID, b, at), untimed(mergedItem(5, proofRepoID, a, at))}
		}, ""},
		{"a timed close, then an untimed one", func(a, _ string) []storedItem {
			return []storedItem{mergedItem(5, proofRepoID, a, at)}
		}, func(a, b string) []storedItem {
			return []storedItem{mergedItem(5, proofRepoID, a, at), untimed(mergedItem(5, proofRepoID, b, at))}
		}, stamp},
		{"two untimed closes", func(a, _ string) []storedItem {
			return []storedItem{untimed(mergedItem(5, proofRepoID, a, at))}
		}, func(a, b string) []storedItem {
			return []storedItem{untimed(mergedItem(5, proofRepoID, a, at)), untimed(mergedItem(5, proofRepoID, b, at))}
		}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, a, b := newTwoMergeHistory(t)
			both := map[string]joinedPull{a: conflict, b: conflict}
			second := row.second(a, b)
			h.joins([]joinStep{
				{"the first close", row.first(a, b), 2, map[string]joinedPull{a: {"matched", proofRepoID, 5, row.matched}, b: none}},
				{"the close on the other commit", second, 4, both},
				{"the same closes delivered again", slices.Concat(second, second), 4, both},
			})
		})
	}
}

func TestGitFactsClearsTheOlderMergeWhenTheOtherCommitIsNew(t *testing.T) {
	t.Parallel()
	h := newProofHistory(t, proofRepo, map[string]string{"README.md": "readme\n"})
	a := h.landed("Prove A", map[string]string{"Linux/lib/a/A/Proof.lean": proofText("A", 0)})
	at := factsAt(3.5)
	first := []storedItem{untimed(mergedItem(5, proofRepoID, a, factsAt(1)))}
	h.remote.pull(5, a)
	h.joins([]joinStep{{"the first close", first, 1, map[string]joinedPull{a: {"matched", proofRepoID, 5, ""}}}})
	b := h.remote.commitOn(a, at, "Prove B", map[string]string{"Linux/lib/b/B/Proof.lean": proofText("B", 0)})
	h.remote.push(b)
	h.store.items = append(first, mergedItem(5, proofRepoID, b, at))
	h.run(4)
	final := h.store.proofsFinal(proofRepo)
	wantPull(t, final[a], "conflict", proofRepoID, 0, "")
	wantPull(t, final[b], "conflict", proofRepoID, 0, "")
	if len(h.store.proofs) != 3 || len(final) != 2 {
		t.Errorf("%d rows of %d commits, want 3 of 2: %s", len(h.store.proofs), len(final), describeProofs(h.store.proofs))
	}
}

func TestGitFactsFillsAMissingMergeTimeFromACloseOnTheSameCommit(t *testing.T) {
	t.Parallel()
	h, a, b := newTwoMergeHistory(t)
	at := factsAt(1).Add(time.Minute)
	timed := joinedPull{"matched", proofRepoID, 5, at.Format(millisLayout)}
	late := untimed(mergedItem(5, proofRepoID, a, at))
	none := joinedPull{state: "none", id: proofRepoID}
	h.joins([]joinStep{
		{"an untimed close", []storedItem{late}, 2, map[string]joinedPull{a: {"matched", proofRepoID, 5, ""}, b: none}},
		{"a timed close on the same commit", []storedItem{late, mergedItem(5, proofRepoID, a, at)}, 3, map[string]joinedPull{a: timed, b: none}},
		{"the same closes delivered again", []storedItem{late, mergedItem(5, proofRepoID, a, at), late, mergedItem(5, proofRepoID, a, at)}, 3, map[string]joinedPull{a: timed, b: none}},
		{"the timed close gone from the store", []storedItem{late}, 3, map[string]joinedPull{a: timed, b: none}},
	})
}

func TestGitFactsKeepsAConflictWhenTheOtherCloseIsLost(t *testing.T) {
	t.Parallel()
	h, a, b := newTwoMergeHistory(t)
	at := factsAt(1).Add(time.Minute)
	matched := joinedPull{"matched", proofRepoID, 5, at.Format(millisLayout)}
	none, conflict := joinedPull{state: "none", id: proofRepoID}, joinedPull{state: "conflict", id: proofRepoID}
	onA, onB := mergedItem(5, proofRepoID, a, at), mergedItem(5, proofRepoID, b, at.Add(time.Hour))
	other := mergedItem(6, proofRepoID, strings.Repeat("d", 40), at)
	renamed := mergedItem(5, 7007, b, at.Add(2*time.Hour))
	both := map[string]joinedPull{a: conflict, b: conflict}
	h.joins([]joinStep{
		{"the close on the first commit", []storedItem{onA}, 2, map[string]joinedPull{a: matched, b: none}},
		{"that close lost", []storedItem{other}, 2, map[string]joinedPull{a: matched, b: none}},
		{"a close on the second commit, the first still lost", []storedItem{other, onB}, 4, both},
		{"the same closes at a later run", []storedItem{other, onB}, 4, both},
		{"both closes lost", []storedItem{other}, 4, both},
		{"the first close alone found again", []storedItem{onA}, 4, both},
		{"a close under another repository ID", []storedItem{renamed}, 4, both},
	})
}

func TestGitFactsWritesNoneUntilACloseNamesTheCommit(t *testing.T) {
	t.Parallel()
	h, a, b := newTwoMergeHistory(t)
	at := factsAt(1).Add(time.Minute)
	none := joinedPull{state: "none", id: proofRepoID}
	matched := joinedPull{"matched", proofRepoID, 5, at.Format(millisLayout)}
	other, onA := mergedItem(6, proofRepoID, strings.Repeat("d", 40), at), mergedItem(5, proofRepoID, a, at)
	neither, joined := map[string]joinedPull{a: none, b: none}, map[string]joinedPull{a: matched, b: none}
	h.joins([]joinStep{
		{"no close on either commit", []storedItem{other}, 2, neither},
		{"the same closes at a later run", []storedItem{other}, 2, neither},
		{"a close on the first commit", []storedItem{other, onA}, 3, joined},
		{"the same closes at a later run", []storedItem{other, onA}, 3, joined},
		{"that close lost", []storedItem{other}, 3, joined},
		{"every close lost", nil, 3, joined},
	})
}

func TestGitFactsCarriesNoPullRequestOverAChangeOfTheRepositoryID(t *testing.T) {
	t.Parallel()
	const newID = uint64(7007)
	at := factsAt(1).Add(time.Minute)
	stamp := at.Format(millisLayout)
	none, before := joinedPull{state: "none", id: newID}, joinedPull{state: "none", id: proofRepoID}
	for _, row := range []struct {
		name  string
		later func(a, b string) storedItem
		rows  int
		want  func(a, b string) map[string]joinedPull
	}{
		{"no close of the new ID on the commit", func(_, _ string) storedItem {
			return mergedItem(6, newID, strings.Repeat("e", 40), at.Add(time.Hour))
		}, 3, func(a, b string) map[string]joinedPull {
			return map[string]joinedPull{a: none, b: before}
		}},
		{"the same number, commit and time under the new ID", func(a, _ string) storedItem {
			item := mergedItem(5, newID, a, at)
			item.received = item.received.Add(time.Hour)
			return item
		}, 3, func(a, b string) map[string]joinedPull {
			return map[string]joinedPull{a: {"matched", newID, 5, stamp}, b: before}
		}},
		{"the same number on another commit under the new ID", func(_, b string) storedItem {
			return mergedItem(5, newID, b, at.Add(time.Hour))
		}, 4, func(a, b string) map[string]joinedPull {
			return map[string]joinedPull{a: none, b: {"matched", newID, 5, at.Add(time.Hour).Format(millisLayout)}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, a, b := newTwoMergeHistory(t)
			old := mergedItem(5, proofRepoID, a, at)
			changed := []storedItem{old, row.later(a, b)}
			h.joins([]joinStep{
				{"under the first ID", []storedItem{old}, 2, map[string]joinedPull{a: {"matched", proofRepoID, 5, stamp}, b: before}},
				{"under the new ID", changed, row.rows, row.want(a, b)},
				{"the same closes delivered again", slices.Concat(changed, changed), row.rows, row.want(a, b)},
			})
		})
	}
}

func TestGitFactsKeepsItsBaseCommitsBesideTheMergeProofs(t *testing.T) {
	t.Parallel()
	const a, b, helper = "Linux/lib/a/A/Proof.lean", "Linux/lib/b/A/Proof.lean", "Linux/lib/a \"b\"/Helper.lean"
	rows := map[string][]gitBaseCommitRow{}
	for _, repo := range []string{proofRepo, survivalRepo} {
		h := newProofHistory(t, repo, map[string]string{a: proofText("A", 1), helper: lines("helper", 1, 5)})
		r := h.remote
		moved := r.commitOn(h.base, factsAt(1), "Move A (#5)", map[string]string{a: "", b: proofText("A", 0)})
		head := r.commitOn(h.base, factsAt(0.5), "work", map[string]string{helper: lines("helper", 1, 6)})
		merge := r.forwardMerge(factsAt(2), moved, head)
		r.push(merge)
		stamp := h.run(3)
		want := []gitBaseCommitRow{
			{Repo: repo, SHA: merge, CommittedAt: factsAt(2).Format(millisLayout), Files: []string{helper}, RunAt: stamp},
			{Repo: repo, SHA: moved, CommittedAt: factsAt(1).Format(millisLayout), PR: 5, Files: []string{a, b}, RunAt: stamp},
		}
		if !reflect.DeepEqual(h.store.baseRows, want) {
			t.Errorf("git_base_commits of %s = %+v, want %+v", repo, h.store.baseRows, want)
		}
		for _, row := range h.store.baseRows {
			row.Repo = ""
			rows[repo] = append(rows[repo], row)
		}
		if got, want := len(h.store.proofs), 2; got != want {
			t.Errorf("git_merge_proofs of %s holds %d rows, want %d", repo, got, want)
		}
	}
	if !reflect.DeepEqual(rows[proofRepo], rows[survivalRepo]) {
		t.Errorf("git_base_commits differ by repository: %+v and %+v", rows[proofRepo], rows[survivalRepo])
	}
}

func TestGitFactsRecordsMergeProofsForEveryRepository(t *testing.T) {
	t.Parallel()
	for _, repo := range []string{"example-org/linux-exp-example", "example-org/machine-proofs", "linux-exp-org/example", "example-org/my-linux-exp-example"} {
		t.Run(repo, func(t *testing.T) {
			t.Parallel()
			h := newProofHistory(t, repo, map[string]string{"README.md": "readme\n"})
			sha := h.landed("Prove A (#5)", map[string]string{"Linux/lib/a/A/Proof.lean": proofText("A", 0)})
			row := h.only(3, sha)
			if row.Repo != repo || row.Evidence != "declarations_complete" || len(row.Files) != 1 || len(h.store.baseRows) != 1 {
				t.Fatalf("%s: want one base commit and complete proof evidence for one file, got %s", repo, describeProof(row))
			}
		})
	}
}

func TestGitFactsReadsTheMergeProofsWithoutGitHub(t *testing.T) {
	t.Parallel()
	h := newProofHistory(t, proofRepo, map[string]string{"README.md": "readme\n"})
	sha := h.landed("Notes (#5)", map[string]string{"README.md": "notes\n"})
	h.run(3)
	asked := h.github.count()
	next := h.remote.commitOn(sha, factsAt(3.5), "Prove A (#6)", map[string]string{"Linux/lib/a/A/Proof.lean": proofText("A", 0)})
	h.remote.push(next)
	h.run(4)
	if got := h.store.proofsFinal(proofRepo)[next]; got.Evidence != "declarations_complete" || len(h.store.proofs) != 2 {
		t.Fatalf("git_merge_proofs = %s, want the second run to add the new commit alone", describeProofs(h.store.proofs))
	}
	if h.github.count() != asked || asked != 2 {
		t.Fatalf("GitHub reads = %v, want the backfill's two lists and none for the proofs", h.github.requests)
	}
}
