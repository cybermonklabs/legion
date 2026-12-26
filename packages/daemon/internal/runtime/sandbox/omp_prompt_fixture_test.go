package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func withPromptFile(t *testing.T, argv []string, text string) []string {
	t.Helper()
	at := slices.Index(argv, "--append-system-prompt")
	if at < 0 || at+1 == len(argv) {
		t.Fatalf("the agent argv %q names no --append-system-prompt file", argv)
	}
	path := filepath.Join(t.TempDir(), filepath.Base(argv[at+1]))
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	argv = slices.Clone(argv)
	argv[at+1] = path
	return argv
}
