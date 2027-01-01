package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const task3R24 = "theorem-labs/lean4:v4.36-r24-2a14131aee"

const (
	task3Complete    = "declarations_complete"
	task3Incomplete  = "declarations_incomplete"
	task3Witness     = "Quartz/Witness.lean"
	task3Independent = "Quartz/Independent.lean"
	task3Clean       = "theorem witness : True := True.intro\n"
)

type task3Pair struct{ parent, sha string }

type task3CLIConfig struct {
	leanBin       string
	lakeBin       string
	readerTimeout time.Duration
	readers       int
	registry      string
	layers        map[string][]byte
	layerLog      string
	keptWriterDir string
}

type task3Declaration struct {
	Side  string  `json:"side"`
	Kind  string  `json:"kind"`
	Name  *string `json:"name"`
	Count uint32  `json:"count"`
}

type task3File struct {
	OldPath      string             `json:"old_path"`
	NewPath      string             `json:"new_path"`
	Status       string             `json:"status"`
	Before       *uint32            `json:"before_count"`
	After        *uint32            `json:"after_count"`
	Complete     uint8              `json:"complete"`
	Reason       string             `json:"reason"`
	Declarations []task3Declaration `json:"declarations"`
}

type task3Row struct {
	SHA         string          `json:"sha"`
	FirstParent string          `json:"first_parent"`
	Evidence    string          `json:"evidence"`
	Files       json.RawMessage `json:"files"`
	files       []task3File
	raw         json.RawMessage
}

func TestLeanHiddenPlaceholdersReachTheRow(t *testing.T) { testLeanHiddenPlaceholders(t, 0) }
func TestLeanHiddenPlaceholdersNotation(t *testing.T)    { testLeanHiddenPlaceholders(t, 1) }
func TestLeanHiddenPlaceholdersTerms(t *testing.T)       { testLeanHiddenPlaceholders(t, 2) }

func testLeanHiddenPlaceholders(t *testing.T, group int) {
	t.Helper()
	cases := []struct {
		name, expansion, value string
		hidden                 bool
	}{
		{"StopMacro", "macro \"finishTrail\" : tactic => `(tactic| stop done)", "by finishTrail", true},
		{"SorryMacro", "macro \"finishTrail\" : tactic => `(tactic| sorry)", "by finishTrail", true},
		{"AdmitMacro", "macro \"finishTrail\" : tactic => `(tactic| admit)", "by finishTrail", true},
		{"StopNotation", "notation \"finishTrail\" =>\n  ((by stop done) : True)", "finishTrail", true},
		{"SorryNotation", "notation \"finishTrail\" => sorry", "finishTrail", true},
		{"SorryPrefix", "prefix:75 \"finishTrail \" => (sorry : True → True)", "finishTrail True.intro", true},
		{"SorryAxiomMacro", "macro \"finishTrail\" : term => `(_root_.sorryAx True false)", "finishTrail", true},
		{"OrdinaryMacro", "macro \"finishTrail\" : tactic => `(tactic| exact True.intro)", "by finishTrail", false},
		{"OrdinaryNotation", "notation \"finishTrail\" => True.intro\n\ndef planned : Nat := sorry", "finishTrail", false},
	}
	for _, tc := range cases[group*3 : (group+1)*3] {
		t.Run(tc.name, func(t *testing.T) {
			h := task3History(t, map[string]string{
				"Quartz/Expansion.lean": "import Lean\n\n" + tc.expansion + "\n",
				"Quartz/Trail.lean":     "import Quartz.Expansion\n",
			})
			witness := "import Quartz.Trail\n\ntheorem witness : True := " + tc.value + "\n"
			row := task3Land(t, h, map[string]string{task3Witness: witness}, task3CLIConfig{})
			got := task3Added(t, row, task3Witness)
			task3RequireComplete(t, row, got)
			if len(got.Declarations) != 1 {
				t.Fatalf("expected just witness, got %s", row.Files)
			}
			count := task3DeclCount(t, got, "after", "theorem", "witness")
			if (count > 0) != tc.hidden || got.After == nil || *got.After != count {
				t.Fatalf("witness count = %d, hidden = %t, row = %s", count, tc.hidden, row.Files)
			}
		})
	}
}

