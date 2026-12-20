package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRebuiltOnlyComposition(t *testing.T) {
	state := t.TempDir()
	composer, err := New(state)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(state, "prompts", "roles") + string(filepath.Separator)
	for _, composition := range everyComposition() {
		t.Run(composition.name, func(t *testing.T) {
			paths, err := composition.compose(composer)
			if err != nil || len(paths) != 1 {
				t.Fatalf("compose: paths %v, %v; want one rebuilt assembly", paths, err)
			}
			if !strings.HasPrefix(paths[0], root) {
				t.Fatalf("composition is outside the rebuilt snapshots: %s", paths[0])
			}
			if body, err := os.ReadFile(paths[0]); err != nil || len(body) == 0 {
				t.Fatalf("read rebuilt assembly: %d bytes, %v", len(body), err)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(state, "prompts", "legacy")); !os.IsNotExist(err) {
		t.Fatalf("legacy snapshots were created: %v", err)
	}
}
