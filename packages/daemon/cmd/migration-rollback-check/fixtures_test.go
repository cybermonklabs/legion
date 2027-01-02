//go:build cgo

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const recordedProbe = daemon + "/internal/store/migrations/20990101000000_probe.up.sql"

func fileSum(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// unnamedRelease stands for the commit of a previous release that no record names.
const unnamedRelease = "0123456789abcdef0123456789abcdef01234567"

const taskFenceVersion = 20270102020259

func shippedTaskFenceRecord(t *testing.T) acceptedMigration {
	t.Helper()
	i := slices.IndexFunc(acceptedMigrations, func(r acceptedMigration) bool { return r.version == taskFenceVersion })
	if i < 0 {
		t.Fatal("no compiled-in record of 20270102020259_task_fence_triggers")
	}
	return acceptedMigrations[i]
}

// replayOverlayFixture is the previous release's files that the replay's overlay changes, as a tree
// under packages/daemon: testdb's template and its names, and the way-back chain this tree carries.
func replayOverlayFixture(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"internal/testpg/testdb/template.go": "package testdb\n\nimport (\n\t\"fmt\"\n)\n\n" +
			"func (s *Template) prepare(ctx context.Context, templateURL string) error {\n" +
			"\tif err := s.migrate(ctx, templateURL); err != nil {\n\t\treturn fmt.Errorf(\"migrate the template database: %w\", err)\n\t}\n\treturn nil\n}\n\n" +
			"func (s *Template) clone(t testing.TB, borrowed string) string {\n\tclone := borrowed\n\treturn clone\n}\n",
		"internal/testpg/testdb/testdb.go":  "func RandomName(prefix string) (string, error) {\n\treturn prefix + \"_\" + hex.EncodeToString(suffix[:]), nil\n}\n",
		"internal/testrollback/rollback.go": previousWayBackChain(t),
	}
}

// previousWayBackChain is internal/testrollback/rollback.go as this tree has it: the chain of ways back
// that the previous release's tests run, whose Run the overlay changes.
func previousWayBackChain(t *testing.T) string {
	t.Helper()
	source, err := os.ReadFile("../../internal/testrollback/rollback.go")
	if err != nil {
		t.Fatalf("read the way-back chain: %v", err)
	}
	return string(source)
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, source := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