func TestLeanImportedSorryAxTermIsCounted(t *testing.T) {
	h := task3History(t, map[string]string{"Quartz/Holes.lean": "import Lean\nmacro \"holeTerm\" : term => `(sorryAx _ false)\n"})
	row := task3Land(t, h, map[string]string{task3Witness: "import Quartz.Holes\ntheorem usesHole : True := holeTerm\n"}, task3CLIConfig{})
	task3RequireAddedDecl(t, row, task3Witness, "theorem", "usesHole", 1)
}

func TestLeanImportedSorriedTheoremNotCounted(t *testing.T) {
	h := task3History(t, map[string]string{"Quartz/Holes.lean": "theorem bad : True := sorry\n"})
	row := task3Land(t, h, map[string]string{task3Witness: "import Quartz.Holes\ntheorem usesBad : True := bad\n"}, task3CLIConfig{})
	task3RequireAddedDecl(t, row, task3Witness, "theorem", "usesBad", 0)
}

func TestBodyReproveDeletionAddsNoProof(t *testing.T) {
	task3BodyDeletion(t, "import Lean\n\ntheorem a : True := True.intro\n", "  reprove a by sorry\n")
}

func TestBodyUnifHintDeletionAddsNoProof(t *testing.T) {
	task3BodyDeletion(t, "import Lean\n\ndef Seed := Nat\ntheorem a : True := True.intro\n", "  unif_hint (n : Nat) where\n    n =?= sorry\n    |- Seed =?= Nat\n")
}

func task3BodyDeletion(t *testing.T, kept, removed string) {
	t.Helper()
	h := task3History(t, map[string]string{task3Witness: kept + removed})
	row := task3Land(t, h, map[string]string{task3Witness: kept}, task3CLIConfig{})
	got := task3OnlyFile(t, row, task3Witness, task3Witness, "modified")
	task3RequireComplete(t, row, got)
	for _, side := range []string{"before", "after"} {
		if count := task3DeclCount(t, got, side, "theorem", "a"); count != 0 {
			t.Errorf("%s count for a = %d, want 0: %s", side, count, row.Files)
		}
	}
}

func TestRenameAndReplacementGiveSameTuple(t *testing.T) {
	const file = "Kernel/Facts.lean"
	const header = "import Kernel.Props\n\nnamespace Kernel\n"
	const footer = "\nend Kernel\n"
	h := task3History(t, map[string]string{
		"lakefile.toml":     "name = \"kernel\"\n\n[[lean_lib]]\nname = \"Kernel\"\n",
		"Kernel.lean":       "import Kernel.Props\n",
		"Kernel/Props.lean": "abbrev P : Prop := True\nabbrev Q : Prop := (0 : Nat) = 0\n",
		file:                header + "theorem old : P := by trivial\n" + footer,
	})
	var pairs []task3Pair
	for _, text := range []string{"theorem new : P := by trivial", "theorem new : Q := by rfl", "theorem new : Q := sorry"} {
		sha := h.remote.commitOn(h.base, factsAt(1), text, map[string]string{file: header + text + "\n" + footer})
		if parent := h.remote.git(h.remote.work, nil, "rev-parse", sha+"^1"); parent != h.base {
			t.Fatalf("parent of %s = %s, want %s", sha, parent, h.base)
		}
		pairs = append(pairs, task3Pair{h.base, sha})
	}
	rows := task3ReadRows(t, h, task3CLIConfig{}, pairs...)
	for i, row := range rows {
		got := task3OnlyFile(t, row, file, file, "modified")
		task3RequireComplete(t, row, got)
		wantAfter := []uint32{0, 0, 1}[i]
		if got.Before == nil || *got.Before != 0 || got.After == nil || *got.After != wantAfter || len(got.Declarations) != 2 {
			t.Fatalf("H%d want totals 0 and %d and two declarations, got %s", i+1, wantAfter, row.Files)
		}
		oldCount := task3DeclCount(t, got, "before", "theorem", "Kernel.old")
		newCount := task3DeclCount(t, got, "after", "theorem", "Kernel.new")
		if oldCount != 0 || newCount != wantAfter {
			t.Fatalf("H%d declaration counts = %d, %d, want 0, %d", i+1, oldCount, newCount, wantAfter)
		}
	}
	if !bytes.Equal(rows[0].Files, rows[1].Files) {
		t.Errorf("H1 and H2 files differ:\n%s\n%s", rows[0].Files, rows[1].Files)
	}
	if bytes.Equal(rows[0].Files, rows[2].Files) {
		t.Errorf("H3 files equal H1 despite its placeholder: %s", rows[2].Files)
	}
	for i, row := range rows[:2] {
		t.Logf("H%d %s", i+1, row.raw)
	}
}

