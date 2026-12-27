package main

import (
	"context"
	"fmt"
	"maps"
	"os"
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
	fmt.Fprintf(&text, "import Linux.%s.Spec\n\n%s\n", name, lines("-- "+name, 1, 20))
	for n := range placeholders {
		fmt.Fprintf(&text, "theorem %s_%d : spec := by\n  sorry\n", name, n)
	}
	if placeholders == 0 {
		fmt.Fprintf(&text, "theorem %s_0 : spec := by\n  decide\n", name)
	}
	return text.String()
}

func countOf(n uint32) *uint32 { return &n }

type proofHistory struct {
	*factsFixture
	base string
}

func newProofHistory(t *testing.T, repository string, files map[string]string) *proofHistory {
	t.Helper()
	h := &proofHistory{factsFixture: newFactsFixtureOf(t, repository)}
	h.base = h.remote.commit(factsAt(-20), "base", files)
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
	if row.Evidence != evidence || !reflect.DeepEqual(row.Files, want.Files) {
		t.Errorf("proof evidence = %s\nwant %s", describeProof(row), describeProof(want))
	}
}

func TestGitFactsRecordsADeletedProofFileWithNoAfterCount(t *testing.T) {
	t.Parallel()
	const path = "Linux/lib/a/A/Proof.lean"
	h := newProofHistory(t, proofRepo, map[string]string{path: proofText("A", 2), "README.md": "readme\n"})
	sha := h.landed("Drop A (#5)", map[string]string{path: ""})
	wantProofs(t, h.only(3, sha), "complete", proofFile{OldPath: path, Status: "deleted", Before: countOf(2), Complete: 1})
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
			wantProofs(t, h.only(3, sha), "complete",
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
			wantProofs(t, h.only(3, sha), "complete",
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
	wantProofs(t, h.only(3, sha), "complete",
		proofFile{OldPath: from, NewPath: to, Status: "renamed", Before: countOf(1), After: countOf(0), Complete: 1})
}

func TestGitFactsRecordsAnAddedProofFileWithNoBeforeCount(t *testing.T) {
	t.Parallel()
	const path = "Linux/lib/a/A/Proof.lean"
	h := newProofHistory(t, proofRepo, map[string]string{"README.md": "readme\n"})
	sha := h.landed("Prove A (#5)", map[string]string{path: proofText("A", 0)})
	wantProofs(t, h.only(3, sha), "complete", proofFile{NewPath: path, Status: "added", After: countOf(0), Complete: 1})
}

func TestGitFactsCountsPlaceholdersInTheCodeOfTheBlobsAlone(t *testing.T) {
	t.Parallel()
	const path = "Linux/lib/a/A/Proof.lean"
	const hidden = "-- sorry in a line comment\n/- sorry /- admit /- sorry -/ sorry -/ admit -/\n" +
		"/-- a doc comment: sorry -/\ndef message := \"sorry, \\\" admit\"\n"
	h := newProofHistory(t, proofRepo, map[string]string{path: hidden + "theorem a : p := by\n  admit\ntheorem b : q := sorry\n"})
	sha := h.landed("Prove b (#5)", map[string]string{path: hidden + "theorem a : p := by\n  admit\ntheorem b : q := trivial\n"})
	wantProofs(t, h.only(3, sha), "complete",
		proofFile{OldPath: path, NewPath: path, Status: "modified", Before: countOf(2), After: countOf(1), Complete: 1})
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
		{"inside a syntax quotation", "`(tactic| exact sorry)", 1},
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
		"the start of a syntax quotation":                    "`(tactic| sorry)",
		"an erased attribute in a syntax quotation":          "`(Lean.Parser.Command.eraseAttr| -sorry)",
		"raw text":                                          "raw⟦ sorry ⟧",
		"raw text in a markup literal":                      "html%{<p>sorry</p>}",
		"syntax that takes a raw identifier":                "syntax \"a \" rawIdent : command\na sorry",
		"a parser that takes a raw identifier":              "def a := leading_parser \"a \" >> Lean.Parser.rawIdent",
		"an escaped name left open":                         "sorry «a sorry",
		"an escaped name left open after a dot":             "a.«b sorry",
		"a quoted escaped name left open":                   "`«a sorry",
		"an escaped name left open inside an interpolation": `s!"{«a"} sorry`,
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
		return "elab \"a\" : tactic => trace[" + name + "] \"x\"\n" + proofText("A", 0)
	}
	h := newProofHistory(t, proofRepo, map[string]string{a: trace("«x] sorry»"), b: proofText("B", 1)})
	sha := h.landed("Rename a trace and prove B (#5)", map[string]string{a: trace("«x] done»"), b: proofText("B", 0)})
	wantProofs(t, h.only(3, sha), "complete",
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
		{"syntax that takes a raw identifier", "syntax \"a \" rawIdent : command\na~@", "syntax \"a \" ident : command\na~b := by @"},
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
	words := []string{"<;>", "fun", "do", "let", "if", "match", "at", "with"}
	words = slices.AppendSeq(words, maps.Keys(leanNameKinds))
	words = slices.AppendSeq(words, maps.Keys(leanFormArguments))
	settled := map[string]bool{"(f x).": true, "x |>.": true}
	for _, place := range []string{"inductive T where\n| ", "inductive T where\n| /-- a -/ ", "inductive T where\n| protected ", "inductive T where\n| @[simp] ",
		"attribute [-", "attribute [-simp, -", "`(Lean.Parser.Command.eraseAttr| -", "(f x).", "x |>.", "(."} {
		t.Run(place, func(t *testing.T) {
			t.Parallel()
			for _, word := range words {
				kind, special := leanNameKinds[word]
				_, form := leanFormArguments[word]
				readsOn := word == "<;>" || form || special && kind != leanModifier && kind != leanAdmit && kind != leanPlaceholder
				for _, blank := range []string{" ", "\n  ", " /- a -/ "} {
					text := place + word + blank + "admit : T"
					if got, certain := leanPlaceholders([]byte(text)); certain && got != 0 {
						t.Errorf("placeholders of %q, where admit is a name, = %d, certain; want 0 or an uncertain count", text, got)
					}
					text = place + word + blank + "x := by simp; exact sorry"
					got, certain := leanPlaceholders([]byte(text))
					if certain && got != 1 && word != "sorry" {
						t.Errorf("placeholders of %q = %d, certain; want 1 or an uncertain count", text, got)
					}
					if readsOn && (!settled[place] || word == "<;>") && certain {
						t.Errorf("placeholders of %q, where %s may be a name, = %d, certain; want an uncertain count", text, word, got)
					}
					text = place + word + blank + `"{sorry}"`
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
				return strings.ReplaceAll(declaration.text, "@", name) + proofText("A", 0)
			}
			h := newProofHistory(t, proofRepo, map[string]string{a: declared(declaration.word), b: proofText("B", 1)})
			sha := h.landed("Rename a declaration and prove B (#5)", map[string]string{a: declared("done"), b: proofText("B", 0)})
			wantProofs(t, h.only(3, sha), "incomplete",
				proofFile{OldPath: a, NewPath: a, Status: "modified", After: declaration.after},
				proofFile{OldPath: b, NewPath: b, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1})
		})
	}
}

func TestGitFactsKeepsTheClearCountsBesideAnUnclearSide(t *testing.T) {
	t.Parallel()
	const a, b = "Linux/lib/a/A/Proof.lean", "Linux/lib/b/B/Proof.lean"
	h := newProofHistory(t, proofRepo, map[string]string{a: proofText("A", 1), b: proofText("B", 1)})
	sha := h.landed("Prove A and B (#5)", map[string]string{a: "elab \"a\" : tactic => throwErrorAt throwError \"x\" \"{sorry}\"\n" + proofText("A", 0),
		b: proofText("B", 0)})
	wantProofs(t, h.only(3, sha), "incomplete",
		proofFile{OldPath: a, NewPath: a, Status: "modified", Before: countOf(1)},
		proofFile{OldPath: b, NewPath: b, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1})
}

func TestGitFactsMarksAProofFileItCannotCountIncomplete(t *testing.T) {
	t.Parallel()
	const unclear, clear, plain = "Linux/lib/a/A/Proof.lean", "Linux/lib/b/B/Proof.lean", "Linux/lib/c/C/Proof.lean"
	const message = "elab \"a\" : tactic => throwNamedErrorAt (mkIdentFrom ref \"x\") missingProof \"{sorry}\"\n"
	h := newProofHistory(t, proofRepo, map[string]string{unclear: message + proofText("A", 1), clear: proofText("B", 1),
		plain: "elab \"c\" : tactic => throwErrorAt ref\n  \"no brace\"\n" + proofText("C", 1)})
	sha := h.landed("Prove A, B and C (#5)", map[string]string{unclear: proofText("A", 0), clear: proofText("B", 0),
		plain: "elab \"c\" : tactic => throwErrorAt ref\n  \"no brace\"\n" + proofText("C", 0)})
	wantProofs(t, h.only(3, sha), "incomplete",
		proofFile{OldPath: unclear, NewPath: unclear, Status: "modified", After: countOf(0)},
		proofFile{OldPath: clear, NewPath: clear, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1},
		proofFile{OldPath: plain, NewPath: plain, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1})
}

func TestGitFactsRecordsNoProofPathForAnyOtherFile(t *testing.T) {
	t.Parallel()
	others := []string{"Linux/lib/a/A/Spec.lean", "Linux/lib/a/A/Link.lean", "Linux/lib/a/A/FactsA.lean", "Linux/lib/a/A/DefA.lean",
		"Linux/lib/a/A/MyProof.lean", "Linux/lib/a/A/Proof.lean.bak", "Linux/lib/a/A/proof.lean", "LinuxProof/Proof.lean", "LinuxProof/lib/a/A/Proof.lean"}
	before, after := map[string]string{}, map[string]string{}
	for i, path := range others {
		before[path], after[path] = proofText(fmt.Sprintf("P%d", i), 1), proofText(fmt.Sprintf("P%d", i), 0)
	}
	h := newProofHistory(t, proofRepo, before)
	sha := h.landed("Everything but a proof (#5)", after)
	wantProofs(t, h.only(3, sha), "no_proof_path")
	if got := h.store.baseRows[0].Files; len(got) != len(others) {
		t.Fatalf("control: the commit changed %q, want all %d files", got, len(others))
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

	t.Run("control: every object readable", func(t *testing.T) {
		t.Parallel()
		h, sha := build(t)
		wantProofs(t, h.only(3, sha), "complete", entry)
	})
	t.Run("the before blob is missing", func(t *testing.T) {
		t.Parallel()
		h, sha := build(t)
		h.losing(object(h, h.base+":"+kept))
		want := entry
		want.Before, want.Complete = nil, 0
		wantProofs(t, h.only(3, sha), "incomplete", want)
	})
	t.Run("the after blob is missing", func(t *testing.T) {
		t.Parallel()
		h, sha := build(t)
		h.losing(object(h, sha+":"+kept))
		want := entry
		want.After, want.Complete = nil, 0
		wantProofs(t, h.only(3, sha), "incomplete", want)
	})
	t.Run("a blob the rename detection needs is missing", func(t *testing.T) {
		t.Parallel()
		h, sha := build(t)
		h.losing(object(h, h.base+":"+moved))
		wantProofs(t, h.only(3, sha), "incomplete")
	})
	t.Run("the first parent is missing", func(t *testing.T) {
		t.Parallel()
		h, sha := build(t)
		h.losing(h.base)
		wantProofs(t, h.only(3, sha), "incomplete")
	})
	t.Run("the commit has no first parent", func(t *testing.T) {
		t.Parallel()
		h := &proofHistory{factsFixture: newFactsFixtureOf(t, proofRepo)}
		sha := h.remote.commit(factsAt(1), "root", map[string]string{kept: proofText("A", 0)})
		h.remote.push(sha)
		got := h.only(3, sha)
		wantProofs(t, got, "incomplete")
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
		wantProofs(t, h.only(3, sha), "incomplete", want)
	})
	t.Run("one commit's loss leaves the next commit complete", func(t *testing.T) {
		t.Parallel()
		h, sha := build(t)
		next := h.remote.commitOn(sha, factsAt(2), "Notes (#6)", map[string]string{"NOTES.md": "notes\n"})
		h.remote.push(next)
		h.losing(object(h, h.base+":"+moved))
		h.run(3)
		final := h.store.proofsFinal(proofRepo)
		wantProofs(t, final[sha], "incomplete")
		wantProofs(t, final[next], "no_proof_path")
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
	wantProofs(t, final[merge], "complete",
		proofFile{OldPath: a, NewPath: a, Status: "modified", Before: countOf(1), After: countOf(0), Complete: 1},
		proofFile{OldPath: b, NewPath: b, Status: "modified", Before: countOf(3), After: countOf(1), Complete: 1},
		proofFile{NewPath: c, Status: "added", After: countOf(0), Complete: 1})
	wantProofs(t, final[main], "complete",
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
	wantProofs(t, h.only(3, sha), "complete",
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
			wantProofs(t, got, "complete", proofFile{NewPath: "Linux/lib/a/A/Proof.lean", Status: "added", After: countOf(0), Complete: 1})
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
		wantProofs(t, got, "complete", added)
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
		if got, want := len(h.store.proofs), map[string]int{proofRepo: 2}[repo]; got != want {
			t.Errorf("git_merge_proofs of %s holds %d rows, want %d", repo, got, want)
		}
	}
	if !reflect.DeepEqual(rows[proofRepo], rows[survivalRepo]) {
		t.Errorf("git_base_commits with the proof step = %+v, without it %+v", rows[proofRepo], rows[survivalRepo])
	}
}

func TestGitFactsRecordsMergeProofsForTheExperimentRepositoriesAlone(t *testing.T) {
	t.Parallel()
	for repo, want := range map[string]int{
		"example-org/linux-exp-example": 1, "example-org/machine-proofs": 0, "linux-exp-org/example": 0, "example-org/my-linux-exp-example": 0,
	} {
		t.Run(repo, func(t *testing.T) {
			t.Parallel()
			h := newProofHistory(t, repo, map[string]string{"README.md": "readme\n"})
			h.landed("Prove A (#5)", map[string]string{"Linux/lib/a/A/Proof.lean": proofText("A", 0)})
			h.run(3)
			if len(h.store.proofs) != want || len(h.store.baseRows) != 1 {
				t.Fatalf("%s: %d proof rows and %d base commits, want %d and 1", repo, len(h.store.proofs), len(h.store.baseRows), want)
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
	if got := h.store.proofsFinal(proofRepo)[next]; got.Evidence != "complete" || len(h.store.proofs) != 2 {
		t.Fatalf("git_merge_proofs = %s, want the second run to add the new commit alone", describeProofs(h.store.proofs))
	}
	if h.github.count() != asked || asked != 2 {
		t.Fatalf("GitHub reads = %v, want the backfill's two lists and none for the proofs", h.github.requests)
	}
}
