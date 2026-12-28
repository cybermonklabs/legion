package main

import (
	"bytes"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

type leanOracleCase struct {
	name                string
	certainty           string
	text                string
	total               uint32
	declarations        []oracleDeclaration
	elaboratedSorry     bool
	externalDeclaration bool
}

type oracleDeclaration struct {
	kind  string
	name  string
	count uint32
}

func TestLeanReaderMatchesOracle(t *testing.T) {
	t.Parallel()
	for _, fixture := range leanOracleCases {
		t.Run(fixture.name, func(t *testing.T) {
			got := readLean([]byte(fixture.text), nil)
			if fixture.certainty == "closure" || fixture.certainty == "deriving-closure" {
				if !got.certain {
					t.Fatalf("reader refused the fixture before checking its imports: %+v", got)
				}
				return
			}
			if !got.certain {
				if fixture.certainty == "certain" {
					t.Fatalf("reader refused an allowed fixture: %+v", got)
				}
				return
			}
			if fixture.certainty == "unknown" {
				t.Errorf("reader marked an unsupported fixture certain")
			}
			if fixture.elaboratedSorry {
				t.Errorf("Lean elaborated a declaration that uses sorryAx without a placeholder node")
			}
			if fixture.externalDeclaration {
				t.Errorf("Lean added a declaration outside the declarations in the source")
			}
			if got.count != fixture.total {
				t.Errorf("file total = %d, Lean = %d", got.count, fixture.total)
			}
			declarations := make([]oracleDeclaration, 0, len(got.declarations))
			for _, d := range got.declarations {
				decl := oracleDeclaration{kind: d.Kind, count: d.Count}
				if d.Name != nil {
					decl.name = *d.Name
				}
				declarations = append(declarations, decl)
			}
			if !slices.Equal(declarations, fixture.declarations) {
				t.Errorf("declarations = %+v, Lean = %+v", declarations, fixture.declarations)
			}
		})
	}
}

func TestLeanOracleImportClosure(t *testing.T) {
	t.Parallel()
	closure, err := os.ReadFile("testdata/lean-oracle/Closure.lean")
	if err != nil {
		t.Fatal(err)
	}
	h := newProofHistory(t, proofRepo, map[string]string{
		"lakefile.toml":       "name = \"quartz\"\n\n[[lean_lib]]\nname = \"Quartz\"\n",
		"Quartz/Closure.lean": string(closure),
		"Quartz/Trail.lean":   "import Quartz.Closure\n",
	})
	additions := map[string]string{}
	certain := map[string]bool{}
	for _, fixture := range leanOracleCases {
		switch fixture.certainty {
		case "closure", "deriving-closure":
		default:
			if fixture.name != "r5-hash-iris" {
				continue
			}
		}
		path := "Quartz/" + fixture.name + ".lean"
		additions[path] = strings.Replace(fixture.text, "import Closure\n", "import Quartz.Trail\n", 1)
		certain[path] = fixture.certainty == "certain"
	}
	if len(additions) != 3 {
		t.Fatalf("want two refusal controls and one accepted oracle side, got %d", len(additions))
	}
	sha := h.landed("Add samples", additions)
	_, files, err := h.job(factsAt(3)).proofFiles(t.Context(), &repoRead{dir: h.remote.bare}, h.base, sha)
	if err != nil || len(files) != len(additions) {
		t.Fatalf("got %d evidence rows, error %v", len(files), err)
	}
	for _, file := range files {
		wantCertain, ok := certain[file.NewPath]
		if !ok {
			t.Fatalf("unexpected evidence row %+v", file)
		}
		if wantCertain && (file.After == nil || *file.After != 0 || len(file.Declarations) != 1) ||
			!wantCertain && (file.After != nil || file.Reason != proofLeanCommand) {
			t.Errorf("certainty %t for %s, got %+v", wantCertain, file.NewPath, file)
		}
	}
}

func TestLeanHashCommandsMatchOracle(t *testing.T) {
	t.Parallel()
	const directory = "testdata/lean-oracle/"
	data, err := os.ReadFile(directory + "hash-tokens.tsv")
	if err != nil {
		t.Fatal(err)
	}
	commands := make(map[string]bool)
	for _, row := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		token, kind, ok := strings.Cut(row, "\t")
		if !ok || !strings.HasPrefix(token, "#") || kind != "command" && kind != "other" {
			t.Fatalf("invalid hash token row %q", row)
		}
		if kind == "command" {
			commands[token] = true
		}
	}
	if len(commands) == 0 {
		t.Fatal("Lean reported no hash commands")
	}
	for token := range commands {
		if !leanHashCommands[token] {
			t.Errorf("reader is missing Lean hash command %q", token)
		}
	}
	for token := range leanHashCommands {
		if !commands[token] {
			t.Errorf("reader lists %q as a hash command that Lean did not report", token)
		}
	}

	t.Run("live", func(t *testing.T) {
		if os.Getenv("LEAN_SYSROOT") == "" {
			t.Skip("set LEAN_SYSROOT to verify the token table against Lean")
		}
		cmd := exec.CommandContext(t.Context(), "sh", directory+"run-oracle.sh", "--hash-tokens")
		got, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("read Lean hash token table: %v\n%s", err, got)
		}
		if !bytes.Equal(got, data) {
			t.Errorf("Lean hash token table:\n%s\nchecked-in token table:\n%s", got, data)
		}
	})
}