func TestLeanReadStaleImportIsUncertain(t *testing.T) {
	rows := task3StaleImportRows(t)
	warm := task3OnlyFile(t, rows[0], task3Witness, task3Witness, "modified")
	task3RequireComplete(t, rows[0], warm)
	if warm.After == nil || *warm.After != 0 {
		t.Fatalf("warm commit never read the healthy import: %s", rows[0].Files)
	}
	bad := task3FindFile(t, rows[1], task3Witness)
	task3RequireUncertain(t, rows[1], bad, "after", "lean_build_failed")
	task3RequireCompleteIndependent(t, rows[1])
}

func TestLeanReadColdBuildIsolatesBrokenImport(t *testing.T) {
	const independent = "Quartz/Independent.lean"
	h := task3History(t, map[string]string{
		"Quartz.lean":            "import Quartz.Dependency\n",
		"Quartz/Dependency.lean": "theorem dependency : True := missingName\n",
	})
	row := task3Land(t, h, map[string]string{
		task3Witness: "import Quartz.Dependency\ntheorem witness : True := dependency\n",
		independent:  "theorem independent : True := by trivial\n",
	}, task3CLIConfig{})

	good := task3FindFile(t, row, independent)
	if good.Complete != 1 || good.Reason != "" || good.After == nil || *good.After != 0 ||
		task3DeclCount(t, good, "after", "theorem", "independent") != 0 {
		t.Fatalf("the healthy target must survive an unrelated cold library build failure: %s", row.Files)
	}
	task3RequireUncertain(t, row, task3FindFile(t, row, task3Witness), "after", "lean_build_failed")
}

func TestLeanReadDependencyFailureSides(t *testing.T) {
	const dependency = "Quartz/Dependency.lean"
	const witness = "import Quartz.Dependency\ntheorem witness : True := dependency\n"
	const independent = "theorem independent : True := True.intro\n"
	h := task3History(t, map[string]string{
		dependency:       "theorem dependency : True := missingName\n",
		task3Witness:     witness,
		task3Independent: independent,
	})
	stillBroken := h.remote.commitOn(h.base, factsAt(1), "Edit both targets with the dependency still broken", map[string]string{
		task3Witness:     witness + "-- Edit the dependent target.\n",
		task3Independent: independent + "-- Edit the independent target.\n",
	})
	fixed := h.remote.commitOn(stillBroken, factsAt(2), "Repair the dependency and edit both targets", map[string]string{
		dependency:       "theorem dependency : True := True.intro\n",
		task3Witness:     witness + "-- Read with the repaired dependency.\n",
		task3Independent: independent + "-- Edit the independent target again.\n",
	})
	rows := task3ReadRows(t, h, task3CLIConfig{}, task3Pair{h.base, stillBroken}, task3Pair{stillBroken, fixed})
	for _, tc := range []struct {
		name       string
		row        task3Row
		mergeFails bool
	}{
		{"both_sides", rows[0], true},
		{"first_parent_only", rows[1], false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := task3FindFile(t, tc.row, task3Witness)
			if got.OldPath != task3Witness || got.Status != "modified" {
				t.Fatalf("want a modified witness with both file sides present: %s", tc.row.Files)
			}
			task3RequireUncertain(t, tc.row, got, "before", "lean_build_failed")
			if tc.mergeFails {
				task3RequireUncertain(t, tc.row, got, "after", "lean_build_failed")
			} else if got.After == nil || *got.After != 0 || task3DeclCount(t, got, "after", "theorem", "witness") != 0 {
				t.Fatalf("the repaired merge side must have a certain zero count and declaration: %s", tc.row.Files)
			}
			task3RequireCompleteIndependent(t, tc.row)
		})
	}
}

