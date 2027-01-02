package bashintercept

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
)

type goldenRow struct {
	Command  string
	Tools    []string
	Block    bool
	Message  string
	Tool     string
	Segments []Segment
}

func goldenRows(t *testing.T) []goldenRow {
	t.Helper()
	f, err := os.Open("testdata/golden.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	var header struct{ Version string }
	if !scan.Scan() {
		t.Fatal("missing upstream version in golden fixture")
	}
	if err := json.Unmarshal(scan.Bytes(), &header); err != nil || header.Version != "18.18.6" {
		t.Fatalf("golden header %s must name Oh My Pi 18.18.6: %v", scan.Bytes(), err)
	}
	var rows []goldenRow
	for scan.Scan() {
		var row goldenRow
		if err := json.Unmarshal(scan.Bytes(), &row); err != nil {
			t.Fatalf("golden row %d: %v", len(rows)+2, err)
		}
		if row.Segments == nil {
			t.Fatalf("golden row %d has no segment expectation", len(rows)+2)
		}
		rows = append(rows, row)
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	corpus, err := os.ReadFile("testdata/corpus.txt")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	for line := range strings.SplitSeq(string(corpus), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var command string
		if err := json.Unmarshal([]byte(line), &command); err != nil {
			t.Fatal(err)
		}
		for _, tools := range [][]string{{"bash", "read", "write", "edit"}, {"bash", "read", "grep", "glob", "edit", "write"}} {
			if n >= len(rows) || rows[n].Command != command || !slices.Equal(rows[n].Tools, tools) {
				t.Fatalf("golden row %d must cover %q with %v; regenerate golden.jsonl", n+2, command, tools)
			}
			n++
		}
	}
	if n == 0 || n != len(rows) {
		t.Fatalf("corpus requires %d rows; golden fixture has %d", n, len(rows))
	}
	return rows
}

func TestCheckMatchesOmp(t *testing.T) {
	for _, row := range goldenRows(t) {
		block, message, tool := Check(row.Command, row.Tools, Default)
		if block != row.Block || message != row.Message || tool != row.Tool {
			t.Errorf("Check(%q, %v) = (%t, %q, %q), want (%t, %q, %q)", row.Command, row.Tools, block, message, tool, row.Block, row.Message, row.Tool)
		}
	}
}

func TestSegments(t *testing.T) {
	for _, row := range goldenRows(t) {
		if got := Segments(row.Command); !slices.Equal(got, row.Segments) {
			t.Errorf("Segments(%q) = %+v, want %+v", row.Command, got, row.Segments)
		}
	}
}

func TestConfiguredRules(t *testing.T) {
	rules := []Rule{
		{Pattern: "(", Tool: "write"},
		{Pattern: ".", Flags: "ii", Tool: "write"},
		{Pattern: "READ", Flags: "y", Tool: "write"},
		{Pattern: "READ", Flags: "ig", Tool: "read", Message: "Read it."},
	}
	command := "echo; MODE=x read notes.txt"
	if block, message, tool := Check(command, []string{"read", "write"}, rules); !block || message != "Blocked: Read it.\n\nOriginal command: "+command || tool != "read" {
		t.Fatalf("Check = (%t, %q, %q), want the first usable rule's message and tool", block, message, tool)
	}
	if block, _, _ := Check("echo READ", []string{"write"}, rules); block {
		t.Fatal("a sticky regex matched away from the start")
	}
	if block, _, _ := Check("cat notes.txt", []string{"read"}, []Rule{}); block {
		t.Fatal("an explicitly empty rule list must not use defaults")
	}
}

func TestConfiguredRulesMatchOmp(t *testing.T) {
	f, err := os.Open("testdata/configured-golden.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	corpus, err := os.ReadFile("testdata/configured-corpus.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	inputs := strings.Split(strings.TrimSuffix(string(corpus), "\n"), "\n")
	scan := bufio.NewScanner(f)
	if !scan.Scan() || scan.Text() != `{"version":"18.18.6"}` {
		t.Fatal("missing pinned Oh My Pi version")
	}
	t.Cleanup(func() { Configure(nil) })
	spec := hooks.Spec{Event: hooks.PreToolUse, Type: hooks.TypeLegion, GoName: "bash-interceptor"}
	tools := []string{"read"}
	const sampleRows = 2048
	for i := range len(inputs) + sampleRows {
		var row struct {
			Pattern, Flags, Command string
			Compiles, Block         bool
			Refusal                 *string
		}
		if !scan.Scan() {
			t.Fatalf("missing golden row %d", i+1)
		}
		if err := json.Unmarshal(scan.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		if row.Refusal == nil {
			t.Fatalf("configured golden row %d has no refusal class", i+1)
		}
		if i < len(inputs) {
			var key [3]string
			if err := json.Unmarshal([]byte(inputs[i]), &key); err != nil {
				t.Fatal(err)
			}
			if key != [3]string{row.Pattern, row.Flags, row.Command} {
				t.Fatalf("configured golden row %d does not match its corpus", i+1)
			}
		}
		rules := []Rule{{Pattern: row.Pattern, Flags: row.Flags, Tool: "read", Message: "Read instead."}}
		if err := Configure(rules); err != nil {
			if !strings.Contains(err.Error(), `rule 1 for "read"`) || *row.Refusal == "" {
				t.Errorf("Configure(%q, %q): unexpected refusal %v", row.Pattern, row.Flags, err)
			}
			if block, _, _ := Check(row.Command, tools, rules); block {
				t.Errorf("Check applied refused rule %q with flags %q", row.Pattern, row.Flags)
			}
			continue
		}
		if !row.Compiles {
			t.Errorf("Configure accepted %q with flags %q, which JavaScript rejects", row.Pattern, row.Flags)
			continue
		}
		out := runCommand(t, spec, hooks.PreToolUse, "bash", row.Command, tools)
		decision := hooks.Parse(hooks.PreToolUse, spec, out)
		if got := decision.Verdict == hooks.VerdictDeny; got != row.Block || out.Exit != 0 && out.Exit != 2 {
			t.Errorf("rule %q flags %q on %q: verdict %s exit %d; omp compiled=%t blocked=%t", row.Pattern, row.Flags, row.Command, decision.Verdict, out.Exit, row.Compiles, row.Block)
		}
	}
	if scan.Scan() || scan.Err() != nil {
		t.Fatalf("unexpected configured golden data after corpus: %v", scan.Err())
	}
}
