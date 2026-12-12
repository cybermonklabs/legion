package daemon

import (
	"bytes"
	"go/ast"
	"go/format"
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

var outboxMutation = regexp.MustCompile(`(?is)\b(?:delete\s+from|update)\s+(?:public\.)?outbox\b`)
var outboxUpsert = regexp.MustCompile(`(?is)\binsert\s+into\s+(?:public\.)?outbox\b[^;]*\bon\s+conflict\b[^;]*\bdo\s+update\b`)

// TestEveryOutboxChangeHasReadableGuard inventories the SQL that can change an existing outbox
// row. Every owner must lock and decode its candidates and use the SQL predicate. The two query
// declarations in record/store.go are attributed to the functions that execute them.
func TestEveryOutboxChangeHasReadableGuard(t *testing.T) {
	t.Parallel()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the daemon source")
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(testcheckout.Runfile(source))))
	type owner struct{ source, sql string }
	owners := map[string]owner{}
	mutations := map[string]int{}
	aliases := map[string]string{
		"internal/record/store.go:claimRowSQL":          "internal/record/store.go:ClaimRow",
		"internal/record/store.go:markPauseHeldRowsSQL": "internal/record/store.go:MarkPauseHeldRows",
	}
	count := 0
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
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
		rel = filepath.ToSlash(rel)
		for _, decl := range file.Decls {
			name := ""
			if fn, ok := decl.(*ast.FuncDecl); ok {
				name = fn.Name.Name
				var text bytes.Buffer
				if err := format.Node(&text, fset, fn); err != nil {
					return err
				}
				key := rel + ":" + name
				previous := owners[key]
				previous.source = text.String()
				owners[key] = previous
			} else if gen, ok := decl.(*ast.GenDecl); ok {
				for _, spec := range gen.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok || len(value.Names) != 1 {
						continue
					}
					key := rel + ":" + value.Names[0].Name
					if target, ok := aliases[key]; ok {
						var text bytes.Buffer
						if err := format.Node(&text, fset, value); err != nil {
							return err
						}
						previous := owners[target]
						previous.sql += text.String()
						owners[target] = previous
					}
				}
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				text, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Errorf("%s: %v", fset.Position(lit.Pos()), err)
					return true
				}
				if !outboxMutation.MatchString(text) && !outboxUpsert.MatchString(text) {
					return true
				}
				key := rel + ":" + name
				if name == "" {
					for from, to := range aliases {
						if strings.HasPrefix(from, rel+":") && strings.Contains(owners[to].sql, lit.Value) {
							key = to
						}
					}
				}
				mutations[key]++
				count++
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("found no outbox-changing SQL; the inventory did not read the source")
	}
	for site, statements := range mutations {
		owner := owners[site]
		if owner.source == "" {
			t.Errorf("%s has %d outbox-changing statements but no owning function", site, statements)
			continue
		}
		if !strings.Contains(owner.source, "outboxread.LockReadable(") {
			t.Errorf("%s has %d outbox-changing statements and takes no readable-row lock", site, statements)
		}
		if !strings.Contains(owner.source+owner.sql, "outboxReadable") {
			t.Errorf("%s has %d outbox-changing statements and names no readable-row predicate", site, statements)
		}
	}
	t.Logf("inventoried %d outbox-changing statements in %d owners", count, len(mutations))
}