func TestUncertainSideIsNullNotZero(t *testing.T) {
	row := task3StaleImportRows(t)[1]
	got := task3FindFile(t, row, task3Witness)
	if got.OldPath != task3Witness || got.NewPath != task3Witness || got.Status != "modified" || got.Before == nil || *got.Before != 0 {
		t.Fatalf("expected the full modified file identity and a certain zero before count, got %s", row.Files)
	}
	task3RequireUncertain(t, row, got, "after", "lean_build_failed")
	if task3DeclCount(t, got, "before", "theorem", "witness") != 0 {
		t.Errorf("certain declaration missing or miscounted: %s", row.Files)
	}
}

func task3StaleImportRows(t *testing.T) []task3Row {
	t.Helper()
	const broken = "Quartz/Dependency.lean"
	const other = task3Independent
	const witness = "import Quartz.Dependency\ntheorem witness : True := dependency\n"
	h := task3History(t, map[string]string{
		broken:       "theorem dependency : True := True.intro\n",
		task3Witness: witness,
		other:        "theorem independent : True := True.intro\n",
	})
	warm := h.remote.commitOn(h.base, factsAt(1), "Build the old import", map[string]string{task3Witness: witness + "\n-- Warm the dependency.\n"})
	bad := h.remote.commitOn(warm, factsAt(2), "Break one imported module", map[string]string{
		broken:       "theorem dependency : True := missingName\n",
		task3Witness: witness + "\n-- Read this commit.\n",
		other:        "theorem independent : True := by trivial\n",
	})
	return task3ReadRows(t, h, task3CLIConfig{}, task3Pair{h.base, warm}, task3Pair{warm, bad})
}

func TestLeanReadToolchainNotSupported(t *testing.T) {
	h := task3History(t, map[string]string{"lean-toolchain": "leanprover/lean4:v4.35.0\n"})
	row := task3Land(t, h, map[string]string{task3Witness: task3Clean}, task3CLIConfig{})
	task3RequireUncertain(t, row, task3Added(t, row, task3Witness), "after", "lean_toolchain_not_supported")
}

func TestLeanReadNotAModule(t *testing.T) {
	const file = "lakefile.lean"
	const config = "import Lake\nopen Lake DSL\npackage quartz\nlean_lib Quartz\n"
	h := task3History(t, map[string]string{"lakefile.toml": "", file: config})
	row := task3Land(t, h, map[string]string{file: config + "\n-- Another configuration comment.\n"}, task3CLIConfig{})
	got := task3OnlyFile(t, row, file, file, "modified")
	task3RequireUncertain(t, row, got, "before", "lean_not_a_module")
	task3RequireUncertain(t, row, got, "after", "lean_not_a_module")
}

func TestLeanReadImportMissing(t *testing.T) {
	task3RefusedAddition(t, "import Quartz.NeverDefined\n"+task3Clean, "lean_import_missing", task3CLIConfig{})
}

func TestLeanReadDoesNotCompile(t *testing.T) {
	task3RefusedAddition(t, task3Clean+"theorem broken : True := missingName\n", "lean_does_not_compile", task3CLIConfig{})
}

