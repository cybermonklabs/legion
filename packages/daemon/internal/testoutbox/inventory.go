// Package testoutbox holds the source inventory shared by the outbox rewrite tests.
package testoutbox

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

var (
	updatePayload = regexp.MustCompile(`(?is)\bupdate\s+(?:public\.)?outbox(?:\s+(?:as\s+)?\w+)?\s+set\b[^;]*\bpayload\s*=`)
	upsertPayload = regexp.MustCompile(`(?is)\binsert\s+into\s+(?:public\.)?outbox\b[^;]*\bdo\s+update\s+set\b[^;]*\bpayload\s*=`)
)

// RequireRewriteInventory checks that each payload-writing statement has a test or is a replacing upsert.
func RequireRewriteInventory(t *testing.T) {
	t.Helper()
	expected := map[string]string{
		"internal/record/intake_failures.go:countIntakeGiveUp":  "record/countIntakeGiveUp",
		"internal/record/rename.go:RenameIssueRepository":       "record/RenameIssueRepository",
		"internal/record/slot_binding.go:clearSlotBindings":     "record/clearSlotBindings",
		"internal/record/store.go:ReleaseHeldCatchUp":           "record/ReleaseHeldCatchUp",
		"internal/record/store.go:NameUndeliveredHookPrompt":    "record/NameUndeliveredHookPrompt",
		"internal/record/store.go:EnqueueGatedSteps":            "replacing upsert",
		"internal/record/store.go:EnqueueDesignGates":           "replacing upsert",
		"internal/store/merge_read_slot.go:CheckpointMergeRead": "store/CheckpointMergeRead",
		"internal/store/release_records.go:retellStarts":        "store/retellStarts",
	}
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the daemon source")
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(testcheckout.Runfile(source))))
	found := map[string]int{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, declaration := range file.Decls {
			function := "<package>"
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				function = fn.Name.Name
			}
			ast.Inspect(declaration, func(node ast.Node) bool {
				literal, ok := node.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return true
				}
				text, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Errorf("%s: %v", fset.Position(literal.Pos()), err)
					return true
				}
				if !updatePayload.MatchString(text) && !upsertPayload.MatchString(text) {
					return true
				}
				key := filepath.ToSlash(rel) + ":" + function
				found[key]++
				if _, ok := expected[key]; !ok {
					t.Errorf("unclassified payload rewrite %s at %s", key, fset.Position(literal.Pos()))
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) == 0 {
		t.Fatal("no payload-writing statements found")
	}
	for site, disposition := range expected {
		if found[site] != 1 {
			t.Errorf("%s has %d statements, want one (%s)", site, found[site], disposition)
		}
		t.Logf("payload-writing statement %s: %s", site, disposition)
	}
	t.Logf("payload-writing statements: %d", len(found))
}
