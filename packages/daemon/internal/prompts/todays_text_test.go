package prompts

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden fixtures this package pins")

func TestTodaysRoleTextsKeepEveryByte(t *testing.T) {
	t.Parallel()
	const golden = "testdata/todays-texts.sha256"
	stateDir := t.TempDir()
	if _, err := New(stateDir); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(stateDir, "prompts", "roles")
	var got []string
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, path)
		got = append(got, fmt.Sprintf("%x  %s", sha256.Sum256(body), name))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if *updateGolden {
		if err := os.WriteFile(golden, []byte(strings.Join(got, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	body, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Split(strings.TrimSpace(string(body)), "\n")
	if len(want) < len(composeRows) {
		t.Fatalf("%s names %d texts, fewer than the %d roles", golden, len(want), len(composeRows))
	}
	for _, line := range want {
		if !slices.Contains(got, line) {
			t.Errorf("today's way does not write the text %q", line)
		}
	}
	for _, line := range got {
		if !slices.Contains(want, line) {
			t.Errorf("today's way writes the text %q, which %s does not name", line, golden)
		}
	}
}