func TestLeanReadTimeout(t *testing.T) {
	task3RefusedAddition(t, "import Lean\nrun_cmd IO.sleep 5000\n"+task3Clean, "lean_timeout", task3CLIConfig{readerTimeout: time.Second})
}

func TestLeanReadKilledReaderIsUncertain(t *testing.T) {
	lean := task3Tool(t, "lean")
	marker := filepath.Join(t.TempDir(), "signaled")
	stub := task3Script(t, `if [ "$1" = --run ] && [ "$3" = read ]; then
    printf '%s\n' entered > `+task3ShellQuote(marker)+`
    kill -KILL "$$"
fi
exec `+task3ShellQuote(lean)+` "$@"
`)
	task3RefusedAddition(t, task3Clean, "lean_reader_failed", task3CLIConfig{leanBin: stub})
	if data, err := os.ReadFile(marker); err != nil || string(data) != "entered\n" {
		t.Fatalf("reader did not reach its signal control: %v (%q)", err, data)
	}
}

func TestLeanReadCustomCommandTheorem(t *testing.T) {
	h := task3History(t, map[string]string{"Quartz/Helpers.lean": "import Lean\nmacro \"proves \" name:ident : command => `(theorem $name : True := True.intro)\n"})
	row := task3Land(t, h, map[string]string{task3Witness: "import Quartz.Helpers\nproves bloom\n"}, task3CLIConfig{})
	task3RequireUncertain(t, row, task3Added(t, row, task3Witness), "after", "lean_custom_command_theorem")
}

func TestRocqSideNotRead(t *testing.T) {
	h := task3History(t, nil)
	const file = "Example.v"
	row := task3Land(t, h, map[string]string{file: "Theorem ready : True. Proof. exact I. Qed.\n"}, task3CLIConfig{})
	task3RequireUncertain(t, row, task3Added(t, row, file), "after", "rocq_not_read")
}

func TestLeanReadRefusedShapes(t *testing.T) {
	const control = "Quartz/AcceptedControl.lean"
	shapes := []string{"HashNumeralDef", "DotNumeralSuffix", "RefusedNumeral"}
	files := map[string]string{control: "def t := 1\n"}
	for _, name := range shapes {
		files["Quartz/"+name+".lean"] = task3Task2File(t, name, "Witness.lean")
	}
	files["Quartz/HashNumeralDef.lean"] = "def a := 5\n"
	files[control] = "def t := missingName\n"
	row := task3Land(t, task3History(t, nil), files, task3CLIConfig{readers: 2})
	if len(row.files) != len(files) {
		t.Fatalf("want one file for each shape and the control, got %s", row.Files)
	}
	added := func(t *testing.T, path string) task3File {
		t.Helper()
		got := task3FindFile(t, row, path)
		if got.OldPath != "" || got.Status != "added" || got.Before != nil {
			t.Fatalf("want %s added with a null before count, got %s", path, row.Files)
		}
		return got
	}
	for _, name := range shapes {
		t.Run(name, func(t *testing.T) {
			task3RequireUncertain(t, row, added(t, "Quartz/"+name+".lean"), "after", "lean_does_not_compile")
		})
	}
	t.Run("AcceptedControl", func(t *testing.T) {
		got := added(t, control)
		if got.Complete != 1 || got.Reason != "" || got.After == nil || *got.After != 0 || len(got.Declarations) != 1 ||
			task3DeclCount(t, got, "after", "def", "t") != 0 {
			t.Fatalf("want the control complete with one def t and a certain zero count, got %s", row.Files)
		}
	})
}

