package bashintercept

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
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
	for _, tc := range []struct {
		pattern, flags, command string
		block                   bool
	}{
		{"READ", "y", "READ x", true},
		{"^cat.notes", "s", "cat\nnotes", true},
		{"^b", "m", "a\rb", true},
		{"^b", "m", "a\u2028b", true},
		{"b$", "m", "b\rc", true},
		{"^x.y$", "", "x\u2028y", false},
		{`^[.$^]\.$`, "", "x; $.", true},
		{`\bcat`, "", "écat", true},
		{`\Bcat`, "", "écat", false},
		{`^\Acat`, "", "Acat", true},
		{`^\p{L}$`, "", "p{L}", true},
		{`^[\P]$`, "", "P", true},
		{`a)(b`, "y", "ab", false},
		{`^echo .$`, "", "echo 😀", false},
		{`^echo ..$`, "", "echo 😀", true},
		{`^echo 😀+$`, "", "echo 😀", true},
		{`^[😀]$`, "", "😀", false},
		{`^[😀]{2}$`, "", "😀", true},
		{`^k$`, "i", "K", false},
		{`^k$`, "i", "K", true},
		{`^\c1$`, "", `\c1`, true},
		{`^\c1$`, "", "c1", false},
		{`^\c_$`, "", `\c_`, true},
		{`^\c_$`, "", "\x1f", false},
		{`^\c[$`, "", "\x1b", false},
		{`^[a-z-[aeiou]]$`, "", "b", false},
		{`^[a-z-[aeiou]]$`, "", "b]", true},
		{`^[[:alpha:]]`, "", "a]", true},
		{`^[[:alpha:]]`, "", "[", false},
		{`^[\d-z]$`, "", "-", true},
		{`^\k<n>$`, "", "k<n>", true},
		{`^\u{2}$`, "", "uu", true},
		{`^\x4$`, "", "x4", true},
		{`^\u12$`, "", "u12", true},
		{`\uD83D`, "", "😀", true},
	} {
		if block, _, _ := Check(tc.command, []string{"read"}, []Rule{{Pattern: tc.pattern, Flags: tc.flags, Tool: "read"}}); block != tc.block {
			t.Errorf("pattern %q with flags %q on %q blocked = %t, want %t", tc.pattern, tc.flags, tc.command, block, tc.block)
		}
	}
}
