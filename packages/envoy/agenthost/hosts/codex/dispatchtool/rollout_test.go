package dispatchtool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func turnContext(cwd string) string {
	return `{"timestamp":"2027-01-02T10:00:01.000Z","type":"turn_context","payload":{"cwd":"` + cwd + `","model":"gpt"}}`
}

func filler(bytes int) []string {
	line := `{"type":"response_item","payload":{"type":"message","content":[{"type":"output_text","text":"` + strings.Repeat("x", 1000) + `"}]}}`
	lines := make([]string, 0, bytes/len(line)+1)
	for written := 0; written < bytes; written += len(line) + 1 {
		lines = append(lines, line)
	}
	return lines
}

func overlong(bytes int) string {
	return `{"type":"response_item","payload":{"type":"message","content":[{"type":"output_text","text":"` + strings.Repeat("y", bytes) + `"}]}}`
}

func TestLatestTurnCwdReadsBackAcrossChunksAndSkipsOverlongLines(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, row := range []struct {
		name  string
		lines []string
		want  string
	}{
		{
			"the last turn_context, far behind the end, past a line over 1 MiB",
			append(append(append([]string{turnContext("/turn/a")}, filler(600<<10)...), turnContext("/turn/b"), overlong(2<<20)), filler(700<<10)...),
			"/turn/b",
		},
		{
			"a turn_context line over 1 MiB is not read",
			append(append([]string{turnContext("/turn/a")}, filler(300<<10)...), `{"type":"turn_context","payload":{"cwd":"/turn/b","pad":"`+strings.Repeat("z", 2<<20)+`"}}`),
			"/turn/a",
		},
		{
			"a turn_context that starts the file",
			append([]string{turnContext("/turn/first")}, filler(300<<10)...),
			"/turn/first",
		},
		{"no turn_context", filler(10 << 10), ""},
		{"an empty rollout", nil, ""},
	} {
		path := filepath.Join(dir, strings.ReplaceAll(row.name, " ", "-")+".jsonl")
		if err := os.WriteFile(path, []byte(strings.Join(row.lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := latestTurnCwd(path); got != row.want {
			t.Errorf("%s: latestTurnCwd = %q; want %q", row.name, got, row.want)
		}
	}
	if got := latestTurnCwd(filepath.Join(dir, "missing.jsonl")); got != "" {
		t.Errorf("a missing rollout gave %q", got)
	}
	if got := latestTurnCwd(dir); got != "" {
		t.Errorf("a directory gave %q", got)
	}
}