func TestLeanReadLemmaOptionOff(t *testing.T) {
	const imported = "Batteries/Tactic/Lemma.lean"
	h := task3History(t, map[string]string{
		"lakefile.toml":  "name = \"quartz\"\n\n[[lean_lib]]\nname = \"Quartz\"\n\n[[lean_lib]]\nname = \"Batteries\"\n",
		"Batteries.lean": "import Batteries.Tactic.Lemma\n",
		imported:         task3Task2File(t, "batteries", imported),
	})
	for _, tc := range []struct{ fixture, reason string }{{"BatteriesLemmaOff", "lean_does_not_compile"}, {"BatteriesLemma", ""}} {
		t.Run(tc.fixture, func(t *testing.T) {
			text := task3Task2File(t, tc.fixture, "Witness.lean")
			row := task3Land(t, h, map[string]string{task3Witness: text}, task3CLIConfig{})
			if tc.reason == "" {
				task3RequireAddedDecl(t, row, task3Witness, "lemma", "kept", 1)
				return
			}
			task3RequireUncertain(t, row, task3Added(t, row, task3Witness), "after", tc.reason)
		})
	}
}

func task3Task2File(t *testing.T, dir, file string) string {
	t.Helper()
	path := filepath.Join("leanreader", "testdata", dir, file)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func task3RefusedAddition(t *testing.T, text, reason string, config task3CLIConfig) {
	t.Helper()
	h := task3History(t, nil)
	row := task3Land(t, h, map[string]string{task3Witness: text}, config)
	task3RequireUncertain(t, row, task3Added(t, row, task3Witness), "after", reason)
}

func task3History(t *testing.T, base map[string]string) *proofHistory {
	t.Helper()
	files := map[string]string{
		"lakefile.toml": "name = \"quartz\"\n\n[[lean_lib]]\nname = \"Quartz\"\n",
		"Quartz.lean":   "-- Quartz library\n",
	}
	maps.Copy(files, base)
	return newProofHistory(t, proofRepo, files)
}

func task3Land(t *testing.T, h *proofHistory, files map[string]string, config task3CLIConfig) task3Row {
	t.Helper()
	sha := h.remote.commitOn(h.base, factsAt(1), "Edit fixture", files)
	return task3ReadRows(t, h, config, task3Pair{h.base, sha})[0]
}

func task3ReadRows(t *testing.T, h *proofHistory, config task3CLIConfig, pairs ...task3Pair) []task3Row {
	t.Helper()
	var input strings.Builder
	for _, pair := range pairs {
		fmt.Fprintln(&input, pair.parent, pair.sha)
	}
	var out bytes.Buffer
	task3RunCLI(t, h, pairs, config, strings.NewReader(input.String()), &out)
	decoder := json.NewDecoder(bytes.NewReader(out.Bytes()))
	rows := make([]task3Row, len(pairs))
	for i, pair := range pairs {
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			t.Fatalf("row %d: %v\n%s", i, err, out.Bytes())
		}
		row := &rows[i]
		if err := json.Unmarshal(raw, row); err != nil {
			t.Fatalf("decode row: %v\n%s", err, raw)
		}
		row.raw = raw
		if row.SHA != pair.sha || row.FirstParent != pair.parent {
			t.Fatalf("row %d identity = %s / %s, want %s / %s", i, row.FirstParent, row.SHA, pair.parent, pair.sha)
		}
		var rawFiles []map[string]json.RawMessage
		if err := json.Unmarshal(row.Files, &rawFiles); err != nil || rawFiles == nil {
			t.Fatalf("want files array: %v\n%s", err, raw)
		}
		for _, rawFile := range rawFiles {
			for _, field := range []string{"old_path", "new_path", "status", "before_count", "after_count", "complete", "reason", "declarations"} {
				value, exists := rawFile[field]
				if !exists {
					t.Fatalf("missing file field %q: %s", field, row.Files)
				}
				if field != "before_count" && field != "after_count" && bytes.Equal(value, []byte("null")) {
					t.Fatalf("unexpected null file field %q: %s", field, row.Files)
				}
			}
		}
		if err := json.Unmarshal(row.Files, &row.files); err != nil {
			t.Fatalf("decode files: %v\n%s", err, row.Files)
		}
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("expected %d rows, extra output %s (%v)", len(rows), extra, err)
	}
	return rows
}

func task3OnlyFile(t *testing.T, row task3Row, oldPath, newPath, status string) task3File {
	t.Helper()
	if len(row.files) != 1 {
		t.Fatalf("want one file, got %s", row.Files)
	}
	got := row.files[0]
	if got.OldPath != oldPath || got.NewPath != newPath || got.Status != status {
		t.Fatalf("want %s %q -> %q, got %s", status, oldPath, newPath, row.Files)
	}
	return got
}

func task3Added(t *testing.T, row task3Row, path string) task3File {
	t.Helper()
	got := task3OnlyFile(t, row, "", path, "added")
	if got.Before != nil {
		t.Fatalf("absent before side must be null: %s", row.Files)
	}
	return got
}

func task3FindFile(t *testing.T, row task3Row, path string) task3File {
	t.Helper()
	for _, got := range row.files {
		if got.NewPath == path {
			return got
		}
	}
	t.Fatalf("missing %q: %s", path, row.Files)
	return task3File{}
}

func task3RequireComplete(t *testing.T, row task3Row, got task3File) {
	t.Helper()
	if row.Evidence != task3Complete || got.Complete != 1 || got.Reason != "" {
		t.Fatalf("want complete declarations with empty reason, got %s %s", row.Evidence, row.Files)
	}
}

func task3RequireCompleteIndependent(t *testing.T, row task3Row) {
	t.Helper()
	got := task3FindFile(t, row, task3Independent)
	if got.OldPath != task3Independent || got.Status != "modified" || got.Complete != 1 || got.Reason != "" ||
		got.Before == nil || *got.Before != 0 || got.After == nil || *got.After != 0 ||
		task3DeclCount(t, got, "before", "theorem", "independent") != 0 ||
		task3DeclCount(t, got, "after", "theorem", "independent") != 0 {
		t.Fatalf("the independent target must be complete with a certain zero on both sides: %s", row.Files)
	}
}

func task3RequireAddedDecl(t *testing.T, row task3Row, path, kind, name string, want uint32) {
	t.Helper()
	got := task3Added(t, row, path)
	task3RequireComplete(t, row, got)
	if len(got.Declarations) != 1 || got.After == nil || *got.After != want || task3DeclCount(t, got, "after", kind, name) != want {
		t.Fatalf("want a single %s %s with file and declaration count %d, got %s", kind, name, want, row.Files)
	}
}

func task3DeclCount(t *testing.T, got task3File, side, kind, name string) uint32 {
	t.Helper()
	var matches int
	var count uint32
	for _, decl := range got.Declarations {
		if decl.Side == side && decl.Kind == kind && decl.Name != nil && *decl.Name == name {
			matches++
			count = decl.Count
		}
	}
	if matches != 1 {
		t.Fatalf("want one %s %s %s, got %d in %+v", side, kind, name, matches, got.Declarations)
	}
	return count
}

func task3RequireUncertain(t *testing.T, row task3Row, got task3File, side, reason string) {
	t.Helper()
	count := got.After
	if side == "before" {
		count = got.Before
	}
	if row.Evidence != task3Incomplete || got.Reason != reason || got.Complete != 0 || count != nil || got.Declarations == nil {
		t.Fatalf("want %s side incomplete with null count and reason %q, got %s %s", side, reason, row.Evidence, row.Files)
	}
	for _, decl := range got.Declarations {
		if decl.Side == side {
			t.Fatalf("uncertain %s side leaked a declaration: %s", side, row.Files)
		}
	}
}

func task3ShellQuote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", "'\"'\"'") + "'"
}

func task3Script(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "command")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func task3Tool(t *testing.T, name string) string {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" || os.Getenv("LEAN_READER_R24") != "" {
		lean := readerToolchain(t, "LEAN_READER_R24")
		path, err := exec.LookPath(filepath.Join(filepath.Dir(lean), name))
		if err != nil {
			t.Fatalf("find %s beside pinned Lean: %v", name, err)
		}
		return path
	}
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("find %s from the pinned toolchain on PATH: %v", name, err)
	}
	return path
}
